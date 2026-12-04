// dockhop.run 浏览器落地页：零外部资源依赖、边缘毫秒直出。
// 暖纸底（#f8f4ee）+ 焦糖深棕（#140a05）+ 炽橙日出光晕（#ff5b14 / #ffc9a3），与新版 DockHop 徽标统一。

const REPO_URL = "https://github.com/lx969788249/dockhop";
const GITEE_URL = "https://gitee.com/lx969788249/dockhop";
const APPS_CI_URL = "https://github.com/lx969788249/dockhop/actions/workflows/apps.yml";
const CHANGELOG_URL = "https://github.com/lx969788249/dockhop/blob/main/docs/changelog.md";
const README_EN_URL = "https://github.com/lx969788249/dockhop/blob/main/README_EN.md";
const ISSUES_URL = "https://github.com/lx969788249/dockhop/issues";
const SAFE_VERSION_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;

export function renderLanding({ version = "", count = null } = {}) {
  const safeVersion = SAFE_VERSION_RE.test(version) ? `v${version}` : "最新版";
  const hasCount = Number.isSafeInteger(count) && count > 0;
  const countText = hasCount ? `${count.toLocaleString("en-US")} 次` : "";
  const heroPillCount = hasCount ? ` · 累计迁移 ${countText}` : "";
  const metricSecond = hasCount
    ? `<div class="cell"><div class="cell-k">累计成功迁移</div><div class="cell-v">${countText}</div><div class="cell-s">仅匿名计数，不存 IP 与业务信息</div></div>`
    : `<div class="cell"><div class="cell-k">开源许可证</div><div class="cell-v">GPL-3.0</div><div class="cell-s">源码公开，可自由审查与编译</div></div>`;

  const logoSVG = `<svg width="24" height="24" viewBox="0 0 64 64" aria-hidden="true">
    <defs>
      <linearGradient id="dh-side" x1="0" y1="0" x2="1" y2="1">
        <stop offset="0%" stop-color="#ff7a2e"/>
        <stop offset="100%" stop-color="#9a2b08"/>
      </linearGradient>
    </defs>
    <path d="M10 31C16 10 40 8 51 22" fill="none" stroke="#ff7a2e" stroke-width="4.5" stroke-linecap="round"/>
    <path d="M44 21l8 2-2-8" fill="none" stroke="#ff7a2e" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/>
    <polygon points="32,26 48,35 32,44 16,35" fill="#ffc9a3"/>
    <polygon points="16,35 32,44 32,59 16,50" fill="#ff5b14"/>
    <polygon points="48,35 32,44 32,59 48,50" fill="url(#dh-side)"/>
  </svg>`;

  const copyIconSVG = `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`;
  const checkIconSVG = `<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>`;
  const ghIconSVG = `<svg width="15" height="15" viewBox="0 0 24 24" fill="currentColor" aria-hidden="true"><path d="M12 .5a12 12 0 0 0-3.79 23.39c.6.11.82-.26.82-.58v-2.04c-3.34.73-4.04-1.61-4.04-1.61a3.18 3.18 0 0 0-1.33-1.76c-1.09-.74.08-.73.08-.73a2.52 2.52 0 0 1 1.84 1.24 2.56 2.56 0 0 0 3.5 1 2.56 2.56 0 0 1 .76-1.6c-2.67-.3-5.47-1.33-5.47-5.93a4.64 4.64 0 0 1 1.24-3.22 4.3 4.3 0 0 1 .12-3.18s1.01-.32 3.3 1.23a11.38 11.38 0 0 1 6 0c2.29-1.55 3.3-1.23 3.3-1.23a4.3 4.3 0 0 1 .12 3.18 4.64 4.64 0 0 1 1.24 3.22c0 4.61-2.81 5.62-5.48 5.92a2.87 2.87 0 0 1 .82 2.23v3.3c0 .32.22.7.83.58A12 12 0 0 0 12 .5Z"/></svg>`;

  return `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>DockHop — 两步完成 Linux Docker 安全迁移</title>
  <meta name="description" content="零依赖 Go 单二进制 Linux Docker 迁移工具：端到端加密传输，失败自动事务回滚，21 个真实双机 CI 场景持续验证，用完自动清理无残留。">
  <link rel="icon" type="image/svg+xml" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 64 64'%3E%3Cdefs%3E%3ClinearGradient id='g' x1='0' y1='0' x2='1' y2='1'%3E%3Cstop offset='0%25' stop-color='%23ff7a2e'/%3E%3Cstop offset='100%25' stop-color='%239a2b08'/%3E%3C/linearGradient%3E%3C/defs%3E%3Cpath d='M10 31C16 10 40 8 51 22' fill='none' stroke='%23ff5b14' stroke-width='4.5' stroke-linecap='round'/%3E%3Cpath d='M44 21l8 2-2-8' fill='none' stroke='%23ff5b14' stroke-width='4' stroke-linecap='round' stroke-linejoin='round'/%3E%3Cpolygon points='32,26 48,35 32,44 16,35' fill='%23ffc9a3'/%3E%3Cpolygon points='16,35 32,44 32,59 16,50' fill='%23ff5b14'/%3E%3Cpolygon points='48,35 32,44 32,59 48,50' fill='url(%23g)'/%3E%3C/svg%3E">
  <style>
    :root {
      --paper: #f8f4ee;
      --sunk: #f3eee7;
      --surface: #ffffff;
      --surface-hover: #fffaf6;
      --ink: #1a0e08;
      --ink-deep: #140a05;
      --ink-2: #2a1309;
      --rust: #7a2306;
      --orange: #ff5b14;
      --orange-hot: #ff7a2e;
      --peach: #ffc9a3;
      --label: #c2410c;
      --text: #1a0e08;
      --text-2: rgba(26, 14, 8, 0.62);
      --text-3: rgba(26, 14, 8, 0.54);
      --hair: rgba(20, 10, 5, 0.08);
      --ex-line: rgba(20, 10, 5, 0.16);
      --shadow-card: 0 0 0 1px rgba(20, 10, 5, 0.055), 0 1px 2px rgba(20, 10, 5, 0.04), 0 18px 40px -28px rgba(80, 30, 5, 0.25);
      --shadow-lift: 0 0 0 1px rgba(20, 10, 5, 0.08), 0 1px 2px rgba(20, 10, 5, 0.05), 0 24px 44px -26px rgba(80, 30, 5, 0.34);
      --sans: "PingFang SC", "Hiragino Sans GB", "Noto Sans CJK SC", "Microsoft YaHei UI", -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
      --mono: "JetBrains Mono", "SFMono-Regular", ui-monospace, Menlo, Monaco, Consolas, monospace;
      --w: 880px;
      --w-wide: 1020px;
      --ok-bg: #e8f5ee;
      --ok-ink: #166534;
    }

    *, *::before, *::after { box-sizing: border-box; }
    html { scroll-behavior: smooth; }
    ::selection { background: rgba(255, 91, 20, 0.22); }
    body {
      margin: 0;
      font-family: var(--sans);
      background: var(--paper);
      color: var(--text);
      font-size: 16px;
      line-height: 1.55;
      -webkit-font-smoothing: antialiased;
      text-rendering: optimizeLegibility;
      overflow-x: clip;
    }
    a { color: inherit; text-decoration: none; }
    a:focus-visible, button:focus-visible {
      outline: 2px solid var(--label);
      outline-offset: 2px;
    }

    /* 悬浮居中毛玻璃顶栏 */
    .nav {
      position: fixed;
      top: 18px;
      left: 50%;
      transform: translateX(-50%);
      z-index: 50;
      width: min(740px, calc(100% - 32px));
      height: 50px;
      padding: 0 7px 0 16px;
      display: grid;
      grid-template-columns: 1fr auto 1fr;
      align-items: center;
      border-radius: 16px;
      background: rgba(20, 10, 5, 0.42);
      color: #fff6ef;
      backdrop-filter: blur(14px) saturate(140%);
      -webkit-backdrop-filter: blur(14px) saturate(140%);
      box-shadow: inset 0 1px rgba(255, 255, 255, 0.1), 0 0 0 1px rgba(255, 240, 228, 0.1);
      transition: background-color .25s ease, color .25s ease, box-shadow .25s ease;
    }
    .nav.on-light {
      background: rgba(255, 255, 255, 0.78);
      color: var(--ink);
      box-shadow: 0 0 0 1px rgba(20, 10, 5, 0.06), 0 8px 24px -14px rgba(80, 30, 5, 0.3);
    }
    .nav-logo {
      display: inline-flex;
      align-items: center;
      gap: 9px;
      font-size: 15.5px;
      font-weight: 700;
      letter-spacing: -0.03em;
      justify-self: start;
    }
    .nav-links {
      display: flex;
      align-items: center;
      gap: 24px;
      font-size: 14.5px;
      font-weight: 500;
      letter-spacing: -0.01em;
    }
    .nav-links a {
      position: relative;
      opacity: 0.84;
      transition: opacity .15s;
    }
    .nav-links a:hover { opacity: 1; }
    .nav-links a::after {
      content: "";
      position: absolute;
      left: 0;
      right: 0;
      bottom: -4px;
      height: 1.5px;
      background: currentColor;
      transform: scaleX(0);
      transform-origin: center;
      transition: transform .2s ease;
    }
    .nav-links a:hover::after { transform: scaleX(1); }
    .nav-right {
      justify-self: end;
      display: inline-flex;
      align-items: center;
      gap: 8px;
    }
    .nav-en {
      font-size: 12.5px;
      font-weight: 600;
      padding: 0 8px;
      height: 34px;
      display: inline-flex;
      align-items: center;
      border-radius: 9px;
      opacity: 0.78;
      transition: opacity .15s;
    }
    .nav-en:hover { opacity: 1; }
    .nav-gh {
      height: 36px;
      padding: 0 13px;
      border-radius: 11px;
      display: inline-flex;
      align-items: center;
      gap: 7px;
      font-size: 13.5px;
      font-weight: 600;
      letter-spacing: -0.01em;
      background: #fff6ef;
      color: var(--ink-deep);
      transition: transform .15s, background-color .2s, color .2s;
    }
    .nav-gh:hover { transform: translateY(-1px); }
    .nav.on-light .nav-gh {
      background: var(--ink-deep);
      color: #fff6ef;
    }

    /* 电影感落日炽橙 Hero */
    .hero-wrap {
      position: relative;
      padding: 132px 24px 0;
      background:
        radial-gradient(110% 62% at 50% 72%, rgba(255, 122, 46, 0.56), transparent 64%),
        linear-gradient(180deg,
          #140a05 0%,
          #1d0d06 20%,
          #4b1705 44%,
          #b83509 62%,
          #ff5b14 73%,
          #ff8238 82%,
          #ffc9a3 91%,
          #f8f4ee 100%
        );
      overflow: hidden;
    }
    .hero-grain {
      position: absolute;
      inset: 0;
      pointer-events: none;
      opacity: 0.2;
      background-image: url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='180' height='180'%3E%3Cfilter id='n'%3E%3CfeTurbulence type='fractalNoise' baseFrequency='0.85' numOctaves='3' stitchTiles='stitch'/%3E%3C/filter%3E%3Crect width='100%25' height='100%25' filter='url(%23n)' opacity='0.55'/%3E%3C/svg%3E");
      mix-blend-mode: overlay;
    }
    .hero-inner {
      position: relative;
      z-index: 2;
      max-width: var(--w-wide);
      margin: 0 auto;
      text-align: center;
    }
    .hero-pill {
      display: inline-flex;
      align-items: center;
      gap: 8px;
      padding: 6px 14px 6px 8px;
      border-radius: 999px;
      background: rgba(255, 246, 239, 0.09);
      box-shadow: inset 0 1px rgba(255, 255, 255, 0.14), 0 0 0 1px rgba(255, 224, 200, 0.16);
      color: #fff0e4;
      font-size: 13.5px;
      font-weight: 500;
      margin-bottom: 28px;
      transition: background-color .15s;
    }
    .hero-pill:hover { background: rgba(255, 246, 239, 0.15); }
    .hero-pill-badge {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      width: 22px;
      height: 22px;
      border-radius: 999px;
      background: rgba(20, 10, 5, 0.55);
    }
    .hero-pill strong { font-weight: 700; color: #fff6ef; }

    .hero-inner h1 {
      margin: 0 auto 22px;
      max-width: 920px;
      font-size: clamp(34px, 5.4vw, 72px);
      line-height: 1.1;
      font-weight: 700;
      letter-spacing: -0.04em;
      color: #fff6ef;
      text-wrap: balance;
    }
    .hero-sub {
      margin: 0 auto 34px;
      max-width: 560px;
      font-size: clamp(15.5px, 1.45vw, 18.5px);
      line-height: 1.62;
      letter-spacing: -0.01em;
      color: rgba(255, 240, 228, 0.9);
    }

    /* Hero 命令与主按钮并排 */
    .hero-actions {
      display: flex;
      flex-wrap: wrap;
      align-items: center;
      justify-content: center;
      gap: 12px;
      margin-bottom: 52px;
    }
    .cmd-pill {
      height: 48px;
      padding: 0 7px 0 16px;
      border-radius: 11px;
      background: var(--ink-deep);
      color: #fff6ef;
      display: inline-flex;
      align-items: center;
      gap: 12px;
      box-shadow: 0 0 0 1px rgba(255, 230, 210, 0.14), 0 14px 30px -14px rgba(20, 10, 5, 0.65);
      max-width: 100%;
    }
    .cmd-pill code {
      font-family: var(--mono);
      font-size: 13.8px;
      font-weight: 500;
      letter-spacing: -0.01em;
      white-space: nowrap;
      overflow-x: auto;
      scrollbar-width: none;
    }
    .cmd-pill code::-webkit-scrollbar { display: none; }
    .cmd-dollar {
      color: var(--orange-hot);
      user-select: none;
      margin-right: 8px;
    }
    .copy-ico {
      width: 34px;
      height: 34px;
      border: 0;
      border-radius: 7px;
      background: rgba(255, 246, 239, 0.1);
      color: #fff6ef;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      cursor: pointer;
      flex-shrink: 0;
      transition: background-color .15s, color .15s;
    }
    .copy-ico:hover { background: rgba(255, 246, 239, 0.18); }
    .copy-ico.copied { background: var(--orange); color: #ffffff; }

    .btn-light {
      height: 48px;
      padding: 0 20px;
      border-radius: 11px;
      background: #ffffff;
      color: var(--ink);
      font-size: 15px;
      font-weight: 600;
      letter-spacing: -0.01em;
      display: inline-flex;
      align-items: center;
      gap: 8px;
      box-shadow: 0 1px 2px rgba(20, 10, 5, 0.12), 0 14px 30px -14px rgba(80, 30, 5, 0.45);
      transition: transform .15s, background-color .15s;
    }
    .btn-light:hover { background: #fffaf6; transform: translateY(-1px); }

    /* 悬浮在落日地平线上的毛玻璃双机演示台 */
    .stage-tabs-wrap {
      display: flex;
      justify-content: center;
      margin-bottom: 18px;
    }
    .stage-tabs {
      display: inline-flex;
      flex-wrap: wrap;
      justify-content: center;
      gap: 4px;
      padding: 4px;
      border-radius: 13px;
      background: rgba(255, 246, 239, 0.46);
      backdrop-filter: blur(12px);
      -webkit-backdrop-filter: blur(12px);
      box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.48), 0 10px 26px -14px rgba(80, 30, 5, 0.3);
    }
    .stage-tab {
      height: 36px;
      padding: 0 15px;
      border: 0;
      border-radius: 10px;
      background: transparent;
      color: rgba(26, 14, 8, 0.78);
      font-family: var(--sans);
      font-size: 13.8px;
      font-weight: 600;
      cursor: pointer;
      transition: background-color .18s, color .18s, box-shadow .18s;
    }
    .stage-tab:hover { color: var(--ink); }
    .stage-tab[aria-selected="true"] {
      background: #ffffff;
      color: var(--ink);
      box-shadow: 0 2px 8px rgba(26, 14, 8, 0.12);
    }
    .stage-tab.rb[aria-selected="true"] {
      background: var(--ink-deep);
      color: #fff6ef;
    }

    .work-frame {
      position: relative;
      z-index: 3;
      max-width: var(--w-wide);
      margin: 0 auto;
      padding: 10px;
      border-radius: 26px;
      background: rgba(255, 255, 255, 0.62);
      backdrop-filter: blur(16px);
      -webkit-backdrop-filter: blur(16px);
      box-shadow: 0 0 0 1px rgba(255, 255, 255, 0.8), 0 1px 2px rgba(20, 10, 5, 0.06), 0 40px 90px -40px rgba(120, 40, 5, 0.48);
    }
    .work-stage {
      border-radius: 18px;
      background: #140a05;
      color: #fff6ef;
      padding: 20px;
      text-align: left;
      box-shadow: inset 0 1px rgba(255, 240, 228, 0.08);
    }
    .stage-meta {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
      padding-bottom: 14px;
      margin-bottom: 16px;
      border-bottom: 1px solid rgba(255, 232, 214, 0.1);
      font-size: 13.5px;
      color: rgba(255, 240, 228, 0.78);
    }
    .stage-dots {
      display: inline-flex;
      gap: 6px;
      flex-shrink: 0;
    }
    .stage-dots i {
      width: 10px;
      height: 10px;
      border-radius: 50%;
      background: rgba(255, 232, 214, 0.18);
      display: block;
    }
    .stage-grid {
      display: grid;
      grid-template-columns: minmax(0, 1fr) 74px minmax(0, 1fr);
      gap: 10px;
      align-items: stretch;
    }
    .pane {
      background: #1d1009;
      border: 1px solid rgba(255, 224, 200, 0.1);
      border-radius: 13px;
      overflow: hidden;
      display: flex;
      flex-direction: column;
    }
    .pane-head {
      padding: 9px 14px;
      background: rgba(255, 240, 228, 0.04);
      border-bottom: 1px solid rgba(255, 224, 200, 0.08);
      display: flex;
      justify-content: space-between;
      align-items: center;
      font-size: 12.5px;
    }
    .pane-title { font-weight: 600; color: #fff6ef; }
    .pane-host { font-family: var(--mono); font-size: 11.8px; color: #b99e8d; }
    .pane-body {
      margin: 0;
      padding: 15px 16px;
      font-family: var(--mono);
      font-size: 12.4px;
      line-height: 1.72;
      color: #f6ebe1;
      min-height: 236px;
      overflow-x: auto;
      white-space: pre;
      scrollbar-width: thin;
      scrollbar-color: rgba(255, 201, 163, 0.25) transparent;
    }
    .t-dim { color: #a78e7f; }
    .t-ok { color: #4ade80; }
    .t-accent { color: #ff8c42; }
    .t-peach { color: #ffc9a3; }
    .t-err { color: #fb7185; }

    .hop-bridge {
      display: flex;
      flex-direction: column;
      align-items: center;
      justify-content: center;
      gap: 7px;
      color: var(--orange-hot);
    }
    .hop-bridge svg { width: 66px; height: 48px; overflow: visible; }
    .hop-tag {
      font-size: 11.2px;
      font-weight: 600;
      color: var(--peach);
      text-align: center;
      line-height: 1.25;
    }
    .hop-bridge.rollback { color: #fb7185; }
    .hop-bridge.rollback .hop-tag { color: #fda4af; }
    .hop-dash {
      stroke-dasharray: 5 5;
      animation: hopFlow 1.5s linear infinite;
    }
    .hop-bridge.rollback .hop-dash { animation-direction: reverse; }
    @keyframes hopFlow { to { stroke-dashoffset: -20; } }
    @media (prefers-reduced-motion: reduce) {
      .hop-dash, .fs-glow { animation: none !important; }
    }

    /* 页面主体容器 */
    .container {
      width: min(var(--w), calc(100% - 48px));
      margin: 0 auto;
    }
    .container-wide {
      width: min(var(--w-wide), calc(100% - 48px));
      margin: 0 auto;
    }
    .section {
      padding-top: 124px;
    }
    .section-head {
      max-width: 720px;
      margin: 0 auto 44px;
      text-align: center;
    }
    .section-head h2 {
      margin: 0 0 12px;
      font-size: clamp(28px, 3.8vw, 44px);
      line-height: 1.1;
      font-weight: 700;
      letter-spacing: -0.035em;
      color: var(--ink);
    }
    .section-head p {
      margin: 0;
      font-size: 17px;
      line-height: 1.58;
      letter-spacing: -0.01em;
      color: var(--text-2);
    }

    /* Bento 1px 宫格（沿用 TasteSkill 的 .cells 质感） */
    .cells {
      display: grid;
      gap: 1px;
      background: var(--hair);
      border-radius: 20px;
      overflow: hidden;
      box-shadow: var(--shadow-card);
    }
    .cell {
      background: var(--surface);
      padding: 24px 26px;
    }
    .metrics-strip {
      padding-top: 56px;
    }
    .metrics-cells {
      grid-template-columns: repeat(4, minmax(0, 1fr));
    }
    .cell-k {
      font-size: 12.5px;
      font-weight: 600;
      color: var(--text-3);
      margin-bottom: 6px;
    }
    .cell-v {
      font-size: 22px;
      font-weight: 700;
      letter-spacing: -0.03em;
      color: var(--ink);
      font-variant-numeric: tabular-nums;
      margin-bottom: 4px;
    }
    .cell-s {
      font-size: 13px;
      color: var(--text-2);
      line-height: 1.45;
    }

    /* 4 张交替图文特性大卡（1:1 还原 TasteSkill 28px 圆角 + 暖桃/深棕画框 + 十字准星） */
    .feats {
      display: flex;
      flex-direction: column;
      gap: 28px;
    }
    .feature {
      background: var(--surface);
      border-radius: 28px;
      padding: 10px;
      box-shadow: var(--shadow-card);
      display: grid;
      grid-template-columns: 1.12fr 1fr;
      align-items: stretch;
      min-height: 416px;
      transition: box-shadow .25s ease;
    }
    .feature:hover { box-shadow: var(--shadow-lift); }
    .feature.flip { grid-template-columns: 1fr 1.12fr; }
    .feature.flip .feature-art { order: 2; }
    .feature.flip .feature-copy { order: 1; }

    .feature-art {
      position: relative;
      border-radius: 22px;
      padding: 28px 26px;
      display: flex;
      align-items: center;
      justify-content: center;
      overflow: hidden;
    }
    .feature-art.warm {
      background:
        radial-gradient(90% 80% at 50% 10%, rgba(255, 138, 76, 0.34), transparent 68%),
        linear-gradient(160deg, #ffd7bc 0%, #ffe9d8 52%, #fff5ee 100%);
    }
    .feature-art.dark {
      background:
        radial-gradient(85% 70% at 50% 95%, rgba(255, 91, 20, 0.52), transparent 66%),
        radial-gradient(75% 55% at 50% 0%, rgba(122, 35, 6, 0.45), transparent 64%),
        #140a05;
    }
    /* 角落建筑十字准星 + 同心圆环 */
    .fx-mark {
      position: absolute;
      font-family: var(--mono);
      font-size: 13px;
      line-height: 1;
      user-select: none;
      pointer-events: none;
      opacity: 0.48;
    }
    .feature-art.warm .fx-mark { color: var(--rust); }
    .feature-art.dark .fx-mark { color: var(--peach); }
    .fx-tl { top: 14px; left: 16px; }
    .fx-tr { top: 14px; right: 16px; }
    .fx-bl { bottom: 14px; left: 16px; }
    .fx-br { bottom: 14px; right: 16px; }
    .fx-rings {
      position: absolute;
      width: 310px;
      height: 310px;
      border-radius: 50%;
      border: 1px solid rgba(255, 255, 255, 0.32);
      pointer-events: none;
    }
    .feature-art.dark .fx-rings { border-color: rgba(255, 201, 163, 0.12); }
    .fx-rings::after {
      content: "";
      position: absolute;
      inset: 38px;
      border-radius: 50%;
      border: 1px solid inherit;
    }

    /* 画框内精致浮动卡片 */
    .mock {
      position: relative;
      z-index: 2;
      width: 100%;
      max-width: 376px;
      background: #ffffff;
      border-radius: 16px;
      box-shadow: 0 0 0 1px rgba(20, 10, 5, 0.08), 0 22px 44px -22px rgba(20, 10, 5, 0.36);
      overflow: hidden;
      color: var(--ink);
    }
    .mock-head {
      padding: 12px 16px;
      border-bottom: 1px solid var(--hair);
      display: flex;
      justify-content: space-between;
      align-items: center;
      font-size: 12.5px;
      font-weight: 600;
      color: var(--text-2);
    }
    .mock-tags {
      display: inline-flex;
      gap: 4px;
    }
    .mock-tags span {
      padding: 2px 6px;
      border-radius: 5px;
      background: var(--sunk);
      font-family: var(--mono);
      font-size: 11px;
      color: var(--text-2);
    }
    .mock-rows {
      padding: 6px 16px;
    }
    .mock-row {
      padding: 10px 0;
      border-bottom: 1px solid var(--hair);
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 10px;
    }
    .mock-row:last-child { border-bottom: 0; }
    .mock-main {
      display: flex;
      flex-direction: column;
      gap: 2px;
      min-width: 0;
    }
    .mock-title {
      font-size: 13px;
      font-weight: 600;
      color: var(--ink);
    }
    .mock-title.strike {
      font-family: var(--mono);
      font-size: 12px;
      text-decoration: line-through;
      color: var(--text-3);
      font-weight: 500;
    }
    .mock-sub {
      font-size: 12px;
      color: var(--text-2);
    }
    .badge-ok {
      flex-shrink: 0;
      padding: 3px 8px;
      border-radius: 7px;
      background: var(--ok-bg);
      color: var(--ok-ink);
      font-size: 11.5px;
      font-weight: 600;
      white-space: nowrap;
    }
    .badge-warm {
      flex-shrink: 0;
      padding: 3px 8px;
      border-radius: 7px;
      background: #fff0e5;
      color: var(--label);
      font-size: 11.5px;
      font-weight: 600;
      white-space: nowrap;
    }
    .mock-foot {
      padding: 10px 16px;
      background: #fdfbf8;
      border-top: 1px solid var(--hair);
      display: flex;
      justify-content: space-between;
      align-items: center;
      font-size: 12px;
      font-weight: 600;
    }
    .mock-foot .ok-txt { color: var(--ok-ink); }
    .mock-foot .dim-txt { color: var(--text-3); font-weight: 500; white-space: nowrap; }

    .feature-copy {
      padding: 40px 44px;
      display: flex;
      flex-direction: column;
      justify-content: center;
      gap: 14px;
    }
    .feature-copy h3 {
      margin: 0;
      font-size: clamp(24px, 2.5vw, 31px);
      line-height: 1.15;
      font-weight: 700;
      letter-spacing: -0.03em;
      color: var(--ink);
    }
    .feature-copy p {
      margin: 0;
      font-size: 15.8px;
      line-height: 1.66;
      color: var(--text-2);
    }

    /* 分叉对比区（仿 TasteSkill Example 正交分支） */
    .ex-prompt {
      max-width: 720px;
      margin: 0 auto;
      background: var(--surface);
      border-radius: 20px;
      padding: 22px 26px;
      box-shadow: var(--shadow-card);
    }
    .ex-prompt-k {
      font-size: 12.5px;
      font-weight: 700;
      color: var(--label);
      margin-bottom: 6px;
    }
    .ex-prompt p {
      margin: 0;
      font-size: 15.8px;
      line-height: 1.6;
      color: var(--ink);
      font-weight: 500;
    }
    .ex-fork {
      position: relative;
      height: 44px;
      max-width: 520px;
      margin: 0 auto;
    }
    .ex-fork::before {
      content: "";
      position: absolute;
      left: 50%;
      top: 0;
      width: 1px;
      height: 22px;
      background: var(--ex-line);
    }
    .ex-fork::after {
      content: "";
      position: absolute;
      left: 16%;
      right: 16%;
      top: 22px;
      height: 22px;
      border: 1px solid var(--ex-line);
      border-bottom: 0;
      border-radius: 12px 12px 0 0;
    }
    .ex-grid {
      display: grid;
      grid-template-columns: 1fr 1fr;
      gap: 20px;
      max-width: var(--w);
      margin: 0 auto;
    }
    .ex-col {
      display: flex;
      flex-direction: column;
      align-items: center;
      gap: 14px;
    }
    .ex-tag {
      padding: 6px 14px;
      border-radius: 10px;
      font-size: 13.5px;
      font-weight: 600;
    }
    .ex-tag.old { background: var(--sunk); color: var(--text-2); }
    .ex-tag.new { background: var(--ink-deep); color: #fff6ef; }
    .ex-card {
      width: 100%;
      flex: 1;
      background: var(--surface);
      border-radius: 22px;
      padding: 24px 26px;
      box-shadow: var(--shadow-card);
    }
    .ex-card.featured {
      box-shadow: 0 0 0 1px rgba(255, 91, 20, 0.2), 0 1px 2px rgba(20, 10, 5, 0.04), 0 22px 46px -26px rgba(180, 60, 10, 0.28);
    }
    .ex-list {
      list-style: none;
      margin: 0;
      padding: 0;
      display: flex;
      flex-direction: column;
      gap: 14px;
    }
    .ex-list li {
      display: flex;
      align-items: flex-start;
      gap: 10px;
      font-size: 14.6px;
      line-height: 1.55;
      color: var(--text-2);
    }
    .ex-card.featured .ex-list li { color: var(--ink); }
    .ex-dot {
      flex-shrink: 0;
      width: 20px;
      height: 20px;
      border-radius: 6px;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      font-size: 12px;
      font-weight: 700;
      margin-top: 2px;
    }
    .ex-dot.bad { background: var(--sunk); color: var(--text-3); }
    .ex-dot.good { background: #fff0e5; color: var(--label); }

    /* 命令切换卡 + 21 场景实测 */
    .install-card {
      background: var(--surface);
      border-radius: 24px;
      padding: 28px;
      box-shadow: var(--shadow-card);
    }
    .tabs {
      display: inline-flex;
      flex-wrap: wrap;
      gap: 4px;
      padding: 4px;
      border-radius: 13px;
      background: var(--sunk);
      margin-bottom: 18px;
    }
    .tab {
      height: 34px;
      padding: 0 14px;
      border: 0;
      border-radius: 10px;
      background: transparent;
      color: var(--text-2);
      font-family: var(--sans);
      font-size: 13.5px;
      font-weight: 600;
      cursor: pointer;
      transition: background-color .15s, color .15s, box-shadow .15s;
    }
    .tab:hover { color: var(--ink); }
    .tab[aria-selected="true"] {
      background: #ffffff;
      color: var(--ink);
      box-shadow: 0 1px 4px rgba(20, 10, 5, 0.1);
    }
    .install-note {
      margin: 0 0 14px;
      font-size: 14.5px;
      color: var(--text-2);
    }
    .install-note code, .faq-cell code {
      font-family: var(--mono);
      font-size: 12.8px;
      padding: 2px 6px;
      border-radius: 6px;
      background: var(--sunk);
      color: var(--ink);
    }
    .install-bar {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      padding: 12px 12px 12px 18px;
      border-radius: 12px;
      background: var(--ink-deep);
      color: #fff6ef;
    }
    .install-bar code {
      font-family: var(--mono);
      font-size: 14px;
      font-weight: 500;
      overflow-x: auto;
      white-space: nowrap;
      scrollbar-width: none;
    }
    .install-bar code::-webkit-scrollbar { display: none; }

    .ci-bento {
      margin-top: 24px;
      grid-template-columns: 1.35fr 1fr;
    }
    .ci-bento h3 {
      margin: 0 0 8px;
      font-size: 17px;
      font-weight: 700;
      letter-spacing: -0.02em;
    }
    .ci-bento p {
      margin: 0 0 16px;
      font-size: 14px;
      color: var(--text-2);
    }
    .pills {
      display: flex;
      flex-wrap: wrap;
      gap: 7px;
    }
    .pill {
      padding: 5px 11px;
      border-radius: 999px;
      background: var(--paper);
      box-shadow: 0 0 0 1px var(--hair);
      font-size: 12.8px;
      font-weight: 600;
      color: var(--ink);
    }
    .pill.mono {
      font-family: var(--mono);
      font-size: 12px;
      font-weight: 500;
    }
    .ci-more {
      display: inline-block;
      margin-top: 16px;
      font-size: 13.5px;
      font-weight: 600;
      color: var(--label);
    }
    .ci-more:hover { text-decoration: underline; }

    /* 2x3 Bento 常见问题（无折叠手风琴，一眼扫完） */
    .faq-cells {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
    .faq-cell h3 {
      margin: 0 0 8px;
      font-size: 16.5px;
      font-weight: 700;
      letter-spacing: -0.02em;
      color: var(--ink);
    }
    .faq-cell p {
      margin: 0;
      font-size: 14.5px;
      line-height: 1.62;
      color: var(--text-2);
    }
    .faq-cell a {
      color: var(--label);
      text-decoration: underline;
      text-underline-offset: 2px;
    }

    /* 暖纸过渡到深棕日出巨幅页脚 */
    .footer-band {
      margin-top: 124px;
      position: relative;
      background: var(--ink-deep);
      color: #fff6ef;
      padding: 88px 24px 0;
      overflow: hidden;
    }
    .footer-inner {
      position: relative;
      z-index: 2;
      max-width: var(--w);
      margin: 0 auto;
    }
    .foot-top {
      display: grid;
      grid-template-columns: 1.5fr 1fr 1fr;
      gap: 40px;
      padding-bottom: 56px;
    }
    .foot-cta h2 {
      margin: 0 0 10px;
      font-size: clamp(30px, 3.6vw, 48px);
      line-height: 1.08;
      font-weight: 700;
      letter-spacing: -0.04em;
      color: #fff6ef;
    }
    .foot-cta p {
      margin: 0 0 22px;
      font-size: 15.5px;
      color: rgba(255, 240, 228, 0.72);
    }
    .cmd-cream {
      display: inline-flex;
      align-items: center;
      gap: 12px;
      height: 46px;
      padding: 0 7px 0 16px;
      border-radius: 11px;
      background: var(--paper);
      color: var(--ink-deep);
      max-width: 100%;
    }
    .cmd-cream code {
      font-family: var(--mono);
      font-size: 13.5px;
      font-weight: 600;
      white-space: nowrap;
      overflow-x: auto;
      scrollbar-width: none;
    }
    .cmd-cream code::-webkit-scrollbar { display: none; }
    .cmd-cream .cmd-dollar { color: var(--label); }
    .cmd-cream .copy-ico {
      background: rgba(20, 10, 5, 0.08);
      color: var(--ink-deep);
    }
    .cmd-cream .copy-ico:hover { background: rgba(20, 10, 5, 0.14); }
    .cmd-cream .copy-ico.copied { background: var(--orange); color: #ffffff; }

    .foot-col h3 {
      margin: 0 0 14px;
      font-size: 14.5px;
      font-weight: 700;
      color: #fff6ef;
    }
    .foot-col ul {
      list-style: none;
      margin: 0;
      padding: 0;
      display: flex;
      flex-direction: column;
      gap: 10px;
    }
    .foot-col a {
      font-size: 14.5px;
      color: rgba(255, 240, 228, 0.68);
      transition: color .15s;
    }
    .foot-col a:hover { color: #fff6ef; }

    .foot-bar {
      padding: 22px 0 36px;
      border-top: 1px solid rgba(255, 240, 228, 0.12);
      display: flex;
      flex-wrap: wrap;
      justify-content: space-between;
      gap: 12px;
      font-size: 13.5px;
      color: #b9a69a;
    }

    /* 底部日出巨幅 DockHop 字标 */
    .foot-sunrise {
      position: relative;
      margin-top: 12px;
      padding: 28px 0 32px;
      text-align: center;
      user-select: none;
    }
    .fs-glow {
      position: absolute;
      left: 50%;
      bottom: -55px;
      transform: translateX(-50%);
      width: min(1180px, 130vw);
      height: 300px;
      border-radius: 50%;
      background: radial-gradient(50% 60% at 50% 62%, rgba(255, 91, 20, 0.88) 0%, rgba(184, 53, 9, 0.45) 46%, transparent 74%);
      filter: blur(28px);
      pointer-events: none;
      animation: emberPulse 7s ease-in-out infinite alternate;
    }
    @keyframes emberPulse {
      from { opacity: 0.78; transform: translateX(-50%) scale(0.97); }
      to { opacity: 1; transform: translateX(-50%) scale(1.03); }
    }
    .foot-wordmark {
      position: relative;
      z-index: 2;
      font-size: clamp(64px, 15.5vw, 210px);
      line-height: 0.96;
      font-weight: 800;
      letter-spacing: -0.055em;
      background: linear-gradient(180deg, #fff6ef 20%, #ffd7bc 100%);
      -webkit-background-clip: text;
      background-clip: text;
      color: transparent;
    }

    /* 响应式 */
    @media (max-width: 900px) {
      .nav {
        grid-template-columns: 1fr auto;
      }
      .nav-links { display: none; }
      .stage-grid { grid-template-columns: 1fr; }
      .hop-bridge {
        flex-direction: row;
        padding: 4px 0;
      }
      .hop-bridge svg {
        width: 44px;
        height: 28px;
        transform: rotate(90deg);
      }
      .metrics-cells { grid-template-columns: repeat(2, minmax(0, 1fr)); }
      .feature, .feature.flip {
        grid-template-columns: 1fr;
        min-height: 0;
      }
      .feature.flip .feature-art { order: 0; }
      .feature.flip .feature-copy { order: 1; }
      .feature-copy { padding: 28px 22px 26px; }
      .ex-fork { display: none; }
      .ex-grid {
        grid-template-columns: 1fr;
        margin-top: 20px;
      }
      .ci-bento { grid-template-columns: 1fr; }
      .faq-cells { grid-template-columns: 1fr; }
      .foot-top { grid-template-columns: 1fr; gap: 32px; }
    }
    @media (max-width: 560px) {
      .container, .container-wide { width: calc(100% - 32px); }
      .hero-wrap { padding: 108px 16px 0; }
      .hero-pill { font-size: 12.2px; padding: 5px 12px 5px 6px; }
      .hero-actions { flex-direction: column; width: 100%; }
      .cmd-pill {
        width: 100%;
        justify-content: space-between;
        gap: 6px;
        padding: 0 5px 0 11px;
      }
      .cmd-pill code { font-size: clamp(10.6px, 2.85vw, 12.6px); letter-spacing: -0.02em; }
      .cmd-dollar { margin-right: 4px; }
      .btn-light { width: 100%; justify-content: center; }
      .stage-tab { padding: 0 11px; font-size: 12.8px; height: 34px; }
      .work-frame { padding: 7px; border-radius: 20px; }
      .work-stage { padding: 14px; border-radius: 14px; }
      .pane-body {
        font-size: 11.4px;
        min-height: 196px;
        white-space: pre-wrap;
        word-break: break-word;
      }
      .section { padding-top: 84px; }
      .install-card { padding: 20px 18px; }
      .install-bar code { font-size: 12px; }
      .cmd-cream { width: 100%; justify-content: space-between; padding: 0 6px 0 12px; }
      .cmd-cream code { font-size: clamp(11px, 3.1vw, 13px); }
    }
  </style>
</head>
<body>
  <header class="nav" id="topNav">
    <a class="nav-logo" href="/" aria-label="DockHop 首页">
      ${logoSVG}
      <span>DockHop</span>
    </a>
    <nav class="nav-links" aria-label="主导航">
      <a href="#features">特性</a>
      <a href="#compare">对比</a>
      <a href="#install">命令</a>
      <a href="#faq">常见问题</a>
    </nav>
    <div class="nav-right">
      <a class="nav-en" href="${README_EN_URL}" target="_blank" rel="noopener">EN</a>
      <a class="nav-gh" href="${REPO_URL}" target="_blank" rel="noopener">
        ${ghIconSVG}
        <span>${safeVersion}</span>
      </a>
    </div>
  </header>

  <main>
    <div class="hero-wrap" id="hero">
      <div class="hero-grain" aria-hidden="true"></div>
      <div class="hero-inner">
        <a class="hero-pill" href="${APPS_CI_URL}" target="_blank" rel="noopener">
          <span class="hero-pill-badge">${logoSVG}</span>
          <span><strong>DockHop ${safeVersion}</strong> · 21 个真机双机 CI 场景全绿${heroPillCount}</span>
        </a>

        <h1>两步，把整套 Docker<br>安全搬去新服务器</h1>

        <p class="hero-sub">
          零依赖 Go 单二进制，无需配置 SSH、不拉取辅助镜像。旧机短暂停机打包即恢复，加密直传支持断点续传，迁入失败自动事务回滚，用完自动清理无残留。
        </p>

        <div class="hero-actions">
          <div class="cmd-pill">
            <code><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制运行命令">${copyIconSVG}</button>
          </div>
          <a class="btn-light" href="/run.sh">审查引导脚本 run.sh</a>
        </div>

        <div class="stage-tabs-wrap">
          <div class="stage-tabs" role="tablist" aria-label="切换迁移阶段演示">
            <button class="stage-tab" role="tab" aria-selected="true" data-stage="pack" type="button">1. 旧机打包</button>
            <button class="stage-tab" role="tab" aria-selected="false" data-stage="transfer" type="button">2. 加密直传</button>
            <button class="stage-tab" role="tab" aria-selected="false" data-stage="restore" type="button">3. 新机还原</button>
            <button class="stage-tab rb" role="tab" aria-selected="false" data-stage="rollback" type="button">模拟失败：自动回滚</button>
          </div>
        </div>

        <div class="work-frame">
          <div class="work-stage">
            <div class="stage-meta">
              <span class="stage-dots" aria-hidden="true"><i></i><i></i><i></i></span>
              <span id="stageCaption">只在打包数据时短暂停机，打包完源机立即恢复运行，导出镜像与传输不影响线上服务。</span>
            </div>
            <div class="stage-grid">
              <div class="pane">
                <div class="pane-head">
                  <span class="pane-title">旧服务器 · 迁出</span>
                  <span class="pane-host">root@old-vps</span>
                </div>
                <pre class="pane-body" id="termOld"></pre>
              </div>

              <div class="hop-bridge" id="hopBridge" aria-hidden="true">
                <svg viewBox="0 0 72 52">
                  <path class="hop-dash" d="M6 38 C 18 8, 54 8, 66 38" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round"/>
                  <path d="M59 34 L 66 39 L 68 31" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/>
                </svg>
                <span class="hop-tag" id="hopTag">HTTPS + age</span>
              </div>

              <div class="pane">
                <div class="pane-head">
                  <span class="pane-title">新服务器 · 迁入</span>
                  <span class="pane-host">root@new-vps</span>
                </div>
                <pre class="pane-body" id="termNew"></pre>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <div class="container-wide metrics-strip">
      <div class="cells metrics-cells">
        <div class="cell">
          <div class="cell-k">当前发行版</div>
          <div class="cell-v">${safeVersion}</div>
          <div class="cell-s">支持 x86_64 / arm64 / armv7</div>
        </div>
        ${metricSecond}
        <div class="cell">
          <div class="cell-k">每版真机双机 CI</div>
          <div class="cell-v">21 个场景</div>
          <div class="cell-s">跨 Docker 20.10 ↔ 27.5 ↔ 29</div>
        </div>
        <div class="cell">
          <div class="cell-k">零依赖与零残留</div>
          <div class="cell-v">单二进制</div>
          <div class="cell-s">不拉 alpine 辅助镜像，用完即删</div>
        </div>
      </div>
    </div>

    <section class="section" id="features">
      <div class="container">
        <div class="section-head">
          <h2>四条安全底线，敢在生产机上用</h2>
          <p>把隐蔽配置、弱网续传、失败回滚和双盘空间都做进主流程，不再提心吊胆地拼脚本。</p>
        </div>

        <div class="feats">
          <article class="feature">
            <div class="feature-art warm">
              <span class="fx-mark fx-tl" aria-hidden="true">+</span>
              <span class="fx-mark fx-tr" aria-hidden="true">+</span>
              <span class="fx-mark fx-bl" aria-hidden="true">+</span>
              <span class="fx-mark fx-br" aria-hidden="true">+</span>
              <span class="fx-rings" aria-hidden="true"></span>
              <div class="mock">
                <div class="mock-head">
                  <span>容器与 Compose 完整还原</span>
                  <span class="mock-tags"><span>API</span><span>原样重建</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">GPU / 设备与资源限制</span><span class="mock-sub">--gpus、--stop-timeout、健康检查</span></div>
                    <span class="badge-ok">✓ 保留</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">自定义网络与固定 IP</span><span class="mock-sub">172.20.0.10 · internal 隔离与别名</span></div>
                    <span class="badge-ok">✓ 保留</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">Compose 项目与外部引用</span><span class="mock-sub">compose.yml、.env 与相对路径文件</span></div>
                    <span class="badge-ok">✓ 保留</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">容器可写层未挂载改动</span><span class="mock-sub">新增、修改与删除记录一并重放</span></div>
                    <span class="badge-warm">自动捕获</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="ok-txt">✓ 迁完照常 compose up</span>
                  <span class="dim-txt">零配置漂移</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>完整保真，配置零遗漏</h3>
              <p>直接通过 Docker API 读取与重建容器原始配置，而不是粗糙拼凑命令行参数。GPU、自定义停止超时、固定 IP、匿名卷、Compose 项目以及容器内部未挂载但修改过的文件，全部原样迁到新机。</p>
            </div>
          </article>

          <article class="feature flip">
            <div class="feature-art dark">
              <span class="fx-mark fx-tl" aria-hidden="true">+</span>
              <span class="fx-mark fx-tr" aria-hidden="true">+</span>
              <span class="fx-mark fx-bl" aria-hidden="true">+</span>
              <span class="fx-mark fx-br" aria-hidden="true">+</span>
              <span class="fx-rings" aria-hidden="true"></span>
              <div class="mock">
                <div class="mock-head">
                  <span>WAL 事务日志回滚</span>
                  <span class="mock-tags"><span>fail</span><span>OOM</span><span>断电</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title strike">port-8090-conflict</span><span class="mock-sub">清理本次新建容器与自定义网络</span></div>
                    <span class="badge-ok">✓ 已撤销</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title strike">replaced-volume-data</span><span class="mock-sub">从已校验备份还原原有数据卷</span></div>
                    <span class="badge-ok">✓ 已还原</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title strike">existing-compose-stack</span><span class="mock-sub">被替换的原有服务恢复运行状态</span></div>
                    <span class="badge-ok">✓ 已恢复</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title strike">sigkill-mid-restore</span><span class="mock-sub">下次运行自动检测未完成日志并补救</span></div>
                    <span class="badge-ok">✓ 已接管</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="dim-txt">EngineID 绑定防误删</span>
                  <span class="ok-txt">0 残留 · 回到原样</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>失败自动回滚，零残留</h3>
              <p>对新服务器的每一处改动都先落盘写进事务日志。遇到端口冲突、配置报错、按 Ctrl+C，甚至进程被强杀或断电重启，DockHop 都能把本次迁入内容清理干净、把被替换的原有服务和数据放回原处。</p>
            </div>
          </article>

          <article class="feature">
            <div class="feature-art warm">
              <span class="fx-mark fx-tl" aria-hidden="true">+</span>
              <span class="fx-mark fx-tr" aria-hidden="true">+</span>
              <span class="fx-mark fx-bl" aria-hidden="true">+</span>
              <span class="fx-mark fx-br" aria-hidden="true">+</span>
              <span class="fx-rings" aria-hidden="true"></span>
              <div class="mock">
                <div class="mock-head">
                  <span>端到端加密与流式核验</span>
                  <span class="mock-tags"><span>TLS</span><span>age</span><span>SHA-256</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">一次性证书指纹绑定</span><span class="mock-sub">拒绝中间人劫持与错误端口连接</span></div>
                    <span class="badge-ok">✓ 已验证</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">age 加密 + 自动断点续传</span><span class="mock-sub">跨国或弱网断线后自动从断点继续</span></div>
                    <span class="badge-ok">✓ 已启用</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">边写盘边算 SHA-256</span><span class="mock-sub">防同密钥文件调包，免大文件二次读盘</span></div>
                    <span class="badge-ok">✓ 一致</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">卷与目录双端归档清点</span><span class="mock-sub">条目数、字节数与流摘要全程核对</span></div>
                    <span class="badge-ok">✓ 通过</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="ok-txt">✓ 两机直连，绝不经过第三方中转</span>
                  <span class="dim-txt">用完即毁</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>端到端加密与流式校验</h3>
              <p>数据只在新旧两台服务器之间加密直传，不经过任何中转。传输层采用证书指纹绑定的 HTTPS，迁移包与镜像文件经 age 加密，并在打包、下载、解包写入多道关卡持续核验完整性，断线自动续传。</p>
            </div>
          </article>

          <article class="feature flip">
            <div class="feature-art dark">
              <span class="fx-mark fx-tl" aria-hidden="true">+</span>
              <span class="fx-mark fx-tr" aria-hidden="true">+</span>
              <span class="fx-mark fx-bl" aria-hidden="true">+</span>
              <span class="fx-mark fx-br" aria-hidden="true">+</span>
              <span class="fx-rings" aria-hidden="true"></span>
              <div class="mock">
                <div class="mock-head">
                  <span>零依赖与双盘自适应</span>
                  <span class="mock-tags"><span>iStoreOS</span><span>NAS</span><span>VPS</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">静态 Go 单二进制</span><span class="mock-sub">不依赖系统库，不拉取 alpine 镜像</span></div>
                    <span class="badge-ok">✓ 离线可用</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">系统盘 /root 仅剩 1.2GB</span><span class="mock-sub">默认工作目录装不下，自动探测数据盘</span></div>
                    <span class="badge-warm">静默切盘</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">/mnt/nvme0n1/.dockhop-work</span><span class="mock-sub">自动借用 Docker 所在大盘暂存 420GB</span></div>
                    <span class="badge-ok">✓ 空间充足</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">任务结束自动清场</span><span class="mock-sub">自动删除二进制、临时包与空工作目录</span></div>
                    <span class="badge-ok">✓ 零残留</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="dim-txt">SHA-256 校验后运行</span>
                  <span class="ok-txt">不常驻 · 不留垃圾</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>零依赖、自动切盘与零残留</h3>
              <p>不安装任何常驻守护进程，也不需要拉取外部辅助镜像，国内机房与离线内网都能顺利运行。遇到软路由、NAS 或双盘 VPS 系统盘偏小时，会自动改用 Docker 所在大容量本地盘暂存，迁移结束自动清场。</p>
            </div>
          </article>
        </div>
      </div>
    </section>

    <section class="section" id="compare">
      <div class="container">
        <div class="section-head">
          <h2>为什么不自己手动 tar + scp？</h2>
          <p>单个静态容器手工搬很快，但只要碰上数据库卷、多个 Compose 和跨版本 Docker，坑全藏在切流之后。</p>
        </div>

        <div class="ex-prompt">
          <div class="ex-prompt-k">真实换机场景</div>
          <p>把一台运行着 1Panel、Halo、PostgreSQL 和 Nextcloud 的旧服务器（Docker 20.10），零遗漏迁移到另一台新版 Docker 29 服务器，同时尽量缩短业务停机时间。</p>
        </div>
        <div class="ex-fork" aria-hidden="true"></div>

        <div class="ex-grid">
          <div class="ex-col">
            <span class="ex-tag old">手动 tar / rsync / docker save</span>
            <div class="ex-card">
              <ul class="ex-list">
                <li><span class="ex-dot bad">×</span><span>容易漏迁匿名卷、自定义网络固定 IP、别名、GPU 与自定义 stop_timeout</span></li>
                <li><span class="ex-dot bad">×</span><span>容器可写层里临时改过但未挂载出来的文件直接丢失</span></li>
                <li><span class="ex-dot bad">×</span><span>往往全程停机直到镜像导出与跨机拷贝全部结束</span></li>
                <li><span class="ex-dot bad">×</span><span>跨国传几个 GB 断线重来，新机已有相同镜像也得傻传一遍</span></li>
                <li><span class="ex-dot bad">×</span><span>迁到一半遇到端口冲突或磁盘满，新机已改脏只能手工清理</span></li>
              </ul>
            </div>
          </div>

          <div class="ex-col">
            <span class="ex-tag new">使用 DockHop ${safeVersion}</span>
            <div class="ex-card featured">
              <ul class="ex-list">
                <li><span class="ex-dot good">✓</span><span>直连 Docker API 原样读取重建，保留全部运行参数与网络拓扑</span></li>
                <li><span class="ex-dot good">✓</span><span>自动捕获容器可写层新增、修改与删除记录并准确还原</span></li>
                <li><span class="ex-dot good">✓</span><span>仅在打包数据阶段短暂停机数秒，打包完源机立即恢复在线</span></li>
                <li><span class="ex-dot good">✓</span><span>自动跳过新机已有或可按摘要拉取的镜像，大文件断线自动续传</span></li>
                <li><span class="ex-dot good">✓</span><span>每步写入 WAL 事务日志，任何异常自动回滚到迁入前原样</span></li>
              </ul>
            </div>
          </div>
        </div>
      </div>
    </section>

    <section class="section" id="install">
      <div class="container">
        <div class="section-head">
          <h2>一条命令开跑，21 场景真机验收</h2>
          <p>按需切换常用参数；每次发版都在两台真实 Docker 宿主机上自动验收后才对外发布。</p>
        </div>

        <div class="install-card">
          <div class="tabs" role="tablist" aria-label="选择常用运行方式">
            <button class="tab" role="tab" aria-selected="true" data-cmd="basic" type="button">两步交互迁移</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="port" type="button">自定义端口 / 内网</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="auto" type="button">指定服务 / 自动确认</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="audit" type="button">先审查引导脚本</button>
          </div>
          <p class="install-note" id="cmdNote">在旧服务器选 <code>[1] 迁出</code>，在新服务器跑同一条命令选 <code>[2] 迁入</code> 粘贴链接即可。</p>
          <div class="install-bar">
            <code id="cmdText"><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" id="cmdCopyBtn" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制当前命令">${copyIconSVG}</button>
          </div>
        </div>

        <div class="cells ci-bento">
          <div class="cell">
            <h3>持续验收的真实应用与边界场景</h3>
            <p>涵盖多容器数据库依赖、跨项目共享网络、单服务 Compose、离线无仓库与特殊文件权限。</p>
            <div class="pills">
              <span class="pill">WordPress</span>
              <span class="pill">Nextcloud</span>
              <span class="pill">Gitea</span>
              <span class="pill">Vaultwarden</span>
              <span class="pill">Uptime Kuma</span>
              <span class="pill">Halo</span>
              <span class="pill">Memos</span>
              <span class="pill">1Panel 共享网络</span>
              <span class="pill">离线无仓库</span>
              <span class="pill">Digest 镜像</span>
              <span class="pill">硬链接 / ACL / 稀疏文件</span>
            </div>
          </div>
          <div class="cell">
            <h3>跨 Docker 版本双向兼容矩阵</h3>
            <p>覆盖 Docker 29 默认 containerd 镜像存储带来的导出格式与差异层变化。</p>
            <div class="pills">
              <span class="pill mono">20.10 → 29</span>
              <span class="pill mono">29 → 20.10</span>
              <span class="pill mono">20.10 → 27.5</span>
              <span class="pill mono">27.5 → 20.10</span>
              <span class="pill mono">29 → 29 (containerd)</span>
            </div>
            <a class="ci-more" href="${APPS_CI_URL}" target="_blank" rel="noopener">查看 GitHub Actions 实时验收记录 →</a>
          </div>
        </div>
      </div>
    </section>

    <section class="section" id="faq">
      <div class="container">
        <div class="section-head">
          <h2>常见问题</h2>
        </div>

        <div class="cells faq-cells">
          <div class="cell faq-cell">
            <h3>新服务器连不上旧服务器怎么办？</h3>
            <p>绝大多数情况是旧服务器未放行入站端口（默认 TCP <code>8080</code>）。在云安全组和防火墙放行端口，或使用 <code>out --port 9000</code> 换端口；NAT 或内网直连可加 <code>out --host 目标IP</code>。</p>
          </div>
          <div class="cell faq-cell">
            <h3>旧服务器会停机多久？</h3>
            <p>只在打包数据卷与挂载目录时短暂停机，打包完立刻恢复在线——小服务不到 1 秒，几百 MB 数据库约几十秒。导出镜像与跨机传输期间源机照常提供服务。</p>
          </div>
          <div class="cell faq-cell">
            <h3>系统盘很小（软路由 / NAS / 双盘 VPS）行吗？</h3>
            <p>可以。两端都会提前核算空间；当默认系统盘空间不足、而 Docker 数据目录位于另一块更大的本地盘时，会自动静默切盘暂存并自动清理，也可通过 <code>DOCKHOP_HOME</code> 手动指定。</p>
          </div>
          <div class="cell faq-cell">
            <h3>入口命令 <code>curl | bash</code> 安全吗？</h3>
            <p>引导脚本 <a href="/run.sh">/run.sh</a> 全文公开，且固定内嵌各架构二进制的 SHA-256 校验值，校验通过才运行、结束即删。也可直接从 GitHub Releases 下载并自行核对 <code>SHA256SUMS</code>。</p>
          </div>
          <div class="cell faq-cell">
            <h3>会上传我的服务器或业务数据吗？</h3>
            <p>绝不会。迁移数据只在你的两台服务器间加密直传。迁入成功仅向 <code>dockhop.run</code> 发一条空计数请求；失败日志上传默认关闭且深度脱敏。设 <code>DOCKHOP_NO_STATS=1</code> 可彻底关闭统计。</p>
          </div>
          <div class="cell faq-cell">
            <h3>支持哪些系统与架构？</h3>
            <p>支持 Linux <code>x86_64</code>、<code>arm64</code> 与 <code>armv7</code>，要求 Docker <code>20.10+</code> 与 root 权限；国内服务器自动优先走 Gitee 镜像下载程序，海外自动走 GitHub。</p>
          </div>
        </div>
      </div>
    </section>
  </main>

  <footer class="footer-band" id="siteFooter">
    <div class="footer-inner">
      <div class="foot-top">
        <div class="foot-cta">
          <h2>两步迁走 Docker</h2>
          <p>在旧服务器和新服务器终端里运行同一条命令。</p>
          <div class="cmd-cream">
            <code><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制运行命令">${copyIconSVG}</button>
          </div>
        </div>

        <div class="foot-col">
          <h3>文档与脚本</h3>
          <ul>
            <li><a href="/run.sh">审查引导脚本 run.sh</a></li>
            <li><a href="${REPO_URL}#readme" target="_blank" rel="noopener">中文使用文档</a></li>
            <li><a href="${README_EN_URL}" target="_blank" rel="noopener">English README</a></li>
            <li><a href="${CHANGELOG_URL}" target="_blank" rel="noopener">设计改动记录</a></li>
          </ul>
        </div>

        <div class="foot-col">
          <h3>项目</h3>
          <ul>
            <li><a href="${REPO_URL}" target="_blank" rel="noopener">GitHub 仓库</a></li>
            <li><a href="${GITEE_URL}" target="_blank" rel="noopener">Gitee 国内镜像</a></li>
            <li><a href="${APPS_CI_URL}" target="_blank" rel="noopener">21 场景 CI 验收</a></li>
            <li><a href="${ISSUES_URL}" target="_blank" rel="noopener">反馈问题</a></li>
          </ul>
        </div>
      </div>

      <div class="foot-bar">
        <span>DockHop ${safeVersion} · 用 Go 编写的零依赖 Docker 迁移工具</span>
        <span>GPL-3.0 开源许可证${hasCount ? ` · 累计完成 ${countText}迁移` : ""}</span>
      </div>
    </div>

    <div class="foot-sunrise" aria-hidden="true">
      <div class="fs-glow"></div>
      <div class="foot-wordmark">DockHop</div>
    </div>
  </footer>

  <script>
    (function () {
      var copyIcon = ${JSON.stringify(copyIconSVG)};
      var checkIcon = ${JSON.stringify(checkIconSVG)};

      /* 悬浮顶栏：根据当前所处深色/浅色区块实时切换毛玻璃配色 */
      var nav = document.getElementById("topNav");
      var horizon = document.querySelector(".work-frame");
      var footer = document.getElementById("siteFooter");
      function syncNavTheme() {
        if (!nav || !horizon) return;
        var navMid = 43;
        var overHero = horizon.getBoundingClientRect().top > navMid;
        var overFooter = footer ? footer.getBoundingClientRect().top <= navMid : false;
        nav.classList.toggle("on-light", !overHero && !overFooter);
      }
      window.addEventListener("scroll", syncNavTheme, { passive: true });
      window.addEventListener("resize", syncNavTheme, { passive: true });
      syncNavTheme();

      /* 双机迁移阶段切换 */
      var stages = {
        pack: {
          caption: "只在打包数据时短暂停机，打包完源机立即恢复运行，导出镜像与传输不影响线上服务。",
          tag: "准备就绪",
          mode: "",
          old: [
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "<span class='t-accent'>[1] 迁出</span>（在这台服务器上打包）",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 27.5 · Compose v2.32",
            "[2/6] 选择要迁移的服务 <span class='t-ok'>✓</span> halo, postgres",
            "[3/6] 读取配置 <span class='t-ok'>✓</span> 2 个容器 · 需要约 1.2GB",
            "[4/6] 停机打包数据 <span class='t-ok'>✓</span> 停机 8 秒（已恢复运行）",
            "[5/6] 打包镜像 · 2/2 halo:2.20 <span class='t-ok'>✓</span> 2 个镜像",
            "[6/6] 启动下载服务 <span class='t-accent'>● 等待新服务器连接</span>"
          ].join("\\n"),
          target: [
            "<span class='t-dim'># 在新服务器上执行同一条命令</span>",
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "",
            "<span class='t-dim'>等待旧服务器生成一次性加密迁移链接…</span>",
            "",
            "<span class='t-dim'>链接包含证书指纹与 age 解密密钥，</span>",
            "<span class='t-dim'>迁入成功或按 Esc 后立即失效。</span>"
          ].join("\\n")
        },
        transfer: {
          caption: "证书指纹绑定 HTTPS + age 流加密直传，弱网中断自动续传，边写盘边计算 SHA-256。",
          tag: "HTTPS + age",
          mode: "",
          old: [
            "[6/6] 启动下载服务",
            "  迁移链接：<span class='t-peach'>https://203.0.113.10:8080/a9f3…#AGE1…</span>",
            "",
            "  <span class='t-accent'>⚠ 请保持窗口开着，迁入成功后自动结束</span>",
            "",
            "新服务器正在下载 █████████░░░ 72% · 860MB/1.2GB",
            "  <span class='t-dim'>速率 68MB/s · 剩余约 5 秒</span>"
          ].join("\\n"),
          target: [
            "<span class='t-accent'>[2] 迁入</span>（从旧服务器恢复到这台机器）",
            "粘贴迁移链接：<span class='t-peach'>https://203.0.113.10:8080/a9f3…#AGE1…</span>",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 29.2 · Compose v2.34",
            "[2/6] 迁入前检查 <span class='t-ok'>✓</span> 空间、端口与网络无冲突",
            "  <span class='t-dim'>postgres:16 可按摘要直接拉取，跳过传输</span>",
            "[3/6] 下载迁移包 █████████░░░ 72% · 68MB/s"
          ].join("\\n")
        },
        restore: {
          caption: "解包核验全部归档摘要后才开始改动目标机；按 depends_on 顺序拉起并验活，旧机自动收尾。",
          tag: "已核验提交",
          mode: "",
          old: [
            "[6/6] 启动下载服务 <span class='t-ok'>✓</span> 新服务器已迁入成功",
            "",
            "<span class='t-ok'>✅ 迁出完成</span>",
            "  下载服务已关闭，迁移链接已失效",
            "  已自动清理临时打包文件与程序自身",
            "  源服务器停机耗时：8 秒（全部容器正常）"
          ].join("\\n"),
          target: [
            "[3/6] 下载迁移包 <span class='t-ok'>✓</span> 1.2GB · 校验通过",
            "[4/6] 加载镜像 <span class='t-ok'>✓</span> 2 个镜像（1 个仓库直拉）",
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 1 卷 · 1 目录 · 4,812 文件核对一致",
            "[6/6] 启动服务 <span class='t-ok'>✓</span> postgres → halo 均健康运行",
            "",
            "<span class='t-ok'>✅ 迁入成功</span>（已自动清理临时文件）"
          ].join("\\n")
        },
        rollback: {
          caption: "即使最后一步启动容器失败，WAL 事务日志也会自动清理本次改动并还原旧服务，新机不留残局。",
          tag: "触发回滚",
          mode: "rollback",
          old: [
            "[6/6] 启动下载服务",
            "  <span class='t-accent'>! 新服务器迁入失败：端口 8090 被占用</span>",
            "",
            "  这里继续保持等待：",
            "  在新服务器处理好端口冲突后，",
            "  用同一条链接重跑迁入即可（免重新下载）。"
          ].join("\\n"),
          target: [
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 已先备份原有数据卷与容器",
            "[6/6] 启动服务 <span class='t-err'>✗</span> halo 启动失败：TCP 8090 已占用",
            "",
            "<span class='t-accent'>正在按 WAL 事务日志自动回滚…</span>",
            "  <span class='t-ok'>✓</span> 删除本次新建容器、网络与数据",
            "  <span class='t-ok'>✓</span> 还原被替换的原有服务与数据卷",
            "",
            "<span class='t-err'>✗ 迁入失败，新服务器已完整回到迁入前原样</span>"
          ].join("\\n")
        }
      };

      var termOld = document.getElementById("termOld");
      var termNew = document.getElementById("termNew");
      var stageCaption = document.getElementById("stageCaption");
      var hopBridge = document.getElementById("hopBridge");
      var hopTag = document.getElementById("hopTag");
      var stageTabs = document.querySelectorAll(".stage-tab");

      function showStage(key) {
        var s = stages[key];
        if (!s) return;
        termOld.innerHTML = s.old;
        termNew.innerHTML = s.target;
        stageCaption.textContent = s.caption;
        hopTag.textContent = s.tag;
        hopBridge.className = "hop-bridge" + (s.mode ? " " + s.mode : "");
        stageTabs.forEach(function (btn) {
          btn.setAttribute("aria-selected", btn.dataset.stage === key ? "true" : "false");
        });
      }
      stageTabs.forEach(function (btn) {
        btn.addEventListener("click", function () { showStage(btn.dataset.stage); });
      });
      showStage("pack");

      /* 常用命令 Tab 切换 */
      var cmds = {
        basic: {
          note: "在旧服务器选 <code>[1] 迁出</code>，在新服务器跑同一条命令选 <code>[2] 迁入</code> 粘贴链接即可。",
          cmd: "bash <(curl -fsSL https://dockhop.run)"
        },
        port: {
          note: "安全组只放行特定端口，或两台机器在同一内网时，通过 <code>--port</code> 与 <code>--host</code> 指定直连地址。",
          cmd: "bash <(curl -fsSL https://dockhop.run) out --port 9000 --host 10.0.0.2"
        },
        auto: {
          note: "用 <code>--include</code> 跳过选择菜单，或在目标机用 <code>--yes</code> 自动按推荐策略处理常规预检项。",
          cmd: "bash <(curl -fsSL https://dockhop.run) out --include halo,postgres"
        },
        audit: {
          note: "想先完整阅读脚本和内嵌 SHA-256 校验值再运行，可直接拉取 <code>/run.sh</code> 审查。",
          cmd: "curl -fsSL https://dockhop.run/run.sh | less"
        }
      };
      var cmdNote = document.getElementById("cmdNote");
      var cmdText = document.getElementById("cmdText");
      var cmdCopyBtn = document.getElementById("cmdCopyBtn");
      var cmdTabs = document.querySelectorAll(".tab");
      cmdTabs.forEach(function (btn) {
        btn.addEventListener("click", function () {
          var item = cmds[btn.dataset.cmd];
          if (!item) return;
          cmdNote.innerHTML = item.note;
          cmdText.innerHTML = "<span class='cmd-dollar'>$</span>" + item.cmd.replace(/</g, "&lt;").replace(/>/g, "&gt;");
          cmdCopyBtn.dataset.copy = item.cmd;
          cmdTabs.forEach(function (t) {
            t.setAttribute("aria-selected", t === btn ? "true" : "false");
          });
        });
      });

      /* 统一一键复制 */
      document.querySelectorAll("[data-copy]").forEach(function (btn) {
        var timer;
        btn.addEventListener("click", function () {
          var val = btn.dataset.copy;
          function ok() {
            btn.innerHTML = checkIcon;
            btn.classList.add("copied");
            clearTimeout(timer);
            timer = setTimeout(function () {
              btn.innerHTML = copyIcon;
              btn.classList.remove("copied");
            }, 1600);
          }
          if (navigator.clipboard && navigator.clipboard.writeText) {
            navigator.clipboard.writeText(val).then(ok, fallback);
          } else {
            fallback();
          }
          function fallback() {
            var ta = document.createElement("textarea");
            ta.value = val;
            ta.style.position = "fixed";
            ta.style.opacity = "0";
            document.body.appendChild(ta);
            ta.select();
            try { document.execCommand("copy"); ok(); } catch (e) {}
            document.body.removeChild(ta);
          }
        });
      });
    })();
  </script>
</body>
</html>`;
}
