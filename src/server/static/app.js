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
    lastResult: null,
    frameInFlight: false,
    pendingTime: null,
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
    audioPollTimer: null,
    selectedSceneTags: new Set(),
    scrollCandidates: [],
    timelineZoom: "all",
    zoomAnchorT: 0,
    aiAnalyzedKey: "",
    activeView: "studio",
    activeOptSec: "paths",
  };

  const UI_PREFS_KEY = "tvt_ui_prefs_v1";
  const UI_PREF_IDS = [
    ["deintSelect", "value", "deint"],
    ["stillFormat", "value", "stillFormat"],
    ["stillBurnSub", "checked", "stillBurnSub"],
    ["stitchSampleFps", "value", "stitchSampleFps"],
    ["stitchSuppressLogos", "checked", "stitchSuppressLogos"],
    ["stitchAutoCrop", "checked", "stitchAutoCrop"],
    ["gifEncoder", "value", "gifEncoder"],
    ["gifFps", "value", "gifFps"],
    ["gifWidth", "value", "gifWidth"],
    ["gifQuality", "value", "gifQuality"],
    ["gifSpeed", "value", "gifSpeed"],
    ["gifBoomerang", "checked", "gifBoomerang"],
    ["gifMaxSizeMB", "value", "gifMaxSizeMB"],
    ["gifCompressLevel", "value", "gifCompressLevel"],
    ["gifBurnSub", "checked", "gifBurnSub"],
    ["gifXCompat", "checked", "gifXCompat"],
    ["clipPreset", "value", "clipPreset"],
    ["clipCq", "value", "clipCq"],
    ["clipBurnSub", "checked", "clipBurnSub"],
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
    } catch (_) {}
  }

  function saveUiPrefs() {
    try {
      const out = {};
      for (const [id, prop, key] of UI_PREF_IDS) {
        const node = el(id);
        if (!node) continue;
        out[key] = prop === "checked" ? !!node.checked : node.value;
      }
      localStorage.setItem(UI_PREFS_KEY, JSON.stringify(out));
    } catch (_) {}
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
    const stillEl = el("stillSummaryText");
    if (stillEl) {
      const pKey = el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai";
      const fKey = el("stillFormat")?.value || "png";
      const metaOn = el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true;
      const aiOn = metaOn && (el("cfgAutoLocalAIMetadata") ? el("cfgAutoLocalAIMetadata").checked : true);
      const subOn = !!el("stillBurnSub")?.checked;
      stillEl.textContent = `${presetMap[pKey] || pKey} / ${stillFmtMap[fKey] || fKey}${metaOn ? " / メタ埋込ON" : ""}${aiOn ? " / AI自動" : ""}${subOn ? " / 字幕ON" : ""}`;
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
      gifEl.textContent = `${enc} / ${fps}fps / ${w}px / ${spd}x${lim > 0 ? ` / ≤${lim}MB` : ""}${bnc ? " / 往復" : ""}${xOn ? " / 標準GIF89a" : ""}`;
    }
    const clipEl = el("clipSummaryText");
    if (clipEl) {
      const pr = el("clipPreset")?.value || "nvenc_h264_60";
      const cq = el("clipCq")?.value || "17";
      const sub = !!el("clipBurnSub")?.checked;
      clipEl.textContent = pr === "lossless_ts" ? "無再エンコード TS" : `品質 CQ ${cq} / 字幕${sub ? "ON" : "OFF"}`;
    }
    const stitchEl = el("stitchSummaryText");
    if (stitchEl) {
      const sfps = el("stitchSampleFps")?.value || "12";
      const logoOn = el("stitchSuppressLogos") ? el("stitchSuppressLogos").checked : true;
      const cropOn = el("stitchAutoCrop") ? el("stitchAutoCrop").checked : true;
      const fKey = el("stillFormat")?.value || "png";
      stitchEl.textContent = `${sfps}fps解析 / ロゴ軽減${logoOn ? "ON" : "OFF"} / 自動トリム${cropOn ? "ON" : "OFF"} / ${stillFmtMap[fKey] || fKey}`;
    }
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
    if (state.deint === "bwdif60") return base * 2;
    if (state.deint === "ivtc24") return base * 0.8;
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
    btn.textContent = state.pinned ? "📌 保護中" : "📌 保護";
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
    el("timelinePlayhead").style.left = `${ratio * 100}%`;
    const showT = state.displayedTime !== null ? state.displayedTime : state.t;
    el("hudTime").textContent = `${fmtTime(showT)} / ${fmtTime(dur)}`;
  }

  function drawCanvas() {
    const canvas = el("previewCanvas");
    const ctx = canvas.getContext("2d");
    if (!state.lastImage) {
      ctx.fillStyle = "#000";
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      return;
    }
    if (canvas.width !== state.lastImage.naturalWidth || canvas.height !== state.lastImage.naturalHeight) {
      canvas.width = state.lastImage.naturalWidth;
      canvas.height = state.lastImage.naturalHeight;
    }
    ctx.drawImage(state.lastImage, 0, 0);

    if (state.crop && state.crop.w > 8 && state.crop.h > 8) {
      ctx.save();
      ctx.fillStyle = "rgba(0, 0, 0, 0.52)";
      ctx.beginPath();
      ctx.rect(0, 0, canvas.width, canvas.height);
      ctx.rect(state.crop.x, state.crop.y, state.crop.w, state.crop.h);
      ctx.fill("evenodd");
      ctx.strokeStyle = "#f59e0b";
      ctx.lineWidth = Math.max(2, Math.round(canvas.width / 640));
      ctx.strokeRect(state.crop.x, state.crop.y, state.crop.w, state.crop.h);
      ctx.restore();
      el("hudCrop").style.display = "block";
      el("hudCrop").textContent = `CROP ${Math.round(state.crop.w)}×${Math.round(state.crop.h)}`;
    } else {
      el("hudCrop").style.display = "none";
    }
  }

  async function fetchFrame(t) {
    if (!state.loaded) return;
    if (state.frameInFlight) {
      state.pendingTime = t;
      return;
    }
    state.frameInFlight = true;
    const reqLoadId = state.loadId;
    try {
      const url = `/api/frame?instance=${INSTANCE_ID}&t=${encodeURIComponent(t.toFixed(4))}&deint=${encodeURIComponent(state.deint)}&fmt=jpg&path=${encodeURIComponent(state.path || "")}&_=${Date.now()}`;
      const res = await fetch(url);
      if (!res.ok) return;
      const actHdr = parseFloat(res.headers.get("X-Actual-Time"));
      const blob = await res.blob();
      const objUrl = URL.createObjectURL(blob);
      const img = new Image();
      await new Promise((resolve, reject) => {
        img.onload = resolve;
        img.onerror = reject;
        img.src = objUrl;
      });
      if (state.loadId !== reqLoadId) {
        URL.revokeObjectURL(objUrl);
        return;
      }
      if (state.lastImage && state.lastImage.src.startsWith("blob:")) {
        URL.revokeObjectURL(state.lastImage.src);
      }
      state.lastImage = img;
      if (Number.isFinite(actHdr)) {
        state.displayedTime = actHdr;
        const dur = state.probe ? Math.max(0.01, state.probe.duration) : 1.0;
        el("hudTime").textContent = `${fmtTime(actHdr)} / ${fmtTime(dur)}`;
      }
      drawCanvas();
    } finally {
      state.frameInFlight = false;
      if (state.pendingTime !== null) {
        const next = state.pendingTime;
        state.pendingTime = null;
        fetchFrame(next);
      }
    }
  }

  function seekTo(newT, opts = {}) {
    if (!state.probe) return;
    if (opts.pausePlayback && (state.playing || state.playingSegments)) {
      stopPlayback();
    }
    state.t = Math.max(0, Math.min(state.probe.duration - 0.01, newT));
    state.displayedTime = state.t;
    if (!state.segDrag && state.timelineZoom && state.timelineZoom !== "all") {
      const { vStart, vEnd } = getTimelineWindow();
      if (state.t < vStart || state.t > vEnd) {
        state.zoomAnchorT = state.t;
        drawWaveform();
      }
    }
    const audio = el("previewAudio");
    if (audio && state.audioReady && opts.syncAudio !== false) {
      try {
        if (Math.abs((audio.currentTime || 0) - state.t) > 0.02) {
          audio.currentTime = state.t;
        }
      } catch (_) {}
    }
    updateRangeUI();
    fetchFrame(state.t);
  }

  function syncAudioControls() {
    const audio = el("previewAudio");
    const btn = el("btnAudioMute");
    const vol = el("audioVolume");
    const status = el("audioStatus");
    if (audio) {
      audio.muted = !!state.audioMuted;
      audio.volume = state.audioVolume;
    }
    if (btn) {
      btn.textContent = state.audioMuted ? "🔇" : "🔊";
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

    const grad = ctx.createLinearGradient(0, h * 0.45, 0, h);
    grad.addColorStop(0, "rgba(10, 13, 18, 0.0)");
    grad.addColorStop(1, "rgba(10, 13, 18, 0.65)");
    ctx.fillStyle = grad;
    ctx.fillRect(0, 0, w, h);

    const n = peaks.length;
    const step = w / n;
    const barW = Math.max(1, step * 0.72);
    const maxBarH = h * 0.74;
    ctx.fillStyle = "rgba(56, 189, 248, 0.55)";
    for (let i = 0; i < n; i++) {
      const amp = Math.max(0.03, Math.min(1, Number(peaks[i]) || 0));
      const bh = amp * maxBarH;
      const x = i * step;
      const y = h - bh;
      ctx.fillRect(x, y, barW, bh);
    }
    ctx.fillStyle = "rgba(186, 230, 253, 0.85)";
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
      btn.classList.toggle("active", state.selectedSceneTags.has(tag));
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

  function clearSceneInputs() {
    state.selectedSceneTags.clear();
    if (el("stillSceneNote")) el("stillSceneNote").value = "";
    if (el("stillDialogue")) el("stillDialogue").value = "";
    if (el("stillSceneTags")) el("stillSceneTags").value = "";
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

  function stopPlayback() {
    state.playing = false;
    state.playingSegments = false;
    clearTimeout(state.playTimer);
    if (state.playRaf) {
      cancelAnimationFrame(state.playRaf);
      state.playRaf = 0;
    }
    const audio = el("previewAudio");
    if (audio && !audio.paused) {
      try { audio.pause(); } catch (_) {}
    }
    if (el("btnPlay")) el("btnPlay").textContent = "▶ 再生";
    if (el("btnPlaySegments")) el("btnPlaySegments").textContent = "▶ 結合再生";
  }

  function applyLoadedState(st, snapshots) {
    const prevPath = state.path;
    stopPlayback();
    clearTimeout(state.audioPollTimer);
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
    document.querySelectorAll(".zoom-btn").forEach((b) => b.classList.toggle("active", b.dataset.zoom === "all"));
    if (el("filmstripBg")) el("filmstripBg").style.display = "flex";
    const durLong = st.probe ? Number(st.probe.duration) : 0;
    document.querySelectorAll(".long-vid-only").forEach((node) => {
      if (node.id === "timelineZoomGroup") node.style.display = durLong >= 120 ? "inline-flex" : "none";
      else node.style.display = durLong >= 90 ? "inline-block" : "none";
    });
    const scList = el("stitchCandidates");
    if (scList) {
      scList.innerHTML = '<div class="stitch-empty">アニメの背景パン・スクロールカットを自動検知して1枚のパノラマ画像に結合します。「🔍 スクロールシーンを自動検知」を押すか、手動で区間を指定してください。</div>';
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
    el("mediaMeta").textContent =
      `${state.channelName}${state.eventName ? " — " + state.eventName : ""} | ` +
      `${p.srcWidth}×${p.srcHeight}→${p.displayWidth}×${p.displayHeight} | ${p.fps}fps | ${p.duration.toFixed(2)}s` +
      (p.hasSubtitles ? " | ARIB字幕あり" : "");

    if (snapshots) renderSnapshots(snapshots);
    updateRangeUI();
    fetchFrame(state.t);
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
      const pinMark = s.pinned ? "📌 " : "";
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
      rPath.textContent = res.path;
      rPath.title = res.path;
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

  async function runExport(btnId, endpoint, payload, label) {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el(btnId);
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "処理中...";
    try {
      const res = await fetch(endpoint, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!data.ok) throw new Error(data.error || "書き出しに失敗しました");
      showResult(data);
      const sub = data.program ? `${data.program}/${data.episode ? data.episode + "/" : ""}` : "";
      showToast(`${label}完了 (${data.elapsedSec}s): ${sub}${data.filename}`);
    } catch (e) {
      showToast("エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  }

  function exportStill(burstCount = 1) {
    const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
    return runExport(
      burstCount > 1 ? "btnBurstSave" : "btnSaveStill",
      "/api/export/still",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        t: exactT,
        deint: state.deint,
        format: el("stillFormat").value,
        enhancePreset: el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai",
        crop: state.crop,
        burnSubtitles: el("stillBurnSub").checked,
        copyClipboard: el("stillClipboard").checked,
        burstCount,
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneTags: collectSceneTags(),
        embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
        includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
        skipAutoAI: state.aiAnalyzedKey === `${state.path}|${exactT.toFixed(3)}`,
      },
      burstCount > 1 ? "連写PNG保存" : "静止画保存"
    );
  }

  function exportGif() {
    ensureActiveSegments();
    const active = state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    return runExport(
      "btnExportGif",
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
        burnSubtitles: el("gifBurnSub").checked,
      },
      state.segments.length > 1 ? `連結GIF書き出し(${state.segments.length}区間)` : "GIF/アニメ書き出し"
    );
  }

  function exportClip() {
    ensureActiveSegments();
    const active = state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    return runExport(
      "btnExportClip",
      "/api/export/clip",
      {
        instanceId: INSTANCE_ID,
        path: state.path,
        start: active.start,
        end: active.end,
        preset: el("clipPreset").value,
        crop: state.crop,
        burnSubtitles: el("clipBurnSub").checked,
        cq: Number(el("clipCq").value),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
      },
      "動画切り出し"
    );
  }

  function exportStitch(overrideRange = null) {
    ensureActiveSegments();
    const active = overrideRange || state.segments[state.activeSegIdx] || { start: state.trimIn, end: state.trimOut };
    return runExport(
      "btnExportStitch",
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
        crop: state.crop,
        burnSubtitles: !!el("stillBurnSub")?.checked,
        suppressLogos: el("stitchSuppressLogos") ? el("stitchSuppressLogos").checked : true,
        autoCrop: el("stitchAutoCrop") ? el("stitchAutoCrop").checked : true,
        copyClipboard: el("stillClipboard") ? el("stillClipboard").checked : true,
        sceneNote: (el("stillSceneNote")?.value || "").trim(),
        dialogue: (el("stillDialogue")?.value || "").trim(),
        sceneTags: collectSceneTags(),
        embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
        includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
      },
      "パノラマ結合"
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
      const suppressLogos = el("stitchSuppressLogos") ? el("stitchSuppressLogos").checked : true;
      const payload = { instanceId: INSTANCE_ID, path: state.path, suppressLogos };
      if (state.probe && state.probe.duration > 120) {
        ensureActiveSegments();
        const active = state.segments[state.activeSegIdx];
        const span = active ? (active.end - active.start) : 0;
        let s = 0;
        let e = 0;
        if (active && span >= 4 && span <= 300) {
          s = active.start;
          e = active.end;
        } else {
          s = Math.max(0, state.t - 60);
          e = Math.min(state.probe.duration, state.t + 60);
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
      cands.forEach((c, idx) => {
        const card = document.createElement("div");
        card.className = "stitch-item" + (idx === 0 ? " active" : "");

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

        const applyCand = () => {
          listEl.querySelectorAll(".stitch-item").forEach((n) => n.classList.remove("active"));
          card.classList.add("active");
          const dur = state.probe ? Math.max(0.05, state.probe.duration) : (Number(c.end) || 1);
          const sClamped = clampTime(c.start);
          const eClamped = Math.min(dur, Math.max(sClamped + minSegSpan(), Number(c.end) || 0));
          state.segments = [{ start: sClamped, end: eClamped }];
          state.activeSegIdx = 0;
          updateRangeUI();
          seekTo(c.start, { pausePlayback: true });
        };

        card.addEventListener("click", applyCand);
        goBtn.addEventListener("click", (ev) => {
          ev.stopPropagation();
          applyCand();
          exportStitch({ start: c.start, end: c.end });
        });

        foot.appendChild(rng);
        foot.appendChild(goBtn);
        card.appendChild(head);
        card.appendChild(foot);
        listEl.appendChild(card);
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
    stopPlayback();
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
      seekTo(curT);
      return;
    }

    const seg = state.segments[drag.segIdx];
    if (!seg) return;
    if (drag.mode === "left") {
      seg.start = Math.max(0, Math.min(seg.end - minSpan, curT));
      seekTo(seg.start);
    } else if (drag.mode === "right") {
      seg.end = Math.max(seg.start + minSpan, Math.min(dur, curT));
      seekTo(seg.end);
    } else if (drag.mode === "body") {
      const dt = trackTimeFromEvent(evt) - drag.anchorT;
      const span = drag.origEnd - drag.origStart;
      const ns = Math.max(0, Math.min(dur - span, snapFrame(drag.origStart + dt)));
      seg.start = ns;
      seg.end = ns + span;
      seekTo(seg.start);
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

  el("timelineTrack").addEventListener("wheel", (evt) => {
    if (!state.loaded || !evt.altKey) return;
    evt.preventDefault();
    nudgeActiveSegment("move", evt.deltaY < 0 ? 1 : -1);
  });

  el("deintSelect").addEventListener("change", () => {
    state.deint = el("deintSelect").value;
    saveUiPrefs();
    updateOptionSummaries();
    fetchFrame(state.t);
  });

  document.querySelectorAll("[data-step]").forEach((b) => {
    b.addEventListener("click", () => seekTo(state.t + Number(b.dataset.step)));
  });
  document.querySelectorAll("[data-frames]").forEach((b) => {
    b.addEventListener("click", () => seekTo(state.t + Number(b.dataset.frames) / effFps(), { pausePlayback: true }));
  });
  document.querySelectorAll(".zoom-btn").forEach((btn) => {
    btn.addEventListener("click", () => {
      state.timelineZoom = btn.dataset.zoom || "all";
      state.zoomAnchorT = state.t;
      document.querySelectorAll(".zoom-btn").forEach((b) => b.classList.toggle("active", b === btn));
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

  function togglePlay() {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    if (state.playing) {
      stopPlayback();
      return;
    }
    stopPlayback();
    state.playing = true;
    el("btnPlay").textContent = "⏸ 一時停止";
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
          if (now - state.lastAudioFrameReqTs >= 75 && !state.frameInFlight) {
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
  el("btnPlay").addEventListener("click", togglePlay);

  function togglePlaySegments() {
    if (!state.loaded || !state.probe) return showToast("先に動画を読み込んでください");
    if (state.playingSegments) {
      stopPlayback();
      return;
    }
    stopPlayback();
    ensureActiveSegments();
    state.playingSegments = true;
    el("btnPlaySegments").textContent = "⏹ 停止";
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
          if (now - state.lastAudioFrameReqTs >= 75 && !state.frameInFlight) {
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
    clearSceneInputs();
    showToast("シーンタグ・メモをクリアしました");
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
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: state.path, t: exactT, deint: state.deint, crop: state.crop }),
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
      if (Array.isArray(d.tags) && d.tags.length && el("stillSceneTags")) {
        const curRaw = (el("stillSceneTags").value || "").trim();
        const existing = curRaw ? curRaw.split(/[,、;\s　]+/).filter(Boolean) : [];
        const merged = [...existing];
        for (const tg of d.tags) {
          const clean = String(tg || "").trim().replace(/^#+/, "");
          if (clean && !merged.includes(clean)) merged.push(clean);
        }
        el("stillSceneTags").value = merged.join(" ");
      }
      state.aiAnalyzedKey = `${state.path}|${exactT.toFixed(3)}`;
      showToast(`🤖 AI分析完了 (${d.elapsedSec || "?"}s): ${(d.caption || d.cutType || "").slice(0, 40)}`);
    } catch (e) {
      showToast("AI分析エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
    }
  });

  el("btnLoadSubtitle")?.addEventListener("click", async () => {
    if (!state.loaded) return showToast("先に動画を読み込んでください");
    const btn = el("btnLoadSubtitle");
    const orig = btn.textContent;
    btn.disabled = true;
    btn.textContent = "取得中...";
    try {
      const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
      const res = await fetch("/api/subtitle_at", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ instanceId: INSTANCE_ID, path: state.path, t: exactT }),
      });
      const d = await res.json();
      if (!res.ok || !d.ok) throw new Error(d.error || "字幕取得に失敗しました");
      if (!d.hasSubtitles) {
        showToast("このTSにはARIB字幕ストリームが含まれていません");
      } else if (!d.dialogue) {
        showToast(`この時刻付近に字幕はありませんでした (全${d.cueCount || 0}件)`);
      } else {
        el("stillDialogue").value = String(d.dialogue).replace(/\n+/g, " / ");
        showToast(`💬 字幕取得: ${el("stillDialogue").value.slice(0, 40)}`);
      }
    } catch (e) {
      showToast("字幕エラー: " + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = orig;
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
        stEl.textContent = "ローカルAI状態を取得できませんでした";
        return;
      }
      if (d.mode === "off") {
        stEl.textContent = "ローカルAIは無効です (統計・規則タグのみ埋め込み)";
        return;
      }
      if (d.mode === "openai_api") {
        const ep = d.endpoint || "(未設定)";
        stEl.textContent = d.available
          ? `外部 OpenAI互換 API: 接続設定済 (${ep} / モデル: ${d.model || "auto"})`
          : "外部 OpenAI互換 API: エンドポイントURLを入力してください";
        return;
      }
      const stateLabel = d.running ? "GPU起動中 (推論スタンバイ)" : (d.available ? "待機中 (VRAM 0MB・保存/分析時に自動起動)" : "モデルまたは llama-server.exe 未配置");
      const mod = d.model || "未検出";
      const qStr = d.queueLen > 0 ? ` / 解析キュー ${d.queueLen}件` : "";
      stEl.textContent = `ローカルAI状態: ${stateLabel} | モデル: ${mod} | VRAM自動解放: ${d.idleSec || 180}秒${qStr}`;
    } catch (_) {
      stEl.textContent = "ローカルAI状態の確認に失敗しました";
    }
  }

  function populateOptionsFields(settings) {
    if (!settings) return;
    if (el("cfgStillDir")) el("cfgStillDir").value = settings.stillOutputDir || "";
    if (el("cfgGifDir")) el("cfgGifDir").value = settings.gifOutputDir || "";
    if (el("cfgClipDir")) el("cfgClipDir").value = settings.clipOutputDir || "";
    if (el("cfgTempDir")) el("cfgTempDir").value = settings.tempDir || "";
    if (el("cfgFolderStructure")) el("cfgFolderStructure").value = settings.folderStructure || "program_episode";
    if (el("cfgCustomSubdirTemplate")) el("cfgCustomSubdirTemplate").value = settings.customSubdirTemplate ?? "{program}\\{episode}";
    if (el("cfgCustomFilenameTemplate")) el("cfgCustomFilenameTemplate").value = settings.customFilenameTemplate || "{date}_{time}_{ms}";
    if (el("cfgCapturePreset")) el("cfgCapturePreset").value = settings.capturePreset || "anime_ai";
    if (el("stillClipboard")) el("stillClipboard").checked = !!settings.stillCopyClipboard;
    if (el("cfgAutoPreset")) el("cfgAutoPreset").value = settings.autoCapturePreset || "anime_ai";
    if (el("cfgAutoIntervalSec")) el("cfgAutoIntervalSec").value = ((settings.autoCaptureIntervalMs || 2000) / 1000).toFixed(1);
    if (el("cfgAutoMode")) el("cfgAutoMode").value = settings.autoCaptureMode || "interval";
    if (el("cfgAutoSkipDup")) el("cfgAutoSkipDup").checked = settings.autoCaptureSkipDuplicate !== false;
    if (el("cfgEmbedSearchMetadata")) el("cfgEmbedSearchMetadata").checked = settings.embedSearchMetadata !== false;
    if (el("cfgIncludeSceneInFilename")) el("cfgIncludeSceneInFilename").checked = !!settings.includeSceneInFilename;
    if (el("cfgMaxRewindMin")) el("cfgMaxRewindMin").value = String(settings.maxRewindMinutes ?? 30);
    if (el("cfgDefaultDumpSec")) el("cfgDefaultDumpSec").value = String(settings.defaultDumpSeconds ?? 300);
    if (el("cfgRingBufferMB")) el("cfgRingBufferMB").value = String(settings.ringBufferMB ?? 6144);
    if (el("cfgAutoLocalAIMetadata")) el("cfgAutoLocalAIMetadata").checked = settings.autoLocalAIMetadata !== false;
    if (el("cfgLocalAIMode")) el("cfgLocalAIMode").value = settings.localAIMode || "llama_server";
    if (el("cfgLocalAIEndpoint")) el("cfgLocalAIEndpoint").value = settings.localAIEndpoint || "";
    if (el("cfgLocalAIModel")) el("cfgLocalAIModel").value = settings.localAIModel || "Qwen3VL-4B-Instruct-Q4_K_M.gguf";
    if (el("cfgLocalAIIdleSec")) el("cfgLocalAIIdleSec").value = String(settings.localAIIdleSec ?? 180);
    if (el("cfgCatalogDbPath")) el("cfgCatalogDbPath").value = settings.catalogDbPath || "";
    updateModalCustomVisibility();
    updateLocalAiEndpointVisibility();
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
        const prefix = d.isSample ? "例 (サンプル): " : "保存先例: ";
        outEl.textContent = `${prefix}${d.fullPath}`;
        outEl.title = d.fullPath;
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
      showToast(d.error || "設定の保存に失敗しました");
      syncSaveCardFromSettings();
      await refreshPathPreview();
      return false;
    }
    state.settings = d.settings;
    syncSaveCardFromSettings();
    await refreshPathPreview();
    if (!silentToast) showToast("保存先設定を更新しました");
    return true;
  }

  function selectOptionsSection(sec) {
    const targetSec = el("opt-sec-" + sec) ? sec : "paths";
    state.activeOptSec = targetSec;
    document.querySelectorAll(".opt-nav-btn").forEach((b) => {
      b.classList.toggle("active", b.dataset.optSec === targetSec);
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
        stEl.textContent = "DuckDB カタログ状態を取得できませんでした: " + (d.error || "");
        return;
      }
      const mb = d.dbSizeBytes ? (d.dbSizeBytes / (1024 * 1024)).toFixed(2) : "0.00";
      const bt = d.byType || {};
      stEl.textContent = `登録合計 ${d.total || 0}件 (静止画 ${bt.still || 0} / パノラマ ${bt.panorama || 0} / GIF ${bt.gif || 0} / 動画 ${bt.video || 0}) · DBサイズ ${mb} MB${d.scanning ? " · スキャン中..." : ""}`;
    } catch (_) {
      stEl.textContent = "DuckDB カタログ状態の確認に失敗しました";
    }
  }

  function applyShellViewClasses(view) {
    state.activeView = view;
    const shell = document.querySelector(".app-shell");
    shell?.classList.toggle("in-options", view === "options");
    shell?.classList.toggle("in-catalog", view === "catalog");
    el("navStudio")?.classList.toggle("active", view === "studio");
    el("navCatalog")?.classList.toggle("active", view === "catalog");
    el("navOptions")?.classList.toggle("active", view === "options");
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
      document.querySelectorAll(".tab-btn").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".tab-pane").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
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

  ["stillFormat", "stillBurnSub", "stitchSampleFps", "stitchSuppressLogos", "stitchAutoCrop", "gifEncoder", "gifFps", "gifWidth", "gifSpeed", "gifBoomerang", "gifMaxSizeMB", "gifCompressLevel", "gifBurnSub", "gifXCompat", "clipPreset", "clipBurnSub"].forEach((id) => {
    el(id)?.addEventListener("change", () => {
      saveUiPrefs();
      updateOptionSummaries();
      refreshPathPreview();
    });
  });
  ["cfgCapturePreset", "stillClipboard", "cfgEmbedSearchMetadata", "cfgIncludeSceneInFilename", "cfgAutoLocalAIMetadata"].forEach((id) => {
    el(id)?.addEventListener("change", () => updateOptionSummaries());
  });
  el("cfgLocalAIMode")?.addEventListener("change", () => {
    updateLocalAiEndpointVisibility();
    refreshLocalAiStatus();
  });

  el("btnSaveStill").addEventListener("click", () => exportStill(1));
  el("btnBurstSave").addEventListener("click", () => exportStill(9));
  el("btnDetectScroll")?.addEventListener("click", detectScrollScenes);
  el("btnExportStitch")?.addEventListener("click", () => exportStitch());
  el("btnCopyFrame").addEventListener("click", () => {
    const exactT = state.displayedTime !== null ? state.displayedTime : state.t;
    runExport("btnCopyFrame", "/api/export/still", {
      instanceId: INSTANCE_ID,
      path: state.path, t: exactT, deint: state.deint, format: "png",
      enhancePreset: el("cfgCapturePreset")?.value || state.settings?.capturePreset || "anime_ai",
      crop: state.crop,
      burnSubtitles: el("stillBurnSub").checked, copyClipboard: true, burstCount: 1,
      sceneNote: (el("stillSceneNote")?.value || "").trim(),
      dialogue: (el("stillDialogue")?.value || "").trim(),
      sceneTags: collectSceneTags(),
      embedMetadata: el("cfgEmbedSearchMetadata") ? el("cfgEmbedSearchMetadata").checked : true,
      includeSceneInFilename: el("cfgIncludeSceneInFilename") ? el("cfgIncludeSceneInFilename").checked : false,
      skipAutoAI: state.aiAnalyzedKey === `${state.path}|${exactT.toFixed(3)}`,
    }, "クリップボードコピー");
  });
  el("btnExportGif").addEventListener("click", exportGif);
  el("btnExportClip").addEventListener("click", exportClip);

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
    debounceTimer: null,
  };

  function catTypeLabel(mt) {
    if (mt === "gif") return "GIF";
    if (mt === "video") return "動画";
    if (mt === "panorama") return "パノラマ";
    return "静止画";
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

      const chipsBox = el("catTagChips");
      if (chipsBox) {
        chipsBox.innerHTML = "";
        for (const tg of d.topTags || []) {
          const btn = document.createElement("button");
          btn.type = "button";
          btn.className = "cat-tag-chip" + (catState.activeTag === tg.tag ? " active" : "");
          btn.textContent = `#${tg.tag} (${tg.count})`;
          btn.addEventListener("click", () => {
            catState.activeTag = catState.activeTag === tg.tag ? "" : tg.tag;
            chipsBox.querySelectorAll(".cat-tag-chip").forEach((c) => {
              c.classList.toggle("active", c.textContent.startsWith(`#${catState.activeTag} `));
            });
            runCatalogSearch(false);
          });
          chipsBox.appendChild(btn);
        }
      }
    } catch (_) {}
  }

  function renderCatalogGrid() {
    const grid = el("catGrid");
    if (!grid) return;
    grid.innerHTML = "";
    if (!catState.items.length) {
      grid.innerHTML = '<div class="catalog-empty">該当するキャプチャがありません。<br>条件をゆるめるか「🔄 フォルダ再スキャン」を実行してください。</div>';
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
        ? `💬 ${it.dialogue}`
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
      el("catDetailMeta").textContent = `${it.capturedAt || ""} | ${it.width || 0}×${it.height || 0}${dur} | ${sz}\n${it.filePath || ""}`;
    }
    if (el("catEditProgram")) el("catEditProgram").value = it.program || "";
    if (el("catEditEpisode")) el("catEditEpisode").value = it.episode || "";
    if (el("catEditChannel")) el("catEditChannel").value = it.channel || "";
    if (el("catEditDialogue")) el("catEditDialogue").value = it.dialogue || "";
    if (el("catEditSceneCut")) el("catEditSceneCut").value = it.sceneCut || "";
    if (el("catEditTags")) el("catEditTags").value = it.tags || "";
    if (el("catEditSceneNote")) el("catEditSceneNote").value = it.sceneNote || "";
    if (el("catEditOcrText")) el("catEditOcrText").value = it.ocrText || "";

    const openStBtn = el("btnCatOpenInStudio");
    if (openStBtn) {
      const canOpenStudio = !!(it.sourcePath || it.mediaType === "video");
      openStBtn.style.display = canOpenStudio ? "inline-block" : "none";
    }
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
        el("catStatusBadge").textContent = `${catState.total}件中 ${catState.items.length}件表示 (DuckDB ${d.elapsedMs ?? 0}ms)`;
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
      showToast("保存フォルダのDuckDBインデックス更新を開始しました");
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
      document.querySelectorAll("#catTypePills .cat-pill").forEach((b) => b.classList.remove("active"));
      btn.classList.add("active");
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
      showToast("DuckDB メタデータを更新しました");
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
      showToast(`🤖 AI分析補完完了 (${d.ai?.elapsedSec || "?"}s)`);
    } catch (e) {
      showToast("AIエラー: " + e.message);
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
    const capPreset = el("cfgCapturePreset").value;
    const skipDup = el("cfgAutoSkipDup").checked;
    const ok = await saveSettingsPatch({
      stillOutputDir: el("cfgStillDir").value,
      gifOutputDir: el("cfgGifDir").value,
      clipOutputDir: el("cfgClipDir").value,
      tempDir: el("cfgTempDir").value,
      stillCopyClipboard: el("stillClipboard").checked,
      folderStructure: el("cfgFolderStructure").value,
      customSubdirTemplate: el("cfgCustomSubdirTemplate").value,
      customFilenameTemplate: el("cfgCustomFilenameTemplate").value,
      capturePreset: capPreset,
      autoCapturePreset: el("cfgAutoPreset").value,
      autoCaptureIntervalMs: Math.round(Math.max(0.5, Number(el("cfgAutoIntervalSec").value) || 2.0) * 1000),
      autoCaptureMode: el("cfgAutoMode").value,
      autoCaptureSkipDuplicate: skipDup,
      autoCaptureSkipBlack: skipDup,
      embedSearchMetadata: el("cfgEmbedSearchMetadata").checked,
      includeSceneInFilename: el("cfgIncludeSceneInFilename").checked,
      maxRewindMinutes: Number(el("cfgMaxRewindMin")?.value || 30),
      defaultDumpSeconds: Number(el("cfgDefaultDumpSec")?.value || 300),
      ringBufferMB: Number(el("cfgRingBufferMB")?.value || 6144),
      autoLocalAIMetadata: el("cfgAutoLocalAIMetadata") ? el("cfgAutoLocalAIMetadata").checked : true,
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
      else seekTo(state.t - mult / effFps(), { pausePlayback: true });
    }
    else if (evt.key === "ArrowRight") {
      evt.preventDefault();
      if (evt.altKey) nudgeActiveSegment("move", mult);
      else seekTo(state.t + mult / effFps(), { pausePlayback: true });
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
    else if (k === "s" && !evt.ctrlKey) { exportStill(1); }
    else if (k === "c" && evt.ctrlKey) { el("btnCopyFrame").click(); }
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
        } else if (msg.type === "toast") {
          if (msg.result && (!state.loaded || (msg.source !== "instant" && msg.source !== "auto"))) {
            showResult(msg.result);
          }
          showToast(msg.message);
        } else if (msg.type === "auto_status") {
          updateStatusBadge(msg.autoStatus, true);
          if (msg.result && !state.loaded) showResult(msg.result);
        } else if (msg.type === "ai_metadata_ready") {
          showToast(`🤖 AIメタデータ追記完了: ${msg.filename}${msg.caption ? " — " + String(msg.caption).slice(0, 36) : ""}`);
          if (state.lastResult && state.lastResult.path === msg.path && el("resultStats") && !el("resultStats").textContent.includes("AIタグ済")) {
            el("resultStats").textContent += " · AIタグ済";
          }
          if (state.activeView === "catalog") {
            runCatalogSearch(false);
          }
        } else if (msg.type === "catalog_scan_done") {
          if (msg.error) {
            showToast("カタログスキャンエラー: " + msg.error);
          } else {
            showToast(`📚 DuckDB スキャン完了: ${msg.count}件 (${msg.elapsedSec}s)`);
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
        updateOptionSummaries();
      }
      syncAudioControls();
      updateStatusBadge(data.autoStatus, true);
      if (data.state && data.state.loaded) applyLoadedState(data.state, data.snapshots);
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
  init();
})();
