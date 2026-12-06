//go:build windows

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	createNoWindow = 0x08000000
	gmemMoveable   = 0x0002
	gmemZeroInit   = 0x0040
	cfDIB          = 8
	cfHDrop        = 15
	dropEffectCopy = 1
	synchronize    = 0x00100000
	waitInfinite   = 0xFFFFFFFF
)

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")

	procGlobalAlloc         = modKernel32.NewProc("GlobalAlloc")
	procGlobalLock          = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock        = modKernel32.NewProc("GlobalUnlock")
	procGlobalFree          = modKernel32.NewProc("GlobalFree")
	procRtlMoveMemory       = modKernel32.NewProc("RtlMoveMemory")
	procOpenProcess         = modKernel32.NewProc("OpenProcess")
	procWaitForSingleObject = modKernel32.NewProc("WaitForSingleObject")
	procCloseHandle         = modKernel32.NewProc("CloseHandle")
	procGetDiskFreeSpaceExW = modKernel32.NewProc("GetDiskFreeSpaceExW")

	procOpenClipboard            = modUser32.NewProc("OpenClipboard")
	procEmptyClipboard           = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData         = modUser32.NewProc("SetClipboardData")
	procCloseClipboard           = modUser32.NewProc("CloseClipboard")
	procRegisterClipboardFormatW = modUser32.NewProc("RegisterClipboardFormatW")
	procCreateWindowExW          = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow            = modUser32.NewProc("DestroyWindow")
	procEnumWindows              = modUser32.NewProc("EnumWindows")
	procIsWindowVisible          = modUser32.NewProc("IsWindowVisible")
	procGetWindowTextLenW        = modUser32.NewProc("GetWindowTextLengthW")
	procGetWindowTextW           = modUser32.NewProc("GetWindowTextW")
	procIsIconic                 = modUser32.NewProc("IsIconic")
	procShowWindow               = modUser32.NewProc("ShowWindow")
	procBringWindowToTop         = modUser32.NewProc("BringWindowToTop")
	procSetForegroundWindow      = modUser32.NewProc("SetForegroundWindow")
)

var clipboardMu sync.Mutex

func hideCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}

func diskFreeBytes(dir string) (uint64, bool) {
	cur := filepath.Clean(strings.TrimSpace(dir))
	for cur != "" && cur != "." {
		if st, err := os.Stat(cur); err == nil && st.IsDir() {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	if cur == "" || cur == "." {
		return 0, false
	}
	ptr, err := syscall.UTF16PtrFromString(cur)
	if err != nil {
		return 0, false
	}
	var freeAvail uint64
	r1, _, _ := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeAvail)),
		0,
		0,
	)
	if r1 == 0 {
		return 0, false
	}
	return freeAvail, true
}

func imageToDIB24(img image.Image) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	rgba := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)

	rowStride := (w*3 + 3) & ^3
	pixelBytes := rowStride * h
	dib := make([]byte, 40+pixelBytes)

	// BITMAPINFOHEADER (40 bytes)
	binary.LittleEndian.PutUint32(dib[0:4], 40)
	binary.LittleEndian.PutUint32(dib[4:8], uint32(w))
	binary.LittleEndian.PutUint32(dib[8:12], uint32(h)) // positive = bottom-up
	binary.LittleEndian.PutUint16(dib[12:14], 1)
	binary.LittleEndian.PutUint16(dib[14:16], 24)
	binary.LittleEndian.PutUint32(dib[20:24], uint32(pixelBytes))

	dst := dib[40:]
	for y := 0; y < h; y++ {
		srcY := h - 1 - y
		srcRow := rgba.Pix[srcY*rgba.Stride:]
		dstRow := dst[y*rowStride:]
		for x := 0; x < w; x++ {
			sp := x * 4
			dp := x * 3
			dstRow[dp] = srcRow[sp+2]   // B
			dstRow[dp+1] = srcRow[sp+1] // G
			dstRow[dp+2] = srcRow[sp]   // R
		}
	}
	return dib
}

