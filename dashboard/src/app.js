// 前端交互逻辑：所有动态文本均通过 DOM textContent 渲染（绝不用 innerHTML 拼接不可信数据，彻底杜绝 XSS）。

export const APP_JS = `(() => {
  "use strict";

  const POINT_LABELS = {
    "in:env": "迁入 · 检查环境",
    "in:check": "迁入 · 迁入前检查",
    "in:download": "迁入 · 下载迁移包",
    "in:images": "迁入 · 加载镜像",
    "in:data": "迁入 · 恢复数据",
    "in:start": "迁入 · 启动服务",
    "in:partial": "迁入 · 部分服务未启动",
    "in:rollback": "迁入 · 回滚未完成",
    "out:env": "迁出 · 检查环境",
    "out:select": "迁出 · 选择服务",
    "out:collect": "迁出 · 读取配置",
    "out:pack": "迁出 · 停机打包",
    "out:images": "迁出 · 导出镜像",
    "out:serve": "迁出 · 传输服务",
    "out:restore_stopped": "迁出 · 源容器恢复失败",
  };

  const state = {
    days: 30,
    version: "",
    overview: null,
    reports: { total: 0, limit: 30, offset: 0, items: [] },
    filter: { q: "", point: "", mode: "", platform: "" },
    activeReport: null,
  };

  const $ = (id) => document.getElementById(id);

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function svgEl(tag, attrs = {}) {
    const node = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [k, v] of Object.entries(attrs)) node.setAttribute(k, String(v));
    return node;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function showToast(msg) {
    const box = $("toast");
    box.textContent = msg;
    box.classList.remove("hidden");
    clearTimeout(showToast._t);
    showToast._t = setTimeout(() => box.classList.add("hidden"), 2800);
  }

  function fmtBytes(n) {
    if (!Number.isFinite(n) || n <= 0) return "0 B";
    if (n < 1024) return n + " B";
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + " KB";
    return (n / (1024 * 1024)).toFixed(2) + " MB";
  }

  function fmtTime(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return iso;
    const pad = (x) => String(x).padStart(2, "0");
    return (
      d.getFullYear() +
      "-" +
      pad(d.getMonth() + 1) +
      "-" +
      pad(d.getDate()) +
      " " +
      pad(d.getHours()) +
      ":" +
      pad(d.getMinutes())
    );
  }

  function pointLabel(code) {
    return POINT_LABELS[code] || code || "未标记";
  }

  async function apiFetch(path, opts = {}) {
    const res = await fetch(path, { credentials: "same-origin", ...opts });
    if (res.status === 401 && path !== "/api/login") {
      showLogin();
      throw new Error("会话已过期，请重新登录");
    }
    return res;
  }

  // ---------- 主题 ----------
  function initTheme() {
    const saved = localStorage.getItem("dockhop_theme") || "dark";
    applyTheme(saved);
  }

  function applyTheme(theme) {
    const t = theme === "light" ? "light" : "dark";
    document.documentElement.setAttribute("data-theme", t);
    localStorage.setItem("dockhop_theme", t);
    $("theme-btn").textContent = t === "dark" ? "浅色" : "深色";
  }

  // ---------- 视图切换 ----------
  function showLogin(configured = true) {
    $("boot-screen").classList.add("hidden");
    $("app-view").classList.add("hidden");
    $("login-view").classList.remove("hidden");
    $("unconfigured-alert").classList.toggle("hidden", configured);
    $("login-btn").disabled = !configured;
  }

  function showApp(username) {
    $("boot-screen").classList.add("hidden");
    $("login-view").classList.add("hidden");
    $("app-view").classList.remove("hidden");
    $("admin-user-label").textContent = username || "admin";
  }

  // ---------- 数据加载 ----------
  async function loadAll() {
    $("refresh-btn").disabled = true;
    try {
      await Promise.all([loadOverview(), loadReports()]);
      $("updated-at").textContent = "上次刷新：" + fmtTime(new Date().toISOString());
    } catch (err) {
      if (err?.message) showToast(err.message);
    } finally {
      $("refresh-btn").disabled = false;
    }
  }

  async function loadOverview() {
    const qs = new URLSearchParams({ days: String(state.days) });
    if (state.version) qs.set("version", state.version);
    const res = await apiFetch("/api/overview?" + qs.toString());
    if (!res.ok) throw new Error("读取统计概览失败（" + res.status + "）");
    const data = await res.json();
    state.overview = data;
    renderOverview(data);
  }

  async function loadReports() {
    const qs = new URLSearchParams({
      limit: String(state.reports.limit),
      offset: String(state.reports.offset),
    });
    if (state.version) qs.set("version", state.version);
    if (state.filter.q) qs.set("q", state.filter.q);
    if (state.filter.point) qs.set("point", state.filter.point);
    if (state.filter.mode) qs.set("mode", state.filter.mode);
    if (state.filter.platform) qs.set("platform", state.filter.platform);
    const res = await apiFetch("/api/reports?" + qs.toString());
    if (!res.ok) throw new Error("读取脱敏日志列表失败（" + res.status + "）");
    state.reports = await res.json();
    renderReportsTable(state.reports);
  }

  // ---------- 渲染概览 ----------
  function renderOverview(d) {
    // D1 表结构提示
    const missing = [];
    if (!d.schema.dailyStats) missing.push("daily_stats");
    if (!d.schema.failurePoints) missing.push("failure_points");
    if (!d.schema.versionFailurePoints) missing.push("version_failure_points");
    if (!d.schema.reports) missing.push("reports");
    const banner = $("schema-banner");
    const pill = $("health-pill");
    if (missing.length > 0) {
      banner.textContent =
        "提示：D1 尚未执行最新建表迁移（缺少 " +
        missing.join("、") +
        "），请在 worker/ 目录运行 npx wrangler@4 d1 execute dockhop --remote --file migrate.sql。";
      banner.classList.remove("hidden");
      pill.textContent = "D1 待迁移";
      pill.className = "pill pill-warn";
    } else {
      banner.classList.add("hidden");
      pill.textContent = "D1 在线";
      pill.className = "pill pill-ok";
    }

    // 同步版本下拉框
    const vSel = $("version-select");
    const curVer = state.version;
    clear(vSel);
    vSel.appendChild(el("option", "", "全部版本")).value = "";
    for (const v of d.versions) {
      const opt = el("option", "", "v" + v);
      opt.value = v;
      if (v === curVer) opt.selected = true;
      vSel.appendChild(opt);
    }
    if (curVer && !d.versions.includes(curVer)) {
      const opt = el("option", "", "v" + curVer);
      opt.value = curVer;
      opt.selected = true;
      vSel.appendChild(opt);
    }

    // 同步筛选框里的环节与平台
    syncSelect($("filter-point"), "全部环节", d.failurePoints.map((x) => [x.point, x.point + " · " + pointLabel(x.point)]), state.filter.point);
    syncSelect($("filter-platform"), "全部平台", d.platforms.map((x) => [x.name, x.name]), state.filter.platform);

    // KPI
    const verLabel = d.window.version ? " · v" + d.window.version : "";
    $("kpi-rate-label").textContent = "近 " + d.window.days + " 天成功率" + verLabel;
    $("kpi-rate-sample").textContent = "样本 " + d.recent.total;
    const rate = d.recent.rate;
    $("kpi-rate").textContent = rate === null ? "暂无" : rate.toFixed(1) + "%";
    $("kpi-rate-bar").style.width = rate === null ? "0%" : Math.min(100, Math.max(0, rate)) + "%";
    $("kpi-rate-sub").textContent =
      "全量历史累计成功率：" +
      (d.totals.rate === null ? "暂无" : d.totals.rate.toFixed(1) + "%（样本 " + d.totals.total + "）");

    $("kpi-ok").textContent = String(d.totals.success);
    $("kpi-ok-delta").textContent = "+" + d.recent.success + " 近 " + d.window.days + " 天";
    $("kpi-fail").textContent = String(d.totals.failed);
    $("kpi-fail-delta").textContent = "+" + d.recent.failed + " 近 " + d.window.days + " 天";
    $("kpi-top-point").textContent =
      d.failurePoints.length > 0
        ? "最高频环节：" + d.failurePoints[0].point + "（" + d.failurePoints[0].n + " 次）"
        : "最高频环节：暂无";

    const repVal = $("kpi-reports");
    clear(repVal);
    repVal.appendChild(document.createTextNode(String(d.reports.count) + " "));
    repVal.appendChild(el("span", "kpi-unit", "/ " + d.reports.limit));
    $("kpi-reports-sub").textContent = d.reports.latestAt
      ? "保留 " + d.reports.ttlDays + " 天 · 最新 " + fmtTime(d.reports.latestAt)
      : "保留 " + d.reports.ttlDays + " 天 · 暂无记录";

    $("points-scope-badge").textContent = d.window.version ? "v" + d.window.version : "全量累计";

    renderTrendChart(d.series);
    renderVersions(d.versionTotals);
    renderFailurePoints(d.failurePoints);
    renderSimpleBars($("platforms-list"), d.platforms, "sky", (name) => {
      if (name === "unknown") return;
      state.filter.platform = state.filter.platform === name ? "" : name;
      $("filter-platform").value = state.filter.platform;
      state.reports.offset = 0;
      loadReports();
    });
    renderSimpleBars(
      $("modes-list"),
      d.modes.map((m) => ({
        name: m.name === "in" ? "迁入 (in)" : m.name === "out" ? "迁出 (out)" : m.name,
        raw: m.name,
        n: m.n,
      })),
      "ok",
      (item) => {
        if (item.raw !== "in" && item.raw !== "out") return;
        state.filter.mode = state.filter.mode === item.raw ? "" : item.raw;
        $("filter-mode").value = state.filter.mode;
        state.reports.offset = 0;
        loadReports();
      }
    );
  }

  function syncSelect(select, placeholder, entries, current) {
    clear(select);
    const def = el("option", "", placeholder);
    def.value = "";
    select.appendChild(def);
    const seen = new Set();
    for (const [val, label] of entries) {
      if (!val || val === "unknown" || seen.has(val)) continue;
      seen.add(val);
      const opt = el("option", "", label);
      opt.value = val;
      if (val === current) opt.selected = true;
      select.appendChild(opt);
    }
    if (current && !seen.has(current)) {
      const opt = el("option", "", current);
      opt.value = current;
      opt.selected = true;
      select.appendChild(opt);
    }
  }

  // ---------- 纯 SVG 每日趋势图 ----------
  function renderTrendChart(series) {
    const host = $("trend-chart");
    clear(host);
    const hasAny = series.some((d) => d.n > 0 || d.failed > 0);
    if (!hasAny) {
      host.appendChild(el("div", "empty-state", "该时间窗口内尚无按天统计事件（上线新版 Worker 并执行 migrate.sql 后将自动记录）"));
      return;
    }

    const W = 780;
    const H = 230;
    const pad = { top: 18, right: 38, bottom: 28, left: 36 };
    const plotW = W - pad.left - pad.right;
    const plotH = H - pad.top - pad.bottom;
    const maxVal = Math.max(4, ...series.map((d) => d.n + d.failed));
    const step = plotW / series.length;
    const barW = Math.max(3, Math.min(18, step * 0.62));

    const svg = svgEl("svg", { viewBox: "0 0 " + W + " " + H, class: "chart-svg", role: "img", "aria-label": "每日迁移趋势图" });

    // 网格线 + 纵轴刻度
    for (let i = 0; i <= 4; i++) {
      const y = pad.top + (plotH * i) / 4;
      svg.appendChild(svgEl("line", { x1: pad.left, y1: y, x2: W - pad.right, y2: y, class: "chart-grid-line" }));
      const countVal = Math.round(maxVal * (1 - i / 4));
      const leftTxt = svgEl("text", { x: pad.left - 8, y: y + 4, "text-anchor": "end", class: "chart-axis-text" });
      leftTxt.textContent = String(countVal);
      svg.appendChild(leftTxt);

      const pctTxt = svgEl("text", { x: W - pad.right + 6, y: y + 4, "text-anchor": "start", class: "chart-axis-text" });
      pctTxt.textContent = 100 - i * 25 + "%";
      svg.appendChild(pctTxt);
    }

    // 柱状图 + 折线点
    const linePts = [];
    const labelEvery = series.length <= 7 ? 1 : series.length <= 30 ? 5 : 15;
    series.forEach((d, i) => {
      const cx = pad.left + i * step + step / 2;
      const x = cx - barW / 2;
      const hOk = (d.n / maxVal) * plotH;
      const hFail = (d.failed / maxVal) * plotH;
      if (d.n > 0) {
        svg.appendChild(svgEl("rect", { x, y: pad.top + plotH - hOk, width: barW, height: hOk, rx: 2, class: "bar-ok" }));
      }
      if (d.failed > 0) {
        svg.appendChild(
          svgEl("rect", { x, y: pad.top + plotH - hOk - hFail, width: barW, height: hFail, rx: 2, class: "bar-err" })
        );
      }
      if (d.rate !== null) {
        const ry = pad.top + plotH * (1 - d.rate / 100);
        linePts.push([cx, ry]);
      }
      if (i % labelEvery === 0 || i === series.length - 1) {
        const lbl = svgEl("text", { x: cx, y: H - 8, "text-anchor": "middle", class: "chart-axis-text" });
        lbl.textContent = d.day.slice(5);
        svg.appendChild(lbl);
      }
    });

    if (linePts.length > 1) {
      const dPath = linePts.map((p, idx) => (idx === 0 ? "M" : "L") + p[0].toFixed(1) + "," + p[1].toFixed(1)).join(" ");
      svg.appendChild(svgEl("path", { d: dPath, class: "rate-line" }));
    }
    for (const [cx, cy] of linePts) {
      svg.appendChild(svgEl("circle", { cx, cy, r: 3, class: "rate-dot" }));
    }

    // 悬停热区
    const tip = $("chart-tooltip");
    const wrap = $("trend-chart-wrap");
    series.forEach((d, i) => {
      const hit = svgEl("rect", { x: pad.left + i * step, y: pad.top, width: step, height: plotH, class: "bar-hit" });
      hit.addEventListener("mouseenter", (ev) => {
        tip.textContent =
          d.day +
          "  成功 " +
          d.n +
          " · 失败 " +
          d.failed +
          (d.rate === null ? "" : " · 成功率 " + d.rate.toFixed(1) + "%");
        tip.classList.remove("hidden");
        positionTip(ev, wrap, tip);
      });
      hit.addEventListener("mousemove", (ev) => positionTip(ev, wrap, tip));
      hit.addEventListener("mouseleave", () => tip.classList.add("hidden"));
      svg.appendChild(hit);
    });

    host.appendChild(svg);
  }

  function positionTip(ev, wrap, tip) {
    const rect = wrap.getBoundingClientRect();
    let left = ev.clientX - rect.left + 12;
    if (left + tip.offsetWidth > rect.width - 8) left = Math.max(8, ev.clientX - rect.left - tip.offsetWidth - 12);
    const top = Math.max(6, ev.clientY - rect.top - 34);
    tip.style.left = left + "px";
    tip.style.top = top + "px";
  }

  // ---------- 版本健康度 ----------
  function renderVersions(rows) {
    const host = $("version-list");
    clear(host);
    if (!rows || rows.length === 0) {
      host.appendChild(el("div", "empty-state", "暂无版本维度数据"));
      return;
    }
    for (const r of rows) {
      const row = el("div", "metric-row clickable");
      const top = el("div", "metric-top");
      top.appendChild(el("span", "metric-name", "v" + r.version));
      const rateText = r.rate === null ? "--" : r.rate.toFixed(1) + "%";
      top.appendChild(el("span", "metric-val", r.n + " 成 / " + r.failed + " 败 · " + rateText));
      const bg = el("div", "bar-bg");
      const fg = el("div", "bar-fg " + (r.rate !== null && r.rate < 80 ? "err" : "ok"));
      fg.style.width = (r.rate ?? 0) + "%";
      bg.appendChild(fg);
      row.append(top, bg);
      row.addEventListener("click", () => {
        state.version = state.version === r.version ? "" : r.version;
        state.reports.offset = 0;
        loadAll();
      });
      host.appendChild(row);
    }
  }

  // ---------- 失败环节分布 ----------
  function renderFailurePoints(rows) {
    const host = $("points-list");
    clear(host);
    if (!rows || rows.length === 0) {
      host.appendChild(el("div", "empty-state", "暂无失败环节记录"));
      return;
    }
    const maxN = Math.max(1, ...rows.map((r) => r.n));
    const sum = rows.reduce((acc, r) => acc + r.n, 0);
    for (const r of rows) {
      const row = el("div", "metric-row clickable");
      const top = el("div", "metric-top");
      const name = el("span", "metric-name");
      name.appendChild(el("span", "metric-code", r.point));
      name.appendChild(document.createTextNode(pointLabel(r.point)));
      const pct = Math.round((1000 * r.n) / sum) / 10;
      top.append(name, el("span", "metric-val", r.n + " 次 (" + pct + "%)"));
      const bg = el("div", "bar-bg");
      const fg = el("div", "bar-fg err");
      fg.style.width = (r.n / maxN) * 100 + "%";
      bg.appendChild(fg);
      row.append(top, bg);
      row.addEventListener("click", () => {
        state.filter.point = state.filter.point === r.point ? "" : r.point;
        $("filter-point").value = state.filter.point;
        state.reports.offset = 0;
        loadReports();
        showToast(state.filter.point ? "已按环节筛选：" + state.filter.point : "已清除环节筛选");
      });
      host.appendChild(row);
    }
  }

  function renderSimpleBars(host, rows, tone, onClick) {
    clear(host);
    if (!rows || rows.length === 0) {
      host.appendChild(el("div", "empty-state", "暂无数据"));
      return;
    }
    const maxN = Math.max(1, ...rows.map((r) => r.n));
    for (const r of rows) {
      const row = el("div", "metric-row clickable");
      const top = el("div", "metric-top");
      top.append(el("span", "metric-name", r.name), el("span", "metric-val", r.n + " 份"));
      const bg = el("div", "bar-bg");
      const fg = el("div", "bar-fg " + tone);
      fg.style.width = (r.n / maxN) * 100 + "%";
      bg.appendChild(fg);
      row.append(top, bg);
      row.addEventListener("click", () => onClick(r.raw !== undefined ? r : r.name));
      host.appendChild(row);
    }
  }

  // ---------- 脱敏日志表格 ----------
  function renderReportsTable(data) {
    const tbody = $("reports-tbody");
    clear(tbody);
    if (!data.items || data.items.length === 0) {
      const tr = el("tr");
      const td = el("td", "muted", "暂无符合条件的脱敏故障日志");
      td.colSpan = 8;
      td.style.textAlign = "center";
      td.style.padding = "28px";
      tr.appendChild(td);
      tbody.appendChild(tr);
    } else {
      for (const item of data.items) {
        const tr = el("tr");
        tr.appendChild(el("td", "mono", item.id));
        tr.appendChild(el("td", "mono", fmtTime(item.createdAt)));
        const tdVer = el("td");
        tdVer.appendChild(el("span", "tag tag-sky", item.version ? "v" + item.version : "—"));
        tr.appendChild(tdVer);

        const tdMode = el("td");
        tdMode.appendChild(
          el("span", "tag " + (item.mode === "in" ? "tag-ok" : "tag-muted"), item.mode === "in" ? "迁入" : item.mode === "out" ? "迁出" : "—")
        );
        tr.appendChild(tdMode);

        const tdPt = el("td");
        tdPt.appendChild(el("span", "tag", item.point || "—"));
        tr.appendChild(tdPt);

        tr.appendChild(el("td", "mono", item.platform || "—"));
        tr.appendChild(el("td", "mono", fmtBytes(item.bytes)));

        const tdAct = el("td", "right");
        const viewBtn = el("button", "btn btn-ghost", "查看");
        viewBtn.type = "button";
        viewBtn.addEventListener("click", () => openReport(item.id));
        tdAct.appendChild(viewBtn);
        tr.appendChild(tdAct);
        tbody.appendChild(tr);
      }
    }

    const total = data.total || 0;
    const page = Math.floor((data.offset || 0) / (data.limit || 30)) + 1;
    const pages = Math.max(1, Math.ceil(total / (data.limit || 30)));
    $("reports-summary").textContent = "共 " + total + " 条记录";
    $("page-info").textContent = page + " / " + pages;
    $("prev-page").disabled = page <= 1;
    $("next-page").disabled = page >= pages;
  }

  // ---------- 侧滑日志抽屉 ----------
  async function openReport(id) {
    try {
      const res = await apiFetch("/api/reports/" + encodeURIComponent(id));
      if (!res.ok) throw new Error("无法加载该日志（" + res.status + "）");
      const rep = await res.json();
      state.activeReport = rep;
      $("drawer-id").textContent = rep.id;
      $("drawer-point").textContent = rep.point ? rep.point + " · " + pointLabel(rep.point) : "无环节标记";
      $("drawer-version").textContent = rep.version ? "v" + rep.version : "未知版本";
      $("drawer-meta").textContent =
        fmtTime(rep.createdAt) +
        " · 模式：" +
        (rep.mode || "未知") +
        " · 平台：" +
        (rep.platform || "未知") +
        " · " +
        fmtBytes(rep.log.length);
      $("log-search").value = "";
      renderLogLines(rep.log, "");
      $("drawer-backdrop").classList.remove("hidden");
      $("log-drawer").classList.remove("hidden");
    } catch (err) {
      showToast(err.message || "加载日志失败");
    }
  }

  function closeDrawer() {
    $("drawer-backdrop").classList.add("hidden");
    $("log-drawer").classList.add("hidden");
    state.activeReport = null;
  }

  function renderLogLines(text, keyword) {
    const viewer = $("log-viewer");
    clear(viewer);
    const lines = String(text || "").split("\\n");
    const q = keyword.trim().toLowerCase();
    let hits = 0;
    const frag = document.createDocumentFragment();
    lines.forEach((line, idx) => {
      const matched = q !== "" && line.toLowerCase().includes(q);
      if (q && !matched) return;
      if (matched) hits++;
      let cls = "log-line";
      if (matched) cls += " lv-hit";
      if (line.includes("失败原因") || line.includes("失败：") || line.includes("panic")) cls += " lv-err";
      else if (line.includes("警告：") || line.includes("提醒：")) cls += " lv-warn";
      else if (line.startsWith("=====")) cls += " lv-head";
      else if (line.includes("[已省略本地日志片段")) cls += " lv-omit";
      const row = el("div", cls);
      row.append(el("span", "log-ln", idx + 1), el("span", "log-txt", line));
      frag.appendChild(row);
    });
    viewer.appendChild(frag);
    $("log-match-count").textContent = q ? "命中 " + hits + " / " + lines.length + " 行" : "共 " + lines.length + " 行";
  }

  // ---------- 事件绑定 ----------
  function bindEvents() {
    $("login-form").addEventListener("submit", async (ev) => {
      ev.preventDefault();
      const errBox = $("login-error");
      errBox.classList.add("hidden");
      $("login-btn").disabled = true;
      try {
        const res = await fetch("/api/login", {
          method: "POST",
          credentials: "same-origin",
          headers: { "content-type": "application/json" },
          body: JSON.stringify({
            username: $("login-user").value,
            password: $("login-pass").value,
          }),
        });
        const data = await res.json().catch(() => ({}));
        if (!res.ok) {
          errBox.textContent = data.error || "登录失败（" + res.status + "）";
          errBox.classList.remove("hidden");
          return;
        }
        $("login-pass").value = "";
        showApp(data.username);
        await loadAll();
      } catch {
        errBox.textContent = "网络连接失败，请稍后重试";
        errBox.classList.remove("hidden");
      } finally {
        $("login-btn").disabled = false;
      }
    });

    $("logout-btn").addEventListener("click", async () => {
      await fetch("/api/logout", { method: "POST", credentials: "same-origin" }).catch(() => {});
      closeDrawer();
      showLogin(true);
    });

    $("theme-btn").addEventListener("click", () => {
      const cur = document.documentElement.getAttribute("data-theme") || "dark";
      applyTheme(cur === "dark" ? "light" : "dark");
    });

    document.querySelectorAll(".seg-btn").forEach((btn) => {
      btn.addEventListener("click", () => {
        const days = Number(btn.getAttribute("data-days"));
        if (!days || days === state.days) return;
        state.days = days;
        document.querySelectorAll(".seg-btn").forEach((b) => b.classList.toggle("active", b === btn));
        loadOverview().catch((e) => showToast(e.message));
      });
    });

    $("version-select").addEventListener("change", (ev) => {
      state.version = ev.target.value;
      state.reports.offset = 0;
      loadAll();
    });

    $("refresh-btn").addEventListener("click", loadAll);

    $("export-csv-btn").addEventListener("click", () => triggerExport("csv"));
    $("export-json-btn").addEventListener("click", () => triggerExport("json"));

    $("purge-btn").addEventListener("click", async () => {
      try {
        const res = await apiFetch("/api/reports/purge", { method: "POST" });
        if (!res.ok) throw new Error("清理失败");
        const data = await res.json();
        showToast("已清理过期或超限日志 " + (data.deleted ?? 0) + " 条");
        await loadAll();
      } catch (err) {
        showToast(err.message || "清理失败");
      }
    });

    let qTimer;
    $("filter-q").addEventListener("input", (ev) => {
      clearTimeout(qTimer);
      qTimer = setTimeout(() => {
        state.filter.q = ev.target.value.trim();
        state.reports.offset = 0;
        loadReports();
      }, 250);
    });
    $("filter-point").addEventListener("change", (ev) => {
      state.filter.point = ev.target.value;
      state.reports.offset = 0;
      loadReports();
    });
    $("filter-mode").addEventListener("change", (ev) => {
      state.filter.mode = ev.target.value;
      state.reports.offset = 0;
      loadReports();
    });
    $("filter-platform").addEventListener("change", (ev) => {
      state.filter.platform = ev.target.value;
      state.reports.offset = 0;
      loadReports();
    });
    $("filter-reset").addEventListener("click", () => {
      state.filter = { q: "", point: "", mode: "", platform: "" };
      $("filter-q").value = "";
      $("filter-point").value = "";
      $("filter-mode").value = "";
      $("filter-platform").value = "";
      state.reports.offset = 0;
      loadReports();
    });

    $("prev-page").addEventListener("click", () => {
      state.reports.offset = Math.max(0, state.reports.offset - state.reports.limit);
      loadReports();
    });
    $("next-page").addEventListener("click", () => {
      state.reports.offset += state.reports.limit;
      loadReports();
    });

    $("close-drawer-btn").addEventListener("click", closeDrawer);
    $("drawer-backdrop").addEventListener("click", closeDrawer);
    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape" && state.activeReport) closeDrawer();
    });

    $("log-search").addEventListener("input", (ev) => {
      if (state.activeReport) renderLogLines(state.activeReport.log, ev.target.value);
    });

    $("copy-log-btn").addEventListener("click", async () => {
      if (!state.activeReport) return;
      try {
        await navigator.clipboard.writeText(state.activeReport.log);
        showToast("已复制完整脱敏日志");
      } catch {
        showToast("复制失败，请手动选中复制");
      }
    });

    $("download-log-btn").addEventListener("click", () => {
      if (!state.activeReport) return;
      const blob = new Blob([state.activeReport.log], { type: "text/plain;charset=utf-8" });
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      a.download = state.activeReport.id + ".log";
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
    });

    $("delete-log-btn").addEventListener("click", async () => {
      if (!state.activeReport) return;
      const id = state.activeReport.id;
      if (!confirm("确认删除脱敏故障日志 " + id + "？删除后不可恢复。")) return;
      try {
        const res = await apiFetch("/api/reports/" + encodeURIComponent(id), { method: "DELETE" });
        if (!res.ok) throw new Error("删除失败");
        closeDrawer();
        showToast("已删除日志 " + id);
        await loadAll();
      } catch (err) {
        showToast(err.message || "删除失败");
      }
    });
  }

  function triggerExport(format) {
    const qs = new URLSearchParams({ days: String(state.days), format });
    if (state.version) qs.set("version", state.version);
    window.location.href = "/api/export?" + qs.toString();
  }

  async function boot() {
    initTheme();
    bindEvents();
    try {
      const res = await fetch("/api/me", { credentials: "same-origin" });
      const data = await res.json();
      if (data.authenticated) {
        showApp(data.username);
        await loadAll();
      } else {
        showLogin(Boolean(data.configured));
      }
    } catch {
      showLogin(true);
    }
  }

  boot();
})();
`;
