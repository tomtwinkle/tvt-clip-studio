(() => {
  const el = (id) => document.getElementById(id);
  const INSTANCE_ID = (() => {
    const q = new URLSearchParams(location.search).get("instance");
    const m = document.querySelector('meta[name="tvt-instance"]')?.content;
    const n = parseInt(q || m || "1", 10);
    return Number.isFinite(n) && n >= 1 ? n : 1;
  })();
  document.title = `TVT Clip Studio [#${INSTANCE_ID}]`;

  const state = {
    loaded: false,
    path: "",
    channelName: "",
    eventName: "",
    probe: null,
    t: 0,
    trimIn: 0,
    trimOut: 0,
    playing: false,
    playTimer: null,
    deint: "bwdif60",
    crop: null, // {x, y, w, h} in display coords
    draggingCrop: false,
    cropStart: null,
    lastImage: null,
    lastImageEntry: null,
    retiredFrameEntry: null,
    lastResult: null,
    frameInFlight: false,
    frameInFlightTime: null,
    frameInFlightDir: 0,
    frameAbortCtrl: null,
    frameReqSeq: 0,
    pendingFrameReq: null,
    lastSeekDir: 0,
    frameCache: new Map(),
    prefetchAbortCtrl: null,
    prefetchInFlight: new Set(),
    prefetchQueue: [],
    prefetchActiveCount: 0,
    prefetchGen: 0,
    scrubSettleTimer: null,
    activeTab: "still",
    settings: null,
    lastPreviewDir: "",
    displayedTime: null,
    loadId: "",
    pinned: false,
    segments: [],
    activeSegIdx: 0,
    playingSegments: false,
    segDrag: null,
    hasAudio: false,
    audioReady: false,
    audioMuted: localStorage.getItem("tvt_audio_muted") === "1",
    audioVolume: (() => {
      const v = parseFloat(localStorage.getItem("tvt_audio_vol") || "0.8");
      return Number.isFinite(v) ? Math.max(0, Math.min(1, v)) : 0.8;
    })(),
    waveformPeaks: [],
    playRaf: 0,
    lastAudioFrameReqTs: 0,
    videoStreamActive: false,
    videoStreamReady: false,
    videoStreamStart: 0,
    videoStreamEnd: 0,
    videoStreamToken: 0,
    videoStreamAbort: null,
    videoStreamObjectUrl: "",
    videoStreamMediaSource: null,
    videoStreamComplete: false,
    videoStreamUsingMSE: false,
    cachedBounds: null,
    lastBoundsKey: "",
    lastSubRenderKey: "",
    lastHudTimeText: "",
    lastPlayheadRatio: -1,
    nicoDomPool: new Map(),
    audioPollTimer: null,
    selectedSceneTags: new Set(),
    scrollCandidates: [],
    timelineZoom: "all",
    zoomAnchorT: 0,
    aiAnalyzedKey: "",
    nicoComments: [],
    subtitleCues: [],
    dialogueSpans: [],
    dialogueManual: false,
    lastAutoDialogue: "",
    dialogueDismissedKey: "",
    activeView: "studio",
    activeOptSec: "paths",
    previewSub: true,
    previewSubUserToggled: false,
    subtitleFetchInFlight: false,
    previewNico: true,
    nicoTailTimer: null,
    optionsDirty: false,
  };

  const UI_PREFS_KEY = "tvt_ui_prefs_v1";
  const UI_PREF_IDS = [
    ["deintSelect", "value", "deint"],
    ["stillFormat", "value", "stillFormat"],
    ["stitchSampleFps", "value", "stitchSampleFps"],
    ["stitchAutoCrop", "checked", "stitchAutoCrop"],
    ["gifEncoder", "value", "gifEncoder"],
    ["gifFps", "value", "gifFps"],
    ["gifWidth", "value", "gifWidth"],
    ["gifQuality", "value", "gifQuality"],
    ["gifSpeed", "value", "gifSpeed"],
    ["gifBoomerang", "checked", "gifBoomerang"],
    ["gifMaxSizeMB", "value", "gifMaxSizeMB"],
    ["gifCompressLevel", "value", "gifCompressLevel"],
    ["gifXCompat", "checked", "gifXCompat"],
    ["clipPreset", "value", "clipPreset"],
    ["clipCq", "value", "clipCq"],
  ];

  function loadUiPrefs() {
    try {
      const raw = JSON.parse(localStorage.getItem(UI_PREFS_KEY) || "{}");
      if (!raw || typeof raw !== "object") return;
      for (const [id, prop, key] of UI_PREF_IDS) {
        const node = el(id);
        if (!node || raw[key] === undefined || raw[key] === null) continue;
        if (prop === "checked") node.checked = !!raw[key];
        else node.value = String(raw[key]);
      }
      if (el("deintSelect")) state.deint = el("deintSelect").value;
      if (el("gifQualityVal") && el("gifQuality")) el("gifQualityVal").textContent = el("gifQuality").value;
      if (el("clipCqVal") && el("clipCq")) el("clipCqVal").textContent = el("clipCq").value;
      if (typeof raw.previewSubUserToggled === "boolean") state.previewSubUserToggled = raw.previewSubUserToggled;
      if (typeof raw.previewSub === "boolean" && (raw.previewSubUserToggled === true || raw.previewSub === true)) {
        state.previewSub = raw.previewSub;
      }
      if (typeof raw.previewNico === "boolean") state.previewNico = raw.previewNico;
    } catch (_) {
    } finally {
      if (typeof syncPreviewOverlayToggles === "function") syncPreviewOverlayToggles();
    }
  }

  function saveUiPrefs() {
    try {
      const out = {};
      for (const [id, prop, key] of UI_PREF_IDS) {
        const node = el(id);
        if (!node) continue;
        out[key] = prop === "checked" ? !!node.checked : node.value;
      }
      out.previewSub = !!state.previewSub;
      out.previewSubUserToggled = !!state.previewSubUserToggled;
      out.previewNico = !!state.previewNico;
      localStorage.setItem(UI_PREFS_KEY, JSON.stringify(out));
    } catch (_) {}
  }

  function normalizeEnum(val, allowed, fallback) {
    const s = String(val || "").trim().toLowerCase();
    return allowed.includes(s) ? s : fallback;
  }

  function getInstantCaptureMode() {
    return normalizeEnum(el("cfgInstantCaptureMode")?.value || state.settings?.instantCaptureMode, ["single", "with_sub", "with_sub_nico"], "single");
  }

  function syncInstantCaptureLabels() {
    const mode = getInstantCaptureMode();
    const descMap = {
      single: "即座に画像保存: 通常1枚 (オプションで同時保存可・クリップボード非保存)",
      with_sub: "即座に画像保存: 通常・字幕付きを同時保存 (字幕なしは1枚・クリップボード非保存)",
      with_sub_nico: "即座に画像保存: 通常・字幕付き・字幕+ニコニココメント付きを同時保存 (なし時は自動省略・クリップボード非保存)",
    };
    if (el("shortcutDescTvtV")) el("shortcutDescTvtV").textContent = descMap[mode];
  }

  function updateOptionSummaries() {
    const presetMap = {
      anime_ai: "AI アニメ高画質",
      live_ai: "AI 実写高画質",
      fast_deblock: "高速デブロック",
      sharp_deblock: "CAS鮮鋭化",
      pure: "無補正",
    };
    const stillFmtMap = {
      png: "PNG",
      webp_lossless: "WebP可逆",
      webp_q95: "WebP Q95",
      jpg_q98: "JPEG Q98",
    };
    const encMap = {
      gifski: "gifski",
      ffmpeg_palette: "FFmpeg GIF",
      webp_anim: "WebPアニメ",
      apng: "APNG",
    };
    const upscaleScaleMap = {
      "4k": "4K",
      "1.5x": "1.5x",
      "2x": "2x",
      "3x": "3x",
      "4x": "4x",
    };
    const upscaleMethodMap = {
      lanczos: "Lanczos",
      spline: "Spline",
      bicubic: "Bicubic",
      realesrgan_anime: "ESRGAN-v3",
      realesrgan_x4plus_anime: "ESRGAN-x4a",
      realesrgan_x4plus: "ESRGAN-x4",
    };
    const formatUpscaleSummaryTag = () => {
      const sKey = normalizeEnum(el("cfgUpscaleScale")?.value || state.settings?.upscaleScale, ["4k", "1.5x", "2x", "3x", "4x"], "4k");
      const mKey = normalizeEnum(
        el("cfgUpscaleMethod")?.value || state.settings?.upscaleMethod,
        ["lanczos", "spline", "bicubic", "realesrgan_anime", "realesrgan_x4plus_anime", "realesrgan_x4plus"],
        "lanczos"
      );
      return `${upscaleScaleMap[sKey] || "4K"}(${upscaleMethodMap[mKey] || "Lanczos"})`;
    };
    const stillEl = el("stillSummaryText");
    if (stillEl) {
      const pKey = el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai";
      const fKey = el("stillFormat")?.value || "png";
      const up4kOn = el("cfgUpscale4K") ? el("cfgUpscale4K").checked : !!state.settings?.upscale4K;
      const metaOn = el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true;
      const aiOn = metaOn && (el("cfgAutoLocalAIMetadata") ? el("cfgAutoLocalAIMetadata").checked : true);
      stillEl.textContent = `${presetMap[pKey] || pKey} / ${stillFmtMap[fKey] || fKey}${up4kOn ? ` / ${formatUpscaleSummaryTag()}` : ""}${metaOn ? " / メタ埋込ON" : ""}${aiOn ? " / AI自動" : ""}`;
    }
    const gifEl = el("gifSummaryText");
    if (gifEl) {
      const enc = encMap[el("gifEncoder")?.value || "gifski"] || "gifski";
      const fps = el("gifFps")?.value || "24";
      const w = el("gifWidth")?.value || "720";
      const spd = el("gifSpeed")?.value || "1.0";
      const lim = Number(el("gifMaxSizeMB")?.value || 0);
      const bnc = !!el("gifBoomerang")?.checked;
      const xOn = (el("gifEncoder")?.value === "gifski" || el("gifEncoder")?.value === "ffmpeg_palette") && (el("gifXCompat") ? el("gifXCompat").checked : true);
      gifEl.textContent = `${enc} / ${fps}fps / ${w}px / ${spd}x${lim > 0 ? ` / <=${lim}MB` : ""}${bnc ? " / 往復" : ""}${xOn ? " / 標準GIF89a" : ""}`;
    }
    const clipEl = el("clipSummaryText");
    if (clipEl) {
      const pr = el("clipPreset")?.value || "nvenc_h264_60";
      const cq = el("clipCq")?.value || "17";
      clipEl.textContent = pr === "lossless_ts" ? "無再エンコード TS" : `品質 CQ ${cq}`;
    }
    const stitchEl = el("stitchSummaryText");
    if (stitchEl) {
      const sfps = el("stitchSampleFps")?.value || "12";
      const logoOn = el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true;
      const cropOn = el("stitchAutoCrop") ? el("stitchAutoCrop").checked : true;
      const stitchUpOn = el("cfgStitchUpscale") ? el("cfgStitchUpscale").checked : !!state.settings?.stitchUpscale;
      const fKey = el("stillFormat")?.value || "png";
      stitchEl.textContent = `${sfps}fps解析 / ロゴ軽減${logoOn ? "ON" : "OFF"} / 自動トリム${cropOn ? "ON" : "OFF"} / ${stillFmtMap[fKey] || fKey}${stitchUpOn ? ` / ${formatUpscaleSummaryTag()}` : ""}`;
    }
    updateClipOverlayAvailability();
  }

  function showToast(msg) {
    const t = el("toast");
    t.textContent = msg;
    t.classList.add("show");
    clearTimeout(showToast._timer);
    showToast._timer = setTimeout(() => t.classList.remove("show"), 3200);
  }

  function updateStatusBadge(autoStatus, connected = true) {
    const b = el("connBadge");
    if (!b) return;
    if (!connected) {
      b.className = "status-pill down";
      b.textContent = "サーバー未接続 (再接続中...)";
      return;
    }
    if (autoStatus && autoStatus.active) {
      b.className = "status-pill auto";
      const modeLabel = autoStatus.mode === "scene" ? "シーン" : "定期";
      b.textContent = `自動連写 ON (${modeLabel}): 保存 ${autoStatus.saved} / スキップ ${autoStatus.skipped}`;
    } else {
      b.className = "status-pill ok";
      b.textContent = "接続OK";
    }
  }

  function fmtTime(sec) {
    const s = Math.max(0, Number(sec) || 0);
    const m = Math.floor(s / 60);
    const rem = (s - m * 60).toFixed(3).padStart(6, "0");
    return `${String(m).padStart(2, "0")}:${rem}`;
  }

  function effFps() {
    const base = state.probe ? state.probe.fps : 29.97;
    if (state.deint === "bwdif60" || state.deint === "estdif60") return base * 2;
    if (state.deint === "ivtc24") return base * 0.8;
    return base;
  }

  function previewCacheFps() {
    const base = state.probe ? state.probe.fps : 29.97;
    if (state.deint === "bwdif60" || state.deint === "estdif60") return base * 2;
    return base;
  }

  function clampTime(val) {
    const dur = state.probe ? Math.max(0.05, state.probe.duration) : 1.0;
    return Math.max(0, Math.min(dur - 0.01, Number(val) || 0));
  }

  function snapFrame(t) {
    const fps = effFps();
    return clampTime(Math.round((Number(t) || 0) * fps) / fps);
  }

  function minSegSpan() {
    return Math.max(0.04, 1.0 / effFps());
  }

  function getTimelineWindow() {
    const dur = state.probe ? Math.max(0.05, state.probe.duration) : 5.0;
    const z = state.timelineZoom || "all";
    if (z === "all" || dur <= 20) {
      return { vStart: 0, vEnd: dur, vSpan: dur };
    }
    const spanReq = z === "20s" ? 20.0 : 120.0;
    const vSpan = Math.min(dur, spanReq);
    const center = Number.isFinite(state.zoomAnchorT) ? state.zoomAnchorT : (Number(state.t) || 0);
    let vStart = center - vSpan * 0.5;
    if (vStart < 0) vStart = 0;
    if (vStart + vSpan > dur) vStart = Math.max(0, dur - vSpan);
    return { vStart, vEnd: vStart + vSpan, vSpan };
  }

  function ensureActiveSegments() {
    const dur = state.probe ? Math.max(0.1, state.probe.duration) : 5.0;
    if (!state.segments || !state.segments.length) {
      state.segments = [{ start: Math.max(0, state.trimIn || 0), end: Math.min(dur, state.trimOut || dur) }];
      state.activeSegIdx = 0;
    }
    state.activeSegIdx = Math.max(0, Math.min(state.segments.length - 1, state.activeSegIdx));
  }

  function sortSegmentsKeepingActive(targetObj) {
    state.segments.sort((a, b) => a.start - b.start);
    const idx = targetObj ? state.segments.indexOf(targetObj) : 0;
    state.activeSegIdx = idx >= 0 ? idx : 0;
  }

  function renderPinBtn() {
    const btn = el("btnPinSession");
    if (!btn) return;
    btn.classList.toggle("pinned", !!state.pinned);
    btn.setAttribute("aria-pressed", state.pinned ? "true" : "false");
    btn.textContent = state.pinned ? "保護中" : "保護";
  }

  function renderSegmentsUI() {
    if (!state.probe) return;
    ensureActiveSegments();
    const dur = Math.max(0.01, state.probe.duration);
    const { vStart, vEnd, vSpan } = getTimelineWindow();
    const active = state.segments[state.activeSegIdx];
    state.trimIn = active.start;
    state.trimOut = active.end;

    const tl = el("timelineSegments");
    const chips = el("segmentChips");
    if (tl) {
      tl.innerHTML = "";
      const trackW = el("timelineTrack")?.clientWidth || 800;
      state.segments.forEach((seg, i) => {
        if (seg.end < vStart || seg.start > vEnd) return;
        const clStart = Math.max(vStart, seg.start);
        const clEnd = Math.min(vEnd, seg.end);
        const blk = document.createElement("div");
        const pxW = ((clEnd - clStart) / vSpan) * trackW;
        blk.className = "seg-block" + (i === state.activeSegIdx ? " active" : "") + (pxW < 36 ? " narrow" : "");
        blk.style.left = `${((clStart - vStart) / vSpan) * 100}%`;
        blk.style.width = `${Math.max(0.4, ((clEnd - clStart) / vSpan) * 100)}%`;

        const hL = document.createElement("div");
        hL.className = "seg-handle";
        hL.dataset.role = "left";
        hL.dataset.segIdx = String(i);

        const body = document.createElement("div");
        body.className = "seg-body";
        body.dataset.role = "body";
        body.dataset.segIdx = String(i);

        const lbl = document.createElement("span");
        lbl.className = "seg-label";
        lbl.textContent = `#${i + 1}`;
        body.appendChild(lbl);

        if (state.segments.length > 1) {
          const del = document.createElement("button");
          del.type = "button";
          del.className = "seg-del";
          del.textContent = "×";
          del.title = "この区間を削除";
          del.dataset.role = "del";
          del.dataset.segIdx = String(i);
          body.appendChild(del);
        }

        const hR = document.createElement("div");
        hR.className = "seg-handle";
        hR.dataset.role = "right";
        hR.dataset.segIdx = String(i);

        blk.appendChild(hL);
        blk.appendChild(body);
        blk.appendChild(hR);
        tl.appendChild(blk);
      });
    }

    let totalDur = 0;
    if (chips) {
      chips.innerHTML = "";
      state.segments.forEach((seg, i) => {
        totalDur += Math.max(0, seg.end - seg.start);
        const chip = document.createElement("div");
        chip.className = "seg-chip" + (i === state.activeSegIdx ? " active" : "");
        const span = (seg.end - seg.start).toFixed(2);
        const txt = document.createElement("span");
        txt.textContent = `#${i + 1} ${fmtTime(seg.start)}〜${fmtTime(seg.end)} (${span}s)`;
        chip.appendChild(txt);
        chip.addEventListener("click", () => {
          state.activeSegIdx = i;
          updateRangeUI();
          seekTo(seg.start);
        });
        if (state.segments.length > 1) {
          const del = document.createElement("button");
          del.type = "button";
          del.className = "seg-chip-del";
          del.textContent = "×";
          del.title = "区間を削除";
          del.addEventListener("click", (ev) => {
            ev.stopPropagation();
            removeSegment(i);
          });
          chip.appendChild(del);
        }
        chips.appendChild(chip);
      });
    } else {
      for (const s of state.segments) totalDur += Math.max(0, s.end - s.start);
    }

    const sumEl = el("gifSegSummary");
    if (sumEl) {
      if (state.segments.length === 1) {
        sumEl.textContent = `選択区間: 1区間 (${totalDur.toFixed(2)}s)`;
      } else {
        sumEl.textContent = `結合対象: ${state.segments.length}区間 (合計 ${totalDur.toFixed(2)}s) を順番に連結`;
      }
    }
    const clipEl = el("clipSegSummary");
    if (clipEl) {
      const activeSpan = Math.max(0, active.end - active.start).toFixed(2);
      const segLabel = state.segments.length > 1 ? `区間#${state.activeSegIdx + 1}` : "切り出し区間";
      clipEl.textContent = `${segLabel}: ${fmtTime(active.start)} 〜 ${fmtTime(active.end)} (${activeSpan}s)`;
    }
    const stitchEl = el("stitchSegSummary");
    if (stitchEl) {
      const activeSpan = Math.max(0, active.end - active.start).toFixed(2);
      stitchEl.textContent = `結合区間: ${fmtTime(active.start)} 〜 ${fmtTime(active.end)} (${activeSpan}s)`;
    }
  }

  function removeSegment(idx) {
    if (state.segments.length <= 1) return;
    state.segments.splice(idx, 1);
    state.activeSegIdx = Math.max(0, Math.min(state.segments.length - 1, idx));
    updateRangeUI();
  }

  function updateRangeUI() {
    if (!state.probe) return;
    renderSegmentsUI();
    const dur = Math.max(0.01, state.probe.duration);
    const { vStart, vSpan } = getTimelineWindow();
    const active = state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    const ratio = Math.max(0, Math.min(1, (state.t - vStart) / Math.max(0.01, vSpan)));
    el("timelinePlayhead").style.left = `${ratio * 100}%`;
    const activeSpan = (active.end - active.start).toFixed(2);
    const fmtRng = (a, b) => dur >= 120 ? `${fmtTime(a)} 〜 ${fmtTime(b)}` : `${a.toFixed(2)}s 〜 ${b.toFixed(2)}s`;
    if (state.segments.length > 1) {
      const total = state.segments.reduce((acc, s) => acc + Math.max(0, s.end - s.start), 0);
      el("rangeReadout").textContent = `区間#${state.activeSegIdx + 1}: ${fmtRng(active.start, active.end)} (${activeSpan}s) / 計${state.segments.length}区間 ${total.toFixed(2)}s`;
    } else {
      el("rangeReadout").textContent = `区間: ${fmtRng(active.start, active.end)} (${activeSpan}s)`;
    }
    const showT = state.displayedTime !== null ? state.displayedTime : state.t;
    el("hudTime").textContent = `${fmtTime(showT)} / ${fmtTime(dur)}`;
    updatePreviewSubtitleOverlay(getPreviewSubTime());
    syncAutoDialogue(showT);
    updatePreviewNicoOverlay(getPreviewNicoTime());
  }

  function getPreviewSubTime() {
    if (state.playing || state.playingSegments) return state.t;
    return state.displayedTime !== null ? state.displayedTime : state.t;
  }

  function getPreviewNicoTime() {
    if (state.playing || state.playingSegments) return state.t;
    return state.displayedTime !== null ? state.displayedTime : state.t;
  }

  function syncPreviewNicoBounds(force) {
    const ov = el("previewNicoOverlay");
    const vid = el("previewVideo");
    const canvas = el("previewCanvas");
    if (!canvas || canvas.clientWidth <= 0 || canvas.clientHeight <= 0) {
      if (state.lastBoundsKey !== "empty" || force) {
        state.lastBoundsKey = "empty";
        state.cachedBounds = null;
        for (const node of [ov, vid]) {
          if (!node) continue;
          node.style.left = "";
          node.style.top = "";
          node.style.width = "";
          node.style.height = "";
          node.style.right = "";
          node.style.bottom = "";
        }
      }
      return null;
    }
    let left = canvas.offsetLeft;
    let top = canvas.offsetTop;
    let width = canvas.clientWidth;
    let height = canvas.clientHeight;
    if (canvas.width > 0 && canvas.height > 0 && width > 0 && height > 0) {
      const srcRatio = canvas.width / canvas.height;
      const boxRatio = width / height;
      if (Math.abs(srcRatio - boxRatio) > 0.002) {
        if (srcRatio > boxRatio) {
          const renderedH = width / srcRatio;
          top += (height - renderedH) / 2;
          height = renderedH;
        } else {
          const renderedW = height * srcRatio;
          left += (width - renderedW) / 2;
          width = renderedW;
        }
      }
    }
    const key = `${left.toFixed(1)}|${top.toFixed(1)}|${width.toFixed(1)}|${height.toFixed(1)}`;
    if (force || key !== state.lastBoundsKey) {
      state.lastBoundsKey = key;
      for (const node of [ov, vid]) {
        if (!node) continue;
        node.style.left = `${left.toFixed(1)}px`;
        node.style.top = `${top.toFixed(1)}px`;
        node.style.width = `${width.toFixed(1)}px`;
        node.style.height = `${height.toFixed(1)}px`;
        node.style.right = "auto";
        node.style.bottom = "auto";
      }
      clearNicoDomPool();
      state.lastSubRenderKey = "";
    }
    state.cachedBounds = { left, top, width, height };
    return state.cachedBounds;
  }

  function updatePlayheadAndHud() {
    if (!state.probe) return;
    const dur = Math.max(0.01, state.probe.duration);
    let { vStart, vEnd, vSpan } = getTimelineWindow();
    if (!state.segDrag && state.timelineZoom && state.timelineZoom !== "all" && (state.t < vStart || state.t > vEnd)) {
      state.zoomAnchorT = state.t;
      ({ vStart, vEnd, vSpan } = getTimelineWindow());
      renderSegmentsUI();
      drawWaveform();
    }
    const ratio = Math.max(0, Math.min(1, (state.t - vStart) / Math.max(0.01, vSpan)));
    if (Math.abs(ratio - state.lastPlayheadRatio) >= 0.0001) {
      state.lastPlayheadRatio = ratio;
      el("timelinePlayhead").style.left = `${(ratio * 100).toFixed(4)}%`;
    }
    const showT = state.displayedTime !== null ? state.displayedTime : state.t;
    const hudTxt = `${fmtTime(showT)} / ${fmtTime(dur)}`;
    if (hudTxt !== state.lastHudTimeText) {
      state.lastHudTimeText = hudTxt;
      el("hudTime").textContent = hudTxt;
    }
    updatePreviewSubtitleOverlay(getPreviewSubTime());
    if (!state.videoStreamActive) {
      syncAutoDialogue(showT);
    }
    updatePreviewNicoOverlay(getPreviewNicoTime());
  }

  function drawCropOverlay(ctx, canvas) {
    if (state.crop && state.crop.w > 8 && state.crop.h > 8) {
      ctx.save();
      ctx.fillStyle = "rgba(0, 0, 0, 0.52)";
      ctx.beginPath();
      ctx.rect(0, 0, canvas.width, canvas.height);
      ctx.rect(state.crop.x, state.crop.y, state.crop.w, state.crop.h);
      ctx.fill("evenodd");
      ctx.strokeStyle = "#e6eaf0";
      ctx.lineWidth = Math.max(2, Math.round(canvas.width / 640));
      ctx.strokeRect(state.crop.x, state.crop.y, state.crop.w, state.crop.h);
      ctx.restore();
      el("hudCrop").style.display = "block";
      el("hudCrop").textContent = `CROP ${Math.round(state.crop.w)}×${Math.round(state.crop.h)}`;
    } else {
      el("hudCrop").style.display = "none";
    }
  }

  const MAX_CLIENT_FRAME_CACHE = 160;

  function frameCacheKey(t) {
    const fps = previewCacheFps();
    const idx = Math.max(0, Math.round(clampTime(t) * fps));
    return `${state.loadId}|${state.deint}|${idx}`;
  }

  function releaseFrameEntry(entry) {
    if (!entry) return;
    if (entry.isBitmap && entry.img && typeof entry.img.close === "function") {
      try { entry.img.close(); } catch (_) {}
    } else if (entry.objectUrl) {
      try { URL.revokeObjectURL(entry.objectUrl); } catch (_) {}
    }
  }

  function getClientCachedFrame(key) {
    const entry = state.frameCache.get(key);
    if (!entry) return null;
    state.frameCache.delete(key);
    state.frameCache.set(key, entry);
    return entry;
  }

  function putClientCachedFrame(key, entry) {
    if (!key || !entry) return;
    const existing = state.frameCache.get(key);
    if (existing) {
      if (existing !== entry) {
        if (existing === state.lastImageEntry) {
          if (state.retiredFrameEntry && state.retiredFrameEntry !== existing) {
            releaseFrameEntry(state.retiredFrameEntry);
          }
          state.retiredFrameEntry = existing;
        } else {
          releaseFrameEntry(existing);
        }
      }
      state.frameCache.delete(key);
    }
    state.frameCache.set(key, entry);
    while (state.frameCache.size > MAX_CLIENT_FRAME_CACHE) {
      let evicted = false;
      for (const [oldKey, oldEntry] of state.frameCache.entries()) {
        if (oldEntry === state.lastImageEntry) continue;
        state.frameCache.delete(oldKey);
        releaseFrameEntry(oldEntry);
        evicted = true;
        break;
      }
      if (!evicted) break;
    }
  }

  function clearClientFrameCache(keepVisibleImage = false) {
    state.frameReqSeq++;
    if (state.frameAbortCtrl) {
      try { state.frameAbortCtrl.abort(); } catch (_) {}
      state.frameAbortCtrl = null;
    }
    state.frameInFlight = false;
    state.frameInFlightTime = null;
    state.frameInFlightDir = 0;
    state.pendingFrameReq = null;
    state.prefetchGen++;
    if (state.prefetchAbortCtrl) {
      try { state.prefetchAbortCtrl.abort(); } catch (_) {}
      state.prefetchAbortCtrl = null;
    }
    state.prefetchQueue = [];
    state.prefetchInFlight.clear();
    state.prefetchActiveCount = 0;
    if (state.scrubSettleTimer) {
      clearTimeout(state.scrubSettleTimer);
      state.scrubSettleTimer = null;
    }
    for (const entry of state.frameCache.values()) {
      if (keepVisibleImage && entry === state.lastImageEntry) {
        if (state.retiredFrameEntry && state.retiredFrameEntry !== entry) {
          releaseFrameEntry(state.retiredFrameEntry);
        }
        state.retiredFrameEntry = entry;
      } else {
        releaseFrameEntry(entry);
      }
    }
    state.frameCache.clear();
    if (!keepVisibleImage) {
      if (state.retiredFrameEntry) {
        releaseFrameEntry(state.retiredFrameEntry);
        state.retiredFrameEntry = null;
      }
      if (state.lastImageEntry && state.lastImageEntry !== state.retiredFrameEntry) {
        releaseFrameEntry(state.lastImageEntry);
      }
      state.lastImageEntry = null;
      state.lastImage = null;
    }
  }

  async function decodeFrameBlob(blob) {
    if (typeof createImageBitmap === "function") {
      const bitmap = await createImageBitmap(blob);
      return { img: bitmap, isBitmap: true, objectUrl: "" };
    }
    const objUrl = URL.createObjectURL(blob);
    const img = new Image();
    try {
      await new Promise((resolve, reject) => {
        img.onload = resolve;
        img.onerror = reject;
        img.src = objUrl;
      });
    } catch (err) {
      URL.revokeObjectURL(objUrl);
      throw err;
    }
    return { img, isBitmap: false, objectUrl: objUrl };
  }

  function applyDisplayedFrame(entry) {
    if (!entry || !entry.img) return;
    state.lastImage = entry.img;
    state.lastImageEntry = entry;
    if (state.retiredFrameEntry && state.retiredFrameEntry !== entry) {
      releaseFrameEntry(state.retiredFrameEntry);
      state.retiredFrameEntry = null;
    }
    drawCanvas();
    const actHdr = entry.actualTime;
    if (Number.isFinite(actHdr)) {
      state.displayedTime = actHdr;
      const dur = state.probe ? Math.max(0.01, state.probe.duration) : 1.0;
      const hudTxt = `${fmtTime(actHdr)} / ${fmtTime(dur)}`;
      if (hudTxt !== state.lastHudTimeText) {
        state.lastHudTimeText = hudTxt;
        el("hudTime").textContent = hudTxt;
      }
      updatePreviewSubtitleOverlay(actHdr);
      syncAutoDialogue(actHdr);
    }
    updatePreviewNicoOverlay(getPreviewNicoTime());
  }

  function warmServerWindow(t, dir) {
    if (!state.loaded || !state.probe || state.playing || state.playingSegments) return;
    const url = `/api/frame?instance=${INSTANCE_ID}&t=${encodeURIComponent(clampTime(t).toFixed(4))}&deint=${encodeURIComponent(state.deint)}&fmt=jpg&path=${encodeURIComponent(state.path || "")}&dir=${dir || 0}&prefetch=1`;
    fetch(url).catch(() => {});
  }

  function pumpClientPrefetch() {
    if (!state.loaded || !state.probe || state.playing || state.playingSegments || state.draggingCrop) return;
    if (state.frameInFlight) return;
    const pfGen = state.prefetchGen;
    const reqLoadId = state.loadId;
    const reqDeint = state.deint;
    const reqPath = state.path || "";
    while (state.prefetchActiveCount < 2 && state.prefetchQueue.length > 0) {
      const item = state.prefetchQueue.shift();
      if (!item || state.frameCache.has(item.key) || state.prefetchInFlight.has(item.key)) {
        continue;
      }
      if (!state.prefetchAbortCtrl) {
        state.prefetchAbortCtrl = new AbortController();
      }
      const ac = state.prefetchAbortCtrl;
      state.prefetchInFlight.add(item.key);
      state.prefetchActiveCount++;
      const url = `/api/frame?instance=${INSTANCE_ID}&t=${encodeURIComponent(item.t.toFixed(4))}&deint=${encodeURIComponent(reqDeint)}&fmt=jpg&path=${encodeURIComponent(reqPath)}&dir=${item.dir || 0}&mode=step`;
      fetch(url, { signal: ac.signal })
        .then(async (res) => {
          if (!res.ok) return;
          const actHdr = parseFloat(res.headers.get("X-Actual-Time"));
          const blob = await res.blob();
          const entry = await decodeFrameBlob(blob);
          entry.actualTime = Number.isFinite(actHdr) ? actHdr : item.t;
          if (state.prefetchGen !== pfGen || state.loadId !== reqLoadId || state.deint !== reqDeint) {
            releaseFrameEntry(entry);
            return;
          }
          if (state.frameCache.has(item.key)) {
            releaseFrameEntry(entry);
            return;
          }
          putClientCachedFrame(item.key, entry);
        })
        .catch(() => {})
        .finally(() => {
          if (state.prefetchGen === pfGen) {
            state.prefetchInFlight.delete(item.key);
            if (state.prefetchActiveCount > 0) state.prefetchActiveCount--;
            pumpClientPrefetch();
          }
        });
    }
  }

  function scheduleClientPrefetch(t, dir, mode, stepSec) {
    if (!state.loaded || !state.probe || state.playing || state.playingSegments || state.draggingCrop) return;
    const dur = Math.max(0.05, state.probe.duration);
    const fps = effFps();
    const candidates = [];
    if (mode === "jump" && Math.abs(stepSec || 0) >= 0.45 && Math.abs(stepSec || 0) <= 2.5) {
      const d = dir || (stepSec >= 0 ? 1 : -1);
      candidates.push(
        { t: t + stepSec, dir: d },
        { t: t + 2 * stepSec, dir: d },
        { t: t + d / fps, dir: d },
        { t: t - d / fps, dir: -d }
      );
    } else {
      const d = dir || (t > dur - 1.5 ? -1 : 1);
      for (let k = 1; k <= 6; k++) {
        candidates.push({ t: t + (d * k) / fps, dir: d });
      }
      candidates.push({ t: t - d / fps, dir: -d });
      candidates.push({ t: t + d * 1.0, dir: d });
    }
    const seen = new Set();
    const nextQueue = [];
    for (const c of candidates) {
      if (nextQueue.length >= 8) break;
      const ct = clampTime(c.t);
      const key = frameCacheKey(ct);
      if (seen.has(key) || state.frameCache.has(key) || state.prefetchInFlight.has(key)) continue;
      seen.add(key);
      nextQueue.push({ key, t: ct, dir: c.dir });
    }
    state.prefetchQueue = nextQueue;
    pumpClientPrefetch();
  }

  function drawCanvas() {
    const canvas = el("previewCanvas");
    const ctx = canvas.getContext("2d");
    if (state.videoStreamReady) {
      ctx.clearRect(0, 0, canvas.width, canvas.height);
      drawCropOverlay(ctx, canvas);
      syncPreviewNicoBounds();
      return;
    }
    if (!state.lastImage) {
      ctx.fillStyle = "#000";
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      return;
    }
    const imgW = state.lastImage.naturalWidth || state.lastImage.width || (state.probe ? state.probe.displayWidth : 0);
    const imgH = state.lastImage.naturalHeight || state.lastImage.height || (state.probe ? state.probe.displayHeight : 0);
    const targetW = (state.probe && state.probe.displayWidth > 0) ? state.probe.displayWidth : imgW;
    const targetH = (state.probe && state.probe.displayHeight > 0) ? state.probe.displayHeight : imgH;
    if (targetW > 0 && targetH > 0 && (canvas.width !== targetW || canvas.height !== targetH)) {
      canvas.width = targetW;
      canvas.height = targetH;
    }
    ctx.drawImage(state.lastImage, 0, 0, canvas.width, canvas.height);
    drawCropOverlay(ctx, canvas);
    syncPreviewNicoBounds();
  }

  async function fetchFrame(t, reqOpts = {}) {
    if (!state.loaded) return;
    const targetT = clampTime(t);
    const dir = typeof reqOpts.dir === "number" ? (reqOpts.dir < 0 ? -1 : reqOpts.dir > 0 ? 1 : 0) : (state.lastSeekDir || 0);
    const mode = typeof reqOpts.mode === "string" ? reqOpts.mode : "";
    const stepSec = typeof reqOpts.stepSec === "number" && Number.isFinite(reqOpts.stepSec) ? reqOpts.stepSec : 0;
    const key = frameCacheKey(targetT);

    // Tier-1 client ImageBitmap cache hit (< 1ms synchronous draw)
    const cached = getClientCachedFrame(key);
    if (cached) {
      state.frameReqSeq++;
      if (state.frameAbortCtrl) {
        const oldAc = state.frameAbortCtrl;
        state.frameAbortCtrl = null;
        state.frameInFlight = false;
        state.frameInFlightTime = null;
        state.frameInFlightDir = 0;
        try { oldAc.abort(); } catch (_) {}
      }
      state.pendingFrameReq = null;
      if (!state.videoStreamActive) {
        applyDisplayedFrame(cached);
      }
      if (mode === "scrub") {
        clearTimeout(state.scrubSettleTimer);
        state.scrubSettleTimer = setTimeout(() => warmServerWindow(targetT, dir), 180);
      } else {
        scheduleClientPrefetch(targetT, dir, mode, stepSec);
      }
      return;
    }

    if (state.frameInFlight) {
      const farOrJump =
        mode === "jump" ||
        mode === "scrub" ||
        Math.abs(targetT - (state.frameInFlightTime !== null ? state.frameInFlightTime : targetT)) > 0.55 ||
        (dir !== 0 && state.frameInFlightDir !== 0 && dir !== state.frameInFlightDir);
      if (!farOrJump) {
        state.pendingFrameReq = { t: targetT, dir, mode, stepSec };
        return;
      }
      if (state.frameAbortCtrl) {
        const oldAc = state.frameAbortCtrl;
        state.frameAbortCtrl = null;
        state.frameInFlight = false;
        state.frameInFlightTime = null;
        state.frameInFlightDir = 0;
        try { oldAc.abort(); } catch (_) {}
      }
      state.pendingFrameReq = null;
    }

    const ac = new AbortController();
    const seq = ++state.frameReqSeq;
    const reqLoadId = state.loadId;
    const reqDeint = state.deint;
    state.frameAbortCtrl = ac;
    state.frameInFlight = true;
    state.frameInFlightTime = targetT;
    state.frameInFlightDir = dir;
    try {
      const url =
        `/api/frame?instance=${INSTANCE_ID}` +
        `&t=${encodeURIComponent(targetT.toFixed(4))}` +
        `&deint=${encodeURIComponent(reqDeint)}` +
        `&fmt=jpg&path=${encodeURIComponent(state.path || "")}` +
        `&dir=${dir}&mode=${encodeURIComponent(mode)}&step=${encodeURIComponent(stepSec.toFixed(3))}`;
      const res = await fetch(url, { signal: ac.signal });
      if (!res.ok) return;
      const actHdr = parseFloat(res.headers.get("X-Actual-Time"));
      const blob = await res.blob();
      const entry = await decodeFrameBlob(blob);
      entry.actualTime = Number.isFinite(actHdr) ? actHdr : targetT;
      if (state.loadId !== reqLoadId || state.deint !== reqDeint) {
        releaseFrameEntry(entry);
        return;
      }
      if (state.frameCache.has(key)) {
        releaseFrameEntry(entry);
      } else {
        putClientCachedFrame(key, entry);
      }
      const displayEntry = state.frameCache.get(key) || entry;
      if (state.videoStreamActive || seq !== state.frameReqSeq) return;
      applyDisplayedFrame(displayEntry);
      if (mode === "scrub") {
        clearTimeout(state.scrubSettleTimer);
        state.scrubSettleTimer = setTimeout(() => warmServerWindow(targetT, dir), 180);
      } else {
        scheduleClientPrefetch(targetT, dir, mode, stepSec);
      }
    } catch (err) {
      if (err && err.name === "AbortError") return;
    } finally {
      if (state.frameAbortCtrl === ac) {
        state.frameAbortCtrl = null;
        state.frameInFlight = false;
        state.frameInFlightTime = null;
        state.frameInFlightDir = 0;
      }
      if (!state.frameInFlight) {
        if (state.pendingFrameReq !== null) {
          const next = state.pendingFrameReq;
          state.pendingFrameReq = null;
          fetchFrame(next.t, next);
        } else {
          pumpClientPrefetch();
        }
      }
    }
  }

  function seekTo(newT, opts = {}) {
    if (!state.probe) return;
    if (opts.pausePlayback && (state.playing || state.playingSegments)) {
      stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true });
    }
    const prevT = state.t;
    state.t = Math.max(0, Math.min(state.probe.duration - 0.01, newT));
    state.displayedTime = state.t;
    const delta = state.t - prevT;
    const dir = delta > 1e-6 ? 1 : (delta < -1e-6 ? -1 : (typeof opts.dir === "number" ? opts.dir : (state.lastSeekDir || 0)));
    if (dir !== 0) state.lastSeekDir = dir;
    const mode = opts.mode || (Math.abs(delta) >= 2.0 ? "scrub" : Math.abs(delta) >= 0.45 ? "jump" : "step");
    const stepSec = typeof opts.stepSec === "number" ? opts.stepSec : delta;
    if (!state.segDrag && state.timelineZoom && state.timelineZoom !== "all") {
      const { vStart, vEnd } = getTimelineWindow();
      if (state.t < vStart || state.t > vEnd) {
        state.zoomAnchorT = state.t;
        drawWaveform();
      }
    }
    const audio = el("previewAudio");
    if (audio && state.audioReady && !audio.paused && opts.syncAudio !== false) {
      try {
        if (Math.abs((audio.currentTime || 0) - state.t) > 0.02) {
          audio.currentTime = state.t;
        }
      } catch (_) {}
    }
    if (opts.updateSegments === true) {
      updateRangeUI();
    } else {
      updatePlayheadAndHud();
    }
    if (!opts.pausePlayback && state.videoStreamActive) {
      const video = el("previewVideo");
      if (state.videoStreamReady && state.videoStreamUsingMSE && video && video.buffered && video.buffered.length > 0) {
        const relT = state.t - state.videoStreamStart;
        const bStart = video.buffered.start(0);
        const bEnd = video.buffered.end(video.buffered.length - 1);
        if (relT >= bStart && relT <= bEnd - 0.1) {
          try {
            video.currentTime = Math.max(bStart, relT);
            return;
          } catch (_) {}
        }
      }
      if (state.playing) {
        startStreamPlay(state.t);
        return;
      }
      if (state.playingSegments && state.segments.length > 0) {
        startSegmentStream(state.activeSegIdx, state.t);
        return;
      }
    }
    fetchFrame(state.t, { dir, mode, stepSec });
  }

  function syncAudioControls() {
    const audio = el("previewAudio");
    const video = el("previewVideo");
    const btn = el("btnAudioMute");
    const vol = el("audioVolume");
    const status = el("audioStatus");
    if (audio) {
      audio.muted = !!state.audioMuted;
      audio.volume = state.audioVolume;
    }
    if (video) {
      video.muted = !!state.audioMuted;
      video.volume = state.audioVolume;
    }
    if (btn) {
      btn.setAttribute("aria-pressed", state.audioMuted ? "true" : "false");
      btn.textContent = state.audioMuted ? "ミュート解除" : "ミュート";
      btn.title = state.audioMuted ? "ミュート解除 (M)" : "音声ミュート (M)";
    }
    if (vol) vol.value = String(state.audioVolume);
    if (status) {
      if (!state.loaded) status.textContent = "";
      else if (state.audioReady && state.hasAudio) status.textContent = "音声同期OK";
      else if (state.hasAudio) status.textContent = "音声解析中...";
      else status.textContent = "音声なし";
    }
  }

  function drawWaveform() {
    const canvas = el("waveformCanvas");
    const track = el("timelineTrack");
    if (!canvas || !track) return;
    const rect = track.getBoundingClientRect();
    const w = Math.max(10, Math.round(rect.width));
    const h = Math.max(10, Math.round(rect.height));
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    if (canvas.width !== w * dpr || canvas.height !== h * dpr) {
      canvas.width = w * dpr;
      canvas.height = h * dpr;
    }
    const ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    const allPeaks = state.waveformPeaks || [];
    if (!allPeaks.length) return;
    const dur = state.probe ? Math.max(0.05, state.probe.duration) : 1.0;
    const { vStart, vEnd } = getTimelineWindow();
    const i0 = Math.max(0, Math.floor((vStart / dur) * allPeaks.length));
    const i1 = Math.min(allPeaks.length, Math.max(i0 + 1, Math.ceil((vEnd / dur) * allPeaks.length)));
    const peaks = allPeaks.slice(i0, i1);

    ctx.fillStyle = "rgba(8, 10, 13, 0.38)";
    ctx.fillRect(0, h * 0.45, w, h * 0.55);

    const n = peaks.length;
    const step = w / n;
    const barW = Math.max(1, step * 0.72);
    const maxBarH = h * 0.74;
    ctx.fillStyle = "rgba(76, 116, 201, 0.46)";
    for (let i = 0; i < n; i++) {
      const amp = Math.max(0.03, Math.min(1, Number(peaks[i]) || 0));
      const bh = amp * maxBarH;
      const x = i * step;
      const y = h - bh;
      ctx.fillRect(x, y, barW, bh);
    }
    ctx.fillStyle = "rgba(167, 192, 242, 0.78)";
    for (let i = 0; i < n; i++) {
      const amp = Math.max(0.03, Math.min(1, Number(peaks[i]) || 0));
      const bh = amp * maxBarH;
      const x = i * step;
      ctx.fillRect(x, h - bh, barW, Math.min(2, bh));
    }
  }

  function applyAudioReadyData(data) {
    state.hasAudio = !!data.hasAudio;
    state.waveformPeaks = Array.isArray(data.peaks) ? data.peaks : [];
    const audio = el("previewAudio");
    if (data.hasAudio) {
      state.audioReady = true;
      if (audio) {
        const nextSrc = `/api/audio?instance=${INSTANCE_ID}&path=${encodeURIComponent(state.path || "")}&_=${encodeURIComponent(state.loadId || "")}`;
        if (audio.dataset.loadedKey !== `${state.path}|${state.loadId}`) {
          audio.dataset.loadedKey = `${state.path}|${state.loadId}`;
          audio.src = nextSrc;
          audio.load();
        }
      }
    } else {
      state.audioReady = false;
      if (audio) {
        audio.pause();
        audio.removeAttribute("src");
        audio.dataset.loadedKey = "";
      }
    }
    drawWaveform();
    syncAudioControls();
  }

  async function loadAudioAndWaveform(targetPath, reqLoadId) {
    clearTimeout(state.audioPollTimer);
    try {
      const res = await fetch(`/api/waveform?instance=${INSTANCE_ID}&path=${encodeURIComponent(targetPath || "")}&_=${Date.now()}`);
      if (!res.ok || state.loadId !== reqLoadId) return;
      const data = await res.json();
      if (state.loadId !== reqLoadId) return;
      if (data.status === "ready") {
        applyAudioReadyData(data);
      } else {
        state.hasAudio = !!data.hasAudio;
        state.audioReady = false;
        syncAudioControls();
        state.audioPollTimer = setTimeout(() => loadAudioAndWaveform(targetPath, reqLoadId), 2000);
      }
    } catch (_) {}
  }

  function renderSceneChips() {
    document.querySelectorAll("#sceneChips .scene-chip").forEach((btn) => {
      const tag = btn.dataset.sceneTag;
      const active = state.selectedSceneTags.has(tag);
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-pressed", active ? "true" : "false");
    });
  }

  function collectSceneTags() {
    const out = Array.from(state.selectedSceneTags);
    const raw = (el("stillSceneTags")?.value || "").trim();
    if (raw) {
      for (const tok of raw.split(/[,、;\s　]+/)) {
        const clean = tok.trim().replace(/^#+/, "");
        if (clean && !out.includes(clean)) out.push(clean);
      }
    }
    return out;
  }

  function clearSceneInputs(opts = {}) {
    state.selectedSceneTags.clear();
    if (el("stillSceneNote")) el("stillSceneNote").value = "";
    if (el("stillDialogue")) el("stillDialogue").value = "";
    if (el("stillSceneTags")) el("stillSceneTags").value = "";
    state.dialogueManual = false;
    state.lastAutoDialogue = "";
    state.dialogueDismissedKey = opts.dismissCurrentCue ? lookupDialogueSpanAt().key : "";
    renderSceneChips();
  }

  async function loadFilmstrip() {
    const bg = el("filmstripBg");
    bg.innerHTML = "";
    try {
      const res = await fetch(`/api/filmstrip?instance=${INSTANCE_ID}&count=14&path=${encodeURIComponent(state.path || "")}`);
      const data = await res.json();
      for (const th of data.thumbs || []) {
        const img = document.createElement("img");
        img.src = th.dataUrl;
        bg.appendChild(img);
      }
    } catch (_) {}
  }

  async function openPicker() {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    el("pickerDrawer").style.display = "block";
    const strip = el("pickerStrip");
    strip.innerHTML = "<div style='padding:12px;color:#8b949e'>フレーム展開中...</div>";
    try {
      const res = await fetch(`/api/burst_thumbs?instance=${INSTANCE_ID}&t=${encodeURIComponent(state.t.toFixed(4))}&deint=${encodeURIComponent(state.deint)}&count=15&path=${encodeURIComponent(state.path || "")}`);
      const data = await res.json();
      if (!res.ok || data.error || !Array.isArray(data.items)) throw new Error(data.error || "サムネイル展開に失敗しました");
      strip.innerHTML = "";
      for (const item of data.items || []) {
        const div = document.createElement("div");
        div.className = "picker-item" + (item.isCenter ? " center" : "");
        div.innerHTML = `<img src="${item.dataUrl}" /><span>${item.t.toFixed(3)}s</span>`;
        div.onclick = () => seekTo(item.t, { pausePlayback: true });
        strip.appendChild(div);
      }
    } catch (e) {
      strip.innerHTML = "";
      showToast("エラー: " + e.message);
    }
  }

  function buildPreviewStreamUrl(startT, durSec, token) {
    const base = `/api/preview_stream?instance=${INSTANCE_ID}&path=${encodeURIComponent(state.path || "")}&start=${Math.max(0, startT).toFixed(4)}&deint=${encodeURIComponent(state.deint)}`;
    return (durSec > 0 ? `${base}&dur=${durSec.toFixed(4)}` : base) + `&_=${token}`;
  }

  function setPlayerModeBadge(active, label) {
    const badge = el("hudPlayerMode");
    if (!badge) return;
    if (!active) {
      badge.style.display = "none";
      return;
    }
    badge.textContent = label || "60fps 再生";
    badge.style.display = "block";
  }

  function clearNicoDomPool() {
    if (state.nicoDomPool && state.nicoDomPool.size > 0) {
      state.nicoDomPool.clear();
    }
    const ov = el("previewNicoOverlay");
    if (ov) ov.innerHTML = "";
  }

  function detachPreviewVideo(snapshotToCanvas) {
    const video = el("previewVideo");
    if (snapshotToCanvas && state.videoStreamReady && video && video.readyState >= 2) {
      const canvas = el("previewCanvas");
      if (canvas && canvas.width > 0 && canvas.height > 0) {
        const ctx = canvas.getContext("2d");
        try {
          ctx.drawImage(video, 0, 0, canvas.width, canvas.height);
          drawCropOverlay(ctx, canvas);
        } catch (_) {}
      }
    }
    state.videoStreamToken++;
    state.videoStreamActive = false;
    state.videoStreamReady = false;
    state.videoStreamComplete = false;
    state.videoStreamUsingMSE = false;
    state.videoStreamStart = 0;
    state.videoStreamEnd = 0;
    if (state.videoStreamAbort) {
      try { state.videoStreamAbort.abort(); } catch (_) {}
      state.videoStreamAbort = null;
    }
    if (state.videoStreamMediaSource) {
      try {
        if (state.videoStreamMediaSource.readyState === "open") {
          state.videoStreamMediaSource.endOfStream();
        }
      } catch (_) {}
      state.videoStreamMediaSource = null;
    }
    setPlayerModeBadge(false);
    if (video) {
      video.onplaying = null;
      video.onloadeddata = null;
      video.onerror = null;
      video.onended = null;
      try { video.pause(); } catch (_) {}
      video.removeAttribute("src");
      try { video.load(); } catch (_) {}
      video.style.display = "none";
    }
    if (state.videoStreamObjectUrl) {
      try { URL.revokeObjectURL(state.videoStreamObjectUrl); } catch (_) {}
      state.videoStreamObjectUrl = "";
    }
  }

  function attachMSEPreviewStream(video, url, token, opts) {
    const { isStillActive, onFirstFrame, onFallback, onStreamDone } = opts;
    if (state.videoStreamAbort) {
      try { state.videoStreamAbort.abort(); } catch (_) {}
    }
    if (state.videoStreamObjectUrl) {
      try { URL.revokeObjectURL(state.videoStreamObjectUrl); } catch (_) {}
      state.videoStreamObjectUrl = "";
    }
    state.videoStreamComplete = false;
    state.videoStreamUsingMSE = false;

    const fallbackDirectUrl = () => {
      if (state.videoStreamToken !== token || !isStillActive()) return;
      state.videoStreamUsingMSE = false;
      video.src = url;
      const p = video.play();
      if (p && p.catch) {
        p.catch((err) => {
          if (err && err.name === "AbortError") return;
          onFallback();
        });
      }
    };

    if (typeof video.requestVideoFrameCallback === "function") {
      video.requestVideoFrameCallback(() => {
        if (state.videoStreamToken === token && isStillActive()) {
          onFirstFrame();
        }
      });
    }
    video.onloadeddata = onFirstFrame;
    video.onplaying = onFirstFrame;

    if (typeof MediaSource === "undefined") {
      fallbackDirectUrl();
      return;
    }

    const abortCtrl = new AbortController();
    state.videoStreamAbort = abortCtrl;

    fetch(url, { signal: abortCtrl.signal })
      .then((res) => {
        if (state.videoStreamToken !== token || !isStillActive()) return;
        if (!res.ok || !res.body) {
          throw new Error(`stream http ${res.status}`);
        }
        const defaultMime = state.hasAudio
          ? 'video/mp4; codecs="avc1.42e029, mp4a.40.2"'
          : 'video/mp4; codecs="avc1.42e029"';
        const mime = res.headers.get("X-Preview-Mime") || defaultMime;
        if (!MediaSource.isTypeSupported(mime)) {
          try { abortCtrl.abort(); } catch (_) {}
          fallbackDirectUrl();
          return;
        }

        const ms = new MediaSource();
        const objUrl = URL.createObjectURL(ms);
        state.videoStreamMediaSource = ms;
        state.videoStreamObjectUrl = objUrl;
        state.videoStreamUsingMSE = true;
        const reader = res.body.getReader();

        ms.addEventListener("sourceopen", () => {
          if (state.videoStreamToken !== token || !isStillActive()) return;
          let sb;
          try {
            sb = ms.addSourceBuffer(mime);
          } catch (_) {
            try { abortCtrl.abort(); } catch (_) {}
            fallbackDirectUrl();
            return;
          }

          const queue = [];
          let readingDone = false;
          let endedCalled = false;

          const finishIfDone = () => {
            if (readingDone && queue.length === 0 && !sb.updating && !endedCalled && state.videoStreamToken === token) {
              endedCalled = true;
              state.videoStreamComplete = true;
              try {
                if (ms.readyState === "open") ms.endOfStream();
              } catch (_) {}
              if (onStreamDone) onStreamDone();
            }
          };

          const pumpQueue = () => {
            if (state.videoStreamToken !== token || !isStillActive() || sb.updating) return;
            try {
              const cur = Number(video.currentTime || 0);
              if (cur > 30 && sb.buffered && sb.buffered.length > 0 && sb.buffered.start(0) < cur - 20) {
                sb.remove(0, cur - 15);
                return;
              }
            } catch (_) {}
            if (queue.length > 0) {
              const chunk = queue.shift();
              try {
                sb.appendBuffer(chunk);
              } catch (_) {
                queue.unshift(chunk);
              }
              return;
            }
            finishIfDone();
          };

          sb.addEventListener("updateend", pumpQueue);

          const pumpReader = () => {
            if (state.videoStreamToken !== token || !isStillActive()) return;
            reader.read().then(({ value, done }) => {
              if (state.videoStreamToken !== token || !isStillActive()) return;
              if (done) {
                readingDone = true;
                pumpQueue();
                return;
              }
              if (value && value.byteLength > 0) {
                queue.push(value);
                pumpQueue();
              }
              if (queue.length > 16) {
                const waitDrain = () => {
                  if (state.videoStreamToken !== token || !isStillActive()) return;
                  if (queue.length <= 8) pumpReader();
                  else setTimeout(waitDrain, 15);
                };
                setTimeout(waitDrain, 15);
              } else {
                pumpReader();
              }
            }).catch((err) => {
              if (err && err.name === "AbortError") return;
              if (state.videoStreamToken === token && isStillActive() && !state.videoStreamReady) {
                onFallback();
              }
            });
          };
          pumpReader();
        }, { once: true });

        video.src = objUrl;
        const p = video.play();
        if (p && p.catch) {
          p.catch((err) => {
            if (err && err.name === "AbortError") return;
            onFallback();
          });
        }
      })
      .catch((err) => {
        if (err && err.name === "AbortError") return;
        if (state.videoStreamToken === token && isStillActive()) {
          fallbackDirectUrl();
        }
      });
  }

  function stopPlayback(opts = {}) {
    const hadVideo = state.videoStreamActive && state.videoStreamReady;
    const video = el("previewVideo");
    if (hadVideo && !opts.keepCurrentTime && video) {
      const vidT = Number(video.currentTime || 0);
      if (Number.isFinite(vidT) && vidT > 0) {
        state.t = clampTime(state.videoStreamStart + vidT);
        state.displayedTime = state.t;
      }
    }
    state.playing = false;
    state.playingSegments = false;
    clearTimeout(state.playTimer);
    if (state.playRaf) {
      cancelAnimationFrame(state.playRaf);
      state.playRaf = 0;
    }
    detachPreviewVideo(hadVideo && !opts.noSnapshot);
    const audio = el("previewAudio");
    if (audio && !audio.paused) {
      try { audio.pause(); } catch (_) {}
    }
    if (el("btnPlay")) el("btnPlay").textContent = "再生";
    if (el("btnPlaySegments")) el("btnPlaySegments").textContent = "結合再生";
    if (hadVideo && !opts.skipFrameRefresh && state.loaded) {
      updatePlayheadAndHud();
      fetchFrame(state.t);
    }
  }

  function applyLoadedState(st, snapshots) {
    const prevPath = state.path;
    stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true, noSnapshot: true });
    clearTimeout(state.audioPollTimer);
    clearClientFrameCache(false);
    state.lastSeekDir = 0;
    state.loaded = true;
    state.path = st.path;
    state.loadId = st.loadId || String(Date.now());
    state.pinned = !!st.pinned;
    state.channelName = st.channelName || "";
    state.eventName = st.eventName || "";
    state.probe = st.probe;
    state.t = st.currentTime || 0;
    state.displayedTime = state.t;
    state.trimIn = st.trimIn || 0;
    state.trimOut = st.trimOut || st.probe.duration;
    state.segments = [{ start: state.trimIn, end: state.trimOut }];
    state.activeSegIdx = 0;
    state.crop = null;
    state.hasAudio = !!(st.probe && (st.probe.hasAudio || st.probe.audioPid || st.probe.audioStreamIndex !== null));
    state.audioReady = false;
    state.waveformPeaks = [];
    state.scrollCandidates = [];
    state.timelineZoom = "all";
    state.zoomAnchorT = state.t;
    state.aiAnalyzedKey = "";
    state.nicoComments = [];
    clearNicoDomPool();
    state.lastSubRenderKey = "";
    if (state.nicoTailTimer) {
      clearTimeout(state.nicoTailTimer);
      state.nicoTailTimer = null;
    }
    state.subtitleCues = [];
    state.dialogueSpans = [];
    state.dialogueManual = false;
    state.lastAutoDialogue = "";
    state.dialogueDismissedKey = "";
    if (prevPath !== st.path && el("stillDialogue")) {
      el("stillDialogue").value = "";
    }
    setTimeout(() => {
      if (typeof refreshNicoComments === "function") refreshNicoComments();
      if (typeof refreshSubtitleCues === "function") refreshSubtitleCues();
    }, 100);
    const parseCapMs = (str) => {
      const s = String(str || "").trim();
      if (!s) return NaN;
      const m = s.match(/^(\d{4})[-/](\d{2})[-/](\d{2})[ T](\d{2}):(\d{2}):(\d{2})$/);
      if (m) return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), Number(m[4]), Number(m[5]), Number(m[6])).getTime();
      return Date.parse(s);
    };
    const capMs = parseCapMs(st.capturedAt);
    const capAgeMs = Number.isFinite(capMs) ? (Date.now() - capMs) : NaN;
    if (Number.isFinite(capAgeMs) && capAgeMs >= -5000 && capAgeMs <= 20000) {
      const tailPath = st.path;
      state.nicoTailTimer = setTimeout(() => {
        state.nicoTailTimer = null;
        if (state.path === tailPath && typeof refreshNicoComments === "function") {
          refreshNicoComments();
        }
      }, 5000);
    }
    document.querySelectorAll(".zoom-btn").forEach((b) => {
      const active = b.dataset.zoom === "all";
      b.classList.toggle("active", active);
      b.setAttribute("aria-pressed", active ? "true" : "false");
    });
    if (el("filmstripBg")) el("filmstripBg").style.display = "flex";
    const durLong = st.probe ? Number(st.probe.duration) : 0;
    document.querySelectorAll(".long-vid-only").forEach((node) => {
      if (node.id === "timelineZoomGroup") node.style.display = durLong >= 120 ? "inline-flex" : "none";
      else node.style.display = durLong >= 90 ? "inline-block" : "none";
    });
    const scList = el("stitchCandidates");
    if (scList) {
      scList.innerHTML = '<div class="stitch-empty">背景パン・スクロールカットを自動検知して1枚のパノラマ画像に結合します。自動検知を使うか、下部のタイムラインで区間を指定してください。</div>';
    }
    if (prevPath && prevPath !== st.path) {
      clearSceneInputs();
    }
    const audio = el("previewAudio");
    if (audio) {
      audio.pause();
      audio.removeAttribute("src");
      audio.dataset.loadedKey = "";
    }
    el("cropAspectSelect").value = "off";
    el("emptyOverlay").style.display = "none";
    renderPinBtn();
    drawWaveform();
    syncAudioControls();

    const p = st.probe;
    const resText = (p.srcWidth === p.displayWidth && p.srcHeight === p.displayHeight)
      ? `${p.displayWidth}×${p.displayHeight}`
      : `${p.srcWidth}×${p.srcHeight}→${p.displayWidth}×${p.displayHeight}`;
    el("mediaMeta").textContent =
      `${state.channelName}${state.eventName ? " — " + state.eventName : ""} | ` +
      `${resText} | ${p.fps}fps | ${p.duration.toFixed(2)}s` +
      (p.hasSubtitles ? " | 字幕あり" : "");

    if (snapshots) renderSnapshots(snapshots);
    updateRangeUI();
    fetchFrame(state.t, { dir: state.t > st.probe.duration - 1.5 ? -1 : 0, mode: "step", stepSec: 0 });
    loadFilmstrip();
    loadAudioAndWaveform(state.path, state.loadId);
    refreshPathPreview();
    if (st.mode === "picker") {
      openPicker();
    } else {
      el("pickerDrawer").style.display = "none";
    }
  }

  function renderSnapshots(list) {
    const sel = el("snapshotSelect");
    sel.innerHTML = '<option value="">直近スナップショット...</option>';
    for (const s of list || []) {
      const opt = document.createElement("option");
      opt.value = s.path;
      const ch = s.channelName || s.name;
      const ev = s.eventName ? ` — ${s.eventName}` : "";
      const pinMark = s.pinned ? "[保護] " : "";
      opt.textContent = `${s.mtime} ${pinMark}${ch}${ev} (${s.sizeMB}MB)`;
      if (state.path && s.path === state.path) opt.selected = true;
      sel.appendChild(opt);
    }
  }

  function formatBytes(bytes) {
    const b = Number(bytes) || 0;
    if (b >= 1024 * 1024) return `${(b / (1024 * 1024)).toFixed(2)} MB`;
    return `${(b / 1024).toFixed(0)} KB`;
  }

  function showResult(res) {
    state.lastResult = res;
    let stat = `${formatBytes(res.sizeBytes)} / ${res.elapsedSec}s`;
    if (res.enhanceQueued) {
      stat += " · AI超解像処理中...";
    }
    if (res.maxSizeMB > 0) {
      stat += res.fitsLimit ? ` (${res.maxSizeMB}MB以内OK)` : ` (${res.maxSizeMB}MB超過)`;
    }
    if (res.compressed && res.finalWidth && res.finalFps) {
      stat += ` [${res.finalWidth}p ${res.finalFps}fps]`;
    }
    if (res.keyframes > 0 && res.width && res.height) {
      stat += ` [${res.width}×${res.height} · ${res.keyframes}枚結合]`;
    }
    el("resultStats").textContent = stat;
    const rPath = el("resultPath");
    if (res.path) {
      const baseName = res.diskFilename || res.filename || String(res.path).split(/[\\/]/).pop();
      rPath.textContent = baseName;
      rPath.title = "";
      rPath.style.display = "block";
    } else {
      rPath.style.display = "none";
    }
    const isGifFile = !!(res.filename && res.filename.toLowerCase().endsWith(".gif"));
    const cmpBtn = el("btnCompressResultGif");
    if (cmpBtn) cmpBtn.style.display = isGifFile ? "inline-block" : "none";
    const box = el("resultMedia");
    box.innerHTML = "";
    if (res.kind === "image") {
      const img = document.createElement("img");
      img.src = res.previewUrl + "&_=" + Date.now();
      box.appendChild(img);
    } else if (res.kind === "video") {
      const vid = document.createElement("video");
      vid.src = res.previewUrl;
      vid.controls = true;
      vid.autoplay = true;
      vid.loop = true;
      box.appendChild(vid);
    } else {
      box.innerHTML = `<span class="result-placeholder">TS保存完了: ${res.filename}</span>`;
    }
    const copyBtn = el("btnCopyResultImg");
    if (copyBtn) {
      copyBtn.style.display = "inline-block";
      if (isGifFile) copyBtn.textContent = "GIFファイルをコピー";
      else if (res.isAnimated || res.kind !== "image") copyBtn.textContent = "ファイルをコピー";
      else copyBtn.textContent = "画像をコピー";
    }
    el("resultActions").style.display = "flex";
  }

  let stillResultSeq = 0;

  async function runExport(btnId, endpoint, payload, label, opts = {}) {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el(btnId);
    const allowConcurrent = !!opts.allowConcurrent;
    let orig = btn.textContent;
    let mySeq = 0;
    if (allowConcurrent) {
      if (!btn.dataset.origLabel) btn.dataset.origLabel = btn.textContent;
      orig = btn.dataset.origLabel;
      const nextInFlight = (Number(btn.dataset.inFlight || "0") || 0) + 1;
      btn.dataset.inFlight = String(nextInFlight);
      btn.textContent = nextInFlight > 1 ? `保存中 (${nextInFlight})...` : "保存中...";
      mySeq = ++stillResultSeq;
    } else {
      btn.disabled = true;
      btn.textContent = "処理中...";
    }
    try {
      const res = await fetch(endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!data.ok) throw new Error(data.error || "書き出しに失敗しました");
      if (!allowConcurrent || mySeq >= (state.lastAppliedStillSeq || 0)) {
        if (allowConcurrent) state.lastAppliedStillSeq = mySeq;
        showResult(data);
      }
      const sub = data.program ? `${data.program}/${data.episode ? data.episode + "/" : ""}` : "";
      showToast(`${label}完了 (${data.elapsedSec}s): ${sub}${data.filename}`);
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      if (allowConcurrent) {
        const rem = Math.max(0, (Number(btn.dataset.inFlight || "1") || 1) - 1);
        btn.dataset.inFlight = String(rem);
        btn.textContent = rem > 0 ? `保存中 (${rem})...` : (btn.dataset.origLabel || orig);
      } else {
        btn.disabled = false;
        btn.textContent = orig;
      }
    }
  }

  function updateClipOverlayAvailability() {
    const isTS = el("clipPreset")?.value === "lossless_ts";
    ["btnExportClipSub", "btnExportClipNico", "btnExportClipNicoSub"].forEach((id) => {
      const btn = el(id);
      if (btn) btn.disabled = isTS;
    });
    const hint = el("clipOverlayHint");
    if (hint) hint.style.display = isTS ? "block" : "none";
  }

  function exportStill(burstCount = 1, opts = {}) {
    const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
    const mode = opts.mode || (opts.forceBurnSubtitles ? "arib" : "clean");
    const burnSub = mode === "arib" || mode === "nico_arib";
    const burnNico = mode === "nico" || mode === "nico_arib";
    const suppressLogos = el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true;
    const btnMap = {
      arib: "btnSaveStillSub",
      nico: "btnSaveStillNico",
      nico_arib: "btnSaveStillNicoSub",
    };
    const btnId = burstCount > 1 ? "btnBurstSave" : (btnMap[mode] || "btnSaveStill");
    const labelMap = {
      arib: "字幕付き静止画保存",
      nico: "コメント付き静止画保存",
      nico_arib: "字幕+コメント付き静止画保存",
    };
    const label = burstCount > 1 ? "連写PNG保存" : (labelMap[mode] || "静止画保存");
    return runExport(
      btnId,
      "/api/export/still",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        t: exactT,
        deint: state.deint,
        format: el("stillFormat").value,
        enhancePreset: el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai",
        upscale4K: el("cfgUpscale4K") ? el("cfgUpscale4K").checked : !!state.settings?.upscale4K,
        upscaleScale: el("cfgUpscaleScale")?.value || state.settings?.upscaleScale || "4k",
        upscaleMethod: el("cfgUpscaleMethod")?.value || state.settings?.upscaleMethod || "lanczos",
        crop: state.crop,
        burnSubtitles: burnSub,
        suppressLogos,
        burnNicoComments: burnNico,
        copyClipboard: false,
        burstCount,
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneTags: collectSceneTags(),
        embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
        includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
        skipAutoAI: state.aiAnalyzedKey === `${state.path}|${exactT.toFixed(3)}`,
      },
      label,
      { allowConcurrent: burstCount <= 1 }
    );
  }

  function exportGif(opts = {}) {
    ensureActiveSegments();
    const active = state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    const mode = opts.mode || "clean";
    const burnSub = mode === "arib" || mode === "nico_arib";
    const burnNico = mode === "nico" || mode === "nico_arib";
    const btnMap = {
      arib: "btnExportGifSub",
      nico: "btnExportGifNico",
      nico_arib: "btnExportGifNicoSub",
    };
    const labelPrefix = state.segments.length > 1 ? `連結GIF書き出し(${state.segments.length}区間)` : "GIF/アニメ書き出し";
    const modeSuffix = mode === "arib" ? " [字幕付]" : (mode === "nico" ? " [コメント付]" : (mode === "nico_arib" ? " [字幕+コメント付]" : ""));
    return runExport(
      btnMap[mode] || "btnExportGif",
      "/api/export/gif",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        start: active.start,
        end: active.end,
        segments: state.segments,
        encoder: el("gifEncoder").value,
        deint: state.deint,
        fps: Number(el("gifFps").value),
        width: Number(el("gifWidth").value),
        quality: Number(el("gifQuality").value),
        speed: Number(el("gifSpeed").value),
        boomerang: el("gifBoomerang").checked,
        maxSizeMB: Number(el("gifMaxSizeMB").value),
        compressLevel: el("gifCompressLevel").value,
        xCompatible: el("gifXCompat") ? el("gifXCompat").checked : true,
        dialogue: (el("stillDialogue")?.value || "").trim(),
        crop: state.crop,
        burnSubtitles: burnSub,
        suppressLogos: el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true,
        burnNicoComments: burnNico,
      },
      labelPrefix + modeSuffix
    );
  }

  function exportClip(opts = {}) {
    ensureActiveSegments();
    const active = state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    const pr = el("clipPreset").value;
    const mode = pr === "lossless_ts" ? "clean" : (opts.mode || "clean");
    const burnSub = mode === "arib" || mode === "nico_arib";
    const burnNico = mode === "nico" || mode === "nico_arib";
    const btnMap = {
      arib: "btnExportClipSub",
      nico: "btnExportClipNico",
      nico_arib: "btnExportClipNicoSub",
    };
    const modeSuffix = mode === "arib" ? " [字幕付]" : (mode === "nico" ? " [コメント付]" : (mode === "nico_arib" ? " [字幕+コメント付]" : ""));
    return runExport(
      btnMap[mode] || "btnExportClip",
      "/api/export/clip",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        start: active.start,
        end: active.end,
        preset: pr,
        crop: state.crop,
        burnSubtitles: burnSub,
        suppressLogos: el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true,
        burnNicoComments: burnNico,
        cq: Number(el("clipCq").value),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
      },
      "動画切り出し" + modeSuffix
    );
  }

  function exportStitch(overrideRange = null, opts = {}) {
    ensureActiveSegments();
    const active = overrideRange || state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    const burnSub = (opts.mode === "arib") || !!opts.burnSubtitles;
    return runExport(
      burnSub ? "btnExportStitchSub" : "btnExportStitch",
      "/api/export/stitch",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        start: active.start,
        end: active.end,
        sampleFps: Number(el("stitchSampleFps")?.value || 12),
        deint: state.deint,
        format: el("stillFormat")?.value || "png",
        enhancePreset: el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai",
        stitchUpscale: el("cfgStitchUpscale") ? el("cfgStitchUpscale").checked : !!state.settings?.stitchUpscale,
        upscaleScale: el("cfgUpscaleScale")?.value || state.settings?.upscaleScale || "4k",
        upscaleMethod: el("cfgUpscaleMethod")?.value || state.settings?.upscaleMethod || "lanczos",
        crop: state.crop,
        burnSubtitles: burnSub,
        suppressLogos: el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true,
        autoCrop: el("stitchAutoCrop") ? el("stitchAutoCrop").checked : true,
        copyClipboard: false,
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneTags: collectSceneTags(),
        embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
        includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
      },
      burnSub ? "字幕付きパノラマ結合" : "パノラマ結合"
    );
  }

  async function detectScrollScenes() {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el("btnDetectScroll");
    const listEl = el("stitchCandidates");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "解析中...";
    if (listEl) listEl.innerHTML = '<div class="stitch-empty">動画全体のスクロールカットを解析しています...</div>';
    try {
      const suppressLogos = el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true;
      const payload = { instanceId: INSTANCE_ID, path: state.path, suppressLogos };
      if (state.probe && state.probe.duration > 120) {
        ensureActiveSegments();
        const dur = state.probe.duration;
        const active = state.segments[state.activeSegIdx];
        const span = active ? (active.end - active.start) : 0;
        const isDefaultTail = active && Math.abs(active.end - dur) < 0.6 && span <= 6.5;
        let s = 0;
        let e = 0;
        if (active && !isDefaultTail && span >= 15 && span <= 300) {
          s = active.start;
          e = active.end;
        } else {
          const center = (active && !isDefaultTail && span >= 0.5)
            ? (active.start + active.end) * 0.5
            : state.t;
          s = Math.max(0, center - 60);
          e = Math.min(dur, s + 120);
          s = Math.max(0, e - 120);
        }
        payload.start = s;
        payload.end = e;
        if (listEl) listEl.innerHTML = `<div class="stitch-empty">選択付近 (${fmtTime(s)}〜${fmtTime(e)}) のスクロールカットを解析しています...</div>`;
      }
      const res = await fetch("/api/detect_scroll_scenes", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok || !data.ok) throw new Error(data.error || "スクロール検知に失敗しました");
      const cands = Array.isArray(data.candidates) ? data.candidates : [];
      state.scrollCandidates = cands;
      if (!listEl) return;
      listEl.innerHTML = "";
      if (!cands.length) {
        listEl.innerHTML = '<div class="stitch-empty">スクロールカットは見つかりませんでした。手動で区間を選択して結合することもできます。</div>';
        showToast("スクロールカットは検出されませんでした");
        return;
      }
      let bestIdx = 0;
      let bestDist = Infinity;
      cands.forEach((c, idx) => {
        const cs = Number(c.start) || 0;
        const ce = Number(c.end) || cs;
        const dist = (state.t >= cs - 1 && state.t <= ce + 1)
          ? 0
          : Math.min(Math.abs(state.t - cs), Math.abs(state.t - ce));
        if (dist < bestDist) {
          bestDist = dist;
          bestIdx = idx;
        }
      });
      cands.forEach((c, idx) => {
        const card = document.createElement("div");
        card.className = "stitch-item" + (idx === bestIdx ? " active" : "");

        const head = document.createElement("div");
        head.className = "stitch-item-head";
        const badge = document.createElement("span");
        badge.className = "stitch-dir-badge";
        badge.textContent = `#${c.id || idx + 1} ${c.directionLabel || c.direction}`;
        const est = document.createElement("span");
        est.className = "stitch-meta";
        est.textContent = `推定 ${c.estWidth}×${c.estHeight}`;
        head.appendChild(badge);
        head.appendChild(est);

        const foot = document.createElement("div");
        foot.className = "stitch-item-actions";
        const rng = document.createElement("span");
        rng.className = "stitch-meta";
        rng.textContent = `${fmtTime(c.start)}〜${fmtTime(c.end)} (${Number(c.duration || 0).toFixed(2)}s)`;
        const goBtn = document.createElement("button");
        goBtn.type = "button";
        goBtn.className = "btn btn-xs btn-primary";
        goBtn.textContent = "結合";

        const applyCand = (doSeek = true) => {
          listEl.querySelectorAll(".stitch-item").forEach((n) => n.classList.remove("active"));
          card.classList.add("active");
          const dur = state.probe ? Math.max(0.05, state.probe.duration) : (Number(c.end) || 1);
          const sClamped = clampTime(c.start);
          const eClamped = Math.min(dur, Math.max(sClamped + minSegSpan(), Number(c.end) || 0));
          state.segments = [{ start: sClamped, end: eClamped }];
          state.activeSegIdx = 0;
          updateRangeUI();
          if (doSeek) seekTo(c.start, { pausePlayback: true });
        };

        card.addEventListener("click", () => applyCand(true));
        goBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          applyCand(true);
          exportStitch({ start: c.start, end: c.end });
        });

        foot.appendChild(rng);
        foot.appendChild(goBtn);
        card.appendChild(head);
        card.appendChild(foot);
        listEl.appendChild(card);
        if (idx === bestIdx) {
          applyCand(false);
        }
      });
      showToast(`${cands.length}件のスクロールカットを検知しました`);
    } catch (e) {
      if (listEl) listEl.innerHTML = `<div class="stitch-empty">エラー: ${e.message}</div>`;
      showToast("エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  }

  // Canvas Crop Interaction
  function canvasCoords(evt) {
    const canvas = el("previewCanvas");
    const rect = canvas.getBoundingClientRect();
    const x = ((evt.clientX - rect.left) / rect.width) * canvas.width;
    const y = ((evt.clientY - rect.top) / rect.height) * canvas.height;
    return {
      x: Math.max(0, Math.min(canvas.width, x)),
      y: Math.max(0, Math.min(canvas.height, y)),
    };
  }

  el("previewCanvas").addEventListener("mousedown", (evt) => {
    const mode = el("cropAspectSelect").value;
    if (mode === "off" || !state.loaded) return;
    state.draggingCrop = true;
    state.cropStart = canvasCoords(evt);
    state.crop = { x: state.cropStart.x, y: state.cropStart.y, w: 0, h: 0 };
  });

  window.addEventListener("mousemove", (evt) => {
    if (!state.draggingCrop || !state.cropStart) return;
    const canvas = el("previewCanvas");
    const maxW = canvas.width || 1920;
    const maxH = canvas.height || 1080;
    const cur = canvasCoords(evt);
    const mode = el("cropAspectSelect").value;
    let dx = cur.x - state.cropStart.x;
    let dy = cur.y - state.cropStart.y;
    const ratios = { "16:9": 16 / 9, "4:3": 4 / 3, "1:1": 1, "9:16": 9 / 16 };
    if (ratios[mode]) {
      const r = ratios[mode];
      const sx = dx >= 0 ? 1 : -1;
      const sy = dy >= 0 ? 1 : -1;
      const availW = sx > 0 ? maxW - state.cropStart.x : state.cropStart.x;
      const availH = sy > 0 ? maxH - state.cropStart.y : state.cropStart.y;
      let w = Math.min(Math.abs(dx), availW);
      let h = w / r;
      if (h > availH) {
        h = availH;
        w = h * r;
      }
      dx = w * sx;
      dy = h * sy;
    }
    const rawX = dx >= 0 ? state.cropStart.x : state.cropStart.x + dx;
    const rawY = dy >= 0 ? state.cropStart.y : state.cropStart.y + dy;
    const x = Math.max(0, Math.min(maxW, rawX));
    const y = Math.max(0, Math.min(maxH, rawY));
    const w = Math.min(Math.abs(dx), maxW - x);
    const h = Math.min(Math.abs(dy), maxH - y);
    state.crop = { x, y, w, h };
    drawCanvas();
  });

  window.addEventListener("mouseup", () => {
    if (state.draggingCrop) {
      state.draggingCrop = false;
      if (state.crop && (state.crop.w < 16 || state.crop.h < 16)) {
        state.crop = null;
        drawCanvas();
      }
    }
  });

  el("cropAspectSelect").addEventListener("change", () => {
    if (el("cropAspectSelect").value === "off") {
      state.crop = null;
      drawCanvas();
    } else {
      showToast("プレビュー画面をドラッグして範囲を指定してください");
    }
  });

  // Interactive Multi-Segment Timeline + Controls
  function trackTimeFromEvent(evt) {
    const rect = el("timelineTrack").getBoundingClientRect();
    const ratio = Math.max(0, Math.min(1, (evt.clientX - rect.left) / Math.max(1, rect.width)));
    const { vStart, vSpan } = getTimelineWindow();
    return clampTime(vStart + ratio * vSpan);
  }

  function nudgeActiveSegment(part, framesDelta) {
    if (!state.loaded || !state.probe) return;
    ensureActiveSegments();
    const dur = Math.max(0.1, state.probe.duration);
    const seg = state.segments[state.activeSegIdx];
    const step = framesDelta / effFps();
    const minSpan = minSegSpan();

    if (part === "start") {
      seg.start = Math.max(0, Math.min(seg.end - minSpan, seg.start + step));
      seekTo(seg.start, { pausePlayback: true });
    } else if (part === "end") {
      seg.end = Math.max(seg.start + minSpan, Math.min(dur, seg.end + step));
      seekTo(seg.end, { pausePlayback: true });
    } else if (part === "move") {
      const span = seg.end - seg.start;
      const ns = Math.max(0, Math.min(dur - span, seg.start + step));
      seg.start = ns;
      seg.end = ns + span;
      seekTo(seg.start, { pausePlayback: true });
    }
    sortSegmentsKeepingActive(seg);
    updateRangeUI();
  }

  el("timelineTrack").addEventListener("mousedown", (evt) => {
    if (!state.loaded || !state.probe || evt.button !== 0) return;
    stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true });
    const role = evt.target.dataset.role || "";
    const segIdx = Number(evt.target.dataset.segIdx);
    const t0 = trackTimeFromEvent(evt);

    if (!evt.ctrlKey && role === "del" && state.segments.length > 1) {
      removeSegment(segIdx);
      evt.preventDefault();
      return;
    }

    if (!evt.ctrlKey && (role === "left" || role === "right" || role === "body") && Number.isInteger(segIdx) && state.segments[segIdx]) {
      state.activeSegIdx = segIdx;
      const seg = state.segments[segIdx];
      state.segDrag = {
        mode: role,
        segIdx,
        startX: evt.clientX,
        anchorT: t0,
        origStart: seg.start,
        origEnd: seg.end,
        moved: false,
      };
      updateRangeUI();
      evt.preventDefault();
      return;
    }

    state.segDrag = {
      mode: evt.ctrlKey ? "new_ctrl" : "new_replace",
      startX: evt.clientX,
      startT: t0,
      moved: false,
      createdIdx: -1,
    };
    evt.preventDefault();
  });

  window.addEventListener("mousemove", (evt) => {
    if (!state.segDrag || !state.probe) return;
    const drag = state.segDrag;
    if (Math.abs(evt.clientX - drag.startX) >= 4) drag.moved = true;
    if (!drag.moved) return;

    const dur = Math.max(0.1, state.probe.duration);
    const curT = snapFrame(trackTimeFromEvent(evt));
    const minSpan = minSegSpan();

    if (drag.mode === "new_ctrl" || drag.mode === "new_replace") {
      const anchor = snapFrame(drag.startT);
      let a = Math.min(anchor, curT);
      let b = Math.max(anchor, curT);
      if (b - a < minSpan) {
        b = Math.min(dur, a + minSpan);
        if (b - a < minSpan) a = Math.max(0, b - minSpan);
      }
      if (drag.createdIdx === -1) {
        if (drag.mode === "new_ctrl") {
          state.segments.push({ start: a, end: b });
          drag.createdIdx = state.segments.length - 1;
          state.activeSegIdx = drag.createdIdx;
        } else {
          ensureActiveSegments();
          drag.createdIdx = state.activeSegIdx;
          state.segments[drag.createdIdx] = { start: a, end: b };
        }
      } else {
        state.segments[drag.createdIdx] = { start: a, end: b };
      }
      seekTo(curT, { updateSegments: true, mode: "scrub" });
      return;
    }

    const seg = state.segments[drag.segIdx];
    if (!seg) return;
    if (drag.mode === "left") {
      seg.start = Math.max(0, Math.min(seg.end - minSpan, curT));
      seekTo(seg.start, { updateSegments: true, mode: "scrub" });
    } else if (drag.mode === "right") {
      seg.end = Math.max(seg.start + minSpan, Math.min(dur, curT));
      seekTo(seg.end, { updateSegments: true, mode: "scrub" });
    } else if (drag.mode === "body") {
      const dt = trackTimeFromEvent(evt) - drag.anchorT;
      const span = drag.origEnd - drag.origStart;
      const ns = Math.max(0, Math.min(dur - span, snapFrame(drag.origStart + dt)));
      seg.start = ns;
      seg.end = ns + span;
      seekTo(seg.start, { updateSegments: true, mode: "scrub" });
    }
  });

  window.addEventListener("mouseup", () => {
    if (!state.segDrag) return;
    const drag = state.segDrag;
    state.segDrag = null;
    if (!drag.moved) {
      if (drag.mode === "new_replace" || drag.mode === "new_ctrl") {
        seekTo(drag.startT);
      } else if (drag.mode === "body" && state.segments[drag.segIdx]) {
        seekTo(drag.anchorT);
      }
      return;
    }
    const targetSeg = drag.createdIdx >= 0 ? state.segments[drag.createdIdx] : state.segments[drag.segIdx];
    sortSegmentsKeepingActive(targetSeg);
    updateRangeUI();
  });

  let wheelAccum = 0;
  let lastWheelAt = 0;

  function consumeWheelFrameSteps(evt) {
    const raw = evt.deltaY !== 0 ? evt.deltaY : evt.deltaX;
    if (!raw) return 0;
    const scale = evt.deltaMode === 1 ? 40 : (evt.deltaMode === 2 ? 120 : 1);
    const scaled = raw * scale;
    const now = performance.now();
    if (Math.abs(scaled) >= 180) {
      wheelAccum = 0;
      lastWheelAt = now;
      return Math.max(-3, Math.min(3, Math.trunc(scaled / 100)));
    }
    if (Math.abs(scaled) >= 40) {
      wheelAccum = 0;
      lastWheelAt = now;
      return scaled > 0 ? 1 : -1;
    }
    if (now - lastWheelAt > 200 || (wheelAccum > 0 && scaled < 0) || (wheelAccum < 0 && scaled > 0)) {
      wheelAccum = 0;
    }
    wheelAccum += scaled;
    lastWheelAt = now;
    if (Math.abs(wheelAccum) >= 40) {
      const step = wheelAccum > 0 ? 1 : -1;
      wheelAccum = 0;
      return step;
    }
    return 0;
  }

  function handleFrameWheel(evt) {
    if (!state.loaded || state.activeView !== "studio" || evt.ctrlKey || evt.metaKey || state.draggingCrop || state.segDrag) return;
    if (evt.deltaY === 0 && evt.deltaX === 0) return;
    evt.preventDefault();
    const step = consumeWheelFrameSteps(evt);
    if (!step) return;
    const mult = evt.shiftKey ? 10 : 1;
    if (evt.altKey) {
      nudgeActiveSegment("move", step * mult);
    } else {
      seekTo(state.t + (step * mult) / effFps(), { pausePlayback: true, mode: "step" });
    }
  }

  el("viewerWrap")?.addEventListener("wheel", handleFrameWheel, { passive: false });
  el("timelineTrack")?.addEventListener("wheel", handleFrameWheel, { passive: false });

  el("deintSelect").addEventListener("change", () => {
    state.deint = el("deintSelect").value;
    clearClientFrameCache(true);
    saveUiPrefs();
    setOptionsDirty(true);
    updateOptionSummaries();
    if (state.playing && state.videoStreamActive) {
      startStreamPlay(state.t);
    } else if (state.playingSegments && state.videoStreamActive && state.segments.length > 0) {
      startSegmentStream(state.activeSegIdx, state.t);
    } else {
      fetchFrame(state.t, { dir: state.lastSeekDir || 0, mode: "step", stepSec: 0 });
    }
  });

  document.querySelectorAll("[data-step]").forEach((b) => {
    b.addEventListener("click", () => {
      const step = Number(b.dataset.step);
      seekTo(state.t + step, { mode: Math.abs(step) >= 2 ? "scrub" : "jump", stepSec: step });
    });
  });
  document.querySelectorAll("[data-frames]").forEach((b) => {
    b.addEventListener("click", () => seekTo(state.t + Number(b.dataset.frames) / effFps(), { pausePlayback: true, mode: "step" }));
  });
  document.querySelectorAll(".zoom-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.timelineZoom = btn.dataset.zoom || "all";
      state.zoomAnchorT = state.t;
      document.querySelectorAll(".zoom-btn").forEach((b) => {
        const active = b === btn;
        b.classList.toggle("active", active);
        b.setAttribute("aria-pressed", active ? "true" : "false");
      });
      if (el("filmstripBg")) el("filmstripBg").style.display = state.timelineZoom === "all" ? "flex" : "none";
      updateRangeUI();
      drawWaveform();
    });
  });

  el("btnLatest").addEventListener("click", () => {
    if (state.probe) seekTo(state.probe.duration - 0.1);
  });

  function startTimerPlayFallback() {
    const step = () => {
      if (!state.playing || !state.probe) return;
      let next = state.t + 0.12;
      if (next >= state.probe.duration - 0.02) next = 0;
      seekTo(next);
      state.playTimer = setTimeout(step, 120);
    };
    step();
  }

  function startTimerSegmentsFallback() {
    let segIdx = 0;
    let curT = state.segments[0].start;
    const tick = () => {
      if (!state.playingSegments || !state.segments.length) return;
      if (segIdx >= state.segments.length) segIdx = 0;
      const seg = state.segments[segIdx];
      state.activeSegIdx = segIdx;
      seekTo(curT);
      curT += 0.1;
      if (curT > seg.end) {
        segIdx = (segIdx + 1) % state.segments.length;
        curT = state.segments[segIdx].start;
      }
      state.playTimer = setTimeout(tick, 100);
    };
    tick();
  }

  function startAudioOrTimerPlayFallback() {
    const audio = el("previewAudio");
    if (audio && state.hasAudio && state.audioReady) {
      try {
        audio.muted = !!state.audioMuted;
        audio.volume = state.audioVolume;
        audio.currentTime = state.t;
        const p = audio.play();
        if (p && p.catch) {
          p.catch(() => {
            if (state.playing && !state.playTimer) {
              cancelAnimationFrame(state.playRaf);
              state.playRaf = 0;
              startTimerPlayFallback();
            }
          });
        }
        state.lastAudioFrameReqTs = 0;
        const pump = (now) => {
          if (!state.playing || !state.probe) return;
          const dur = Math.max(0.05, state.probe.duration);
          let cur = Number(audio.currentTime || 0);
          if (audio.ended || cur >= dur - 0.03) {
            cur = 0;
            try {
              audio.currentTime = 0;
              audio.play().catch(() => {});
            } catch (_) {}
          }
          state.t = clampTime(cur);
          updatePlayheadAndHud();
          if (now - state.lastAudioFrameReqTs >= 33 && !state.frameInFlight) {
            state.lastAudioFrameReqTs = now;
            fetchFrame(state.t);
          }
          state.playRaf = requestAnimationFrame(pump);
        };
        state.playRaf = requestAnimationFrame(pump);
        return;
      } catch (_) {}
    }
    startTimerPlayFallback();
  }

  function startStreamPlay(startT) {
    const video = el("previewVideo");
    if (!video || !state.probe || !state.path) {
      startAudioOrTimerPlayFallback();
      return;
    }
    if (state.playRaf) {
      cancelAnimationFrame(state.playRaf);
      state.playRaf = 0;
    }
    const audio = el("previewAudio");
    if (audio && !audio.paused) {
      try { audio.pause(); } catch (_) {}
    }
    const dur = Math.max(0.05, state.probe.duration);
    const sT = Math.max(0, Math.min(Math.max(0, dur - 0.05), startT));
    const token = ++state.videoStreamToken;
    state.videoStreamActive = true;
    state.videoStreamReady = false;
    state.videoStreamStart = sT;
    state.videoStreamEnd = dur;
    state.t = clampTime(sT);
    state.displayedTime = state.t;

    video.muted = !!state.audioMuted;
    video.volume = state.audioVolume;
    if (state.previewSub && state.subtitleCues.length === 0 && !state.subtitleFetchInFlight) {
      refreshSubtitleCues();
    }
    video.style.display = "block";
    syncPreviewNicoBounds(true);
    updatePreviewSubtitleOverlay(state.t);
    setPlayerModeBadge(true, "60fps 再生 (準備中...)");

    const markReady = () => {
      if (state.videoStreamToken !== token || !state.playing) return;
      if (!state.videoStreamReady) {
        state.videoStreamReady = true;
        setPlayerModeBadge(true, "60fps 再生");
        drawCanvas();
      }
    };
    const triggerFallback = () => {
      if (state.videoStreamToken !== token || !state.playing) return;
      detachPreviewVideo(false);
      drawCanvas();
      startAudioOrTimerPlayFallback();
    };
    video.onerror = triggerFallback;
    video.onended = () => {
      if (state.videoStreamToken !== token || !state.playing) return;
      if (state.videoStreamStart <= 0.05 && state.videoStreamComplete && video.buffered && video.buffered.length > 0) {
        try {
          video.currentTime = 0;
          video.play();
          return;
        } catch (_) {}
      }
      startStreamPlay(0);
    };
    attachMSEPreviewStream(video, buildPreviewStreamUrl(sT, 0, token), token, {
      isStillActive: () => state.playing,
      onFirstFrame: markReady,
      onFallback: triggerFallback,
    });
    const pump = () => {
      if (state.videoStreamToken !== token || !state.playing || !state.videoStreamActive || !state.probe) return;
      if (state.videoStreamReady) {
        const cur = clampTime(state.videoStreamStart + Number(video.currentTime || 0));
        if (cur >= dur - 0.03) {
          if (state.videoStreamStart <= 0.05 && state.videoStreamComplete && video.buffered && video.buffered.length > 0) {
            try {
              video.currentTime = 0;
              state.t = 0;
              state.displayedTime = 0;
              updatePlayheadAndHud();
              state.playRaf = requestAnimationFrame(pump);
              return;
            } catch (_) {}
          }
          startStreamPlay(0);
          return;
        }
        state.t = cur;
        state.displayedTime = cur;
        updatePlayheadAndHud();
      }
      state.playRaf = requestAnimationFrame(pump);
    };
    state.playRaf = requestAnimationFrame(pump);
  }

  function startAudioOrTimerSegmentsFallback() {
    const audio = el("previewAudio");
    if (audio && state.hasAudio && state.audioReady) {
      try {
        let segIdx = 0;
        audio.muted = !!state.audioMuted;
        audio.volume = state.audioVolume;
        audio.currentTime = state.segments[0].start;
        state.activeSegIdx = 0;
        const p = audio.play();
        if (p && p.catch) {
          p.catch(() => {
            if (state.playingSegments && !state.playTimer) {
              cancelAnimationFrame(state.playRaf);
              state.playRaf = 0;
              startTimerSegmentsFallback();
            }
          });
        }
        state.lastAudioFrameReqTs = 0;
        const pumpSeg = (now) => {
          if (!state.playingSegments || !state.segments.length) return;
          if (segIdx >= state.segments.length) segIdx = 0;
          const seg = state.segments[segIdx];
          let cur = Number(audio.currentTime || seg.start);
          if (cur >= seg.end - 0.02 || cur < seg.start - 0.15) {
            if (cur >= seg.end - 0.02) {
              segIdx = (segIdx + 1) % state.segments.length;
            }
            cur = state.segments[segIdx].start;
            try { audio.currentTime = cur; } catch (_) {}
          }
          const changedSeg = state.activeSegIdx !== segIdx;
          state.activeSegIdx = segIdx;
          state.t = clampTime(cur);
          if (changedSeg) updateRangeUI();
          else updatePlayheadAndHud();
          if (now - state.lastAudioFrameReqTs >= 33 && !state.frameInFlight) {
            state.lastAudioFrameReqTs = now;
            fetchFrame(state.t);
          }
          state.playRaf = requestAnimationFrame(pumpSeg);
        };
        state.playRaf = requestAnimationFrame(pumpSeg);
        return;
      } catch (_) {}
    }
    startTimerSegmentsFallback();
  }

  function startSegmentStream(segIdx, overrideStart) {
    if (!state.segments.length) return;
    let idx = Math.max(0, Math.min(state.segments.length - 1, segIdx | 0));
    const seg = state.segments[idx];
    const video = el("previewVideo");
    if (!video || !state.probe || !state.path) {
      startAudioOrTimerSegmentsFallback();
      return;
    }
    if (state.playRaf) {
      cancelAnimationFrame(state.playRaf);
      state.playRaf = 0;
    }
    const audio = el("previewAudio");
    if (audio && !audio.paused) {
      try { audio.pause(); } catch (_) {}
    }
    let sT = typeof overrideStart === "number" ? overrideStart : seg.start;
    if (sT < seg.start || sT >= seg.end - 0.02) {
      sT = seg.start;
    }
    const segDur = Math.max(0.1, seg.end - sT + 0.08);
    const token = ++state.videoStreamToken;
    const prevIdx = state.activeSegIdx;
    state.activeSegIdx = idx;
    state.videoStreamActive = true;
    state.videoStreamReady = false;
    state.videoStreamStart = sT;
    state.videoStreamEnd = seg.end;
    state.t = clampTime(sT);
    state.displayedTime = state.t;
    if (prevIdx !== idx) updateRangeUI();

    video.muted = !!state.audioMuted;
    video.volume = state.audioVolume;
    if (state.previewSub && state.subtitleCues.length === 0 && !state.subtitleFetchInFlight) {
      refreshSubtitleCues();
    }
    video.style.display = "block";
    syncPreviewNicoBounds(true);
    updatePreviewSubtitleOverlay(state.t);
    setPlayerModeBadge(true, "区間ループ再生 (準備中...)");

    const markReady = () => {
      if (state.videoStreamToken !== token || !state.playingSegments) return;
      if (!state.videoStreamReady) {
        state.videoStreamReady = true;
        setPlayerModeBadge(true, state.segments.length > 1 ? `区間 ${idx + 1}/${state.segments.length} 再生` : "区間ループ再生");
        drawCanvas();
      }
    };
    const triggerFallback = () => {
      if (state.videoStreamToken !== token || !state.playingSegments) return;
      detachPreviewVideo(false);
      drawCanvas();
      startAudioOrTimerSegmentsFallback();
    };
    const loopOrAdvance = () => {
      if (state.videoStreamToken !== token || !state.playingSegments || !state.segments.length) return;
      if (state.segments.length === 1 && state.videoStreamStart <= seg.start + 0.02 && state.videoStreamComplete && video.buffered && video.buffered.length > 0) {
        try {
          video.currentTime = 0;
          video.play();
          state.t = seg.start;
          state.displayedTime = seg.start;
          updatePlayheadAndHud();
          return;
        } catch (_) {}
      }
      const nextIdx = (idx + 1) % state.segments.length;
      startSegmentStream(nextIdx, state.segments[nextIdx].start);
    };
    video.onerror = triggerFallback;
    video.onended = loopOrAdvance;
    attachMSEPreviewStream(video, buildPreviewStreamUrl(sT, segDur, token), token, {
      isStillActive: () => state.playingSegments,
      onFirstFrame: markReady,
      onFallback: triggerFallback,
    });
    const pumpSeg = () => {
      if (state.videoStreamToken !== token || !state.playingSegments || !state.videoStreamActive || !state.segments.length) return;
      if (state.videoStreamReady) {
        const cur = clampTime(state.videoStreamStart + Number(video.currentTime || 0));
        if (cur >= seg.end - 0.02) {
          loopOrAdvance();
          if (state.videoStreamToken !== token) return;
          state.playRaf = requestAnimationFrame(pumpSeg);
          return;
        }
        state.t = cur;
        state.displayedTime = cur;
        updatePlayheadAndHud();
      }
      state.playRaf = requestAnimationFrame(pumpSeg);
    };
    state.playRaf = requestAnimationFrame(pumpSeg);
  }

  function togglePlay() {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    if (state.playing) {
      stopPlayback();
      return;
    }
    stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true });
    state.playing = true;
    el("btnPlay").textContent = "一時停止";
    const startT = (state.probe && state.t >= state.probe.duration - 0.15) ? 0 : state.t;
    startStreamPlay(startT);
  }
  el("btnPlay").addEventListener("click", togglePlay);

  function togglePlaySegments() {
    if (!state.loaded || !state.probe) return showToast("先に動画を読み込んでください");
    if (state.playingSegments) {
      stopPlayback();
      return;
    }
    stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true });
    ensureActiveSegments();
    state.playingSegments = true;
    el("btnPlaySegments").textContent = "停止";
    startSegmentStream(0, state.segments[0].start);
  }
  el("btnPlaySegments").addEventListener("click", togglePlaySegments);

  el("btnAudioMute").addEventListener("click", () => {
    state.audioMuted = !state.audioMuted;
    localStorage.setItem("tvt_audio_muted", state.audioMuted ? "1" : "0");
    syncAudioControls();
  });

  el("audioVolume").addEventListener("input", () => {
    const v = parseFloat(el("audioVolume").value);
    if (Number.isFinite(v)) {
      state.audioVolume = Math.max(0, Math.min(1, v));
      localStorage.setItem("tvt_audio_vol", String(state.audioVolume));
      if (state.audioVolume > 0 && state.audioMuted) {
        state.audioMuted = false;
        localStorage.setItem("tvt_audio_muted", "0");
      }
      syncAudioControls();
    }
  });

  if (window.ResizeObserver && el("timelineTrack")) {
    new ResizeObserver(() => drawWaveform()).observe(el("timelineTrack"));
  }

  document.querySelectorAll("#sceneChips .scene-chip").forEach((btn) => {
    btn.addEventListener("click", () => {
      const tag = btn.dataset.sceneTag;
      if (!tag) return;
      if (state.selectedSceneTags.has(tag)) state.selectedSceneTags.delete(tag);
      else state.selectedSceneTags.add(tag);
      renderSceneChips();
    });
  });

  el("btnClearSceneMeta").addEventListener("click", () => {
    clearSceneInputs({ dismissCurrentCue: true });
    showToast("シーンタグ・メモをクリアしました");
  });

  function escSakugaHtml(s) {
    return String(s || "").replace(/[&<>"']/g, (ch) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[ch]));
  }
  el("btnAnalyzeSakuga")?.addEventListener("click", async () => {
    if (!state.loaded) return;
    const btn = el("btnAnalyzeSakuga");
    const box = el("sakugaResultBox");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "作画分析中...";
    try {
      const startSec = (typeof state.inSec === "number" && typeof state.outSec === "number" && state.outSec > state.inSec) ? state.inSec : -1;
      const endSec = (typeof state.inSec === "number" && typeof state.outSec === "number" && state.outSec > state.inSec) ? state.outSec : -1;
      const res = await fetch("/api/ai/analyze_sakuga", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          instanceId: INSTANCE_ID,
          path: state.path,
          t: state.t,
          start: startSec,
          end: endSec,
          deint: state.deint || "bwdif60",
        }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "作画分析に失敗しました");
      const sk = d.sakuga || {};
      const parts = [];
      if (Array.isArray(sk.animators) && sk.animators.length > 0) {
        const list = sk.animators.map((a) => `${a.name} (${Math.round((a.confidence || 0) * 100)}%)`).join(" / ");
        parts.push(`<strong>推定原画:</strong> ${escSakugaHtml(list)}`);
      } else {
        parts.push(`<strong>推定原画:</strong> 特定候補なし${sk.copyrightTag ? ` (Sakugabooru: ${escSakugaHtml(sk.copyrightTag)})` : ""}`);
      }
      if (sk.styleSummary) {
        parts.push(`<strong>作画特徴:</strong> ${escSakugaHtml(sk.styleSummary)}`);
      }
      if (Array.isArray(sk.matches) && sk.matches.length > 0) {
        const links = sk.matches.map((m) => `<a href="${escSakugaHtml(m.postUrl)}" target="_blank" rel="noopener">#${m.postId} (${m.similarity}%)</a>`).join(" ");
        parts.push(`<strong>Sakugabooru一致:</strong> ${links}`);
      }
      if (box) {
        box.innerHTML = parts.join("<br>");
        box.style.display = "block";
      }
      if (Array.isArray(sk.tags) && sk.tags.length > 0 && el("stillSceneTags")) {
        const cur = String(el("stillSceneTags").value || "").split(/[,、\s]+/).map((s) => s.trim()).filter(Boolean);
        const merged = [...new Set([...cur, ...sk.tags])];
        el("stillSceneTags").value = merged.join(", ");
      }
      showToast(`作画分析完了 (${sk.elapsedSec || "?"}s / ${sk.frameCount || 0}フレーム)`);
    } catch (e) {
      showToast("作画分析エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });
  el("btnOcrFrame").addEventListener("click", async () => {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el("btnOcrFrame");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "読取中...";
    try {
      const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
      const res = await fetch("/api/ocr_frame", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: state.path, t: exactT, deint: state.deint, crop: state.crop }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "OCRに失敗しました");
      const txt = (d.text || "").trim();
      if (!txt) {
        showToast("画面内に認識できる文字が見つかりませんでした");
      } else {
        const noteEl = el("stillSceneNote");
        const cur = (noteEl.value || "").trim();
        noteEl.value = cur ? `${cur} ${txt}` : txt;
        showToast(`文字OCR読取: ${txt.slice(0, 40)}`);
      }
    } catch (e) {
      showToast("OCRエラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  el("btnAiAnalyzeFrame")?.addEventListener("click", async () => {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el("btnAiAnalyzeFrame");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "AI分析中...";
    try {
      const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
      const res = await fetch("/api/ai_analyze_frame", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          instanceId: INSTANCE_ID,
          path: state.path,
          t: exactT,
          deint: state.deint,
          crop: state.crop,
          dialogue: (el("stillDialogue")?.value || "").trim(),
        }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "AI分析に失敗しました");
      const parts = [];
      if (d.caption) parts.push(String(d.caption).trim());
      if (d.ocr) parts.push(`文字: ${String(d.ocr).trim()}`);
      if (el("stillSceneNote") && parts.length) {
        el("stillSceneNote").value = parts.join(" / ");
      }
      if (d.cutType) {
        document.querySelectorAll("#sceneChips .scene-chip").forEach((chip) => {
          if (chip.dataset.sceneTag === d.cutType) {
            state.selectedSceneTags.add(chip.dataset.sceneTag);
          }
        });
        renderSceneChips();
      }
      const combinedTags = [
        ...(Array.isArray(d.characters) ? d.characters : []),
        ...(Array.isArray(d.tags) ? d.tags : []),
      ];
      if (combinedTags.length && el("stillSceneTags")) {
        const curRaw = (el("stillSceneTags").value || "").trim();
        const existing = curRaw ? curRaw.split(/[,、;\s　]+/).filter(Boolean) : [];
        const merged = [...existing];
        for (const tg of combinedTags) {
          const clean = String(tg || "").trim().replace(/^#+/, "");
          if (clean && !merged.includes(clean)) merged.push(clean);
        }
        el("stillSceneTags").value = merged.join(" ");
      }
      state.aiAnalyzedKey = `${state.path}|${exactT.toFixed(3)}`;
      const charNote = Array.isArray(d.characters) && d.characters.length ? ` [人物: ${d.characters.slice(0, 3).join(", ")}]` : "";
      showToast(`AI分析完了 (${d.elapsedSec || "?"}s)${charNote}: ${(d.caption || d.cutType || "").slice(0, 36)}`);
    } catch (e) {
      showToast("AI分析エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  el("stillDialogue")?.addEventListener("input", () => {
    const v = (el("stillDialogue").value || "").trim();
    if (v === "") {
      state.dialogueManual = false;
      state.lastAutoDialogue = "";
      state.dialogueDismissedKey = lookupDialogueSpanAt().key;
    } else if (v === state.lastAutoDialogue) {
      state.dialogueManual = false;
      state.dialogueDismissedKey = "";
    } else {
      state.dialogueManual = true;
      state.dialogueDismissedKey = "";
    }
  });

  function snapActiveSegmentEdge(edge) {
    if (!state.loaded || !state.probe) {
      showToast("先に動画を読み込んでください");
      return;
    }
    ensureActiveSegments();
    const dur = Math.max(0.1, state.probe.duration);
    const minSpan = minSegSpan();
    const seg = state.segments[state.activeSegIdx];
    const cur = clampTime(state.displayedTime !== null ? state.displayedTime : state.t);

    if (edge === "start") {
      seg.start = Math.min(cur, Math.max(0, dur - minSpan));
      if (seg.end <= seg.start + minSpan * 0.5) {
        seg.end = Math.min(dur, Math.max(seg.start + minSpan, seg.start + 2.0));
      }
      sortSegmentsKeepingActive(seg);
      updateRangeUI();
      showToast(`開始フレームを ${fmtTime(seg.start)} に揃えました`);
    } else {
      seg.end = Math.max(cur, Math.min(dur, minSpan));
      if (seg.start >= seg.end - minSpan * 0.5) {
        seg.start = Math.max(0, Math.min(seg.end - minSpan, seg.end - 2.0));
      }
      sortSegmentsKeepingActive(seg);
      updateRangeUI();
      showToast(`終了フレームを ${fmtTime(seg.end)} に揃えました`);
    }
  }

  el("btnSetIn").addEventListener("click", () => snapActiveSegmentEdge("start"));
  el("btnSetOut").addEventListener("click", () => snapActiveSegmentEdge("end"));
  document.querySelectorAll("[data-snap-edge]").forEach((btn) => {
    btn.addEventListener("click", () => snapActiveSegmentEdge(btn.dataset.snapEdge));
  });

  el("btnStartMinus").addEventListener("click", () => nudgeActiveSegment("start", -1));
  el("btnStartPlus").addEventListener("click", () => nudgeActiveSegment("start", 1));
  el("btnMoveMinus").addEventListener("click", () => nudgeActiveSegment("move", -1));
  el("btnMovePlus").addEventListener("click", () => nudgeActiveSegment("move", 1));
  el("btnEndMinus").addEventListener("click", () => nudgeActiveSegment("end", -1));
  el("btnEndPlus").addEventListener("click", () => nudgeActiveSegment("end", 1));

  el("btnAddSeg").addEventListener("click", () => {
    if (!state.loaded || !state.probe) return showToast("先に動画を読み込んでください");
    const dur = Math.max(0.2, state.probe.duration);
    const cur = state.displayedTime !== null ? state.displayedTime : state.t;
    const ns = Math.max(0, Math.min(dur - 0.5, cur));
    const ne = Math.min(dur, ns + 1.0);
    const newSeg = { start: ns, end: ne };
    state.segments.push(newSeg);
    sortSegmentsKeepingActive(newSeg);
    updateRangeUI();
    showToast(`新しい区間 #${state.activeSegIdx + 1} を追加しました`);
  });

  el("btnResetSegs").addEventListener("click", () => {
    if (!state.loaded || !state.probe) return showToast("先に動画を読み込んでください");
    stopPlayback();
    const dur = state.probe.duration;
    const s0 = Math.max(0, dur - 5.0);
    state.segments = [{ start: s0, end: dur }];
    state.activeSegIdx = 0;
    updateRangeUI();
    showToast("選択区間をリセットしました");
  });

  el("btnTogglePicker").addEventListener("click", () => {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const d = el("pickerDrawer");
    if (d.style.display === "none") openPicker();
    else d.style.display = "none";
  });
  el("btnRefreshPicker").addEventListener("click", openPicker);
  el("btnClosePicker").addEventListener("click", () => { el("pickerDrawer").style.display = "none"; });

  const KIND_INFO = {
    still: { key: "stillOutputDir", label: "保存先 (静止画)", title: "静止画の保存フォルダを選択" },
    stitch: { key: "stillOutputDir", label: "保存先 (パノラマ / 静止画)", title: "静止画・パノラマの保存フォルダを選択" },
    gif: { key: "gifOutputDir", label: "保存先 (GIF/アニメ)", title: "GIF/アニメの保存フォルダを選択" },
    clip: { key: "clipOutputDir", label: "保存先 (動画切り出し)", title: "動画切り出しの保存フォルダを選択" },
  };

  function currentPreviewExt(kind) {
    if (kind === "still" || kind === "stitch") {
      const fmt = el("stillFormat")?.value || "png";
      if (fmt === "jpg_q98") return "jpg";
      if (fmt === "webp_q95" || fmt === "webp_lossless") return "webp";
      return "png";
    }
    if (kind === "gif") {
      const enc = el("gifEncoder")?.value || "gifski";
      if (enc === "webp_anim" || enc === "webp_lossy") return "webp";
      if (enc === "apng") return "png";
      return "gif";
    }
    if (kind === "clip") {
      const pr = el("clipPreset")?.value || "nvenc_h264_60";
      if (pr === "lossless_ts") return "ts";
      return "mp4";
    }
    return "";
  }

  function updateLocalAiEndpointVisibility() {
    const row = el("cfgLocalAIEndpointRow");
    if (!row) return;
    row.style.display = el("cfgLocalAIMode")?.value === "openai_api" ? "flex" : "none";
  }

  async function refreshLocalAiStatus() {
    const stEl = el("localAiStatusText");
    if (!stEl) return;
    try {
      const res = await fetch("/api/ai/status");
      const d = await res.json();
      if (!res.ok || !d.ok) {
        stEl.textContent = "取得エラー";
        return;
      }
      if (d.mode === "off") {
        stEl.textContent = "無効";
        return;
      }
      if (d.mode === "openai_api") {
        const ep = d.endpoint || "(未設定)";
        stEl.textContent = d.available
          ? `${ep} (${d.model || "auto"})`
          : "エンドポイント未設定";
        return;
      }
      const stateLabel = d.running ? "起動中" : (d.available ? "待機中" : "未配置");
      const mod = d.model || "未検出";
      const qStr = d.queueLen > 0 ? ` · キュー ${d.queueLen}件` : "";
      const pendStr = typeof d.pendingCount === "number"
        ? ` · 未解析 ${d.pendingCount}件${d.backfillActive ? " (補完中)" : ""}`
        : "";
      stEl.textContent = `${stateLabel} | ${mod}${qStr}${pendStr}`;
    } catch (_) {
      stEl.textContent = "ローカルAI状態の確認に失敗しました";
    }
  }

  function setOptionsError(msg) {
    const errEl = el("optSaveError");
    if (!errEl) return;
    if (msg) {
      errEl.textContent = msg;
      errEl.style.display = "block";
    } else {
      errEl.textContent = "";
      errEl.style.display = "none";
    }
  }

  function setOptionsDirty(dirty) {
    state.optionsDirty = !!dirty;
    const hint = el("optDirtyHint");
    if (hint) hint.style.display = state.optionsDirty ? "inline" : "none";
    if (!dirty) setOptionsError("");
  }

  function populateOptionsFields(settings) {
    if (!settings) return;
    if (el("cfgStillDir")) el("cfgStillDir").value = settings.stillOutputDir || "";
    if (el("cfgGifDir")) el("cfgGifDir").value = settings.gifOutputDir || "";
    if (el("cfgClipDir")) el("cfgClipDir").value = settings.clipOutputDir || "";
    if (el("cfgTempDir")) el("cfgTempDir").value = settings.tempDir || "";
    if (el("cfgSubtitlesDir")) el("cfgSubtitlesDir").value = settings.subtitlesDir || "";
    if (el("cfgNicoCommentsDir")) el("cfgNicoCommentsDir").value = settings.nicoCommentsDir || "";
    if (el("cfgNicoJKLogDir")) el("cfgNicoJKLogDir").value = settings.nicoJKLogDir || "";
    if (el("cfgAutoFetchNicoComments")) el("cfgAutoFetchNicoComments").checked = settings.autoFetchNicoComments !== false;
    if (el("cfgFolderStructure")) el("cfgFolderStructure").value = settings.folderStructure || "program_episode";
    if (el("cfgCustomSubdirTemplate")) el("cfgCustomSubdirTemplate").value = settings.customSubdirTemplate ?? "{program}\\{episode}";
    if (el("cfgCustomFilenameTemplate")) el("cfgCustomFilenameTemplate").value = settings.customFilenameTemplate || "{date}_{time}_{ms}";
    if (el("cfgCapturePreset")) el("cfgCapturePreset").value = settings.capturePreset || "anime_ai";
    if (el("stillFormat") && settings.stillFormat) {
      el("stillFormat").value = normalizeEnum(settings.stillFormat, ["png", "webp_lossless", "webp_q95", "jpg_q98"], "png");
    }
    if (el("deintSelect") && settings.stillDeint) {
      const mappedDeint = settings.stillDeint === "bwdif" ? "bwdif30" : settings.stillDeint;
      const deintNode = el("deintSelect");
      if (Array.from(deintNode.options).some((o) => o.value === mappedDeint)) {
        deintNode.value = mappedDeint;
        state.deint = mappedDeint;
      }
    }
    if (el("cfgCaptureDelayMs")) el("cfgCaptureDelayMs").value = String(settings.captureDelayMs ?? 300);
    if (el("cfgQuickClipSec")) el("cfgQuickClipSec").value = String(settings.quickClipSeconds ?? 30);
    if (el("cfgAutoPreset")) el("cfgAutoPreset").value = settings.autoCapturePreset || "anime_ai";
    if (el("cfgAutoIntervalSec")) el("cfgAutoIntervalSec").value = ((settings.autoCaptureIntervalMs || 2000) / 1000).toFixed(1);
    if (el("cfgAutoMode")) el("cfgAutoMode").value = settings.autoCaptureMode || "interval";
    if (el("cfgAutoSkipDup")) el("cfgAutoSkipDup").checked = settings.autoCaptureSkipDuplicate !== false;
    if (el("cfgAutoSkipBlack")) el("cfgAutoSkipBlack").checked = settings.autoCaptureSkipBlack !== false;
    if (el("cfgAutoDupThresh")) el("cfgAutoDupThresh").value = String(settings.autoCaptureDuplicateThreshold ?? 3.5);
    if (el("cfgAutoSceneThresh")) el("cfgAutoSceneThresh").value = String(settings.autoCaptureSceneThreshold ?? 12);
    if (el("cfgEmbedSearchMetadata")) el("cfgEmbedSearchMetadata").checked = settings.embedSearchMetadata !== false;
    if (el("cfgIncludeSceneInFilename")) el("cfgIncludeSceneInFilename").checked = !!settings.includeSceneInFilename;
    if (el("cfgMaxRewindMin")) el("cfgMaxRewindMin").value = String(settings.maxRewindMinutes ?? 30);
    if (el("cfgDefaultDumpSec")) el("cfgDefaultDumpSec").value = String(settings.defaultDumpSeconds ?? 300);
    if (el("cfgRingBufferMB")) el("cfgRingBufferMB").value = String(settings.ringBufferMB ?? 6144);
    if (el("cfgAutoLocalAIMetadata")) el("cfgAutoLocalAIMetadata").checked = settings.autoLocalAIMetadata !== false;
    if (el("cfgEnableWebCharacterSearch")) el("cfgEnableWebCharacterSearch").checked = settings.enableWebCharacterSearch !== false;
    const logoOn = settings.suppressLogos !== false;
    if (el("cfgSuppressLogos")) el("cfgSuppressLogos").checked = logoOn;
    if (el("cfgUpscale4K")) el("cfgUpscale4K").checked = !!settings.upscale4K;
    if (el("cfgUpscaleScale")) {
      el("cfgUpscaleScale").value = normalizeEnum(settings.upscaleScale, ["4k", "1.5x", "2x", "3x", "4x"], "4k");
    }
    if (el("cfgUpscaleMethod")) {
      el("cfgUpscaleMethod").value = normalizeEnum(
        settings.upscaleMethod,
        ["lanczos", "spline", "bicubic", "realesrgan_anime", "realesrgan_x4plus_anime", "realesrgan_x4plus"],
        "lanczos"
      );
    }
    if (el("cfgAutoCaptureUpscale")) el("cfgAutoCaptureUpscale").checked = !!settings.autoCaptureUpscale;
    if (el("cfgStitchUpscale")) el("cfgStitchUpscale").checked = !!settings.stitchUpscale;
    if (el("cfgSubtitleFontName")) el("cfgSubtitleFontName").value = settings.subtitleFontName || "Yu Gothic UI";
    if (el("cfgSubtitleFontSize")) el("cfgSubtitleFontSize").value = String(settings.subtitleFontSize ?? 64);
    if (el("cfgSubtitleFontColor")) el("cfgSubtitleFontColor").value = (settings.subtitleFontColor || "#ffffff").toLowerCase();
    if (el("cfgSubtitleBgOpacity")) el("cfgSubtitleBgOpacity").value = String(Math.round((settings.subtitleBgOpacity ?? 0.68) * 100));
    if (el("cfgInstantCaptureMode")) {
      el("cfgInstantCaptureMode").value = normalizeEnum(settings.instantCaptureMode, ["single", "with_sub", "with_sub_nico"], "single");
    }
    syncInstantCaptureLabels();
    applySubtitleOverlayStyle();
    if (el("cfgLocalAIMode")) el("cfgLocalAIMode").value = settings.localAIMode || "llama_server";
    if (el("cfgLocalAIEndpoint")) el("cfgLocalAIEndpoint").value = settings.localAIEndpoint || "";
    if (el("cfgLocalAIModel")) el("cfgLocalAIModel").value = settings.localAIModel || "Qwen3VL-4B-Instruct-Q4_K_M.gguf";
    if (el("cfgLocalAIIdleSec")) el("cfgLocalAIIdleSec").value = String(settings.localAIIdleSec ?? 180);
    if (el("cfgCatalogDbPath")) el("cfgCatalogDbPath").value = settings.catalogDbPath || "";
    updateModalCustomVisibility();
    updateLocalAiEndpointVisibility();
    setOptionsDirty(false);
  }

  function syncSaveCardFromSettings() {
    if (!state.settings) return;
    const info = KIND_INFO[state.activeTab] || KIND_INFO.still;
    if (el("saveCardLabel")) el("saveCardLabel").textContent = info.label;
    populateOptionsFields(state.settings);
    updateOptionSummaries();
  }

  async function refreshPathPreview(overrides = null, targetElId = "savePathPreview") {
    const outEl = el(targetElId);
    if (!outEl) return;
    const kind = (overrides && overrides.kind) || state.activeTab || "still";
    const info = KIND_INFO[kind] || KIND_INFO.still;
    const payload = overrides
      ? { instanceId: INSTANCE_ID, ext: currentPreviewExt(kind), ...overrides }
      : {
          instanceId: INSTANCE_ID,
          kind,
          outputDir: state.settings ? (state.settings[info.key] || "") : "",
          folderStructure: state.settings ? (state.settings.folderStructure || "program_episode") : "program_episode",
          ext: currentPreviewExt(kind),
        };
    try {
      const res = await fetch("/api/preview_path", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const d = await res.json();
      if (d.ok) {
        if (targetElId === "savePathPreview") {
          state.lastPreviewDir = d.dir || (state.settings ? state.settings[info.key] : "");
        }
        let displayPath = d.fullPath || "";
        if (targetElId === "savePathPreview" && displayPath) {
          const parts = String(displayPath).split(/[\\/]+/).filter(Boolean);
          if (parts.length > 3) displayPath = "...\\" + parts.slice(-3).join("\\");
        }
        outEl.textContent = displayPath;
        outEl.title = displayPath;
      }
    } catch (_) {}
  }

  async function saveSettingsPatch(patch, silentToast = false) {
    const res = await fetch("/api/settings", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(patch),
    });
    const d = await res.json();
    if (!res.ok || !d.ok) {
      const errMsg = d.error || "設定の保存に失敗しました";
      if (state.activeView !== "options") syncSaveCardFromSettings();
      setOptionsError(errMsg);
      showToast(errMsg);
      await refreshPathPreview();
      return false;
    }
    state.settings = d.settings;
    syncSaveCardFromSettings();
    await refreshPathPreview();
    setOptionsDirty(false);
    if (!silentToast) showToast("保存先設定を更新しました");
    return true;
  }

  function selectOptionsSection(sec) {
    const targetSec = el("opt-sec-" + sec) ? sec : "paths";
    state.activeOptSec = targetSec;
    document.querySelectorAll(".opt-nav-btn").forEach((b) => {
      const active = b.dataset.optSec === targetSec;
      b.classList.toggle("active", active);
      if (active) b.setAttribute("aria-current", "true");
      else b.removeAttribute("aria-current");
    });
    document.querySelectorAll(".opt-section").forEach((s) => {
      s.classList.toggle("active", s.id === "opt-sec-" + targetSec);
    });
  }

  async function refreshCatalogOptStatus() {
    const stEl = el("cfgCatalogStatus");
    if (!stEl) return;
    try {
      const res = await fetch("/api/catalog/status");
      const d = await res.json();
      if (!res.ok || !d.ok) {
        stEl.textContent = "取得エラー: " + (d.error || "");
        return;
      }
      const mb = d.dbSizeBytes ? (d.dbSizeBytes / (1024 * 1024)).toFixed(2) : "0.00";
      stEl.textContent = `登録 ${d.total || 0}件 (${mb} MB)${d.scanning ? " · スキャン中" : ""}`;
    } catch (_) {
      stEl.textContent = "状態確認エラー";
    }
  }

  function applyShellViewClasses(view) {
    if (view !== "studio" && (state.playing || state.playingSegments)) {
      stopPlayback();
    }
    state.activeView = view;
    const shell = document.querySelector(".app-shell");
    shell?.classList.toggle("in-options", view === "options");
    shell?.classList.toggle("in-catalog", view === "catalog");
    document.querySelectorAll(".studio-only-ctrl").forEach((n) => {
      n.setAttribute("aria-hidden", view === "studio" ? "false" : "true");
    });
    [
      ["navStudio", view === "studio"],
      ["navCatalog", view === "catalog"],
      ["navOptions", view === "options"],
    ].forEach(([id, active]) => {
      const n = el(id);
      if (!n) return;
      n.classList.toggle("active", active);
      if (active) n.setAttribute("aria-current", "page");
      else n.removeAttribute("aria-current");
    });
    if (el("studioView")) el("studioView").style.display = view === "studio" ? "grid" : "none";
    if (el("catalogView")) el("catalogView").style.display = view === "catalog" ? "flex" : "none";
    if (el("optionsView")) el("optionsView").style.display = view === "options" ? "grid" : "none";
  }

  async function openCatalogView() {
    applyShellViewClasses("catalog");
    if (location.hash !== "#catalog") {
      history.replaceState(null, "", location.pathname + location.search + "#catalog");
    }
    await loadCatalogFacets(el("catProgram")?.value || "");
    await runCatalogSearch(false);
  }

  async function openOptionsView(sec = "paths") {
    applyShellViewClasses("options");
    selectOptionsSection(sec);
    if (location.hash !== "#options") {
      history.replaceState(null, "", location.pathname + location.search + "#options");
    }
    try {
      const res = await fetch(`/api/state?instance=${INSTANCE_ID}`);
      const d = await res.json();
      if (res.ok && d.settings) {
        state.settings = d.settings;
        populateOptionsFields(d.settings);
      }
    } catch (_) {}
    refreshLocalAiStatus();
    refreshCatalogOptStatus();
    refreshModalPreview();
  }

  function closeOptionsView() {
    applyShellViewClasses("studio");
    if (location.hash === "#options" || location.hash === "#catalog") {
      history.replaceState(null, "", location.pathname + location.search);
    }
    drawWaveform();
    syncSaveCardFromSettings();
    refreshPathPreview();
  }

  // Tabs
  document.querySelectorAll(".tab-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab-btn").forEach((b) => {
        b.classList.remove("active");
        b.setAttribute("aria-selected", "false");
      });
      document.querySelectorAll(".tab-pane").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      btn.setAttribute("aria-selected", "true");
      state.activeTab = btn.dataset.tab;
      el("tab-" + state.activeTab).classList.add("active");
      syncSaveCardFromSettings();
      refreshPathPreview();
    });
  });

  el("btnQuickOpenDir").addEventListener("click", async () => {
    const info = KIND_INFO[state.activeTab] || KIND_INFO.still;
    const target = (state.settings && state.settings[info.key]) || state.lastPreviewDir;
    if (!target) return;
    const res = await fetch("/api/open_dir", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: target }),
    });
    if (!res.ok) {
      const d = await res.json().catch(() => ({}));
      showToast(d.error || "フォルダを開けませんでした");
    }
  });

  // GIF presets, sliders & UI option summary sync
  el("gifQuality").addEventListener("input", () => {
    el("gifQualityVal").textContent = el("gifQuality").value;
    saveUiPrefs();
    updateOptionSummaries();
  });
  el("clipCq").addEventListener("input", () => {
    el("clipCqVal").textContent = el("clipCq").value;
    saveUiPrefs();
    updateOptionSummaries();
  });

  document.querySelectorAll("[data-gif-preset]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const prevDeint = state.deint;
      const p = btn.dataset.gifPreset;
      if (p === "anime") {
        el("deintSelect").value = "ivtc24"; state.deint = "ivtc24";
        el("gifEncoder").value = "gifski"; el("gifFps").value = "24"; el("gifWidth").value = "720"; el("gifQuality").value = "96";
        el("gifMaxSizeMB").value = "0"; el("gifCompressLevel").value = "none";
      } else if (p === "smooth") {
        el("deintSelect").value = "bwdif60"; state.deint = "bwdif60";
        el("gifEncoder").value = "gifski"; el("gifFps").value = "50"; el("gifWidth").value = "720"; el("gifQuality").value = "94";
        el("gifMaxSizeMB").value = "0"; el("gifCompressLevel").value = "none";
      } else if (p === "sns") {
        el("gifEncoder").value = "gifski"; el("gifFps").value = "20"; el("gifWidth").value = "720"; el("gifQuality").value = "90";
        el("gifMaxSizeMB").value = "15"; el("gifCompressLevel").value = "balanced";
        if (el("gifXCompat")) el("gifXCompat").checked = true;
      } else if (p === "webp") {
        el("gifEncoder").value = "webp_anim"; el("gifFps").value = "30"; el("gifWidth").value = "960"; el("gifQuality").value = "90";
        el("gifMaxSizeMB").value = "0"; el("gifCompressLevel").value = "balanced";
      }
      el("gifQualityVal").textContent = el("gifQuality").value;
      saveUiPrefs();
      updateOptionSummaries();
      refreshPathPreview();
      if (state.deint !== prevDeint) fetchFrame(state.t);
      showToast("プリセットを適用しました");
    });
  });

  function syncPreviewOverlayToggles() {
    const subBtn = el("btnPreviewSub");
    if (subBtn) subBtn.setAttribute("aria-pressed", state.previewSub ? "true" : "false");
    const nicoBtn = el("btnPreviewNico");
    if (nicoBtn) nicoBtn.setAttribute("aria-pressed", state.previewNico ? "true" : "false");
  }

  el("btnPreviewSub")?.addEventListener("click", () => {
    state.previewSub = !state.previewSub;
    state.previewSubUserToggled = true;
    syncPreviewOverlayToggles();
    saveUiPrefs();
    if (state.previewSub && state.subtitleCues.length === 0) refreshSubtitleCues();
    updatePreviewSubtitleOverlay(getPreviewSubTime());
  });
  el("btnPreviewNico")?.addEventListener("click", () => {
    state.previewNico = !state.previewNico;
    syncPreviewOverlayToggles();
    saveUiPrefs();
    if (state.previewNico) {
      const dur = state.probe ? Number(state.probe.duration || 0) : 0;
      const lastT = state.nicoComments.length > 0 ? Number(state.nicoComments[state.nicoComments.length - 1]?.timeSec || 0) : -1;
      if (state.nicoComments.length === 0 || (dur > 0 && lastT < dur - 2.0)) {
        refreshNicoComments();
      }
    }
    updatePreviewNicoOverlay(getPreviewNicoTime());
  });
  ["cfgSubtitleFontName", "cfgSubtitleFontSize", "cfgSubtitleFontColor", "cfgSubtitleBgOpacity"].forEach((id) => {
    const refreshSub = () => {
      state.lastSubRenderKey = "";
      updatePreviewSubtitleOverlay();
    };
    el(id)?.addEventListener("input", refreshSub);
    el(id)?.addEventListener("change", refreshSub);
  });
  ["stillFormat", "stitchSampleFps", "stitchAutoCrop", "gifEncoder", "gifFps", "gifWidth", "gifSpeed", "gifBoomerang", "gifMaxSizeMB", "gifCompressLevel", "gifXCompat", "clipPreset"].forEach((id) => {
    el(id)?.addEventListener("change", () => {
      saveUiPrefs();
      if (id === "stillFormat") setOptionsDirty(true);
      updateOptionSummaries();
      refreshPathPreview();
    });
  });
  ["cfgCapturePreset", "cfgUpscale4K", "cfgUpscaleScale", "cfgUpscaleMethod", "cfgAutoCaptureUpscale", "cfgStitchUpscale", "cfgEmbedSearchMetadata", "cfgIncludeSceneInFilename", "cfgAutoLocalAIMetadata", "cfgSuppressLogos"].forEach((id) => {
    el(id)?.addEventListener("change", () => updateOptionSummaries());
  });
  el("cfgInstantCaptureMode")?.addEventListener("change", () => {
    syncInstantCaptureLabels();
  });
  document.querySelectorAll("#optionsView input, #optionsView select").forEach((node) => {
    node.addEventListener("input", () => setOptionsDirty(true));
    node.addEventListener("change", () => setOptionsDirty(true));
  });
  el("cfgLocalAIMode")?.addEventListener("change", () => {
    updateLocalAiEndpointVisibility();
    refreshLocalAiStatus();
  });

  el("btnSaveStill").addEventListener("click", () => exportStill(1, { mode: "clean" }));
  el("btnSaveStillSub")?.addEventListener("click", () => exportStill(1, { mode: "arib" }));
  el("btnSaveStillNico")?.addEventListener("click", () => exportStill(1, { mode: "nico" }));
  el("btnSaveStillNicoSub")?.addEventListener("click", () => exportStill(1, { mode: "nico_arib" }));
  el("btnBurstSave").addEventListener("click", () => exportStill(9, { mode: "clean" }));

  function applySubtitleOverlayStyle() {
    const ov = el("previewSubOverlay");
    if (!ov) return;
    const fontName = el("cfgSubtitleFontName")?.value || state.settings?.subtitleFontName || "Yu Gothic UI";
    const fontSize = Number(el("cfgSubtitleFontSize")?.value ?? state.settings?.subtitleFontSize ?? 64);
    const bgPct = el("cfgSubtitleBgOpacity") ? Number(el("cfgSubtitleBgOpacity").value) : Math.round((state.settings?.subtitleBgOpacity ?? 0.68) * 100);
    const bgAlpha = Math.max(0, Math.min(1, bgPct / 100));
    ov.style.fontFamily = `"${fontName}", "Meiryo", "Yu Gothic UI", sans-serif`;
    ov.style.background = bgAlpha <= 0.01 ? "transparent" : `rgba(0, 0, 0, ${bgAlpha.toFixed(2)})`;
    ov.style.fontSize = `clamp(14px, ${(fontSize / 26).toFixed(2)}vw, ${Math.round(fontSize * 0.55)}px)`;
    if (el("cfgSubtitleFontSizeVal")) el("cfgSubtitleFontSizeVal").textContent = String(fontSize);
    if (el("cfgSubtitleBgOpacityVal")) el("cfgSubtitleBgOpacityVal").textContent = String(bgPct);
  }

  function assAlignTransform(an) {
    switch (Number(an || 7)) {
      case 1: return "translate(0, -100%)";
      case 2: return "translate(-50%, -100%)";
      case 3: return "translate(-100%, -100%)";
      case 4: return "translate(0, -50%)";
      case 5: return "translate(-50%, -50%)";
      case 6: return "translate(-100%, -50%)";
      case 8: return "translate(-50%, 0)";
      case 9: return "translate(-100%, 0)";
      case 7:
      default: return "translate(0, 0)";
    }
  }

  function lookupDialogueSpanAt(tSec) {
    const t = typeof tSec === "number" ? tSec : (state.displayedTime !== null ? state.displayedTime : state.t);
    const spans = Array.isArray(state.dialogueSpans) ? state.dialogueSpans : [];
    if (spans.length > 0) {
      const active = spans.filter((sp) => t >= sp.start - 0.3 && t <= sp.end + 0.3);
      if (active.length === 0) return { key: "", text: "" };
      const maxStart = active.reduce((mx, sp) => (sp.start > mx ? sp.start : mx), -1);
      const picked = active.filter((sp) => sp.start >= maxStart - 0.25);
      const texts = [];
      const seen = new Set();
      for (const sp of picked) {
        const tx = String(sp.text || "").trim();
        if (tx && !seen.has(tx)) {
          seen.add(tx);
          texts.push(tx);
        }
      }
      const joined = texts.join(" / ");
      return joined ? { key: `${maxStart.toFixed(2)}:${joined}`, text: joined } : { key: "", text: "" };
    }
    const cues = Array.isArray(state.subtitleCues) ? state.subtitleCues : [];
    if (cues.length === 0) return { key: "", text: "" };
    const active = cues.filter((c) => t >= c.start - 0.3 && t <= c.end + 0.3 && !(Number(c.fontScale || 1) > 0 && Number(c.fontScale || 1) <= 0.65));
    if (active.length === 0) return { key: "", text: "" };
    const maxStart = active.reduce((mx, c) => (c.start > mx ? c.start : mx), -1);
    const texts = [];
    const seen = new Set();
    for (const c of active) {
      if (c.start < maxStart - 0.25) continue;
      const tx = String(c.text || "").replace(/\s*\n+\s*/g, " / ").trim();
      if (tx && !seen.has(tx)) {
        seen.add(tx);
        texts.push(tx);
      }
    }
    const joined = texts.join(" / ");
    return joined ? { key: `${maxStart.toFixed(2)}:${joined}`, text: joined } : { key: "", text: "" };
  }

  function syncAutoDialogue(tSec) {
    if (!state.loaded || state.dialogueManual) return;
    const inp = el("stillDialogue");
    if (!inp || document.activeElement === inp) return;
    const cur = (inp.value || "").trim();
    if (cur !== "" && cur !== state.lastAutoDialogue) return;
    const hit = lookupDialogueSpanAt(tSec);
    if (hit.key && hit.key === state.dialogueDismissedKey) return;
    if (hit.key !== state.dialogueDismissedKey) {
      state.dialogueDismissedKey = "";
    }
    if (inp.value !== hit.text) {
      inp.value = hit.text;
    }
    state.lastAutoDialogue = hit.text;
  }

  function updatePreviewSubtitleOverlay(tSec) {
    const ov = el("previewSubOverlay");
    if (!ov) return;
    const enabled = !!state.previewSub;
    if (!enabled || !state.loaded) {
      if (state.lastSubRenderKey !== "off") {
        state.lastSubRenderKey = "off";
        ov.style.display = "none";
      }
      return;
    }
    const cues = Array.isArray(state.subtitleCues) ? state.subtitleCues : [];
    const t = typeof tSec === "number" ? tSec : getPreviewSubTime();
    const active = cues.filter((c) => c.start <= t + 0.05 && t < c.end - 0.02);
    const maxStart = active.reduce((mx, c) => (c.start > mx ? c.start : mx), -1);
    const defaultColor = el("cfgSubtitleFontColor")?.value || state.settings?.subtitleFontColor || "#FFFFFF";
    const items = [];
    const seenKey = new Set();
    for (const c of active) {
      if (c.start < maxStart - 0.25) continue;
      const txt = String(c.text || "").replace(/\s*\/\s*/g, "\n").trim();
      const px = Number(c.posX || 0);
      const py = Number(c.posY || 0);
      const fs = Number(c.fontScale || 1.0);
      const an = Number(c.align || 0);
      const key = `${txt}|${px.toFixed(1)}|${py.toFixed(1)}`;
      if (txt && !seenKey.has(key)) {
        seenKey.add(key);
        items.push({ text: txt, color: c.color || defaultColor, posX: px, posY: py, fontScale: fs > 0 ? fs : 1.0, align: an, key });
      }
    }
    if (items.length === 0) {
      if (state.lastSubRenderKey !== "empty") {
        state.lastSubRenderKey = "empty";
        ov.style.display = "none";
      }
      return;
    }

    const fontName = el("cfgSubtitleFontName")?.value || state.settings?.subtitleFontName || "Yu Gothic UI";
    const fontSize = Number(el("cfgSubtitleFontSize")?.value ?? state.settings?.subtitleFontSize ?? 64);
    const bgPct = el("cfgSubtitleBgOpacity") ? Number(el("cfgSubtitleBgOpacity").value) : Math.round((state.settings?.subtitleBgOpacity ?? 0.68) * 100);
    const bounds = state.cachedBounds || syncPreviewNicoBounds();
    const hasNativePos = items.some((it) => it.posX > 0 && it.posY > 0);
    const stageH = (bounds && bounds.height) || (ov.parentElement ? ov.parentElement.clientHeight : 540);
    const bKey = bounds ? `${Math.round(bounds.left)},${Math.round(bounds.top)},${Math.round(bounds.width)},${Math.round(stageH)}` : `0,0,0,${Math.round(stageH)}`;
    const renderKey = `${fontName}|${fontSize}|${bgPct}|${bKey}|${hasNativePos ? 1 : 0}|` + items.map((it) => `${it.key}:${it.color}:${it.fontScale}:${it.align}`).join(";");
    if (renderKey === state.lastSubRenderKey) {
      return;
    }
    state.lastSubRenderKey = renderKey;
    applySubtitleOverlayStyle();

    const bgAlpha = Math.max(0, Math.min(1, bgPct / 100));
    const bgCss = bgAlpha <= 0.01 ? "transparent" : `rgba(0, 0, 0, ${bgAlpha.toFixed(2)})`;

    ov.innerHTML = "";
    if (hasNativePos) {
      ov.classList.add("pos-layer");
      if (bounds && bounds.width > 0 && bounds.height > 0) {
        ov.style.left = `${bounds.left.toFixed(1)}px`;
        ov.style.top = `${bounds.top.toFixed(1)}px`;
        ov.style.width = `${bounds.width.toFixed(1)}px`;
        ov.style.height = `${bounds.height.toFixed(1)}px`;
        ov.style.right = "auto";
        ov.style.bottom = "auto";
      } else {
        ov.style.top = "0";
        ov.style.left = "0";
        ov.style.right = "0";
        ov.style.bottom = "0";
        ov.style.width = "100%";
        ov.style.height = "100%";
      }
      ov.style.transform = "none";
      ov.style.background = "transparent";
      ov.style.padding = "0";

      const basePx = Math.max(12, Math.round((stageH > 100 ? stageH : 540) * (fontSize / 1080)));
      for (const it of items) {
        const div = document.createElement("div");
        div.className = "sub-cue-item" + (it.fontScale <= 0.65 ? " is-ruby" : "");
        div.textContent = it.text;
        div.style.color = it.color;
        div.style.background = bgCss;
        div.style.fontFamily = `"${fontName}", "Meiryo", "Yu Gothic UI", sans-serif`;
        const pxSize = Math.max(9, Math.round(basePx * it.fontScale));
        div.style.fontSize = `${pxSize}px`;
        div.style.left = `${Math.max(1, Math.min(98, it.posX || 14)).toFixed(2)}%`;
        div.style.top = `${Math.max(1, Math.min(98, it.posY || 82)).toFixed(2)}%`;
        div.style.transform = assAlignTransform(it.align || 7);
        ov.appendChild(div);
      }
    } else {
      ov.classList.remove("pos-layer");
      ov.style.width = "";
      ov.style.height = "";
      ov.style.right = "auto";
      ov.style.top = "auto";
      const wrapH = ov.parentElement ? ov.parentElement.clientHeight : 0;
      const bottomPad = bounds && wrapH > 0 ? Math.max(24, Math.round(wrapH - (bounds.top + bounds.height) + Math.max(18, bounds.height * 0.05))) : 34;
      ov.style.bottom = `${bottomPad}px`;
      ov.style.left = "50%";
      ov.style.transform = "translateX(-50%)";
      ov.style.textAlign = "left";
      ov.style.background = bgCss;
      ov.style.padding = "";
      for (const it of items) {
        const div = document.createElement("div");
        div.textContent = it.text;
        div.style.color = it.color;
        if (it.fontScale && it.fontScale !== 1.0) {
          div.style.fontSize = `${Math.round(it.fontScale * 100)}%`;
        }
        ov.appendChild(div);
      }
    }
    ov.style.display = "block";
  }

  function updatePreviewNicoOverlay(tSec) {
    const ov = el("previewNicoOverlay");
    if (!ov) return;
    const enabled = !!state.previewNico;
    const list = Array.isArray(state.nicoComments) ? state.nicoComments : [];
    if (!enabled || !state.loaded || list.length === 0) {
      if (ov.style.display !== "none" || state.nicoDomPool.size > 0) {
        ov.style.display = "none";
        clearNicoDomPool();
      }
      return;
    }
    const bounds = state.cachedBounds || syncPreviewNicoBounds();
    const canvas = el("previewCanvas");
    const boxW = Math.max(320, (bounds && bounds.width) || (canvas && canvas.clientWidth) || 960);
    const boxH = Math.max(180, (bounds && bounds.height) || (canvas && canvas.clientHeight) || 540);
    const basePx = Math.max(12, boxH / 16.5);
    const t = typeof tSec === "number" ? tSec : getPreviewNicoTime();
    const scrollDur = 4.2;
    const fixedDur = 3.0;
    const lanes = 11;

    // Binary search for the first comment that could be visible at time t
    const minT = t - scrollDur - 1.0;
    let lo = 0, hi = list.length;
    while (lo < hi) {
      const mid = (lo + hi) >> 1;
      if (Number(list[mid]?.timeSec || 0) < minT) lo = mid + 1;
      else hi = mid;
    }

    const nakaFree = new Array(lanes).fill(-999);
    const ueFree = new Array(lanes).fill(-999);
    const shitaFree = new Array(lanes).fill(-999);
    const activeKeys = new Set();
    const frag = document.createDocumentFragment();
    let count = 0;

    for (let idx = lo; idx < list.length; idx++) {
      const c = list[idx];
      const ct = Number(c.timeSec || 0);
      if (ct > t + 0.01) break;
      const pos = c.pos || "naka";
      const dur = (pos === "ue" || pos === "shita") ? fixedDur : scrollDur;

      let lane = 0;
      if (pos === "ue") {
        for (let i = 0; i < lanes; i++) {
          if (ueFree[i] <= ct) { lane = i; break; }
          if (ueFree[i] < ueFree[lane]) lane = i;
        }
        ueFree[lane] = ct + dur;
      } else if (pos === "shita") {
        for (let i = 0; i < lanes; i++) {
          if (shitaFree[i] <= ct) { lane = i; break; }
          if (shitaFree[i] < shitaFree[lane]) lane = i;
        }
        shitaFree[lane] = ct + dur;
      } else {
        for (let i = 0; i < lanes; i++) {
          if (nakaFree[i] <= ct) { lane = i; break; }
          if (nakaFree[i] < nakaFree[lane]) lane = i;
        }
        nakaFree[lane] = ct + scrollDur * 0.42;
      }

      if (t > ct + dur) continue;
      activeKeys.add(idx);
      let elLine = state.nicoDomPool.get(idx);
      if (!elLine) {
        elLine = document.createElement("div");
        elLine.className = "nico-line";
        elLine.textContent = String(c.text || "");
        elLine.style.color = c.color || "#FFFFFF";
        const szScale = c.size === "big" ? 1.28 : (c.size === "small" ? 0.76 : 1.0);
        elLine.style.fontSize = `${Math.max(11, Math.round(basePx * szScale))}px`;
        if (pos === "ue") {
          elLine.style.left = "50%";
          elLine.style.transform = "translateX(-50%)";
          elLine.style.top = `${(2 + lane * 8.2).toFixed(1)}%`;
        } else if (pos === "shita") {
          elLine.style.left = "50%";
          elLine.style.transform = "translateX(-50%)";
          elLine.style.bottom = `${(4 + lane * 8.2).toFixed(1)}%`;
        } else {
          elLine.style.left = "100%";
          elLine.style.top = `${(2 + lane * 8.2).toFixed(1)}%`;
        }
        state.nicoDomPool.set(idx, elLine);
        frag.appendChild(elLine);
      }
      if (pos !== "ue" && pos !== "shita") {
        const frac = Math.max(0, Math.min(1, (t - ct) / dur));
        elLine.style.transform = `translate3d(${(-(frac * boxW)).toFixed(1)}px, 0, 0) translateX(-${(frac * 100).toFixed(2)}%)`;
      }
      count++;
      if (count >= 60) break;
    }

    for (const [k, node] of state.nicoDomPool) {
      if (!activeKeys.has(k)) {
        node.remove();
        state.nicoDomPool.delete(k);
      }
    }
    if (count === 0) {
      if (ov.style.display !== "none") ov.style.display = "none";
      return;
    }
    if (frag.childNodes.length > 0) ov.appendChild(frag);
    if (ov.style.display !== "block") ov.style.display = "block";
  }

  async function refreshSubtitleCues() {
    if (!state.path || state.subtitleFetchInFlight) return;
    const reqPath = state.path;
    state.subtitleFetchInFlight = true;
    try {
      const res = await fetch("/api/subtitle_cues", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: reqPath }),
      });
      const d = await res.json();
      if (state.path !== reqPath) return;
      if (res.ok && d.ok && Array.isArray(d.cues)) {
        state.subtitleCues = d.cues;
        state.dialogueSpans = Array.isArray(d.dialogues) ? d.dialogues : [];
        state.lastSubRenderKey = "";
        const curT = state.displayedTime !== null ? state.displayedTime : state.t;
        updatePreviewSubtitleOverlay(getPreviewSubTime());
        syncAutoDialogue(curT);
      }
    } catch (_) {
    } finally {
      state.subtitleFetchInFlight = false;
    }
  }

  async function refreshNicoComments() {
    if (!state.path) return;
    const reqPath = state.path;
    try {
      const res = await fetch("/api/nico_comments/get", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: reqPath }),
      });
      const d = await res.json();
      if (state.path !== reqPath) return;
      if (res.ok && d.ok) {
        const list = Array.isArray(d.comments) ? d.comments.slice() : [];
        list.sort((a, b) => Number(a?.timeSec || 0) - Number(b?.timeSec || 0));
        state.nicoComments = list;
        clearNicoDomPool();
        if (el("nicoStatusText")) {
          el("nicoStatusText").textContent = d.count > 0 ? `(${d.count}件保存済)` : (d.hint ? `(${d.hint})` : "");
        }
        updatePreviewNicoOverlay();
      }
    } catch (_) {}
  }

  el("btnLoadNicoFile")?.addEventListener("click", () => {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    el("nicoFileInput")?.click();
  });
  el("nicoFileInput")?.addEventListener("change", async (ev) => {
    const file = ev.target.files && ev.target.files[0];
    if (!file || !state.path) return;
    try {
      const content = await file.text();
      const res = await fetch("/api/nico_comments/save", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: state.path, content }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "ニコニコ字幕の保存に失敗しました");
      const list = Array.isArray(d.comments) ? d.comments.slice() : [];
      list.sort((a, b) => Number(a?.timeSec || 0) - Number(b?.timeSec || 0));
      state.nicoComments = list;
      clearNicoDomPool();
      if (el("nicoStatusText")) el("nicoStatusText").textContent = `(${d.count}件保存済)`;
      state.previewNico = true;
      syncPreviewOverlayToggles();
      saveUiPrefs();
      updatePreviewNicoOverlay();
      showToast(`ニコニココメントを保存しました (${d.count}件)`);
    } catch (e) {
      showToast("ニコニココメントエラー: " + e.message);
    } finally {
      ev.target.value = "";
    }
  });
  el("btnDetectScroll")?.addEventListener("click", detectScrollScenes);
  el("btnExportStitch")?.addEventListener("click", () => exportStitch(null, { mode: "clean" }));
  el("btnExportStitchSub")?.addEventListener("click", () => exportStitch(null, { mode: "arib" }));
  el("btnCopyFrame").addEventListener("click", () => {
    const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
    runExport("btnCopyFrame", "/api/export/still", {
      instanceId: INSTANCE_ID,
      path: state.path, t: exactT, deint: state.deint, format: "png",
      enhancePreset: el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai",
      crop: state.crop,
      burnSubtitles: false,
      suppressLogos: el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true,
      burnNicoComments: false,
      copyClipboard: true, burstCount: 1,
      sceneNote: (el("stillSceneNote")?.value || "").trim(),
      dialogue: (el("stillDialogue")?.value || "").trim(),
      sceneTags: collectSceneTags(),
      embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
      includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
      skipAutoAI: state.aiAnalyzedKey === `${state.path}|${exactT.toFixed(3)}`,
    }, "クリップボードコピー");
  });
  el("btnExportGif").addEventListener("click", () => exportGif({ mode: "clean" }));
  el("btnExportGifSub")?.addEventListener("click", () => exportGif({ mode: "arib" }));
  el("btnExportGifNico")?.addEventListener("click", () => exportGif({ mode: "nico" }));
  el("btnExportGifNicoSub")?.addEventListener("click", () => exportGif({ mode: "nico_arib" }));
  el("btnExportClip").addEventListener("click", () => exportClip({ mode: "clean" }));
  el("btnExportClipSub")?.addEventListener("click", () => exportClip({ mode: "arib" }));
  el("btnExportClipNico")?.addEventListener("click", () => exportClip({ mode: "nico" }));
  el("btnExportClipNicoSub")?.addEventListener("click", () => exportClip({ mode: "nico_arib" }));

  el("btnOpenFolder").addEventListener("click", async () => {
    if (!state.lastResult) return;
    try {
      const res = await fetch("/api/open_folder", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: state.lastResult.path }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        showToast(d.error || "保存先を開けませんでした");
      }
    } catch (e) {
      showToast("エラー: " + e.message);
    }
  });
  el("btnCopyResultImg").addEventListener("click", async () => {
    if (!state.lastResult) return;
    try {
      const res = await fetch("/api/copy_file_clipboard", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: state.lastResult.path }),
      });
      const d = await res.json();
      if (res.ok && d.ok) {
        showToast(d.mode === "file" ? "ファイルをクリップボードにコピーしました" : "画像をクリップボードにコピーしました");
      } else {
        showToast(d.error || "コピーに失敗しました");
      }
    } catch (e) {
      showToast("エラー: " + e.message);
    }
  });

  el("btnCompressResultGif").addEventListener("click", async () => {
    if (!state.lastResult || !state.lastResult.path) return;
    const btn = el("btnCompressResultGif");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "圧縮中...";
    try {
      const res = await fetch("/api/compress_gif", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          path: state.lastResult.path,
          maxSizeMB: 15,
          compressLevel: "high",
          xCompatible: el("gifXCompat") ? el("gifXCompat").checked : true,
        }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "GIF圧縮に失敗しました");
      showResult(d);
      showToast(`15MB以内へ圧縮完了: ${formatBytes(d.originalSizeBytes)} → ${formatBytes(d.sizeBytes)}`);
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  async function browseAndLoad() {
    try {
      const res = await fetch("/api/browse_file", { method: "POST" });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || "ファイル選択に失敗しました");
      if (d.ok && d.path) {
        const lr = await fetch("/api/load", {
          method: "POST", headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ instanceId: INSTANCE_ID, path: d.path, mode: "studio", focusWindow: false }),
        });
        if (!lr.ok) {
          const ld = await lr.json().catch(() => ({}));
          throw new Error(ld.error || "動画の読み込みに失敗しました");
        }
      }
    } catch (e) {
      showToast("エラー: " + e.message);
    }
  }
  el("btnOpenFile").addEventListener("click", browseAndLoad);
  el("btnEmptyOpen").addEventListener("click", browseAndLoad);

  el("snapshotSelect").addEventListener("change", async () => {
    const p = el("snapshotSelect").value;
    if (!p) return;
    try {
      const res = await fetch("/api/load", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: p, mode: "studio", focusWindow: false }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d.error || "スナップショットの読み込みに失敗しました");
      }
    } catch (e) {
      showToast("エラー: " + e.message);
    }
  });

  function updateModalCustomVisibility() {
    el("cfgCustomTemplateBox").style.display = el("cfgFolderStructure").value === "custom" ? "flex" : "none";
  }

  function refreshModalPreview() {
    const kind = state.activeTab || "still";
    const dirMap = { still: el("cfgStillDir").value, gif: el("cfgGifDir").value, clip: el("cfgClipDir").value };
    refreshPathPreview({
      kind,
      outputDir: dirMap[kind],
      folderStructure: el("cfgFolderStructure").value,
      customSubdirTemplate: el("cfgCustomSubdirTemplate").value,
      customFilenameTemplate: el("cfgCustomFilenameTemplate").value,
    }, "cfgPathPreview");
  }

  document.querySelectorAll(".btn-browse-dir").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const inp = el(btn.dataset.target);
      try {
        const res = await fetch("/api/browse_folder", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ initialDir: inp.value, title: btn.dataset.title || "保存先フォルダを選択" }),
        });
        const d = await res.json();
        if (!res.ok) throw new Error(d.error || "フォルダ選択に失敗しました");
        if (d.ok && d.path) {
          inp.value = d.path;
          refreshModalPreview();
        }
      } catch (e) {
        showToast("エラー: " + e.message);
      }
    });
  });

  el("cfgFolderStructure").addEventListener("change", () => {
    updateModalCustomVisibility();
    refreshModalPreview();
  });
  ["cfgStillDir", "cfgGifDir", "cfgClipDir", "cfgCustomSubdirTemplate", "cfgCustomFilenameTemplate"].forEach((id) => {
    el(id).addEventListener("input", refreshModalPreview);
  });

  el("btnPinSession").addEventListener("click", async () => {
    if (!state.loaded || !state.path) return showToast("先に動画を読み込んでください");
    const nextPin = !state.pinned;
    try {
      const res = await fetch("/api/pin_session", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: state.path, pinned: nextPin }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "保護状態の更新に失敗しました");
      state.pinned = !!d.pinned;
      renderPinBtn();
      if (d.snapshots) renderSnapshots(d.snapshots);
      showToast(state.pinned ? "このスナップショットを保護しました" : "保護を解除しました");
    } catch (e) {
      showToast("エラー: " + e.message);
    }
  });

  // Options & Catalog Navigation + Actions
  el("navStudio")?.addEventListener("click", closeOptionsView);
  el("navCatalog")?.addEventListener("click", openCatalogView);
  el("navOptions")?.addEventListener("click", () => openOptionsView(state.activeOptSec || "paths"));
  el("btnBackToStudio")?.addEventListener("click", closeOptionsView);
  el("btnCancelSettings")?.addEventListener("click", closeOptionsView);

  // DuckDB Searchable Catalog UI Controller
  const catState = {
    mediaType: "all",
    items: [],
    total: 0,
    offset: 0,
    limit: 60,
    selectedId: "",
    selectedItem: null,
    activeTag: "",
    chipMode: "tags",
    topTags: [],
    crossProgramMotifs: [],
    debounceTimer: null,
  };

  function catTypeLabel(mt) {
    if (mt === "gif") return "GIF";
    if (mt === "video") return "動画";
    if (mt === "panorama") return "パノラマ";
    return "静止画";
  }

  function renderCatalogTagChips() {
    const chipsBox = el("catTagChips");
    if (!chipsBox) return;
    chipsBox.innerHTML = "";

    const toggleChip = (tag) => {
      const next = catState.activeTag === tag ? "" : tag;
      catState.activeTag = next;
      if (next && catState.chipMode === "motifs" && el("catProgram")) {
        el("catProgram").value = "";
      }
      chipsBox.querySelectorAll(".cat-tag-chip").forEach((c) => {
        const act = !!catState.activeTag && c.dataset.tag === catState.activeTag;
        c.classList.toggle("active", act);
        c.setAttribute("aria-pressed", act ? "true" : "false");
      });
      runCatalogSearch(false);
    };

    if (catState.chipMode === "motifs") {
      const list = Array.isArray(catState.crossProgramMotifs) ? catState.crossProgramMotifs : [];
      if (list.length === 0) {
        const empty = document.createElement("span");
        empty.className = "cat-motif-empty";
        empty.textContent = "2作品以上に共通するモチーフがまだありません";
        chipsBox.appendChild(empty);
        return;
      }
      for (const m of list) {
        const btn = document.createElement("button");
        btn.type = "button";
        btn.className = "cat-tag-chip" + (catState.activeTag === m.tag ? " active" : "");
        btn.dataset.tag = m.tag;
        btn.setAttribute("aria-pressed", catState.activeTag === m.tag ? "true" : "false");
        btn.title = Array.isArray(m.programs) && m.programs.length ? m.programs.join(" / ") : "";
        const label = document.createElement("span");
        label.textContent = `#${m.tag}`;
        const meta = document.createElement("span");
        meta.className = "cat-tag-chip-meta";
        meta.textContent = `${m.programCount}作品·${m.itemCount}`;
        btn.appendChild(label);
        btn.appendChild(meta);
        btn.addEventListener("click", () => toggleChip(m.tag));
        chipsBox.appendChild(btn);
      }
      return;
    }

    for (const tg of catState.topTags || []) {
      const btn = document.createElement("button");
      btn.type = "button";
      btn.className = "cat-tag-chip" + (catState.activeTag === tg.tag ? " active" : "");
      btn.dataset.tag = tg.tag;
      btn.setAttribute("aria-pressed", catState.activeTag === tg.tag ? "true" : "false");
      btn.textContent = `#${tg.tag} (${tg.count})`;
      btn.addEventListener("click", () => toggleChip(tg.tag));
      chipsBox.appendChild(btn);
    }
  }

  function setCatalogChipMode(mode) {
    catState.chipMode = mode === "motifs" ? "motifs" : "tags";
    const isMotifs = catState.chipMode === "motifs";
    if (el("btnCatModeTags")) {
      el("btnCatModeTags").classList.toggle("active", !isMotifs);
      el("btnCatModeTags").setAttribute("aria-pressed", !isMotifs ? "true" : "false");
    }
    if (el("btnCatModeMotifs")) {
      el("btnCatModeMotifs").classList.toggle("active", isMotifs);
      el("btnCatModeMotifs").setAttribute("aria-pressed", isMotifs ? "true" : "false");
    }
    renderCatalogTagChips();
  }

  async function loadCatalogFacets(progFilter = "") {
    try {
      const url = `/api/catalog/facets?program=${encodeURIComponent(progFilter || "")}`;
      const res = await fetch(url);
      const d = await res.json();
      if (!res.ok || !d.ok) return;

      const bt = d.byType || {};
      if (el("catCntAll")) el("catCntAll").textContent = String(d.total || 0);
      if (el("catCntStill")) el("catCntStill").textContent = String(bt.still || 0);
      if (el("catCntPano")) el("catCntPano").textContent = String(bt.panorama || 0);
      if (el("catCntGif")) el("catCntGif").textContent = String(bt.gif || 0);
      if (el("catCntVideo")) el("catCntVideo").textContent = String(bt.video || 0);

      const progSel = el("catProgram");
      if (progSel) {
        const curVal = progSel.value;
        progSel.innerHTML = '<option value="">すべての番組</option>';
        for (const row of d.programs || []) {
          const opt = document.createElement("option");
          opt.value = row.program || "";
          opt.textContent = `${row.program} (${row.cnt})`;
          if (curVal && opt.value === curVal) opt.selected = true;
          progSel.appendChild(opt);
        }
      }

      const epList = el("catEpisodeList");
      if (epList) {
        epList.innerHTML = "";
        for (const ep of d.episodes || []) {
          const opt = document.createElement("option");
          opt.value = ep;
          epList.appendChild(opt);
        }
      }

      catState.topTags = Array.isArray(d.topTags) ? d.topTags : [];
      catState.crossProgramMotifs = Array.isArray(d.crossProgramMotifs) ? d.crossProgramMotifs : [];
      if (el("catCntMotifs")) {
        el("catCntMotifs").textContent = String(catState.crossProgramMotifs.length);
      }
      renderCatalogTagChips();
    } catch (_) {}
  }

  function renderCatalogGrid() {
    const grid = el("catGrid");
    if (!grid) return;
    grid.innerHTML = "";
    if (!catState.items.length) {
      grid.innerHTML = '<div class="catalog-empty">該当するキャプチャがありません。<br>検索条件をゆるめるか「フォルダ再スキャン」を実行してください。</div>';
      if (el("catLoadMoreRow")) el("catLoadMoreRow").style.display = "none";
      return;
    }

    for (const it of catState.items) {
      const card = document.createElement("div");
      card.className = "cat-card" + (catState.selectedId === it.id ? " selected" : "");
      card.dataset.catId = it.id;

      const tBox = document.createElement("div");
      tBox.className = "cat-thumb-box";
      const img = document.createElement("img");
      img.loading = "lazy";
      img.decoding = "async";
      img.src = it.thumbUrl || `/api/catalog/thumb?id=${encodeURIComponent(it.id)}`;
      img.alt = it.fileName || "";
      const badge = document.createElement("span");
      badge.className = `cat-type-badge ${it.mediaType || "still"}`;
      badge.textContent = catTypeLabel(it.mediaType);
      tBox.appendChild(img);
      tBox.appendChild(badge);
      if (it.aiEnriched) {
        const aiB = document.createElement("span");
        aiB.className = "cat-ai-badge";
        aiB.textContent = "AI";
        tBox.appendChild(aiB);
      }

      const info = document.createElement("div");
      info.className = "cat-card-info";
      const title = document.createElement("div");
      title.className = "cat-card-title";
      const progTitle = [it.program || it.fileName, it.episode].filter(Boolean).join(" ");
      title.textContent = progTitle || it.fileName;
      title.title = progTitle || it.fileName;

      const sub = document.createElement("div");
      sub.className = "cat-card-sub";
      const dim = it.width && it.height ? `${it.width}×${it.height}` : "";
      sub.textContent = `${it.capturedAt || it.captureDate || ""} ${dim}`.trim();

      const snip = document.createElement("div");
      snip.className = "cat-card-snippet";
      snip.textContent = it.dialogue
        ? `「${it.dialogue}」`
        : (it.sceneNote || it.sceneCut || it.tags || it.fileName);
      snip.title = snip.textContent;

      info.appendChild(title);
      info.appendChild(sub);
      info.appendChild(snip);

      card.appendChild(tBox);
      card.appendChild(info);
      card.addEventListener("click", () => openCatalogDetail(it));
      grid.appendChild(card);
    }

    if (el("catLoadMoreRow")) {
      el("catLoadMoreRow").style.display = catState.items.length < catState.total ? "flex" : "none";
    }
  }

  function openCatalogDetail(it) {
    if (!it) return;
    catState.selectedId = it.id;
    catState.selectedItem = it;
    document.querySelectorAll(".cat-card").forEach((c) => {
      c.classList.toggle("selected", c.dataset.catId === it.id);
    });
    const pane = el("catDetailPane");
    if (!pane) return;
    pane.style.display = "flex";
    if (el("catDetailTitle")) el("catDetailTitle").textContent = it.fileName || "詳細情報";

    const box = el("catDetailMedia");
    if (box) {
      box.innerHTML = "";
      const fUrl = `${it.fileUrl || "/api/catalog/file?id=" + encodeURIComponent(it.id)}&t=${Date.now()}`;
      if (it.mediaType === "video") {
        const vid = document.createElement("video");
        vid.src = fUrl;
        vid.controls = true;
        vid.autoplay = true;
        vid.loop = true;
        box.appendChild(vid);
      } else {
        const img = document.createElement("img");
        img.src = fUrl;
        img.alt = it.fileName || "";
        box.appendChild(img);
      }
    }

    if (el("catDetailMeta")) {
      const sz = formatBytes(it.fileSize || 0);
      const dur = it.durationSec > 0 ? ` / ${Number(it.durationSec).toFixed(2)}s` : "";
      el("catDetailMeta").textContent = `${it.capturedAt || ""} | ${it.width || 0}×${it.height || 0}${dur} | ${sz}`;
    }
    fillCatalogEditFields(it, true);

    const openStBtn = el("btnCatOpenInStudio");
    if (openStBtn) {
      const canOpenStudio = !!(it.sourcePath || it.mediaType === "video");
      openStBtn.style.display = canOpenStudio ? "inline-block" : "none";
    }
  }

  // force=false skips fields the user is currently editing (live AI backfill updates)
  function fillCatalogEditFields(it, force) {
    const map = {
      catEditProgram: it.program,
      catEditEpisode: it.episode,
      catEditChannel: it.channel,
      catEditDialogue: it.dialogue,
      catEditSceneCut: it.sceneCut,
      catEditTags: it.tags,
      catEditSceneNote: it.sceneNote,
      catEditOcrText: it.ocrText,
    };
    for (const [id, val] of Object.entries(map)) {
      const f = el(id);
      if (!f) continue;
      if (!force && document.activeElement === f) continue;
      f.value = val || "";
    }
  }

  let catAiRenderTimer = null;
  function applyCatalogAiEnriched(item) {
    if (!item || !item.id) return;
    const idx = catState.items.findIndex((x) => x.id === item.id);
    if (idx < 0) return;
    catState.items[idx] = item;
    if (catState.selectedId === item.id) {
      catState.selectedItem = item;
      fillCatalogEditFields(item, false);
    }
    if (catAiRenderTimer) return;
    catAiRenderTimer = setTimeout(() => {
      catAiRenderTimer = null;
      if (state.activeView === "catalog") renderCatalogGrid();
    }, 1500);
  }

  async function runCatalogSearch(append = false) {
    if (!append) catState.offset = 0;
    const params = new URLSearchParams({
      q: (el("catQuery")?.value || "").trim(),
      mediaType: catState.mediaType || "all",
      program: el("catProgram")?.value || "",
      episode: (el("catEpisode")?.value || "").trim(),
      dateFrom: el("catDateFrom")?.value || "",
      dateTo: el("catDateTo")?.value || "",
      dialogue: (el("catDialogue")?.value || "").trim(),
      scene: (el("catScene")?.value || "").trim(),
      tag: catState.activeTag || "",
      sort: el("catSort")?.value || "newest",
      limit: String(catState.limit),
      offset: String(catState.offset),
    });
    try {
      const res = await fetch(`/api/catalog/search?${params.toString()}`);
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "検索エラー");
      const batch = Array.isArray(d.items) ? d.items : [];
      catState.total = Number(d.total || 0);
      catState.items = append ? catState.items.concat(batch) : batch;
      catState.offset = catState.items.length;
      if (el("catStatusBadge")) {
        el("catStatusBadge").textContent = `${catState.total}件中 ${catState.items.length}件表示 (${d.elapsedMs ?? 0}ms)`;
      }
      renderCatalogGrid();
    } catch (e) {
      if (el("catStatusBadge")) el("catStatusBadge").textContent = "検索エラー: " + e.message;
    }
  }

  function scheduleCatalogSearch() {
    clearTimeout(catState.debounceTimer);
    catState.debounceTimer = setTimeout(() => runCatalogSearch(false), 200);
  }

  async function triggerCatalogScan(btnEl) {
    const orig = btnEl ? btnEl.textContent : "";
    if (btnEl) {
      btnEl.disabled = true;
      btnEl.textContent = "スキャン中...";
    }
    try {
      const res = await fetch("/api/catalog/scan", { method: "POST" });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "スキャン開始に失敗しました");
      showToast("保存フォルダの再スキャンを開始しました");
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      if (btnEl) {
        setTimeout(() => {
          btnEl.disabled = false;
          btnEl.textContent = orig;
        }, 1200);
      }
    }
  }

  document.querySelectorAll("#catTypePills .cat-pill").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll("#catTypePills .cat-pill").forEach((b) => {
        const active = b === btn;
        b.classList.toggle("active", active);
        b.setAttribute("aria-pressed", active ? "true" : "false");
      });
      catState.mediaType = btn.dataset.catType || "all";
      runCatalogSearch(false);
    });
  });
  ["catQuery", "catEpisode", "catDialogue", "catScene"].forEach((id) => {
    el(id)?.addEventListener("input", scheduleCatalogSearch);
    el(id)?.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        clearTimeout(catState.debounceTimer);
        runCatalogSearch(false);
      }
    });
  });
  el("catProgram")?.addEventListener("change", () => {
    loadCatalogFacets(el("catProgram").value);
    runCatalogSearch(false);
  });
  ["catDateFrom", "catDateTo", "catSort"].forEach((id) => {
    el(id)?.addEventListener("change", () => runCatalogSearch(false));
  });
  document.querySelectorAll("[data-cat-days]").forEach((btn) => {
    btn.addEventListener("click", () => {
      const dStr = btn.dataset.catDays;
      if (dStr === "all") {
        if (el("catDateFrom")) el("catDateFrom").value = "";
        if (el("catDateTo")) el("catDateTo").value = "";
      } else {
        const days = parseInt(dStr || "0", 10);
        const now = new Date();
        const from = new Date(now.getTime() - days * 86400000);
        const fmt = (dt) => `${dt.getFullYear()}-${String(dt.getMonth() + 1).padStart(2, "0")}-${String(dt.getDate()).padStart(2, "0")}`;
        if (el("catDateFrom")) el("catDateFrom").value = fmt(from);
        if (el("catDateTo")) el("catDateTo").value = fmt(now);
      }
      runCatalogSearch(false);
    });
  });
  el("btnCatModeTags")?.addEventListener("click", () => setCatalogChipMode("tags"));
  el("btnCatModeMotifs")?.addEventListener("click", () => setCatalogChipMode("motifs"));
  el("btnCatSearch")?.addEventListener("click", () => runCatalogSearch(false));
  el("btnCatLoadMore")?.addEventListener("click", () => runCatalogSearch(true));
  el("btnCatReset")?.addEventListener("click", () => {
    ["catQuery", "catEpisode", "catDateFrom", "catDateTo", "catDialogue", "catScene"].forEach((id) => {
      if (el(id)) el(id).value = "";
    });
    if (el("catProgram")) el("catProgram").value = "";
    if (el("catSort")) el("catSort").value = "newest";
    catState.mediaType = "all";
    catState.activeTag = "";
    document.querySelectorAll("#catTypePills .cat-pill").forEach((b) => b.classList.toggle("active", b.dataset.catType === "all"));
    loadCatalogFacets("");
    runCatalogSearch(false);
  });
  el("btnCatScan")?.addEventListener("click", () => triggerCatalogScan(el("btnCatScan")));
  el("btnOptRescanCatalog")?.addEventListener("click", () => triggerCatalogScan(el("btnOptRescanCatalog")));
  el("btnCatCloseDetail")?.addEventListener("click", () => {
    catState.selectedId = "";
    catState.selectedItem = null;
    if (el("catDetailPane")) el("catDetailPane").style.display = "none";
    document.querySelectorAll(".cat-card").forEach((c) => c.classList.remove("selected"));
  });
  el("btnCatSaveEdit")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const btn = el("btnCatSaveEdit");
    btn.disabled = true;
    try {
      const res = await fetch("/api/catalog/update", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: catState.selectedItem.id,
          program: el("catEditProgram")?.value || "",
          episode: el("catEditEpisode")?.value || "",
          channel: el("catEditChannel")?.value || "",
          dialogue: el("catEditDialogue")?.value || "",
          sceneCut: el("catEditSceneCut")?.value || "",
          tags: el("catEditTags")?.value || "",
          sceneNote: el("catEditSceneNote")?.value || "",
          ocrText: el("catEditOcrText")?.value || "",
        }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "更新に失敗しました");
      const idx = catState.items.findIndex((x) => x.id === d.item.id);
      if (idx >= 0) catState.items[idx] = d.item;
      renderCatalogGrid();
      openCatalogDetail(d.item);
      loadCatalogFacets(el("catProgram")?.value || "");
      showToast("メタデータを更新しました");
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      btn.disabled = false;
    }
  });
  el("btnCatAiAnalyzeItem")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const btn = el("btnCatAiAnalyzeItem");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "AI分析中...";
    try {
      const res = await fetch("/api/catalog/ai_analyze", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: catState.selectedItem.id }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "AI分析に失敗しました");
      const idx = catState.items.findIndex((x) => x.id === d.item.id);
      if (idx >= 0) catState.items[idx] = d.item;
      renderCatalogGrid();
      openCatalogDetail(d.item);
      loadCatalogFacets(el("catProgram")?.value || "");
      showToast(`AI分析補完完了 (${d.ai?.elapsedSec || "?"}s)`);
    } catch (e) {
      showToast("AIエラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });
  el("btnCatLearnChar")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const curTags = String(el("catEditTags")?.value || "").split(/[,、\s]+/).map((s) => s.trim()).filter(Boolean);
    const defaultName = curTags.length > 0 ? curTags[0] : "";
    const charName = window.prompt("この画像から学習させるキャラクター・人物名を入力してください（例: キャラA）:", defaultName);
    if (!charName || !charName.trim()) return;
    const btn = el("btnCatLearnChar");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "学習中...";
    try {
      const res = await fetch("/api/ai/learn_character", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: catState.selectedItem.id, name: charName.trim() }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "キャラ学習に失敗しました");
      if (d.item) {
        const idx = catState.items.findIndex((x) => x.id === d.item.id);
        if (idx >= 0) catState.items[idx] = d.item;
        renderCatalogGrid();
        openCatalogDetail(d.item);
      }
      showToast(`「${charName.trim()}」を参照ギャラリーへ学習しました`);
    } catch (e) {
      showToast("キャラ学習エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });
  el("btnCatSakugaAnalyze")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const btn = el("btnCatSakugaAnalyze");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "作画分析中...";
    try {
      const res = await fetch("/api/ai/analyze_sakuga", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id: catState.selectedItem.id }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "作画分析に失敗しました");
      const sk = d.sakuga || {};
      if (d.item) {
        const idx = catState.items.findIndex((x) => x.id === d.item.id);
        if (idx >= 0) catState.items[idx] = d.item;
        renderCatalogGrid();
        openCatalogDetail(d.item);
      }
      const anims = Array.isArray(sk.animators) && sk.animators.length > 0
        ? sk.animators.map((a) => `${a.name}(${Math.round((a.confidence || 0) * 100)}%)`).join(", ")
        : "候補なし";
      showToast(`作画分析完了: ${anims}${sk.styleSummary ? " — " + sk.styleSummary.slice(0, 36) : ""}`);
    } catch (e) {
      showToast("作画分析エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });
  el("btnCatOpenFolder")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    await fetch("/api/open_folder", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: catState.selectedItem.filePath }),
    });
  });
  el("btnCatCopyFile")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const res = await fetch("/api/copy_file_clipboard", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: catState.selectedItem.filePath }),
    });
    const d = await res.json().catch(() => ({}));
    if (res.ok && d.ok) showToast("クリップボードにコピーしました");
    else showToast("コピーに失敗しました");
  });
  el("btnCatOpenInStudio")?.addEventListener("click", async () => {
    const it = catState.selectedItem;
    if (!it) return;
    const targetPath = it.sourcePath || it.filePath;
    const payload = { instanceId: INSTANCE_ID, path: targetPath, mode: "studio", focusWindow: false };
    if (it.sourcePath && Number.isFinite(it.sourceTimeSec)) {
      payload.trimInOffset = Math.max(0, Number(it.sourceTimeSec) - 2.0);
      payload.trimOutOffset = Number(it.sourceTimeSec) + 3.0;
    }
    const res = await fetch("/api/load", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(payload),
    });
    const d = await res.json().catch(() => ({}));
    if (!res.ok || !d.ok) {
      showToast("元動画が見つかりません: " + (d.error || targetPath));
      return;
    }
    closeOptionsView();
  });
  el("btnCatRemoveEntry")?.addEventListener("click", async () => {
    if (!catState.selectedItem) return;
    const id = catState.selectedItem.id;
    const res = await fetch("/api/catalog/delete", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ id }),
    });
    const d = await res.json().catch(() => ({}));
    if (res.ok && d.ok) {
      catState.items = catState.items.filter((x) => x.id !== id);
      catState.total = Math.max(0, catState.total - 1);
      catState.selectedId = "";
      catState.selectedItem = null;
      if (el("catDetailPane")) el("catDetailPane").style.display = "none";
      renderCatalogGrid();
      loadCatalogFacets(el("catProgram")?.value || "");
      showToast("検索DBから除外しました（ファイル本体は残っています）");
    }
  });

  document.querySelectorAll(".opt-nav-btn").forEach((btn) => {
    btn.addEventListener("click", () => selectOptionsSection(btn.dataset.optSec || "paths"));
  });

  document.querySelectorAll("[data-open-options]").forEach((btn) => {
    btn.addEventListener("click", () => openOptionsView(btn.dataset.openOptions || "paths"));
  });

  document.querySelectorAll(".btn-open-cfg-dir").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const inp = el(btn.dataset.target);
      const target = (inp?.value || "").trim();
      if (!target) return;
      try {
        const res = await fetch("/api/open_dir", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ path: target }),
        });
        if (!res.ok) {
          const d = await res.json().catch(() => ({}));
          showToast(d.error || "フォルダを開けませんでした");
        }
      } catch (e) {
        showToast("エラー: " + e.message);
      }
    });
  });

  el("btnNormalizeFolders").addEventListener("click", async () => {
    const btn = el("btnNormalizeFolders");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "統合中...";
    try {
      const res = await fetch("/api/normalize_folders", { method: "POST" });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "統合に失敗しました");
      showToast(`フォルダ整理完了: 名前変更 ${d.renamedCount}件 / 統合 ${d.mergedCount}件 (移動 ${d.movedFiles}ファイル)`);
      refreshPathPreview();
      refreshModalPreview();
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });
  el("btnSaveSettings").addEventListener("click", async () => {
    const saveBtn = el("btnSaveSettings");
    const origLabel = saveBtn.textContent;
    saveBtn.disabled = true;
    saveBtn.textContent = "保存中...";
    setOptionsError("");
    try {
      const capPreset = el("cfgCapturePreset").value;
      const ok = await saveSettingsPatch({
        stillOutputDir: el("cfgStillDir").value,
        gifOutputDir: el("cfgGifDir").value,
        clipOutputDir: el("cfgClipDir").value,
        tempDir: el("cfgTempDir").value,
        subtitlesDir: (el("cfgSubtitlesDir")?.value || "").trim(),
        nicoCommentsDir: (el("cfgNicoCommentsDir")?.value || "").trim(),
        nicoJKLogDir: (el("cfgNicoJKLogDir")?.value || "").trim(),
        autoFetchNicoComments: el("cfgAutoFetchNicoComments") ? el("cfgAutoFetchNicoComments").checked : true,
        stillCopyClipboard: false,
        folderStructure: el("cfgFolderStructure").value,
        customSubdirTemplate: el("cfgCustomSubdirTemplate").value,
        customFilenameTemplate: el("cfgCustomFilenameTemplate").value,
        capturePreset: capPreset,
        stillFormat: el("stillFormat")?.value || "png",
        stillDeint: el("deintSelect")?.value || "bwdif",
        instantCaptureMode: getInstantCaptureMode(),
        captureDelayMs: Number(el("cfgCaptureDelayMs")?.value || 300),
        quickClipSeconds: Number(el("cfgQuickClipSec")?.value || 30),
        autoCapturePreset: el("cfgAutoPreset").value,
        autoCaptureIntervalMs: Math.round(Math.max(0.5, Number(el("cfgAutoIntervalSec").value) || 2.0) * 1000),
        autoCaptureMode: el("cfgAutoMode").value,
        autoCaptureSkipDuplicate: el("cfgAutoSkipDup").checked,
        autoCaptureSkipBlack: el("cfgAutoSkipBlack") ? el("cfgAutoSkipBlack").checked : true,
        autoCaptureDuplicateThreshold: Number(el("cfgAutoDupThresh")?.value ?? 3.5),
        autoCaptureSceneThreshold: Number(el("cfgAutoSceneThresh")?.value ?? 12),
        embedSearchMetadata: el("cfgEmbedSearchMetadata").checked,
        includeSceneInFilename: el("cfgIncludeSceneInFilename").checked,
        maxRewindMinutes: Number(el("cfgMaxRewindMin")?.value || 30),
        defaultDumpSeconds: Number(el("cfgDefaultDumpSec")?.value || 300),
        ringBufferMB: Number(el("cfgRingBufferMB")?.value || 6144),
        autoLocalAIMetadata: el("cfgAutoLocalAIMetadata") ? el("cfgAutoLocalAIMetadata").checked : true,
        enableWebCharacterSearch: el("cfgEnableWebCharacterSearch") ? el("cfgEnableWebCharacterSearch").checked : true,
        suppressLogos: el("cfgSuppressLogos") ? el("cfgSuppressLogos").checked : true,
        upscale4K: el("cfgUpscale4K") ? el("cfgUpscale4K").checked : false,
        upscaleScale: el("cfgUpscaleScale")?.value || "4k",
        upscaleMethod: el("cfgUpscaleMethod")?.value || "lanczos",
        autoCaptureUpscale: el("cfgAutoCaptureUpscale") ? el("cfgAutoCaptureUpscale").checked : false,
        stitchUpscale: el("cfgStitchUpscale") ? el("cfgStitchUpscale").checked : false,
        subtitleFontName: el("cfgSubtitleFontName")?.value || "Yu Gothic UI",
        subtitleFontSize: Number(el("cfgSubtitleFontSize")?.value || 64),
        subtitleFontColor: el("cfgSubtitleFontColor")?.value || "#ffffff",
        subtitleBgOpacity: Number(el("cfgSubtitleBgOpacity")?.value ?? 68) / 100,
        localAIMode: el("cfgLocalAIMode")?.value || "llama_server",
        localAIEndpoint: (el("cfgLocalAIEndpoint")?.value || "").trim(),
        localAIModel: (el("cfgLocalAIModel")?.value || "Qwen3VL-4B-Instruct-Q4_K_M.gguf").trim(),
        localAIIdleSec: Number(el("cfgLocalAIIdleSec")?.value || 180),
        catalogDbPath: (el("cfgCatalogDbPath")?.value || "").trim(),
      }, true);
      if (ok) {
        saveUiPrefs();
        updateOptionSummaries();
        showToast("設定を保存しました");
        closeOptionsView();
      }
    } finally {
      saveBtn.disabled = false;
      saveBtn.textContent = origLabel;
    }
  });

  // Keyboard shortcuts
  window.addEventListener("keydown", (evt) => {
    if (state.activeView === "options" || state.activeView === "catalog") {
      if (evt.key === "Escape") {
        evt.preventDefault();
        closeOptionsView();
      }
      return;
    }
    if (evt.target && evt.target.matches && evt.target.matches("input, select, textarea")) return;
    const k = evt.key.toLowerCase();
    const mult = evt.shiftKey ? 10 : 1;
    if (evt.code === "Space") { evt.preventDefault(); togglePlay(); }
    else if (evt.key === "ArrowLeft") {
      evt.preventDefault();
      if (evt.altKey) nudgeActiveSegment("move", -mult);
      else seekTo(state.t - mult / effFps(), { pausePlayback: true, mode: "step" });
    }
    else if (evt.key === "ArrowRight") {
      evt.preventDefault();
      if (evt.altKey) nudgeActiveSegment("move", mult);
      else seekTo(state.t + mult / effFps(), { pausePlayback: true, mode: "step" });
    }
    else if (evt.key === "PageUp") {
      evt.preventDefault();
      const stepSec = evt.shiftKey ? -10.0 : -1.0;
      seekTo(state.t + stepSec, { pausePlayback: true, mode: evt.shiftKey ? "scrub" : "jump", stepSec });
    }
    else if (evt.key === "PageDown") {
      evt.preventDefault();
      const stepSec = evt.shiftKey ? 10.0 : 1.0;
      seekTo(state.t + stepSec, { pausePlayback: true, mode: evt.shiftKey ? "scrub" : "jump", stepSec });
    }
    else if (k === "a") { evt.preventDefault(); nudgeActiveSegment("start", -mult); }
    else if (k === "d") { evt.preventDefault(); nudgeActiveSegment("start", mult); }
    else if (k === "j") { evt.preventDefault(); nudgeActiveSegment("end", -mult); }
    else if (k === "l") { evt.preventDefault(); nudgeActiveSegment("end", mult); }
    else if (k === "i") { el("btnSetIn").click(); }
    else if (k === "o") { el("btnSetOut").click(); }
    else if (evt.key === "Tab" && state.segments.length > 1) {
      evt.preventDefault();
      state.activeSegIdx = (state.activeSegIdx + 1) % state.segments.length;
      updateRangeUI();
      seekTo(state.segments[state.activeSegIdx].start);
    }
    else if ((evt.key === "Delete" || evt.key === "Backspace") && state.segments.length > 1) {
      evt.preventDefault();
      removeSegment(state.activeSegIdx);
    }
    else if (k === "m" && !evt.ctrlKey) { el("btnAudioMute").click(); }
    else if ((k === "s" || k === "v" || evt.code === "KeyS" || evt.code === "KeyV") && !evt.ctrlKey && !evt.altKey && !evt.metaKey) { evt.preventDefault(); exportStill(1, { mode: "clean" }); }
    else if ((k === "c" || evt.code === "KeyC") && evt.ctrlKey) { evt.preventDefault(); el("btnCopyFrame").click(); }
    else if (k === "g") { exportGif(); }
    else if (k === "e") { exportClip(); }
  });

  // Init & SSE live updates with auto-reconnect
  let sse = null;
  function connectSSE() {
    if (sse) { try { sse.close(); } catch (_) {} }
    sse = new EventSource(`/api/events?instance=${INSTANCE_ID}`);
    sse.onopen = () => updateStatusBadge(null, true);
    sse.onmessage = (evt) => {
      try {
        const msg = JSON.parse(evt.data);
        if (msg.instanceId && msg.instanceId !== INSTANCE_ID) return;
        if (msg.type === "loaded" && msg.state) {
          applyLoadedState(msg.state, msg.snapshots);
          showToast("新しいTSスナップショットを読み込みました");
        } else if (msg.type === "audio_ready" && msg.path === state.path) {
          applyAudioReadyData(msg);
        } else if (msg.type === "nico_comments_ready" && msg.path === state.path) {
          refreshNicoComments();
          showToast(`ニコニココメントを自動保存しました (${msg.count || 0}件)`);
        } else if (msg.type === "subtitles_ready" && msg.path === state.path) {
          refreshSubtitleCues();
          showToast(`ARIB字幕を自動保存しました (${msg.count || 0}件)`);
        } else if (msg.type === "toast") {
          if (msg.result && (!state.loaded || (msg.source !== "instant" && msg.source !== "auto"))) {
            showResult(msg.result);
          }
          showToast(msg.message);
        } else if (msg.type === "auto_status") {
          updateStatusBadge(msg.autoStatus, true);
          if (msg.result && !state.loaded) showResult(msg.result);
        } else if (msg.type === "still_enhanced") {
          if (state.lastResult && state.lastResult.path === msg.path) {
            if (msg.sizeBytes) state.lastResult.sizeBytes = msg.sizeBytes;
            const rs = el("resultStats");
            if (rs) {
              let txt = rs.textContent || "";
              if (txt.includes("AI超解像処理中...")) {
                txt = txt.replace("AI超解像処理中...", "AI超解像済");
              } else if (!txt.includes("AI超解像済")) {
                txt += " · AI超解像済";
              }
              if (msg.sizeBytes) {
                txt = txt.replace(/^[^/]+\//, `${formatBytes(msg.sizeBytes)} /`);
              }
              rs.textContent = txt;
            }
            const prevImg = el("resultMedia")?.querySelector("img");
            if (prevImg && msg.previewUrl) {
              prevImg.src = `${msg.previewUrl}&_enh=${Date.now()}`;
            }
            if (!msg.inProgress && msg.filename) {
              state.lastResult.diskFilename = msg.filename;
              state.lastResult.inProgress = false;
              const rp = el("resultPath");
              if (rp) rp.textContent = msg.filename;
            }
          }
          showToast(`AI超解像完了 (${msg.elapsedSec || "?"}s): ${msg.filename}`);
        } else if (msg.type === "file_finalized") {
          if (state.lastResult && state.lastResult.path === msg.path) {
            if (msg.sizeBytes) state.lastResult.sizeBytes = msg.sizeBytes;
            if (msg.filename) {
              state.lastResult.diskFilename = msg.filename;
              state.lastResult.inProgress = false;
              const rp = el("resultPath");
              if (rp) rp.textContent = msg.filename;
            }
            const prevImg = el("resultMedia")?.querySelector("img");
            if (prevImg && msg.previewUrl) {
              prevImg.src = `${msg.previewUrl}&_fin=${Date.now()}`;
            }
          }
        } else if (msg.type === "ai_metadata_ready") {
          const charLabel = Array.isArray(msg.characters) && msg.characters.length > 0 ? ` [${msg.characters.join("・")}]` : "";
          showToast(`AIメタデータ追記完了${charLabel}: ${msg.filename}${msg.caption ? " — " + String(msg.caption).slice(0, 36) : ""}`);
          if (state.lastResult && state.lastResult.path === msg.path) {
            if (msg.filename) {
              state.lastResult.diskFilename = msg.filename;
              state.lastResult.inProgress = false;
              const rp = el("resultPath");
              if (rp) rp.textContent = msg.filename;
            }
            if (el("resultStats") && !el("resultStats").textContent.includes("AIタグ済")) {
              el("resultStats").textContent += charLabel ? ` · AIタグ済${charLabel}` : " · AIタグ済";
            }
          }
          if (state.activeView === "catalog") {
            loadCatalogFacets(el("catProgram")?.value || "");
            runCatalogSearch(false);
          }
          if (catState.selectedItem && msg.id && catState.selectedItem.id === msg.id) {
            if (Array.isArray(msg.tags) && msg.tags.length > 0 && el("catEditTags")) {
              el("catEditTags").value = msg.tags.join(", ");
            }
            if (msg.caption && el("catEditSceneNote")) {
              el("catEditSceneNote").value = msg.caption;
            }
            if (msg.ocr && el("catEditOcrText")) {
              el("catEditOcrText").value = msg.ocr;
            }
          }
        } else if (msg.type === "catalog_ai_enriched") {
          applyCatalogAiEnriched(msg.item);
        } else if (msg.type === "catalog_scan_done") {
          if (msg.error) {
            showToast("カタログスキャンエラー: " + msg.error);
          } else {
            showToast(`スキャン完了: ${msg.count}件 (${msg.elapsedSec}s)`);
          }
          if (state.activeView === "catalog") {
            loadCatalogFacets(el("catProgram")?.value || "");
            runCatalogSearch(false);
          } else if (state.activeView === "options") {
            refreshCatalogOptStatus();
          }
        } else if (msg.type === "catalog_updated") {
          if (state.activeView === "catalog") {
            runCatalogSearch(false);
          }
        }
      } catch (_) {}
    };
    sse.onerror = () => {
      updateStatusBadge(null, false);
      try { sse.close(); } catch (_) {}
      setTimeout(connectSSE, 2000);
    };
  }

  async function init() {
    loadUiPrefs();
    syncPreviewOverlayToggles();
    updateClipOverlayAvailability();
    try {
      const res = await fetch(`/api/state?instance=${INSTANCE_ID}`);
      const data = await res.json();
      if (data.instanceId) {
        document.title = `TVT Clip Studio [#${data.instanceId}]`;
        const bt = document.querySelector(".brand-title");
        if (bt && data.instanceId > 1) bt.textContent = `TVT Clip Studio #${data.instanceId}`;
      }
      renderSnapshots(data.snapshots);
      if (data.settings) {
        state.settings = data.settings;
        syncSaveCardFromSettings();
      } else {
        syncInstantCaptureLabels();
        updateOptionSummaries();
      }
      syncAudioControls();
      updateStatusBadge(data.autoStatus, true);
      if (data.state && data.state.loaded) {
        applyLoadedState(data.state, data.snapshots);
        refreshSubtitleCues();
      }
      else await refreshPathPreview();
      if (location.hash === "#options") {
        openOptionsView("paths");
      } else if (location.hash === "#catalog") {
        openCatalogView();
      }
    } catch (_) {
      updateStatusBadge(null, false);
      updateOptionSummaries();
    }
    connectSSE();
  }
  window.addEventListener("beforeunload", () => stopPlayback({ skipFrameRefresh: true, keepCurrentTime: true }));
  window.addEventListener("resize", () => {
    if (state.loaded) {
      syncPreviewNicoBounds(true);
      state.lastSubRenderKey = "";
      if (state.previewSub) updatePreviewSubtitleOverlay(getPreviewSubTime());
      if (state.previewNico) updatePreviewNicoOverlay(getPreviewNicoTime());
    }
  });
  init();
})();