func CopyImageToClipboard(img image.Image) bool {
	if img == nil {
		return false
	}
	dib := imageToDIB24(img)
	return copyDIBToClipboard(dib)
}

func withLockedClipboard(fn func() bool) bool {
	clipboardMu.Lock()
	defer clipboardMu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	clsPtr, _ := syscall.UTF16PtrFromString("STATIC")
	titlePtr, _ := syscall.UTF16PtrFromString("")
	hwndMessage := ^uintptr(2) // HWND_MESSAGE (-3)
	hwnd, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsPtr)), uintptr(unsafe.Pointer(titlePtr)),
		0, 0, 0, 0, 0, hwndMessage, 0, 0, 0,
	)
	if hwnd != 0 {
		defer procDestroyWindow.Call(hwnd)
	}

	opened := false
	for i := 0; i < 8; i++ {
		r, _, _ := procOpenClipboard.Call(hwnd)
		if r != 0 {
			opened = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !opened {
		return false
	}
	defer procCloseClipboard.Call()

	if rEmpty, _, _ := procEmptyClipboard.Call(); rEmpty == 0 {
		return false
	}
	return fn()
}

func copyDIBToClipboard(dib []byte) bool {
	if len(dib) < 40 {
		return false
	}
	hMem := allocGlobalBytes(dib)
	if hMem == 0 {
		return false
	}
	ok := withLockedClipboard(func() bool {
		res, _, _ := procSetClipboardData.Call(cfDIB, hMem)
		return res != 0
	})
	if !ok {
		procGlobalFree.Call(hMem)
		return false
	}
	return true
}

func CopyImageFileToClipboard(filePath string) bool {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return false
	}
	if img, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		return CopyImageToClipboard(img)
	}
	// WebP / other image formats: decode via ffmpeg BMP pipe
	bmpBytes, err := runFFmpegPipe("-i", filePath, "-frames:v", "1", "-f", "image2pipe", "-vcodec", "bmp", "pipe:1")
	if err != nil || len(bmpBytes) <= 54 {
		return false
	}
	return copyDIBToClipboard(bmpBytes[14:])
}

func isAnimatedOrFileClipboardTarget(filePath string) bool {
	ext := strings.ToLower(filepath.Ext(filePath))
	switch ext {
	case ".gif", ".mp4", ".ts", ".mkv", ".mov":
		return true
	case ".webp":
		raw, err := os.ReadFile(filePath)
		if err == nil && len(raw) >= 16 && string(raw[0:4]) == "RIFF" && string(raw[8:12]) == "WEBP" {
			pos := 12
			for pos+8 <= len(raw) {
				ctype := string(raw[pos : pos+4])
				clen := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
				if ctype == "ANIM" {
					return true
				}
				pad := clen & 1
				pos += 8 + clen + pad
			}
		}
		return false
	case ".png":
		raw, err := os.ReadFile(filePath)
		if err == nil && len(raw) >= 8 && string(raw[:8]) == "\x89PNG\r\n\x1a\n" {
			pos := 8
			for pos+12 <= len(raw) {
				clen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
				ctype := string(raw[pos+4 : pos+8])
				if ctype == "acTL" {
					return true
				}
				if ctype == "IDAT" || ctype == "IEND" {
					break
				}
				pos += 12 + clen
			}
		}
		return false
	default:
		return false
	}
}

func allocGlobalBytes(data []byte) uintptr {
	if len(data) == 0 {
		return 0
	}
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable|gmemZeroInit, uintptr(len(data)))
	if hMem == 0 {
		return 0
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return 0
	}
	procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	procGlobalUnlock.Call(hMem)
	return hMem
}

