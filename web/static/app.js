(function () {
  "use strict";

  var ROLE = window.__APP_ROLE__ || "guest";
  var CURRENT_USER = window.__APP_USER__ || "";
  var GUEST_CODE = window.__GUEST_CODE__ || "";
  var API_TOKEN = window.__API_TOKEN__ || "";
  var PERMS = window.__APP_PERMS__ || {};
  var HISTORY_KEY = "cid_recent_images_v2";
  var PREFIX_KEY = "cid_harbor_prefix_v2";
  var BATCH_KEY = "cid_batch_images_v2";

  var VIEW_TITLES = {
    search: "镜像检索与拉取",
    users: "用户与权限管理",
    tokens: "提货卡密管理",
    logs: "下载审计与活跃流",
    mylogs: "我的下载记录",
    config: "安全与系统护栏",
    account: "个人中心"
  };

  var ROLE_LABELS = {
    super_admin: "超级管理员",
    admin: "超级管理员",
    operator: "运维运营员",
    member: "普通成员",
    super_admin_cli: "超管命令行",
    operator_cli: "运维命令行",
    member_cli: "成员命令行",
    guest: "访客网页",
    guest_cli: "访客命令行",
    share_link: "签名直链"
  };

  var ROLE_BADGE_CLS = {
    super_admin: "tag-red",
    operator: "tag-blue",
    member: "tag-green",
    guest: "tag-gray"
  };

  var STATUS_LABELS = {
    success: { text: "成功", cls: "tag-green" },
    aborted: { text: "已中止", cls: "tag-orange" },
    failed: { text: "失败", cls: "tag-red" }
  };

  var PRESET_GROUPS = [
    {
      title: "基础运行与网关",
      items: ["nginx:1.27-alpine", "alpine:3.20", "ubuntu:22.04", "golang:1.23-alpine", "node:20-alpine", "python:3.11-slim"]
    },
    {
      title: "数据库与中间件",
      items: ["mysql:8.0", "postgres:16-alpine", "redis:7.2-alpine", "rabbitmq:3.13-management", "minio/minio:latest", "prom/prometheus:latest"]
    },
    {
      title: "K8s 与云原生核心",
      items: ["registry.k8s.io/pause:3.9", "registry.k8s.io/coredns/coredns:v1.11.1", "registry.k8s.io/ingress-nginx/controller:v1.11.2", "quay.io/prometheus/node-exporter:v1.8.2", "ghcr.io/open-webui/open-webui:main"]
    }
  ];

  function loadStoredPrefix() {
    try { return (localStorage.getItem(PREFIX_KEY) || "").trim(); } catch (e) { return ""; }
  }

  function saveStoredPrefix(v) {
    try { localStorage.setItem(PREFIX_KEY, v || ""); } catch (e) {}
  }

  function loadBatchList() {
    try {
      var raw = localStorage.getItem(BATCH_KEY);
      var arr = raw ? JSON.parse(raw) : [];
      return Array.isArray(arr) ? arr : [];
    } catch (e) {
      return [];
    }
  }

  function saveBatchList(arr) {
    try { localStorage.setItem(BATCH_KEY, JSON.stringify(arr || [])); } catch (e) {}
  }

  var state = {
    tagsRepo: "",
    tagsRaw: [],
    tagsPreset: "all",
    tagsFilterText: "",
    usersRaw: [],
    userRoleFilter: "all",
    tokensRaw: [],
    tokenStatusFilter: "all",
    logsRaw: [],
    logStatusFilter: "all",
    myLogsRaw: [],
    myLogStatusFilter: "all",
    cliData: null,
    cliTab: "docker",
    cliTargetPrefix: loadStoredPrefix(),
    batchList: loadBatchList(),
    batchGeneratedScript: "",
    lastInspectInfo: null,
    maxConcurrent: 3,
    streamPollTimer: null,
    prevStreamBytes: {}
  };

  function esc(s) {
    if (s === null || s === undefined) return "";
    return String(s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function fmtTime(iso) {
    if (!iso) return "-";
    var d = new Date(iso);
    if (isNaN(d.getTime())) return esc(iso);
    var p = function (n) { return n < 10 ? "0" + n : "" + n; };
    return d.getFullYear() + "-" + p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " + p(d.getHours()) + ":" + p(d.getMinutes()) + ":" + p(d.getSeconds());
  }

  function fmtBytes(b) {
    if (!b || b <= 0) return "0 B";
    var units = ["B", "KiB", "MiB", "GiB", "TiB"];
    var idx = 0;
    var val = Number(b);
    while (val >= 1024 && idx < units.length - 1) {
      val /= 1024;
      idx++;
    }
    return (idx === 0 ? val : val.toFixed(2)) + " " + units[idx];
  }

  function roleText(r) {
    return ROLE_LABELS[r] || r || "-";
  }

  function roleBadge(r) {
    var cls = ROLE_BADGE_CLS[r] || "tag-gray";
    return '<span class="tag ' + cls + '">' + esc(roleText(r)) + "</span>";
  }

  function hasExplicitTagOrDigest(ref) {
    if (!ref) return false;
    if (ref.indexOf("@sha256:") > 0) return true;
    var lastSlash = ref.lastIndexOf("/");
    var lastColon = ref.lastIndexOf(":");
    return lastColon > lastSlash;
  }

  function buildTargetRepoTag(srcImg, prefix) {
    var cleanPrefix = (prefix || "harbor.01.com/devops").replace(/\/+$/, "");
    var base = srcImg || "nginx:latest";
    var hadDigest = false;
    var atIdx = base.indexOf("@");
    if (atIdx > 0) {
      base = base.slice(0, atIdx);
      hadDigest = true;
    }
    var shortName = base.split("/").pop() || "image";
    if (shortName.indexOf(":") < 0) {
      shortName += hadDigest ? ":imported" : ":latest";
    }
    return cleanPrefix + "/" + shortName;
  }

  function showToast(msg) {
    var old = document.getElementById("global-toast");
    if (old) old.remove();
    var el = document.createElement("div");
    el.id = "global-toast";
    el.className = "toast";
    el.textContent = msg;
    document.body.appendChild(el);
    setTimeout(function () { if (el.parentNode) el.remove(); }, 3000);
  }

  function copyText(text, label) {
    if (navigator.clipboard && window.isSecureContext) {
      navigator.clipboard.writeText(text).then(function () {
        showToast((label || "内容") + "已复制到剪贴板");
      }).catch(function () { fallbackCopy(text, label); });
    } else {
      fallbackCopy(text, label);
    }
  }

  function fallbackCopy(text, label) {
    var ta = document.createElement("textarea");
    ta.value = text;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    try {
      document.execCommand("copy");
      showToast((label || "内容") + "已复制到剪贴板");
    } catch (e) {
      showToast("复制失败，请手动选中复制");
    }
    ta.remove();
  }

  function setStatus(type, msg) {
    var el = document.getElementById("status");
    if (!el) return;
    if (!msg) {
      el.innerHTML = "";
      return;
    }
    el.innerHTML = '<div class="alert alert-' + type + '">' + esc(msg) + "</div>";
  }

  async function apiFetch(url, opts) {
    var resp = await fetch(url, opts || {});
    if (resp.status === 401) {
      window.location.href = "/login";
      throw new Error("未登录");
    }
    var data = await resp.json().catch(function () { return {}; });
    if (!resp.ok) {
      throw new Error(data.error || ("请求失败 HTTP " + resp.status));
    }
    return data;
  }

  // --- Global Modal Helpers (Mask click + Esc key) ---
  window.onModalMaskClick = function (e, modalId) {
    if (e && e.target && e.target.id === modalId) {
      var el = document.getElementById(modalId);
      if (el) el.classList.remove("show");
    }
  };

  document.addEventListener("keydown", function (e) {
    if (e.key === "Escape") {
      ["cli-modal", "batch-modal", "edit-token-modal", "edit-user-modal"].forEach(function (id) {
        var el = document.getElementById(id);
        if (el && el.classList.contains("show")) el.classList.remove("show");
      });
    }
  });

  // --- Query Clear & Smart Enter ---
  function syncQueryClearBtn() {
    var inp = document.getElementById("query");
    var btn = document.getElementById("btn-clear-query");
    if (!inp || !btn) return;
    btn.classList.toggle("hidden", !inp.value.trim());
  }

  window.onQueryInputChange = function () { syncQueryClearBtn(); };

  window.clearQueryInput = function () {
    var inp = document.getElementById("query");
    if (inp) {
      inp.value = "";
      inp.focus();
    }
    syncQueryClearBtn();
    resetToCatalog();
  };

  window.smartQuerySubmit = function () {
    var q = (document.getElementById("query").value || "").trim();
    if (!q) {
      resetToCatalog();
      return;
    }
    if (hasExplicitTagOrDigest(q)) {
      inspectCurrentImage();
    } else {
      searchImage();
    }
  };

  // --- Responsive Sidebar & Mobile Drawer ---
  window.toggleSidebar = function () {
    var root = document.getElementById("app-root");
    if (window.innerWidth <= 768) {
      root.classList.toggle("mobile-drawer-open");
    } else {
      root.classList.toggle("sidebar-collapsed");
    }
  };

  window.closeMobileDrawer = function () {
    document.getElementById("app-root").classList.remove("mobile-drawer-open");
  };

  window.switchView = function (view) {
    closeMobileDrawer();
    ["search", "users", "tokens", "logs", "mylogs", "config", "account"].forEach(function (v) {
      var sec = document.getElementById("view-" + v);
      var nav = document.getElementById("menu-" + v);
      if (sec) sec.style.display = (v === view) ? "block" : "none";
      if (nav) nav.className = (v === view) ? "nav-item active" : "nav-item";
    });
    var titleEl = document.getElementById("topbar-title");
    if (titleEl) titleEl.textContent = VIEW_TITLES[view] || view;

    if (view === "search") {
      if (PERMS.view_global_audit) loadAdminStats();
      pollActiveStreamsOnce();
    }
    if (view === "users") loadUsers();
    if (view === "tokens") loadTokens();
    if (view === "logs") loadLogsAndStreams();
    if (view === "mylogs") loadMyLogs();
    if (view === "config") loadConfigData();
    if (view === "account") loadAccountProfile();
  };

  // --- Recent History (localStorage) ---
  function getRecentHistory() {
    try {
      var raw = localStorage.getItem(HISTORY_KEY);
      var arr = raw ? JSON.parse(raw) : [];
      return Array.isArray(arr) ? arr : [];
    } catch (e) {
      return [];
    }
  }

  function recordRecentHistory(img) {
    if (!img) return;
    var arr = getRecentHistory().filter(function (x) { return x !== img; });
    arr.unshift(img);
    if (arr.length > 8) arr = arr.slice(0, 8);
    try { localStorage.setItem(HISTORY_KEY, JSON.stringify(arr)); } catch (e) {}
  }

  window.clearRecentHistory = function () {
    try { localStorage.removeItem(HISTORY_KEY); } catch (e) {}
    renderHomeCatalog();
    showToast("本地最近记录已清空");
  };

  function renderHomeCatalog() {
    var resultsDiv = document.getElementById("results");
    if (!resultsDiv) return;
    var history = getRecentHistory();
    var histHtml = "";
    if (history.length > 0) {
      var hChips = history.map(function (img) {
        return '<button type="button" class="preset-chip" title="' + esc(img) + '" data-img="' + esc(img) + '" onclick="pickAndInspect(this.getAttribute(\'data-img\'))">' + esc(img) + "</button>";
      }).join("");
      histHtml =
        '<div class="history-bar">' +
          '<span class="history-label">最近操作镜像:</span>' +
          hChips +
          '<button type="button" class="btn btn-sm" style="margin-left:auto;" onclick="clearRecentHistory()">清空记录</button>' +
        "</div>";
    }

    var boxes = PRESET_GROUPS.map(function (g) {
      var chips = g.items.map(function (img) {
        return '<button type="button" class="preset-chip" data-img="' + esc(img) + '" onclick="pickAndInspect(this.getAttribute(\'data-img\'))">' + esc(img) + "</button>";
      }).join("");
      return '<div class="preset-box"><div class="preset-title">' + esc(g.title) + '</div><div class="preset-chips">' + chips + "</div></div>";
    }).join("");

    resultsDiv.innerHTML = histHtml + '<div class="preset-grid">' + boxes + "</div>";
  }

  // --- Admin/Operator Stats & Unified Live Active Stream Progress Bar ---
  function renderHeaderStreamsPill(activeCount) {
    var hdr = document.getElementById("header-streams");
    if (!hdr) return;
    hdr.textContent = "活跃流: " + activeCount + " / " + state.maxConcurrent;
    hdr.className = activeCount > 0 ? "stream-pill busy" : "stream-pill";
  }

  async function loadAdminStats() {
    if (!PERMS.view_global_audit) return;
    try {
      var d = await apiFetch("/api/admin/stats");
      state.maxConcurrent = d.max_concurrent || 3;
      var visitsEl = document.getElementById("stat-visits");
      if (visitsEl) visitsEl.textContent = (d.active_users || 0) + " / " + (d.total_visits || 0);
      var tokEl = document.getElementById("stat-tokens");
      if (tokEl) tokEl.textContent = (d.active_tokens || 0) + " / " + (d.total_tokens || 0);
      var dlEl = document.getElementById("stat-downloads");
      if (dlEl) dlEl.textContent = (d.success_downloads || 0) + " / " + (d.total_downloads || 0);
      var bytesEl = document.getElementById("stat-bytes");
      if (bytesEl) bytesEl.textContent = d.total_bytes_human || "0 B";
      var act = d.active_streams || 0;
      renderHeaderStreamsPill(act);
      if (act > 0) startStreamPolling();
    } catch (e) {}
  }

  function startStreamPolling() {
    if (state.streamPollTimer) return;
    pollActiveStreamsOnce();
    state.streamPollTimer = setInterval(pollActiveStreamsOnce, 2000);
  }

  function stopStreamPolling() {
    if (state.streamPollTimer) {
      clearInterval(state.streamPollTimer);
      state.streamPollTimer = null;
    }
  }

  async function pollActiveStreamsOnce() {
    var banner = document.getElementById("live-stream-banner");
    try {
      var streams = await apiFetch("/api/my/streams");
      if (!streams || streams.length === 0) {
        if (banner) {
          banner.classList.add("hidden");
          banner.innerHTML = "";
        }
        state.prevStreamBytes = {};
        if (state.streamPollTimer) {
          stopStreamPolling();
          if (PERMS.view_global_audit) loadAdminStats();
          if (ROLE === "guest") refreshGuestUnlocked();
          if (ROLE === "member") refreshMemberStatus();
        }
        if (PERMS.view_global_audit) renderHeaderStreamsPill(0);
        return;
      }

      if (PERMS.view_global_audit) renderHeaderStreamsPill(streams.length);

      var nowMs = Date.now();
      var rows = streams.map(function (st) {
        var prev = state.prevStreamBytes[st.id];
        var speedTxt = "计算中";
        var bps = 0;
        if (prev && nowMs > prev.ts && st.bytes_sent >= prev.bytes) {
          bps = ((st.bytes_sent - prev.bytes) * 1000) / (nowMs - prev.ts);
          speedTxt = fmtBytes(bps) + "/s";
        }
        state.prevStreamBytes[st.id] = { bytes: st.bytes_sent, ts: nowMs };
        var elapsedSec = Math.max(1, Math.round((nowMs - new Date(st.started_at).getTime()) / 1000));
        var actorNote = PERMS.view_global_audit
          ? ' <span style="color:#606266;">(' + esc(roleText(st.actor_role)) + " / " + esc(st.actor_id) + " / " + esc(st.client_ip) + ")</span>"
          : "";
        var totalBytes = st.total_bytes || 0;
        var pctHtml = "";
        var etaHtml = "";
        var barHtml = "";
        if (totalBytes > 0) {
          var pct = Math.min(99.9, (st.bytes_sent * 100) / totalBytes);
          pctHtml = '<span class="tag tag-green">' + pct.toFixed(1) + '%</span>';
          if (bps > 1024 && totalBytes > st.bytes_sent) {
            var etaSec = Math.max(1, Math.round((totalBytes - st.bytes_sent) / bps));
            etaHtml = '<span class="mono">预计剩余 ' + etaSec + "s</span>";
          }
          barHtml = '<div class="stream-progress-wrap"><div class="stream-progress-track"><div class="stream-progress-fill" style="width:' + pct.toFixed(1) + '%;"></div></div></div>';
        }
        var sentTxt = totalBytes > 0
          ? (fmtBytes(st.bytes_sent) + " / " + fmtBytes(totalBytes))
          : fmtBytes(st.bytes_sent);
        return '<div class="live-stream-item">' +
          '<div><span class="tag tag-blue">传输中</span> ' + pctHtml + ' <strong class="mono">' + esc(st.image) + '</strong>' +
            (st.platform ? ' <span class="tag">' + esc(st.platform) + "</span>" : "") +
            actorNote + "</div>" +
          '<div style="display:flex;align-items:center;gap:12px;flex-wrap:wrap;">' +
            '<span class="mono">已传 <strong>' + sentTxt + "</strong></span>" +
            '<span class="mono">速率 <strong>' + esc(speedTxt) + "</strong></span>" +
            etaHtml +
            '<span class="mono">耗时 ' + elapsedSec + "s</span>" +
            '<button type="button" class="btn btn-danger btn-sm" data-id="' + esc(st.id) + '" onclick="killMyStream(this.getAttribute(\'data-id\'))">中止</button>' +
          "</div>" + barHtml + "</div>";
      }).join("");

      if (banner) {
        banner.classList.remove("hidden");
        var headTitle = PERMS.view_global_audit
          ? "实时流式传输监控 (当前活跃 " + streams.length + " 路)"
          : "当前正在为您流式传输镜像 (" + streams.length + " 路进行中)";
        banner.innerHTML =
          '<div class="live-banner">' +
            '<div class="live-banner-head"><span>' + headTitle + '</span><span>每 2 秒自动刷新</span></div>' +
            rows +
          "</div>";
      }
      if (!state.streamPollTimer) {
        state.streamPollTimer = setInterval(pollActiveStreamsOnce, 2000);
      }
    } catch (e) {
      stopStreamPolling();
    }
  }

  window.killMyStream = async function (id) {
    if (!confirm("确定立即中止传输任务 " + id + " 吗？")) return;
    try {
      await apiFetch("/api/my/streams/kill?id=" + encodeURIComponent(id), { method: "POST" });
      showToast("已下发中止指令，传输流正在回收");
      setTimeout(function () {
        pollActiveStreamsOnce();
        var logView = document.getElementById("view-logs");
        if (PERMS.view_global_audit && logView && logView.style.display === "block") loadLogsAndStreams();
      }, 600);
    } catch (err) {
      showToast(err.message);
    }
  };

  async function refreshMemberStatus() {
    if (ROLE !== "member") return;
    try {
      var me = await apiFetch("/api/me");
      if (me.api_token) API_TOKEN = me.api_token;
      var remEl = document.getElementById("header-remaining");
      if (remEl && me.remaining !== undefined && me.remaining >= 0) {
        remEl.textContent = me.remaining;
      }
      var exh = document.getElementById("member-exhausted-banner");
      if (exh && me.quota_limit > 0) {
        exh.classList.toggle("hidden", me.remaining > 0);
      }
    } catch (e) {}
  }

  // --- Guest Unlocked Images Panel ---
  window.refreshGuestUnlocked = async function () {
    if (ROLE !== "guest") return;
    var box = document.getElementById("guest-unlocked-box");
    try {
      var me = await apiFetch("/api/me");
      var el = document.getElementById("header-remaining");
      if (el && me.remaining !== undefined) el.textContent = me.remaining;
      var exh = document.getElementById("guest-exhausted-banner");
      if (exh && me.remaining !== undefined) exh.classList.toggle("hidden", me.remaining > 0);
      var imgs = me.images || [];
      if (!box) return;
      if (imgs.length === 0) {
        box.innerHTML = '<div class="empty-box" style="padding:22px;">当前卡密尚未拉取过镜像；首次成功下载后将在此列出，支持免费重下与命令行直导</div>';
        return;
      }
      var rows = imgs.map(function (entry) {
        var parts = String(entry).split("|");
        var imgName = parts[0] || "";
        var plat = parts[1] || "";
        return "<tr>" +
          '<td class="mono" style="font-weight:600;color:#1890FF;">' + esc(imgName) + "</td>" +
          '<td><span class="tag">' + esc(plat || "默认架构") + "</span></td>" +
          '<td style="white-space:nowrap;">' +
            '<button type="button" class="btn btn-success btn-sm" data-img="' + esc(imgName) + '" data-plat="' + esc(plat) + '" onclick="redownloadUnlocked(this)">免费重下 Tar</button> ' +
            '<button type="button" class="btn btn-sm" data-img="' + esc(imgName) + '" data-plat="' + esc(plat) + '" onclick="cliForUnlocked(this)">命令行直导</button>' +
          "</td></tr>";
      }).join("");
      box.innerHTML =
        '<table class="grid-table"><thead><tr><th>已解锁镜像</th><th>架构</th><th style="width:210px;">操作</th></tr></thead><tbody>' + rows + "</tbody></table>";
    } catch (e) {}
  };

  window.redownloadUnlocked = function (btn) {
    var img = btn.getAttribute("data-img");
    var plat = btn.getAttribute("data-plat") || "";
    document.getElementById("query").value = img;
    document.getElementById("arch").value = plat;
    syncQueryClearBtn();
    startDownload(img);
  };

  window.cliForUnlocked = function (btn) {
    var img = btn.getAttribute("data-img");
    var plat = btn.getAttribute("data-plat") || "";
    document.getElementById("query").value = img;
    document.getElementById("arch").value = plat;
    syncQueryClearBtn();
    openCliModal();
  };

  // --- Search & Client-Side Tag Filtering ---
  window.searchImage = async function () {
    var q = document.getElementById("query").value.trim();
    if (!q) {
      renderHomeCatalog();
      showToast("请先输入镜像名称或点击下方常用镜像");
      return;
    }
    var btn = document.getElementById("btn-search");
    if (btn) btn.disabled = true;
    setStatus("info", "正在检索镜像仓库...");
    document.getElementById("inspect-panel").classList.add("hidden");
    var resultsDiv = document.getElementById("results");

    try {
      var data = await apiFetch("/api/search?q=" + encodeURIComponent(q));
      setStatus("", "");
      if (!data || data.length === 0) {
        resultsDiv.innerHTML = '<div class="empty-box">未检索到匹配结果，可直接输入完整镜像地址（含标签）后点击预检或下载</div>';
        return;
      }

      var rows = data.map(function (item) {
        var badges = '<span class="tag">' + esc(item.Registry || "Docker Hub") + "</span>";
        if (item.IsOfficial === "[OK]") badges += ' <span class="tag tag-green">官方镜像</span>';
        if (item.StarCount && item.StarCount !== "0" && item.StarCount !== "-") {
          badges += ' <span class="tag tag-orange">Stars: ' + esc(item.StarCount) + "</span>";
        }
        return "<tr>" +
          '<td class="mono" style="font-weight:600;color:#1890FF;">' + esc(item.Name) + "</td>" +
          "<td>" + esc(item.Description || "-") + "</td>" +
          "<td>" + badges + "</td>" +
          '<td style="white-space:nowrap;">' +
            '<button type="button" class="btn btn-primary btn-sm" data-repo="' + esc(item.Name) + '" onclick="searchTagsForRepo(this.getAttribute(\'data-repo\'))">查看版本</button> ' +
            '<button type="button" class="btn btn-sm" data-repo="' + esc(item.Name) + '" onclick="pickAndInspect(this.getAttribute(\'data-repo\'))">预检</button>' +
          "</td></tr>";
      }).join("");

      resultsDiv.innerHTML =
        '<div style="margin-bottom:10px;display:flex;justify-content:space-between;align-items:center;">' +
          '<span>共检索到 <strong>' + data.length + '</strong> 个仓库</span>' +
          '<button type="button" class="btn btn-sm" onclick="resetToCatalog()">返回常用镜像</button>' +
        "</div>" +
        '<div class="table-wrap sticky-table-wrap"><table class="grid-table">' +
        "<thead><tr><th>镜像仓库</th><th>概要说明</th><th>来源与属性</th><th style='width:160px;'>操作</th></tr></thead>" +
        "<tbody>" + rows + "</tbody></table></div>";
    } catch (err) {
      setStatus("error", err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  window.resetToCatalog = function () {
    setStatus("", "");
    document.getElementById("inspect-panel").classList.add("hidden");
    renderHomeCatalog();
  };

  window.searchTagsForRepo = async function (repoName) {
    setStatus("info", "正在拉取 " + repoName + " 的远程标签列表...");
    try {
      var data = await apiFetch("/api/tags?image=" + encodeURIComponent(repoName));
      setStatus("", "");
      state.tagsRepo = repoName;
      state.tagsRaw = data || [];
      state.tagsPreset = "all";
      state.tagsFilterText = "";
      renderTagsView();
    } catch (err) {
      setStatus("error", err.message);
    }
  };

  window.setTagPreset = function (preset) {
    state.tagsPreset = preset;
    renderTagsView();
  };

  window.onTagFilterInput = function (val) {
    state.tagsFilterText = (val || "").trim().toLowerCase();
    renderTagsRowsOnly();
  };

  function getFilteredTags() {
    return (state.tagsRaw || []).filter(function (item) {
      var tag = (item.Tag || "").toLowerCase();
      if (state.tagsPreset === "alpine" && tag.indexOf("alpine") < 0) return false;
      if (state.tagsPreset === "slim" && tag.indexOf("slim") < 0) return false;
      if (state.tagsPreset === "semver" && !/^v?\d+(\.\d+){1,2}/.test(tag)) return false;
      if (state.tagsFilterText && tag.indexOf(state.tagsFilterText) < 0) return false;
      return true;
    });
  }

  function buildTagBadges(tagStr) {
    var t = (tagStr || "").toLowerCase();
    var out = [];
    if (t === "latest") out.push('<span class="tag tag-blue">默认最新</span>');
    if (t.indexOf("alpine") >= 0) out.push('<span class="tag tag-green">轻量 Alpine</span>');
    else if (t.indexOf("slim") >= 0) out.push('<span class="tag tag-orange">精简 Slim</span>');
    return out.length ? '<span class="tag-inline-badges">' + out.join("") + "</span>" : "";
  }

  function renderTagsView() {
    var resultsDiv = document.getElementById("results");
    if (!state.tagsRaw || state.tagsRaw.length === 0) {
      resultsDiv.innerHTML = '<div class="empty-box">该仓库未返回可用版本标签</div>';
      return;
    }
    var p = state.tagsPreset;
    resultsDiv.innerHTML =
      '<div class="subfilter-bar">' +
        '<div class="chip-group">' +
          '<button type="button" class="btn btn-sm" onclick="searchImage()">返回仓库列表</button>' +
          '<span style="margin:0 4px;">仓库: <strong class="mono">' + esc(state.tagsRepo) + '</strong></span>' +
          '<button type="button" class="filter-chip' + (p === "all" ? " active" : "") + '" onclick="setTagPreset(\'all\')">全部 (' + state.tagsRaw.length + ')</button>' +
          '<button type="button" class="filter-chip' + (p === "semver" ? " active" : "") + '" onclick="setTagPreset(\'semver\')">数字版本号</button>' +
          '<button type="button" class="filter-chip' + (p === "alpine" ? " active" : "") + '" onclick="setTagPreset(\'alpine\')">alpine</button>' +
          '<button type="button" class="filter-chip' + (p === "slim" ? " active" : "") + '" onclick="setTagPreset(\'slim\')">slim</button>' +
        "</div>" +
        '<div class="subfilter-right">' +
          '<label class="inline-label" for="tag-filter-input">标签关键字过滤</label>' +
          '<input type="text" id="tag-filter-input" class="input-ctrl mono" style="width:180px;height:30px;" value="' + esc(state.tagsFilterText) + '" oninput="onTagFilterInput(this.value)">' +
        "</div>" +
      "</div>" +
      '<div class="table-wrap sticky-table-wrap" id="tags-table-container"></div>';
    renderTagsRowsOnly();
  }

  function renderTagsRowsOnly() {
    var box = document.getElementById("tags-table-container");
    if (!box) return;
    var filtered = getFilteredTags();
    if (filtered.length === 0) {
      box.innerHTML = '<div class="empty-box" style="margin:12px;">当前过滤条件下无匹配标签</div>';
      return;
    }
    var rows = filtered.map(function (item) {
      return "<tr>" +
        '<td class="mono" style="font-weight:600;color:#1890FF;">' + esc(item.Name) + buildTagBadges(item.Tag) + "</td>" +
        '<td style="white-space:nowrap;">' +
          '<button type="button" class="btn btn-primary btn-sm" data-img="' + esc(item.Name) + '" onclick="pickAndInspect(this.getAttribute(\'data-img\'))">选用并预检</button> ' +
          '<button type="button" class="btn btn-success btn-sm" data-img="' + esc(item.Name) + '" onclick="startDownload(this.getAttribute(\'data-img\'))">下载 Tar</button> ' +
          '<button type="button" class="btn btn-sm" data-img="' + esc(item.Name) + '" onclick="pickAndCli(this.getAttribute(\'data-img\'))">直导命令</button> ' +
          '<button type="button" class="btn btn-sm" data-img="' + esc(item.Name) + '" onclick="addImageToBatch(this.getAttribute(\'data-img\'))">+清单</button>' +
        "</td></tr>";
    }).join("");
    box.innerHTML =
      '<table class="grid-table tags-grid-table"><thead><tr><th>镜像版本标签 (命中 ' + filtered.length + ' 条)</th><th style="width:320px;">操作</th></tr></thead><tbody>' + rows + "</tbody></table>";
  }

  window.pickAndInspect = function (imgName) {
    document.getElementById("query").value = imgName;
    syncQueryClearBtn();
    inspectCurrentImage();
  };

  window.pickAndCli = function (imgName) {
    document.getElementById("query").value = imgName;
    syncQueryClearBtn();
    openCliModal();
  };

  // --- Manifest Inspect ---
  window.inspectCurrentImage = async function () {
    var img = document.getElementById("query").value.trim();
    var arch = document.getElementById("arch").value;
    if (!img) {
      showToast("请先输入镜像名称");
      return;
    }
    var btn = document.getElementById("btn-inspect");
    if (btn) btn.disabled = true;
    setStatus("info", "正在查询远程 OCI 清单层与多架构信息...");
    var panel = document.getElementById("inspect-panel");

    try {
      var url = "/api/inspect?image=" + encodeURIComponent(img);
      if (arch) url += "&platform=" + encodeURIComponent(arch);
      var info = await apiFetch(url);
      state.lastInspectInfo = info;
      recordRecentHistory(info.image || img);
      setStatus("success", "镜像预检通过，可直接浏览器下载、生成直导命令或展开查看运行时配置与分层");

      var chips = (info.platforms || []).map(function (p) {
        var act = (p === info.platform) ? " active" : "";
        return '<button type="button" class="arch-chip' + act + '" data-p="' + esc(p) + '" onclick="selectInspectedPlatform(this.getAttribute(\'data-p\'))">' + esc(p) + "</button>";
      }).join("");

      var entryTxt = (info.entrypoint && info.entrypoint.length) ? info.entrypoint.join(" ") : "-";
      var cmdTxt = (info.cmd && info.cmd.length) ? info.cmd.join(" ") : "-";
      var portsTxt = (info.exposed_ports && info.exposed_ports.length) ? info.exposed_ports.join(", ") : "无显式声明";
      var volsTxt = (info.volumes && info.volumes.length) ? info.volumes.join(", ") : "无";
      var envList = (info.env && info.env.length) ? info.env.slice(0, 12).map(function (e) { return '<div>' + esc(e) + '</div>'; }).join("") : "-";
      if (info.env && info.env.length > 12) {
        envList += '<div style="color:#909399;">... 其余 ' + (info.env.length - 12) + ' 项环境变量已省略</div>';
      }
      var layerRows = (info.layers || []).map(function (l, i) {
        var w = Math.max(2, Math.min(100, l.percent || 0));
        return '<div class="layer-row">' +
          '<span class="mono">#' + (i + 1) + ' ' + esc((l.digest || "").slice(0, 19)) + '</span>' +
          '<div class="layer-bar-track"><div class="layer-bar-fill" style="width:' + w + '%;"></div></div>' +
          '<span class="mono" style="text-align:right;">' + esc(l.size_human) + ' (' + esc(l.percent) + '%)</span>' +
        "</div>";
      }).join("");

      var detailsHtml =
        '<div id="inspect-details-box" class="inspect-details hidden">' +
          '<div class="inspect-kv-grid">' +
            '<div class="inspect-kv"><div class="inspect-kv-label">ENTRYPOINT / 启动入口</div><div class="inspect-kv-val mono">' + esc(entryTxt) + "</div></div>" +
            '<div class="inspect-kv"><div class="inspect-kv-label">CMD / 默认命令</div><div class="inspect-kv-val mono">' + esc(cmdTxt) + "</div></div>" +
            '<div class="inspect-kv"><div class="inspect-kv-label">EXPOSE 暴露端口</div><div class="inspect-kv-val mono">' + esc(portsTxt) + "</div></div>" +
            '<div class="inspect-kv"><div class="inspect-kv-label">WORKDIR / USER / VOLUME</div><div class="inspect-kv-val mono">' + esc((info.working_dir || "/") + " | user: " + (info.user || "root") + " | vol: " + volsTxt) + "</div></div>" +
          "</div>" +
          '<div class="inspect-kv" style="margin-bottom:12px;"><div class="inspect-kv-label">默认环境变量 (ENV)</div><div class="inspect-kv-val mono">' + envList + "</div></div>" +
          (layerRows ? '<div class="inspect-kv-label" style="margin-bottom:6px;">镜像分层压缩体积占比 (共 ' + info.layers.length + ' 层)</div><div class="layer-list">' + layerRows + "</div>" : "") +
        "</div>";

      panel.classList.remove("hidden");
      panel.innerHTML =
        '<div class="inspect-card">' +
          '<div class="inspect-meta">' +
            '<span><strong>目标镜像:</strong> <span class="mono">' + esc(info.image) + "</span></span>" +
            '<span><strong>当前架构:</strong> <span class="tag tag-blue">' + esc(info.platform || "单架构默认") + "</span></span>" +
            '<span><strong>压缩体积:</strong> <span class="tag tag-green">' + esc(info.size_human) + "</span></span>" +
            '<span><strong>层数:</strong> ' + esc(info.layer_count) + " 层</span>" +
            (info.created ? '<span><strong>构建时间:</strong> ' + esc(fmtTime(info.created)) + "</span>" : "") +
            (info.from_cache ? '<span class="tag tag-gray">内存缓存命中</span>' : "") +
            '<div style="margin-left:auto;display:flex;gap:6px;flex-wrap:wrap;">' +
              '<button type="button" class="btn btn-sm" id="btn-toggle-inspect-details" onclick="toggleInspectDetails()">展开配置与分层</button>' +
              '<button type="button" class="btn btn-sm" onclick="copyDockerRunCmd()">复制 docker run 模板</button>' +
              '<button type="button" class="btn btn-sm" data-img="' + esc(info.image) + '" onclick="addImageToBatch(this.getAttribute(\'data-img\'))">+ 加入批量清单</button>' +
            "</div>" +
          "</div>" +
          (chips ? '<div class="arch-chips"><span style="font-size:12px;color:#606266;">可用架构 (点击切换):</span> ' + chips + "</div>" : "") +
          detailsHtml +
        "</div>";
    } catch (err) {
      panel.classList.add("hidden");
      setStatus("error", err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  window.toggleInspectDetails = function () {
    var box = document.getElementById("inspect-details-box");
    var btn = document.getElementById("btn-toggle-inspect-details");
    if (!box || !btn) return;
    var hidden = box.classList.toggle("hidden");
    btn.textContent = hidden ? "展开配置与分层" : "收起配置与分层";
  };

  window.copyDockerRunCmd = function () {
    var info = state.lastInspectInfo;
    if (!info || !info.image) return;
    var parts = ["docker run -d --restart=unless-stopped"];
    var nameBase = (info.image.split("/").pop() || "app").split(":")[0].split("@")[0].replace(/[^a-zA-Z0-9_-]/g, "");
    if (nameBase) parts.push("--name " + nameBase);
    (info.exposed_ports || []).forEach(function (p) {
      var portNum = String(p).split("/")[0];
      if (/^\d+$/.test(portNum)) parts.push("-p " + portNum + ":" + portNum);
    });
    (info.volumes || []).forEach(function (v) {
      parts.push('-v "./data:' + v + '"');
    });
    parts.push(info.image);
    copyText(parts.join(" \\\n  "), "docker run 启动模板");
  };

  window.selectInspectedPlatform = function (plat) {
    var sel = document.getElementById("arch");
    var found = false;
    for (var i = 0; i < sel.options.length; i++) {
      if (sel.options[i].value === plat) { found = true; break; }
    }
    if (!found) {
      var opt = document.createElement("option");
      opt.value = plat;
      opt.textContent = plat;
      sel.appendChild(opt);
    }
    sel.value = plat;
    inspectCurrentImage();
  };

  window.directPull = function () {
    var img = document.getElementById("query").value.trim();
    if (!img) {
      showToast("请先输入镜像名称");
      return;
    }
    startDownload(img);
  };

  window.startDownload = async function (img) {
    var arch = document.getElementById("arch").value;
    var btn = document.getElementById("btn-pull");
    if (btn) btn.disabled = true;
    var url = "/api/validate?image=" + encodeURIComponent(img);
    if (arch) url += "&platform=" + encodeURIComponent(arch);
    setStatus("info", "正在校验权限与云端清单...");
    try {
      var data = await apiFetch(url);
      recordRecentHistory(img);
      var sizeTip = (data.inspect && data.inspect.size_human) ? (" (体积约 " + data.inspect.size_human + ")") : "";
      if (ROLE === "guest") {
        if (data.is_retry) {
          setStatus("success", "校验通过，正在为您重新拉取已解锁镜像" + sizeTip + "，本次不重复扣除次数");
        } else {
          setStatus("success", "校验通过，高速流式下载通道已启动" + sizeTip + "，数据传输开始后将扣减 1 次卡密额度");
        }
      } else if (ROLE === "member" && data.is_retry) {
        setStatus("success", "校验通过，该镜像已解锁过" + sizeTip + "，本次免费重拉不重复扣除配额");
      } else {
        setStatus("success", "校验通过，正在启动零落盘流式下载" + sizeTip + "，上方监控条将实时显示进度与速率");
      }

      var dlUrl = "/image/" + img + ".tar";
      if (arch) dlUrl += "?platform=" + encodeURIComponent(arch);

      var a = document.createElement("a");
      a.href = dlUrl;
      a.style.display = "none";
      document.body.appendChild(a);
      a.click();
      setTimeout(function () { a.remove(); }, 1000);

      setTimeout(startStreamPolling, 600);
      if (ROLE === "guest") setTimeout(refreshGuestUnlocked, 3500);
      if (ROLE === "member") setTimeout(refreshMemberStatus, 3500);
    } catch (err) {
      setStatus("error", err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  // --- 4-Tab Dark Terminal CLI Modal ---
  window.openCliModal = async function () {
    var img = document.getElementById("query").value.trim();
    var arch = document.getElementById("arch").value;
    if (!img) {
      showToast("请先输入镜像名称");
      return;
    }
    recordRecentHistory(img);
    state.cliTab = "docker";
    var body = document.getElementById("cli-modal-body");
    var modal = document.getElementById("cli-modal");

    if (PERMS.sign_share_link) {
      document.getElementById("cli-modal-title").textContent = "命令行直导与 HMAC 限时签名直链";
      body.innerHTML =
        '<div class="toolbar" style="margin-bottom:12px;">' +
          '<div class="tool-field"><label class="inline-label" for="share-exp">签名有效期</label>' +
            '<select id="share-exp" class="input-ctrl" onchange="refreshSignedShareLink()">' +
              '<option value="1">1 小时</option>' +
              '<option value="24" selected>24 小时</option>' +
              '<option value="168">7 天</option>' +
              '<option value="720">30 天</option>' +
              '<option value="0">永久有效</option>' +
            "</select></div>" +
          '<div class="tool-field tool-grow hidden" id="cli-prefix-wrap"><label class="inline-label" for="repush-prefix">私有仓库转推前缀 (自动记忆，例如 harbor.01.com/devops)</label>' +
            '<input type="text" id="repush-prefix" class="input-ctrl mono" value="' + esc(state.cliTargetPrefix) + '" oninput="onRepushPrefixChange(this.value)"></div>' +
        "</div>" +
        '<div id="signed-link-result">正在计算 HMAC-SHA256 签名...</div>';
      modal.classList.add("show");
      refreshSignedShareLink();
    } else {
      var isMember = ROLE === "member";
      document.getElementById("cli-modal-title").textContent = isMember
        ? "Linux 服务器免落盘直导命令 (绑定个人直导令牌)"
        : "Linux 服务器免落盘直导命令 (绑定当前卡密)";
      var params = new URLSearchParams();
      if (arch) params.set("platform", arch);
      if (isMember) {
        params.set("token", API_TOKEN);
      } else {
        params.set("code", GUEST_CODE);
      }
      var dlUrl = window.location.origin + "/image/" + img + ".tar?" + params.toString();
      var fname = img.replace(/[/:@]/g, "_") + (arch ? "_" + arch.replace(/\//g, "_") : "") + ".tar";
      state.cliData = {
        image: img,
        url: dlUrl,
        filename: fname,
        expires_text: isMember
          ? "绑定个人令牌，可在「个人中心」随时重置失效"
          : "随卡密有效期生效，同镜像重复拉取不重复扣次",
        curl_cmd: 'curl -fSL "' + dlUrl + '" -o "' + fname + '"',
        wget_cmd: 'wget -O "' + fname + '" "' + dlUrl + '"',
        docker_cmd: 'curl -fsSL "' + dlUrl + '" | docker load',
        ctr_cmd: 'curl -fsSL "' + dlUrl + '" | ctr -n k8s.io images import -'
      };
      body.innerHTML =
        '<div class="toolbar hidden" id="cli-prefix-wrap" style="margin-bottom:12px;">' +
          '<div class="tool-field tool-grow"><label class="inline-label" for="repush-prefix">私有仓库转推前缀 (自动记忆，例如 harbor.01.com/devops)</label>' +
            '<input type="text" id="repush-prefix" class="input-ctrl mono" value="' + esc(state.cliTargetPrefix) + '" oninput="onRepushPrefixChange(this.value)"></div>' +
        "</div>" +
        '<div id="signed-link-result"></div>';
      renderCliTerminalTabs();
      modal.classList.add("show");
    }
  };

  window.onRepushPrefixChange = function (val) {
    state.cliTargetPrefix = (val || "").trim().replace(/\/+$/, "");
    saveStoredPrefix(state.cliTargetPrefix);
    if (state.cliTab === "harbor") renderCliTerminalTabs();
  };

  window.setCliTab = function (tab) {
    state.cliTab = tab;
    renderCliTerminalTabs();
  };

  window.refreshSignedShareLink = async function () {
    var img = document.getElementById("query").value.trim();
    var arch = document.getElementById("arch").value;
    var expHours = parseInt(document.getElementById("share-exp").value || "24", 10);
    var box = document.getElementById("signed-link-result");
    try {
      var data = await apiFetch("/api/admin/share-link", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ image: img, platform: arch, expire_hours: expHours })
      });
      data.image = img;
      state.cliData = data;
      renderCliTerminalTabs();
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  function buildHarborRepushScript(d) {
    var srcImg = d.image || "nginx:latest";
    var targetImg = buildTargetRepoTag(srcImg, state.cliTargetPrefix);
    var isDigest = srcImg.indexOf("@sha256:") > 0;
    if (isDigest) {
      return [
        "# 1. 免落盘流式导入到本地 Docker 并精准捕获导入镜像标识",
        'LOADED_REF=$(curl -fsSL "' + d.url + '" | docker load | sed -n \'s/^Loaded image[^:]*: //p\' | tail -n 1)',
        "# 2. 重打私有仓库标签并推送",
        'docker tag "$LOADED_REF" "' + targetImg + '"',
        'docker push "' + targetImg + '"'
      ].join("\n");
    }
    return [
      "# 1. 免落盘流式导入到本地 Docker",
      'curl -fsSL "' + d.url + '" | docker load',
      "# 2. 重打私有仓库标签并推送",
      'docker tag "' + srcImg + '" "' + targetImg + '"',
      'docker push "' + targetImg + '"'
    ].join("\n");
  }

  function renderCliTerminalTabs() {
    var box = document.getElementById("signed-link-result");
    var d = state.cliData;
    if (!box || !d) return;
    var t = state.cliTab;
    var prefixWrap = document.getElementById("cli-prefix-wrap");
    if (prefixWrap) prefixWrap.classList.toggle("hidden", t !== "harbor");

    var cmdText = "";
    var copyLabel = "命令";
    if (t === "docker") {
      cmdText = d.docker_cmd + "\ndocker images | head -n 5";
      copyLabel = "Docker 直导命令";
    } else if (t === "ctr") {
      cmdText = d.ctr_cmd + "\nctr -n k8s.io images ls | tail -n 5";
      copyLabel = "Containerd 直导命令";
    } else if (t === "tar") {
      cmdText = "# 使用 curl 下载\n" + d.curl_cmd + "\n\n# 或使用 wget 下载\n" + d.wget_cmd;
      copyLabel = "Tar 下载命令";
    } else {
      cmdText = buildHarborRepushScript(d);
      copyLabel = "私有仓库转推脚本";
    }

    var linkBtnText = PERMS.sign_share_link ? "仅复制签名直链" : "仅复制下载直链";
    box.innerHTML =
      '<div class="term-tabs">' +
        '<button type="button" class="term-tab' + (t === "docker" ? " active" : "") + '" onclick="setCliTab(\'docker\')">Docker 免落盘直导</button>' +
        '<button type="button" class="term-tab' + (t === "ctr" ? " active" : "") + '" onclick="setCliTab(\'ctr\')">K8s Containerd 直导</button>' +
        '<button type="button" class="term-tab' + (t === "tar" ? " active" : "") + '" onclick="setCliTab(\'tar\')">离线 Tar 下载</button>' +
        '<button type="button" class="term-tab' + (t === "harbor" ? " active" : "") + '" onclick="setCliTab(\'harbor\')">转推私有仓库一条龙</button>' +
      "</div>" +
      '<pre class="term-box" id="cli-active-pre">' + esc(cmdText) + "</pre>" +
      '<div class="term-actions">' +
        '<span style="font-size:12px;color:#606266;">直链有效期: <strong>' + esc(d.expires_text || "-") + "</strong></span>" +
        '<div style="display:flex;gap:8px;flex-wrap:wrap;">' +
          '<button type="button" class="btn btn-sm" onclick="copyCurrentShareUrl()">' + linkBtnText + '</button>' +
          '<button type="button" class="btn btn-primary btn-sm" onclick="copyActiveCliCode(\'' + esc(copyLabel) + '\')">复制完整命令</button>' +
        "</div>" +
      "</div>";
  }

  window.copyCurrentShareUrl = function () {
    var label = PERMS.sign_share_link ? "签名直链" : "下载直链";
    if (state.cliData && state.cliData.url) copyText(state.cliData.url, label);
  };

  window.copyActiveCliCode = function (label) {
    var pre = document.getElementById("cli-active-pre");
    if (pre) copyText(pre.textContent, label);
  };

  window.closeCliModal = function () {
    document.getElementById("cli-modal").classList.remove("show");
  };

  // --- Multi-Image Batch Script Generator ---
  function updateBatchBadge() {
    var el = document.getElementById("batch-count");
    if (!el) return;
    var n = state.batchList.length;
    el.textContent = n;
    el.classList.toggle("has-items", n > 0);
  }

  function parseTextareaImages(txt) {
    var seen = {};
    var out = [];
    String(txt || "").split(/\r?\n/).forEach(function (line) {
      var s = line.trim();
      if (!s || s.charAt(0) === "#") return;
      if (!seen[s]) {
        seen[s] = true;
        out.push(s);
      }
    });
    return out;
  }

  window.addImageToBatch = function (img) {
    var s = (img || "").trim();
    if (!s) return;
    if (state.batchList.indexOf(s) >= 0) {
      showToast("镜像 " + s + " 已在批量清单中");
      return;
    }
    if (state.batchList.length >= 50) {
      showToast("批量清单最多支持 50 个镜像");
      return;
    }
    state.batchList.push(s);
    saveBatchList(state.batchList);
    updateBatchBadge();
    showToast("已加入批量清单 (" + state.batchList.length + ")");
  };

  window.addCurrentInputToBatch = function () {
    var q = (document.getElementById("query").value || "").trim();
    if (!q) {
      showToast("主搜索框当前为空");
      return;
    }
    addImageToBatch(q);
    var ta = document.getElementById("batch-images-ta");
    if (ta) ta.value = state.batchList.join("\n");
  };

  window.clearBatchList = function () {
    state.batchList = [];
    saveBatchList([]);
    updateBatchBadge();
    var ta = document.getElementById("batch-images-ta");
    if (ta) ta.value = "";
    var out = document.getElementById("batch-script-output");
    if (out) out.innerHTML = "";
    showToast("批量清单已清空");
  };

  window.syncBatchListFromTextarea = function () {
    var ta = document.getElementById("batch-images-ta");
    if (!ta) return;
    state.batchList = parseTextareaImages(ta.value);
    saveBatchList(state.batchList);
    updateBatchBadge();
  };

  window.onBatchOptionsChange = function () {
    var mode = (document.getElementById("batch-mode") || {}).value || "docker";
    var pw = document.getElementById("batch-prefix-wrap");
    if (pw) pw.classList.toggle("hidden", mode !== "harbor");
  };

  window.onBatchPrefixInput = function (v) {
    state.cliTargetPrefix = (v || "").trim().replace(/\/+$/, "");
    saveStoredPrefix(state.cliTargetPrefix);
  };

  window.openBatchModal = function () {
    var ta = document.getElementById("batch-images-ta");
    if (ta) ta.value = state.batchList.join("\n");
    var archSel = document.getElementById("batch-arch");
    var mainArch = (document.getElementById("arch") || {}).value || "";
    if (archSel && mainArch) archSel.value = mainArch;
    var pfx = document.getElementById("batch-prefix");
    if (pfx) pfx.value = state.cliTargetPrefix;
    onBatchOptionsChange();
    document.getElementById("batch-modal").classList.add("show");
  };

  window.closeBatchModal = function () {
    document.getElementById("batch-modal").classList.remove("show");
  };

  window.generateBatchScript = async function () {
    syncBatchListFromTextarea();
    var imgs = state.batchList;
    if (!imgs || imgs.length === 0) {
      showToast("请先在清单中填写至少 1 个镜像");
      return;
    }
    if (imgs.length > 50) {
      showToast("单次最多支持 50 个镜像");
      return;
    }

    var mode = document.getElementById("batch-mode").value;
    var arch = document.getElementById("batch-arch").value;
    var outBox = document.getElementById("batch-script-output");
    var btn = document.getElementById("btn-gen-batch");
    if (btn) btn.disabled = true;

    try {
      var items = [];
      var expText = "";
      if (PERMS.sign_share_link) {
        var expHours = parseInt((document.getElementById("batch-exp") || {}).value || "24", 10);
        var res = await apiFetch("/api/admin/share-links-batch", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ images: imgs, platform: arch, expire_hours: expHours })
        });
        items = res.items || [];
        expText = res.expires_text || "-";
      } else {
        var isMember = ROLE === "member";
        expText = isMember ? ("绑定个人令牌 (" + CURRENT_USER + ")") : ("绑定当前提货卡密 " + GUEST_CODE);
        items = imgs.map(function (img) {
          var params = new URLSearchParams();
          if (arch) params.set("platform", arch);
          if (isMember) params.set("token", API_TOKEN);
          else params.set("code", GUEST_CODE);
          return {
            image: img,
            url: window.location.origin + "/image/" + img + ".tar?" + params.toString(),
            filename: img.replace(/[/:@]/g, "_") + (arch ? "_" + arch.replace(/\//g, "_") : "") + ".tar"
          };
        });
      }

      var lines = [
        "#!/usr/bin/env bash",
        "set -euo pipefail",
        "# 共 " + items.length + " 个镜像 | 架构: " + (arch || "默认探测") + " | 鉴权: " + expText,
        ""
      ];
      items.forEach(function (it, idx) {
        lines.push('echo "[' + (idx + 1) + "/" + items.length + '] 正在处理 ' + it.image + '"');
        if (mode === "docker") {
          lines.push('curl -fsSL "' + it.url + '" | docker load');
        } else if (mode === "ctr") {
          lines.push('curl -fsSL "' + it.url + '" | ctr -n k8s.io images import -');
        } else if (mode === "tar") {
          lines.push('curl -fSL "' + it.url + '" -o "' + it.filename + '"');
        } else {
          var tgt = buildTargetRepoTag(it.image, state.cliTargetPrefix);
          if (it.image.indexOf("@sha256:") > 0) {
            lines.push('LOADED_REF=$(curl -fsSL "' + it.url + '" | docker load | sed -n \'s/^Loaded image[^:]*: //p\' | tail -n 1)');
            lines.push('docker tag "$LOADED_REF" "' + tgt + '"');
          } else {
            lines.push('curl -fsSL "' + it.url + '" | docker load');
            lines.push('docker tag "' + it.image + '" "' + tgt + '"');
          }
          lines.push('docker push "' + tgt + '"');
        }
        lines.push("");
      });
      lines.push('echo "全部 ' + items.length + ' 个镜像处理完成"');

      state.batchGeneratedScript = lines.join("\n");
      outBox.innerHTML =
        '<pre class="term-box" id="batch-script-pre">' + esc(state.batchGeneratedScript) + "</pre>" +
        '<div class="term-actions">' +
          '<span style="font-size:12px;color:#606266;">已生成 <strong>' + items.length + '</strong> 个镜像的执行脚本 (' + esc(expText) + ')</span>' +
          '<div style="display:flex;gap:8px;flex-wrap:wrap;">' +
            '<button type="button" class="btn btn-sm" onclick="downloadBatchShellFile()">下载 .sh 文件</button>' +
            '<button type="button" class="btn btn-primary btn-sm" onclick="copyBatchShellScript()">复制完整脚本</button>' +
          "</div>" +
        "</div>";
    } catch (err) {
      outBox.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  window.copyBatchShellScript = function () {
    if (state.batchGeneratedScript) copyText(state.batchGeneratedScript, "批量执行脚本");
  };

  window.downloadBatchShellFile = function () {
    if (!state.batchGeneratedScript) return;
    var blob = new Blob([state.batchGeneratedScript], { type: "text/x-shellscript;charset=utf-8" });
    var u = URL.createObjectURL(blob);
    var a = document.createElement("a");
    a.href = u;
    a.download = "pull_images_batch.sh";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(u); a.remove(); }, 800);
  };

  // --- Super Admin: Multi-User RBAC Management ---
  window.loadUsers = async function () {
    var box = document.getElementById("user-list-box");
    if (!box) return;
    try {
      state.usersRaw = await apiFetch("/api/admin/users");
      renderUsersTable();
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.setUserRoleFilter = function (rf) {
    state.userRoleFilter = rf;
    document.querySelectorAll("#user-role-chips .filter-chip").forEach(function (el) {
      el.classList.toggle("active", el.getAttribute("data-rf") === rf);
    });
    renderUsersTable();
  };

  function isUserExpired(u, nowMs) {
    return !!(u.expires_at && new Date(u.expires_at).getTime() < nowMs);
  }

  window.renderUsersTable = function () {
    var box = document.getElementById("user-list-box");
    if (!box) return;
    var nowMs = Date.now();
    var all = state.usersRaw || [];

    var counts = { all: all.length, super_admin: 0, operator: 0, member: 0, disabled: 0 };
    all.forEach(function (u) {
      if (counts[u.role] !== undefined) counts[u.role]++;
      if (!u.enabled || isUserExpired(u, nowMs)) counts.disabled++;
    });
    ["all", "super_admin", "operator", "member", "disabled"].forEach(function (k) {
      var el = document.getElementById("cnt-usr-" + k);
      if (el) el.textContent = counts[k];
    });

    var kw = ((document.getElementById("user-search") || {}).value || "").trim().toLowerCase();
    var filtered = all.filter(function (u) {
      var inactive = !u.enabled || isUserExpired(u, nowMs);
      if (state.userRoleFilter === "disabled" && !inactive) return false;
      if (state.userRoleFilter !== "all" && state.userRoleFilter !== "disabled" && u.role !== state.userRoleFilter) return false;
      if (kw) {
        var hay = (u.username + " " + (u.note || "") + " " + roleText(u.role)).toLowerCase();
        if (hay.indexOf(kw) < 0) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      box.innerHTML = '<div class="empty-box" style="margin:12px;">当前筛选条件下暂无用户账号</div>';
      return;
    }

    var rows = filtered.map(function (u) {
      var expired = isUserExpired(u, nowMs);
      var stHtml = !u.enabled
        ? '<span class="tag tag-gray">已禁用</span>'
        : (expired ? '<span class="tag tag-red">已过期</span>' : '<span class="tag tag-green">正常</span>');
      var quotaTxt = (u.role === "member" && u.quota_limit > 0)
        ? (u.quota_used + " / " + u.quota_limit)
        : (u.quota_used + " / 不限");
      var expText = u.expires_at ? fmtTime(u.expires_at) : "永久有效";
      var isSelf = u.username.toLowerCase() === CURRENT_USER.toLowerCase();
      var selfTag = isSelf ? ' <span class="tag tag-orange">当前登录</span>' : "";
      var toggleLabel = u.enabled ? "禁用" : "启用";
      var toggleCls = u.enabled ? "btn btn-sm" : "btn btn-success btn-sm";

      return "<tr>" +
        '<td class="mono" style="font-weight:700;color:#1890FF;">' + esc(u.username) + selfTag + "</td>" +
        "<td>" + roleBadge(u.role) + "</td>" +
        "<td>" + stHtml + "</td>" +
        "<td>" + esc(quotaTxt) + "</td>" +
        "<td>" + esc(expText) + "</td>" +
        '<td style="white-space:nowrap;">' + (u.last_login_at ? fmtTime(u.last_login_at) : "从未登录") + "</td>" +
        "<td>" + esc(u.note || "-") + "</td>" +
        '<td style="white-space:nowrap;">' +
          '<button type="button" class="btn btn-primary btn-sm" data-id="' + esc(u.id) + '" onclick="openEditUserModal(this.getAttribute(\'data-id\'))">编辑</button> ' +
          (isSelf ? "" :
            '<button type="button" class="' + toggleCls + '" data-id="' + esc(u.id) + '" onclick="toggleUserEnabled(this.getAttribute(\'data-id\'))">' + toggleLabel + '</button> ' +
            '<button type="button" class="btn btn-sm" data-id="' + esc(u.id) + '" data-name="' + esc(u.username) + '" onclick="kickUser(this.getAttribute(\'data-id\'), this.getAttribute(\'data-name\'))">下线</button> ' +
            '<button type="button" class="btn btn-danger btn-sm" data-id="' + esc(u.id) + '" data-name="' + esc(u.username) + '" onclick="deleteUser(this.getAttribute(\'data-id\'), this.getAttribute(\'data-name\'))">删除</button>'
          ) +
        "</td></tr>";
    }).join("");

    box.innerHTML =
      '<table class="grid-table">' +
      "<thead><tr><th>用户名</th><th>角色</th><th>状态</th><th>拉取 / 限额</th><th>有效期</th><th>最近登录</th><th>备注</th><th style='width:245px;'>操作</th></tr></thead>" +
      "<tbody>" + rows + "</tbody></table>";
  };

  window.createUser = async function () {
    var username = document.getElementById("new-user-name").value.trim();
    var password = document.getElementById("new-user-pass").value;
    var role = document.getElementById("new-user-role").value;
    var quotaLimit = parseInt(document.getElementById("new-user-quota").value || "0", 10);
    var expireHours = parseInt(document.getElementById("new-user-expire").value || "0", 10);
    var note = document.getElementById("new-user-note").value.trim();

    if (!username || password.length < 6) {
      showToast("请填写有效用户名及至少 6 位初始密码");
      return;
    }
    var btn = document.getElementById("btn-create-user");
    if (btn) btn.disabled = true;
    try {
      await apiFetch("/api/admin/users", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          username: username,
          password: password,
          role: role,
          quota_limit: quotaLimit,
          expire_hours: expireHours,
          note: note
        })
      });
      document.getElementById("new-user-name").value = "";
      document.getElementById("new-user-pass").value = "";
      document.getElementById("new-user-note").value = "";
      showToast("用户 " + username + " 创建成功");
      loadUsers();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  window.openEditUserModal = function (idStr) {
    var id = parseInt(idStr, 10);
    var u = (state.usersRaw || []).find(function (x) { return x.id === id; });
    if (!u) return;
    document.getElementById("edit-usr-id").value = u.id;
    document.getElementById("edit-usr-name").value = u.username;
    document.getElementById("edit-usr-role").value = u.role;
    document.getElementById("edit-usr-enabled").value = u.enabled ? "1" : "0";
    document.getElementById("edit-usr-quota").value = u.quota_limit || 0;
    document.getElementById("edit-usr-expire-action").value = "keep";
    document.getElementById("edit-usr-reset-used").checked = false;
    document.getElementById("edit-usr-pass").value = "";
    document.getElementById("edit-usr-note").value = u.note || "";
    document.getElementById("edit-user-modal").classList.add("show");
  };

  window.closeEditUserModal = function () {
    document.getElementById("edit-user-modal").classList.remove("show");
  };

  window.saveUserEdit = async function () {
    var id = parseInt(document.getElementById("edit-usr-id").value, 10);
    var role = document.getElementById("edit-usr-role").value;
    var enabled = document.getElementById("edit-usr-enabled").value === "1";
    var quotaLimit = parseInt(document.getElementById("edit-usr-quota").value || "0", 10);
    var resetUsed = document.getElementById("edit-usr-reset-used").checked;
    var expAction = document.getElementById("edit-usr-expire-action").value || "keep";
    var password = document.getElementById("edit-usr-pass").value;
    var note = document.getElementById("edit-usr-note").value.trim();

    var expireMode = "keep";
    var expireHours = 0;
    if (expAction === "never") {
      expireMode = "never";
    } else if (expAction.indexOf("extend:") === 0) {
      expireMode = "extend";
      expireHours = parseInt(expAction.split(":")[1] || "24", 10);
    }

    try {
      await apiFetch("/api/admin/users", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: id,
          role: role,
          enabled: enabled,
          quota_limit: quotaLimit,
          reset_used: resetUsed,
          expire_mode: expireMode,
          expire_hours: expireHours,
          note: note,
          password: password
        })
      });
      closeEditUserModal();
      showToast("用户权限与配置已保存");
      loadUsers();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.toggleUserEnabled = async function (idStr) {
    var id = parseInt(idStr, 10);
    var u = (state.usersRaw || []).find(function (x) { return x.id === id; });
    if (!u) return;
    var nextState = !u.enabled;
    var tip = nextState
      ? ("确定启用用户 " + u.username + " 吗？")
      : ("确定禁用用户 " + u.username + " 吗？禁用后在线会话与个人令牌将立即失效。");
    if (!confirm(tip)) return;
    try {
      await apiFetch("/api/admin/users", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: u.id,
          role: u.role,
          enabled: nextState,
          quota_limit: u.quota_limit,
          reset_used: false,
          expire_mode: "keep",
          expire_hours: 0,
          note: u.note || "",
          password: ""
        })
      });
      showToast("用户 " + u.username + (nextState ? " 已启用" : " 已禁用"));
      loadUsers();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.kickUser = async function (idStr, name) {
    if (!confirm("确定强制下线用户 " + name + " 的所有在线会话吗？")) return;
    try {
      await apiFetch("/api/admin/users/kick?id=" + encodeURIComponent(idStr), { method: "POST" });
      showToast("已强制下线用户 " + name);
    } catch (err) {
      showToast(err.message);
    }
  };

  window.deleteUser = async function (idStr, name) {
    if (!confirm("确定永久删除用户 " + name + " 吗？其会话与个人直导令牌将全部失效。")) return;
    try {
      await apiFetch("/api/admin/users?id=" + encodeURIComponent(idStr), { method: "DELETE" });
      showToast("用户 " + name + " 已删除");
      loadUsers();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  // --- Member Personal Logs ---
  window.loadMyLogs = async function () {
    var box = document.getElementById("my-logs-box");
    if (!box) return;
    try {
      state.myLogsRaw = await apiFetch("/api/my/logs?limit=80") || [];
      renderMyLogsTable();
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.setMyLogStatusFilter = function (st) {
    state.myLogStatusFilter = st;
    document.querySelectorAll("#mylog-status-chips .filter-chip").forEach(function (el) {
      el.classList.toggle("active", el.getAttribute("data-st") === st);
    });
    renderMyLogsTable();
  };

  window.renderMyLogsTable = function () {
    var box = document.getElementById("my-logs-box");
    if (!box) return;
    var kw = ((document.getElementById("mylog-search") || {}).value || "").trim().toLowerCase();
    var filtered = (state.myLogsRaw || []).filter(function (l) {
      if (state.myLogStatusFilter !== "all" && l.status !== state.myLogStatusFilter) return false;
      if (kw) {
        var hay = (l.image + " " + (l.platform || "") + " " + (l.error_msg || "")).toLowerCase();
        if (hay.indexOf(kw) < 0) return false;
      }
      return true;
    });
    if (filtered.length === 0) {
      box.innerHTML = '<div class="empty-box" style="margin:12px;">暂无匹配的个人下载记录</div>';
      return;
    }
    var rows = filtered.map(function (l) {
      var stInfo = STATUS_LABELS[l.status] || { text: l.status || "-", cls: "tag-gray" };
      return "<tr>" +
        '<td style="white-space:nowrap;">' + fmtTime(l.created_at) + "</td>" +
        "<td>" + esc(roleText(l.actor_role)) + "</td>" +
        '<td class="mono">' + esc(l.image) + (l.platform ? " [" + esc(l.platform) + "]" : "") + "</td>" +
        "<td>" + fmtBytes(l.bytes_sent) + "</td>" +
        "<td>" + esc((l.duration_ms / 1000).toFixed(1)) + " s</td>" +
        '<td><span class="tag ' + stInfo.cls + '">' + esc(stInfo.text) + "</span></td>" +
        "<td>" + esc(l.error_msg || "-") + "</td>" +
      "</tr>";
    }).join("");
    box.innerHTML =
      '<table class="grid-table"><thead><tr><th>时间</th><th>方式</th><th>镜像与架构</th><th>传输字节</th><th>耗时</th><th>结果</th><th>说明</th></tr></thead><tbody>' + rows + "</tbody></table>";
  };

  // --- Personal Account Center (All User Roles) ---
  window.loadAccountProfile = async function () {
    var metaBox = document.getElementById("account-meta-box");
    var tokInput = document.getElementById("account-api-token");
    try {
      var me = await apiFetch("/api/me");
      if (me.api_token) {
        API_TOKEN = me.api_token;
        if (tokInput) tokInput.value = me.api_token;
      }
      if (metaBox) {
        var quotaTxt = (me.role === "member" && me.quota_limit > 0)
          ? (me.quota_used + " / " + me.quota_limit + " 次 (剩余 " + me.remaining + " 次)")
          : ("已拉取 " + (me.quota_used || 0) + " 次 (不限额度)");
        var expTxt = me.expires_at ? fmtTime(me.expires_at) : "永久有效";
        metaBox.innerHTML =
          '<div class="account-meta-item"><div class="account-meta-label">登录用户名</div><div class="account-meta-val mono">' + esc(me.username || CURRENT_USER) + "</div></div>" +
          '<div class="account-meta-item"><div class="account-meta-label">当前角色权限</div><div class="account-meta-val">' + roleBadge(me.role) + "</div></div>" +
          '<div class="account-meta-item"><div class="account-meta-label">拉取配额状态</div><div class="account-meta-val">' + esc(quotaTxt) + "</div></div>" +
          '<div class="account-meta-item"><div class="account-meta-label">账号有效期</div><div class="account-meta-val">' + esc(expTxt) + "</div></div>";
      }
    } catch (err) {
      if (metaBox) metaBox.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.toggleAccountTokenVisible = function () {
    var inp = document.getElementById("account-api-token");
    var btn = document.getElementById("btn-toggle-token");
    if (!inp || !btn) return;
    var isHidden = inp.type === "password";
    inp.type = isHidden ? "text" : "password";
    btn.textContent = isHidden ? "隐藏" : "显示";
  };

  window.copyAccountToken = function () {
    if (API_TOKEN) copyText(API_TOKEN, "个人直导令牌");
  };

  window.rotateMyApiToken = async function () {
    if (!confirm("确定重置您的个人直导令牌吗？旧令牌生成的命令行脚本将立即失效。")) return;
    try {
      var res = await apiFetch("/api/account/token/rotate", { method: "POST" });
      if (res.api_token) {
        API_TOKEN = res.api_token;
        var inp = document.getElementById("account-api-token");
        if (inp) inp.value = API_TOKEN;
      }
      showToast("个人直导令牌已重置生效");
    } catch (err) {
      showToast(err.message);
    }
  };

  window.changeOwnPassword = async function (e) {
    e.preventDefault();
    var oldPass = document.getElementById("acc-old-pass").value;
    var newPass = document.getElementById("acc-new-pass").value;
    var confirmPass = document.getElementById("acc-confirm-pass").value;
    if (newPass.length < 6) {
      showToast("新密码长度至少 6 位");
      return;
    }
    if (newPass !== confirmPass) {
      showToast("两次输入的新密码不一致");
      return;
    }
    try {
      await apiFetch("/api/account/password", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ old_password: oldPass, new_password: newPass })
      });
      showToast("密码已更新，即将跳转重新登录");
      setTimeout(function () { window.location.href = "/login"; }, 900);
    } catch (err) {
      showToast(err.message);
    }
  };

  // --- Admin/Operator Token Management ---
  window.loadTokens = async function () {
    var box = document.getElementById("token-list");
    if (!box) return;
    try {
      state.tokensRaw = await apiFetch("/api/admin/tokens");
      renderTokenTable();
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.setTokenFilter = function (st) {
    state.tokenStatusFilter = st;
    document.querySelectorAll("#token-status-chips .filter-chip").forEach(function (el) {
      el.classList.toggle("active", el.getAttribute("data-st") === st);
    });
    renderTokenTable();
  };

  function getTokenStatusKey(t, nowMs) {
    if (t.expires_at && new Date(t.expires_at).getTime() < nowMs) return "expired";
    if (t.used >= t.downloads) return "exhausted";
    return "active";
  }

  window.renderTokenTable = function () {
    var box = document.getElementById("token-list");
    if (!box) return;
    var nowMs = Date.now();
    var all = state.tokensRaw || [];

    var counts = { all: all.length, active: 0, exhausted: 0, expired: 0 };
    all.forEach(function (t) { counts[getTokenStatusKey(t, nowMs)]++; });
    ["all", "active", "exhausted", "expired"].forEach(function (k) {
      var el = document.getElementById("cnt-tok-" + k);
      if (el) el.textContent = counts[k];
    });

    var kw = ((document.getElementById("token-search") || {}).value || "").trim().toLowerCase();
    var filtered = all.filter(function (t) {
      var stKey = getTokenStatusKey(t, nowMs);
      if (state.tokenStatusFilter !== "all" && stKey !== state.tokenStatusFilter) return false;
      if (kw) {
        var hay = (t.code + " " + (t.note || "") + " " + (t.images || []).join(" ")).toLowerCase();
        if (hay.indexOf(kw) < 0) return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      box.innerHTML = '<div class="empty-box" style="margin:12px;">当前筛选条件下暂无提货卡密</div>';
      return;
    }

    var rows = filtered.map(function (t) {
      var stKey = getTokenStatusKey(t, nowMs);
      var stHtml = stKey === "expired"
        ? '<span class="tag tag-red">已过期</span>'
        : (stKey === "exhausted" ? '<span class="tag tag-gray">已耗尽</span>' : '<span class="tag tag-green">生效中</span>');
      var loginLink = window.location.origin + "/login?code=" + encodeURIComponent(t.code);
      var expText = t.expires_at ? fmtTime(t.expires_at) : "永久有效";
      var handoff = "镜像下载站: " + loginLink + "\n提货卡密: " + t.code + "\n剩余次数: " + Math.max(0, t.downloads - t.used) + "/" + t.downloads + " 次\n有效期: " + expText;
      var imgs = (t.images && t.images.length) ? t.images.join(", ") : "-";

      return "<tr>" +
        '<td><button type="button" class="code-copy-btn" data-code="' + esc(t.code) + '" onclick="copyDirectText(this.getAttribute(\'data-code\'), \'卡密编号\')" title="点击复制卡密编号">' + esc(t.code) + "</button></td>" +
        "<td>" + stHtml + "</td>" +
        "<td>" + esc(t.used) + " / " + esc(t.downloads) + "</td>" +
        "<td>" + esc(expText) + "</td>" +
        "<td>" + esc(t.note || "-") + "</td>" +
        '<td class="mono" style="max-width:210px;word-break:break-all;font-size:11.5px;">' + esc(imgs) + "</td>" +
        '<td style="white-space:nowrap;">' +
          '<button type="button" class="btn btn-primary btn-sm" data-txt="' + esc(handoff) + '" onclick="copyDirectText(this.getAttribute(\'data-txt\'), \'交付话术\')">复制话术</button> ' +
          '<button type="button" class="btn btn-sm" data-code="' + esc(t.code) + '" data-dl="' + esc(t.downloads) + '" data-note="' + esc(t.note || "") + '" onclick="openEditTokenModal(this)">编辑/续期</button> ' +
          '<button type="button" class="btn btn-danger btn-sm" data-code="' + esc(t.code) + '" onclick="deleteToken(this.getAttribute(\'data-code\'))">作废</button>' +
        "</td></tr>";
    }).join("");

    box.innerHTML =
      '<table class="grid-table">' +
      "<thead><tr><th>卡密编号 (点击复制)</th><th>状态</th><th>已用 / 总额度</th><th>过期时间</th><th>备注</th><th>已拉取镜像记录</th><th style='width:235px;'>操作</th></tr></thead>" +
      "<tbody>" + rows + "</tbody></table>";
  };

  window.exportTokensCsv = function () {
    var list = state.tokensRaw || [];
    if (list.length === 0) {
      showToast("当前没有可导出的卡密数据");
      return;
    }
    var nowMs = Date.now();
    var csvEsc = function (v) {
      var s = String(v === null || v === undefined ? "" : v);
      return '"' + s.replace(/"/g, '""') + '"';
    };
    var rows = [["卡密编号", "状态", "已用次数", "总额度", "过期时间", "备注", "提货链接", "已解锁镜像"].map(csvEsc).join(",")];
    list.forEach(function (t) {
      var stKey = getTokenStatusKey(t, nowMs);
      var stLabel = stKey === "expired" ? "已过期" : (stKey === "exhausted" ? "已耗尽" : "生效中");
      var expText = t.expires_at ? fmtTime(t.expires_at) : "永久有效";
      var link = window.location.origin + "/login?code=" + encodeURIComponent(t.code);
      rows.push([t.code, stLabel, t.used, t.downloads, expText, t.note || "", link, (t.images || []).join("; ")].map(csvEsc).join(","));
    });
    var blob = new Blob(["\uFEFF" + rows.join("\r\n")], { type: "text/csv;charset=utf-8" });
    var u = URL.createObjectURL(blob);
    var a = document.createElement("a");
    var d = new Date();
    var pad = function (n) { return n < 10 ? "0" + n : "" + n; };
    a.href = u;
    a.download = "tokens_" + d.getFullYear() + pad(d.getMonth() + 1) + pad(d.getDate()) + ".csv";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(u); a.remove(); }, 800);
    showToast("已导出 " + list.length + " 条卡密记录");
  };

  window.copyDirectText = function (txt, label) { copyText(txt, label); };

  window.copyBatchExport = function () {
    var el = document.getElementById("batch-export-ta");
    if (el) copyText(el.value, "批量卡密");
  };

  window.createTokenBatch = async function () {
    var count = parseInt(document.getElementById("token-count").value || "1", 10);
    var limit = parseInt(document.getElementById("token-limit").value || "1", 10);
    var expireHours = parseInt(document.getElementById("token-expire").value || "0", 10);
    var note = document.getElementById("token-note").value.trim();
    try {
      var res = await apiFetch("/api/admin/tokens", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ count: count, limit: limit, expire_hours: expireHours, note: note })
      });
      showToast("成功生成 " + res.count + " 张提货卡密");
      if (res.tokens && res.tokens.length > 0) {
        var lines = res.tokens.map(function (t) {
          return t.code + "  " + window.location.origin + "/login?code=" + t.code + "  (次数: " + t.downloads + ")";
        }).join("\n");
        var box = document.getElementById("batch-result-box");
        box.classList.remove("hidden");
        box.innerHTML =
          '<div class="alert alert-success" style="margin-bottom:8px;display:flex;justify-content:space-between;align-items:center;">' +
            '<span>本次生成 ' + res.tokens.length + ' 张卡密，可直接复制分发</span>' +
            '<button type="button" class="btn btn-primary btn-sm" onclick="copyBatchExport()">一键复制全部</button>' +
          "</div>" +
          '<textarea id="batch-export-ta" class="batch-textarea" readonly>' + esc(lines) + "</textarea>";
      }
      loadTokens();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.cleanupInactiveTokens = async function () {
    if (!confirm("确定一键清理所有【已耗尽】与【已过期】的失效卡密吗？生效中的卡密不会受影响。")) return;
    try {
      var res = await apiFetch("/api/admin/tokens/cleanup", { method: "POST" });
      showToast("清理完成，共移除 " + (res.deleted || 0) + " 张失效卡密");
      loadTokens();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.openEditTokenModal = function (btn) {
    document.getElementById("edit-tok-code").value = btn.getAttribute("data-code");
    document.getElementById("edit-tok-limit").value = btn.getAttribute("data-dl");
    document.getElementById("edit-tok-note").value = btn.getAttribute("data-note") || "";
    var expSel = document.getElementById("edit-tok-expire-action");
    if (expSel) expSel.value = "keep";
    document.getElementById("edit-token-modal").classList.add("show");
  };

  window.closeEditTokenModal = function () {
    document.getElementById("edit-token-modal").classList.remove("show");
  };

  window.saveTokenEdit = async function () {
    var code = document.getElementById("edit-tok-code").value;
    var downloads = parseInt(document.getElementById("edit-tok-limit").value || "1", 10);
    var note = document.getElementById("edit-tok-note").value.trim();
    var expAction = (document.getElementById("edit-tok-expire-action") || {}).value || "keep";
    var expireMode = "keep";
    var expireHours = 0;
    if (expAction === "never") {
      expireMode = "never";
    } else if (expAction.indexOf("extend:") === 0) {
      expireMode = "extend";
      expireHours = parseInt(expAction.split(":")[1] || "24", 10);
    }
    try {
      await apiFetch("/api/admin/tokens", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          code: code,
          downloads: downloads,
          note: note,
          expire_mode: expireMode,
          expire_hours: expireHours
        })
      });
      closeEditTokenModal();
      showToast("卡密 " + code + " 已更新并持久化");
      loadTokens();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.deleteToken = async function (code) {
    if (!confirm("确定永久作废提货码 " + code + " 吗？在线访客会话也将立即失效。")) return;
    try {
      await apiFetch("/api/admin/tokens?code=" + encodeURIComponent(code), { method: "DELETE" });
      showToast("卡密 " + code + " 已从数据库彻底作废");
      loadTokens();
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  // --- Global Audit Logs & Active Streams (Super Admin + Operator) ---
  window.setLogStatusFilter = function (st) {
    state.logStatusFilter = st;
    document.querySelectorAll("#log-status-chips .filter-chip").forEach(function (el) {
      el.classList.toggle("active", el.getAttribute("data-st") === st);
    });
    renderLogsTable();
  };

  window.renderLogsTable = function () {
    var lBox = document.getElementById("download-logs-box");
    if (!lBox) return;
    var kw = ((document.getElementById("log-search") || {}).value || "").trim().toLowerCase();
    var filtered = (state.logsRaw || []).filter(function (l) {
      if (state.logStatusFilter !== "all" && l.status !== state.logStatusFilter) return false;
      if (kw) {
        var hay = (l.image + " " + l.actor_id + " " + l.client_ip + " " + (l.platform || "") + " " + (l.error_msg || "")).toLowerCase();
        if (hay.indexOf(kw) < 0) return false;
      }
      return true;
    });
    if (filtered.length === 0) {
      lBox.innerHTML = '<div class="empty-box" style="margin:12px;">当前筛选条件下暂无审计记录</div>';
      return;
    }
    var lRows = filtered.map(function (l) {
      var stInfo = STATUS_LABELS[l.status] || { text: l.status || "-", cls: "tag-gray" };
      return "<tr>" +
        '<td style="white-space:nowrap;">' + fmtTime(l.created_at) + "</td>" +
        "<td>" + esc(roleText(l.actor_role)) + ' / <span class="mono">' + esc(l.actor_id) + "</span></td>" +
        '<td class="mono">' + esc(l.client_ip) + "</td>" +
        '<td class="mono">' + esc(l.image) + (l.platform ? " [" + esc(l.platform) + "]" : "") + "</td>" +
        "<td>" + fmtBytes(l.bytes_sent) + "</td>" +
        "<td>" + esc((l.duration_ms / 1000).toFixed(1)) + " s</td>" +
        '<td><span class="tag ' + stInfo.cls + '">' + esc(stInfo.text) + "</span></td>" +
        "<td>" + esc(l.error_msg || "-") + "</td>" +
      "</tr>";
    }).join("");
    lBox.innerHTML =
      '<table class="grid-table"><thead><tr><th>时间</th><th>调用方</th><th>来源IP</th><th>镜像与架构</th><th>传输字节</th><th>耗时</th><th>结果</th><th>说明</th></tr></thead><tbody>' + lRows + "</tbody></table>";
  };

  window.exportLogsCsv = function () {
    var kw = ((document.getElementById("log-search") || {}).value || "").trim().toLowerCase();
    var list = (state.logsRaw || []).filter(function (l) {
      if (state.logStatusFilter !== "all" && l.status !== state.logStatusFilter) return false;
      if (kw) {
        var hay = (l.image + " " + l.actor_id + " " + l.client_ip + " " + (l.platform || "") + " " + (l.error_msg || "")).toLowerCase();
        if (hay.indexOf(kw) < 0) return false;
      }
      return true;
    });
    if (list.length === 0) {
      showToast("当前筛选条件下没有可导出的审计流水");
      return;
    }
    var csvEsc = function (v) { return '"' + String(v === null || v === undefined ? "" : v).replace(/"/g, '""') + '"'; };
    var rows = [["时间", "调用角色", "调用账号/卡密", "来源IP", "镜像", "架构", "传输字节", "耗时(秒)", "结果", "说明"].map(csvEsc).join(",")];
    list.forEach(function (l) {
      var stInfo = STATUS_LABELS[l.status] || { text: l.status || "-" };
      rows.push([
        fmtTime(l.created_at), roleText(l.actor_role), l.actor_id, l.client_ip,
        l.image, l.platform || "", l.bytes_sent, (l.duration_ms / 1000).toFixed(1),
        stInfo.text, l.error_msg || ""
      ].map(csvEsc).join(","));
    });
    var blob = new Blob(["\uFEFF" + rows.join("\r\n")], { type: "text/csv;charset=utf-8" });
    var u = URL.createObjectURL(blob);
    var a = document.createElement("a");
    var d = new Date();
    var pad = function (n) { return n < 10 ? "0" + n : "" + n; };
    a.href = u;
    a.download = "audit_logs_" + d.getFullYear() + pad(d.getMonth() + 1) + pad(d.getDate()) + ".csv";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { URL.revokeObjectURL(u); a.remove(); }, 800);
    showToast("已导出 " + list.length + " 条审计记录");
  };

  window.loadLogsAndStreams = async function () {
    var sBox = document.getElementById("active-streams-box");
    if (!sBox) return;
    try {
      var streams = await apiFetch("/api/admin/streams");
      if (!streams || streams.length === 0) {
        sBox.innerHTML = '<div class="empty-box" style="padding:20px;">当前无活跃下载流，系统负载空闲</div>';
      } else {
        var sRows = streams.map(function (st) {
          return "<tr>" +
            '<td class="mono">' + esc(st.id) + "</td>" +
            "<td>" + esc(roleText(st.actor_role)) + " (" + esc(st.actor_id) + ")</td>" +
            '<td class="mono">' + esc(st.client_ip) + "</td>" +
            '<td class="mono">' + esc(st.image) + (st.platform ? " [" + esc(st.platform) + "]" : "") + "</td>" +
            "<td>" + fmtBytes(st.bytes_sent) + "</td>" +
            "<td>" + fmtTime(st.started_at) + "</td>" +
            '<td><button type="button" class="btn btn-danger btn-sm" data-id="' + esc(st.id) + '" onclick="killStream(this.getAttribute(\'data-id\'))">强杀中止</button></td>' +
          "</tr>";
        }).join("");
        sBox.innerHTML =
          '<table class="grid-table"><thead><tr><th>流ID</th><th>身份</th><th>客户端IP</th><th>目标镜像</th><th>已传输</th><th>开始时间</th><th>操作</th></tr></thead><tbody>' + sRows + "</tbody></table>";
      }

      state.logsRaw = await apiFetch("/api/admin/logs?limit=80") || [];
      renderLogsTable();
      loadAdminStats();
    } catch (err) {
      sBox.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.killStream = async function (id) {
    if (!confirm("确定立即终止下载流 " + id + " 吗？")) return;
    try {
      await apiFetch("/api/admin/streams/kill?id=" + encodeURIComponent(id), { method: "POST" });
      showToast("已下发强杀指令，子进程正在回收");
      setTimeout(function () {
        pollActiveStreamsOnce();
        var v = document.getElementById("view-logs");
        if (v && v.style.display === "block") loadLogsAndStreams();
      }, 600);
    } catch (err) {
      showToast(err.message);
    }
  };

  // --- Super Admin Config, VPS Health, Upstream Registry Creds & DB Backup ---
  function fmtUptime(sec) {
    sec = Number(sec || 0);
    var d = Math.floor(sec / 86400);
    var h = Math.floor((sec % 86400) / 3600);
    var m = Math.floor((sec % 3600) / 60);
    if (d > 0) return d + " 天 " + h + " 小时 " + m + " 分钟";
    if (h > 0) return h + " 小时 " + m + " 分钟";
    return Math.max(1, m) + " 分钟";
  }

  window.loadSystemHealth = async function (forceRefresh) {
    var box = document.getElementById("system-health-box");
    if (!box) return;
    try {
      var h = await apiFetch("/api/admin/system-health" + (forceRefresh ? "?refresh=1" : ""));
      var rl = h.docker_hub_limit || {};
      var rlVal = "探测失败";
      var rlSub = rl.error || "网络超时";
      var rlWarn = false;
      if (!rl.error) {
        if (rl.limit < 0) {
          rlVal = "无限制 (已认证)";
          rlSub = "Docker Hub 已绑定账号凭据";
        } else {
          rlVal = rl.remaining + " / " + rl.limit;
          var winMin = Math.round((rl.window_sec || 3600) / 60);
          rlSub = (rl.authenticated ? "已认证凭据" : "匿名 IP 限额") + " | 周期 " + winMin + " 分钟";
          if (rl.limit > 0 && rl.remaining <= Math.max(15, Math.floor(rl.limit * 0.2))) rlWarn = true;
        }
      }
      var cm = h.cache || {};
      var totalReq = (cm.total_hits || 0) + (cm.total_misses || 0);
      var hitRate = totalReq > 0 ? ((cm.total_hits * 100) / totalReq).toFixed(1) + "%" : "0%";

      box.innerHTML =
        '<div class="health-grid">' +
          '<div class="health-tile' + (rlWarn ? " health-warn" : "") + '">' +
            '<div class="health-label">Docker Hub 剩余拉取额度</div>' +
            '<div class="health-val">' + esc(rlVal) + "</div>" +
            '<div class="health-sub">' + esc(rlSub) + "</div>" +
          "</div>" +
          '<div class="health-tile' + (h.disk_low_warn ? " health-warn" : "") + '">' +
            '<div class="health-label">宿主机可用磁盘 / 使用率</div>' +
            '<div class="health-val">' + esc(h.disk_free_human || "-") + " (" + esc(h.disk_used_pct || 0) + "%)</div>" +
            '<div class="health-sub">总容量 ' + esc(h.disk_total_human || "-") + "</div>" +
          "</div>" +
          '<div class="health-tile">' +
            '<div class="health-label">服务内存占用 (RSS)</div>' +
            '<div class="health-val">' + esc(h.mem_rss_human || "-") + "</div>" +
            '<div class="health-sub">Go 堆内存 ' + esc(h.mem_heap_human || "-") + " | 协程 " + esc(h.goroutines || 0) + "</div>" +
          "</div>" +
          '<div class="health-tile">' +
            '<div class="health-label">SQLite 数据库 / WAL 体积</div>' +
            '<div class="health-val">' + esc(h.db_size_human || "-") + "</div>" +
            '<div class="health-sub">WAL 日志 ' + esc(h.wal_size_human || "0 B") + " (每 30 分钟自动回收)</div>" +
          "</div>" +
          '<div class="health-tile">' +
            '<div class="health-label">内存清单/标签缓存命中率</div>' +
            '<div class="health-val">' + esc(hitRate) + "</div>" +
            '<div class="health-sub">清单 ' + esc(cm.inspect_entries || 0) + " 条 | 标签 " + esc(cm.tags_entries || 0) + " 条</div>" +
          "</div>" +
          '<div class="health-tile">' +
            '<div class="health-label">本次持续运行时长</div>' +
            '<div class="health-val">' + esc(fmtUptime(h.uptime_sec)) + "</div>" +
            '<div class="health-sub">当前活跃下载流 ' + esc(h.active_streams || 0) + " 路</div>" +
          "</div>" +
        "</div>";
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.clearRegistryCache = async function () {
    try {
      var res = await apiFetch("/api/admin/cache/clear", { method: "POST" });
      showToast(res.message || "缓存已清空");
      loadSystemHealth(false);
    } catch (err) {
      showToast(err.message);
    }
  };

  window.downloadDbBackup = function () {
    var a = document.createElement("a");
    a.href = "/api/admin/db-backup";
    a.style.display = "none";
    document.body.appendChild(a);
    a.click();
    setTimeout(function () { a.remove(); }, 1000);
    showToast("正在生成并下载 SQLite 一致性快照...");
  };

  window.loadRegistryCreds = async function () {
    var box = document.getElementById("registry-creds-box");
    if (!box) return;
    try {
      var list = await apiFetch("/api/admin/registry-creds") || [];
      if (list.length === 0) {
        box.innerHTML = '<div class="empty-box" style="padding:18px;">尚未配置上游仓库认证凭据（当前以匿名方式拉取公网镜像；建议配置 index.docker.io 账号以提升限流额度）</div>';
        return;
      }
      var rows = list.map(function (c) {
        return "<tr>" +
          '<td class="mono" style="font-weight:700;color:#1890FF;">' + esc(c.registry_host) + "</td>" +
          '<td class="mono">' + esc(c.username) + "</td>" +
          '<td><span class="tag tag-green">已安全托管</span></td>' +
          "<td>" + esc(c.note || "-") + "</td>" +
          '<td style="white-space:nowrap;">' + fmtTime(c.updated_at) + "</td>" +
          '<td><button type="button" class="btn btn-danger btn-sm" data-id="' + esc(c.id) + '" data-host="' + esc(c.registry_host) + '" onclick="deleteRegistryCred(this.getAttribute(\'data-id\'), this.getAttribute(\'data-host\'))">删除</button></td>' +
        "</tr>";
      }).join("");
      box.innerHTML =
        '<table class="grid-table"><thead><tr><th>仓库域名</th><th>用户名</th><th>凭据状态</th><th>备注</th><th>更新时间</th><th style="width:90px;">操作</th></tr></thead><tbody>' + rows + "</tbody></table>";
    } catch (err) {
      box.innerHTML = '<div class="alert alert-error">' + esc(err.message) + "</div>";
    }
  };

  window.saveRegistryCred = async function () {
    var host = document.getElementById("cred-host").value.trim();
    var username = document.getElementById("cred-user").value.trim();
    var secret = document.getElementById("cred-secret").value;
    var note = document.getElementById("cred-note").value.trim();
    if (!host || !username) {
      showToast("请填写仓库域名和用户名");
      return;
    }
    var btn = document.getElementById("btn-save-cred");
    if (btn) btn.disabled = true;
    try {
      await apiFetch("/api/admin/registry-creds", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ registry_host: host, username: username, secret: secret, note: note })
      });
      document.getElementById("cred-host").value = "";
      document.getElementById("cred-user").value = "";
      document.getElementById("cred-secret").value = "";
      document.getElementById("cred-note").value = "";
      showToast("仓库凭据已保存并实时同步生效");
      loadRegistryCreds();
      loadSystemHealth(true);
    } catch (err) {
      showToast(err.message);
    } finally {
      if (btn) btn.disabled = false;
    }
  };

  window.deleteRegistryCred = async function (id, host) {
    if (!confirm("确定删除上游仓库 " + host + " 的认证凭据吗？")) return;
    try {
      await apiFetch("/api/admin/registry-creds?id=" + encodeURIComponent(id), { method: "DELETE" });
      showToast("已删除仓库凭据 " + host);
      loadRegistryCreds();
      loadSystemHealth(true);
    } catch (err) {
      showToast(err.message);
    }
  };

  window.loadConfigData = async function () {
    loadSystemHealth(false);
    loadRegistryCreds();
    try {
      var cfg = await apiFetch("/api/admin/config");
      var t = document.getElementById("cfg-title");
      var mc = document.getElementById("cfg-max-conc");
      var mpu = document.getElementById("cfg-max-per-user");
      var to = document.getElementById("cfg-timeout");
      if (t) t.value = cfg.site_title || "";
      if (mc) mc.value = cfg.max_concurrent || 3;
      if (mpu) mpu.value = cfg.max_per_user || 2;
      if (to) to.value = cfg.pull_timeout_min || 30;
    } catch (err) {
      showToast(err.message);
    }
  };

  window.updateRuntimeConfig = async function (e) {
    e.preventDefault();
    var newTitle = document.getElementById("cfg-title").value.trim();
    try {
      var res = await apiFetch("/api/admin/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          action: "runtime",
          site_title: newTitle,
          max_concurrent: parseInt(document.getElementById("cfg-max-conc").value || "3", 10),
          max_per_user: parseInt(document.getElementById("cfg-max-per-user").value || "2", 10),
          pull_timeout_min: parseInt(document.getElementById("cfg-timeout").value || "30", 10)
        })
      });
      if (newTitle) {
        document.title = newTitle;
        var brand = document.querySelector(".brand-label");
        if (brand) brand.textContent = newTitle;
      }
      showToast(res.message || "参数已保存");
      loadAdminStats();
    } catch (err) {
      showToast(err.message);
    }
  };

  window.rotateSignSecret = async function () {
    if (!confirm("轮换签名密钥后，此前分发的所有免密签名直链将立即失效，确认继续？")) return;
    try {
      var res = await apiFetch("/api/admin/config", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ action: "rotate_secret" })
      });
      showToast(res.message || "密钥轮换完成");
    } catch (err) {
      showToast(err.message);
    }
  };

  // Boot initial state
  updateBatchBadge();
  syncQueryClearBtn();
  renderHomeCatalog();
  if (PERMS.view_global_audit) {
    loadAdminStats();
  } else if (ROLE === "guest") {
    refreshGuestUnlocked();
  } else if (ROLE === "member") {
    refreshMemberStatus();
  }
  pollActiveStreamsOnce();
})();
