#define WIN32_LEAN_AND_MEAN
#define NOMINMAX
#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#include <winhttp.h>
#include <shlwapi.h>
#include <shellapi.h>

#include <algorithm>
#include <atomic>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <deque>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

// Pure-C export mode: DO NOT define TVTEST_PLUGIN_CLASS_IMPLEMENT
#include "TVTestPlugin.h"

namespace {

constexpr size_t TS_PACKET_SIZE = 188;
constexpr size_t CHUNK_PACKETS = 89240; // ~16 MB per chunk, exact multiple of 188 bytes
constexpr size_t CHUNK_BYTES = CHUNK_PACKETS * TS_PACKET_SIZE;
constexpr size_t MAX_TIME_INDEX_ENTRIES = 12000; // ~50 min at 250ms/entry
constexpr uint64_t MAX_TEMP_SNAPSHOT_TOTAL_BYTES = 12ULL * 1024ULL * 1024ULL * 1024ULL;
constexpr UINT CMD_OPEN_STUDIO = 1;
constexpr UINT CMD_OPEN_STUDIO_FULL = 2;
constexpr UINT CMD_INSTANT_CAPTURE = 3;
constexpr UINT CMD_BURST_CAPTURE = 4;
constexpr UINT CMD_QUICK_CLIP = 5;
constexpr UINT CMD_TOGGLE_MARK = 6;
constexpr UINT CMD_TOGGLE_AUTO_CAPTURE = 7;
constexpr UINT CMD_TOGGLE_AUTO_SCENE = 8;

struct PluginConfig {
    int ringBufferMB = 6144;
    int maxRewindMinutes = 30;
    int defaultDumpSeconds = 300;
    int quickClipSeconds = 30;
    int instantCaptureSeconds = 2;
    int subtitleCaptureSeconds = 12;
    int burstCaptureSeconds = 3;
    int serverPort = 48099;
    int autoStartServer = 1;
    int maxTempFiles = 10;
    int autoCaptureIntervalMs = 2000;
    int autoCaptureStopOnChannelChange = 0;
    std::wstring autoCaptureMode = L"interval";
    std::wstring instantCaptureMode = L"single";
    std::wstring tempDir;
    std::wstring studioDir;
    std::wstring pythonExe;
};

struct TimeIndexEntry {
    uint64_t totalBytes;
    ULONGLONG tickMs;
};

struct RingChunk {
    std::vector<uint8_t> data;
    size_t used = 0;
    uint64_t startTotal = 0;
    ULONGLONG startTick = 0;
    ULONGLONG endTick = 0;
};

struct RingSlice {
    struct Piece {
        std::shared_ptr<const RingChunk> chunk;
        size_t offset = 0;
        size_t length = 0;
    };
    std::vector<Piece> pieces;
    uint64_t totalBytes = 0;
    uint64_t startTotal = 0;
    uint64_t endTotal = 0;
};

struct DumpMetadata {
    std::wstring channelName;
    std::wstring eventName;
    std::wstring eventText;
    uint16_t serviceId = 0;
    uint16_t videoPid = 0;
    uint16_t audioPid = 0;
    uint16_t subtitlePid = 0;
};

enum class JobKind {
    LoadStudio,
    LoadPicker,
    InstantCapture,
    QuickClip,
    LoadMarked,
    AutoCapture,
    AutoStatusNotify
};

struct DumpJob {
    JobKind kind;
    RingSlice tsSlice;
    DumpMetadata meta;
    double trimInOffset = -1.0;
    double trimOutOffset = -1.0;
    bool autoActive = false;
    std::string autoMode = "interval";
    bool autoReset = false;
};

HINSTANCE g_hInst = nullptr;
TVTest::PluginParam* g_pParam = nullptr;
std::wstring g_dllDir;
std::wstring g_logPath;
PluginConfig g_cfg;

std::atomic<bool> g_enabled{false};
std::atomic<bool> g_streamHooked{false};
std::atomic<bool> g_shuttingDown{false};
std::atomic<bool> g_loggedFirstPacket{false};
std::atomic<bool> g_autoActive{false};
std::atomic<bool> g_autoSceneOnly{false};
std::atomic<bool> g_autoInFlight{false};
std::atomic<int> g_autoIntervalMs{2000};
std::atomic<bool> g_instantCaptureMulti{false};
std::atomic<int> g_effectiveCaptureSeconds{2};
std::mutex g_cfgMutex;
ULONGLONG g_iniLastWriteTime = 0;

std::mutex g_metaMutex;
DumpMetadata g_cachedMeta;

std::mutex g_autoMutex;
std::condition_variable g_autoCv;
std::thread g_autoThread;

// Chunked lazy ring buffer protected by SRWLOCK for ultra-low-latency TS writes
SRWLOCK g_bufLock = SRWLOCK_INIT;
std::deque<std::shared_ptr<RingChunk>> g_chunks;
std::atomic<uint64_t> g_maxRingBytes{6144ULL * 1024ULL * 1024ULL};
std::atomic<ULONGLONG> g_maxRewindMs{30ULL * 60ULL * 1000ULL};
uint64_t g_totalBytes = 0;
std::deque<TimeIndexEntry> g_timeIndex;
ULONGLONG g_lastIndexTick = 0;

// Mark-in/mark-out state (UI thread only)
bool g_markActive = false;
ULONGLONG g_markStartTickMs = 0;
uint64_t g_markStartBytes = 0;

// Background worker queue (studio loads, quick clips, notifications)
std::mutex g_jobMutex;
std::condition_variable g_jobCv;
std::deque<DumpJob> g_jobQueue;
std::thread g_workerThread;

// Dedicated bounded capture worker pool (instant & auto captures)
constexpr size_t MAX_CAPTURE_QUEUE = 16;
constexpr int CAPTURE_WORKER_COUNT = 3;
std::mutex g_captureMutex;
std::condition_variable g_captureCv;
std::deque<DumpJob> g_captureQueue;
std::vector<std::thread> g_captureThreads;
std::atomic<ULONGLONG> g_lastServerHealthyMs{0};

std::mutex g_logMutex;
HANDLE g_slotMutex = nullptr;
int g_instanceId = 1;
int g_instancePort = 48099;
std::mutex g_serverProcMutex;
HANDLE g_serverProcess = nullptr;
DWORD g_serverPid = 0;
bool g_clientRegistered = false;

void AllocateInstanceSlot() {
    for (int slot = 0; slot < 16; ++slot) {
        std::wstring mtxName = L"Local\\TVTClipStudio_Slot_" + std::to_wstring(slot);
        HANDLE hMtx = CreateMutexW(nullptr, FALSE, mtxName.c_str());
        if (hMtx && GetLastError() != ERROR_ALREADY_EXISTS) {
            g_slotMutex = hMtx;
            g_instanceId = slot + 1;
            g_instancePort = g_cfg.serverPort;
            return;
        } else if (hMtx) {
            CloseHandle(hMtx);
        }
    }
    g_instanceId = 1;
    g_instancePort = g_cfg.serverPort;
}

std::wstring CombineAndCanonicalize(const std::wstring& baseDir, const std::wstring& relOrAbs) {
    if (relOrAbs.empty()) return baseDir;
    wchar_t combined[MAX_PATH * 2]{};
    if (relOrAbs.size() >= 2 && (relOrAbs[1] == L':' || (relOrAbs[0] == L'\\' && relOrAbs[1] == L'\\'))) {
        wcsncpy_s(combined, relOrAbs.c_str(), _TRUNCATE);
    } else {
        _snwprintf_s(combined, _TRUNCATE, L"%s\\%s", baseDir.c_str(), relOrAbs.c_str());
    }
    wchar_t full[MAX_PATH * 2]{};
    DWORD n = GetFullPathNameW(combined, MAX_PATH * 2, full, nullptr);
    if (n > 0 && n < MAX_PATH * 2) return std::wstring(full);
    return std::wstring(combined);
}

void EnsureDirectoryRecursive(const std::wstring& dir) {
    if (dir.empty()) return;
    if (CreateDirectoryW(dir.c_str(), nullptr) || GetLastError() == ERROR_ALREADY_EXISTS) return;
    size_t pos = 0;
    if (dir.size() >= 2 && dir[1] == L':') pos = 3;
    else if (dir.size() >= 2 && dir[0] == L'\\' && dir[1] == L'\\') {
        pos = dir.find(L'\\', 2);
        if (pos != std::wstring::npos) pos = dir.find(L'\\', pos + 1);
        if (pos == std::wstring::npos) return;
        ++pos;
    }
    while (pos <= dir.size()) {
        size_t next = dir.find_first_of(L"\\/", pos);
        std::wstring sub = (next == std::wstring::npos) ? dir : dir.substr(0, next);
        if (!sub.empty()) CreateDirectoryW(sub.c_str(), nullptr);
        if (next == std::wstring::npos) break;
        pos = next + 1;
    }
}

std::wstring GetCurrentTempDir() {
    std::wstring iniPath = g_dllDir + L"\\TVTClipStudio.ini";
    wchar_t buf[MAX_PATH * 2]{};
    GetPrivateProfileStringW(L"Settings", L"TempDir", L"", buf, MAX_PATH * 2, iniPath.c_str());
    std::wstring resolved = (buf[0] != L'\0') ? CombineAndCanonicalize(g_dllDir, buf) : g_cfg.tempDir;
    if (resolved.empty()) resolved = g_cfg.tempDir;
    EnsureDirectoryRecursive(resolved);
    DWORD attr = GetFileAttributesW(resolved.c_str());
    if (attr != INVALID_FILE_ATTRIBUTES && (attr & FILE_ATTRIBUTE_DIRECTORY)) {
        return resolved;
    }
    EnsureDirectoryRecursive(g_cfg.tempDir);
    return g_cfg.tempDir;
}

void WriteLog(const wchar_t* level, const std::wstring& msg) {
    SYSTEMTIME st{};
    GetLocalTime(&st);
    wchar_t line[2048]{};
    _snwprintf_s(line, _TRUNCATE, L"[%04d-%02d-%02d %02d:%02d:%02d.%03d] [#%d] [%s] %s\r\n",
                 st.wYear, st.wMonth, st.wDay, st.wHour, st.wMinute, st.wSecond, st.wMilliseconds,
                 g_instanceId, level, msg.c_str());

    if (!g_logPath.empty()) {
        std::lock_guard<std::mutex> lk(g_logMutex);
        HANDLE h = CreateFileW(g_logPath.c_str(), FILE_APPEND_DATA, FILE_SHARE_READ | FILE_SHARE_WRITE,
                               nullptr, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr);
        if (h != INVALID_HANDLE_VALUE) {
            int utf8Len = WideCharToMultiByte(CP_UTF8, 0, line, -1, nullptr, 0, nullptr, nullptr);
            if (utf8Len > 1) {
                std::string utf8(utf8Len - 1, '\0');
                WideCharToMultiByte(CP_UTF8, 0, line, -1, utf8.data(), utf8Len, nullptr, nullptr);
                DWORD written = 0;
                WriteFile(h, utf8.data(), static_cast<DWORD>(utf8.size()), &written, nullptr);
            }
            CloseHandle(h);
        }
    }
}

std::string WideToUtf8(const std::wstring& ws) {
    if (ws.empty()) return {};
    int len = WideCharToMultiByte(CP_UTF8, 0, ws.c_str(), static_cast<int>(ws.size()), nullptr, 0, nullptr, nullptr);
    if (len <= 0) return {};
    std::string out(len, '\0');
    WideCharToMultiByte(CP_UTF8, 0, ws.c_str(), static_cast<int>(ws.size()), out.data(), len, nullptr, nullptr);
    return out;
}

std::string JsonEscape(const std::string& s) {
    std::string out;
    out.reserve(s.size() + 16);
    for (unsigned char c : s) {
        switch (c) {
            case '\"': out += "\\\""; break;
            case '\\': out += "\\\\"; break;
            case '\b': out += "\\b"; break;
            case '\f': out += "\\f"; break;
            case '\n': out += "\\n"; break;
            case '\r': out += "\\r"; break;
            case '\t': out += "\\t"; break;
            default:
                if (c < 0x20) {
                    char buf[8];
                    snprintf(buf, sizeof(buf), "\\u%04x", c);
                    out += buf;
                } else {
                    out.push_back(static_cast<char>(c));
                }
                break;
        }
    }
    return out;
}

std::string Base64Encode(const std::string& in) {
    static constexpr char tbl[] = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    std::string out;
    out.reserve(((in.size() + 2) / 3) * 4);
    int val = 0, valb = -6;
    for (unsigned char c : in) {
        val = (val << 8) + c;
        valb += 8;
        while (valb >= 0) {
            out.push_back(tbl[(val >> valb) & 0x3F]);
            valb -= 6;
        }
    }
    if (valb > -6) out.push_back(tbl[((val << 8) >> (valb + 8)) & 0x3F]);
    while (out.size() % 4) out.push_back('=');
    return out;
}

bool InstantCaptureNeedsSubtitles(const std::wstring& mode) {
    size_t start = 0;
    size_t end = mode.size();
    while (start < end && (mode[start] == L' ' || mode[start] == L'\t' || mode[start] == L'\r' || mode[start] == L'\n')) ++start;
    while (end > start && (mode[end - 1] == L' ' || mode[end - 1] == L'\t' || mode[end - 1] == L'\r' || mode[end - 1] == L'\n')) --end;
    std::wstring norm;
    norm.reserve(end - start);
    for (size_t i = start; i < end; ++i) {
        wchar_t ch = mode[i];
        if (ch >= L'A' && ch <= L'Z') ch = static_cast<wchar_t>(ch - L'A' + L'a');
        norm.push_back(ch);
    }
    return norm == L"with_sub" || norm == L"with_sub_nico";
}

int EffectiveInstantCaptureSeconds(const PluginConfig& cfg) {
    if (InstantCaptureNeedsSubtitles(cfg.instantCaptureMode)) {
        return std::max(cfg.instantCaptureSeconds, cfg.subtitleCaptureSeconds);
    }
    return cfg.instantCaptureSeconds;
}

int EffectiveAutoCaptureSeconds(const PluginConfig& cfg) {
    return EffectiveInstantCaptureSeconds(cfg);
}

DWORD EffectiveCaptureTimeoutMs(bool /*isAuto*/) {
    return g_instantCaptureMulti.load() ? 25000 : 15000;
}

ULONGLONG QueryIniLastWriteTime(const std::wstring& iniPath) {
    WIN32_FILE_ATTRIBUTE_DATA fad{};
    if (!GetFileAttributesExW(iniPath.c_str(), GetFileExInfoStandard, &fad)) {
        return 0;
    }
    ULARGE_INTEGER uli{};
    uli.LowPart = fad.ftLastWriteTime.dwLowDateTime;
    uli.HighPart = fad.ftLastWriteTime.dwHighDateTime;
    return uli.QuadPart;
}

void ApplyConfigToAtomics() {
    uint64_t mb = static_cast<uint64_t>(std::clamp(g_cfg.ringBufferMB, 64, 8192));
    uint64_t minBytes = static_cast<uint64_t>(CHUNK_BYTES) * 2ULL;
    g_maxRingBytes.store(std::max<uint64_t>(minBytes, mb * 1024ULL * 1024ULL));
    g_maxRewindMs.store(static_cast<ULONGLONG>(std::clamp(g_cfg.maxRewindMinutes, 1, 30)) * 60ULL * 1000ULL);
    g_autoIntervalMs.store(std::clamp(g_cfg.autoCaptureIntervalMs, 500, 60000));
    g_instantCaptureMulti.store(InstantCaptureNeedsSubtitles(g_cfg.instantCaptureMode));
    g_effectiveCaptureSeconds.store(EffectiveAutoCaptureSeconds(g_cfg));
}

void ReloadDynamicConfig() {
    std::lock_guard<std::mutex> lk(g_cfgMutex);
    if (g_dllDir.empty()) return;
    std::wstring iniPath = g_dllDir + L"\\TVTClipStudio.ini";
    g_cfg.ringBufferMB = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"RingBufferMB", 6144, iniPath.c_str()), 64, 8192);
    g_cfg.maxRewindMinutes = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"MaxRewindMinutes", 30, iniPath.c_str()), 1, 30);
    g_cfg.defaultDumpSeconds = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"DefaultDumpSeconds", 300, iniPath.c_str()), 5, 1800);
    g_cfg.quickClipSeconds = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"QuickClipSeconds", 30, iniPath.c_str()), 3, 1800);
    g_cfg.instantCaptureSeconds = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"InstantCaptureSeconds", 2, iniPath.c_str()), 1, 30);
    g_cfg.subtitleCaptureSeconds = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"SubtitleCaptureSeconds", 12, iniPath.c_str()), 2, 30);
    g_cfg.burstCaptureSeconds = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"BurstCaptureSeconds", 3, iniPath.c_str()), 1, 30);
    g_cfg.maxTempFiles = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"MaxTempFiles", 10, iniPath.c_str()), 2, 100);
    g_cfg.autoCaptureIntervalMs = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"AutoCaptureIntervalMs", 2000, iniPath.c_str()), 500, 60000);
    wchar_t icBuf[64]{};
    GetPrivateProfileStringW(L"Settings", L"InstantCaptureMode", L"single", icBuf, 64, iniPath.c_str());
    g_cfg.instantCaptureMode = icBuf;
    g_iniLastWriteTime = QueryIniLastWriteTime(iniPath);
    ApplyConfigToAtomics();
}