// CopyFileDropToClipboard places a file path onto the Windows clipboard as CF_HDROP
// with Preferred DropEffect = DROPEFFECT_COPY so animated GIFs and clips paste as actual files.
func CopyFileDropToClipboard(filePath string) bool {
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		return false
	}
	st, err := os.Stat(absPath)
	if err != nil || st.IsDir() {
		return false
	}

	u16 := utf16.Encode([]rune(absPath))
	// 20-byte DROPFILES header (fWide=1) + UTF-16LE path + double NUL terminator.
	buf := make([]byte, 20+len(u16)*2+4)
	binary.LittleEndian.PutUint32(buf[0:4], 20)
	binary.LittleEndian.PutUint32(buf[16:20], 1)
	for i, w := range u16 {
		binary.LittleEndian.PutUint16(buf[20+i*2:22+i*2], w)
	}

	effectBuf := make([]byte, 4)
	binary.LittleEndian.PutUint32(effectBuf, dropEffectCopy)
	fmtName, _ := syscall.UTF16PtrFromString("Preferred DropEffect")
	cfDropEffect, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(fmtName)))

	hDrop := allocGlobalBytes(buf)
	if hDrop == 0 {
		return false
	}
	var hEffect uintptr
	if cfDropEffect != 0 {
		hEffect = allocGlobalBytes(effectBuf)
	}

	ok := withLockedClipboard(func() bool {
		res, _, _ := procSetClipboardData.Call(cfHDrop, hDrop)
		if res == 0 {
			return false
		}
		if cfDropEffect != 0 && hEffect != 0 {
			if effRes, _, _ := procSetClipboardData.Call(cfDropEffect, hEffect); effRes != 0 {
				hEffect = 0 // owned by clipboard now
			}
		}
		return true
	})
	if !ok {
		procGlobalFree.Call(hDrop)
	}
	if hEffect != 0 {
		procGlobalFree.Call(hEffect)
	}
	return ok
}

func CopyFileOrImageToClipboard(filePath string) (bool, string) {
	if isAnimatedOrFileClipboardTarget(filePath) {
		return CopyFileDropToClipboard(filePath), "file"
	}
	return CopyImageFileToClipboard(filePath), "image"
}

func WatchClientPID(pid uint32, onExit func()) {
	if pid == 0 {
		return
	}
	go func() {
		hProc, _, _ := procOpenProcess.Call(synchronize, 0, uintptr(pid))
		if hProc == 0 {
			if onExit != nil {
				onExit()
			}
			return
		}
		_, _, _ = procWaitForSingleObject.Call(hProc, waitInfinite)
		_, _, _ = procCloseHandle.Call(hProc)
		if onExit != nil {
			onExit()
		}
	}()
}

func runHiddenPowerShell(script string) (string, error) {
	cmd := exec.Command(
		"powershell.exe",
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-STA", "-Command", script,
	)
	hideCmdWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func BrowseFileDialog(baseDir string) string {
	initDir := baseDir
	if up := os.Getenv("USERPROFILE"); up != "" {
		vd := filepath.Join(up, "Videos")
		if st, err := os.Stat(vd); err == nil && st.IsDir() {
			initDir = vd
		}
	}
	escInit := strings.ReplaceAll(initDir, "'", "''")
	script := fmt.Sprintf(`[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$dlg = New-Object System.Windows.Forms.OpenFileDialog
$dlg.Title = 'TS / 動画ファイルを選択'
$dlg.InitialDirectory = '%s'
$dlg.Filter = 'Video/TS files (*.ts;*.m2ts;*.mp4;*.mkv;*.mov)|*.ts;*.m2ts;*.mp4;*.mkv;*.mov|All files (*.*)|*.*'
$form = New-Object System.Windows.Forms.Form
$form.TopMost = $true
if ($dlg.ShowDialog($form) -eq [System.Windows.Forms.DialogResult]::OK) { Write-Output $dlg.FileName }
$form.Dispose()`, escInit)
	out, _ := runHiddenPowerShell(script)
	return out
}

func BrowseFolderDialog(baseDir, initialDir, title string) string {
	initDir := baseDir
	if strings.TrimSpace(initialDir) != "" {
		p := filepath.Clean(initialDir)
		for p != "" && p != "." {
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				initDir = p
				break
			}
			parent := filepath.Dir(p)
			if parent == p {
				break
			}
			p = parent
		}
	}
	if strings.TrimSpace(title) == "" {
		title = "保存先フォルダを選択"
	}
	escInit := strings.ReplaceAll(initDir, "'", "''")
	escTitle := strings.ReplaceAll(title, "'", "''")
	script := fmt.Sprintf(`[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = '%s'
$dlg.SelectedPath = '%s'
$dlg.ShowNewFolderButton = $true
$form = New-Object System.Windows.Forms.Form
$form.TopMost = $true
if ($dlg.ShowDialog($form) -eq [System.Windows.Forms.DialogResult]::OK) { Write-Output $dlg.SelectedPath }
$form.Dispose()`, escTitle, escInit)
	out, _ := runHiddenPowerShell(script)
	return out
}

