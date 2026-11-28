// 现代深浅双色 DevOps 观测面板样式表（零外部字体/CSS CDN 依赖，国内访问零阻塞）。

export const STYLES_CSS = `
:root {
  --bg: #080c14;
  --bg-elev: #0f1624;
  --bg-hover: #162033;
  --border: #1e293b;
  --border-strong: #334155;
  --text: #e2e8f0;
  --text-strong: #f8fafc;
  --muted: #94a3b8;
  --ok: #10b981;
  --ok-soft: rgba(16, 185, 129, 0.14);
  --err: #f43f5e;
  --err-soft: rgba(244, 63, 94, 0.14);
  --sky: #38bdf8;
  --sky-soft: rgba(56, 189, 248, 0.14);
  --warn: #f59e0b;
  --warn-soft: rgba(245, 158, 11, 0.14);
  --shadow: 0 18px 48px rgba(0, 0, 0, 0.45);
  --mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace;
  --sans: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif;
}

:root[data-theme="light"] {
  --bg: #f1f5f9;
  --bg-elev: #ffffff;
  --bg-hover: #f8fafc;
  --border: #e2e8f0;
  --border-strong: #cbd5e1;
  --text: #1e293b;
  --text-strong: #0f172a;
  --muted: #64748b;
  --ok: #059669;
  --ok-soft: rgba(5, 150, 105, 0.12);
  --err: #e11d48;
  --err-soft: rgba(225, 29, 72, 0.12);
  --sky: #0284c7;
  --sky-soft: rgba(2, 132, 199, 0.12);
  --warn: #d97706;
  --warn-soft: rgba(217, 119, 6, 0.12);
  --shadow: 0 14px 36px rgba(15, 23, 42, 0.1);
}

* { box-sizing: border-box; }
html, body {
  margin: 0;
  padding: 0;
  min-height: 100%;
  background: var(--bg);
  color: var(--text);
  font-family: var(--sans);
  font-size: 14px;
  line-height: 1.5;
  -webkit-font-smoothing: antialiased;
}

.hidden { display: none !important; }
.muted { color: var(--muted); font-size: 12px; }
.ok-text { color: var(--ok); }
.err-text { color: var(--err); }
.right { text-align: right; }

.center-wrap {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background:
    radial-gradient(600px circle at 20% 10%, rgba(56, 189, 248, 0.08), transparent 60%),
    radial-gradient(600px circle at 80% 90%, rgba(16, 185, 129, 0.07), transparent 60%),
    var(--bg);
}

.boot-card {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 14px;
}
.boot-text { color: var(--muted); font-size: 13px; }

.brand-mark {
  width: 40px;
  height: 40px;
  border-radius: 10px;
  background: linear-gradient(135deg, #0ea5e9, #10b981);
  color: #fff;
  font-weight: 700;
  font-size: 15px;
  letter-spacing: 0.04em;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}
.brand-mark.sm { width: 32px; height: 32px; font-size: 12px; border-radius: 8px; }

.login-card {
  width: 100%;
  max-width: 400px;
  background: var(--bg-elev);
  border: 1px solid var(--border);
  border-radius: 14px;
  padding: 28px;
  box-shadow: var(--shadow);
}
.login-head { margin-bottom: 22px; }
.brand-row { display: flex; align-items: center; gap: 12px; }
.login-card h1 { margin: 0; font-size: 18px; color: var(--text-strong); }
.login-card p { margin: 2px 0 0; }

.field { display: flex; flex-direction: column; gap: 6px; margin-bottom: 14px; }
.field span { font-size: 12px; color: var(--muted); font-weight: 500; }
.field input, .input, .select {
  background: var(--bg);
  color: var(--text-strong);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 9px 11px;
  font-size: 13px;
  font-family: inherit;
  outline: none;
  transition: border-color 0.15s;
}
.field input:focus, .input:focus, .select:focus { border-color: var(--sky); }
.login-foot { margin-top: 18px; padding-top: 14px; border-top: 1px solid var(--border); line-height: 1.5; }

.btn {
  border: 1px solid var(--border);
  background: var(--bg-elev);
  color: var(--text);
  border-radius: 8px;
  padding: 7px 12px;
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: background 0.15s, border-color 0.15s, opacity 0.15s;
  font-family: inherit;
  white-space: nowrap;
}
.btn:hover:not(:disabled) { background: var(--bg-hover); border-color: var(--border-strong); }
.btn:disabled { opacity: 0.45; cursor: not-allowed; }
.btn-primary {
  background: linear-gradient(135deg, #0284c7, #0ea5e9);
  border-color: transparent;
  color: #fff;
  padding: 10px 14px;
}
.btn-primary:hover:not(:disabled) { filter: brightness(1.08); background: linear-gradient(135deg, #0284c7, #0ea5e9); }
.btn-block { width: 100%; margin-top: 6px; }
.btn-ghost { background: transparent; }
.btn-danger { background: var(--err-soft); border-color: rgba(244, 63, 94, 0.35); color: var(--err); }
.btn-danger:hover:not(:disabled) { background: rgba(244, 63, 94, 0.24); }
.btn-danger-ghost { background: transparent; color: var(--err); border-color: transparent; }
.btn-danger-ghost:hover:not(:disabled) { background: var(--err-soft); }
.link-btn {
  background: none;
  border: none;
  color: var(--sky);
  font-size: 12px;
  cursor: pointer;
  padding: 0;
  font-family: inherit;
}
.link-btn:hover { text-decoration: underline; }

.alert {
  padding: 10px 12px;
  border-radius: 8px;
  font-size: 12.5px;
  margin-bottom: 14px;
  line-height: 1.5;
}
.alert code {
  font-family: var(--mono);
  background: rgba(148, 163, 184, 0.16);
  padding: 1px 5px;
  border-radius: 4px;
}
.alert-err { background: var(--err-soft); color: var(--err); border: 1px solid rgba(244, 63, 94, 0.3); }
.alert-warn { background: var(--warn-soft); color: var(--warn); border: 1px solid rgba(245, 158, 11, 0.3); }

/* 顶栏 */
.app-shell { min-height: 100vh; display: flex; flex-direction: column; }
.topbar {
  position: sticky;
  top: 0;
  z-index: 20;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  flex-wrap: wrap;
  padding: 12px 24px;
  background: rgba(15, 22, 36, 0.86);
  backdrop-filter: blur(10px);
  border-bottom: 1px solid var(--border);
}
:root[data-theme="light"] .topbar { background: rgba(255, 255, 255, 0.9); }
.topbar-left { display: flex; align-items: center; gap: 10px; }
.brand-meta { display: flex; align-items: center; gap: 10px; }
.brand-name { font-weight: 700; font-size: 15px; color: var(--text-strong); letter-spacing: -0.01em; }
.topbar-controls { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.export-group { display: inline-flex; gap: 6px; }
.user-chip {
  font-size: 12px;
  color: var(--muted);
  background: var(--bg);
  border: 1px solid var(--border);
  padding: 5px 10px;
  border-radius: 999px;
  font-family: var(--mono);
}

.pill {
  font-size: 11px;
  font-weight: 600;
  padding: 3px 8px;
  border-radius: 999px;
  background: var(--sky-soft);
  color: var(--sky);
}
.pill-ok { background: var(--ok-soft); color: var(--ok); }
.pill-warn { background: var(--warn-soft); color: var(--warn); }

.seg {
  display: inline-flex;
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 2px;
}
.seg-btn {
  border: none;
  background: transparent;
  color: var(--muted);
  font-size: 12.5px;
  font-weight: 500;
  padding: 5px 10px;
  border-radius: 6px;
  cursor: pointer;
  font-family: inherit;
}
.seg-btn.active { background: var(--bg-elev); color: var(--text-strong); box-shadow: 0 1px 2px rgba(0,0,0,0.2); }

.container {
  width: 100%;
  max-width: 1360px;
  margin: 0 auto;
  padding: 20px 24px 32px;
  flex: 1;
  display: flex;
  flex-direction: column;
  gap: 18px;
}

/* KPI 卡片 */
.kpi-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
}
.card {
  background: var(--bg-elev);
  border: 1px solid var(--border);
  border-radius: 12px;
  padding: 18px 20px;
}
.kpi-card { display: flex; flex-direction: column; gap: 8px; }
.kpi-top { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
.kpi-label { font-size: 12.5px; color: var(--muted); font-weight: 500; }
.kpi-badge {
  font-size: 11px;
  font-family: var(--mono);
  padding: 2px 7px;
  border-radius: 999px;
  background: var(--sky-soft);
  color: var(--sky);
}
.kpi-badge.ok { background: var(--ok-soft); color: var(--ok); }
.kpi-badge.err { background: var(--err-soft); color: var(--err); }
.kpi-val {
  font-size: 30px;
  font-weight: 700;
  color: var(--text-strong);
  font-variant-numeric: tabular-nums;
  letter-spacing: -0.02em;
  line-height: 1.15;
}
.kpi-unit { font-size: 14px; font-weight: 500; color: var(--muted); }
.kpi-sub { font-variant-numeric: tabular-nums; }
.progress-track {
  height: 5px;
  border-radius: 999px;
  background: var(--border);
  overflow: hidden;
}
.progress-fill {
  height: 100%;
  width: 0%;
  border-radius: 999px;
  background: linear-gradient(90deg, var(--sky), var(--ok));
  transition: width 0.35s ease;
}

/* 栅格 */
.grid-12 {
  display: grid;
  grid-template-columns: repeat(12, minmax(0, 1fr));
  gap: 16px;
}
.span-8 { grid-column: span 8; }
.span-6 { grid-column: span 6; }
.span-4 { grid-column: span 4; }

.card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  margin-bottom: 14px;
}
.card-head.wrap { flex-wrap: wrap; align-items: center; }
.card-head h2 { margin: 0; font-size: 15px; color: var(--text-strong); font-weight: 600; }
.card-head p { margin: 2px 0 0; }
.subhead { margin: 0 0 10px; font-size: 12px; text-transform: uppercase; letter-spacing: 0.04em; color: var(--muted); }
.split-2 { display: grid; grid-template-columns: 1fr 1fr; gap: 18px; }

.legend { display: inline-flex; gap: 12px; font-size: 12px; color: var(--muted); align-items: center; }
.dot { display: inline-block; width: 8px; height: 8px; border-radius: 999px; margin-right: 5px; }
.dot.ok { background: var(--ok); }
.dot.err { background: var(--err); }
.dot.sky { background: var(--sky); }

/* SVG 趋势图 */
.chart-wrap { position: relative; min-height: 230px; }
.chart-svg { width: 100%; height: 230px; display: block; }
.chart-grid-line { stroke: var(--border); stroke-dasharray: 3 3; stroke-width: 1; }
.chart-axis-text { fill: var(--muted); font-size: 11px; font-family: var(--mono); }
.bar-ok { fill: var(--ok); opacity: 0.88; }
.bar-err { fill: var(--err); opacity: 0.9; }
.rate-line { fill: none; stroke: var(--sky); stroke-width: 2; stroke-linecap: round; stroke-linejoin: round; }
.rate-dot { fill: var(--sky); stroke: var(--bg-elev); stroke-width: 1.5; }
.bar-hit { fill: transparent; cursor: pointer; }
.bar-hit:hover { fill: rgba(56, 189, 248, 0.08); }
.chart-tooltip {
  position: absolute;
  pointer-events: none;
  background: var(--bg-elev);
  border: 1px solid var(--border-strong);
  border-radius: 8px;
  padding: 8px 10px;
  font-size: 12px;
  font-family: var(--mono);
  box-shadow: var(--shadow);
  z-index: 5;
  white-space: nowrap;
}

/* 分布条与版本列表 */
.list-body { display: flex; flex-direction: column; gap: 10px; }
.metric-row {
  display: flex;
  flex-direction: column;
  gap: 5px;
  padding: 6px 8px;
  border-radius: 8px;
  transition: background 0.12s;
}
.metric-row.clickable { cursor: pointer; }
.metric-row.clickable:hover { background: var(--bg-hover); }
.metric-top {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 10px;
}
.metric-name {
  font-size: 13px;
  color: var(--text-strong);
  font-weight: 500;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.metric-code { font-family: var(--mono); font-size: 12px; color: var(--sky); margin-right: 6px; }
.metric-val { font-family: var(--mono); font-size: 12px; color: var(--muted); font-variant-numeric: tabular-nums; flex-shrink: 0; }
.bar-bg { height: 6px; border-radius: 999px; background: var(--border); overflow: hidden; }
.bar-fg { height: 100%; border-radius: 999px; background: var(--sky); }
.bar-fg.err { background: var(--err); }
.bar-fg.ok { background: var(--ok); }
.empty-state {
  padding: 26px 12px;
  text-align: center;
  color: var(--muted);
  font-size: 13px;
  border: 1px dashed var(--border);
  border-radius: 8px;
}

/* 脱敏日志表格 */
.filter-bar { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.filter-bar .input { min-width: 200px; }
.table-wrap { overflow-x: auto; border: 1px solid var(--border); border-radius: 10px; }
.table { width: 100%; border-collapse: collapse; font-size: 13px; }
.table th {
  text-align: left;
  padding: 10px 12px;
  font-size: 12px;
  font-weight: 600;
  color: var(--muted);
  background: var(--bg);
  border-bottom: 1px solid var(--border);
  white-space: nowrap;
}
.table td {
  padding: 10px 12px;
  border-bottom: 1px solid var(--border);
  vertical-align: middle;
  font-variant-numeric: tabular-nums;
}
.table tbody tr:last-child td { border-bottom: none; }
.table tbody tr:hover { background: var(--bg-hover); }
.mono { font-family: var(--mono); font-size: 12.5px; }

.tag {
  display: inline-flex;
  align-items: center;
  padding: 2px 7px;
  border-radius: 6px;
  font-size: 11.5px;
  font-family: var(--mono);
  background: var(--err-soft);
  color: var(--err);
  font-weight: 500;
}
.tag-sky { background: var(--sky-soft); color: var(--sky); }
.tag-ok { background: var(--ok-soft); color: var(--ok); }
.tag-muted { background: rgba(148, 163, 184, 0.14); color: var(--muted); }

.table-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 12px;
  gap: 12px;
}
.pager { display: inline-flex; align-items: center; gap: 10px; }

.footer {
  display: flex;
  justify-content: space-between;
  padding: 14px 24px 22px;
  max-width: 1360px;
  width: 100%;
  margin: 0 auto;
}

/* 侧滑日志抽屉 */
.backdrop {
  position: fixed;
  inset: 0;
  background: rgba(2, 6, 23, 0.65);
  z-index: 40;
}
.drawer {
  position: fixed;
  top: 0;
  right: 0;
  bottom: 0;
  width: min(820px, 95vw);
  background: var(--bg-elev);
  border-left: 1px solid var(--border);
  z-index: 50;
  display: flex;
  flex-direction: column;
  box-shadow: var(--shadow);
}
.drawer-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 16px 20px;
  border-bottom: 1px solid var(--border);
}
.drawer-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.drawer-head h2 { margin: 0; font-family: var(--mono); font-size: 16px; color: var(--text-strong); }
.drawer-head p { margin: 4px 0 0; }
.drawer-actions { display: inline-flex; gap: 6px; flex-shrink: 0; }
.drawer-toolbar {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 10px 20px;
  border-bottom: 1px solid var(--border);
  background: var(--bg);
}
.drawer-toolbar .input { flex: 1; }
.log-viewer {
  flex: 1;
  overflow: auto;
  padding: 12px 0;
  font-family: var(--mono);
  font-size: 12.2px;
  line-height: 1.65;
  background: var(--bg);
}
.log-line {
  display: grid;
  grid-template-columns: 46px 1fr;
  padding: 0 16px 0 8px;
}
.log-line:hover { background: var(--bg-hover); }
.log-ln {
  user-select: none;
  text-align: right;
  padding-right: 12px;
  color: var(--muted);
  opacity: 0.55;
}
.log-txt { white-space: pre-wrap; word-break: break-all; }
.log-line.lv-err .log-txt { color: var(--err); }
.log-line.lv-warn .log-txt { color: var(--warn); }
.log-line.lv-head .log-txt { color: var(--sky); font-weight: 600; }
.log-line.lv-omit .log-txt { color: var(--muted); font-style: italic; }
.log-line.lv-hit { background: rgba(56, 189, 248, 0.14); }

.toast {
  position: fixed;
  bottom: 24px;
  right: 24px;
  z-index: 60;
  background: var(--bg-elev);
  color: var(--text-strong);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  padding: 10px 14px;
  font-size: 13px;
  box-shadow: var(--shadow);
}

@media (max-width: 1080px) {
  .kpi-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .span-8, .span-6, .span-4 { grid-column: span 12; }
}
@media (max-width: 640px) {
  .kpi-grid { grid-template-columns: 1fr; }
  .split-2 { grid-template-columns: 1fr; }
  .topbar { padding: 10px 14px; }
  .container { padding: 14px; }
}
`;