void ReloadDynamicConfigIfChanged() {
    std::wstring dllDir;
    ULONGLONG lastWrite = 0;
    {
        std::lock_guard<std::mutex> lk(g_cfgMutex);
        dllDir = g_dllDir;
        lastWrite = g_iniLastWriteTime;
    }
    if (dllDir.empty()) return;
    std::wstring iniPath = dllDir + L"\\TVTClipStudio.ini";
    ULONGLONG curWrite = QueryIniLastWriteTime(iniPath);
    if (curWrite == 0 || curWrite != lastWrite) {
        ReloadDynamicConfig();
    }
}

void LoadConfig() {
    wchar_t dllPath[MAX_PATH]{};
    GetModuleFileNameW(g_hInst, dllPath, MAX_PATH);
    std::wstring fullPath(dllPath);
    size_t slash = fullPath.find_last_of(L"\\/");
    g_dllDir = (slash != std::wstring::npos) ? fullPath.substr(0, slash) : L".";

    ReloadDynamicConfig();

    std::wstring iniPath = g_dllDir + L"\\TVTClipStudio.ini";
    g_cfg.serverPort = std::clamp<int>(GetPrivateProfileIntW(L"Settings", L"ServerPort", 48099, iniPath.c_str()), 1024, 65535);
    g_cfg.autoStartServer = GetPrivateProfileIntW(L"Settings", L"AutoStartServer", 1, iniPath.c_str()) != 0 ? 1 : 0;
    g_cfg.autoCaptureStopOnChannelChange = GetPrivateProfileIntW(L"Settings", L"AutoCaptureStopOnChannelChange", 0, iniPath.c_str()) != 0 ? 1 : 0;

    wchar_t buf[MAX_PATH]{};
    GetPrivateProfileStringW(L"Settings", L"AutoCaptureMode", L"interval", buf, MAX_PATH, iniPath.c_str());
    g_cfg.autoCaptureMode = buf;

    GetPrivateProfileStringW(L"Settings", L"TempDir", L"..\\Temp", buf, MAX_PATH, iniPath.c_str());
    g_cfg.tempDir = CombineAndCanonicalize(g_dllDir, buf);
    CreateDirectoryW(g_cfg.tempDir.c_str(), nullptr);

    g_cfg.studioDir = CombineAndCanonicalize(g_dllDir, L"..\\Studio");

    GetPrivateProfileStringW(L"Settings", L"PythonExe", L"", buf, MAX_PATH, iniPath.c_str());
    g_cfg.pythonExe = buf;

    g_logPath = g_cfg.tempDir + L"\\TVTClipStudio_plugin.log";
}

