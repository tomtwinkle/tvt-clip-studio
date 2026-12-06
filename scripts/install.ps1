#Requires -Version 5.1
<#
.SYNOPSIS
    TVT Clip Studio - Interactive & CLI Installer / Uninstaller for 64-bit TVTest.
.DESCRIPTION
    Builds (or deploys) tvtclipstudio.exe and TVTClipStudio.tvtp, copies static Web UI,
    launchers, and template INI (preserving existing config), optionally installs
    portable external tools into Tools\, configures TVTest.ini safely with backup,
    and optionally runs a loopback health verification.
#>
[CmdletBinding()]
param(
    [string]$TargetDir = "",
    [switch]$NonInteractive,
    [switch]$Uninstall,
    [switch]$PurgeUserData,
    [switch]$CheckOnly,
    [switch]$ForceRebuild,
    [switch]$SkipBuild,
    [switch]$FetchSDK,
    [string]$InstallTools = "",
    [ValidateSet("auto", "cuda", "vulkan")]
    [string]$LlamaBackend = "auto",
    [switch]$ConfigureTVTestIni,
    [switch]$Verify
)

$ErrorActionPreference = "Stop"

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 -bor 3072
} catch {
    [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
}

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = Split-Path -Parent $ScriptDir

$RecommendedAccelerators = @(
    @{ Cmd = "TVTClipStudio.tvtp:InstantCapture";         Key = 86;  Mod = 0; Label = "V" },
    @{ Cmd = "TVTClipStudio.tvtp:InstantCaptureSubtitle"; Key = 67;  Mod = 0; Label = "C" },
    @{ Cmd = "TVTClipStudio.tvtp:OpenStudio";             Key = 88;  Mod = 0; Label = "X" },
    @{ Cmd = "TVTClipStudio.tvtp:OpenStudioFull";         Key = 88;  Mod = 4; Label = "Shift+X" },
    @{ Cmd = "TVTClipStudio.tvtp:QuickClip";              Key = 88;  Mod = 2; Label = "Ctrl+X" },
    @{ Cmd = "TVTClipStudio.tvtp:BurstCapture";           Key = 66;  Mod = 0; Label = "B" },
    @{ Cmd = "TVTClipStudio.tvtp:ToggleMark";             Key = 90;  Mod = 0; Label = "Z" },
    @{ Cmd = "TVTClipStudio.tvtp:ToggleAutoCapture";      Key = 119; Mod = 0; Label = "F8" },
    @{ Cmd = "TVTClipStudio.tvtp:ToggleAutoCaptureScene"; Key = 120; Mod = 0; Label = "F9" }
)

function Write-Banner {
    Write-Host ""
    Write-Host "==============================================================" -ForegroundColor Cyan
    Write-Host "  TVT Clip Studio セットアップ / 管理ツール (64bit TVTest向け)" -ForegroundColor Cyan
    Write-Host "==============================================================" -ForegroundColor Cyan
}

function Write-Info([string]$msg)    { Write-Host "[INFO] $msg" -ForegroundColor Gray }
function Write-Ok([string]$msg)      { Write-Host "[ OK ] $msg" -ForegroundColor Green }
function Write-WarnMsg([string]$msg) { Write-Host "[WARN] $msg" -ForegroundColor Yellow }
function Write-ErrMsg([string]$msg)  { Write-Host "[ERR ] $msg" -ForegroundColor Red }

function Join-PathMulti {
    param([string]$Base, [string[]]$Parts)
    $p = $Base
    foreach ($part in $Parts) {
        $p = Join-Path $p $part
    }
    return $p
}

function Ensure-Dir([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) {
        New-Item -ItemType Directory -Path $Path -Force | Out-Null
    }
}

function Get-PEMachineType([string]$ExePath) {
    if (-not (Test-Path -LiteralPath $ExePath)) { return "missing" }
    try {
        $fs = [System.IO.File]::OpenRead($ExePath)
        try {
            $br = New-Object System.IO.BinaryReader($fs)
            if ($fs.Length -lt 64) { return "unknown" }
            $mz = $br.ReadUInt16()
            if ($mz -ne 0x5A4D) { return "unknown" }
            $fs.Seek(0x3C, [System.IO.SeekOrigin]::Begin) | Out-Null
            $peOffset = $br.ReadInt32()
            if ($peOffset -lt 0 -or ($peOffset + 6) -gt $fs.Length) { return "unknown" }
            $fs.Seek($peOffset, [System.IO.SeekOrigin]::Begin) | Out-Null
            $sig = $br.ReadUInt32()
            if ($sig -ne 0x00004550) { return "unknown" }
            $machine = $br.ReadUInt16()
            if ($machine -eq 0x8664) { return "x64" }
            if ($machine -eq 0x014C) { return "x86" }
            return ("0x{0:X4}" -f $machine)
        } finally {
            $fs.Dispose()
        }
    } catch {
        return "unknown"
    }
}

function Select-FolderDialog {
    try {
        Add-Type -AssemblyName System.Windows.Forms
        $dlg = New-Object System.Windows.Forms.FolderBrowserDialog
        $dlg.Description = "64bit版 TVTest.exe が配置されているフォルダを選択してください"
        $dlg.ShowNewFolderButton = $true
        $res = $dlg.ShowDialog()
        if ($res -eq [System.Windows.Forms.DialogResult]::OK) {
            return $dlg.SelectedPath
        }
    } catch {
        Write-WarnMsg "GUIフォルダ選択を開けませんでした。パスを直接入力してください。"
    }
    return ""
}

function Normalize-DirPath([string]$Path) {
    if ([string]::IsNullOrWhiteSpace($Path)) { return "" }
    $clean = $Path.Trim().Trim('"').Trim("'")
    if ([string]::IsNullOrWhiteSpace($clean)) { return "" }
    try {
        return [System.IO.Path]::GetFullPath($clean).TrimEnd('\')
    } catch {
        return $clean.TrimEnd('\')
    }
}

function Resolve-TargetDirectory {
    if (-not [string]::IsNullOrWhiteSpace($TargetDir)) {
        $resolved = Normalize-DirPath $TargetDir
    } else {
        if ($NonInteractive) {
            throw "-NonInteractive を指定する場合は -TargetDir の指定が必須です。"
        }
        while ($true) {
            Write-Host ""
            Write-Host "64bit版 TVTest のフォルダパスを入力してください。" -ForegroundColor White
            Write-Host "  (フォルダをエクスプローラーからドラッグ＆ドロップ、または 'B' で参照ダイアログを開きます)" -ForegroundColor DarkGray
            $raw = Read-Host "TVTestフォルダ"
            if ($raw.Trim().ToUpperInvariant() -eq "B") {
                $picked = Select-FolderDialog
                if (-not [string]::IsNullOrWhiteSpace($picked)) {
                    $resolved = Normalize-DirPath $picked
                    break
                }
                continue
            }
            $resolved = Normalize-DirPath $raw
            if (-not [string]::IsNullOrWhiteSpace($resolved)) {
                break
            }
        }
    }

    if ([string]::IsNullOrWhiteSpace($resolved)) {
        throw "対象フォルダが空です。"
    }

    $tvtestExe = Join-Path $resolved "TVTest.exe"
    if (Test-Path -LiteralPath $tvtestExe) {
        $arch = Get-PEMachineType $tvtestExe
        if ($arch -eq "x86") {
            throw "対象フォルダの TVTest.exe は 32bit (x86) です。TVTClipStudio.tvtp は 64bit (x64) TVTest 専用です。"
        } elseif ($arch -eq "x64") {
            Write-Ok "64bit TVTest.exe を検出しました: $tvtestExe"
        } else {
            Write-WarnMsg "TVTest.exe のアーキテクチャを判別できませんでした ($arch)。"
        }
    } else {
        if (-not $CheckOnly -and -not $Uninstall) {
            Write-WarnMsg "$resolved に TVTest.exe が見つかりませんでした。"
            if (-not $NonInteractive) {
                $ans = Read-Host "新規フォルダ/手動確認用としてこのフォルダに続行しますか? [y/N]"
                if ($ans.Trim().ToLowerInvariant() -notin @("y", "yes")) {
                    throw "ユーザーによってキャンセルされました。"
                }
            }
        }
    }
    return $resolved
}

function Test-TVTestRunningInDir([string]$Dir) {
    $normDir = $Dir.ToLowerInvariant().TrimEnd('\') + '\'
    $procs = Get-Process -Name "TVTest" -ErrorAction SilentlyContinue
    foreach ($p in $procs) {
        try {
            $exe = $p.Path
            if ($exe -and $exe.ToLowerInvariant().StartsWith($normDir)) {
                return $true
            }
        } catch {
            # Process access denied or exited
        }
    }
    return $false
}

function Stop-ClipStudioServer([string]$Dir) {
    $stoppedAny = $false
    foreach ($port in 48099..48114) {
        try {
            Invoke-RestMethod -Method Post -Uri ("http://127.0.0.1:{0}/api/shutdown" -f $port) -TimeoutSec 1 -ErrorAction Stop | Out-Null
            Write-Info "稼働中の tvtclipstudio.exe (port $port) に停止要求を送信しました。"
            $stoppedAny = $true
        } catch {
            # Port not listening
        }
    }
    if ($stoppedAny) {
        Start-Sleep -Milliseconds 800
    }
    $normExe = (Join-PathMulti $Dir @("Studio", "tvtclipstudio.exe")).ToLowerInvariant()
    $procs = Get-Process -Name "tvtclipstudio" -ErrorAction SilentlyContinue
    foreach ($p in $procs) {
        try {
            if ($p.Path -and $p.Path.ToLowerInvariant() -eq $normExe) {
                $p.WaitForExit(3000) | Out-Null
                if (-not $p.HasExited) {
                    $p.Kill()
                    $p.WaitForExit(2000) | Out-Null
                }
            }
        } catch {
            # Ignore race
        }
    }
}

function Invoke-WebDownload([string]$Url, [string]$DestPath) {
    Ensure-Dir (Split-Path -Parent $DestPath)
    $partPath = $DestPath + ".part"
    if (Test-Path -LiteralPath $partPath) {
        Remove-Item -LiteralPath $partPath -Force -ErrorAction SilentlyContinue
    }
    $wc = New-Object System.Net.WebClient
    $wc.Headers.Add("User-Agent", "TVTClipStudio-Installer/1.0")
    try {
        Write-Info "ダウンロード中: $Url"
        $wc.DownloadFile($Url, $partPath)
    } finally {
        $wc.Dispose()
    }
    if (-not (Test-Path -LiteralPath $partPath) -or ((Get-Item -LiteralPath $partPath).Length -le 0)) {
        throw "ダウンロードファイルが空です: $Url"
    }
    if (Test-Path -LiteralPath $DestPath) {
        Remove-Item -LiteralPath $DestPath -Force
    }
    Move-Item -LiteralPath $partPath -Destination $DestPath -Force
}

function Get-GitHubReleaseAsset {
    param(
        [string]$Repo,
        [string]$AssetRegex,
        [int]$PerPage = 15,
        [switch]$LatestOnly
    )
    $headers = @{ "User-Agent" = "TVTClipStudio-Installer/1.0" }
    if ($LatestOnly) {
        $apiUrl = "https://api.github.com/repos/$Repo/releases/latest"
        $rel = Invoke-RestMethod -Uri $apiUrl -Headers $headers -TimeoutSec 20
        $releases = @($rel)
    } else {
        $apiUrl = "https://api.github.com/repos/$Repo/releases?per_page=$PerPage"
        $releases = Invoke-RestMethod -Uri $apiUrl -Headers $headers -TimeoutSec 20
    }
    foreach ($r in $releases) {
        foreach ($a in $r.assets) {
            if ($a.name -match $AssetRegex) {
                return @{
                    Tag  = $r.tag_name
                    Name = $a.name
                    Url  = $a.browser_download_url
                }
            }
        }
    }
    throw "GitHub Release アセットが見つかりません: $Repo ($AssetRegex)"
}

function Expand-ZipClean([string]$ZipPath, [string]$DestDir) {
    Ensure-Dir $DestDir
    Add-Type -AssemblyName System.IO.Compression.FileSystem
    [System.IO.Compression.ZipFile]::ExtractToDirectory($ZipPath, $DestDir)
}

function Detect-LlamaBackend {
    if ($LlamaBackend -ne "auto") { return $LlamaBackend }
    if (Get-Command "nvidia-smi" -ErrorAction SilentlyContinue) {
        return "cuda"
    }
    try {
        $gpus = Get-CimInstance -ClassName Win32_VideoController -ErrorAction SilentlyContinue
        foreach ($g in $gpus) {
            if ($g.Name -and ($g.Name -match "NVIDIA")) {
                return "cuda"
            }
        }
    } catch {
        # Fallback to vulkan
    }
    return "vulkan"
}

function Install-SingleTool([string]$ToolName, [string]$TargetDir, [string]$TmpRoot) {
    $toolsDir = Join-Path $TargetDir "Tools"
    Ensure-Dir $toolsDir
    switch ($ToolName) {
        "ffmpeg" {
            $dstFfmpeg = Join-Path $toolsDir "ffmpeg.exe"
            $dstFfprobe = Join-Path $toolsDir "ffprobe.exe"
            if ((Test-Path -LiteralPath $dstFfmpeg) -and (Test-Path -LiteralPath $dstFfprobe)) {
                Write-Ok "ffmpeg / ffprobe は既に Tools\ に存在するためスキップしました。"
                return
            }
            $asset = Get-GitHubReleaseAsset -Repo "BtbN/FFmpeg-Builds" -AssetRegex '^ffmpeg-master-latest-win64-gpl\.zip$' -LatestOnly
            $zip = Join-Path $TmpRoot $asset.Name
            $extDir = Join-Path $TmpRoot "ffmpeg_ext"
            Invoke-WebDownload -Url $asset.Url -DestPath $zip
            Expand-ZipClean -ZipPath $zip -DestDir $extDir
            $ff = Get-ChildItem -Path $extDir -Filter "ffmpeg.exe" -Recurse | Select-Object -First 1
            $fp = Get-ChildItem -Path $extDir -Filter "ffprobe.exe" -Recurse | Select-Object -First 1
            if (-not $ff -or -not $fp) { throw "FFmpeg アーカイブから実行ファイルが見つかりませんでした。" }
            Copy-Item -LiteralPath $ff.FullName -Destination $dstFfmpeg -Force
            Copy-Item -LiteralPath $fp.FullName -Destination $dstFfprobe -Force
            Write-Ok "ffmpeg / ffprobe ($($asset.Tag)) を Tools\ に配置しました。"
        }
        "duckdb" {
            $dst = Join-Path $toolsDir "duckdb.exe"
            if (Test-Path -LiteralPath $dst) {
                Write-Ok "duckdb.exe は既に Tools\ に存在するためスキップしました。"
                return
            }
            $asset = Get-GitHubReleaseAsset -Repo "duckdb/duckdb" -AssetRegex '^duckdb[-_]cli-windows-amd64\.zip$' -LatestOnly
            $zip = Join-Path $TmpRoot $asset.Name
            $extDir = Join-Path $TmpRoot "duckdb_ext"
            Invoke-WebDownload -Url $asset.Url -DestPath $zip
            Expand-ZipClean -ZipPath $zip -DestDir $extDir
            $exe = Get-ChildItem -Path $extDir -Filter "duckdb.exe" -Recurse | Select-Object -First 1
            if (-not $exe) { throw "DuckDB アーカイブから duckdb.exe が見つかりませんでした。" }
            Copy-Item -LiteralPath $exe.FullName -Destination $dst -Force
            Write-Ok "duckdb.exe ($($asset.Tag)) を Tools\ に配置しました。"
        }
        "gifski" {
            $dst = Join-Path $toolsDir "gifski.exe"
            if (Test-Path -LiteralPath $dst) {
                Write-Ok "gifski.exe は既に Tools\ に存在するためスキップしました。"
                return
            }
            $asset = Get-GitHubReleaseAsset -Repo "ImageOptim/gifski" -AssetRegex '(win.*\.zip|gifski_.*_x64.*\.msi)$' -PerPage 15
            $dl = Join-Path $TmpRoot $asset.Name
            $extDir = Join-Path $TmpRoot "gifski_ext"
            Ensure-Dir $extDir
            Invoke-WebDownload -Url $asset.Url -DestPath $dl
            if ($asset.Name -match '\.msi$') {
                $p = Start-Process -FilePath "msiexec.exe" -ArgumentList @("/a", "`"$dl`"", "/qn", "TARGETDIR=`"$extDir`"") -Wait -PassThru -NoNewWindow
                if ($p.ExitCode -ne 0) {
                    throw "msiexec による gifski 展開が失敗しました (ExitCode=$($p.ExitCode))"
                }
            } else {
                Expand-ZipClean -ZipPath $dl -DestDir $extDir
            }
            $exe = Get-ChildItem -Path $extDir -Filter "gifski.exe" -Recurse | Select-Object -First 1
            if (-not $exe) { throw "gifski パッケージから gifski.exe が見つかりませんでした。" }
            Copy-Item -LiteralPath $exe.FullName -Destination $dst -Force
            Write-Ok "gifski.exe ($($asset.Tag)) を Tools\ に配置しました。"
        }
        "esrgan" {
            $esrDir = Join-Path $toolsDir "realesrgan-ncnn-vulkan"
            $dstExe = Join-Path $esrDir "realesrgan-ncnn-vulkan.exe"
            if (Test-Path -LiteralPath $dstExe) {
                Write-Ok "realesrgan-ncnn-vulkan.exe は既に Tools\ に存在するためスキップしました。"
                return
            }
            $asset = Get-GitHubReleaseAsset -Repo "xinntao/Real-ESRGAN" -AssetRegex '^realesrgan-ncnn-vulkan-.*-windows\.zip$' -PerPage 15
            $zip = Join-Path $TmpRoot $asset.Name
            $extDir = Join-Path $TmpRoot "esrgan_ext"
            Invoke-WebDownload -Url $asset.Url -DestPath $zip
            Expand-ZipClean -ZipPath $zip -DestDir $extDir
            $exe = Get-ChildItem -Path $extDir -Filter "realesrgan-ncnn-vulkan.exe" -Recurse | Select-Object -First 1
            if (-not $exe) { throw "Real-ESRGAN アーカイブから実行ファイルが見つかりませんでした。" }
            $srcRoot = Split-Path -Parent $exe.FullName
            Ensure-Dir $esrDir
            Copy-Item -Path (Join-Path $srcRoot "*") -Destination $esrDir -Recurse -Force
            Write-Ok "realesrgan-ncnn-vulkan ($($asset.Tag)) を Tools\realesrgan-ncnn-vulkan\ に配置しました。"
        }
        "llama" {
            $dstExe = Join-Path $toolsDir "llama-server.exe"
            if (Test-Path -LiteralPath $dstExe) {
                Write-Ok "llama-server.exe は既に Tools\ に存在するためスキップしました。"
                return
            }
            $backend = Detect-LlamaBackend
            Write-Info "llama-server バックエンド: $backend"
            if ($backend -eq "cuda") {
                $mainAsset = Get-GitHubReleaseAsset -Repo "ggml-org/llama.cpp" -AssetRegex '^llama-.*-bin-win-cuda-12\.4-x64\.zip$' -PerPage 10
                $rtAsset = Get-GitHubReleaseAsset -Repo "ggml-org/llama.cpp" -AssetRegex '^cudart-llama-bin-win-cuda-12\.4-x64\.zip$' -PerPage 10
                $z1 = Join-Path $TmpRoot $mainAsset.Name
                $z2 = Join-Path $TmpRoot $rtAsset.Name
                $ext1 = Join-Path $TmpRoot "llama_ext"
                $ext2 = Join-Path $TmpRoot "cudart_ext"
                Invoke-WebDownload -Url $mainAsset.Url -DestPath $z1
                Invoke-WebDownload -Url $rtAsset.Url -DestPath $z2
                Expand-ZipClean -ZipPath $z1 -DestDir $ext1
                Expand-ZipClean -ZipPath $z2 -DestDir $ext2
                $exe = Get-ChildItem -Path $ext1 -Filter "llama-server.exe" -Recurse | Select-Object -First 1
                if (-not $exe) { throw "llama.cpp アーカイブから llama-server.exe が見つかりませんでした。" }
                Copy-Item -LiteralPath $exe.FullName -Destination $dstExe -Force
                foreach ($dll in (Get-ChildItem -Path $ext1 -Filter "*.dll" -Recurse)) {
                    Copy-Item -LiteralPath $dll.FullName -Destination (Join-Path $toolsDir $dll.Name) -Force
                }
                foreach ($dll in (Get-ChildItem -Path $ext2 -Filter "*.dll" -Recurse)) {
                    Copy-Item -LiteralPath $dll.FullName -Destination (Join-Path $toolsDir $dll.Name) -Force
                }
                Write-Ok "llama-server.exe + CUDA runtime ($($mainAsset.Tag)) を Tools\ に配置しました。"
            } else {
                $mainAsset = Get-GitHubReleaseAsset -Repo "ggml-org/llama.cpp" -AssetRegex '^llama-.*-bin-win-vulkan-x64\.zip$' -PerPage 10
                $z1 = Join-Path $TmpRoot $mainAsset.Name
                $ext1 = Join-Path $TmpRoot "llama_ext"
                Invoke-WebDownload -Url $mainAsset.Url -DestPath $z1
                Expand-ZipClean -ZipPath $z1 -DestDir $ext1
                $exe = Get-ChildItem -Path $ext1 -Filter "llama-server.exe" -Recurse | Select-Object -First 1
                if (-not $exe) { throw "llama.cpp アーカイブから llama-server.exe が見つかりませんでした。" }
                Copy-Item -LiteralPath $exe.FullName -Destination $dstExe -Force
                foreach ($dll in (Get-ChildItem -Path $ext1 -Filter "*.dll" -Recurse)) {
                    Copy-Item -LiteralPath $dll.FullName -Destination (Join-Path $toolsDir $dll.Name) -Force
                }
                Write-Ok "llama-server.exe (Vulkan, $($mainAsset.Tag)) を Tools\ に配置しました。"
            }
        }
        "vlm" {
            $vlmDir = Join-PathMulti $toolsDir @("models", "vlm")
            Ensure-Dir $vlmDir
            $mPath = Join-Path $vlmDir "Qwen3VL-4B-Instruct-Q4_K_M.gguf"
            $pPath = Join-Path $vlmDir "mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf"
            if (-not (Test-Path -LiteralPath $mPath)) {
                Write-Info "Qwen3-VL-4B VLM モデル (約2.5GB) をダウンロード中..."
                Invoke-WebDownload -Url "https://huggingface.co/Qwen/Qwen3-VL-4B-Instruct-GGUF/resolve/main/Qwen3VL-4B-Instruct-Q4_K_M.gguf" -DestPath $mPath
                Write-Ok "配置完了: Tools\models\vlm\Qwen3VL-4B-Instruct-Q4_K_M.gguf"
            } else {
                Write-Ok "Qwen3VL-4B-Instruct-Q4_K_M.gguf は既に存在します。"
            }
            if (-not (Test-Path -LiteralPath $pPath)) {
                Write-Info "Qwen3-VL-4B mmproj (約454MB) をダウンロード中..."
                Invoke-WebDownload -Url "https://huggingface.co/Qwen/Qwen3-VL-4B-Instruct-GGUF/resolve/main/mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf" -DestPath $pPath
                Write-Ok "配置完了: Tools\models\vlm\mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf"
            } else {
                Write-Ok "mmproj-Qwen3VL-4B-Instruct-Q8_0.gguf は既に存在します。"
            }
        }
        default {
            Write-WarnMsg "未知のツール名 '$ToolName' をスキップしました。(有効: ffmpeg, duckdb, gifski, esrgan, llama, vlm)"
        }
    }
}

function Read-IniWithEncoding([string]$IniPath) {
    $bytes = [System.IO.File]::ReadAllBytes($IniPath)
    $enc = [System.Text.Encoding]::Default
    if ($bytes.Length -ge 2 -and $bytes[0] -eq 0xFF -and $bytes[1] -eq 0xFE) {
        $enc = New-Object System.Text.UnicodeEncoding($false, $true)
    } elseif ($bytes.Length -ge 2 -and $bytes[0] -eq 0xFE -and $bytes[1] -eq 0xFF) {
        $enc = New-Object System.Text.UnicodeEncoding($true, $true)
    } elseif ($bytes.Length -ge 3 -and $bytes[0] -eq 0xEF -and $bytes[1] -eq 0xBB -and $bytes[2] -eq 0xBF) {
        $enc = New-Object System.Text.UTF8Encoding($true)
    } else {
        # Check UTF-8 strict decode; fallback to system ANSI if invalid
        try {
            $utf8Strict = New-Object System.Text.UTF8Encoding($false, $true)
            $null = $utf8Strict.GetString($bytes)
            $enc = New-Object System.Text.UTF8Encoding($false)
        } catch {
            $enc = [System.Text.Encoding]::Default
        }
    }
    $text = $enc.GetString($bytes)
    if ($text.Length -gt 0 -and [int]$text[0] -eq 0xFEFF) {
        $text = $text.Substring(1)
    }
    $lines = $text -split "`r?`n"
    return @{
        Encoding = $enc
        Lines    = [System.Collections.Generic.List[string]]::new([string[]]$lines)
    }
}

function Write-IniWithEncoding([string]$IniPath, [System.Text.Encoding]$Encoding, [System.Collections.Generic.List[string]]$Lines) {
    $joined = ($Lines -join "`r`n")
    [System.IO.File]::WriteAllText($IniPath, $joined, $Encoding)
}

function Find-IniSectionRange([System.Collections.Generic.List[string]]$Lines, [string]$SectionName) {
    $target = "[$SectionName]".ToLowerInvariant()
    $startIdx = -1
    for ($i = 0; $i -lt $Lines.Count; $i++) {
        if ($Lines[$i].Trim().ToLowerInvariant() -eq $target) {
            $startIdx = $i
            break
        }
    }
    if ($startIdx -lt 0) { return $null }
    $endIdx = $Lines.Count
    for ($j = $startIdx + 1; $j -lt $Lines.Count; $j++) {
        $tr = $Lines[$j].Trim()
        if ($tr -match '^\[.+\]$') {
            $endIdx = $j
            break
        }
    }
    return @{ Start = $startIdx; End = $endIdx }
}

function Update-TVTestIniInstall([string]$IniPath) {
    if (-not (Test-Path -LiteralPath $IniPath)) {
        Write-WarnMsg "TVTest.ini が見つからないため設定をスキップしました: $IniPath"
        return
    }
    $stamp = (Get-Date).ToString("yyyyMMdd_HHmmss")
    $bakPath = "$IniPath.bak_$stamp"
    Copy-Item -LiteralPath $IniPath -Destination $bakPath -Force
    Write-Ok "TVTest.ini をバックアップしました: $(Split-Path -Leaf $bakPath)"

    $doc = Read-IniWithEncoding $IniPath
    $lines = $doc.Lines

    # --- [Plugin] ---
    $pRange = Find-IniSectionRange $lines "Plugin"
    if ($null -eq $pRange) {
        $lines.Add("")
        $lines.Add("[Plugin]")
        $lines.Add("Plugin0_Name=TVTClipStudio.tvtp")
        $lines.Add("Plugin0_Enable=yes")
        Write-Ok "TVTest.ini [Plugin] セクションに TVTClipStudio.tvtp を登録しました。"
    } else {
        $maxIdx = -1
        $foundIdx = -1
        $enableLineIdx = -1
        $insertAt = $pRange.Start + 1
        for ($i = $pRange.Start + 1; $i -lt $pRange.End; $i++) {
            $ln = $lines[$i].Trim()
            if ($ln -ne "") { $insertAt = $i + 1 }
            if ($ln -match '^Plugin(\d+)_Name=(.*)$') {
                $n = [int]$Matches[1]
                if ($n -gt $maxIdx) { $maxIdx = $n }
                if ($Matches[2].Trim() -ieq "TVTClipStudio.tvtp") {
                    $foundIdx = $n
                }
            } elseif ($ln -match '^Plugin(\d+)_Enable=(.*)$') {
                $n = [int]$Matches[1]
                if ($foundIdx -eq $n) { $enableLineIdx = $i }
            }
        }
        if ($foundIdx -ge 0) {
            $enableKey = "Plugin${foundIdx}_Enable=yes"
            if ($enableLineIdx -ge 0) {
                $lines[$enableLineIdx] = $enableKey
            } else {
                # Insert right after Plugin{N}_Name if enable line wasn't found after it
                $lines.Insert($insertAt, $enableKey)
            }
            Write-Ok "TVTest.ini [Plugin] の TVTClipStudio.tvtp (Plugin$foundIdx) を有効化しました。"
        } else {
            $newIdx = $maxIdx + 1
            $lines.Insert($insertAt, "Plugin${newIdx}_Enable=yes")
            $lines.Insert($insertAt, "Plugin${newIdx}_Name=TVTClipStudio.tvtp")
            Write-Ok "TVTest.ini [Plugin] に TVTClipStudio.tvtp (Plugin$newIdx) を追加しました。"
        }
    }

    # --- [Accelerator] ---
    $aRange = Find-IniSectionRange $lines "Accelerator"
    if ($null -eq $aRange) {
        $lines.Add("")
        $lines.Add("[Accelerator]")
        $lines.Add("AccelCount=0")
        $aRange = Find-IniSectionRange $lines "Accelerator"
    }

    $entries = @{}
    $otherLines = [System.Collections.Generic.List[string]]::new()
    for ($i = $aRange.Start + 1; $i -lt $aRange.End; $i++) {
        $rawLine = $lines[$i]
        $tr = $rawLine.Trim()
        if ($tr -match '^AccelCount=') {
            continue
        } elseif ($tr -match '^Accel(\d+)_(Command|Key|Mod)=(.*)$') {
            $idx = [int]$Matches[1]
            $field = $Matches[2]
            $val = $Matches[3].Trim()
            if (-not $entries.ContainsKey($idx)) {
                $entries[$idx] = @{ Command = ""; Key = -1; Mod = -1 }
            }
            if ($field -eq "Command") { $entries[$idx].Command = $val }
            elseif ($field -eq "Key") { $entries[$idx].Key = [int]$val }
            elseif ($field -eq "Mod") { $entries[$idx].Mod = [int]$val }
        } else {
            if ($tr -ne "") { $otherLines.Add($rawLine) }
        }
    }

    $sortedKeys = $entries.Keys | Sort-Object
    $ordered = [System.Collections.Generic.List[hashtable]]::new()
    $existingCmds = New-Object 'System.Collections.Generic.HashSet[string]' ([System.StringComparer]::OrdinalIgnoreCase)
    $usedKeyMods = New-Object 'System.Collections.Generic.HashSet[string]'
    foreach ($k in $sortedKeys) {
        $e = $entries[$k]
        if ($e.Command -ne "") {
            $ordered.Add($e)
            $null = $existingCmds.Add($e.Command)
            if ($e.Key -ge 0 -and $e.Mod -ge 0) {
                $null = $usedKeyMods.Add("$($e.Key):$($e.Mod)")
            }
        }
    }

    $addedLabels = [System.Collections.Generic.List[string]]::new()
    $skippedLabels = [System.Collections.Generic.List[string]]::new()
    foreach ($rec in $RecommendedAccelerators) {
        if ($existingCmds.Contains($rec.Cmd)) {
            $skippedLabels.Add("$($rec.Label)(設定済)")
            continue
        }
        $km = "$($rec.Key):$($rec.Mod)"
        if ($usedKeyMods.Contains($km)) {
            $skippedLabels.Add("$($rec.Label)(既存キー競合のためスキップ)")
            continue
        }
        $ordered.Add(@{ Command = $rec.Cmd; Key = $rec.Key; Mod = $rec.Mod })
        $null = $existingCmds.Add($rec.Cmd)
        $null = $usedKeyMods.Add($km)
        $addedLabels.Add($rec.Label)
    }

    $newSec = [System.Collections.Generic.List[string]]::new()
    $newSec.Add("[Accelerator]")
    $newSec.Add("AccelCount=$($ordered.Count)")
    for ($idx = 0; $idx -lt $ordered.Count; $idx++) {
        $e = $ordered[$idx]
        $newSec.Add("Accel${idx}_Command=$($e.Command)")
        $newSec.Add("Accel${idx}_Key=$($e.Key)")
        $newSec.Add("Accel${idx}_Mod=$($e.Mod)")
    }
    foreach ($ol in $otherLines) { $newSec.Add($ol) }
    $newSec.Add("")

    $lines.RemoveRange($aRange.Start, $aRange.End - $aRange.Start)
    for ($k = 0; $k -lt $newSec.Count; $k++) {
        $lines.Insert($aRange.Start + $k, $newSec[$k])
    }

    Write-IniWithEncoding -IniPath $IniPath -Encoding $doc.Encoding -Lines $lines
    if ($addedLabels.Count -gt 0) {
        Write-Ok "TVTest.ini ショートカット追加: $($addedLabels -join ', ')"
    }
    if ($skippedLabels.Count -gt 0) {
        Write-Info "TVTest.ini ショートカット保持/スキップ: $($skippedLabels -join ', ')"
    }
}

function Remove-TVTestIniEntries([string]$IniPath) {
    if (-not (Test-Path -LiteralPath $IniPath)) { return }
    $doc = Read-IniWithEncoding $IniPath
    $lines = $doc.Lines
    $changed = $false

    $pRange = Find-IniSectionRange $lines "Plugin"
    if ($null -ne $pRange) {
        $plugins = @{}
        $otherP = [System.Collections.Generic.List[string]]::new()
        for ($i = $pRange.Start + 1; $i -lt $pRange.End; $i++) {
            $tr = $lines[$i].Trim()
            if ($tr -match '^Plugin(\d+)_([^=]+)=(.*)$') {
                $idx = [int]$Matches[1]
                if (-not $plugins.ContainsKey($idx)) { $plugins[$idx] = @{} }
                $plugins[$idx][$Matches[2]] = $Matches[3]
            } elseif ($tr -ne "") {
                $otherP.Add($lines[$i])
            }
        }
        $keptP = [System.Collections.Generic.List[hashtable]]::new()
        foreach ($k in ($plugins.Keys | Sort-Object)) {
            $p = $plugins[$k]
            if ($p["Name"] -and ($p["Name"].Trim() -ieq "TVTClipStudio.tvtp")) {
                $changed = $true
                continue
            }
            $keptP.Add($p)
        }
        if ($changed) {
            $newP = [System.Collections.Generic.List[string]]::new()
            $newP.Add("[Plugin]")
            for ($n = 0; $n -lt $keptP.Count; $n++) {
                $p = $keptP[$n]
                if ($p.ContainsKey("Name"))   { $newP.Add("Plugin${n}_Name=$($p['Name'])") }
                if ($p.ContainsKey("Enable")) { $newP.Add("Plugin${n}_Enable=$($p['Enable'])") }
                foreach ($pk in $p.Keys) {
                    if ($pk -ne "Name" -and $pk -ne "Enable") {
                        $newP.Add("Plugin${n}_$pk=$($p[$pk])")
                    }
                }
            }
            foreach ($ol in $otherP) { $newP.Add($ol) }
            $newP.Add("")
            $lines.RemoveRange($pRange.Start, $pRange.End - $pRange.Start)
            for ($k = 0; $k -lt $newP.Count; $k++) {
                $lines.Insert($pRange.Start + $k, $newP[$k])
            }
        }
    }

    $aRange = Find-IniSectionRange $lines "Accelerator"
    if ($null -ne $aRange) {
        $accels = @{}
        $otherA = [System.Collections.Generic.List[string]]::new()
        $accelRemoved = $false
        for ($i = $aRange.Start + 1; $i -lt $aRange.End; $i++) {
            $tr = $lines[$i].Trim()
            if ($tr -match '^AccelCount=') { continue }
            if ($tr -match '^Accel(\d+)_(Command|Key|Mod)=(.*)$') {
                $idx = [int]$Matches[1]
                if (-not $accels.ContainsKey($idx)) { $accels[$idx] = @{ Command = ""; Key = ""; Mod = "" } }
                $accels[$idx][$Matches[2]] = $Matches[3].Trim()
            } elseif ($tr -ne "") {
                $otherA.Add($lines[$i])
            }
        }
        $keptA = [System.Collections.Generic.List[hashtable]]::new()
        foreach ($k in ($accels.Keys | Sort-Object)) {
            $e = $accels[$k]
            if ($e.Command -match '^TVTClipStudio\.tvtp:') {
                $accelRemoved = $true
                $changed = $true
                continue
            }
            if ($e.Command -ne "") { $keptA.Add($e) }
        }
        if ($accelRemoved) {
            $newA = [System.Collections.Generic.List[string]]::new()
            $newA.Add("[Accelerator]")
            $newA.Add("AccelCount=$($keptA.Count)")
            for ($n = 0; $n -lt $keptA.Count; $n++) {
                $e = $keptA[$n]
                $newA.Add("Accel${n}_Command=$($e.Command)")
                $newA.Add("Accel${n}_Key=$($e.Key)")
                $newA.Add("Accel${n}_Mod=$($e.Mod)")
            }
            foreach ($ol in $otherA) { $newA.Add($ol) }
            $newA.Add("")
            $lines.RemoveRange($aRange.Start, $aRange.End - $aRange.Start)
            for ($k = 0; $k -lt $newA.Count; $k++) {
                $lines.Insert($aRange.Start + $k, $newA[$k])
            }
        }
    }

    if ($changed) {
        $stamp = (Get-Date).ToString("yyyyMMdd_HHmmss")
        $bakPath = "$IniPath.bak_$stamp"
        Copy-Item -LiteralPath $IniPath -Destination $bakPath -Force
        Write-IniWithEncoding -IniPath $IniPath -Encoding $doc.Encoding -Lines $lines
        Write-Ok "TVTest.ini から TVTClipStudio の登録を削除しました (バックアップ: $(Split-Path -Leaf $bakPath))。"
    }
}

function Show-Diagnostics([string]$Dir) {
    Write-Host ""
    Write-Host "--- 配置診断結果 ($Dir) ---" -ForegroundColor Cyan

    $tvtp = Join-PathMulti $Dir @("Plugins", "TVTClipStudio.tvtp")
    $srv  = Join-PathMulti $Dir @("Studio", "tvtclipstudio.exe")
    $ini  = Join-PathMulti $Dir @("Plugins", "TVTClipStudio.ini")
    $toolsDir = Join-Path $Dir "Tools"

    $coreOk = $true
    $coreItems = @(
        @{ Label = "TVTest プラグイン (Plugins\TVTClipStudio.tvtp)";          Path = $tvtp },
        @{ Label = "Go サーバー / Web UI内蔵 (Studio\tvtclipstudio.exe)";    Path = $srv  },
        @{ Label = "設定ファイル (Plugins\TVTClipStudio.ini)";               Path = $ini  }
    )
    foreach ($it in $coreItems) {
        if (Test-Path -LiteralPath $it.Path) {
            Write-Host ("  [ OK ] {0}" -f $it.Label) -ForegroundColor Green
        } else {
            Write-Host ("  [MISS] {0}" -f $it.Label) -ForegroundColor Red
            $coreOk = $false
        }
    }

    $ffLocal = Test-Path -LiteralPath (Join-Path $toolsDir "ffmpeg.exe")
    $ffPath  = $null -ne (Get-Command "ffmpeg.exe" -ErrorAction SilentlyContinue)
    if ($ffLocal -or $ffPath) {
        $srcNote = if ($ffLocal) { "Tools\ffmpeg.exe" } else { "PATH" }
        Write-Host ("  [ OK ] FFmpeg / FFprobe ({0})" -f $srcNote) -ForegroundColor Green
    } else {
        Write-Host "  [WARN] FFmpeg / FFprobe (必須外部ツール: Tools\ または PATH に未配置)" -ForegroundColor Yellow
    }

    $optItems = @(
        @{ Label = "DuckDB CLI (Tools\duckdb.exe) [検索ライブラリ]";                  Path = (Join-Path $toolsDir "duckdb.exe") },
        @{ Label = "gifski (Tools\gifski.exe) [高画質アニメーションGIF]";              Path = (Join-Path $toolsDir "gifski.exe") },
        @{ Label = "Real-ESRGAN Vulkan (Tools\realesrgan-ncnn-vulkan) [AI高画質静止画]"; Path = (Join-PathMulti $toolsDir @("realesrgan-ncnn-vulkan", "realesrgan-ncnn-vulkan.exe")) },
        @{ Label = "llama-server (Tools\llama-server.exe) [ローカルAI画像分析]";       Path = (Join-Path $toolsDir "llama-server.exe") },
        @{ Label = "VLM GGUF モデル (Tools\models\vlm\*.gguf) [ローカルAI重み]";        Path = (Join-PathMulti $toolsDir @("models", "vlm", "*.gguf")) }
    )
    foreach ($it in $optItems) {
        if (Test-Path -Path $it.Path) {
            Write-Host ("  [ OK ] {0}" -f $it.Label) -ForegroundColor Green
        } else {
            Write-Host ("  [OPT ] {0} (未配置)" -f $it.Label) -ForegroundColor DarkGray
        }
    }
    return $coreOk
}

function Invoke-LoopbackVerify([string]$Dir) {
    $srvExe = Join-PathMulti $Dir @("Studio", "tvtclipstudio.exe")
    if (-not (Test-Path -LiteralPath $srvExe)) {
        throw "検証対象の tvtclipstudio.exe が見つかりません: $srvExe"
    }
    $verifyPort = 48115
    Write-Info "起動ヘルスチェックを実行中 (port $verifyPort)..."
    $proc = Start-Process -FilePath $srvExe -ArgumentList @("--standalone", "--port", "$verifyPort") -WorkingDirectory (Split-Path -Parent $srvExe) -PassThru
    try {
        $healthy = $false
        for ($i = 0; $i -lt 32; $i++) {
            Start-Sleep -Milliseconds 250
            try {
                $resp = Invoke-RestMethod -Uri "http://127.0.0.1:$verifyPort/api/health" -TimeoutSec 1 -ErrorAction Stop
                if ($resp.ok -eq $true) {
                    $healthy = $true
                    break
                }
            } catch {
                # Retry until ready
            }
        }
        if (-not $healthy) {
            throw "tvtclipstudio.exe /api/health がタイムアウトしました。"
        }
        Write-Ok "ヘルスチェック成功: /api/health -> ok=true"
        $idxResp = Invoke-WebRequest -Uri "http://127.0.0.1:$verifyPort/" -UseBasicParsing -TimeoutSec 2 -ErrorAction Stop
        if ($idxResp.StatusCode -ne 200 -or ($idxResp.Content -notmatch "TVT Clip Studio")) {
            throw "内蔵 Web UI (/) の検証に失敗しました。"
        }
        $jsResp = Invoke-WebRequest -Uri "http://127.0.0.1:$verifyPort/static/app.js" -UseBasicParsing -TimeoutSec 2 -ErrorAction Stop
        if ($jsResp.StatusCode -ne 200 -or $jsResp.RawContentLength -le 0) {
            throw "内蔵静的アセット (/static/app.js) の検証に失敗しました。"
        }
        Write-Ok "内蔵 Web UI 検証成功: / および /static/app.js (HTTP 200)"
    } finally {
        try {
            Invoke-RestMethod -Method Post -Uri "http://127.0.0.1:$verifyPort/api/shutdown" -TimeoutSec 2 -ErrorAction SilentlyContinue | Out-Null
        } catch {
            # Ignore
        }
        if ($proc -and -not $proc.HasExited) {
            $proc.WaitForExit(3000) | Out-Null
            if (-not $proc.HasExited) {
                $proc.Kill()
            }
        }
    }
}

# ==============================================================================
# Main Flow
# ==============================================================================
Write-Banner
$TargetDir = Resolve-TargetDirectory

if ($CheckOnly) {
    $ok = Show-Diagnostics $TargetDir
    if (-not $ok) { exit 1 }
    exit 0
}

if ($Uninstall) {
    Write-Host ""
    Write-Info "アンインストール対象: $TargetDir"
    while (Test-TVTestRunningInDir $TargetDir) {
        if ($NonInteractive) {
            throw "対象フォルダの TVTest.exe が起動中です。終了してから再実行してください。"
        }
        Write-WarnMsg "対象フォルダの TVTest.exe が起動中です。TVTest を閉じてから Enter キーを押してください。"
        $null = Read-Host "準備ができたら Enter (中止は Ctrl+C)"
    }
    Stop-ClipStudioServer $TargetDir

    $removeFiles = @(
        (Join-PathMulti $TargetDir @("Plugins", "TVTClipStudio.tvtp")),
        (Join-PathMulti $TargetDir @("Studio", "tvtclipstudio.exe")),
        (Join-Path $TargetDir "Launch_ClipStudio_Only.bat"),
        (Join-Path $TargetDir "Stop_ClipStudio_Server.bat")
    )
    foreach ($f in $removeFiles) {
        if (Test-Path -LiteralPath $f) {
            Remove-Item -LiteralPath $f -Force
            Write-Ok "削除: $f"
        }
    }
    $staticDst = Join-PathMulti $TargetDir @("Studio", "static")
    if (Test-Path -LiteralPath $staticDst) {
        Remove-Item -LiteralPath $staticDst -Recurse -Force
        Write-Ok "削除: $staticDst"
    }
    $studioDst = Join-Path $TargetDir "Studio"
    if ((Test-Path -LiteralPath $studioDst) -and ((Get-ChildItem -LiteralPath $studioDst | Measure-Object).Count -eq 0)) {
        Remove-Item -LiteralPath $studioDst -Force
    }

    if ($PurgeUserData) {
        $iniFile = Join-PathMulti $TargetDir @("Plugins", "TVTClipStudio.ini")
        if (Test-Path -LiteralPath $iniFile) {
            Remove-Item -LiteralPath $iniFile -Force
            Write-Ok "削除 (-PurgeUserData): $iniFile"
        }
    }

    $tvtestIni = Join-Path $TargetDir "TVTest.ini"
    if (Test-Path -LiteralPath $tvtestIni) {
        $doRemoveIni = $true
        if (-not $NonInteractive) {
            $ans = Read-Host "TVTest.ini からプラグイン登録・ショートカット設定を削除しますか? [Y/n]"
            if ($ans.Trim().ToLowerInvariant() -in @("n", "no")) { $doRemoveIni = $false }
        }
        if ($doRemoveIni) {
            Remove-TVTestIniEntries $tvtestIni
        }
    }

    Write-Host ""
    Write-Ok "アンインストールが完了しました。"
    Write-Info "※ 出力済み画像/動画 (Output\)・検索DB (Data\)・設定 (Plugins\TVTClipStudio.ini)・ツール (Tools\) は安全のため残されています。"
    exit 0
}

# --- Install / Update Flow ---
while (Test-TVTestRunningInDir $TargetDir) {
    if ($NonInteractive) {
        throw "対象フォルダの TVTest.exe が起動中です。終了してから再実行してください。"
    }
    Write-WarnMsg "対象フォルダの TVTest.exe が起動中です (プラグイン上書きロック回避のため)。TVTest を閉じてから Enter キーを押してください。"
    $null = Read-Host "準備ができたら Enter (中止は Ctrl+C)"
}
Stop-ClipStudioServer $TargetDir

foreach ($sub in @(
    @("Plugins"),
    @("Studio"),
    @("Tools"),
    @("Temp"),
    @("Data"),
    @("Output", "Capture"),
    @("Output", "GIF"),
    @("Output", "Clips")
)) {
    Ensure-Dir (Join-PathMulti $TargetDir $sub)
}

# 1. Go server build / deploy
$prebuiltServer = Join-PathMulti $RepoRoot @("dist", "tvtclipstudio.exe")
$targetServer   = Join-PathMulti $TargetDir @("Studio", "tvtclipstudio.exe")
if ((Test-Path -LiteralPath $prebuiltServer) -and (-not $ForceRebuild)) {
    Copy-Item -LiteralPath $prebuiltServer -Destination $targetServer -Force
    Write-Ok "既存の dist\tvtclipstudio.exe をコピーしました。"
} elseif ($SkipBuild) {
    throw "dist\tvtclipstudio.exe が見つからず、-SkipBuild が指定されています。"
} else {
    $goCmd = Get-Command "go" -ErrorAction SilentlyContinue
    if (-not $goCmd) {
        throw "Go コンパイラが見つかりません。'winget install GoLang.Go' などで Go 1.24+ を導入してから再実行してください。"
    }
    Write-Info "Pure Go サーバー (tvtclipstudio.exe) をビルド中..."
    Push-Location (Join-PathMulti $RepoRoot @("src", "server"))
    try {
        $prevGOOS = $env:GOOS
        $prevGOARCH = $env:GOARCH
        $prevCGO = $env:CGO_ENABLED
        $env:GOOS = "windows"
        $env:GOARCH = "amd64"
        $env:CGO_ENABLED = "0"
        & go vet ./...
        if ($LASTEXITCODE -ne 0) { throw "go vet が失敗しました。" }
        & go build -trimpath -ldflags="-s -w -H=windowsgui" -o $targetServer .
        if ($LASTEXITCODE -ne 0) { throw "go build が失敗しました。" }
        Write-Ok "ビルド完了: $targetServer"
    } finally {
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        $env:CGO_ENABLED = $prevCGO
        Pop-Location
    }
}

# 2. C++ plugin build / deploy
$prebuiltPlugin = Join-PathMulti $RepoRoot @("dist", "TVTClipStudio.tvtp")
$targetPlugin   = Join-PathMulti $TargetDir @("Plugins", "TVTClipStudio.tvtp")
if ((Test-Path -LiteralPath $prebuiltPlugin) -and (-not $ForceRebuild)) {
    Copy-Item -LiteralPath $prebuiltPlugin -Destination $targetPlugin -Force
    Write-Ok "既存の dist\TVTClipStudio.tvtp をコピーしました。"
} elseif ($SkipBuild) {
    throw "dist\TVTClipStudio.tvtp が見つからず、-SkipBuild が指定されています。"
} else {
    $gxx = Get-Command "g++" -ErrorAction SilentlyContinue
    if (-not $gxx) {
        throw "MinGW-w64 g++ (64bit) が見つかりません。'winget install BrechtSanders.WinLibs.POSIX.UCRT' などで導入してから再実行してください。"
    }
    $machine = (& g++ -dumpmachine 2>$null)
    if ($machine -and ($machine -notmatch "x86_64")) {
        throw "検出された g++ ($machine) は 64bit (x86_64) ではありません。64bit MinGW-w64 を PATH に通してください。"
    }

    $localHeader = Join-PathMulti $RepoRoot @("src", "plugin", "TVTestPlugin.h")
    $tmpSdkDir = ""
    $sdkIncDir = Join-PathMulti $RepoRoot @("src", "plugin")
    try {
        if (-not (Test-Path -LiteralPath $localHeader)) {
            $allowFetch = [bool]$FetchSDK
            if (-not $allowFetch -and -not $NonInteractive) {
                Write-Host ""
                Write-WarnMsg "src\plugin\TVTestPlugin.h がローカルに見つかりません。"
                $ans = Read-Host "公式 TVTest リポジトリ (DBCTRADO/TVTest) からビルド一時フォルダへ TVTestPlugin.h を取得しますか? [Y/n]"
                if ($ans.Trim().ToLowerInvariant() -notin @("n", "no")) { $allowFetch = $true }
            }
            if (-not $allowFetch) {
                throw "src\plugin\TVTestPlugin.h が必要です。配置するか -FetchSDK を指定してください。"
            }
            $tmpSdkDir = Join-Path $env:TEMP ("tvtclip_sdk_" + [Guid]::NewGuid().ToString("N").Substring(0, 8))
            Ensure-Dir $tmpSdkDir
            Invoke-WebDownload -Url "https://raw.githubusercontent.com/DBCTRADO/TVTest/develop/src/TVTestPlugin.h" -DestPath (Join-Path $tmpSdkDir "TVTestPlugin.h")
            $sdkIncDir = $tmpSdkDir
            Write-Ok "TVTestPlugin.h をビルド一時フォルダへ取得しました。"
        }

        Write-Info "TVTest プラグイン (TVTClipStudio.tvtp x64) をビルド中..."
        Push-Location (Join-PathMulti $RepoRoot @("src", "plugin"))
        try {
            & g++ -O3 -std=c++20 -s -Wall -Wextra -Wno-unused-parameter -shared -DUNICODE -D_UNICODE -static -static-libgcc -static-libstdc++ "-I$sdkIncDir" "TVTClipStudio.cpp" -o $targetPlugin -lwinhttp -lws2_32 -lshell32 -lole32 -lshlwapi
            if ($LASTEXITCODE -ne 0) {
                throw "g++ による TVTClipStudio.tvtp ビルドが失敗しました。"
            }
        } finally {
            Pop-Location
        }
        Write-Ok "ビルド完了: $targetPlugin"
    } finally {
        if ($tmpSdkDir -and (Test-Path -LiteralPath $tmpSdkDir)) {
            Remove-Item -LiteralPath $tmpSdkDir -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

# 3. Copy launchers and INI template (static Web UI is embedded in tvtclipstudio.exe)
foreach ($bat in @("Launch_ClipStudio_Only.bat", "Stop_ClipStudio_Server.bat")) {
    $srcBat = Join-PathMulti $RepoRoot @("scripts", $bat)
    if (Test-Path -LiteralPath $srcBat) {
        Copy-Item -LiteralPath $srcBat -Destination (Join-Path $TargetDir $bat) -Force
    }
}
Write-Ok "単体起動・停止補助バッチファイルを配置しました。"

$iniExample = Join-Path $RepoRoot "TVTClipStudio.ini.example"
$iniTarget  = Join-PathMulti $TargetDir @("Plugins", "TVTClipStudio.ini")
if (Test-Path -LiteralPath $iniTarget) {
    Write-Info "既存の Plugins\TVTClipStudio.ini を保持しました。"
} else {
    Copy-Item -LiteralPath $iniExample -Destination $iniTarget -Force
    Write-Ok "テンプレートから Plugins\TVTClipStudio.ini を生成しました。"
}

# 4. External tools selection & download
$selectedTools = [System.Collections.Generic.List[string]]::new()
$ffMissing = (-not (Test-Path -LiteralPath (Join-PathMulti $TargetDir @("Tools", "ffmpeg.exe")))) -and ($null -eq (Get-Command "ffmpeg.exe" -ErrorAction SilentlyContinue))

$toolSpec = $InstallTools.Trim().ToLowerInvariant()
if ([string]::IsNullOrWhiteSpace($toolSpec) -and -not $NonInteractive) {
    Write-Host ""
    Write-Host "外部ツール (Tools\ 配下へポータブル配置) を自動導入しますか?" -ForegroundColor White
    Write-Host "  1) 推奨セット (FFmpeg未導入時 + DuckDB + gifski + Real-ESRGAN)" -ForegroundColor Gray
    Write-Host "  2) すべて (+ llama-server + Qwen3-VL-4B VLM 約2.8GB)" -ForegroundColor Gray
    Write-Host "  3) 個別指定 (カンマ区切り: ffmpeg,duckdb,gifski,esrgan,llama,vlm)" -ForegroundColor Gray
    Write-Host "  4) スキップ (後で手動配置)" -ForegroundColor Gray
    $choice = Read-Host "選択 [1-4] (既定: 1)"
    if ([string]::IsNullOrWhiteSpace($choice)) { $choice = "1" }
    switch ($choice.Trim()) {
        "1" { $toolSpec = "recommended" }
        "2" { $toolSpec = "all" }
        "3" { $toolSpec = (Read-Host "導入するツールをカンマ区切りで入力").Trim().ToLowerInvariant() }
        default { $toolSpec = "none" }
    }
} elseif ([string]::IsNullOrWhiteSpace($toolSpec)) {
    $toolSpec = "none"
}

if ($toolSpec -eq "recommended") {
    if ($ffMissing) { $selectedTools.Add("ffmpeg") }
    foreach ($t in @("duckdb", "gifski", "esrgan")) { $selectedTools.Add($t) }
} elseif ($toolSpec -eq "all") {
    if ($ffMissing) { $selectedTools.Add("ffmpeg") }
    foreach ($t in @("duckdb", "gifski", "esrgan", "llama", "vlm")) { $selectedTools.Add($t) }
} elseif ($toolSpec -ne "none" -and $toolSpec -ne "") {
    foreach ($part in ($toolSpec -split ",")) {
        $p = $part.Trim()
        if ($p -ne "" -and (-not $selectedTools.Contains($p))) {
            $selectedTools.Add($p)
        }
    }
}

if ($selectedTools.Count -gt 0) {
    $tmpToolsDir = Join-Path $env:TEMP ("tvtclip_tools_" + [Guid]::NewGuid().ToString("N").Substring(0, 8))
    Ensure-Dir $tmpToolsDir
    try {
        foreach ($tool in $selectedTools) {
            Install-SingleTool -ToolName $tool -TargetDir $TargetDir -TmpRoot $tmpToolsDir
        }
    } finally {
        if (Test-Path -LiteralPath $tmpToolsDir) {
            Remove-Item -LiteralPath $tmpToolsDir -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

# 5. Optional TVTest.ini registration
$tvtestIniPath = Join-Path $TargetDir "TVTest.ini"
if (Test-Path -LiteralPath $tvtestIniPath) {
    $doConfigIni = [bool]$ConfigureTVTestIni
    if (-not $doConfigIni -and -not $NonInteractive) {
        Write-Host ""
        $ans = Read-Host "TVTest.ini にプラグイン登録と推奨ショートカット (V/X/Shift+X/Ctrl+X/B/Z/F8/F9) を追記しますか? (自動バックアップ作成) [Y/n]"
        if ($ans.Trim().ToLowerInvariant() -notin @("n", "no")) { $doConfigIni = $true }
    }
    if ($doConfigIni) {
        Update-TVTestIniInstall $tvtestIniPath
    }
}

# 6. Optional loopback smoke verification
if ($Verify) {
    Invoke-LoopbackVerify $TargetDir
}

# 7. Diagnostics summary
$allOk = Show-Diagnostics $TargetDir
Write-Host ""
if ($allOk) {
    Write-Ok "セットアップが正常に完了しました！"
    Write-Host "  起動方法: そのまま TVTest.exe を起動し、" -ForegroundColor White
    Write-Host "  設定 -> プラグイン で TVTClipStudio が有効になっていることを確認してください。" -ForegroundColor White
} else {
    Write-WarnMsg "セットアップは終了しましたが、一部の必須項目が不足しています。"
    exit 1
}
