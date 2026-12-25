#include "TVTClipStudio.cpp"

#include <iostream>
#include <sstream>

namespace {

int g_testFailures = 0;

#define TEST_ASSERT_TRUE(expr)                                                                 \
    do {                                                                                       \
        if (!(expr)) {                                                                         \
            std::cerr << "  [FAIL] " << __FILE__ << ":" << __LINE__ << " ASSERT_TRUE(" #expr ")\n"; \
            ++g_testFailures;                                                                  \
        }                                                                                      \
    } while (0)

#define TEST_ASSERT_EQ(a, b)                                                                   \
    do {                                                                                       \
        auto _va = (a);                                                                        \
        auto _vb = (b);                                                                        \
        if (!(_va == _vb)) {                                                                   \
            std::cerr << "  [FAIL] " << __FILE__ << ":" << __LINE__ << " ASSERT_EQ(" #a ", " #b ")\n"; \
            ++g_testFailures;                                                                  \
        }                                                                                      \
    } while (0)

std::wstring MakeTempTestDir(const wchar_t* tag) {
    wchar_t base[MAX_PATH]{};
    GetTempPathW(MAX_PATH, base);
    std::wstring dir = std::wstring(base) + L"tvtclip_test_" + tag + L"_" +
                       std::to_wstring(GetCurrentProcessId()) + L"_" +
                       std::to_wstring(GetTickCount64());
    EnsureDirectoryRecursive(dir);
    return dir;
}

void RemoveDirRecursive(const std::wstring& dir) {
    if (dir.empty()) return;
    WIN32_FIND_DATAW fd{};
    HANDLE h = FindFirstFileW((dir + L"\\*").c_str(), &fd);
    if (h != INVALID_HANDLE_VALUE) {
        do {
            if (wcscmp(fd.cFileName, L".") == 0 || wcscmp(fd.cFileName, L"..") == 0) continue;
            std::wstring sub = dir + L"\\" + fd.cFileName;
            if (fd.dwFileAttributes & FILE_ATTRIBUTE_DIRECTORY) {
                RemoveDirRecursive(sub);
            } else {
                DeleteFileW(sub.c_str());
            }
        } while (FindNextFileW(h, &fd));
        FindClose(h);
    }
    RemoveDirectoryW(dir.c_str());
}

std::vector<uint8_t> MakeTSPacket(uint16_t pid, uint8_t payloadByte) {
    std::vector<uint8_t> pkt(TS_PACKET_SIZE, payloadByte);
    pkt[0] = 0x47;
    pkt[1] = static_cast<uint8_t>(0x40 | ((pid >> 8) & 0x1F));
    pkt[2] = static_cast<uint8_t>(pid & 0xFF);
    pkt[3] = 0x10;
    return pkt;
}

void test_encoders_and_paths() {
    std::cout << "[RUN ] test_encoders_and_paths\n";
    // WideToUtf8
    std::string u8 = WideToUtf8(L"サンプルドラマ");
    TEST_ASSERT_TRUE(!u8.empty());
    TEST_ASSERT_TRUE(u8.size() > 6);

    // JsonEscape
    std::string esc = JsonEscape("a\"b\\c\n\r\t\x01");
    TEST_ASSERT_EQ(esc, std::string("a\\\"b\\\\c\\n\\r\\t\\u0001"));

    // Base64Encode (RFC 4648 vectors)
    TEST_ASSERT_EQ(Base64Encode(""), std::string(""));
    TEST_ASSERT_EQ(Base64Encode("f"), std::string("Zg=="));
    TEST_ASSERT_EQ(Base64Encode("foobar"), std::string("Zm9vYmFy"));

    // CombineAndCanonicalize
    std::wstring canon = CombineAndCanonicalize(L"C:\\TestBase\\Plugins", L"..\\Temp");
    TEST_ASSERT_EQ(canon, std::wstring(L"C:\\TestBase\\Temp"));

    // BuildMetaJson (default & explicit burnSubtitles)
    DumpMetadata meta;
    meta.channelName = L"サンプルCH";
    meta.eventName = L"サンプルドラマ #01 \"Test\"";
    meta.serviceId = 101;
    meta.videoPid = 256;
    std::string js = BuildMetaJson(meta, true, "scene");
    TEST_ASSERT_TRUE(js.find("\"videoPid\":256") != std::string::npos);
    TEST_ASSERT_TRUE(js.find("\"isAuto\":true") != std::string::npos);
    TEST_ASSERT_TRUE(js.find("\"autoMode\":\"scene\"") != std::string::npos);
    TEST_ASSERT_TRUE(js.find("\\\"Test\\\"") != std::string::npos);
    TEST_ASSERT_TRUE(js.find("\"burnSubtitles\":false") != std::string::npos);
    TEST_ASSERT_TRUE(js.find("\"explicitClipboard\":false") != std::string::npos);

    std::string jsSub = BuildMetaJson(meta, false, "interval", true);
    TEST_ASSERT_TRUE(jsSub.find("\"burnSubtitles\":true") != std::string::npos);
    TEST_ASSERT_TRUE(jsSub.find("\"explicitClipboard\":false") != std::string::npos);
}

void test_reload_dynamic_config_clamps() {
    std::cout << "[RUN ] test_reload_dynamic_config_clamps\n";
    std::wstring dir = MakeTempTestDir(L"cfg");
    g_dllDir = dir;
    g_cfg.tempDir = dir + L"\\Temp";
    g_logPath.clear();
    std::wstring ini = dir + L"\\TVTClipStudio.ini";

    WritePrivateProfileStringW(L"Settings", L"RingBufferMB", L"1", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"MaxRewindMinutes", L"999", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"DefaultDumpSeconds", L"0", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"QuickClipSeconds", L"9999", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"InstantCaptureSeconds", L"0", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"SubtitleCaptureSeconds", L"0", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"BurstCaptureSeconds", L"99", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"MaxTempFiles", L"1", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"AutoCaptureIntervalMs", L"100", ini.c_str());

    ReloadDynamicConfig();
    TEST_ASSERT_EQ(g_cfg.ringBufferMB, 64);
    TEST_ASSERT_EQ(g_cfg.maxRewindMinutes, 30);
    TEST_ASSERT_EQ(g_cfg.defaultDumpSeconds, 5);
    TEST_ASSERT_EQ(g_cfg.quickClipSeconds, 1800);
    TEST_ASSERT_EQ(g_cfg.instantCaptureSeconds, 1);
    TEST_ASSERT_EQ(g_cfg.subtitleCaptureSeconds, 2);
    TEST_ASSERT_EQ(g_cfg.burstCaptureSeconds, 30);
    TEST_ASSERT_EQ(g_cfg.maxTempFiles, 2);
    TEST_ASSERT_EQ(g_cfg.autoCaptureIntervalMs, 500);
    TEST_ASSERT_EQ(g_maxRewindMs.load(), static_cast<ULONGLONG>(30ULL * 60ULL * 1000ULL));

    // Upper bounds check
    WritePrivateProfileStringW(L"Settings", L"RingBufferMB", L"99999", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"MaxRewindMinutes", L"0", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"SubtitleCaptureSeconds", L"99", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"MaxTempFiles", L"999", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"AutoCaptureIntervalMs", L"999999", ini.c_str());

    ReloadDynamicConfig();
    TEST_ASSERT_EQ(g_cfg.ringBufferMB, 8192);
    TEST_ASSERT_EQ(g_cfg.maxRewindMinutes, 1);
    TEST_ASSERT_EQ(g_cfg.subtitleCaptureSeconds, 30);
    TEST_ASSERT_EQ(g_cfg.maxTempFiles, 100);
    TEST_ASSERT_EQ(g_cfg.autoCaptureIntervalMs, 60000);
    TEST_ASSERT_EQ(g_maxRingBytes.load(), static_cast<uint64_t>(8192ULL * 1024ULL * 1024ULL));

    // In-range SubtitleCaptureSeconds preserved
    WritePrivateProfileStringW(L"Settings", L"SubtitleCaptureSeconds", L"10", ini.c_str());
    ReloadDynamicConfig();
    TEST_ASSERT_EQ(g_cfg.subtitleCaptureSeconds, 10);

    // InstantCaptureMode dynamic reload, normalization, and effective window length
    WritePrivateProfileStringW(L"Settings", L"InstantCaptureSeconds", L"2", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"SubtitleCaptureSeconds", L"12", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"InstantCaptureMode", L"single", ini.c_str());
    ReloadDynamicConfig();
    TEST_ASSERT_TRUE(!InstantCaptureNeedsSubtitles(g_cfg.instantCaptureMode));
    TEST_ASSERT_TRUE(!g_instantCaptureMulti.load());
    TEST_ASSERT_EQ(EffectiveInstantCaptureSeconds(g_cfg), 2);
    TEST_ASSERT_EQ(EffectiveAutoCaptureSeconds(g_cfg), 2);
    TEST_ASSERT_EQ(g_effectiveCaptureSeconds.load(), 2);
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(true), static_cast<DWORD>(15000));
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(false), static_cast<DWORD>(15000));

    auto bumpIniWriteTime = [&](int secOffset) {
        HANDLE hIni = CreateFileW(ini.c_str(), FILE_WRITE_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE, nullptr, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, nullptr);
        TEST_ASSERT_TRUE(hIni != INVALID_HANDLE_VALUE);
        if (hIni != INVALID_HANDLE_VALUE) {
            FILETIME ft{};
            GetFileTime(hIni, nullptr, nullptr, &ft);
            ULARGE_INTEGER uli{};
            uli.LowPart = ft.dwLowDateTime;
            uli.HighPart = ft.dwHighDateTime;
            uli.QuadPart += static_cast<ULONGLONG>(secOffset) * 10000000ULL;
            ft.dwLowDateTime = uli.LowPart;
            ft.dwHighDateTime = uli.HighPart;
            SetFileTime(hIni, nullptr, nullptr, &ft);
            CloseHandle(hIni);
        }
    };

    WritePrivateProfileStringW(L"Settings", L"InstantCaptureMode", L"with_sub", ini.c_str());
    bumpIniWriteTime(2);
    ReloadDynamicConfigIfChanged();
    TEST_ASSERT_TRUE(InstantCaptureNeedsSubtitles(g_cfg.instantCaptureMode));
    TEST_ASSERT_TRUE(g_instantCaptureMulti.load());
    TEST_ASSERT_EQ(EffectiveInstantCaptureSeconds(g_cfg), 12);
    TEST_ASSERT_EQ(EffectiveAutoCaptureSeconds(g_cfg), 12);
    TEST_ASSERT_EQ(g_effectiveCaptureSeconds.load(), 12);
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(true), static_cast<DWORD>(25000));
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(false), static_cast<DWORD>(25000));

    WritePrivateProfileStringW(L"Settings", L"InstantCaptureMode", L"  WITH_SUB_NICO  ", ini.c_str());
    WritePrivateProfileStringW(L"Settings", L"AutoCaptureIntervalMs", L"1500", ini.c_str());
    bumpIniWriteTime(4);
    ReloadDynamicConfigIfChanged();
    TEST_ASSERT_TRUE(InstantCaptureNeedsSubtitles(g_cfg.instantCaptureMode));
    TEST_ASSERT_TRUE(g_instantCaptureMulti.load());
    TEST_ASSERT_EQ(EffectiveInstantCaptureSeconds(g_cfg), 12);
    TEST_ASSERT_EQ(EffectiveAutoCaptureSeconds(g_cfg), 12);
    TEST_ASSERT_EQ(g_effectiveCaptureSeconds.load(), 12);
    TEST_ASSERT_EQ(g_autoIntervalMs.load(), 1500);
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(true), static_cast<DWORD>(25000));

    WritePrivateProfileStringW(L"Settings", L"InstantCaptureMode", L"bogus", ini.c_str());
    bumpIniWriteTime(6);
    ReloadDynamicConfigIfChanged();
    TEST_ASSERT_TRUE(!InstantCaptureNeedsSubtitles(g_cfg.instantCaptureMode));
    TEST_ASSERT_TRUE(!g_instantCaptureMulti.load());
    TEST_ASSERT_EQ(EffectiveInstantCaptureSeconds(g_cfg), 2);
    TEST_ASSERT_EQ(EffectiveAutoCaptureSeconds(g_cfg), 2);
    TEST_ASSERT_EQ(g_effectiveCaptureSeconds.load(), 2);
    TEST_ASSERT_EQ(EffectiveCaptureTimeoutMs(true), static_cast<DWORD>(15000));

    RemoveDirRecursive(dir);
}