func OpenExplorerSelect(filePath string) bool {
	if _, err := os.Stat(filePath); err != nil {
		return false
	}
	_ = exec.Command("explorer.exe", "/select,"+filePath).Start()
	return true
}

func OpenExplorerDir(rawPath string, createIfMissing bool) (string, bool, bool) {
	raw := strings.TrimSpace(rawPath)
	if raw == "" {
		return "", false, false
	}
	p := filepath.Clean(raw)
	if st, err := os.Stat(p); err == nil {
		if !st.IsDir() {
			_ = exec.Command("explorer.exe", "/select,"+p).Start()
			return p, true, false
		}
		_ = exec.Command("explorer.exe", p).Start()
		return p, true, false
	}
	if createIfMissing {
		if err := os.MkdirAll(p, 0755); err == nil {
			_ = exec.Command("explorer.exe", p).Start()
			return p, true, false
		}
	}
	par := filepath.Dir(p)
	for par != "" && par != "." {
		if st, err := os.Stat(par); err == nil && st.IsDir() {
			_ = exec.Command("explorer.exe", par).Start()
			return par, true, true
		}
		nxt := filepath.Dir(par)
		if nxt == par {
			break
		}
		par = nxt
	}
	return raw, false, false
}

var (
	reCjkGap = regexp.MustCompile(`\s+`)
)

func stripCJKSpaces(s string) string {
	runes := []rune(s)
	isCJK := func(r rune) bool {
		return (r >= 0x3000 && r <= 0x9FFF) || (r >= 0xFF00 && r <= 0xFFEF)
	}
	var out []rune
	for i := 0; i < len(runes); i++ {
		if runes[i] == ' ' || runes[i] == '\t' || runes[i] == '\n' || runes[i] == '\r' {
			if len(out) > 0 && isCJK(out[len(out)-1]) {
				j := i + 1
				for j < len(runes) && (runes[j] == ' ' || runes[j] == '\t' || runes[j] == '\n' || runes[j] == '\r') {
					j++
				}
				if j < len(runes) && isCJK(runes[j]) {
					i = j - 1
					continue
				}
			}
		}
		out = append(out, runes[i])
	}
	return strings.TrimSpace(reCjkGap.ReplaceAllString(string(out), " "))
}