void InitRingBuffer() {
    ApplyConfigToAtomics();
    AcquireSRWLockExclusive(&g_bufLock);
    g_chunks.clear();
    g_totalBytes = 0;
    g_timeIndex.clear();
    g_lastIndexTick = 0;
    ReleaseSRWLockExclusive(&g_bufLock);
}

void ClearRingBuffer() {
    AcquireSRWLockExclusive(&g_bufLock);
    g_chunks.clear();
    g_totalBytes = 0;
    g_timeIndex.clear();
    g_lastIndexTick = 0;
    ReleaseSRWLockExclusive(&g_bufLock);
    g_loggedFirstPacket.store(false);
    g_markActive = false;
}

std::shared_ptr<RingChunk> EnsureTailChunkUnderLock(ULONGLONG now) {
    if (!g_chunks.empty() && g_chunks.back()->used + TS_PACKET_SIZE <= CHUNK_BYTES) {
        return g_chunks.back();
    }

    uint64_t maxBytes = g_maxRingBytes.load();
    ULONGLONG maxAgeMs = g_maxRewindMs.load() + 5000ULL;
    std::vector<uint8_t> recycledData;

    while (g_chunks.size() > 1) {
        uint64_t allocBytes = static_cast<uint64_t>(g_chunks.size()) * CHUNK_BYTES;
        bool overBytes = (allocBytes >= maxBytes);
        bool overTime = (now > g_chunks.front()->endTick) && ((now - g_chunks.front()->endTick) > maxAgeMs);
        if (!overBytes && !overTime) {
            break;
        }
        auto front = std::move(g_chunks.front());
        g_chunks.pop_front();
        if (recycledData.empty() && front.use_count() == 1 && front->data.size() == CHUNK_BYTES) {
            recycledData = std::move(front->data);
        }
    }

    auto next = std::make_shared<RingChunk>();
    if (!recycledData.empty()) {
        next->data = std::move(recycledData);
    } else {
        next->data.resize(CHUNK_BYTES);
    }
    next->used = 0;
    next->startTotal = g_totalBytes;
    next->startTick = now;
    next->endTick = now;
    g_chunks.push_back(next);

    uint64_t oldestTotal = g_chunks.front()->startTotal;
    while (!g_timeIndex.empty() && g_timeIndex.front().totalBytes < oldestTotal) {
        g_timeIndex.pop_front();
    }
    return next;
}

BOOL CALLBACK StreamCallback(BYTE* pData, void* /*pClientData*/) {
    if (!pData || pData[0] != 0x47) {
        return TRUE;
    }
    ULONGLONG now = GetTickCount64();
    AcquireSRWLockExclusive(&g_bufLock);
    std::shared_ptr<RingChunk> tail = EnsureTailChunkUnderLock(now);
    std::memcpy(tail->data.data() + tail->used, pData, TS_PACKET_SIZE);
    tail->used += TS_PACKET_SIZE;
    tail->endTick = now;
    g_totalBytes += TS_PACKET_SIZE;
    if (now - g_lastIndexTick >= 250) {
        g_lastIndexTick = now;
        g_timeIndex.push_back({g_totalBytes, now});
        while (g_timeIndex.size() > MAX_TIME_INDEX_ENTRIES) {
            g_timeIndex.pop_front();
        }
    }
    ReleaseSRWLockExclusive(&g_bufLock);
    if (!g_loggedFirstPacket.exchange(true)) {
        WriteLog(L"INFO", L"First live TS packet received.");
    }
    return TRUE;
}

void UpdateStreamHook(bool enable) {
    if (!g_pParam) return;
    if (enable && !g_streamHooked.load()) {
        if (TVTest::MsgSetStreamCallback(g_pParam, TVTest::STREAM_CALLBACK_NONE, StreamCallback, nullptr)) {
            g_streamHooked.store(true);
            WriteLog(L"INFO", L"StreamCallback attached.");
        } else {
            WriteLog(L"ERROR", L"Failed to attach StreamCallback.");
        }
    } else if (!enable && g_streamHooked.load()) {
        TVTest::MsgSetStreamCallback(g_pParam, TVTest::STREAM_CALLBACK_REMOVE, StreamCallback, nullptr);
        g_streamHooked.store(false);
        WriteLog(L"INFO", L"StreamCallback removed.");
    }
}

void AlignSliceStartToPat(RingSlice& slice) {
    if (slice.totalBytes < TS_PACKET_SIZE) return;
    uint64_t scanLimit = std::min<uint64_t>(slice.totalBytes, 8ULL * 1024ULL * 1024ULL);
    uint64_t scanned = 0;
    size_t patPieceIdx = 0;
    size_t patLocalOff = 0;
    bool foundPat = false;

    for (size_t pi = 0; pi < slice.pieces.size() && scanned < scanLimit && !foundPat; ++pi) {
        const auto& pc = slice.pieces[pi];
        const uint8_t* ptr = pc.chunk->data.data() + pc.offset;
        size_t limit = pc.length;
        for (size_t i = 0; i + TS_PACKET_SIZE <= limit && scanned + i < scanLimit; i += TS_PACKET_SIZE) {
            if (ptr[i] == 0x47) {
                uint16_t pid = (static_cast<uint16_t>(ptr[i + 1] & 0x1F) << 8) | ptr[i + 2];
                if (pid == 0x0000) {
                    uint64_t skip = scanned + i;
                    if (skip > 0 && slice.totalBytes - skip >= TS_PACKET_SIZE * 100) {
                        patPieceIdx = pi;
                        patLocalOff = i;
                        foundPat = true;
                    }
                    break;
                }
            }
        }
        scanned += limit;
    }

    if (foundPat) {
        uint64_t dropped = 0;
        for (size_t i = 0; i < patPieceIdx; ++i) {
            dropped += slice.pieces[i].length;
        }
        dropped += patLocalOff;
        if (patPieceIdx > 0) {
            slice.pieces.erase(slice.pieces.begin(), slice.pieces.begin() + static_cast<ptrdiff_t>(patPieceIdx));
        }
        slice.pieces[0].offset += patLocalOff;
        slice.pieces[0].length -= patLocalOff;
        slice.totalBytes -= dropped;
        slice.startTotal += dropped;
    }
}

RingSlice BuildSliceUnderLock(uint64_t startTotal, uint64_t endTotal) {
    RingSlice slice;
    if (g_chunks.empty() || endTotal <= startTotal) {
        return slice;
    }
    slice.startTotal = startTotal;
    slice.endTotal = endTotal;
    for (const auto& c : g_chunks) {
        uint64_t cStart = c->startTotal;
        uint64_t cEnd = cStart + static_cast<uint64_t>(c->used);
        if (cEnd <= startTotal || cStart >= endTotal) {
            continue;
        }
        uint64_t overlapStart = std::max(startTotal, cStart);
        uint64_t overlapEnd = std::min(endTotal, cEnd);
        size_t off = static_cast<size_t>(overlapStart - cStart);
        size_t len = static_cast<size_t>(overlapEnd - overlapStart);
        len = (len / TS_PACKET_SIZE) * TS_PACKET_SIZE;
        if (len > 0) {
            slice.pieces.push_back({c, off, len});
            slice.totalBytes += len;
        }
    }
    return slice;
}

RingSlice ExtractRingSliceByDuration(int seconds) {
    RingSlice slice;
    AcquireSRWLockExclusive(&g_bufLock);
    if (g_chunks.empty() || g_totalBytes == 0) {
        ReleaseSRWLockExclusive(&g_bufLock);
        return slice;
    }

    uint64_t oldestTotal = g_chunks.front()->startTotal;
    uint64_t available = g_totalBytes - oldestTotal;
    uint64_t startTotal = oldestTotal;
    ULONGLONG now = GetTickCount64();

    if (!g_timeIndex.empty()) {
        int effSeconds = seconds;
        if (effSeconds <= 0) {
            // Full buffer still honors MaxRewindMinutes window
            effSeconds = static_cast<int>(g_maxRewindMs.load() / 1000ULL);
        }
        ULONGLONG spanMs = static_cast<ULONGLONG>(std::max(1, effSeconds)) * 1000ULL;
        ULONGLONG targetTick = (now > spanMs) ? (now - spanMs) : 0ULL;
        for (const auto& entry : g_timeIndex) {
            if (entry.tickMs >= targetTick) {
                startTotal = std::max<uint64_t>(oldestTotal, entry.totalBytes);
                break;
            }
        }
        if (seconds > 0 && g_timeIndex.back().tickMs < targetTick) {
            uint64_t fallbackBytes = std::min<uint64_t>(available, 4ULL * 1024ULL * 1024ULL);
            startTotal = g_totalBytes - fallbackBytes;
        }
    }

    startTotal = (startTotal / TS_PACKET_SIZE) * TS_PACKET_SIZE;
    if (startTotal < oldestTotal) startTotal = oldestTotal;
    slice = BuildSliceUnderLock(startTotal, g_totalBytes);
    ReleaseSRWLockExclusive(&g_bufLock);

    AlignSliceStartToPat(slice);
    return slice;
}