void test_ring_buffer_ingest_pat_align_and_rollover() {
    std::cout << "[RUN ] test_ring_buffer_ingest_pat_align_and_rollover\n";
    InitRingBuffer();
    TEST_ASSERT_EQ(g_chunks.size(), static_cast<size_t>(0));
    TEST_ASSERT_EQ(g_totalBytes, static_cast<uint64_t>(0));

    // Null & bad sync byte ignored cleanly
    StreamCallback(nullptr, nullptr);
    std::vector<uint8_t> badPkt(TS_PACKET_SIZE, 0x00);
    StreamCallback(badPkt.data(), nullptr);
    TEST_ASSERT_EQ(g_totalBytes, static_cast<uint64_t>(0));

    // 5 non-PAT packets, 1 PAT (PID 0), 120 video packets (PID 0x0101)
    auto nonPat = MakeTSPacket(0x0100, 0xAA);
    auto patPkt = MakeTSPacket(0x0000, 0x55);
    auto vidPkt = MakeTSPacket(0x0101, 0xCC);
    for (int i = 0; i < 5; ++i) StreamCallback(nonPat.data(), nullptr);
    StreamCallback(patPkt.data(), nullptr);
    for (int i = 0; i < 120; ++i) StreamCallback(vidPkt.data(), nullptr);

    RingSlice sl = ExtractRingSliceByBytes(0);
    TEST_ASSERT_EQ(sl.totalBytes, static_cast<uint64_t>(121 * TS_PACKET_SIZE));
    auto flat = FlattenSlice(sl);
    TEST_ASSERT_EQ(flat.size(), static_cast<size_t>(121 * TS_PACKET_SIZE));
    TEST_ASSERT_EQ(flat[0], static_cast<uint8_t>(0x47));
    TEST_ASSERT_EQ(static_cast<uint16_t>(((flat[1] & 0x1F) << 8) | flat[2]), static_cast<uint16_t>(0x0000));

    // Multi-chunk rollover cap at 2 chunks
    ClearRingBuffer();
    TEST_ASSERT_EQ(g_totalBytes, static_cast<uint64_t>(0));
    g_maxRingBytes.store(static_cast<uint64_t>(CHUNK_BYTES) * 2ULL);

    size_t pushCount = CHUNK_PACKETS * 2 + 10;
    for (size_t i = 0; i < pushCount; ++i) {
        StreamCallback(vidPkt.data(), nullptr);
    }
    TEST_ASSERT_EQ(g_chunks.size(), static_cast<size_t>(2));
    TEST_ASSERT_EQ(g_totalBytes, static_cast<uint64_t>(pushCount) * TS_PACKET_SIZE);

    ClearRingBuffer();
    TEST_ASSERT_EQ(g_chunks.size(), static_cast<size_t>(0));
}

