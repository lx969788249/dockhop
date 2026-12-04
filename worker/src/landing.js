// dockhop.run 浏览器落地页：面向首次访问者的清晰引导页，零外部依赖、边缘毫秒直出。

const REPO_URL = "https://github.com/lx969788249/dockhop";
const GITEE_URL = "https://gitee.com/lx969788249/dockhop";
const APPS_CI_URL = "https://github.com/lx969788249/dockhop/actions/workflows/apps.yml";
const CHANGELOG_URL = "https://github.com/lx969788249/dockhop/blob/main/docs/changelog.md";
const README_EN_URL = "https://github.com/lx969788249/dockhop/blob/main/README_EN.md";
const ISSUES_URL = "https://github.com/lx969788249/dockhop/issues";
const SAFE_VERSION_RE = /^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?$/;

export function renderLanding({ version = "" } = {}) {
  const safeVersion = SAFE_VERSION_RE.test(version) ? `v${version}` : "最新版";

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
  <title>DockHop — 换服务器迁 Docker，两步完整搬走</title>
  <meta name="description" content="免费开源的 Linux Docker 搬家工具：新旧服务器各跑一条命令，容器、数据卷、挂载目录、网络和 Compose 配置自动加密直传，迁完就能直接用，失败自动还原。">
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
      --text-2: rgba(26, 14, 8, 0.64);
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
      width: min(720px, calc(100% - 32px));
      height: 50px;
      padding: 0 7px 0 16px;
      display: grid;
      grid-template-columns: 1fr auto 1fr;
      align-items: center;
      border-radius: 16px;
      background: rgba(20, 10, 5, 0.56);
      color: #fff6ef;
      backdrop-filter: blur(14px) saturate(140%);
      -webkit-backdrop-filter: blur(14px) saturate(140%);
      box-shadow: inset 0 1px rgba(255, 255, 255, 0.1), 0 0 0 1px rgba(255, 240, 228, 0.12);
      transition: background-color .15s ease, color .15s ease, box-shadow .15s ease;
    }
    .nav.on-light {
      background: rgba(255, 255, 255, 0.88);
      color: var(--ink);
      box-shadow: 0 0 0 1px rgba(20, 10, 5, 0.07), 0 8px 24px -14px rgba(80, 30, 5, 0.28);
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
    .nav-gh {
      justify-self: end;
      height: 36px;
      padding: 0 14px;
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

    /* 落日炽橙 Hero */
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
      padding: 6px 15px 6px 8px;
      border-radius: 999px;
      background: rgba(255, 246, 239, 0.09);
      box-shadow: inset 0 1px rgba(255, 255, 255, 0.14), 0 0 0 1px rgba(255, 224, 200, 0.16);
      color: #fff0e4;
      font-size: 13.5px;
      font-weight: 500;
      margin-bottom: 26px;
    }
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
      max-width: 900px;
      font-size: clamp(34px, 5.4vw, 72px);
      line-height: 1.1;
      font-weight: 700;
      letter-spacing: -0.04em;
      color: #fff6ef;
      text-wrap: balance;
    }
    .hero-sub {
      margin: 0 auto 34px;
      max-width: 580px;
      font-size: clamp(15.5px, 1.45vw, 18.5px);
      line-height: 1.65;
      letter-spacing: -0.01em;
      color: rgba(255, 240, 228, 0.92);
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
      padding: 0 22px;
      border-radius: 11px;
      background: #ffffff;
      color: var(--ink);
      font-size: 15px;
      font-weight: 600;
      letter-spacing: -0.01em;
      display: inline-flex;
      align-items: center;
      gap: 7px;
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
      color: rgba(255, 240, 228, 0.82);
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
      padding-top: 120px;
    }
    .section-head {
      max-width: 760px;
      margin: 0 auto 44px;
      text-align: center;
    }
    .section-head h2 {
      margin: 0 0 12px;
      font-size: clamp(28px, 3.8vw, 44px);
      line-height: 1.12;
      font-weight: 700;
      letter-spacing: -0.035em;
      color: var(--ink);
    }
    .section-head p {
      margin: 0;
      font-size: 16.8px;
      line-height: 1.62;
      letter-spacing: -0.01em;
      color: var(--text-2);
    }

    /* Bento 1px 宫格 */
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
      padding-top: 52px;
    }
    .metrics-cells {
      grid-template-columns: repeat(4, minmax(0, 1fr));
    }
    .cell-k {
      font-size: 12.5px;
      font-weight: 600;
      color: var(--label);
      margin-bottom: 6px;
    }
    .cell-v {
      font-size: 21px;
      font-weight: 700;
      letter-spacing: -0.03em;
      color: var(--ink);
      margin-bottom: 5px;
    }
    .cell-s {
      font-size: 13.2px;
      color: var(--text-2);
      line-height: 1.5;
    }

    /* 4 张交替图文特性大卡 */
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
      max-width: 380px;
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
      padding: 2px 7px;
      border-radius: 5px;
      background: var(--sunk);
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
      gap: 8px;
    }
    .mock-foot .ok-txt { color: var(--ok-ink); }
    .mock-foot .dim-txt { color: var(--text-3); font-weight: 500; white-space: nowrap; }

    .feature-copy {
      padding: 36px 34px;
      display: flex;
      flex-direction: column;
      justify-content: center;
      gap: 14px;
    }
    .feature-copy h3 {
      margin: 0;
      font-size: clamp(22px, 2.25vw, 27px);
      line-height: 1.22;
      font-weight: 700;
      letter-spacing: -0.03em;
      color: var(--ink);
    }
    .feature-copy p {
      margin: 0;
      font-size: 15.8px;
      line-height: 1.7;
      color: var(--text-2);
    }

    /* 分叉对比区 */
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
      line-height: 1.62;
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
      box-shadow: 0 0 0 1px rgba(255, 91, 20, 0.22), 0 1px 2px rgba(20, 10, 5, 0.04), 0 22px 46px -26px rgba(180, 60, 10, 0.28);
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
      line-height: 1.58;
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

    /* 命令切换卡 + 常见应用实测 */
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
      font-size: 14.8px;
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
      font-size: 14.2px;
      color: var(--text-2);
      line-height: 1.6;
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

    /* 2x3 Bento 常见问题 */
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
      line-height: 1.65;
      color: var(--text-2);
    }
    .faq-cell a {
      color: var(--label);
      text-decoration: underline;
      text-underline-offset: 2px;
    }

    /* 深棕日出巨幅页脚 */
    .footer-band {
      margin-top: 120px;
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
      grid-template-columns: 1.55fr 1fr 1fr;
      gap: 40px;
      padding-bottom: 56px;
    }
    .foot-cta h2 {
      margin: 0 0 10px;
      font-size: clamp(28px, 3.5vw, 44px);
      line-height: 1.1;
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
      .nav { grid-template-columns: 1fr auto; }
      .nav-links { display: none; }
      .stage-grid { grid-template-columns: 1fr; }
      .hop-bridge { flex-direction: row; padding: 4px 0; }
      .hop-bridge svg { width: 44px; height: 28px; transform: rotate(90deg); }
      .metrics-cells { grid-template-columns: repeat(2, minmax(0, 1fr)); }
      .feature, .feature.flip { grid-template-columns: 1fr; min-height: 0; }
      .feature.flip .feature-art { order: 0; }
      .feature.flip .feature-copy { order: 1; }
      .feature-copy { padding: 28px 22px 26px; }
      .ex-fork { display: none; }
      .ex-grid { grid-template-columns: 1fr; margin-top: 20px; }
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
      .cmd-cream { width: 100%; justify-content: space-between; gap: 6px; padding: 0 5px 0 11px; }
      .cmd-cream code { font-size: clamp(10.6px, 2.85vw, 12.6px); letter-spacing: -0.02em; }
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
      <a href="#workflow">怎么用</a>
      <a href="#features">为什么选它</a>
      <a href="#compare">对比手动</a>
      <a href="#faq">常见问题</a>
    </nav>
    <a class="nav-gh" href="${REPO_URL}" target="_blank" rel="noopener">
      ${ghIconSVG}
      <span>GitHub</span>
    </a>
  </header>

  <main>
    <div class="hero-wrap" id="hero">
      <div class="hero-grain" aria-hidden="true"></div>
      <div class="hero-inner">
        <div class="hero-pill">
          <span class="hero-pill-badge">${logoSVG}</span>
          <span><strong>免费开源</strong> · 专为 Linux 服务器与 NAS 打造的 Docker 搬家工具</span>
        </div>

        <h1>换服务器迁 Docker<br>两步就能完整搬走</h1>

        <p class="hero-sub">
          不用再手工导镜像、拷数据卷、翻配置文件。旧服务器选好要搬的服务，新服务器粘贴一条链接，容器、数据、网络和 Compose 配置自动原样搬过去，迁完就能直接用。
        </p>

        <div class="hero-actions">
          <div class="cmd-pill">
            <code><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制运行命令">${copyIconSVG}</button>
          </div>
          <a class="btn-light" href="${REPO_URL}#readme" target="_blank" rel="noopener">查看使用文档</a>
        </div>

        <div class="stage-tabs-wrap" id="workflow">
          <div class="stage-tabs" role="tablist" aria-label="查看迁移过程">
            <button class="stage-tab" role="tab" aria-selected="true" data-stage="pack" type="button">第一步：旧机打包</button>
            <button class="stage-tab" role="tab" aria-selected="false" data-stage="transfer" type="button">第二步：加密传输</button>
            <button class="stage-tab" role="tab" aria-selected="false" data-stage="restore" type="button">第三步：自动启动</button>
            <button class="stage-tab rb" role="tab" aria-selected="false" data-stage="rollback" type="button">万一失败怎么办？</button>
          </div>
        </div>

        <div class="work-frame">
          <div class="work-stage">
            <div class="stage-meta">
              <span class="stage-dots" aria-hidden="true"><i></i><i></i><i></i></span>
              <span id="stageCaption">旧服务器只在打包数据时短暂暂停几秒，打完包立刻恢复访问，不影响线上业务。</span>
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
                <span class="hop-tag" id="hopTag">加密直传</span>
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
          <div class="cell-k">零上手门槛</div>
          <div class="cell-v">只需两步</div>
          <div class="cell-s">旧机选服务、新机贴链接，全程中文提示不用配 SSH</div>
        </div>
        <div class="cell">
          <div class="cell-k">几乎不停服</div>
          <div class="cell-v">秒级停机</div>
          <div class="cell-s">只在打包数据时短暂停一下，打包完源机立刻恢复</div>
        </div>
        <div class="cell">
          <div class="cell-k">不怕搞砸</div>
          <div class="cell-v">失败自动还原</div>
          <div class="cell-s">哪怕中途报错或断电，新服务器自动回到迁移前原样</div>
        </div>
        <div class="cell">
          <div class="cell-k">干净利落</div>
          <div class="cell-v">用完即删</div>
          <div class="cell-s">不用装软件、不常驻后台，迁完自动清理所有临时文件</div>
        </div>
      </div>
    </div>

    <section class="section" id="features">
      <div class="container">
        <div class="section-head">
          <h2>搬 Docker 最怕的 4 件事，全替你兜底</h2>
          <p>不是简单把文件拷过去，而是把整套运行环境和失败兜底一次性做好。</p>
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
                  <span>本次搬家清单</span>
                  <span class="mock-tags"><span>原样迁移</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">容器镜像与原版本</span><span class="mock-sub">新机已有或仓库可拉时自动跳过传大文件</span></div>
                    <span class="badge-ok">✓ 已包含</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">数据库卷与挂载目录</span><span class="mock-sub">文件权限、属主、软硬链接完整保留</span></div>
                    <span class="badge-ok">✓ 已包含</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">端口、网络与显卡配置</span><span class="mock-sub">自定义网络、固定 IP、环境变量不遗漏</span></div>
                    <span class="badge-ok">✓ 已包含</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">Compose 与容器内改动</span><span class="mock-sub">compose.yml、.env 和容器内临时修改</span></div>
                    <span class="badge-warm">自动带走</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="ok-txt">✓ 迁完照常 docker compose 管理</span>
                  <span class="dim-txt">开箱即用</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>什么都不丢，迁完直接用</h3>
              <p>镜像、数据库数据卷、挂载目录、端口、环境变量、自定义网络和 Compose 项目一次打包带走，连你平时进容器里随手改过的文件也不会丢。新服务器不用重新搭环境，迁完直接访问就能用。</p>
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
                  <span>安全回滚保护</span>
                  <span class="mock-tags"><span>报错</span><span>断线</span><span>断电</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">新机端口被占导致启动失败</span><span class="mock-sub">自动删除本次新建的半成品容器和网络</span></div>
                    <span class="badge-ok">✓ 已清理</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">新机原本有同名数据库卷</span><span class="mock-sub">从迁移前自动留存的备份里完整还原</span></div>
                    <span class="badge-ok">✓ 已还原</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">新机原本运行中的旧业务</span><span class="mock-sub">自动恢复回迁移前的正常运行状态</span></div>
                    <span class="badge-ok">✓ 已恢复</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">中途 SSH 断开或意外断电</span><span class="mock-sub">下次运行自动识别并接着收拾干净</span></div>
                    <span class="badge-ok">✓ 自动兜底</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="dim-txt">先备份、再动手</span>
                  <span class="ok-txt">绝不留烂摊子</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>失败自动还原，不留残局</h3>
              <p>最怕迁到一半出错，新服务器被写得一团糟。DockHop 每次改动前都会先备份记录，无论遇到端口冲突、配置报错、手动取消还是意外断电，都会自动把新服务器完完整整恢复成迁移前的样子。</p>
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
                  <span>隐私安全与弱网续传</span>
                  <span class="mock-tags"><span>点对点</span><span>加密</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">新旧服务器直接加密传输</span><span class="mock-sub">绝不经过任何第三方中转服务器</span></div>
                    <span class="badge-ok">✓ 端到端</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">一次性临时迁移链接</span><span class="mock-sub">迁入成功自动销毁，随时可一键作废</span></div>
                    <span class="badge-ok">✓ 用完失效</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">跨国弱网断线自动续传</span><span class="mock-sub">传几个 GB 中途断了自动从断点接着下</span></div>
                    <span class="badge-ok">✓ 断点续传</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">自动核对文件完整无损</span><span class="mock-sub">确认每个文件一字不差才开始写入</span></div>
                    <span class="badge-ok">✓ 校验通过</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="ok-txt">✓ 数据始终只留在你的机器间</span>
                  <span class="dim-txt">安全放心</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>加密直传，断网也能续</h3>
              <p>数据只在新旧两台服务器之间点对点加密发送，不经过任何外部服务器。就算跨国线路波动、传几个 GB 半途断线也不用重来，会自动从断点继续下载并核对数据完整，迁完后链接立刻失效。</p>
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
                  <span>软路由 / NAS / VPS 都能用</span>
                  <span class="mock-tags"><span>免安装</span><span>零残留</span></span>
                </div>
                <div class="mock-rows">
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">不用装任何额外软件</span><span class="mock-sub">不需要配 SSH，不拉取国外辅助镜像</span></div>
                    <span class="badge-ok">✓ 国内直跑</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">小系统盘自动借用大硬盘</span><span class="mock-sub">系统盘空间不够时自动切到数据盘暂存</span></div>
                    <span class="badge-warm">自动切盘</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">主流硬件架构全支持</span><span class="mock-sub">x86 云服务器、ARM 软路由与树莓派通用</span></div>
                    <span class="badge-ok">✓ 全平台</span>
                  </div>
                  <div class="mock-row">
                    <div class="mock-main"><span class="mock-title">迁完自动打扫干净</span><span class="mock-sub">自动删除临时包和程序自身，不常驻后台</span></div>
                    <span class="badge-ok">✓ 零残留</span>
                  </div>
                </div>
                <div class="mock-foot">
                  <span class="dim-txt">Docker 20.10 到最新版均支持</span>
                  <span class="ok-txt">干净省心</span>
                </div>
              </div>
            </div>
            <div class="feature-copy">
              <h3>软路由和 NAS 也能轻松用</h3>
              <p>国内服务器自动走国内高速线路，不依赖任何系统库也不需要能连 Docker Hub。遇到软路由、NAS 或双盘 VPS 系统盘太小时，会自动借用 Docker 所在的大硬盘暂存文件，迁完自动清干净。</p>
            </div>
          </article>
        </div>
      </div>
    </section>

    <section class="section" id="compare">
      <div class="container">
        <div class="section-head">
          <h2>自己手动迁 vs 用 DockHop</h2>
          <p>偶尔搬一个小容器可以手工来，但只要机器上跑着数据库、博客和好几个 Compose 项目，省下的都是通宵排错的时间。</p>
        </div>

        <div class="ex-prompt">
          <div class="ex-prompt-k">常见换机场景</div>
          <p>旧 VPS 或 NAS 上跑着博客、网盘、密码库和数据库，想原封不动搬到新机器上，不想通宵踩坑，也不想网站长时间打不开。</p>
        </div>
        <div class="ex-fork" aria-hidden="true"></div>

        <div class="ex-grid">
          <div class="ex-col">
            <span class="ex-tag old">自己手工打包迁移</span>
            <div class="ex-card">
              <ul class="ex-list">
                <li><span class="ex-dot bad">×</span><span>挨个导镜像、打包数据卷、翻找挂载目录和 .env，折腾一两小时</span></li>
                <li><span class="ex-dot bad">×</span><span>自定义网络、固定 IP、匿名卷或容器里改过的配置经常跑起来才发现丢了</span></li>
                <li><span class="ex-dot bad">×</span><span>整个搬运期间业务一直停服，跨国传大文件断线一次就要重头再来</span></li>
                <li><span class="ex-dot bad">×</span><span>新机器万一端口冲突或启动失败，留下一堆半成品只能手工一点点删</span></li>
                <li><span class="ex-dot bad">×</span><span>新旧机器 Docker 版本跨度一大，经常莫名其妙报错起不来</span></li>
              </ul>
            </div>
          </div>

          <div class="ex-col">
            <span class="ex-tag new">用 DockHop 两步搬家</span>
            <div class="ex-card featured">
              <ul class="ex-list">
                <li><span class="ex-dot good">✓</span><span>一条命令交互勾选，容器、数据卷、目录、网络与 Compose 一次全搬走</span></li>
                <li><span class="ex-dot good">✓</span><span>容器里未挂载的临时修改与全部运行参数原样还原，迁完直接能访问</span></li>
                <li><span class="ex-dot good">✓</span><span>只在打包数据时短暂停几秒，打包完旧机器马上恢复正常访问</span></li>
                <li><span class="ex-dot good">✓</span><span>新机已有的镜像自动跳过不重传，大文件断线自动从断点接着下</span></li>
                <li><span class="ex-dot good">✓</span><span>任何一步出错自动回滚还原，新旧服务器跨版本迁移一样稳妥</span></li>
              </ul>
            </div>
          </div>
        </div>
      </div>
    </section>

    <section class="section" id="install">
      <div class="container">
        <div class="section-head">
          <h2>复制这一行，马上开始搬家</h2>
          <p>平时直接用默认交互向导就够了；有换端口、走内网或只搬单个服务的需求，也可以直接加参数。</p>
        </div>

        <div class="install-card">
          <div class="tabs" role="tablist" aria-label="选择使用场景">
            <button class="tab" role="tab" aria-selected="true" data-cmd="basic" type="button">最常用：两步交互搬家</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="port" type="button">换一个放行端口</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="lan" type="button">局域网 / 内网高速传</button>
            <button class="tab" role="tab" aria-selected="false" data-cmd="pick" type="button">只搬指定一两个服务</button>
          </div>
          <p class="install-note" id="cmdNote">旧服务器运行后选 <code>[1] 迁出</code>，新服务器跑同一条命令选 <code>[2] 迁入</code> 粘贴链接，全程中文提示跟着走。</p>
          <div class="install-bar">
            <code id="cmdText"><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" id="cmdCopyBtn" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制当前命令">${copyIconSVG}</button>
          </div>
        </div>

        <div class="cells ci-bento">
          <div class="cell">
            <h3>主流常见应用均已双机实测跑通</h3>
            <p>不只是简单容器——带数据库依赖、跨项目共享网络、面板安装的多容器应用，每次更新前都会在真实双机环境逐一实测。</p>
            <div class="pills">
              <span class="pill">WordPress</span>
              <span class="pill">Nextcloud</span>
              <span class="pill">1Panel</span>
              <span class="pill">Halo</span>
              <span class="pill">Vaultwarden</span>
              <span class="pill">Gitea</span>
              <span class="pill">Uptime Kuma</span>
              <span class="pill">Memos</span>
              <span class="pill">MySQL / PostgreSQL</span>
              <span class="pill">Redis</span>
            </div>
          </div>
          <div class="cell">
            <h3>老机器升级新机器，跨版本一样稳</h3>
            <p>支持从几年前的老版 Docker 直接迁到最新版，也支持从新版迁回老版，换系统升级更省心。</p>
            <div class="pills">
              <span class="pill mono">Docker 20.10 → 29</span>
              <span class="pill mono">Docker 29 → 20.10</span>
              <span class="pill mono">20.10 ↔ 27.5</span>
              <span class="pill">x86_64 / ARM64 / ARMv7</span>
            </div>
            <a class="ci-more" href="${APPS_CI_URL}" target="_blank" rel="noopener">查看每次发版的真实双机测试记录 →</a>
          </div>
        </div>
      </div>
    </section>

    <section class="section" id="faq">
      <div class="container">
        <div class="section-head">
          <h2>你可能还关心这些</h2>
        </div>

        <div class="cells faq-cells">
          <div class="cell faq-cell">
            <h3>新机器连不上旧机器怎么办？</h3>
            <p>多半是旧机器的防火墙或云安全组没放行 TCP <code>8080</code> 端口。放行后在新机器重新粘贴链接就行，也可以加 <code>out --port 9000</code> 换一个已放行的端口重新迁出。</p>
          </div>
          <div class="cell faq-cell">
            <h3>搬家过程中，我的网站要停多久？</h3>
            <p>只在打包数据的那一小会儿暂停——小服务不到 1 秒，几百 MB 数据库约几十秒，打包完旧机器立刻恢复访问。后面导出镜像和跨机传输期间，网站照常能打开。</p>
          </div>
          <div class="cell faq-cell">
            <h3>旧机器里的原数据会被删掉或弄坏吗？</h3>
            <p>不会。旧服务器全程只读打包，绝不删改你原有的容器和数据。就算迁到一半不想迁了，旧服务器里的服务也完好无损，照常运行。</p>
          </div>
          <div class="cell faq-cell">
            <h3>软路由、NAS 或小系统盘 VPS 能用吗？</h3>
            <p>可以。系统盘空间不够时，DockHop 会自动借用你 Docker 所在的大容量硬盘来做临时打包，迁完自动删掉临时文件，不占硬盘空间。</p>
          </div>
          <div class="cell faq-cell">
            <h3>数据安全吗？会不会传到别人服务器上？</h3>
            <p>完全不会。所有数据只在新旧两台服务器之间加密直传，不经任何中转服务器；迁完链接立刻作废。入口脚本 <a href="/run.sh">run.sh</a> 也完全公开，可随时查看。</p>
          </div>
          <div class="cell faq-cell">
            <h3>完全免费吗？需要提前装什么软件？</h3>
            <p>完全免费开源（GPL-3.0）。只要两台 Linux 服务器装好了 Docker，用 root 权限运行上面那一行命令就行，不需要提前装任何依赖，用完自动清理。</p>
          </div>
        </div>
      </div>
    </section>
  </main>

  <footer class="footer-band" id="siteFooter">
    <div class="footer-inner">
      <div class="foot-top">
        <div class="foot-cta">
          <h2>换机搬 Docker，<br>其实就这么简单</h2>
          <p>在旧机和新机的终端里运行同一条命令即可开始。</p>
          <div class="cmd-cream">
            <code><span class="cmd-dollar">$</span>bash &lt;(curl -fsSL https://dockhop.run)</code>
            <button class="copy-ico" type="button" data-copy="bash <(curl -fsSL https://dockhop.run)" aria-label="复制运行命令">${copyIconSVG}</button>
          </div>
        </div>

        <div class="foot-col">
          <h3>使用与文档</h3>
          <ul>
            <li><a href="${REPO_URL}#readme" target="_blank" rel="noopener">完整使用文档</a></li>
            <li><a href="${CHANGELOG_URL}" target="_blank" rel="noopener">版本更新记录</a></li>
            <li><a href="${README_EN_URL}" target="_blank" rel="noopener">English README</a></li>
            <li><a href="/run.sh">查看入口脚本 run.sh</a></li>
          </ul>
        </div>

        <div class="foot-col">
          <h3>开源项目</h3>
          <ul>
            <li><a href="${REPO_URL}" target="_blank" rel="noopener">GitHub 仓库</a></li>
            <li><a href="${GITEE_URL}" target="_blank" rel="noopener">Gitee 国内镜像</a></li>
            <li><a href="${APPS_CI_URL}" target="_blank" rel="noopener">双机测试记录</a></li>
            <li><a href="${ISSUES_URL}" target="_blank" rel="noopener">提建议 / 反馈问题</a></li>
          </ul>
        </div>
      </div>

      <div class="foot-bar">
        <span>DockHop ${safeVersion} · 免费开源的 Linux Docker 搬家工具</span>
        <span>GPL-3.0 开源许可证</span>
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
      var hero = document.getElementById("hero");
      var footer = document.getElementById("siteFooter");
      function syncNavTheme() {
        if (!nav || !hero) return;
        var navMid = 43;
        var overHero = hero.getBoundingClientRect().bottom > navMid + 24;
        var overFooter = footer ? footer.getBoundingClientRect().top <= navMid : false;
        nav.classList.toggle("on-light", !overHero && !overFooter);
      }
      window.addEventListener("scroll", syncNavTheme, { passive: true });
      window.addEventListener("resize", syncNavTheme, { passive: true });
      syncNavTheme();

      /* 双机迁移过程演示 */
      var stages = {
        pack: {
          caption: "旧服务器只在打包数据时短暂暂停几秒，打完包立刻恢复访问，不影响线上业务。",
          tag: "准备就绪",
          mode: "",
          old: [
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "<span class='t-accent'>[1] 迁出</span>（在这台服务器上打包）",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 27.5 · Compose v2",
            "[2/6] 选择要搬的服务 <span class='t-ok'>✓</span> halo, postgres",
            "[3/6] 核算空间与配置 <span class='t-ok'>✓</span> 2 个容器 · 约 1.2GB",
            "[4/6] 停机打包数据 <span class='t-ok'>✓</span> 仅停机 8 秒（已恢复运行）",
            "[5/6] 打包镜像 · 2/2 halo:2.20 <span class='t-ok'>✓</span> 2 个镜像",
            "[6/6] 启动下载服务 <span class='t-accent'>● 等待新服务器连接</span>"
          ].join("\\n"),
          target: [
            "<span class='t-dim'># 登录新服务器，运行同一条命令</span>",
            "<span class='t-dim'>$ bash &lt;(curl -fsSL https://dockhop.run)</span>",
            "",
            "<span class='t-dim'>旧服务器打包完会给出一条临时加密链接，</span>",
            "<span class='t-dim'>复制到新服务器里粘贴即可自动开始搬家。</span>",
            "",
            "<span class='t-dim'>迁完后链接自动失效，不用担心泄露。</span>"
          ].join("\\n")
        },
        transfer: {
          caption: "新旧两台服务器点对点加密直传，不经任何中转；传大文件断网自动续传，新机已有的镜像自动跳过。",
          tag: "加密直传",
          mode: "",
          old: [
            "[6/6] 启动下载服务",
            "  迁移链接：<span class='t-peach'>https://203.0.113.10:8080/a9f3…#密钥</span>",
            "",
            "  <span class='t-accent'>⚠ 请保持窗口开着，迁入成功后自动结束</span>",
            "",
            "新服务器正在下载 █████████░░░ 72% · 860MB/1.2GB",
            "  <span class='t-dim'>速率 68MB/s · 剩余约 5 秒</span>"
          ].join("\\n"),
          target: [
            "<span class='t-accent'>[2] 迁入</span>（从旧服务器恢复到这台机器）",
            "粘贴迁移链接：<span class='t-peach'>https://203.0.113.10:8080/a9f3…#密钥</span>",
            "",
            "[1/6] 检查环境 <span class='t-ok'>✓</span> Docker 29.2 · Compose v2",
            "[2/6] 迁入前检查 <span class='t-ok'>✓</span> 空间与端口无冲突",
            "  <span class='t-dim'>postgres:16 可直接从仓库拉取，跳过传输</span>",
            "[3/6] 下载迁移包 █████████░░░ 72% · 68MB/s"
          ].join("\\n")
        },
        restore: {
          caption: "确认数据完好无损后自动恢复卷和目录，按依赖顺序拉起所有容器；两边自动清理临时文件。",
          tag: "搬家完成",
          mode: "",
          old: [
            "[6/6] 启动下载服务 <span class='t-ok'>✓</span> 新服务器已迁入成功",
            "",
            "<span class='t-ok'>✅ 迁出完成</span>",
            "  临时链接已自动作废",
            "  已自动清理临时文件与程序自身",
            "  旧服务器数据完好，业务正常运行中"
          ].join("\\n"),
          target: [
            "[3/6] 下载迁移包 <span class='t-ok'>✓</span> 1.2GB · 校验完整",
            "[4/6] 加载镜像 <span class='t-ok'>✓</span> 2 个镜像已就位",
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 数据卷与目录已原样还原",
            "[6/6] 启动服务 <span class='t-ok'>✓</span> postgres → halo 运行正常",
            "",
            "<span class='t-ok'>✅ 迁入成功</span>（已自动清理所有临时文件）"
          ].join("\\n")
        },
        rollback: {
          caption: "万一最后一步发现端口被占或启动报错，新服务器会自动撤回所有改动、还原原有服务，绝不留烂摊子。",
          tag: "自动还原",
          mode: "rollback",
          old: [
            "[6/6] 启动下载服务",
            "  <span class='t-accent'>! 新服务器迁入失败：端口 8090 被占用</span>",
            "",
            "  这里继续保持等待：",
            "  在新服务器腾出端口后，用同一条链接",
            "  重跑一次迁入就行（已下好的包不用重下）。"
          ].join("\\n"),
          target: [
            "[5/6] 恢复数据 <span class='t-ok'>✓</span> 改动前已自动备份原有服务",
            "[6/6] 启动服务 <span class='t-err'>✗</span> halo 启动失败：8090 端口已被占用",
            "",
            "<span class='t-accent'>正在自动还原新服务器…</span>",
            "  <span class='t-ok'>✓</span> 删除本次新建的容器、网络与数据",
            "  <span class='t-ok'>✓</span> 放回被替换的原有服务与数据卷",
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

      /* 常用命令切换 */
      var cmds = {
        basic: {
          note: "旧服务器运行后选 <code>[1] 迁出</code>，新服务器跑同一条命令选 <code>[2] 迁入</code> 粘贴链接，全程中文提示跟着走。",
          cmd: "bash <(curl -fsSL https://dockhop.run)"
        },
        port: {
          note: "云服务器安全组没开默认 <code>8080</code> 端口时，用 <code>--port</code> 换成你已放行的任意端口。",
          cmd: "bash <(curl -fsSL https://dockhop.run) out --port 9000"
        },
        lan: {
          note: "同机房或局域网 NAS 之间换机，用 <code>--host</code> 指定内网 IP，直接跑满内网高速带宽。",
          cmd: "bash <(curl -fsSL https://dockhop.run) out --host 10.0.0.2"
        },
        pick: {
          note: "不想整机全搬，用 <code>--include</code> 直接指定要搬走的容器名或 Compose 项目名。",
          cmd: "bash <(curl -fsSL https://dockhop.run) out --include halo,postgres"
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