RingSlice ExtractRingSliceByBytes(uint64_t reqStartTotal) {
    RingSlice slice;
    AcquireSRWLockExclusive(&g_bufLock);
    if (g_chunks.empty() || g_totalBytes == 0) {
        ReleaseSRWLockExclusive(&g_bufLock);
        return slice;
    }
    uint64_t oldestTotal = g_chunks.front()->startTotal;
    uint64_t startTotal = std::max<uint64_t>(oldestTotal, reqStartTotal);
    startTotal = (startTotal / TS_PACKET_SIZE) * TS_PACKET_SIZE;
    slice = BuildSliceUnderLock(startTotal, g_totalBytes);
    ReleaseSRWLockExclusive(&g_bufLock);

    AlignSliceStartToPat(slice);
    return slice;
}

std::vector<uint8_t> FlattenSlice(const RingSlice& slice) {
    std::vector<uint8_t> out;
    out.resize(static_cast<size_t>(slice.totalBytes));
    size_t pos = 0;
    for (const auto& pc : slice.pieces) {
        std::memcpy(out.data() + pos, pc.chunk->data.data() + pc.offset, pc.length);
        pos += pc.length;
    }
    return out;
}

DumpMetadata CollectMetadata() {
    DumpMetadata meta;
    if (!g_pParam) return meta;

    TVTest::ChannelInfo ch{};
    ch.Size = sizeof(ch);
    if (TVTest::MsgGetCurrentChannelInfo(g_pParam, &ch)) {
        meta.channelName = ch.szChannelName;
    }

    int svcIdx = TVTest::MsgGetService(g_pParam);
    if (svcIdx >= 0) {
        TVTest::ServiceInfo svc{};
        svc.Size = sizeof(svc);
        if (TVTest::MsgGetServiceInfo(g_pParam, svcIdx, &svc)) {
            meta.serviceId = svc.ServiceID;
            meta.videoPid = svc.VideoPID;
            if (svc.NumAudioPIDs > 0) meta.audioPid = svc.AudioPID[0];
            meta.subtitlePid = svc.SubtitlePID;
            if (meta.channelName.empty()) {
                meta.channelName = svc.szServiceName;
            }
        }
    }

    wchar_t evName[256]{};
    wchar_t evText[512]{};
    TVTest::ProgramInfo prog{};
    prog.Size = sizeof(prog);
    prog.pszEventName = evName;
    prog.MaxEventName = 256;
    prog.pszEventText = evText;
    prog.MaxEventText = 512;
    if (TVTest::MsgGetCurrentProgramInfo(g_pParam, &prog)) {
        meta.eventName = evName;
        meta.eventText = evText;
    }
    return meta;
}

void PruneOldSnapshots() {
    std::wstring curTemp = GetCurrentTempDir();
    std::wstring pattern = curTemp + L"\\snap_*.ts";
    WIN32_FIND_DATAW fd{};
    HANDLE hFind = FindFirstFileW(pattern.c_str(), &fd);
    if (hFind == INVALID_HANDLE_VALUE) return;

    struct FileEntry {
        std::wstring name;
        FILETIME ft;
        uint64_t bytes;
    };
    std::vector<FileEntry> files;
    uint64_t totalBytes = 0;
    do {
        if (!(fd.dwFileAttributes & FILE_ATTRIBUTE_DIRECTORY)) {
            uint64_t sz = (static_cast<uint64_t>(fd.nFileSizeHigh) << 32) | static_cast<uint64_t>(fd.nFileSizeLow);
            files.push_back({fd.cFileName, fd.ftLastWriteTime, sz});
            totalBytes += sz;
        }
    } while (FindNextFileW(hFind, &fd));
    FindClose(hFind);

    if (files.size() <= 1) return;
    std::sort(files.begin(), files.end(), [](const FileEntry& a, const FileEntry& b) {
        return CompareFileTime(&a.ft, &b.ft) < 0;
    });

    int remaining = static_cast<int>(files.size());
    for (size_t i = 0; i + 1 < files.size(); ++i) {
        if (remaining <= g_cfg.maxTempFiles && totalBytes <= MAX_TEMP_SNAPSHOT_TOTAL_BYTES) {
            break;
        }
        std::wstring p = curTemp + L"\\" + files[i].name;
        if (DeleteFileW(p.c_str())) {
            --remaining;
            if (totalBytes >= files[i].bytes) totalBytes -= files[i].bytes;
            else totalBytes = 0;
        }
    }
}

std::wstring WriteSnapshotSlice(const RingSlice& slice) {
    if (slice.totalBytes == 0 || slice.pieces.empty()) return {};
    std::wstring curTemp = GetCurrentTempDir();
    SYSTEMTIME st{};
    GetLocalTime(&st);
    wchar_t fname[128]{};
    _snwprintf_s(fname, _TRUNCATE, L"snap_%04d%02d%02d_%02d%02d%02d_%03d_p%lu.ts",
                 st.wYear, st.wMonth, st.wDay, st.wHour, st.wMinute, st.wSecond, st.wMilliseconds,
                 static_cast<unsigned long>(GetCurrentProcessId()));
    std::wstring fullPath = curTemp + L"\\" + fname;

    HANDLE h = CreateFileW(fullPath.c_str(), GENERIC_WRITE, FILE_SHARE_READ, nullptr, CREATE_ALWAYS,
                           FILE_ATTRIBUTE_NORMAL | FILE_FLAG_SEQUENTIAL_SCAN, nullptr);
    if (h == INVALID_HANDLE_VALUE) return {};

    for (const auto& pc : slice.pieces) {
        size_t pos = 0;
        while (pos < pc.length) {
            DWORD chunk = static_cast<DWORD>(std::min<size_t>(pc.length - pos, 4 * 1024 * 1024));
            DWORD written = 0;
            if (!WriteFile(h, pc.chunk->data.data() + pc.offset + pos, chunk, &written, nullptr) || written == 0) {
                CloseHandle(h);
                DeleteFileW(fullPath.c_str());
                return {};
            }
            pos += written;
        }
    }
    CloseHandle(h);
    PruneOldSnapshots();
    return fullPath;
}

