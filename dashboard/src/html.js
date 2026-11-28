// 零外部 CDN 依赖的单页外壳，所有脚本与样式通过同源 /assets/* 加载（满足无 unsafe-inline 的严格 CSP）。

export const PAGE_HTML = `<!doctype html>
<html lang="zh-CN" data-theme="dark">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta name="robots" content="noindex, nofollow" />
  <title>DockHop Ops Console</title>
  <link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='8' fill='%230ea5e9'/%3E%3Cpath d='M8 17h16v5a4 4 0 0 1-4 4h-8a4 4 0 0 1-4-4v-5zm3-7h4v5h-4v-5zm6 0h4v5h-4v-5z' fill='%23fff'/%3E%3C/svg%3E" />
  <link rel="stylesheet" href="/assets/app.css" />
</head>
<body>
  <div id="boot-screen" class="center-wrap">
    <div class="boot-card">
      <div class="brand-mark">DH</div>
      <div class="boot-text">正在检查会话…</div>
    </div>
  </div>

  <!-- 登录视图 -->
  <main id="login-view" class="center-wrap hidden">
    <section class="login-card" aria-labelledby="login-title">
      <div class="login-head">
        <div class="brand-row">
          <div class="brand-mark">DH</div>
          <div>
            <h1 id="login-title">DockHop 运维看板</h1>
            <p class="muted">dash.dockhop.run · Cloudflare D1 实时观测</p>
          </div>
        </div>
      </div>
      <div id="unconfigured-alert" class="alert alert-warn hidden">
        管理员密钥尚未配置，请先在 <code>dashboard/</code> 目录通过 <code>wrangler secret put</code> 配置
        <code>ADMIN_USER</code>、<code>ADMIN_PASS</code> 与 <code>SESSION_SECRET</code>。
      </div>
      <form id="login-form" autocomplete="on">
        <label class="field">
          <span>管理员账号</span>
          <input id="login-user" name="username" type="text" autocomplete="username" required autofocus placeholder="输入账号" />
        </label>
        <label class="field">
          <span>密码</span>
          <input id="login-pass" name="password" type="password" autocomplete="current-password" required placeholder="输入密码" />
        </label>
        <div id="login-error" class="alert alert-err hidden" role="alert"></div>
        <button id="login-btn" type="submit" class="btn btn-primary btn-block">登录控制台</button>
      </form>
      <div class="login-foot muted">
        会话采用 HttpOnly + Secure + SameSite=Strict 签名 Cookie，登录接口已启用每分钟 5 次限流保护。
      </div>
    </section>
  </main>

  <!-- 主看板视图 -->
  <div id="app-view" class="app-shell hidden">
    <header class="topbar">
      <div class="topbar-left">
        <div class="brand-mark sm">DH</div>
        <div class="brand-meta">
          <span class="brand-name">DockHop Ops</span>
          <span id="health-pill" class="pill pill-ok">D1 在线</span>
        </div>
      </div>
      <div class="topbar-controls">
        <div class="seg" role="group" aria-label="统计时间窗">
          <button type="button" class="seg-btn" data-days="7">7 天</button>
          <button type="button" class="seg-btn active" data-days="30">30 天</button>
          <button type="button" class="seg-btn" data-days="90">90 天</button>
        </div>
        <select id="version-select" class="select" aria-label="按版本筛选">
          <option value="">全部版本</option>
        </select>
        <button id="refresh-btn" type="button" class="btn btn-ghost" title="刷新数据">刷新</button>
        <div class="export-group">
          <button id="export-csv-btn" type="button" class="btn btn-ghost">导出 CSV</button>
          <button id="export-json-btn" type="button" class="btn btn-ghost">JSON</button>
        </div>
        <button id="theme-btn" type="button" class="btn btn-ghost" title="切换浅色/深色主题">浅色</button>
        <span id="admin-user-label" class="user-chip"></span>
        <button id="logout-btn" type="button" class="btn btn-danger-ghost">退出</button>
      </div>
    </header>

    <main class="container">
      <div id="schema-banner" class="alert alert-warn hidden"></div>
      <div id="toast" class="toast hidden" role="status"></div>

      <!-- 核心 KPI -->
      <section class="kpi-grid" aria-label="关键指标">
        <article class="card kpi-card">
          <div class="kpi-top">
            <span class="kpi-label" id="kpi-rate-label">近 30 天成功率</span>
            <span class="kpi-badge" id="kpi-rate-sample">样本 0</span>
          </div>
          <div class="kpi-val" id="kpi-rate">--</div>
          <div class="progress-track"><div id="kpi-rate-bar" class="progress-fill"></div></div>
          <div class="kpi-sub muted" id="kpi-rate-sub">历史累计成功率 --</div>
        </article>

        <article class="card kpi-card">
          <div class="kpi-top">
            <span class="kpi-label">累计成功迁移</span>
            <span class="kpi-badge ok" id="kpi-ok-delta">+0 窗口内</span>
          </div>
          <div class="kpi-val ok-text" id="kpi-ok">0</div>
          <div class="kpi-sub muted">按新服务器提交成功计数</div>
        </article>

        <article class="card kpi-card">
          <div class="kpi-top">
            <span class="kpi-label">累计动手后失败</span>
            <span class="kpi-badge err" id="kpi-fail-delta">+0 窗口内</span>
          </div>
          <div class="kpi-val err-text" id="kpi-fail">0</div>
          <div class="kpi-sub muted" id="kpi-top-point">最高频环节：暂无</div>
        </article>

        <article class="card kpi-card">
          <div class="kpi-top">
            <span class="kpi-label">脱敏故障日志</span>
            <button id="purge-btn" type="button" class="link-btn">清理过期</button>
          </div>
          <div class="kpi-val" id="kpi-reports">0 <span class="kpi-unit">/ 500</span></div>
          <div class="kpi-sub muted" id="kpi-reports-sub">保留最近 30 天 · 暂无记录</div>
        </article>
      </section>

      <!-- 趋势图 + 版本健康度 -->
      <section class="grid-12">
        <article class="card span-8">
          <div class="card-head">
            <div>
              <h2>每日迁移趋势</h2>
              <p class="muted" id="trend-subtitle">按 UTC 自然日统计成功（绿）与失败（红）事件，叠加日成功率折线</p>
            </div>
            <div class="legend">
              <span><i class="dot ok"></i>成功</span>
              <span><i class="dot err"></i>失败</span>
              <span><i class="dot sky"></i>成功率</span>
            </div>
          </div>
          <div class="chart-wrap" id="trend-chart-wrap">
            <div id="trend-chart"></div>
            <div id="chart-tooltip" class="chart-tooltip hidden"></div>
          </div>
        </article>

        <article class="card span-4">
          <div class="card-head">
            <div>
              <h2>版本健康度对比</h2>
              <p class="muted">快速发现新版本回归</p>
            </div>
          </div>
          <div id="version-list" class="list-body"></div>
        </article>
      </section>

      <!-- 失败环节分布 + 平台/模式分布 -->
      <section class="grid-12">
        <article class="card span-6">
          <div class="card-head">
            <div>
              <h2>失败环节分布</h2>
              <p class="muted">点击任意环节可直接筛选下方脱敏日志</p>
            </div>
            <span id="points-scope-badge" class="pill">全量累计</span>
          </div>
          <div id="points-list" class="list-body"></div>
        </article>

        <article class="card span-6">
          <div class="card-head">
            <div>
              <h2>平台与模式分布</h2>
              <p class="muted">基于已收到的脱敏错误日志统计</p>
            </div>
          </div>
          <div class="split-2">
            <div>
              <h3 class="subhead">运行平台</h3>
              <div id="platforms-list" class="list-body"></div>
            </div>
            <div>
              <h3 class="subhead">迁入 / 迁出</h3>
              <div id="modes-list" class="list-body"></div>
            </div>
          </div>
        </article>
      </section>

      <!-- 脱敏故障日志排查台 -->
      <section class="card">
        <div class="card-head wrap">
          <div>
            <h2>脱敏错误日志排查台</h2>
            <p class="muted">已自动剥离容器输出、密钥、IP、链接与主机名，仅用于故障定位</p>
          </div>
          <div class="filter-bar">
            <input id="filter-q" type="search" class="input" placeholder="搜索编号或日志关键字…" />
            <select id="filter-point" class="select">
              <option value="">全部环节</option>
            </select>
            <select id="filter-mode" class="select">
              <option value="">全部模式</option>
              <option value="in">迁入 (in)</option>
              <option value="out">迁出 (out)</option>
            </select>
            <select id="filter-platform" class="select">
              <option value="">全部平台</option>
            </select>
            <button id="filter-reset" type="button" class="btn btn-ghost">重置</button>
          </div>
        </div>
        <div class="table-wrap">
          <table class="table">
            <thead>
              <tr>
                <th>编号</th>
                <th>上报时间</th>
                <th>版本</th>
                <th>模式</th>
                <th>失败环节</th>
                <th>平台</th>
                <th>体积</th>
                <th class="right">操作</th>
              </tr>
            </thead>
            <tbody id="reports-tbody"></tbody>
          </table>
        </div>
        <div class="table-foot">
          <span id="reports-summary" class="muted">共 0 条记录</span>
          <div class="pager">
            <button id="prev-page" type="button" class="btn btn-ghost" disabled>上一页</button>
            <span id="page-info" class="muted">1 / 1</span>
            <button id="next-page" type="button" class="btn btn-ghost" disabled>下一页</button>
          </div>
        </div>
      </section>
    </main>

    <footer class="footer muted">
      <span>DockHop Ops Console · 数据来自 Cloudflare D1</span>
      <span id="updated-at">未刷新</span>
    </footer>
  </div>

  <!-- 侧滑脱敏日志查看抽屉 -->
  <div id="drawer-backdrop" class="backdrop hidden"></div>
  <aside id="log-drawer" class="drawer hidden" aria-label="日志详情">
    <div class="drawer-head">
      <div>
        <div class="drawer-title-row">
          <h2 id="drawer-id">R-00000000</h2>
          <span id="drawer-point" class="tag"></span>
          <span id="drawer-version" class="tag tag-sky"></span>
        </div>
        <p id="drawer-meta" class="muted"></p>
      </div>
      <div class="drawer-actions">
        <button id="copy-log-btn" type="button" class="btn btn-ghost">复制</button>
        <button id="download-log-btn" type="button" class="btn btn-ghost">下载</button>
        <button id="delete-log-btn" type="button" class="btn btn-danger">删除</button>
        <button id="close-drawer-btn" type="button" class="btn btn-ghost" aria-label="关闭">✕</button>
      </div>
    </div>
    <div class="drawer-toolbar">
      <input id="log-search" type="search" class="input" placeholder="在当前日志中筛选关键字…" />
      <span id="log-match-count" class="muted"></span>
    </div>
    <div id="log-viewer" class="log-viewer" tabindex="0"></div>
  </aside>

  <script src="/assets/app.js"></script>
</body>
</html>
`;