void test_ring_buffer_concurrent_ingest_and_extract() {
    std::cout << "[RUN ] test_ring_buffer_concurrent_ingest_and_extract\n";
    InitRingBuffer();
    std::atomic<bool> done{false};

    std::thread writer([&]() {
        auto pat = MakeTSPacket(0x0000, 0x11);
        auto vid = MakeTSPacket(0x0101, 0x22);
        for (int i = 0; i < 4000; ++i) {
            StreamCallback((i % 200 == 0) ? pat.data() : vid.data(), nullptr);
        }
        done.store(true);
    });

    std::thread reader([&]() {
        for (int i = 0; i < 80 || !done.load(); ++i) {
            RingSlice sl = ExtractRingSliceByDuration(5);
            if (sl.totalBytes > 0) {
                TEST_ASSERT_EQ(sl.totalBytes % TS_PACKET_SIZE, static_cast<uint64_t>(0));
                auto flat = FlattenSlice(sl);
                TEST_ASSERT_EQ(flat[0], static_cast<uint8_t>(0x47));
            }
            if (i >= 80 && done.load()) break;
            Sleep(1);
        }
    });

    writer.join();
    reader.join();
    ClearRingBuffer();
}

void test_snapshot_write_and_prune() {
    std::cout << "[RUN ] test_snapshot_write_and_prune\n";
    std::wstring dir = MakeTempTestDir(L"snap");
    g_dllDir = dir;
    g_cfg.tempDir = dir + L"\\Temp";
    EnsureDirectoryRecursive(g_cfg.tempDir);
    std::wstring ini = dir + L"\\TVTClipStudio.ini";
    WritePrivateProfileStringW(L"Settings", L"TempDir", L"Temp", ini.c_str());
    g_cfg.maxTempFiles = 3;

    InitRingBuffer();
    auto pat = MakeTSPacket(0x0000, 0x77);
    auto vid = MakeTSPacket(0x0101, 0x88);
    StreamCallback(pat.data(), nullptr);
    for (int i = 0; i < 110; ++i) StreamCallback(vid.data(), nullptr);

    RingSlice sl = ExtractRingSliceByBytes(0);
    auto expected = FlattenSlice(sl);

    std::wstring lastSnap;
    for (int k = 0; k < 5; ++k) {
        lastSnap = WriteSnapshotSlice(sl);
        TEST_ASSERT_TRUE(!lastSnap.empty());
        Sleep(20);
    }

    // Verify last written snapshot contents match exact slice bytes
    HANDLE h = CreateFileW(lastSnap.c_str(), GENERIC_READ, FILE_SHARE_READ, nullptr, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, nullptr);
    TEST_ASSERT_TRUE(h != INVALID_HANDLE_VALUE);
    if (h != INVALID_HANDLE_VALUE) {
        std::vector<uint8_t> readBack(expected.size());
        DWORD got = 0;
        ReadFile(h, readBack.data(), static_cast<DWORD>(readBack.size()), &got, nullptr);
        CloseHandle(h);
        TEST_ASSERT_EQ(static_cast<size_t>(got), expected.size());
        TEST_ASSERT_TRUE(readBack == expected);
    }

    // PruneOldSnapshots keeps at most g_cfg.maxTempFiles (3) snap_*.ts files
    int count = 0;
    WIN32_FIND_DATAW fd{};
    HANDLE hf = FindFirstFileW((g_cfg.tempDir + L"\\snap_*.ts").c_str(), &fd);
    if (hf != INVALID_HANDLE_VALUE) {
        do {
            if (!(fd.dwFileAttributes & FILE_ATTRIBUTE_DIRECTORY)) ++count;
        } while (FindNextFileW(hf, &fd));
        FindClose(hf);
    }
    TEST_ASSERT_TRUE(count >= 1 && count <= 3);

    ClearRingBuffer();
    RemoveDirRecursive(dir);
}

