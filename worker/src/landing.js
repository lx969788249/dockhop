// dockhop.run 浏览器落地页：零外部资源依赖、边缘毫秒直出。
// 配色与图形直接取自 DockHop 官方徽标（容器立方体 + 跃迁弧线、深海蓝与青色）。

const REPO_URL = "https://github.com/lx969788249/dockhop";
const GITEE_URL = "https://gitee.com/lx969788249/dockhop";
const APPS_CI_URL = "https://github.com/lx969788249/dockhop/actions/workflows/apps.yml";
const README_EN_URL = "https://github.com/lx969788249/dockhop/blob/main/README_EN.md";
const SAFE_VERSION_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;

export function renderLanding({ version = "", count = null } = {}) {
  const safeVersion = SAFE_VERSION_RE.test(version) ? `v${version}` : "最新版";
  const countHTML =
    Number.isSafeInteger(count) && count > 0
      ? `<div class="metric"><span class="metric-label">累计成功迁移</span><strong class="metric-val">${count.toLocaleString("en-US")} 次</strong></div>`
      : "";

  return `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>DockHop — 两步完成 Linux Docker 安全迁移</title>
  <meta name="description" content="零依赖 Go 单二进制 Docker 迁移工具：端到端加密传输，失败自动事务回滚，21 个真实双机 CI 场景持续验证，用完自动清理无残留。">
  <meta name="color-scheme" content="light dark">
  <link rel="icon" type="image/svg+xml" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Cdefs%3E%3ClinearGradient id='g1' x1='0' y1='0' x2='1' y2='1'%3E%3Cstop offset='0%25' stop-color='%2306b6d4'/%3E%3Cstop offset='100%25' stop-color='%232563eb'/%3E%3C/linearGradient%3E%3C/defs%3E%3Cpath d='M12 31C18 11 40 9 50 22' fill='none' stroke='%230891b2' stroke-width='4.5' stroke-linecap='round'/%3E%3Cpath d='M44 21l7 2-2-7' fill='none' stroke='%230891b2' stroke-width='4' stroke-linecap='round' stroke-linejoin='round'/%3E%3Cpolygon points='32,26 48,35 32,44 16,35' fill='%238bf5ff'/%3E%3Cpolygon points='16,35 32,44 32,59 16,50' fill='%230891b2'/%3E%3Cpolygon points='48,35 32,44 32,59 48,50' fill='url(%23g1)'/%3E%3C/svg%3E">
  <script>
    (function(){
      try{
        var t=localStorage.getItem("dockhop-theme");
        if(t==="dark"||t==="light") document.documentElement.dataset.theme=t;
      }catch(e){}
    })();
  </script>
  <style>
    :root {
      --bg: #f6f9fc;
      --surface: #ffffff;
      --surface-subtle: #edf3f9;
      --ink: #0b1324;
      --ink-2: #3d4f6b;
      --ink-3: #64748b;
      --line: #d8e2ee;
      --line-strong: #bfd0e3;
      --brand: #1d4ed8;
      --brand-hover: #1e40af;
      --cyan: #0891b2;
      --cyan-soft: rgba(8, 145, 178, 0.11);
      --brand-soft: rgba(29, 78, 216, 0.08);
      --ok: #0f766e;
      --ok-soft: rgba(15, 118, 110, 0.1);
      --warn: #b45309;
      --danger: #b91c1c;
      --danger-btn: #c81e1e;
      --danger-soft: rgba(185, 28, 28, 0.09);
      --term-bg: #0c1424;
      --term-bar: #121d33;
      --term-ink: #e2ecf8;
      --term-dim: #7f95b5;
      --term-ok: #34d399;
      --term-cyan: #38bdf8;
      --term-amber: #fbbf24;
      --term-err: #f87171;
      --radius: 10px;
      --radius-lg: 14px;
      --sans: "PingFang SC", "Hiragino Sans GB", "Noto Sans CJK SC", "Microsoft YaHei UI", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
      --mono: "JetBrains Mono", "SFMono-Regular", ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    }

    @media (prefers-color-scheme: dark) {
      :root:not([data-theme="light"]) {
        --bg: #080f1d;
        --surface: #0e1729;
        --surface-subtle: #132038;
        --ink: #f1f6fc;
        --ink-2: #a9bbd4;
        --ink-3: #7c93b2;
        --line: #1d2c47;
        --line-strong: #2c4166;
        --brand: #3b82f6;
        --brand-hover: #60a5fa;
        --cyan: #22d3ee;
        --cyan-soft: rgba(34, 211, 238, 0.12);
        --brand-soft: rgba(59, 130, 246, 0.14);
        --ok: #2dd4bf;
        --ok-soft: rgba(45, 212, 191, 0.12);
        --warn: #f59e0b;
        --danger: #f87171;
        --danger-btn: #dc2626;
        --danger-soft: rgba(248, 113, 113, 0.12);
        --term-bg: #050a14;
        --term-bar: #0c1426;
      }
    }

    :root[data-theme="dark"] {
      --bg: #080f1d;
      --surface: #0e1729;
      --surface-subtle: #132038;
      --ink: #f1f6fc;
      --ink-2: #a9bbd4;
      --ink-3: #7c93b2;
      --line: #1d2c47;
      --line-strong: #2c4166;
      --brand: #3b82f6;
      --brand-hover: #60a5fa;
      --cyan: #22d3ee;
      --cyan-soft: rgba(34, 211, 238, 0.12);
      --brand-soft: rgba(59, 130, 246, 0.14);
      --ok: #2dd4bf;
      --ok-soft: rgba(45, 212, 191, 0.12);
      --warn: #f59e0b;
      --danger: #f87171;
      --danger-btn: #dc2626;
      --danger-soft: rgba(248, 113, 113, 0.12);
      --term-bg: #050a14;
      --term-bar: #0c1426;
    }

    *, *::before, *::after { box-sizing: border-box; }
    html { scroll-behavior: smooth; }
    body {
      margin: 0;
      font-family: var(--sans);
      background: var(--bg);
      color: var(--ink);
      line-height: 1.65;
      -webkit-font-smoothing: antialiased;
      text-rendering: optimizeLegibility;
      background-image: radial-gradient(circle at 82% -8%, var(--cyan-soft), transparent 42%);
    }

    a { color: inherit; text-decoration: none; }
    a:focus-visible, button:focus-visible, summary:focus-visible {
      outline: 2px solid var(--brand);
      outline-offset: 2px;
      border-radius: 6px;
    }

    .wrap {
      width: 100%;
      max-width: 1080px;
      margin: 0 auto;
      padding: 0 24px;
    }

    /* 顶栏 */
    header {
      position: sticky;
      top: 0;
      z-index: 20;
      background: color-mix(in srgb, var(--bg) 88%, transparent);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      border-bottom: 1px solid var(--line);
    }
    .nav-row {
      height: 64px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }
    .brand {
      display: inline-flex;
      align-items: center;
      gap: 10px;
      font-weight: 800;
      font-size: 19px;
      letter-spacing: -0.02em;
    }
    .brand-hop {
      background: linear-gradient(120deg, var(--cyan), var(--brand));
      -webkit-background-clip: text;
      background-clip: text;
      color: transparent;
    }
    nav {
      display: flex;
      align-items: center;
      gap: 24px;
      font-size: 14px;
      color: var(--ink-2);
    }
    nav a:hover { color: var(--ink); }
    .nav-actions {
      display: flex;
      align-items: center;
      gap: 10px;
    }
    .icon-btn {
      height: 34px;
      padding: 0 11px;
      display: inline-flex;
      align-items: center;
      gap: 6px;
      border: 1px solid var(--line);
      background: var(--surface);
      color: var(--ink-2);
      border-radius: 8px;
      font-size: 13px;
      font-family: var(--sans);
      cursor: pointer;
      transition: border-color .15s, color .15s;
    }
    .icon-btn:hover { border-color: var(--line-strong); color: var(--ink); }

    /* Hero */
    .hero {
      padding: 68px 0 44px;
    }
    .hero-head {
      max-width: 760px;
    }
    h1 {
      margin: 0 0 18px;
      font-size: clamp(30px, 4.8vw, 50px);
      line-height: 1.16;
      font-weight: 800;
      letter-spacing: -0.03em;
      color: var(--ink);
      text-wrap: balance;
    }
    .lead {
      margin: 0 0 30px;
      font-size: clamp(16px, 2vw, 18px);
      color: var(--ink-2);
      max-width: 60ch;
      line-height: 1.72;
    }

    /* 主命令栏 */
    .cmd-box {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      max-width: 660px;
      padding: 8px 8px 8px 18px;
      background: var(--term-bg);
      border: 1px solid color-mix(in srgb, var(--line-strong) 45%, #1e293b);
      border-radius: 12px;
      box-shadow: 0 12px 32px -18px rgba(11, 19, 36, 0.35);
    }
    .cmd-code {
      margin: 0;
      font-family: var(--mono);
      font-size: 15px;
      color: var(--term-ink);
      overflow-x: auto;
      white-space: nowrap;
      scrollbar-width: none;
    }
    .cmd-code::-webkit-scrollbar { display: none; }
    .cmd-prompt {
      color: var(--term-cyan);
      user-select: none;
      margin-right: 10px;
    }
    .copy-btn {
      flex-shrink: 0;
      height: 40px;
      padding: 0 18px;
      border: 0;
      border-radius: 8px;
      background: var(--brand);
      color: #ffffff;
      font-family: var(--sans);
      font-size: 14px;
      font-weight: 600;
      cursor: pointer;
      display: inline-flex;
      align-items: center;
      gap: 7px;
      transition: background-color .15s, transform .1s;
    }
    .copy-btn:hover { background: var(--brand-hover); }
    .copy-btn:active { transform: translateY(1px); }
    .copy-btn.copied { background: var(--ok); }

    .hero-sublinks {
      margin-top: 14px;
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      gap: 18px;
      font-size: 13.5px;
      color: var(--ink-3);
    }
    .hero-sublinks a {
      color: var(--ink-2);
      border-bottom: 1px solid var(--line-strong);
      padding-bottom: 1px;
    }
    .hero-sublinks a:hover {
      color: var(--brand);
      border-bottom-color: var(--brand);
    }

    /* 事实指标条 */
    .metrics {
      margin-top: 40px;
      padding-top: 22px;
      border-top: 1px solid var(--line);
      display: grid;
      grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
      gap: 18px 24px;
    }
    .metric {
      display: flex;
      flex-direction: column;
      gap: 3px;
    }
    .metric-label {
      font-size: 12.5px;
      color: var(--ink-3);
    }
    .metric-val {
      font-size: 17px;
      font-weight: 700;
      color: var(--ink);
      font-variant-numeric: tabular-nums;
    }

    /* 区块通用间距 */
    section {
      padding: 64px 0;
      border-top: 1px solid var(--line);
    }
    .sec-head {
      max-width: 660px;
      margin-bottom: 32px;
    }
    h2 {
      margin: 0 0 10px;
      font-size: clamp(24px, 3.2vw, 31px);
      line-height: 1.24;
      font-weight: 800;
      letter-spacing: -0.025em;
    }
    .sec-desc {
      margin: 0;
      font-size: 15.5px;
      color: var(--ink-2);
    }

    /* 招牌交互区：双机实景迁移台 */
    .stage-section {
      padding-top: 44px;
      border-top: 0;
    }
    .stage-shell {
      background: var(--surface);
      border: 1px solid var(--line);
      border-radius: var(--radius-lg);
      padding: 20px;
    }
    .stage-controls {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      padding-bottom: 18px;
      margin-bottom: 18px;
      border-bottom: 1px solid var(--line);
    }
    .step-tabs {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
    }
    .step-tab {
      height: 36px;
      padding: 0 14px;
      border: 1px solid var(--line);
      border-radius: 8px;
      background: var(--bg);
      color: var(--ink-2);
      font-family: var(--sans);
      font-size: 13.5px;
      font-weight: 600;
      cursor: pointer;
      transition: background-color .15s, border-color .15s, color .15s;
    }
    .step-tab:hover {
      border-color: var(--line-strong);
      color: var(--ink);
    }
    .step-tab[aria-selected="true"] {
      background: var(--brand);
      border-color: var(--brand);
      color: #ffffff;
    }
    .step-tab.rollback-tab[aria-selected="true"] {
      background: var(--danger-btn);
      border-color: var(--danger-btn);
      color: #ffffff;
    }
    .stage-caption {
      font-size: 13.5px;
      color: var(--ink-2);
    }

    .stage-grid {
      display: grid;
      grid-template-columns: minmax(0, 1fr) 74px minmax(0, 1fr);
      align-items: stretch;
      gap: 10px;
    }
    .terminal {
      background: var(--term-bg);
      border-radius: 10px;
      overflow: hidden;
      border: 1px solid rgba(148, 163, 184, 0.16);
      display: flex;
      flex-direction: column;
    }
    .term-head {
      background: var(--term-bar);
      padding: 10px 14px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 8px;
      border-bottom: 1px solid rgba(148, 163, 184, 0.12);
      font-size: 12.5px;
    }
    .term-title {
      color: var(--term-ink);
      font-weight: 600;
    }
    .term-host {
      font-family: var(--mono);
      font-size: 12px;
      color: var(--term-dim);
    }
    .term-body {
      margin: 0;
      padding: 16px;
      font-family: var(--mono);
      font-size: 12.5px;
      line-height: 1.72;
      color: var(--term-ink);
      min-height: 248px;
      overflow-x: auto;
      white-space: pre;
      scrollbar-width: thin;
      scrollbar-color: rgba(148, 163, 184, 0.28) transparent;
    }
    .t-dim { color: var(--term-dim); }
    .t-ok { color: var(--term-ok); }
    .t-cyan { color: var(--term-cyan); }
    .t-amber { color: var(--term-amber); }
    .t-err { color: var(--term-err); }

    /* 连接两台服务器的跃迁弧桥 */
    .hop-bridge {
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 8px;
      color: var(--cyan);
    }
    .hop-bridge svg {
      width: 68px;
      height: 54px;
      overflow: visible;
    }
    .hop-tag {
      font-size: 11.5px;
      font-weight: 600;
      color: var(--ink-3);
      text-align: center;
      line-height: 1.3;
    }
    .hop-bridge.active .hop-tag { color: var(--cyan); }
    .hop-bridge.rollback { color: var(--danger); }
    .hop-bridge.rollback .hop-tag { color: var(--danger); }
    .hop-arc-dash {
      stroke-dasharray: 5 5;
      animation: hopFlow 1.6s linear infinite;
    }
    .hop-bridge.rollback .hop-arc-dash {
      animation-direction: reverse;
    }
    @keyframes hopFlow {
      to { stroke-dashoffset: -20; }
    }
    @media (prefers-reduced-motion: reduce) {
      .hop-arc-dash { animation: none; }
    }

    /* 四条工程底线：非对称编排账本 */
    .ledger-layout {
      display: grid;
      grid-template-columns: minmax(220px, 320px) minmax(0, 1fr);
      gap: 48px;
      align-items: start;
    }
    .ledger-intro {
      position: sticky;
      top: 90px;
    }
    .ledger-list {
      border-top: 1px solid var(--line);
    }
    .ledger-item {
      padding: 24px 0;
      border-bottom: 1px solid var(--line);
      display: grid;
      grid-template-columns: 180px minmax(0, 1fr);
      gap: 12px 24px;
      align-items: baseline;
    }
    .ledger-item h3 {
      margin: 0;
      font-size: 16.5px;
      font-weight: 700;
      color: var(--ink);
    }
    .ledger-item p {
      margin: 0;
      font-size: 14.8px;
      color: var(--ink-2);
      line-height: 1.72;
    }
    .inline-code {
      font-family: var(--mono);
      font-size: 0.88em;
      padding: 1px 6px;
      border-radius: 5px;
      background: var(--surface-subtle);
      color: var(--ink);
    }

    /* 对比表 */
    .table-wrap {
      overflow-x: auto;
      background: var(--surface);
      border: 1px solid var(--line);
      border-radius: var(--radius-lg);
    }
    table {
      width: 100%;
      border-collapse: collapse;
      font-size: 14.5px;
      text-align: left;
    }
    th, td {
      padding: 14px 18px;
      border-bottom: 1px solid var(--line);
      vertical-align: top;
    }
    tr:last-child td { border-bottom: 0; }
    th {
      font-size: 13px;
      font-weight: 700;
      color: var(--ink-3);
      background: var(--surface-subtle);
    }
    td:first-child {
      font-weight: 600;
      color: var(--ink);
      width: 30%;
    }
    td:nth-child(2) {
      color: var(--ink-3);
      width: 33%;
    }
    td:nth-child(3) {
      color: var(--ink);
      font-weight: 500;
      width: 37%;
    }

    /* CI 验收矩阵 */
    .ci-grid {
      display: grid;
      grid-template-columns: minmax(0, 1.3fr) minmax(0, 1fr);
      gap: 24px;
    }
    .ci-panel {
      background: var(--surface);
      border: 1px solid var(--line);
      border-radius: var(--radius-lg);
      padding: 24px;
    }
    .ci-panel h3 {
      margin: 0 0 12px;
      font-size: 16px;
      font-weight: 700;
    }
    .ci-panel p {
      margin: 0 0 16px;
      font-size: 14px;
      color: var(--ink-2);
    }
    .pill-group {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
    }
    .pill {
      padding: 5px 11px;
      border-radius: 7px;
      border: 1px solid var(--line);
      background: var(--bg);
      font-size: 13px;
      color: var(--ink);
      font-weight: 500;
    }
    .pill.mono {
      font-family: var(--mono);
      font-size: 12.5px;
    }
    .ci-link {
      display: inline-block;
      margin-top: 16px;
      font-size: 13.5px;
      font-weight: 600;
      color: var(--brand);
    }
    .ci-link:hover { text-decoration: underline; }

    /* 常用参数 + FAQ */
    .faq-list {
      border-top: 1px solid var(--line);
      max-width: 820px;
    }
    details {
      border-bottom: 1px solid var(--line);
    }
    summary {
      list-style: none;
      padding: 18px 0;
      font-size: 16px;
      font-weight: 600;
      cursor: pointer;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }
    summary::-webkit-details-marker { display: none; }
    summary::after {
      content: "+";
      font-family: var(--mono);
      font-size: 18px;
      color: var(--ink-3);
      flex-shrink: 0;
      transition: transform .15s;
    }
    details[open] summary::after {
      content: "−";
      color: var(--brand);
    }
    .faq-body {
      padding: 0 0 20px;
      font-size: 14.8px;
      color: var(--ink-2);
      line-height: 1.75;
      max-width: 70ch;
    }

    /* 页脚 */
    footer {
      border-top: 1px solid var(--line);
      padding: 36px 0 48px;
      font-size: 13.5px;
      color: var(--ink-3);
    }
    .foot-row {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
    }
    .foot-links {
      display: flex;
      flex-wrap: wrap;
      gap: 20px;
    }
    .foot-links a:hover { color: var(--ink); }

    /* 响应式 */
    @media (max-width: 900px) {
      nav { display: none; }
      .stage-grid {
        grid-template-columns: 1fr;
      }
      .hop-bridge {
        flex-direction: row;
        padding: 4px 0;
      }
      .hop-bridge svg {
        width: 44px;
        height: 28px;
        transform: rotate(90deg);
      }
      .ledger-layout {
        grid-template-columns: 1fr;
        gap: 24px;
      }
      .ledger-intro { position: static; }
      .ledger-item {
        grid-template-columns: 1fr;
        gap: 8px;
      }
      .ci-grid {
        grid-template-columns: 1fr;
      }
    }
    @media (max-width: 640px) {
      .table-wrap { border-radius: var(--radius); }
      table, thead, tbody, tr, td { display: block; width: 100%; }
      thead { display: none; }
      tbody tr {
        padding: 14px 16px;
        border-bottom: 1px solid var(--line);
      }
      tbody tr:last-child { border-bottom: 0; }
      tbody td {
        width: 100% !important;
        padding: 0;
        border: 0;
      }
      tbody td:first-child {
        margin-bottom: 8px;
        font-size: 15px;
      }
      tbody td:nth-child(2), tbody td:nth-child(3) {
        display: flex;
        gap: 8px;
        font-size: 13.5px;
        line-height: 1.55;
      }
      tbody td:nth-child(2) { margin-bottom: 5px; }
      tbody td:nth-child(2)::before {
        content: "手动";
        flex-shrink: 0;
        color: var(--ink-3);
        font-weight: 600;
      }
      tbody td:nth-child(3)::before {
        content: "DockHop";
        flex-shrink: 0;
        color: var(--brand);
        font-weight: 700;
      }
    }
    @media (max-width: 560px) {
      .wrap { padding: 0 18px; }
      .hero { padding: 40px 0 28px; }
      .cmd-box {
        flex-direction: column;
        align-items: stretch;
        padding: 12px;
      }
      .cmd-code { font-size: clamp(11px, 3.15vw, 13px); }
      .cmd-prompt { margin-right: 6px; }
      .copy-btn { justify-content: center; }
      section { padding: 48px 0; }
      .stage-shell { padding: 14px; }
      .term-body {
        font-size: 11.5px;
        min-height: 200px;
        white-space: pre-wrap;
        word-break: break-word;
      }
    }
  </style>
</head>
<body>
  <header>
    <div class="wrap nav-row">
      <a class="brand" href="/" aria-label="DockHop 首页">
        <svg width="28" height="28" viewBox="0 0 64 64" aria-hidden="true">
          <defs>
            <linearGradient id="dh-side" x1="0" y1="0" x2="1" y2="1">
              <stop offset="0%" stop-color="#06b6d4"/>
              <stop offset="100%" stop-color="#2563eb"/>
            </linearGradient>
          </defs>
          <path d="M10 31C16 10 40 8 51 22" fill="none" stroke="currentColor" stroke-width="4.5" stroke-linecap="round" style="color:var(--cyan)"/>
          <path d="M44 21l8 2-2-8" fill="none" stroke="currentColor" stroke-width="4" stroke-linecap="round" stroke-linejoin="round" style="color:var(--cyan)"/>
          <polygon points="32,26 48,35 32,44 16,35" fill="#8bf5ff"/>
          <polygon points="16,35 32,44 32,59 16,50" fill="#0891b2"/>
          <polygon points="48,35 32,44 32,59 48,50" fill="url(#dh-side)"/>
        </svg>
        <span>Dock<span class="brand-hop">Hop</span></span>
      </a>
      <nav aria-label="主导航">
        <a href="#workflow">迁移演示</a>
        <a href="#guarantees">安全底线</a>
        <a href="#compare">对比手动</a>
        <a href="#verified">真机验收</a>
        <a href="#faq">常见问题</a>
      </nav>
      <div class="nav-actions">
        <a class="icon-btn" href="${README_EN_URL}" target="_blank" rel="noopener">EN</a>
        <button class="icon-btn" id="themeBtn" type="button" aria-label="切换浅色或深色主题">深色</button>
        <a class="icon-btn" href="${REPO_URL}" target="_blank" rel="noopener">GitHub</a>
      </div>
    </div>
  </header>

  <main>
    <div class="wrap">
      <div class="hero">
        <div class="hero-head">
          <h1>两步，把整套 Docker 完整搬去新服务器</h1>
          <p class="lead">
            用 Go 编写的零依赖 Linux 迁移工具。不用配 SSH、不用装运行环境、不拉取辅助镜像——在旧机和新机各跑同一条命令，容器、Compose 项目、数据卷、挂载目录、自定义网络与容器内改动加密直传，失败自动回滚，用完自动清理。
          </p>
        </div>

        <div class="cmd-box">
          <pre class="cmd-code"><span class="cmd-prompt">$</span><code id="installCmd">bash &lt;(curl -fsSL https://dockhop.run)</code></pre>
          <button class="copy-btn" id="copyBtn" type="button">复制命令</button>
        </div>

        <div class="hero-sublinks">
          <span>支持 Linux x86_64 / arm64 / armv7，需 root 权限运行</span>
          <a href="/run.sh">审查引导脚本 run.sh</a>
          <a href="${REPO_URL}" target="_blank" rel="noopener">查看 GitHub 源码</a>
        </div>

        <div class="metrics" aria-label="项目关键信息">
          <div class="metric">
            <span class="metric-label">当前发行版</span>
            <strong class="metric-val">${safeVersion}</strong>
          </div>
          ${countHTML}
          <div class="metric">
            <span class="metric-label">每版真机双机 CI</span>
            <strong class="metric-val">21 个场景</strong>
          </div>
          <div class="metric">
            <span class="metric-label">跨 Docker 版本支持</span>
            <strong class="metric-val">20.10 ↔ 29</strong>
          </div>
          <div class="metric">
            <span class="metric-label">开源协议</span>
            <strong class="metric-val">GPL-3.0</strong>
          </div>
        </div>
      </div>

      <section class="stage-section" id="workflow" aria-label="双机迁移实景演示">
        <div class="stage-shell">
          <div class="stage-controls">
            <div class="step-tabs" role="tablist" aria-label="切换迁移阶段">
              <button class="step-tab" role="tab" aria-selected="true" data-stage="pack" type="button">1. 旧机打包</button>
              <button class="step-tab" role="tab" aria-selected="false" data-stage="transfer" type="button">2. 加密直传</button>
              <button class="step-tab" role="tab" aria-selected="false" data-stage="restore" type="button">3. 新机还原</button>
              <button class="step-tab rollback-tab" role="tab" aria-selected="false" data-stage="rollback" type="button">模拟中途失败：看自动回滚</button>
            </div>
            <div class="stage-caption" id="stageCaption">只在打包数据时短暂停机，打包完源机立即恢复服务。</div>
          </div>

          <div class="stage-grid">
            <div class="terminal">
              <div class="term-head">
                <span class="term-title">旧服务器 · 迁出</span>
                <span class="term-host">root@old-vps</span>
              </div>
              <pre class="term-body" id="termOld"></pre>
            </div>

            <div class="hop-bridge active" id="hopBridge" aria-hidden="true">
              <svg viewBox="0 0 72 52">
                <path class="hop-arc-dash" d="M6 38 C 18 8, 54 8, 66 38" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round"/>
                <path d="M59 34 L 66 39 L 68 31" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/>
              </svg>
              <span class="hop-tag" id="hopTag">HTTPS + age</span>
            </div>

            <div class="terminal">
              <div class="term-head">
                <span class="term-title">新服务器 · 迁入</span>
                <span class="term-host">root@new-vps</span>
              </div>
              <pre class="term-body" id="termNew"></pre>
            </div>
          </div>
        </div>
      </section>

      <section id="guarantees">
        <div class="ledger-layout">
          <div class="ledger-intro">
            <h2>敢用 root 跑在生产机器上，靠的是这四条底线</h2>
            <p class="sec-desc">
              迁移不是把文件拷过去就结束。真正容易翻车的是隐蔽配置、传输中断和失败后的残局，DockHop 把这些都做进了主流程里。
            </p>
          </div>

          <div class="ledger-list">
            <div class="ledger-item">
              <h3>完整保真重建</h3>
              <p>
                直接调用 Docker API 原样读取与重建容器，保留 GPU、<span class="inline-code">--stop-timeout</span>、<span class="inline-code">-it</span>、健康检查、自定义网络固定 IP 与别名；Compose 项目整套配置与外部引用文件一起迁走，容器可写层里没挂载出来的改动和删除记录也一并迁移。
              </p>
            </div>
            <div class="ledger-item">
              <h3>事务日志与回滚</h3>
              <p>
                新服务器上的每一处改动都先记入事务日志（WAL）。遇到端口占用、配置不兼容、按 Ctrl+C，甚至进程被强杀或断电重启，都能把这次迁入的内容清理干净、把被替换的原有服务和数据还原回原位。
              </p>
            </div>
            <div class="ledger-item">
              <h3>端到端加密校验</h3>
              <p>
                传输使用证书指纹绑定的 HTTPS，迁移包与镜像文件采用 <span class="inline-code">age</span> 加密并支持自动断点续传；迁移计划校验 SHA-256 防止文件被调包，数据卷与挂载目录在打包和恢复两道关卡逐流核对文件数、字节数与校验和。
              </p>
            </div>
            <div class="ledger-item">
              <h3>零依赖与自动切盘</h3>
              <p>
                单二进制不依赖系统库，不拉取 <span class="inline-code">alpine</span> 等辅助镜像，国内机房与离线内网照常运行。遇到软路由、NAS 或双盘 VPS“小系统盘 + 大数据盘”环境时自动改用 Docker 数据盘作临时工作目录，完成后自动清理自身与临时文件。
              </p>
            </div>
          </div>
        </div>
      </section>

      <section id="compare">
        <div class="sec-head">
          <h2>和手动 tar / scp 迁移的区别</h2>
          <p class="sec-desc">小容器手工打包或许只要十分钟，但只要涉及多个 Compose、数据库卷和自定义网络，隐蔽坑往往在切流后才暴露。</p>
        </div>

        <div class="table-wrap">
          <table>
            <thead>
              <tr>
                <th>常见痛点</th>
                <th>手动 tar / rsync / docker save</th>
                <th>DockHop</th>
              </tr>
            </thead>
            <tbody>
              <tr>
                <td>匿名卷、固定 IP、别名、GPU</td>
                <td>容易漏掉，跑起来后才发现配置变样</td>
                <td>直连 Docker API 原样读取与重建</td>
              </tr>
              <tr>
                <td>容器内未挂载但改过的文件</td>
                <td>直接丢失</td>
                <td>自动捕获可写层新增、修改与删除并还原</td>
              </tr>
              <tr>
                <td>源服务器停机时长</td>
                <td>往往要等到镜像导出和跨机传输都结束</td>
                <td>仅打包数据阶段短暂停止，随后立即恢复运行</td>
              </tr>
              <tr>
                <td>大文件跨机传输断线</td>
                <td>重头再来，或手工做续传与摘要校验</td>
                <td>自动断点续传，边写盘边核对流式 SHA-256</td>
              </tr>
              <tr>
                <td>新机已有镜像或可按摘要拉取</td>
                <td>整份几个 GB 的镜像仍全部传一遍</td>
                <td>自动跳过重复镜像，只传新机缺失的那几份</td>
              </tr>
              <tr>
                <td>迁到一半报错或容器起不来</td>
                <td>新服务器已经写脏，手工逐项清理</td>
                <td>按事务日志自动回滚，新机恢复到迁入前原样</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <section id="verified">
        <div class="sec-head">
          <h2>每版 21 个真实双机场景持续验收</h2>
          <p class="sec-desc">不是纸面单测——每次代码提交与每周定时任务，都会拉起两台真实 Docker 宿主机完整跑通迁出、传输、迁入与业务功能检查。</p>
        </div>

        <div class="ci-grid">
          <div class="ci-panel">
            <h3>覆盖的真实应用与刁钻场景</h3>
            <p>涵盖多容器数据库依赖、跨 Compose 共享网络、单服务项目、离线不可达仓库与 digest 固定镜像。</p>
            <div class="pill-group">
              <span class="pill">WordPress</span>
              <span class="pill">Nextcloud</span>
              <span class="pill">Gitea</span>
              <span class="pill">Vaultwarden</span>
              <span class="pill">Uptime Kuma</span>
              <span class="pill">Halo</span>
              <span class="pill">Memos</span>
              <span class="pill">1Panel（跨项目共享网络）</span>
              <span class="pill">断网无仓库环境</span>
              <span class="pill">Digest 固定镜像</span>
              <span class="pill">硬链接 / ACL / 稀疏文件</span>
            </div>
          </div>

          <div class="ci-panel">
            <h3>跨 Docker 版本双向兼容矩阵</h3>
            <p>包括 Docker 29 默认 containerd 存储后端带来的镜像导出和差异层行为变化。</p>
            <div class="pill-group">
              <span class="pill mono">20.10 → 29</span>
              <span class="pill mono">29 → 20.10</span>
              <span class="pill mono">20.10 → 27.5</span>
              <span class="pill mono">27.5 → 20.10</span>
              <span class="pill mono">29 → 29 (containerd)</span>
            </div>
            <a class="ci-link" href="${APPS_CI_URL}" target="_blank" rel="noopener">查看 GitHub Actions 实时验收记录</a>
          </div>
        </div>
      </section>

      <section id="faq">
        <div class="sec-head">
          <h2>运行前你可能会问</h2>
        </div>

        <div class="faq-list">
          <details>
            <summary><span>新服务器连不上旧服务器怎么办？</span></summary>
            <div class="faq-body">
              绝大多数情况是旧服务器未放行入站端口（默认 TCP 8080）。在云服务商安全组与系统防火墙放行端口（如 <span class="inline-code">ufw allow 8080/tcp</span>），或用 <span class="inline-code">out --port 9000</span> 换一个已放行的端口。如果旧机在 NAT 后或想走内网直连，加上 <span class="inline-code">out --host 目标IP</span> 即可。
            </div>
          </details>
          <details>
            <summary><span>旧服务器会停机多久？打包后新写入的数据会同步吗？</span></summary>
            <div class="faq-body">
              只在打包数据卷和挂载目录时短暂停机，打包完立刻恢复运行；小服务通常不到 1 秒，几百 MB 数据库约几十秒。导出镜像与跨机传输期间源机照常在线。需要注意 DockHop 迁移的是停机打包时刻的数据快照，旧机恢复后的新写入不会自动同步；如需零写入丢失，请先暂停外部入口流量再迁出。
            </div>
          </details>
          <details>
            <summary><span>如果新服务器系统盘很小（例如软路由、NAS、双盘 VPS）怎么办？</span></summary>
            <div class="faq-body">
              两端都会在停机或下载前提前算好所需空间。当默认工作目录所在的系统盘装不下、而 Docker 数据目录位于另一块更大的本地盘时，DockHop 会静默切换到那块大盘作临时工作目录，完成后自动清理；你也可以显式设置 <span class="inline-code">DOCKHOP_HOME=/大盘路径/dockhop</span>。
            </div>
          </details>
          <details>
            <summary><span>入口脚本 <span class="inline-code">curl | bash</span> 安全吗？</span></summary>
            <div class="faq-body">
              引导脚本 <a href="/run.sh" style="text-decoration:underline">/run.sh</a> 全文公开且固定内嵌了每个架构二进制的 SHA-256 校验值：下载后必须校验通过才执行，运行结束后自动删除程序文件。不放心的话可以先点开审查脚本，或直接从 GitHub Releases 下载二进制并自行核对 <span class="inline-code">SHA256SUMS</span>。
            </div>
          </details>
          <details>
            <summary><span>会上传我的服务器信息或业务数据吗？</span></summary>
            <div class="faq-body">
              不会。迁移数据只在你的新旧两台服务器之间加密直传，不经过任何中转服务器。迁入成功仅向 <span class="inline-code">dockhop.run</span> 发送一条空计数请求；迁移失败时也会先征求同意（默认不上传），且上传前自动剥离容器输出并脱敏所有密钥、IP 与路径。设置 <span class="inline-code">DOCKHOP_NO_STATS=1</span> 或 <span class="inline-code">DO_NOT_TRACK=1</span> 可彻底关闭统计与提示。
            </div>
          </details>
        </div>
      </section>
    </div>
  </main>

  <footer>
    <div class="wrap foot-row">
      <span>DockHop · GPL-3.0 开源许可证</span>
      <div class="foot-links">
        <a href="/run.sh">run.sh</a>
        <a href="${REPO_URL}" target="_blank" rel="noopener">GitHub</a>
        <a href="${GITEE_URL}" target="_blank" rel="noopener">Gitee 镜像</a>
        <a href="${README_EN_URL}" target="_blank" rel="noopener">English README</a>
      </div>
    </div>
  </footer>

  <script>
    (function () {
      var stages = {
        pack: {
          caption: "只在打包数据时短暂停机，打包完源机立即恢复服务，不影响后续导出镜像与传输。",
          tag: "准备就绪",
          mode: "active",
          old: [
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "<span class='t-cyan'>[1] 迁出</span>（在这台服务器上打包）",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 27.5 · Compose v2.32",
            "[2/6] 选择要迁移的服务 <span class='t-ok'>✓</span> halo, postgres",
            "[3/6] 读取配置 <span class='t-ok'>✓</span> 2 个容器 · 需要约 1.2GB",
            "[4/6] 停机打包数据 <span class='t-ok'>✓</span> 停机 8 秒（源容器已恢复运行）",
            "[5/6] 打包镜像 · 2/2 halo:2.20 <span class='t-ok'>✓</span> 2 个镜像",
            "[6/6] 启动下载服务 <span class='t-cyan'>● 等待新服务器连接</span>"
          ].join("\\n"),
          target: [
            "<span class='t-dim'># 在新服务器上执行同一条命令</span>",
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "",
            "<span class='t-dim'>等待旧服务器生成一次性加密迁移链接…</span>",
            "",
            "<span class='t-dim'>链接包含证书指纹与 age 解密密钥，</span>",
            "<span class='t-dim'>迁入完成或按 Esc 后立即失效。</span>"
          ].join("\\n")
        },
        transfer: {
          caption: "证书指纹绑定 HTTPS + age 流加密直传，跨国或弱网中断后自动从断点续传，并边写盘边算 SHA-256。",
          tag: "HTTPS + age",
          mode: "active",
          old: [
            "[6/6] 启动下载服务",
            "  迁移链接：<span class='t-cyan'>https://203.0.113.10:8080/a9f3…#AGE1…</span>",
            "",
            "  <span class='t-amber'>⚠ 请保持窗口开着，迁入成功后自动结束</span>",
            "",
            "新服务器正在下载 █████████░░░ 72% · 860MB/1.2GB",
            "  <span class='t-dim'>速率 68MB/s · 剩余约 5 秒</span>"
          ].join("\\n"),
          target: [
            "<span class='t-cyan'>[2] 迁入</span>（从旧服务器恢复到这台机器）",
            "粘贴迁移链接：<span class='t-cyan'>https://203.0.113.10:8080/a9f3…#AGE1…</span>",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 29.2 · Compose v2.34",
            "[2/6] 迁入前检查 <span class='t-ok'>✓</span> 空间、端口与网络均无冲突",
            "  <span class='t-dim'>postgres:16 可按摘要直接从仓库拉取，跳过传输</span>",
            "[3/6] 下载迁移包 █████████░░░ 72% · 68MB/s"
          ].join("\\n")
        },
        restore: {
          caption: "解包核验全部归档摘要后才开始改动目标机；按 depends_on 顺序拉起并验证运行稳定，旧机自动退出。",
          tag: "已核验提交",
          mode: "active",
          old: [
            "[6/6] 启动下载服务 <span class='t-ok'>✓</span> 新服务器已迁入成功",
            "",
            "<span class='t-ok'>✅ 迁出完成</span>",
            "  下载服务已关闭，迁移链接已失效",
            "  已自动清理临时打包文件与程序自身",
            "  源服务器停机耗时：8 秒（全部容器运行正常）"
          ].join("\\n"),
          target: [
            "[3/6] 下载迁移包 <span class='t-ok'>✓</span> 1.2GB · 校验通过",
            "[4/6] 加载镜像 <span class='t-ok'>✓</span> 2 个镜像（1 个仓库直拉 / 1 个直传）",
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 1 卷 · 1 目录 · 4,812 个文件摘要一致",
            "[6/6] 启动服务 <span class='t-ok'>✓</span> postgres → halo 均健康运行",
            "",
            "<span class='t-ok'>✅ 迁入成功</span>（已自动清理临时文件）"
          ].join("\\n")
        },
        rollback: {
          caption: "即使最后一步启动容器失败，WAL 事务日志也会自动清理本次改动并放回被替换的旧服务，新机不留残局。",
          tag: "触发回滚",
          mode: "rollback",
          old: [
            "[6/6] 启动下载服务",
            "  <span class='t-amber'>! 新服务器迁入失败：端口 8090 被占用</span>",
            "",
            "  这里继续保持等待：",
            "  在新服务器处理好端口冲突后，",
            "  用同一条链接重跑迁入即可（已下好的包免重下）。"
          ].join("\\n"),
          target: [
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 已先备份原有数据卷与容器",
            "[6/6] 启动服务 <span class='t-err'>✗</span> halo 启动失败：TCP 8090 已被占用",
            "",
            "<span class='t-amber'>正在按事务日志自动回滚…</span>",
            "  <span class='t-ok'>✓</span> 删除本次新建容器、网络与数据",
            "  <span class='t-ok'>✓</span> 还原被替换的原有服务与数据卷",
            "",
            "<span class='t-err'>✗ 迁入失败，新服务器已完整回到迁入前的样子</span>"
          ].join("\\n")
        }
      };

      var termOld = document.getElementById("termOld");
      var termNew = document.getElementById("termNew");
      var caption = document.getElementById("stageCaption");
      var bridge = document.getElementById("hopBridge");
      var hopTag = document.getElementById("hopTag");
      var tabs = document.querySelectorAll(".step-tab");

      function showStage(key) {
        var s = stages[key];
        if (!s) return;
        termOld.innerHTML = s.old;
        termNew.innerHTML = s.target;
        caption.textContent = s.caption;
        hopTag.textContent = s.tag;
        bridge.className = "hop-bridge " + s.mode;
        tabs.forEach(function (btn) {
          btn.setAttribute("aria-selected", btn.dataset.stage === key ? "true" : "false");
        });
      }

      tabs.forEach(function (btn) {
        btn.addEventListener("click", function () {
          showStage(btn.dataset.stage);
        });
      });
      showStage("pack");

      var copyBtn = document.getElementById("copyBtn");
      var installCmd = document.getElementById("installCmd").textContent;
      var copyTimer;
      copyBtn.addEventListener("click", function () {
        function done() {
          copyBtn.textContent = "已复制";
          copyBtn.classList.add("copied");
          clearTimeout(copyTimer);
          copyTimer = setTimeout(function () {
            copyBtn.textContent = "复制命令";
            copyBtn.classList.remove("copied");
          }, 1800);
        }
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(installCmd).then(done, fallback);
        } else {
          fallback();
        }
        function fallback() {
          var ta = document.createElement("textarea");
          ta.value = installCmd;
          ta.style.position = "fixed";
          ta.style.opacity = "0";
          document.body.appendChild(ta);
          ta.select();
          try { document.execCommand("copy"); done(); } catch (e) {}
          document.body.removeChild(ta);
        }
      });

      var themeBtn = document.getElementById("themeBtn");
      function isDark() {
        var explicit = document.documentElement.dataset.theme;
        if (explicit === "dark") return true;
        if (explicit === "light") return false;
        return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches;
      }
      function syncThemeLabel() {
        themeBtn.textContent = isDark() ? "浅色" : "深色";
      }
      themeBtn.addEventListener("click", function () {
        var next = isDark() ? "light" : "dark";
        document.documentElement.dataset.theme = next;
        try { localStorage.setItem("dockhop-theme", next); } catch (e) {}
        syncThemeLabel();
      });
      syncThemeLabel();
    })();
  </script>
</body>
</html>`;
}