bool HttpRequest(const wchar_t* verb, const wchar_t* path, const std::string& jsonBody, DWORD timeoutMs = 4000) {
    HINTERNET hSession = WinHttpOpen(L"TVTClipStudio/1.0", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!hSession) return false;
    WinHttpSetTimeouts(hSession, 1500, 1500, timeoutMs, timeoutMs);

    HINTERNET hConnect = WinHttpConnect(hSession, L"127.0.0.1", static_cast<INTERNET_PORT>(g_instancePort), 0);
    if (!hConnect) {
        WinHttpCloseHandle(hSession);
        return false;
    }

    HINTERNET hReq = WinHttpOpenRequest(hConnect, verb, path, nullptr, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
    if (!hReq) {
        WinHttpCloseHandle(hConnect);
        WinHttpCloseHandle(hSession);
        return false;
    }

    const wchar_t* headers = jsonBody.empty() ? WINHTTP_NO_ADDITIONAL_HEADERS : L"Content-Type: application/json; charset=utf-8\r\n";
    BOOL sent = WinHttpSendRequest(
        hReq,
        headers,
        jsonBody.empty() ? 0 : static_cast<DWORD>(-1L),
        jsonBody.empty() ? WINHTTP_NO_REQUEST_DATA : const_cast<char*>(jsonBody.data()),
        static_cast<DWORD>(jsonBody.size()),
        static_cast<DWORD>(jsonBody.size()),
        0);

    bool ok = false;
    if (sent && WinHttpReceiveResponse(hReq, nullptr)) {
        DWORD statusCode = 0;
        DWORD size = sizeof(statusCode);
        if (WinHttpQueryHeaders(hReq, WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
                                WINHTTP_HEADER_NAME_BY_INDEX, &statusCode, &size, WINHTTP_NO_HEADER_INDEX)) {
            ok = (statusCode >= 200 && statusCode < 300);
        }
    }

    WinHttpCloseHandle(hReq);
    WinHttpCloseHandle(hConnect);
    WinHttpCloseHandle(hSession);
    return ok;
}

std::wstring ResolvePythonExe() {
    auto tryPair = [](const std::wstring& py) -> std::wstring {
        if (py.empty()) return {};
        // Prefer pythonw.exe next to python.exe so no console window flashes
        size_t pos = py.rfind(L"python.exe");
        if (pos != std::wstring::npos) {
            std::wstring pyw = py.substr(0, pos) + L"pythonw.exe";
            if (GetFileAttributesW(pyw.c_str()) != INVALID_FILE_ATTRIBUTES) return pyw;
        }
        if (GetFileAttributesW(py.c_str()) != INVALID_FILE_ATTRIBUTES) return py;
        return {};
    };

    if (!g_cfg.pythonExe.empty()) {
        std::wstring res = tryPair(g_cfg.pythonExe);
        if (!res.empty()) return res;
    }

    wchar_t found[MAX_PATH]{};
    if (SearchPathW(nullptr, L"pythonw.exe", nullptr, MAX_PATH, found, nullptr) > 0) {
        return std::wstring(found);
    }
    if (SearchPathW(nullptr, L"python.exe", nullptr, MAX_PATH, found, nullptr) > 0) {
        return std::wstring(found);
    }
    return L"pythonw.exe";
}

void RegisterClientWithServer() {
    if (g_clientRegistered) return;
    std::string body = "{\"pid\":" + std::to_string(GetCurrentProcessId()) +
                       ",\"instanceId\":" + std::to_string(g_instanceId) + "}";
    if (HttpRequest(L"POST", L"/api/clients/register", body, 1500)) {
        g_clientRegistered = true;
    }
}

bool EnsureServerRunning() {
    std::lock_guard<std::mutex> lk(g_serverProcMutex);
    bool ownedAlive = (g_serverProcess != nullptr && WaitForSingleObject(g_serverProcess, 0) == WAIT_TIMEOUT);
    if (HttpRequest(L"GET", L"/api/health", "", ownedAlive ? 800 : 500)) {
        g_lastServerHealthyMs.store(GetTickCount64());
        RegisterClientWithServer();
        return true;
    }
    if (g_serverProcess != nullptr && !ownedAlive) {
        CloseHandle(g_serverProcess);
        g_serverProcess = nullptr;
        g_serverPid = 0;
    }
    if (!g_cfg.autoStartServer) {
        WriteLog(L"WARN", L"Server is not running and AutoStartServer=0.");
        return false;
    }

    HANDLE hStartMtx = CreateMutexW(nullptr, FALSE, L"Local\\TVTClipStudio_ServerStart");
    if (hStartMtx) {
        WaitForSingleObject(hStartMtx, 12000);
    }
    struct MtxGuard {
        HANDLE h;
        ~MtxGuard() {
            if (h) {
                ReleaseMutex(h);
                CloseHandle(h);
            }
        }
    } mtxGuard{hStartMtx};

    if (HttpRequest(L"GET", L"/api/health", "", 500)) {
        g_lastServerHealthyMs.store(GetTickCount64());
        RegisterClientWithServer();
        return true;
    }

    std::wstring cmdLine;
    std::wstring serverExe = g_cfg.studioDir + L"\\tvtclipstudio.exe";
    if (GetFileAttributesW(serverExe.c_str()) != INVALID_FILE_ATTRIBUTES) {
        cmdLine = L"\"" + serverExe + L"\" --port " + std::to_wstring(g_instancePort);
    } else {
        std::wstring serverPy = g_cfg.studioDir + L"\\server.py";
        if (GetFileAttributesW(serverPy.c_str()) == INVALID_FILE_ATTRIBUTES) {
            WriteLog(L"ERROR", L"Studio\\tvtclipstudio.exe and server.py not found.");
            return false;
        }
        std::wstring pyExe = ResolvePythonExe();
        cmdLine = L"\"" + pyExe + L"\" \"" + serverPy + L"\" --port " + std::to_wstring(g_instancePort) +
                  L" --instance " + std::to_wstring(g_instanceId) + L" --warm-ai";
    }
    std::vector<wchar_t> cmdBuf(cmdLine.begin(), cmdLine.end());
    cmdBuf.push_back(L'\0');

    STARTUPINFOW si{};
    si.cb = sizeof(si);
    si.dwFlags = STARTF_USESHOWWINDOW;
    si.wShowWindow = SW_HIDE;
    PROCESS_INFORMATION pi{};

    WriteLog(L"INFO", L"Starting shared ClipStudio backend: " + cmdLine);
    if (!CreateProcessW(nullptr, cmdBuf.data(), nullptr, nullptr, FALSE,
                        CREATE_NO_WINDOW | DETACHED_PROCESS, nullptr,
                        g_cfg.studioDir.c_str(), &si, &pi)) {
        WriteLog(L"ERROR", L"CreateProcessW failed for ClipStudio backend");
        return false;
    }
    CloseHandle(pi.hThread);
    g_serverProcess = pi.hProcess;
    g_serverPid = pi.dwProcessId;

    for (int i = 0; i < 60; ++i) {
        if (g_shuttingDown.load()) return false;
        if (HttpRequest(L"GET", L"/api/health", "", 600)) {
            g_lastServerHealthyMs.store(GetTickCount64());
            RegisterClientWithServer();
            WriteLog(L"INFO", L"ClipStudio backend is ready (PID=" + std::to_wstring(g_serverPid) + L").");
            return true;
        }
        Sleep(100);
    }
    WriteLog(L"ERROR", L"Timed out waiting for ClipStudio backend /api/health.");
    return false;
}

void UnregisterClientFromServer() {
    std::lock_guard<std::mutex> lk(g_serverProcMutex);
    g_lastServerHealthyMs.store(0);
    std::string body = "{\"pid\":" + std::to_string(GetCurrentProcessId()) + "}";
    HttpRequest(L"POST", L"/api/clients/unregister", body, 1500);
    g_clientRegistered = false;
    if (g_serverProcess) {
        CloseHandle(g_serverProcess);
        g_serverProcess = nullptr;
        g_serverPid = 0;
    }
}

bool HttpPostBinary(const wchar_t* path, const std::vector<uint8_t>& body, const std::string& metaJson, DWORD timeoutMs = 15000) {
    HINTERNET hSession = WinHttpOpen(L"TVTClipStudio/1.0", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
    if (!hSession) return false;
    WinHttpSetTimeouts(hSession, 1500, 1500, timeoutMs, timeoutMs);

    HINTERNET hConnect = WinHttpConnect(hSession, L"127.0.0.1", static_cast<INTERNET_PORT>(g_instancePort), 0);
    if (!hConnect) {
        WinHttpCloseHandle(hSession);
        return false;
    }

    HINTERNET hReq = WinHttpOpenRequest(hConnect, L"POST", path, nullptr, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
    if (!hReq) {
        WinHttpCloseHandle(hConnect);
        WinHttpCloseHandle(hSession);
        return false;
    }

    std::string b64 = Base64Encode(metaJson);
    std::wstring wB64(b64.begin(), b64.end());
    std::wstring headers = L"Content-Type: application/octet-stream\r\nX-TVT-Meta: " + wB64 + L"\r\n";

    BOOL sent = WinHttpSendRequest(
        hReq,
        headers.c_str(),
        static_cast<DWORD>(headers.size()),
        const_cast<uint8_t*>(body.data()),
        static_cast<DWORD>(body.size()),
        static_cast<DWORD>(body.size()),
        0);

    bool ok = false;
    if (sent && WinHttpReceiveResponse(hReq, nullptr)) {
        DWORD statusCode = 0;
        DWORD size = sizeof(statusCode);
        if (WinHttpQueryHeaders(hReq, WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
                                WINHTTP_HEADER_NAME_BY_INDEX, &statusCode, &size, WINHTTP_NO_HEADER_INDEX)) {
            ok = (statusCode >= 200 && statusCode < 300);
        }
    }

    WinHttpCloseHandle(hReq);
    WinHttpCloseHandle(hConnect);
    WinHttpCloseHandle(hSession);
    return ok;
}

void OpenOrFocusStudioWindow() {
    std::wstring targetTag = L"TVT Clip Studio [#" + std::to_wstring(g_instanceId) + L"]";
    struct FindCtx {
        const wchar_t* tag;
        HWND found = nullptr;
    } ctx{targetTag.c_str(), nullptr};

    EnumWindows([](HWND hwnd, LPARAM lp) -> BOOL {
        if (!IsWindowVisible(hwnd)) return TRUE;
        wchar_t title[256]{};
        if (GetWindowTextW(hwnd, title, 256) <= 0) return TRUE;
        auto* c = reinterpret_cast<FindCtx*>(lp);
        if (wcsstr(title, c->tag) != nullptr) {
            c->found = hwnd;
            return FALSE;
        }
        return TRUE;
    }, reinterpret_cast<LPARAM>(&ctx));

    if (ctx.found) {
        ShowWindow(ctx.found, IsIconic(ctx.found) ? SW_RESTORE : SW_SHOW);
        BringWindowToTop(ctx.found);
        SetForegroundWindow(ctx.found);
        WriteLog(L"INFO", L"Focused existing TVT Clip Studio window.");
        return;
    }

    std::wstring profileDir = GetCurrentTempDir() + L"\\EdgeProfile";
    CreateDirectoryW(profileDir.c_str(), nullptr);
    std::wstring url = L"http://127.0.0.1:" + std::to_wstring(g_instancePort) + L"/?instance=" + std::to_wstring(g_instanceId);

    const wchar_t* candidates[] = {
        L"C:\\Program Files (x86)\\Microsoft\\Edge\\Application\\msedge.exe",
        L"C:\\Program Files\\Microsoft\\Edge\\Application\\msedge.exe",
        L"C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe",
    };
    for (const wchar_t* exe : candidates) {
        if (GetFileAttributesW(exe) != INVALID_FILE_ATTRIBUTES) {
            std::wstring cmdLine = std::wstring(L"\"") + exe + L"\" --app=" + url +
                                   L" --new-window --window-size=1520,960 --user-data-dir=\"" + profileDir + L"\"";
            std::vector<wchar_t> cmdBuf(cmdLine.begin(), cmdLine.end());
            cmdBuf.push_back(L'\0');
            STARTUPINFOW si{};
            si.cb = sizeof(si);
            si.dwFlags = STARTF_USESHOWWINDOW;
            si.wShowWindow = SW_SHOWNORMAL;
            PROCESS_INFORMATION pi{};
            if (CreateProcessW(nullptr, cmdBuf.data(), nullptr, nullptr, FALSE, 0, nullptr, nullptr, &si, &pi)) {
                CloseHandle(pi.hThread);
                CloseHandle(pi.hProcess);
                WriteLog(L"INFO", std::wstring(L"Opened TVT Clip Studio GUI via ") + exe);
                return;
            }
        }
    }
    ShellExecuteW(nullptr, L"open", url.c_str(), nullptr, nullptr, SW_SHOWNORMAL);
    WriteLog(L"INFO", L"Opened TVT Clip Studio URL via ShellExecuteW fallback.");
}

void RefreshCachedMetadata() {
    DumpMetadata m = CollectMetadata();
    std::lock_guard<std::mutex> lk(g_metaMutex);
    g_cachedMeta = std::move(m);
}

DumpMetadata GetCachedMetadata() {
    std::lock_guard<std::mutex> lk(g_metaMutex);
    return g_cachedMeta;
}

std::string BuildMetaJson(const DumpMetadata& m, bool isAuto, const std::string& autoMode, bool burnSubtitles = false) {
    std::string j;
    j.reserve(256);
    j += "{";
    j += "\"instanceId\":" + std::to_string(g_instanceId) + ",";
    j += "\"channelName\":\"" + JsonEscape(WideToUtf8(m.channelName)) + "\",";
    j += "\"eventName\":\"" + JsonEscape(WideToUtf8(m.eventName)) + "\",";
    j += "\"eventText\":\"" + JsonEscape(WideToUtf8(m.eventText)) + "\",";
    j += "\"serviceId\":" + std::to_string(m.serviceId) + ",";
    j += "\"videoPid\":" + std::to_string(m.videoPid) + ",";
    j += "\"audioPid\":" + std::to_string(m.audioPid) + ",";
    j += "\"subtitlePid\":" + std::to_string(m.subtitlePid) + ",";
    j += "\"isAuto\":" + std::string(isAuto ? "true" : "false") + ",";
    j += "\"autoMode\":\"" + autoMode + "\",";
    j += "\"burnSubtitles\":" + std::string(burnSubtitles ? "true" : "false") + ",";
    j += "\"explicitClipboard\":false";
    j += "}";
    return j;
}

bool EnsureServerReadyFast() {
    ULONGLONG last = g_lastServerHealthyMs.load();
    if (last > 0 && (GetTickCount64() - last) < 5000) {
        return true;
    }
    return EnsureServerRunning();
}

// Per-worker persistent WinHTTP Keep-Alive connection for low-latency consecutive capture_bytes POSTs.
class PersistentHttpClient {
public:
    PersistentHttpClient() = default;
    ~PersistentHttpClient() { Reset(); }
    PersistentHttpClient(const PersistentHttpClient&) = delete;
    PersistentHttpClient& operator=(const PersistentHttpClient&) = delete;

    void Reset() {
        if (m_hConnect) {
            WinHttpCloseHandle(m_hConnect);
            m_hConnect = nullptr;
        }
        if (m_hSession) {
            WinHttpCloseHandle(m_hSession);
            m_hSession = nullptr;
        }
        m_port = 0;
    }

    bool PostBinary(const wchar_t* path, const std::vector<uint8_t>& body, const std::string& metaJson, DWORD timeoutMs) {
        if (!EnsureConnected(timeoutMs)) {
            return false;
        }
        HINTERNET hReq = WinHttpOpenRequest(m_hConnect, L"POST", path, nullptr, WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES, 0);
        if (!hReq) {
            Reset();
            return false;
        }
        std::string b64 = Base64Encode(metaJson);
        std::wstring wB64(b64.begin(), b64.end());
        std::wstring headers = L"Content-Type: application/octet-stream\r\nX-TVT-Meta: " + wB64 + L"\r\n";

        BOOL sent = WinHttpSendRequest(
            hReq,
            headers.c_str(),
            static_cast<DWORD>(headers.size()),
            const_cast<uint8_t*>(body.data()),
            static_cast<DWORD>(body.size()),
            static_cast<DWORD>(body.size()),
            0);

        bool ok = false;
        if (sent && WinHttpReceiveResponse(hReq, nullptr)) {
            DWORD statusCode = 0;
            DWORD size = sizeof(statusCode);
            if (WinHttpQueryHeaders(hReq, WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
                                    WINHTTP_HEADER_NAME_BY_INDEX, &statusCode, &size, WINHTTP_NO_HEADER_INDEX)) {
                ok = (statusCode >= 200 && statusCode < 300);
            }
            // Drain response body so WinHTTP can return the TCP socket to the keep-alive pool.
            DWORD avail = 0;
            char sink[4096];
            while (WinHttpQueryDataAvailable(hReq, &avail) && avail > 0) {
                DWORD toRead = std::min<DWORD>(avail, sizeof(sink));
                DWORD readBytes = 0;
                if (!WinHttpReadData(hReq, sink, toRead, &readBytes) || readBytes == 0) {
                    break;
                }
            }
        }
        WinHttpCloseHandle(hReq);
        if (!ok) {
            Reset();
        }
        return ok;
    }

private:
    bool EnsureConnected(DWORD timeoutMs) {
        if (m_hSession && m_hConnect && m_port == g_instancePort) {
            WinHttpSetTimeouts(m_hSession, 1500, 1500, timeoutMs, timeoutMs);
            return true;
        }
        Reset();
        m_hSession = WinHttpOpen(L"TVTClipStudio/1.0", WINHTTP_ACCESS_TYPE_NO_PROXY, WINHTTP_NO_PROXY_NAME, WINHTTP_NO_PROXY_BYPASS, 0);
        if (!m_hSession) return false;
        WinHttpSetTimeouts(m_hSession, 1500, 1500, timeoutMs, timeoutMs);
        m_hConnect = WinHttpConnect(m_hSession, L"127.0.0.1", static_cast<INTERNET_PORT>(g_instancePort), 0);
        if (!m_hConnect) {
            WinHttpCloseHandle(m_hSession);
            m_hSession = nullptr;
            return false;
        }
        m_port = g_instancePort;
        return true;
    }

    HINTERNET m_hSession = nullptr;
    HINTERNET m_hConnect = nullptr;
    int m_port = 0;
};

bool PushCaptureJob(DumpJob&& job) {
    bool isAuto = (job.kind == JobKind::AutoCapture);
    {
        std::lock_guard<std::mutex> lk(g_captureMutex);
        if (g_captureQueue.size() >= MAX_CAPTURE_QUEUE) {
            bool dropped = false;
            for (auto it = g_captureQueue.begin(); it != g_captureQueue.end(); ++it) {
                if (it->kind == JobKind::AutoCapture) {
                    g_captureQueue.erase(it);
                    dropped = true;
                    break;
                }
            }
            if (!dropped) {
                if (isAuto) {
                    g_autoInFlight.store(false);
                } else {
                    WriteLog(L"WARN", L"Capture queue full; skipping instant capture.");
                }
                return false;
            }
        }
        g_captureQueue.push_back(std::move(job));
    }
    g_captureCv.notify_one();
    return true;
}

void CaptureWorkerMain() {
    PersistentHttpClient http;
    while (true) {
        DumpJob job;
        {
            std::unique_lock<std::mutex> lk(g_captureMutex);
            g_captureCv.wait(lk, [] { return g_shuttingDown.load() || !g_captureQueue.empty(); });
            if (g_shuttingDown.load() && g_captureQueue.empty()) break;
            job = std::move(g_captureQueue.front());
            g_captureQueue.pop_front();
        }
        bool isAuto = (job.kind == JobKind::AutoCapture);
        if (!EnsureServerReadyFast()) {
            if (isAuto) g_autoInFlight.store(false);
            continue;
        }
        std::vector<uint8_t> flatData = FlattenSlice(job.tsSlice);
        job.tsSlice = RingSlice{};
        std::string metaJson = BuildMetaJson(job.meta, isAuto, job.autoMode);
        DWORD timeoutMs = EffectiveCaptureTimeoutMs(isAuto);
        bool ok = http.PostBinary(L"/api/capture_bytes", flatData, metaJson, timeoutMs);
        if (!ok && !g_shuttingDown.load()) {
            g_lastServerHealthyMs.store(0);
            http.Reset();
            if (EnsureServerRunning()) {
                ok = http.PostBinary(L"/api/capture_bytes", flatData, metaJson, timeoutMs);
            }
        }
        if (ok) {
            g_lastServerHealthyMs.store(GetTickCount64());
        }
        if (isAuto) {
            g_autoInFlight.store(false);
        } else {
            WriteLog(ok ? L"INFO" : L"ERROR",
                     std::wstring(L"Zero-disk capture_bytes") + (ok ? L" OK (" : L" FAILED (") +
                     std::to_wstring(flatData.size()) + L" bytes)");
        }
    }
}

void WorkerMain() {
    WriteLog(L"INFO", L"Worker thread started.");
    if (g_cfg.autoStartServer && !g_shuttingDown.load()) {
        EnsureServerRunning();
    }
    while (true) {
        DumpJob job;
        {
            std::unique_lock<std::mutex> lk(g_jobMutex);
            g_jobCv.wait(lk, [] { return g_shuttingDown.load() || !g_jobQueue.empty(); });
            if (g_shuttingDown.load() && g_jobQueue.empty()) break;
            job = std::move(g_jobQueue.front());
            g_jobQueue.pop_front();
        }

        if (job.kind == JobKind::AutoStatusNotify) {
            if (EnsureServerRunning()) {
                std::string sjson = std::string("{\"instanceId\":") + std::to_string(g_instanceId) +
                                    ",\"active\":" + (job.autoActive ? "true" : "false") +
                                    ",\"mode\":\"" + job.autoMode + "\"" +
                                    ",\"reset\":" + (job.autoReset ? "true" : "false") + "}";
                HttpRequest(L"POST", L"/api/auto_status", sjson, 4000);
            }
            continue;
        }

        if (job.kind == JobKind::InstantCapture || job.kind == JobKind::AutoCapture) {
            bool isAuto = (job.kind == JobKind::AutoCapture);
            if (!EnsureServerRunning()) {
                if (isAuto) g_autoInFlight.store(false);
                continue;
            }
            std::vector<uint8_t> flatData = FlattenSlice(job.tsSlice);
            std::string metaJson = BuildMetaJson(job.meta, isAuto, job.autoMode);
            DWORD timeoutMs = EffectiveCaptureTimeoutMs(isAuto);
            bool ok = HttpPostBinary(L"/api/capture_bytes", flatData, metaJson, timeoutMs);
            if (isAuto) {
                g_autoInFlight.store(false);
            } else {
                WriteLog(ok ? L"INFO" : L"ERROR",
                         std::wstring(L"Zero-disk capture_bytes") + (ok ? L" OK (" : L" FAILED (") +
                         std::to_wstring(flatData.size()) + L" bytes)");
            }
            continue;
        }

        std::wstring tsPath = WriteSnapshotSlice(job.tsSlice);
        if (tsPath.empty()) {
            WriteLog(L"ERROR", L"Failed to write snapshot TS file (empty buffer or disk error).");
            continue;
        }
        job.tsSlice = RingSlice{}; // release shared_ptr chunk references immediately

        if (!EnsureServerRunning()) {
            continue;
        }

        std::string mode = "studio";
        const wchar_t* endpoint = L"/api/load";
        if (job.kind == JobKind::LoadPicker) {
            mode = "picker";
        } else if (job.kind == JobKind::QuickClip) {
            endpoint = L"/api/quick_clip";
        }
        bool wantFocus = (job.kind == JobKind::LoadStudio || job.kind == JobKind::LoadPicker || job.kind == JobKind::LoadMarked);

        std::string json = "{";
        json += "\"instanceId\":" + std::to_string(g_instanceId) + ",";
        json += "\"path\":\"" + JsonEscape(WideToUtf8(tsPath)) + "\",";
        json += "\"channelName\":\"" + JsonEscape(WideToUtf8(job.meta.channelName)) + "\",";
        json += "\"eventName\":\"" + JsonEscape(WideToUtf8(job.meta.eventName)) + "\",";
        json += "\"eventText\":\"" + JsonEscape(WideToUtf8(job.meta.eventText)) + "\",";
        json += "\"serviceId\":" + std::to_string(job.meta.serviceId) + ",";
        json += "\"videoPid\":" + std::to_string(job.meta.videoPid) + ",";
        json += "\"audioPid\":" + std::to_string(job.meta.audioPid) + ",";
        json += "\"subtitlePid\":" + std::to_string(job.meta.subtitlePid) + ",";
        json += "\"mode\":\"" + mode + "\",";
        json += "\"focusWindow\":false";
        if (job.trimInOffset >= 0.0) {
            char buf[64];
            snprintf(buf, sizeof(buf), ",\"trimInOffset\":%.3f", job.trimInOffset);
            json += buf;
        }
        if (job.trimOutOffset >= 0.0) {
            char buf[64];
            snprintf(buf, sizeof(buf), ",\"trimOutOffset\":%.3f", job.trimOutOffset);
            json += buf;
        }
        json += "}";

        bool ok = HttpRequest(L"POST", endpoint, json, 45000);
        WriteLog(ok ? L"INFO" : L"ERROR",
                 std::wstring(ok ? L"Dispatched " : L"Failed dispatch ") + endpoint + L" -> " + tsPath);
        if (ok && wantFocus) {
            OpenOrFocusStudioWindow();
        }
    }
    WriteLog(L"INFO", L"Worker thread stopped.");
}

void AutoCaptureMain() {
    WriteLog(L"INFO", L"AutoCapture thread started.");
    while (!g_shuttingDown.load()) {
        int waitMs = std::clamp(g_autoIntervalMs.load(), 500, 60000);
        {
            std::unique_lock<std::mutex> lk(g_autoMutex);
            g_autoCv.wait_for(lk, std::chrono::milliseconds(waitMs), [] {
                return g_shuttingDown.load();
            });
        }
        if (g_shuttingDown.load()) break;
        if (!g_enabled.load() || !g_autoActive.load()) continue;
        if (g_autoInFlight.exchange(true)) continue;

        ReloadDynamicConfigIfChanged();
        RingSlice slice = ExtractRingSliceByDuration(g_effectiveCaptureSeconds.load());
        if (slice.totalBytes < TS_PACKET_SIZE * 50) {
            g_autoInFlight.store(false);
            continue;
        }
        DumpJob job;
        job.kind = JobKind::AutoCapture;
        job.tsSlice = std::move(slice);
        job.meta = GetCachedMetadata();
        job.autoMode = g_autoSceneOnly.load() ? "scene" : "interval";
        PushCaptureJob(std::move(job));
    }
    WriteLog(L"INFO", L"AutoCapture thread stopped.");
}

void UpdateAutoCommandStates() {
    if (!g_pParam) return;
    bool active = g_autoActive.load();
    bool scene = g_autoSceneOnly.load();
    TVTest::MsgSetPluginCommandState(
        g_pParam, CMD_TOGGLE_AUTO_CAPTURE,
        (active && !scene) ? TVTest::PLUGIN_COMMAND_STATE_CHECKED : TVTest::PLUGIN_COMMAND_STATE_NONE);
    TVTest::MsgSetPluginCommandState(
        g_pParam, CMD_TOGGLE_AUTO_SCENE,
        (active && scene) ? TVTest::PLUGIN_COMMAND_STATE_CHECKED : TVTest::PLUGIN_COMMAND_STATE_NONE);
}

void ToggleAutoCapture(bool sceneOnly) {
    bool wasActive = g_autoActive.load();
    bool wasScene = g_autoSceneOnly.load();
    bool newActive = !(wasActive && (wasScene == sceneOnly));
    if (newActive) {
        ReloadDynamicConfig();
        int ms = g_autoIntervalMs.load();
        RefreshCachedMetadata();
        g_autoSceneOnly.store(sceneOnly);
        g_autoActive.store(true);
        g_autoCv.notify_all();
        if (g_pParam) {
            TVTest::MsgAddLog(
                g_pParam,
                sceneOnly ? L"TVTClipStudio: シーン変化 自動連続キャプチャ開始" : L"TVTClipStudio: 定期間隔 自動連続キャプチャ開始",
                TVTest::LOG_TYPE_INFORMATION);
        }
        WriteLog(L"INFO", std::wstring(L"AutoCapture ON mode=") + (sceneOnly ? L"scene" : L"interval") + L" intervalMs=" + std::to_wstring(ms));
    } else {
        g_autoActive.store(false);
        if (g_pParam) {
            TVTest::MsgAddLog(g_pParam, L"TVTClipStudio: 自動連続キャプチャ停止", TVTest::LOG_TYPE_INFORMATION);
        }
        WriteLog(L"INFO", L"AutoCapture OFF");
    }
    UpdateAutoCommandStates();

    DumpJob notify;
    notify.kind = JobKind::AutoStatusNotify;
    notify.autoActive = newActive;
    notify.autoMode = sceneOnly ? "scene" : "interval";
    notify.autoReset = newActive;
    {
        std::lock_guard<std::mutex> lk(g_jobMutex);
        g_jobQueue.push_back(std::move(notify));
    }
    g_jobCv.notify_one();
}

void EnqueueDump(JobKind kind, int seconds) {
    RefreshCachedMetadata();
    DumpMetadata meta = GetCachedMetadata();
    RingSlice slice = ExtractRingSliceByDuration(seconds);
    if (slice.totalBytes < TS_PACKET_SIZE * 50) {
        WriteLog(L"WARN", L"Not enough TS data in ring buffer yet.");
        if (g_pParam) TVTest::MsgAddLog(g_pParam, L"TVTClipStudio: TSバッファに十分なデータがありません。", TVTest::LOG_TYPE_WARNING);
        return;
    }
    DumpJob job;
    job.kind = kind;
    job.tsSlice = std::move(slice);
    job.meta = std::move(meta);
    if (kind == JobKind::InstantCapture || kind == JobKind::AutoCapture) {
        PushCaptureJob(std::move(job));
        return;
    }
    {
        std::lock_guard<std::mutex> lk(g_jobMutex);
        g_jobQueue.push_back(std::move(job));
    }
    g_jobCv.notify_one();
}

void HandleToggleMark() {
    ULONGLONG now = GetTickCount64();
    if (!g_markActive) {
        // Start mark ~1.5 seconds before keypress so reaction delay is covered
        AcquireSRWLockExclusive(&g_bufLock);
        uint64_t startBytes = g_totalBytes;
        ULONGLONG target = (now > 1500) ? (now - 1500) : 0;
        if (!g_timeIndex.empty()) {
            for (const auto& e : g_timeIndex) {
                if (e.tickMs >= target) {
                    startBytes = e.totalBytes;
                    break;
                }
            }
        }
        ReleaseSRWLockExclusive(&g_bufLock);
        g_markStartTickMs = now;
        g_markStartBytes = startBytes;
        g_markActive = true;
        if (g_pParam) {
            TVTest::MsgAddLog(g_pParam, L"TVTClipStudio: 区間マーク開始 (再度押すと終点を確定してStudioへ送ります)", TVTest::LOG_TYPE_INFORMATION);
        }
        WriteLog(L"INFO", L"Mark IN set.");
    } else {
        g_markActive = false;
        double markedDur = static_cast<double>(now - g_markStartTickMs) / 1000.0;
        DumpMetadata meta = CollectMetadata();
        RingSlice slice = ExtractRingSliceByBytes(g_markStartBytes);
        if (slice.totalBytes < TS_PACKET_SIZE * 50) {
            WriteLog(L"WARN", L"Marked TS range too small.");
            return;
        }
        double approxIn = 1.2;
        double approxOut = std::max(approxIn + 0.5, approxIn + markedDur);
        {
            std::lock_guard<std::mutex> lk(g_jobMutex);
            g_jobQueue.push_back({JobKind::LoadMarked, std::move(slice), std::move(meta), approxIn, approxOut});
        }
        g_jobCv.notify_one();
        WriteLog(L"INFO", L"Mark OUT set; opening Studio with marked range.");
    }
}

void RegisterCommands() {
    if (!g_pParam) return;
    struct CmdDef {
        int id;
        const wchar_t* text;
        const wchar_t* name;
        const wchar_t* desc;
    };
    const CmdDef cmds[] = {
        {CMD_OPEN_STUDIO,      L"OpenStudio",      L"TVT Clip Studio を開く (設定秒数)",         L"設定時間分 (初期5分) のTSから静止画/GIF/パノラマ/動画切り出しスタジオを開く"},
        {CMD_OPEN_STUDIO_FULL, L"OpenStudioFull",  L"TVT Clip Studio を開く (全バッファ・最大30分)", L"リングバッファ全体 (最大30分) のTSからスタジオを開く"},
        {CMD_INSTANT_CAPTURE,          L"InstantCapture",         L"即座に画像保存",                       L"最新最良フレームを無劣化PNG保存 (オプションで字幕/コメント同時保存可・クリップボード非保存)"},
        {CMD_BURST_CAPTURE,    L"BurstCapture",    L"ベストフレーム連続ピッカーを開く",         L"直近3秒を60fps連写展開してベストショットを選択"},
        {CMD_QUICK_CLIP,       L"QuickClip",       L"クイック動画切り出し (直近30秒 NVENC)",      L"直近30秒をGPU超高速NVENC 60fps MP4で保存"},
        {CMD_TOGGLE_MARK,         L"ToggleMark",           L"リアルタイム区間マーク開始/終了",           L"1回目でIN点、2回目でOUT点を記録してStudioへ送る"},
        {CMD_TOGGLE_AUTO_CAPTURE, L"ToggleAutoCapture",    L"自動連続キャプチャ ON/OFF (定期)",          L"設定間隔で自動キャプチャし重複/暗転をスキップして話数別フォルダに保存"},
        {CMD_TOGGLE_AUTO_SCENE,   L"ToggleAutoCaptureScene", L"自動連続キャプチャ ON/OFF (シーン変化)",  L"シーンが変わった瞬間のみ自動キャプチャして話数別フォルダに保存"}
    };
    for (const auto& c : cmds) {
        TVTest::PluginCommandInfo info{};
        info.Size = sizeof(info);
        info.Flags = TVTest::PLUGIN_COMMAND_FLAG_NONE;
        info.State = TVTest::PLUGIN_COMMAND_STATE_NONE;
        info.ID = c.id;
        info.pszText = c.text;
        info.pszName = c.name;
        info.pszDescription = c.desc;
        TVTest::MsgRegisterPluginCommand(g_pParam, &info);
    }
}

LRESULT CALLBACK EventCallback(TVTest::EventCode Event, LPARAM lParam1, LPARAM /*lParam2*/, void* /*pClientData*/) {
    switch (Event) {
        case TVTest::EVENT_PLUGINENABLE: {
            bool en = (lParam1 != 0);
            g_enabled.store(en);
            UpdateStreamHook(en);
            if (en) {
                ReloadDynamicConfig();
                RefreshCachedMetadata();
            } else {
                g_autoActive.store(false);
                UpdateAutoCommandStates();
                ClearRingBuffer();
            }
            return TRUE;
        }
        case TVTest::EVENT_CHANNELCHANGE:
        case TVTest::EVENT_SERVICECHANGE:
        case TVTest::EVENT_DRIVERCHANGE:
            ClearRingBuffer();
            ReloadDynamicConfig();
            RefreshCachedMetadata();
            if (Event == TVTest::EVENT_CHANNELCHANGE && g_cfg.autoCaptureStopOnChannelChange && g_autoActive.load()) {
                ToggleAutoCapture(g_autoSceneOnly.load());
            }
            return 0;
        case TVTest::EVENT_EVENTCHANGED:
        case TVTest::EVENT_EVENTINFOCHANGED:
        case TVTest::EVENT_STARTUPDONE:
            RefreshCachedMetadata();
            return 0;
        case TVTest::EVENT_COMMAND: {
            if (!g_enabled.load()) return FALSE;
            ReloadDynamicConfig();
            int id = static_cast<int>(lParam1);
            switch (id) {
                case CMD_OPEN_STUDIO:         EnqueueDump(JobKind::LoadStudio, g_cfg.defaultDumpSeconds); return TRUE;
                case CMD_OPEN_STUDIO_FULL:    EnqueueDump(JobKind::LoadStudio, 0); return TRUE;
                case CMD_INSTANT_CAPTURE:          EnqueueDump(JobKind::InstantCapture, EffectiveInstantCaptureSeconds(g_cfg)); return TRUE;
                case CMD_BURST_CAPTURE:       EnqueueDump(JobKind::LoadPicker, g_cfg.burstCaptureSeconds); return TRUE;
                case CMD_QUICK_CLIP:          EnqueueDump(JobKind::QuickClip, g_cfg.quickClipSeconds); return TRUE;
                case CMD_TOGGLE_MARK:         HandleToggleMark(); return TRUE;
                case CMD_TOGGLE_AUTO_CAPTURE: ToggleAutoCapture(false); return TRUE;
                case CMD_TOGGLE_AUTO_SCENE:   ToggleAutoCapture(true); return TRUE;
                default: break;
            }
            return FALSE;
        }
        default:
            break;
    }
    return 0;
}

} // namespace

BOOL WINAPI DllMain(HINSTANCE hinstDLL, DWORD fdwReason, LPVOID /*lpvReserved*/) {
    if (fdwReason == DLL_PROCESS_ATTACH) {
        g_hInst = hinstDLL;
        DisableThreadLibraryCalls(hinstDLL);
    }
    return TRUE;
}

TVTEST_EXPORT(DWORD) TVTGetVersion() {
    return TVTEST_PLUGIN_VERSION;
}

TVTEST_EXPORT(BOOL) TVTGetPluginInfo(TVTest::PluginInfo* pInfo) {
    if (!pInfo) return FALSE;
    pInfo->Type = TVTest::PLUGIN_TYPE_NORMAL;
    pInfo->Flags = TVTest::PLUGIN_FLAG_NONE;
    pInfo->pszPluginName = L"TVT Clip Studio";
    pInfo->pszCopyright = L"TVTClipStudio x64 (2026)";
    pInfo->pszDescription = L"最大30分リングバッファからの最高画質PNG/GIF(gifski)/パノラマ/高速NVENC切り出し連携プラグイン";
    return TRUE;
}

TVTEST_EXPORT(BOOL) TVTInitialize(TVTest::PluginParam* pParam) {
    if (!pParam) return FALSE;
    g_pParam = pParam;
    LoadConfig();
    AllocateInstanceSlot();
    InitRingBuffer();
    WriteLog(L"INFO", L"TVTClipStudio initialized. Instance=#" + std::to_wstring(g_instanceId) +
                      L" Port=" + std::to_wstring(g_instancePort) +
                      L" RingBufferMB=" + std::to_wstring(g_cfg.ringBufferMB) +
                      L" MaxRewindMin=" + std::to_wstring(g_cfg.maxRewindMinutes));

    TVTest::MsgSetEventCallback(g_pParam, EventCallback, nullptr);
    RegisterCommands();
    RefreshCachedMetadata();
    g_shuttingDown.store(false);
    g_workerThread = std::thread(WorkerMain);
    g_captureThreads.reserve(CAPTURE_WORKER_COUNT);
    for (int i = 0; i < CAPTURE_WORKER_COUNT; ++i) {
        g_captureThreads.emplace_back(CaptureWorkerMain);
    }
    g_autoThread = std::thread(AutoCaptureMain);

    std::wstring readyMsg = L"TVTClipStudio: 初期化完了 (Instance #" + std::to_wstring(g_instanceId) +
                            L", Port " + std::to_wstring(g_instancePort) +
                            L", 最大巻き戻し " + std::to_wstring(g_cfg.maxRewindMinutes) + L"分)";
    TVTest::MsgAddLog(g_pParam, readyMsg.c_str(), TVTest::LOG_TYPE_INFORMATION);
    return TRUE;
}

TVTEST_EXPORT(BOOL) TVTFinalize() {
    WriteLog(L"INFO", L"TVTClipStudio finalizing...");
    UpdateStreamHook(false);
    g_autoActive.store(false);
    g_shuttingDown.store(true);
    g_autoCv.notify_all();
    g_captureCv.notify_all();
    g_jobCv.notify_all();
    if (g_autoThread.joinable()) {
        g_autoThread.join();
    }
    for (auto& t : g_captureThreads) {
        if (t.joinable()) {
            t.join();
        }
    }
    g_captureThreads.clear();
    if (g_workerThread.joinable()) {
        g_workerThread.join();
    }
    UnregisterClientFromServer();
    if (g_slotMutex) {
        CloseHandle(g_slotMutex);
        g_slotMutex = nullptr;
    }

    AcquireSRWLockExclusive(&g_bufLock);
    uint64_t finalBytes = g_totalBytes;
    g_chunks.clear();
    g_timeIndex.clear();
    ReleaseSRWLockExclusive(&g_bufLock);

    g_pParam = nullptr;
    WriteLog(L"INFO", L"TVTClipStudio finalized cleanly. TotalTSBytes=" + std::to_wstring(finalBytes));
    return TRUE;
}