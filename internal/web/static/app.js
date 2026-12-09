(function () {
  "use strict";

  const el = (id) => document.getElementById(id);

  let lastBlocksCount = -1;
  let lastHistoryFetch = Date.now();
  let lastBuckets = null;

  function formatHashrate(hs) {
    if (!hs || hs <= 0) return "0 H/s";
    const units = ["H/s", "kH/s", "MH/s", "GH/s", "TH/s", "PH/s", "EH/s"];
    let idx = 0;
    let val = hs;
    while (val >= 1000 && idx < units.length - 1) {
      val /= 1000;
      idx++;
    }
    return val.toFixed(val >= 100 ? 1 : 2) + " " + units[idx];
  }

  function formatDiff(d) {
    if (!d || d <= 0) return "0";
    if (d < 0.01) return d.toExponential(2);
    const units = ["", "K", "M", "G", "T", "P"];
    let idx = 0;
    let val = d;
    while (val >= 1000 && idx < units.length - 1) {
      val /= 1000;
      idx++;
    }
    return val.toFixed(val >= 100 ? 1 : 2) + units[idx];
  }

  function formatDuration(sec) {
    if (!sec || sec <= 0 || !Number.isFinite(sec)) return "—";
    if (sec < 1) return "<1s";
    if (sec < 60) return Math.round(sec) + "s";
    if (sec < 3600) return Math.round(sec / 60) + "m";
    if (sec < 86400) return (sec / 3600).toFixed(1) + "h";
    if (sec < 86400 * 365) return (sec / 86400).toFixed(1) + "d";
    return (sec / (86400 * 365)).toFixed(1) + "yr";
  }

  function formatRelativeTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return "—";
    const diffSec = Math.max(0, Math.round((Date.now() - d.getTime()) / 1000));
    if (diffSec < 60) return diffSec + "s ago";
    if (diffSec < 3600) return Math.floor(diffSec / 60) + "m ago";
    return d.toLocaleTimeString();
  }

  function setText(id, txt) {
    const node = el(id);
    if (node) node.textContent = txt;
  }

  function setSSEState(connected) {
    const pill = el("sse-pill");
    const txt = el("sse-text");
    if (!pill || !txt) return;
    pill.classList.toggle("sse-live", connected);
    pill.classList.toggle("sse-connecting", !connected);
    txt.textContent = connected ? "LIVE · SSE" : "RECONNECTING";
  }

  function renderWorkers(workers) {
    const tbody = el("workers-body");
    if (!tbody) return;
    tbody.replaceChildren();
    setText("workers-count", String(workers ? workers.length : 0));

    if (!workers || workers.length === 0) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 6;
      td.className = "empty-cell";
      td.textContent = "No workers seen yet";
      tr.appendChild(td);
      tbody.appendChild(tr);
      return;
    }

    for (const w of workers) {
      const tr = document.createElement("tr");
      const cells = [
        w.name || "anonymous",
        formatDiff(w.best_share),
        String(w.total_accepted || 0),
        String(w.total_rejected || 0),
        String(w.total_stale || 0),
        formatRelativeTime(w.last_seen),
      ];
      cells.forEach((val, i) => {
        const td = document.createElement("td");
        td.className = i > 0 ? "tabular" : "mono";
        td.textContent = val;
        tr.appendChild(td);
      });
      tbody.appendChild(tr);
    }
  }

  function renderBlocks(blocks) {
    const tbody = el("blocks-body");
    if (!tbody) return;
    tbody.replaceChildren();
    setText("blocks-count", String(blocks ? blocks.length : 0));

    if (!blocks || blocks.length === 0) {
      const tr = document.createElement("tr");
      const td = document.createElement("td");
      td.colSpan = 5;
      td.className = "empty-cell";
      td.textContent = "No solo blocks found yet";
      tr.appendChild(td);
      tbody.appendChild(tr);
      return;
    }

    for (const b of blocks) {
      const tr = document.createElement("tr");
      const shortHash = b.hash && b.hash.length > 16 ? b.hash.slice(0, 10) + "..." + b.hash.slice(-6) : (b.hash || "");
      const rewardBCH = ((b.reward_satoshis || 0) / 1e8).toFixed(3) + " BCH";
      const cells = [
        String(b.height),
        shortHash,
        b.worker || "",
        rewardBCH,
        formatRelativeTime(b.found_at),
      ];
      cells.forEach((val, i) => {
        const td = document.createElement("td");
        td.className = i === 1 ? "mono" : "tabular";
        td.textContent = val;
        tr.appendChild(td);
      });
      tbody.appendChild(tr);
    }
  }

  function drawChart(buckets) {
    lastBuckets = buckets;
    const canvas = el("hashrate-chart");
    const emptyEl = el("chart-empty");
    if (!canvas) return;

    const points = (buckets || []).map((b) => ({
      ts: b.bucket_ts,
      hs: (b.diff_sum * 4294967296) / 60.0,
    }));

    if (emptyEl) {
      emptyEl.classList.toggle("hidden", points.length > 0);
    }

    const dpr = window.devicePixelRatio || 1;
    const width = canvas.clientWidth || 600;
    const height = 220;
    canvas.width = Math.floor(width * dpr);
    canvas.height = Math.floor(height * dpr);

    const ctx = canvas.getContext("2d");
    if (!ctx) return;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, width, height);

    if (points.length === 0) {
      setText("chart-peak", "Peak: —");
      return;
    }

    let maxHS = 0;
    for (const p of points) {
      if (p.hs > maxHS) maxHS = p.hs;
    }
    setText("chart-peak", "Peak: " + formatHashrate(maxHS));
    if (maxHS <= 0) maxHS = 1;

    const padX = 12;
    const padY = 18;
    const plotW = width - padX * 2;
    const plotH = height - padY * 2;

    // Horizontal grid lines
    ctx.strokeStyle = "#233041";
    ctx.lineWidth = 1;
    for (let i = 0; i <= 3; i++) {
      const y = padY + (plotH * i) / 3;
      ctx.beginPath();
      ctx.moveTo(padX, y);
      ctx.lineTo(width - padX, y);
      ctx.stroke();
    }

    if (points.length === 1) {
      const p = points[0];
      const barW = Math.min(32, Math.max(12, plotW * 0.04));
      const x = padX + plotW / 2;
      const y = padY + plotH - (p.hs / maxHS) * plotH;
      ctx.fillStyle = "rgba(10, 193, 142, 0.24)";
      ctx.fillRect(x - barW / 2, y, barW, padY + plotH - y);
      ctx.beginPath();
      ctx.arc(x, y, 4, 0, Math.PI * 2);
      ctx.fillStyle = "#0ac18e";
      ctx.fill();
      return;
    }

    const stepX = plotW / (points.length - 1);
    ctx.beginPath();
    points.forEach((p, idx) => {
      const x = padX + idx * stepX;
      const y = padY + plotH - (p.hs / maxHS) * plotH;
      if (idx === 0) ctx.moveTo(x, y);
      else ctx.lineTo(x, y);
    });
    ctx.strokeStyle = "#0ac18e";
    ctx.lineWidth = 2;
    ctx.stroke();

    ctx.lineTo(padX + (points.length - 1) * stepX, padY + plotH);
    ctx.lineTo(padX, padY + plotH);
    ctx.closePath();
    ctx.fillStyle = "rgba(10, 193, 142, 0.14)";
    ctx.fill();

    if (points.length <= 24) {
      ctx.fillStyle = "#0ac18e";
      points.forEach((p, idx) => {
        const x = padX + idx * stepX;
        const y = padY + plotH - (p.hs / maxHS) * plotH;
        ctx.beginPath();
        ctx.arc(x, y, 3, 0, Math.PI * 2);
        ctx.fill();
      });
    }
  }

  function applyStatus(data) {
    if (!data) return;
    setText("badge-network", data.network || "—");
    const demoBadge = el("badge-demo");
    if (demoBadge) demoBadge.classList.toggle("hidden", !data.demo);
    setText("payout-address", data.payout_address || "—");

    setText("kpi-hr-1m", formatHashrate(data.hashrate_1m_hs));
    setText("kpi-hr-5m", formatHashrate(data.hashrate_5m_hs));
    setText("kpi-hr-1h", formatHashrate(data.hashrate_1h_hs));
    setText("kpi-hr-24h", formatHashrate(data.hashrate_24h_hs));

    setText("kpi-best-share", formatDiff(data.best_share));
    setText("kpi-best-worker", data.best_share_worker || "—");
    const pct = data.network_diff > 0 ? (data.best_share / data.network_diff) * 100 : 0;
    setText("kpi-best-pct", pct.toFixed(pct >= 1 ? 2 : 4) + "%");

    const blk = data.blocks_found || 0;
    setText("kpi-blocks", blk + (blk === 1 ? " block" : " blocks"));
    setText("kpi-acc", String(data.total_accepted || 0));
    setText("kpi-rej", String(data.total_rejected || 0));
    setText("kpi-stale", String(data.total_stale || 0));
    setText("kpi-dup", String(data.total_dup || 0));

    setText("kpi-height", "Height " + (data.block_height || "—"));
    setText("kpi-netdiff", formatDiff(data.network_diff));
    setText("kpi-miners", String(data.connected_miners || 0));
    setText("kpi-banned", String(data.banned_ips || 0));
    setText("kpi-uptime", formatDuration(data.uptime_seconds));

    if (data.odds) {
      setText("odds-mean", formatDuration(data.odds.expected_seconds));
      const setOdd = (id, barId, val) => {
        const pctVal = Math.max(0, Math.min(100, val || 0));
        setText(id, pctVal.toFixed(pctVal >= 10 ? 1 : 2) + "%");
        const bar = el(barId);
        if (bar) bar.style.width = pctVal + "%";
      };
      setOdd("odds-24h", "bar-24h", data.odds.chance_24h_pct);
      setOdd("odds-30d", "bar-30d", data.odds.chance_30d_pct);
      setOdd("odds-365d", "bar-365d", data.odds.chance_365d_pct);
    }

    renderWorkers(data.workers || []);

    const now = Date.now();
    if (blk !== lastBlocksCount) {
      lastBlocksCount = blk;
      fetchBlocks();
    }
    if (now - lastHistoryFetch > 10000) {
      lastHistoryFetch = now;
      fetchHistory();
    }
  }

  async function fetchHistory() {
    try {
      const resp = await fetch("/api/history?hours=24");
      if (resp.ok) {
        drawChart(await resp.json());
      }
    } catch (_) {}
  }

  async function fetchBlocks() {
    try {
      const resp = await fetch("/api/blocks?limit=20");
      if (resp.ok) {
        renderBlocks(await resp.json());
      }
    } catch (_) {}
  }

  const copyBtn = el("copy-payout");
  if (copyBtn) {
    copyBtn.addEventListener("click", async () => {
      const addr = el("payout-address")?.textContent || "";
      if (!addr || addr === "—") return;
      try {
        await navigator.clipboard.writeText(addr);
        copyBtn.textContent = "Copied";
        setTimeout(() => { copyBtn.textContent = "Copy"; }, 1200);
      } catch (_) {}
    });
  }

  fetch("/api/status").then((r) => r.ok ? r.json() : null).then(applyStatus).catch(() => {});
  fetchHistory();
  fetchBlocks();

  window.addEventListener("resize", () => {
    if (lastBuckets !== null) drawChart(lastBuckets);
  });

  const es = new EventSource("/api/events");
  es.onopen = () => setSSEState(true);
  es.onerror = () => setSSEState(false);
  es.addEventListener("status", (evt) => {
    setSSEState(true);
    try {
      applyStatus(JSON.parse(evt.data));
    } catch (_) {}
  });
})();