void test_tvtest_abi_exports() {
    std::cout << "[RUN ] test_tvtest_abi_exports\n";
    TEST_ASSERT_EQ(TVTGetVersion(), static_cast<DWORD>(TVTEST_PLUGIN_VERSION));
    TEST_ASSERT_EQ(TVTGetPluginInfo(nullptr), FALSE);
    TVTest::PluginInfo info{};
    TEST_ASSERT_EQ(TVTGetPluginInfo(&info), TRUE);
    TEST_ASSERT_EQ(info.Type, static_cast<DWORD>(TVTest::PLUGIN_TYPE_NORMAL));
    TEST_ASSERT_EQ(wcscmp(info.pszPluginName, L"TVT Clip Studio"), 0);
    TEST_ASSERT_EQ(CMD_INSTANT_CAPTURE, static_cast<UINT>(3));
}

} // namespace

int main() {
    test_encoders_and_paths();
    test_reload_dynamic_config_clamps();
    test_ring_buffer_ingest_pat_align_and_rollover();
    test_ring_buffer_concurrent_ingest_and_extract();
    test_snapshot_write_and_prune();
    test_tvtest_abi_exports();

    if (g_testFailures == 0) {
        std::cout << "ALL C++ PLUGIN TESTS PASSED (6 suites).\n";
        return 0;
    }
    std::cerr << "FAILED assertions: " << g_testFailures << "\n";
    return 1;
}