func OCRImageWindowsJA(pngBytes []byte, tempDir string) string {
	dir := tempDir
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = ""
	}
	tf, err := os.CreateTemp(dir, "tvtocr_*.png")
	if err != nil {
		return ""
	}
	tmpPath := tf.Name()
	_, _ = tf.Write(pngBytes)
	_ = tf.Close()
	defer os.Remove(tmpPath)

	escPath := strings.ReplaceAll(tmpPath, "'", "''")
	psScript := fmt.Sprintf(`[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; `+
		`Add-Type -AssemblyName System.Runtime.WindowsRuntime; `+
		`$null = [Windows.Storage.StorageFile, Windows.Storage, ContentType = WindowsRuntime]; `+
		`$null = [Windows.Graphics.Imaging.BitmapDecoder, Windows.Graphics.Imaging, ContentType = WindowsRuntime]; `+
		`$null = [Windows.Media.Ocr.OcrEngine, Windows.Foundation, ContentType = WindowsRuntime]; `+
		`$null = [Windows.Globalization.Language, Windows.Globalization, ContentType = WindowsRuntime]; `+
		`$asTask = ([System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object { $_.Name -eq 'AsTask' -and $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`+"`"+`1' })[0]; `+
		`function Aw($op, $t) { $tk = $asTask.MakeGenericMethod($t).Invoke($null, @($op)); $tk.Wait(); return $tk.Result }; `+
		`$ocr = $null; try { $ocr = [Windows.Media.Ocr.OcrEngine]::TryCreateFromLanguage([Windows.Globalization.Language]::new('ja')) } catch {}; `+
		`if (-not $ocr) { $ocr = [Windows.Media.Ocr.OcrEngine]::TryCreateFromUserProfileLanguages() }; `+
		`if (-not $ocr) { exit 0 }; `+
		`$sf = Aw ([Windows.Storage.StorageFile]::GetFileFromPathAsync('%s')) ([Windows.Storage.StorageFile]); `+
		`$st = Aw ($sf.OpenAsync([Windows.Storage.FileAccessMode]::Read)) ([Windows.Storage.Streams.IRandomAccessStream]); `+
		`$dec = Aw ([Windows.Graphics.Imaging.BitmapDecoder]::CreateAsync($st)) ([Windows.Graphics.Imaging.BitmapDecoder]); `+
		`$bmp = Aw ($dec.GetSoftwareBitmapAsync()) ([Windows.Graphics.Imaging.SoftwareBitmap]); `+
		`$res = Aw ($ocr.RecognizeAsync($bmp)) ([Windows.Media.Ocr.OcrResult]); `+
		`if ($res -and $res.Text) { Write-Output $res.Text }`, escPath)

	out, err := runHiddenPowerShell(psScript)
	if err != nil || out == "" {
		return ""
	}
	return stripCJKSpaces(out)
}

func OpenOrFocusStudioWindow(baseDir string, port, instanceID int, tempDir string) {
	if instanceID < 1 {
		instanceID = 1
	}
	titleTag := fmt.Sprintf("TVT Clip Studio [#%d]", instanceID)
	var found uintptr
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		ln, _, _ := procGetWindowTextLenW.Call(hwnd)
		if ln <= 0 {
			return 1
		}
		buf := make([]uint16, ln+1)
		procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		txt := syscall.UTF16ToString(buf)
		if strings.Contains(txt, titleTag) || (instanceID == 1 && strings.Contains(txt, "TVT Clip Studio") && !strings.Contains(txt, "[#")) {
			found = hwnd
			return 0
		}
		return 1
	})
	procEnumWindows.Call(cb, 0)
	if found != 0 {
		ic, _, _ := procIsIconic.Call(found)
		if ic != 0 {
			procShowWindow.Call(found, 9) // SW_RESTORE
		}
		procBringWindowToTop.Call(found)
		procSetForegroundWindow.Call(found)
		return
	}

	if tempDir == "" {
		tempDir = filepath.Join(baseDir, "Temp")
	}
	profileDir := filepath.Join(tempDir, "EdgeProfile")
	_ = os.MkdirAll(profileDir, 0755)
	url := fmt.Sprintf("http://127.0.0.1:%d/?instance=%d", port, instanceID)
	edgeCands := []string{
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
	}
	for _, exe := range edgeCands {
		if _, err := os.Stat(exe); err == nil {
			_ = exec.Command(
				exe,
				"--app="+url,
				"--new-window",
				"--window-size=1520,960",
				"--user-data-dir="+profileDir,
			).Start()
			return
		}
	}
	_ = exec.Command("cmd", "/c", "start", "", url).Start()
}
