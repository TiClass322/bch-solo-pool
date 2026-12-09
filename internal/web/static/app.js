(function () {
  "use strict";

  var THEME_KEY = "bch_pool_theme";
  var MAX_SSE_LOG = 30;

  var currentTab = "overview";
  var currentSubtab = "body";
  var historyHours = 24;
  var blocksLimit = 20;
  var ssePaused = false;

  var latestStatus = null;
  var latestHistory = [];
  var latestBlocks = [];
  var lastRawJSON = "";
  var sseEntries = [];

  var els = {
    btnSidebarToggle: document.getElementById("btn-sidebar-toggle"),
    sidebar: document.getElementById("pm-sidebar"),
    sidebarBackdrop: document.getElementById("sidebar-backdrop"),
    btnTheme: document.getElementById("btn-theme"),
    themeIcon: document.getElementById("theme-icon"),

    badgeNet: document.getElementById("badge-network"),
    badgeDemo: document.getElementById("badge-demo"),
    payoutAddr: document.getElementById("payout-address"),
    copyPayout: document.getElementById("copy-payout"),
    stratumUrl: document.getElementById("stratum-url"),
    copyStratum: document.getElementById("copy-stratum"),
    ssePill: document.getElementById("sse-pill"),
    sseText: document.getElementById("sse-text"),

    navWorkersCount: document.getElementById("nav-workers-count"),
    navBlocksCount: document.getElementById("nav-blocks-count"),

    reqMethodBadge: document.getElementById("req-method-badge"),
    reqEndpoint: document.getElementById("req-endpoint"),
    btnSend: document.getElementById("btn-send"),
    metaStatus: document.getElementById("meta-status"),
    metaTime: document.getElementById("meta-time"),
    metaSize: document.getElementById("meta-size"),

    hr1m: document.getElementById("kpi-hr-1m"),
    hr5m: document.getElementById("kpi-hr-5m"),
    hr1h: document.getElementById("kpi-hr-1h"),
    hr24h: document.getElementById("kpi-hr-24h"),
    bestShare: document.getElementById("kpi-best-share"),
    bestWorker: document.getElementById("kpi-best-worker"),
    bestPct: document.getElementById("kpi-best-pct"),
    blocks: document.getElementById("kpi-blocks"),
    acc: document.getElementById("kpi-acc"),
    rej: document.getElementById("kpi-rej"),
    stale: document.getElementById("kpi-stale"),
    dup: document.getElementById("kpi-dup"),
    height: document.getElementById("kpi-height"),
    netdiff: document.getElementById("kpi-netdiff"),
    miners: document.getElementById("kpi-miners"),
    banned: document.getElementById("kpi-banned"),
    uptime: document.getElementById("kpi-uptime"),

    oddsMean: document.getElementById("odds-mean"),
    odds24h: document.getElementById("odds-24h"),
    bar24h: document.getElementById("bar-24h"),
    odds30d: document.getElementById("odds-30d"),
    bar30d: document.getElementById("bar-30d"),
    odds365d: document.getElementById("odds-365d"),
    bar365d: document.getElementById("bar-365d"),

    chartPeak: document.getElementById("chart-peak"),
    chartCanvas: document.getElementById("hashrate-chart"),
    chartEmpty: document.getElementById("chart-empty"),

    overviewWorkersBody: document.getElementById("overview-workers-body"),
    overviewBlocksBody: document.getElementById("overview-blocks-body"),

    workersCount: document.getElementById("workers-count"),
    workersFilter: document.getElementById("workers-filter"),
    workersBody: document.getElementById("workers-body"),

    blocksCount: document.getElementById("blocks-count"),
    blocksLimit: document.getElementById("blocks-limit"),
    blocksBody: document.getElementById("blocks-body"),

    inspectorJson: document.getElementById("inspector-json"),
    inspectorHeadersBody: document.getElementById("inspector-headers-body"),
    inspectorSseLog: document.getElementById("inspector-sse-log"),
    copyResponse: document.getElementById("copy-response"),
    btnSsePause: document.getElementById("btn-sse-pause"),

    sbHeight: document.getElementById("sb-height"),
    sbMiners: document.getElementById("sb-miners"),
    sbLastSync: document.getElementById("sb-last-sync")
  };

  function getSavedTheme() {
    try {
      var saved = window.localStorage.getItem(THEME_KEY);
      if (saved === "light" || saved === "dark") {
        return saved;
      }
    } catch (_) {
      // Ignore storage errors in restricted contexts.
    }
    return "dark";
  }

  function applyTheme(theme) {
    if (theme === "light") {
      document.documentElement.setAttribute("data-theme", "light");
      els.themeIcon.textContent = "Dark";
    } else {
      document.documentElement.removeAttribute("data-theme");
      els.themeIcon.textContent = "Light";
    }
    try {
      window.localStorage.setItem(THEME_KEY, theme);
    } catch (_) {
      // Ignore storage errors.
    }
    drawChart(latestHistory);
  }

  function toggleTheme() {
    var active = document.documentElement.getAttribute("data-theme") === "light" ? "light" : "dark";
    applyTheme(active === "light" ? "dark" : "light");
  }

  function setSidebarOpen(open) {
    if (open) {
      els.sidebar.classList.add("open");
      els.sidebarBackdrop.hidden = false;
      els.btnSidebarToggle.setAttribute("aria-expanded", "true");
    } else {
      els.sidebar.classList.remove("open");
      els.sidebarBackdrop.hidden = true;
      els.btnSidebarToggle.setAttribute("aria-expanded", "false");
    }
  }

  function formatHashrate(hs) {
    if (!Number.isFinite(hs) || hs <= 0) {
      return "0 H/s";
    }
    var units = ["H/s", "kH/s", "MH/s", "GH/s", "TH/s", "PH/s", "EH/s"];
    var idx = 0;
    var val = hs;
    while (val >= 1000 && idx < units.length - 1) {
      val /= 1000;
      idx += 1;
    }
    var decimals = val >= 100 ? 1 : val >= 10 ? 2 : 2;
    return val.toFixed(decimals).replace(/\.00$/, "") + " " + units[idx];
  }

  function formatDiff(d) {
    if (!Number.isFinite(d) || d <= 0) {
      return "0";
    }
    if (d < 0.001) {
      return d.toExponential(2);
    }
    if (d < 1000) {
      return d.toFixed(4).replace(/\.?0+$/, "");
    }
    var suffixes = ["", "K", "M", "G", "T", "P"];
    var idx = 0;
    var val = d;
    while (val >= 1000 && idx < suffixes.length - 1) {
      val /= 1000;
      idx += 1;
    }
    return val.toFixed(2) + suffixes[idx];
  }

  function formatDuration(sec) {
    if (!Number.isFinite(sec) || sec < 0) {
      return "∞";
    }
    if (sec === 0) {
      return "0s";
    }
    if (sec < 1) {
      return "<1s";
    }
    if (sec < 60) {
      return Math.round(sec) + "s";
    }
    if (sec < 3600) {
      return Math.round(sec / 60) + "m";
    }
    if (sec < 86400) {
      return (sec / 3600).toFixed(1) + "h";
    }
    if (sec < 86400 * 365) {
      return (sec / 86400).toFixed(1) + "d";
    }
    return (sec / (86400 * 365)).toFixed(1) + "y";
  }

  function formatRelativeTime(iso) {
    if (!iso) {
      return "—";
    }
    var ts = Date.parse(iso);
    if (!Number.isFinite(ts)) {
      return "—";
    }
    var diff = Math.max(0, (Date.now() - ts) / 1000);
    if (diff < 5) {
      return "just now";
    }
    return formatDuration(diff) + " ago";
  }

  function formatBytes(bytes) {
    if (!Number.isFinite(bytes) || bytes < 0) {
      return "— B";
    }
    if (bytes < 1024) {
      return bytes + " B";
    }
    return (bytes / 1024).toFixed(2) + " KB";
  }

  function makeCell(text) {
    var td = document.createElement("td");
    td.textContent = text;
    return td;
  }

  function copyText(text, button, defaultLabel) {
    if (!text) {
      return;
    }
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(function () {
        if (button) {
          button.textContent = "Copied";
          window.setTimeout(function () {
            button.textContent = defaultLabel;
          }, 1200);
        }
      }).catch(function () {});
    }
  }

  function setOddsBar(labelEl, barEl, pct) {
    var safe = Number.isFinite(pct) ? Math.max(0, Math.min(100, pct)) : 0;
    labelEl.textContent = safe.toFixed(safe >= 10 ? 1 : 2) + "%";
    barEl.style.width = safe.toFixed(2) + "%";
  }

  function activateTab(tabName) {
    currentTab = tabName;
    var tabs = document.querySelectorAll(".pm-tab[role='tab']");
    tabs.forEach(function (tab) {
      var target = tab.getAttribute("aria-controls");
      var match = target === "panel-" + tabName;
      tab.classList.toggle("active", match);
      tab.setAttribute("aria-selected", match ? "true" : "false");
      tab.tabIndex = match ? 0 : -1;
    });

    var panels = document.querySelectorAll(".pm-tabpanel[role='tabpanel']");
    panels.forEach(function (panel) {
      panel.hidden = panel.id !== "panel-" + tabName;
    });

    var navItems = document.querySelectorAll(".pm-nav-item[data-nav-tab]");
    navItems.forEach(function (item) {
      item.classList.toggle("active", item.getAttribute("data-nav-tab") === tabName);
    });

    if (tabName === "overview") {
      drawChart(latestHistory);
    }
    setSidebarOpen(false);
  }

  function activateSubtab(subtabName) {
    currentSubtab = subtabName;
    var subtabs = document.querySelectorAll(".pm-subtab[role='tab']");
    subtabs.forEach(function (tab) {
      var target = tab.getAttribute("aria-controls");
      var match = target === "subpanel-" + subtabName;
      tab.classList.toggle("active", match);
      tab.setAttribute("aria-selected", match ? "true" : "false");
      tab.tabIndex = match ? 0 : -1;
    });

    var subpanels = document.querySelectorAll(".pm-subpanel[role='tabpanel']");
    subpanels.forEach(function (panel) {
      panel.hidden = panel.id !== "subpanel-" + subtabName;
    });
  }

  function bindTablistKeyboard(selector, onActivate) {
    var list = Array.prototype.slice.call(document.querySelectorAll(selector));
    list.forEach(function (btn, idx) {
      btn.addEventListener("keydown", function (ev) {
        var nextIdx = idx;
        if (ev.key === "ArrowRight") {
          nextIdx = (idx + 1) % list.length;
        } else if (ev.key === "ArrowLeft") {
          nextIdx = (idx - 1 + list.length) % list.length;
        } else if (ev.key === "Home") {
          nextIdx = 0;
        } else if (ev.key === "End") {
          nextIdx = list.length - 1;
        } else {
          return;
        }
        ev.preventDefault();
        list[nextIdx].focus();
        onActivate(list[nextIdx]);
      });
    });
  }

  function updateEndpointUI(endpoint) {
    els.reqEndpoint.value = endpoint;
    var isSSE = endpoint === "/api/events";
    els.reqMethodBadge.textContent = isSSE ? "SSE" : "GET";
    els.reqMethodBadge.className = "pm-method-pill " + (isSSE ? "pm-method-sse" : "pm-method-get");

    var colItems = document.querySelectorAll(".pm-collection-item[data-endpoint]");
    colItems.forEach(function (item) {
      item.classList.toggle("active", item.getAttribute("data-endpoint") === endpoint);
    });
  }

  function appendJsonToken(parent, cls, text) {
    var span = document.createElement("span");
    span.className = cls;
    span.textContent = text;
    parent.appendChild(span);
  }

  function renderJsonNode(parent, value, indentLevel) {
    var pad = "  ".repeat(indentLevel);
    var childPad = "  ".repeat(indentLevel + 1);

    if (value === null) {
      appendJsonToken(parent, "json-null", "null");
      return;
    }
    if (typeof value === "string") {
      appendJsonToken(parent, "json-str", JSON.stringify(value));
      return;
    }
    if (typeof value === "number") {
      appendJsonToken(parent, "json-num", String(value));
      return;
    }
    if (typeof value === "boolean") {
      appendJsonToken(parent, "json-bool", value ? "true" : "false");
      return;
    }
    if (Array.isArray(value)) {
      if (value.length === 0) {
        parent.appendChild(document.createTextNode("[]"));
        return;
      }
      parent.appendChild(document.createTextNode("[\n"));
      for (var i = 0; i < value.length; i += 1) {
        parent.appendChild(document.createTextNode(childPad));
        renderJsonNode(parent, value[i], indentLevel + 1);
        if (i < value.length - 1) {
          parent.appendChild(document.createTextNode(","));
        }
        parent.appendChild(document.createTextNode("\n"));
      }
      parent.appendChild(document.createTextNode(pad + "]"));
      return;
    }
    if (typeof value === "object") {
      var keys = Object.keys(value);
      if (keys.length === 0) {
        parent.appendChild(document.createTextNode("{}"));
        return;
      }
      parent.appendChild(document.createTextNode("{\n"));
      for (var k = 0; k < keys.length; k += 1) {
        var key = keys[k];
        parent.appendChild(document.createTextNode(childPad));
        appendJsonToken(parent, "json-key", JSON.stringify(key));
        parent.appendChild(document.createTextNode(": "));
        renderJsonNode(parent, value[key], indentLevel + 1);
        if (k < keys.length - 1) {
          parent.appendChild(document.createTextNode(","));
        }
        parent.appendChild(document.createTextNode("\n"));
      }
      parent.appendChild(document.createTextNode(pad + "}"));
      return;
    }
    parent.appendChild(document.createTextNode(String(value)));
  }

  function renderHeadersTable(headers) {
    var rows = [];
    headers.forEach(function (val, key) {
      var tr = document.createElement("tr");
      tr.appendChild(makeCell(key));
      tr.appendChild(makeCell(val));
      rows.push(tr);
    });
    if (rows.length === 0) {
      var empty = document.createElement("tr");
      var td = document.createElement("td");
      td.colSpan = 2;
      td.className = "pm-empty";
      td.textContent = "No response headers returned.";
      empty.appendChild(td);
      rows.push(empty);
    }
    els.inspectorHeadersBody.replaceChildren.apply(els.inspectorHeadersBody, rows);
  }

  function runRequest(endpoint, switchToInspector) {
    updateEndpointUI(endpoint);

    if (endpoint === "/api/events") {
      els.metaStatus.textContent = "200 STREAM";
      els.metaStatus.className = "pm-status-ok";
      els.metaTime.textContent = "live";
      els.metaSize.textContent = sseEntries.length + " events";
      if (switchToInspector) {
        activateTab("api");
        activateSubtab("sse");
      }
      return Promise.resolve();
    }

    var start = performance.now();
    return fetch(endpoint, { cache: "no-store" })
      .then(function (resp) {
        return resp.text().then(function (text) {
          var elapsed = Math.round(performance.now() - start);
          var statusText = resp.status + (resp.statusText ? " " + resp.statusText : "");
          els.metaStatus.textContent = statusText;
          els.metaStatus.className = resp.ok ? "pm-status-ok" : "pm-status-err";
          els.metaTime.textContent = elapsed + " ms";
          els.metaSize.textContent = formatBytes(text.length);

          renderHeadersTable(resp.headers);

          try {
            var parsed = JSON.parse(text);
            lastRawJSON = JSON.stringify(parsed, null, 2);
            var frag = document.createDocumentFragment();
            renderJsonNode(frag, parsed, 0);
            els.inspectorJson.replaceChildren(frag);
          } catch (_) {
            lastRawJSON = text;
            els.inspectorJson.textContent = text;
          }

          if (switchToInspector) {
            activateTab("api");
            activateSubtab("body");
          }
        });
      })
      .catch(function (err) {
        els.metaStatus.textContent = "ERR";
        els.metaStatus.className = "pm-status-err";
        els.metaTime.textContent = "— ms";
        els.metaSize.textContent = "0 B";
        els.inspectorJson.textContent = "Request failed: " + String(err);
        if (switchToInspector) {
          activateTab("api");
          activateSubtab("body");
        }
      });
  }

  function renderWorkers(workers) {
    var all = Array.isArray(workers) ? workers : [];
    els.workersCount.textContent = String(all.length);
    els.navWorkersCount.textContent = String(all.length);

    var overviewRows = [];
    for (var i = 0; i < Math.min(5, all.length); i += 1) {
      var ow = all[i];
      var otr = document.createElement("tr");
      otr.appendChild(makeCell(ow.name || "default"));
      otr.appendChild(makeCell(formatDiff(ow.best_share)));
      otr.appendChild(makeCell(String(ow.total_accepted || 0)));
      otr.appendChild(makeCell(formatRelativeTime(ow.last_seen)));
      overviewRows.push(otr);
    }
    if (overviewRows.length === 0) {
      var oEmpty = document.createElement("tr");
      var oTd = document.createElement("td");
      oTd.colSpan = 4;
      oTd.className = "pm-empty";
      oTd.textContent = "No worker shares recorded yet.";
      oEmpty.appendChild(oTd);
      overviewRows.push(oEmpty);
    }
    els.overviewWorkersBody.replaceChildren.apply(els.overviewWorkersBody, overviewRows);

    var query = (els.workersFilter.value || "").trim().toLowerCase();
    var filtered = all.filter(function (w) {
      if (!query) {
        return true;
      }
      return (w.name || "default").toLowerCase().indexOf(query) !== -1;
    });

    if (filtered.length === 0) {
      var emptyRow = document.createElement("tr");
      var emptyCell = document.createElement("td");
      emptyCell.colSpan = 7;
      emptyCell.className = "pm-empty";
      emptyCell.textContent = query ? "No workers match filter." : "No worker shares recorded yet.";
      emptyRow.appendChild(emptyCell);
      els.workersBody.replaceChildren(emptyRow);
      return;
    }

    var rows = filtered.map(function (w) {
      var tr = document.createElement("tr");
      tr.appendChild(makeCell(w.name || "default"));
      tr.appendChild(makeCell(formatDiff(w.best_share)));
      tr.appendChild(makeCell(String(w.total_accepted || 0)));
      tr.appendChild(makeCell(String(w.total_rejected || 0)));
      tr.appendChild(makeCell(String(w.total_stale || 0)));
      tr.appendChild(makeCell(String(w.total_dup || 0)));
      tr.appendChild(makeCell(formatRelativeTime(w.last_seen)));
      return tr;
    });
    els.workersBody.replaceChildren.apply(els.workersBody, rows);
  }

  function blockStatusClass(status) {
    if (status === "accepted") {
      return "accepted";
    }
    if (status === "submitted") {
      return "submitted";
    }
    return "rejected";
  }

  function renderBlocks(blocks) {
    var list = Array.isArray(blocks) ? blocks : [];
    els.blocksCount.textContent = String(list.length);
    els.navBlocksCount.textContent = String(list.length);

    var overviewRows = [];
    for (var i = 0; i < Math.min(5, list.length); i += 1) {
      var ob = list[i];
      var otr = document.createElement("tr");
      otr.appendChild(makeCell("#" + ob.height));
      otr.appendChild(makeCell(((ob.reward_satoshis || 0) / 1e8).toFixed(4) + " BCH"));
      otr.appendChild(makeCell(ob.worker || "—"));
      var statusCell = document.createElement("td");
      var chip = document.createElement("span");
      chip.className = "pm-status-chip " + blockStatusClass(ob.status);
      chip.textContent = ob.status || "unknown";
      statusCell.appendChild(chip);
      otr.appendChild(statusCell);
      overviewRows.push(otr);
    }
    if (overviewRows.length === 0) {
      var oEmpty = document.createElement("tr");
      var oTd = document.createElement("td");
      oTd.colSpan = 4;
      oTd.className = "pm-empty";
      oTd.textContent = "No solo blocks found yet.";
      oEmpty.appendChild(oTd);
      overviewRows.push(oEmpty);
    }
    els.overviewBlocksBody.replaceChildren.apply(els.overviewBlocksBody, overviewRows);

    if (list.length === 0) {
      var emptyRow = document.createElement("tr");
      var emptyCell = document.createElement("td");
      emptyCell.colSpan = 7;
      emptyCell.className = "pm-empty";
      emptyCell.textContent = "No solo blocks found yet.";
      emptyRow.appendChild(emptyCell);
      els.blocksBody.replaceChildren(emptyRow);
      return;
    }

    var rows = list.map(function (b) {
      var tr = document.createElement("tr");
      tr.appendChild(makeCell("#" + b.height));

      var hashTd = document.createElement("td");
      var hashWrap = document.createElement("span");
      hashWrap.className = "pm-hash-cell";
      var fullHash = b.hash || "";
      var shortHash = fullHash.length > 18 ? fullHash.slice(0, 10) + "..." + fullHash.slice(-6) : fullHash;
      var codeEl = document.createElement("span");
      codeEl.textContent = shortHash || "—";
      codeEl.title = fullHash;
      hashWrap.appendChild(codeEl);
      if (fullHash) {
        var copyBtn = document.createElement("button");
        copyBtn.type = "button";
        copyBtn.className = "pm-btn-ghost pm-btn-xs";
        copyBtn.textContent = "Copy";
        copyBtn.addEventListener("click", function () {
          copyText(fullHash, copyBtn, "Copy");
        });
        hashWrap.appendChild(copyBtn);
      }
      hashTd.appendChild(hashWrap);
      tr.appendChild(hashTd);

      tr.appendChild(makeCell(((b.reward_satoshis || 0) / 1e8).toFixed(4) + " BCH"));
      tr.appendChild(makeCell(b.worker || "—"));
      tr.appendChild(makeCell(formatDiff(b.difficulty)));

      var statusTd = document.createElement("td");
      var statusBadge = document.createElement("span");
      statusBadge.className = "pm-status-chip " + blockStatusClass(b.status);
      statusBadge.textContent = b.status || "unknown";
      statusTd.appendChild(statusBadge);
      tr.appendChild(statusTd);

      tr.appendChild(makeCell(formatRelativeTime(b.found_at)));
      return tr;
    });
    els.blocksBody.replaceChildren.apply(els.blocksBody, rows);
  }

  function renderStatus(s) {
    if (!s) {
      return;
    }
    latestStatus = s;

    els.badgeNet.textContent = (s.network || "mainnet").toUpperCase();
    els.badgeDemo.hidden = !s.demo;

    els.payoutAddr.textContent = s.payout_address || "—";
    els.payoutAddr.title = s.payout_address || "";
    var stratumHost = window.location.hostname || "127.0.0.1";
    els.stratumUrl.textContent = "stratum+tcp://" + stratumHost + ":" + (s.stratum_port || "3333");

    els.hr1m.textContent = formatHashrate(s.hashrate_1m_hs);
    els.hr5m.textContent = formatHashrate(s.hashrate_5m_hs);
    els.hr1h.textContent = formatHashrate(s.hashrate_1h_hs);
    els.hr24h.textContent = formatHashrate(s.hashrate_24h_hs);

    els.bestShare.textContent = formatDiff(s.best_share);
    els.bestWorker.textContent = s.best_share_worker || "—";
    var netPct = s.network_diff > 0 && s.best_share > 0 ? (s.best_share / s.network_diff) * 100 : 0;
    els.bestPct.textContent = netPct >= 0.01 ? netPct.toFixed(2) + "%" : netPct.toExponential(2) + "%";

    els.blocks.textContent = String(s.blocks_found || 0) + " blocks";
    els.acc.textContent = String(s.total_accepted || 0);
    els.rej.textContent = String(s.total_rejected || 0);
    els.stale.textContent = String(s.total_stale || 0);
    els.dup.textContent = String(s.total_dup || 0);

    var hText = String(s.block_height || 0);
    els.height.textContent = "Height " + hText;
    els.netdiff.textContent = formatDiff(s.network_diff);
    els.miners.textContent = String(s.connected_miners || 0);
    els.banned.textContent = String(s.banned_ips || 0);
    els.uptime.textContent = formatDuration(s.uptime_seconds || 0);

    els.sbHeight.textContent = hText;
    els.sbMiners.textContent = String(s.connected_miners || 0);
    els.sbLastSync.textContent = new Date().toLocaleTimeString();

    if (s.odds) {
      els.oddsMean.textContent = s.odds.expected_seconds > 0 ? formatDuration(s.odds.expected_seconds) : "∞";
      setOddsBar(els.odds24h, els.bar24h, s.odds.chance_24h_pct);
      setOddsBar(els.odds30d, els.bar30d, s.odds.chance_30d_pct);
      setOddsBar(els.odds365d, els.bar365d, s.odds.chance_365d_pct);
    }

    renderWorkers(s.workers || []);
  }

  function drawChart(buckets) {
    var canvas = els.chartCanvas;
    if (!canvas) {
      return;
    }
    var ctx = canvas.getContext("2d");
    var dpr = window.devicePixelRatio || 1;
    var rect = canvas.getBoundingClientRect();
    var w = Math.max(260, Math.floor(rect.width));
    var h = Math.max(150, Math.floor(rect.height || 190));

    canvas.width = w * dpr;
    canvas.height = h * dpr;
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);

    var styles = window.getComputedStyle(document.documentElement);
    var gridColor = styles.getPropertyValue("--pm-chart-grid").trim() || "rgba(255,255,255,0.08)";
    var lineColor = styles.getPropertyValue("--pm-chart-line").trim() || "#ff6c37";
    var fillColor = styles.getPropertyValue("--pm-chart-fill").trim() || "rgba(255,108,55,0.18)";

    ctx.strokeStyle = gridColor;
    ctx.lineWidth = 1;
    for (var g = 1; g <= 4; g += 1) {
      var gy = (h / 5) * g;
      ctx.beginPath();
      ctx.moveTo(0, gy);
      ctx.lineTo(w, gy);
      ctx.stroke();
    }

    if (!Array.isArray(buckets) || buckets.length === 0) {
      els.chartEmpty.hidden = false;
      els.chartPeak.textContent = "0 H/s";
      return;
    }
    els.chartEmpty.hidden = true;

    var points = buckets.map(function (b) {
      return (b.diff_sum * 4294967296) / 60.0;
    });
    var maxVal = Math.max.apply(null, points);
    if (!Number.isFinite(maxVal) || maxVal <= 0) {
      maxVal = 1;
    }
    els.chartPeak.textContent = formatHashrate(maxVal);

    var padY = 16;
    var plotH = h - padY * 2;
    var stepX = points.length > 1 ? w / (points.length - 1) : w;

    if (points.length === 1) {
      var singleY = padY + plotH - (points[0] / maxVal) * plotH;
      var barW = Math.min(44, Math.max(18, w * 0.04));
      ctx.fillStyle = fillColor;
      ctx.fillRect(w / 2 - barW / 2, singleY, barW, h - singleY);
      ctx.fillStyle = lineColor;
      ctx.beginPath();
      ctx.arc(w / 2, singleY, 4, 0, Math.PI * 2);
      ctx.fill();
      return;
    }

    ctx.beginPath();
    ctx.moveTo(0, h);
    for (var i = 0; i < points.length; i += 1) {
      var x = i * stepX;
      var y = padY + plotH - (points[i] / maxVal) * plotH;
      ctx.lineTo(x, y);
    }
    ctx.lineTo((points.length - 1) * stepX, h);
    ctx.closePath();
    ctx.fillStyle = fillColor;
    ctx.fill();

    ctx.beginPath();
    for (var j = 0; j < points.length; j += 1) {
      var lx = j * stepX;
      var ly = padY + plotH - (points[j] / maxVal) * plotH;
      if (j === 0) {
        ctx.moveTo(lx, ly);
      } else {
        ctx.lineTo(lx, ly);
      }
    }
    ctx.strokeStyle = lineColor;
    ctx.lineWidth = 2;
    ctx.stroke();
  }

  function renderSseLog() {
    if (sseEntries.length === 0) {
      var empty = document.createElement("div");
      empty.className = "pm-empty";
      empty.textContent = "Waiting for Server-Sent Events on /api/events...";
      els.inspectorSseLog.replaceChildren(empty);
      return;
    }
    var frag = document.createDocumentFragment();
    sseEntries.forEach(function (entry) {
      var card = document.createElement("div");
      card.className = "pm-sse-entry";

      var head = document.createElement("div");
      head.className = "pm-sse-entry-head";
      var left = document.createElement("span");
      left.textContent = "event: status";
      var right = document.createElement("span");
      right.textContent = entry.time;
      head.appendChild(left);
      head.appendChild(right);

      var body = document.createElement("div");
      body.className = "pm-sse-entry-body";
      body.textContent = entry.summary;

      card.appendChild(head);
      card.appendChild(body);
      frag.appendChild(card);
    });
    els.inspectorSseLog.replaceChildren(frag);
  }

  function appendSseLog(data) {
    if (ssePaused) {
      return;
    }
    var summary =
      "height=" + (data.block_height || 0) +
      " miners=" + (data.connected_miners || 0) +
      " hr_1m=" + formatHashrate(data.hashrate_1m_hs) +
      " acc=" + (data.total_accepted || 0) +
      " blocks=" + (data.blocks_found || 0);
    sseEntries.unshift({
      time: new Date().toLocaleTimeString(),
      summary: summary
    });
    if (sseEntries.length > MAX_SSE_LOG) {
      sseEntries.length = MAX_SSE_LOG;
    }
    renderSseLog();
    if (els.reqEndpoint.value === "/api/events") {
      els.metaSize.textContent = sseEntries.length + " events";
    }
  }

  function loadHistory() {
    return fetch("/api/history?hours=" + historyHours, { cache: "no-store" })
      .then(function (r) {
        return r.ok ? r.json() : [];
      })
      .then(function (data) {
        latestHistory = Array.isArray(data) ? data : [];
        drawChart(latestHistory);
      })
      .catch(function () {});
  }

  function loadBlocks() {
    return fetch("/api/blocks?limit=" + blocksLimit, { cache: "no-store" })
      .then(function (r) {
        return r.ok ? r.json() : [];
      })
      .then(function (data) {
        latestBlocks = Array.isArray(data) ? data : [];
        renderBlocks(latestBlocks);
      })
      .catch(function () {});
  }

  function loadInitialStatus() {
    return fetch("/api/status", { cache: "no-store" })
      .then(function (r) {
        return r.ok ? r.json() : null;
      })
      .then(function (data) {
        if (data) {
          renderStatus(data);
        }
      })
      .catch(function () {});
  }

  function connectSSE() {
    var es = new EventSource("/api/events");
    es.addEventListener("open", function () {
      els.ssePill.className = "pm-sse-pill live";
      els.sseText.textContent = "LIVE · SSE";
    });
    es.addEventListener("status", function (ev) {
      els.ssePill.className = "pm-sse-pill live";
      els.sseText.textContent = "LIVE · SSE";
      try {
        var parsed = JSON.parse(ev.data);
        renderStatus(parsed);
        appendSseLog(parsed);
      } catch (_) {}
    });
    es.addEventListener("error", function () {
      els.ssePill.className = "pm-sse-pill offline";
      els.sseText.textContent = "RECONNECTING";
    });
  }

  function setupListeners() {
    var host = window.location.hostname || "127.0.0.1";
    els.stratumUrl.textContent = "stratum+tcp://" + host + ":3333";

    els.btnTheme.addEventListener("click", toggleTheme);

    els.btnSidebarToggle.addEventListener("click", function () {
      setSidebarOpen(!els.sidebar.classList.contains("open"));
    });
    els.sidebarBackdrop.addEventListener("click", function () {
      setSidebarOpen(false);
    });
    document.addEventListener("keydown", function (ev) {
      if (ev.key === "Escape" && els.sidebar.classList.contains("open")) {
        setSidebarOpen(false);
      }
    });

    els.copyPayout.addEventListener("click", function () {
      copyText(els.payoutAddr.textContent, els.copyPayout, "Copy");
    });
    els.copyStratum.addEventListener("click", function () {
      copyText(els.stratumUrl.textContent, els.copyStratum, "Copy");
    });
    els.copyResponse.addEventListener("click", function () {
      copyText(lastRawJSON, els.copyResponse, "Copy JSON");
    });

    els.btnSsePause.addEventListener("click", function () {
      ssePaused = !ssePaused;
      els.btnSsePause.textContent = ssePaused ? "Resume Stream" : "Pause Stream";
    });

    document.querySelectorAll(".pm-tab[role='tab']").forEach(function (tab) {
      tab.addEventListener("click", function () {
        activateTab(tab.getAttribute("aria-controls").replace("panel-", ""));
      });
    });
    bindTablistKeyboard(".pm-tab[role='tab']", function (btn) {
      activateTab(btn.getAttribute("aria-controls").replace("panel-", ""));
    });

    document.querySelectorAll(".pm-subtab[role='tab']").forEach(function (tab) {
      tab.addEventListener("click", function () {
        activateSubtab(tab.getAttribute("aria-controls").replace("subpanel-", ""));
      });
    });
    bindTablistKeyboard(".pm-subtab[role='tab']", function (btn) {
      activateSubtab(btn.getAttribute("aria-controls").replace("subpanel-", ""));
    });

    document.querySelectorAll(".pm-nav-item[data-nav-tab]").forEach(function (item) {
      item.addEventListener("click", function () {
        activateTab(item.getAttribute("data-nav-tab"));
      });
    });

    document.querySelectorAll("[data-jump-tab]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        activateTab(btn.getAttribute("data-jump-tab"));
      });
    });

    document.querySelectorAll(".pm-collection-item[data-endpoint]").forEach(function (item) {
      item.addEventListener("click", function () {
        runRequest(item.getAttribute("data-endpoint"), true);
        setSidebarOpen(false);
      });
    });

    els.reqEndpoint.addEventListener("change", function () {
      updateEndpointUI(els.reqEndpoint.value);
    });

    els.btnSend.addEventListener("click", function () {
      runRequest(els.reqEndpoint.value, true);
    });

    document.querySelectorAll(".pm-range-btn[data-hours]").forEach(function (btn) {
      btn.addEventListener("click", function () {
        historyHours = parseInt(btn.getAttribute("data-hours"), 10) || 24;
        document.querySelectorAll(".pm-range-btn[data-hours]").forEach(function (b) {
          b.classList.toggle("active", b === btn);
        });
        loadHistory();
      });
    });

    els.workersFilter.addEventListener("input", function () {
      if (latestStatus) {
        renderWorkers(latestStatus.workers || []);
      }
    });

    els.blocksLimit.addEventListener("change", function () {
      blocksLimit = parseInt(els.blocksLimit.value, 10) || 20;
      loadBlocks();
    });

    window.addEventListener("resize", function () {
      drawChart(latestHistory);
    });
  }

  function init() {
    applyTheme(getSavedTheme());
    setupListeners();
    loadInitialStatus();
    loadHistory();
    loadBlocks();
    runRequest("/api/status", false);
    connectSSE();
    window.setInterval(loadHistory, 30000);
    window.setInterval(loadBlocks, 15000);
  }

  init();
})();
