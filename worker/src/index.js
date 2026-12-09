// dockhop.run：一行命令 bash <(curl -fsSL https://dockhop.run) 用的短地址。
//
// curl、wget 来访问时，直接返回仓库 main 分支上的 run.sh（在 Cloudflare 上缓存 5 分钟），并填上
// 成功完成迁移的次数和先从哪里下载程序；浏览器访问首页时返回项目介绍落地页（访问 /run.sh 仍可
// 查看完整引导脚本）。程序本身由 run.sh 从 Gitee 或 GitHub 下载，不经过这里。
//
// /count 是成功完成迁移的次数：程序开头的菜单显示它（通过一行命令运行时用 run.sh 里填好的，直接
// 运行程序时来这里读）；迁入成功时程序发一个空的 POST，次数加 1。
// /failed 是迁移失败的次数和固定错误点分布：迁出、迁入动手后失败时程序发 POST（可选携带 JSON
// {"point":"in:start"}，只认固定代号，不含任何服务器信息），failed 和对应错误点计数各加 1。
// /report 仅在用户于交互终端明确输入 y 同意后，接收经过深度脱敏的错误日志，返回短编号并存入 D1
//（不对外提供任何读取接口，仅开发者通过 D1 查询，且自动清理旧记录）。

import { renderLanding } from "./landing.js";

const SCRIPT = "https://raw.githubusercontent.com/lx969788249/dockhop/main/run.sh";
const REPO = "https://github.com/lx969788249/dockhop";
const VERSION_CACHE_KEY = "https://dockhop.run/__cache/version-v1";
const LANDING_FRESH_MS = 5 * 60 * 1000; // 5 分钟内直接命中内存缓存，过期后先返回旧值再后台刷新

let landingCache = null; // { version, html, fetchedAt }
let versionRefresh = null; // 进行中的后台刷新 Promise，避免并发穿透 GitHub

const POINT_RE = /^(in|out):[a-z_]{1,24}$/;
const PLATFORM_RE = /^[a-z0-9_/-]{1,32}$/;
const VERSION_RE = /^[0-9A-Za-z._-]{1,24}$/;
const MAX_REPORT_BODY = 96 * 1024;
const MAX_REPORT_LOG = 64 * 1024;
const MAX_REPORTS_KEEP = 500;
const REPORT_TTL_DAYS = 30;

// 剥离 ANSI/OSC 终端转义序列及 C0 控制字符（保留换行和制表符），防止维护者用 wrangler 查看 D1 日志时触发终端注入。
const ANSI_OSC_RE = /\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g;
const ANSI_CSI_RE = /\x1b\[[0-9;?]*[ -/]*[@-~]/g;
const ANSI_ESC_RE = /\x1b[@-Z\\-_]/g;
const CTRL_RE = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]/g;

function stripControlChars(s) {
  return s.replace(ANSI_OSC_RE, "").replace(ANSI_CSI_RE, "").replace(ANSI_ESC_RE, "").replace(CTRL_RE, "");
}

function clientVersion(ua) {
  const v = ua.slice("DockHop/".length).trim().slice(0, 24);
  return VERSION_RE.test(v) ? v : "unknown";
}

function utcDay(now = new Date()) {
  return now.toISOString().slice(0, 10);
}

// 命令行工具：curl、wget、PowerShell 之类。其他（浏览器）一律跳到项目页。
const isCLI = (ua) => /^(curl|wget|fetch|libfetch|httpie|python-requests|go-http-client|powershell)/i.test(ua) || ua === "";

const text = (body, status) =>
  new Response(body, { status, headers: { "content-type": "text/plain; charset=utf-8", "cache-control": "no-store" } });

export default {
  async fetch(request, env, ctx) {
    const url = new URL(request.url);
    // 明文 HTTP 不返回脚本：路上的人可以改掉它，而它是以 root 运行的，程序的校验值也写在它里面。
    // 不写 https:// 的老命令会先走 HTTP，跳到 https 之后 curl -L 会跟过去。
    if (url.protocol === "http:") {
      url.protocol = "https:";
      return Response.redirect(url.toString(), 301);
    }
    if (url.pathname === "/count") {
      return count(request, env);
    }
    if (url.pathname === "/failed" && request.method === "POST") {
      return recordFailed(request, env);
    }
    if (url.pathname === "/report" && request.method === "POST") {
      return recordReport(request, env);
    }
    if (url.pathname === "/health") {
      return health(env);
    }
    const cli = isCLI(request.headers.get("user-agent") ?? "");
    if (url.pathname !== "/" && url.pathname !== "/run.sh") {
      // 以前版本的 run.sh 会先来这里下载程序（现在不转发了）：命令行返回 404，它就马上改从 GitHub 下载。
      return cli ? text("没有这个地址\n", 404) : Response.redirect(REPO, 302);
    }
    if (url.pathname === "/" && !cli) {
      return serveLanding(request, ctx);
    }
    // 次数和脚本一起读，填进脚本里预留的 COUNT="" 这一行，程序开头的菜单直接显示，不用再来问
    // 一次（从国内访问这里常常要好几秒）。1 秒内读不到就不填，程序会自己再读。
    const [upstream, n] = await Promise.all([
      fetch(SCRIPT, { cf: { cacheTtl: 300, cacheEverything: true } }),
      within(readCount(env), 1000),
    ]);
    if (!upstream.ok) {
      return text(`echo "下载安装脚本失败（GitHub 返回 ${upstream.status}），请稍后重试" >&2; exit 1\n`, 502);
    }
    let script = await upstream.text();
    if (n !== null) {
      script = script.replace(/^COUNT=""$/m, `COUNT="${n}"`);
    }
    // 先从哪里下载程序：中国大陆先用 Gitee，其他地方（包括香港、澳门、台湾）先用 GitHub，省得
    // run.sh 先花 2 秒比速度。国家是 Cloudflare 本来就给每个请求标好的，不另外查，也不记录；
    // 不知道（XX）或者经过 Tor（T1）时不填，run.sh 照旧比一比。
    const country = request.cf?.country ?? "";
    const prefer = country === "CN" ? "gitee" : /^[A-Z]{2}$/.test(country) && country !== "XX" ? "github" : "";
    if (prefer) {
      script = script.replace(/^PREFER=""$/m, `PREFER="${prefer}"`);
    }
    return new Response(script, {
      headers: {
        "content-type": "text/plain; charset=utf-8",
        "cache-control": "public, max-age=300",
        "vary": "User-Agent",
        "x-content-type-options": "nosniff",
      },
    });
  },
  async scheduled(_event, env, ctx) {
    const task = pruneReports(env);
    if (ctx && typeof ctx.waitUntil === "function") {
      ctx.waitUntil(task);
      return;
    }
    await task;
  },
};

// serveLanding 为浏览器访问 https://dockhop.run 返回零外部依赖的落地页。
// 使用“实例内存缓存 HTML + 边缘缓存版本号 + 后台 SWR 刷新”，既避免阻塞等 GitHub，也保证发版新页面立刻生效、绝不与 CLI run.sh 混缓存。
async function serveLanding(request, ctx) {
  const now = Date.now();
  let html;
  if (landingCache) {
    html = landingCache.html;
    if (now - landingCache.fetchedAt >= LANDING_FRESH_MS) {
      scheduleVersionRefresh(ctx);
    }
  } else {
    const edge = await readEdgeCachedVersion();
    if (edge) {
      landingCache = { version: edge.version, html: renderLanding({ version: edge.version }), fetchedAt: edge.fetchedAt };
      html = landingCache.html;
      if (now - edge.fetchedAt >= LANDING_FRESH_MS) {
        scheduleVersionRefresh(ctx);
      }
    } else {
      const task = refreshLatestVersion();
      if (ctx && typeof ctx.waitUntil === "function") {
        ctx.waitUntil(task);
      }
      const version = (await within(task, 800)) ?? "";
      html = landingCache ? landingCache.html : renderLanding({ version });
    }
  }
  return new Response(request.method === "HEAD" ? null : html, {
    status: 200,
    headers: {
      "content-type": "text/html; charset=utf-8",
      "cache-control": "public, max-age=300, stale-while-revalidate=86400",
      "vary": "User-Agent",
      "strict-transport-security": "max-age=31536000",
      "x-content-type-options": "nosniff",
      "referrer-policy": "no-referrer",
      "permissions-policy": "camera=(), microphone=(), geolocation=()",
      "content-security-policy":
        "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline' https://static.cloudflareinsights.com; connect-src 'self' https://cloudflareinsights.com; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
    },
  });
}

function scheduleVersionRefresh(ctx) {
  const task = refreshLatestVersion();
  if (ctx && typeof ctx.waitUntil === "function") {
    ctx.waitUntil(task);
  }
}

function refreshLatestVersion() {
  if (versionRefresh) return versionRefresh;
  versionRefresh = (async () => {
    const version = await readLatestVersion();
    const now = Date.now();
    if (version) {
      if (!landingCache || landingCache.version !== version) {
        landingCache = { version, html: renderLanding({ version }), fetchedAt: now };
      } else {
        landingCache.fetchedAt = now;
      }
      await writeEdgeCachedVersion(version, now);
      return version;
    }
    // GitHub 临时抖动时保留上次已知版本号，仅后移刷新时间避免每次请求都穿透重试。
    if (landingCache) {
      landingCache.fetchedAt = now;
      return landingCache.version;
    }
    return "";
  })().finally(() => {
    versionRefresh = null;
  });
  return versionRefresh;
}

async function readEdgeCachedVersion() {
  const cache = globalThis.caches?.default;
  if (!cache) return null;
  try {
    const hit = await cache.match(new Request(VERSION_CACHE_KEY));
    if (!hit) return null;
    const version = (await hit.text()).trim();
    if (!version) return null;
    const fetchedAt = Number.parseInt(hit.headers.get("x-fetched-at") ?? "0", 10);
    return { version, fetchedAt: Number.isFinite(fetchedAt) ? fetchedAt : 0 };
  } catch {
    return null;
  }
}

async function writeEdgeCachedVersion(version, fetchedAt) {
  const cache = globalThis.caches?.default;
  if (!cache) return;
  try {
    await cache.put(
      new Request(VERSION_CACHE_KEY),
      new Response(version, {
        headers: {
          "content-type": "text/plain; charset=utf-8",
          "cache-control": "public, max-age=86400",
          "x-fetched-at": String(fetchedAt),
        },
      })
    );
  } catch {
    // 边缘缓存写入失败不影响主链路
  }
}

// 仅供单元测试隔离模块级缓存状态。
export function _resetLandingCacheForTest() {
  landingCache = null;
  versionRefresh = null;
}

async function readLatestVersion() {
  try {
    const resp = await fetch(SCRIPT, { cf: { cacheTtl: 300, cacheEverything: true } });
    if (!resp.ok) {
      await resp.body?.cancel();
      return "";
    }
    const text = await resp.text();
    return text.match(/^VERSION="([^"]+)"$/m)?.[1] ?? "";
  } catch {
    return "";
  }
}

// count 读出或增加成功完成迁移的次数。出了问题（例如免费额度用完）返回 503，程序会当作
// 读不到：菜单里不显示这一行，迁移照常进行。
async function count(request, env) {
  if (request.method !== "POST") {
    const n = await readCount(env);
    return n === null ? text("暂时读不到\n", 503) : text(`${n}\n`, 200);
  }
  return bump(request, env);
}

// allowClient 检查请求来自 DockHop 且未触发速率限制（同一个地址一分钟合计最多 5 次）。
async function allowClient(request, env) {
  const ua = request.headers.get("user-agent") ?? "";
  if (!ua.startsWith("DockHop/")) {
    return { ok: false, status: 403, ua };
  }
  const ip = request.headers.get("cf-connecting-ip") ?? "";
  const { success } = await env.LIMIT.limit({ key: ip });
  if (!success) {
    return { ok: false, status: 429, ua };
  }
  return { ok: true, status: 200, ua };
}

// bump 把成功次数加 1，并按天与版本汇总（原子 batch 写入；新表尚未迁移时自动降级到只更新 counter）。
async function bump(request, env) {
  try {
    const auth = await allowClient(request, env);
    if (auth.ok) {
      const updateCounter = env.DB.prepare("UPDATE counter SET n = n + 1");
      const day = utcDay();
      const version = clientVersion(auth.ua);
      const updateDaily = env.DB.prepare(
        "INSERT INTO daily_stats (day, version, n, failed) VALUES (?, ?, 1, 0) ON CONFLICT(day, version) DO UPDATE SET n = n + 1"
      ).bind(day, version);
      if (typeof env.DB.batch === "function") {
        try {
          await env.DB.batch([updateCounter, updateDaily]);
        } catch {
          await updateCounter.run();
        }
      } else {
        await updateCounter.run();
      }
    }
    return new Response(null, { status: 204 });
  } catch {
    return text("暂时记不了\n", 503);
  }
}

// recordFailed 原子记录一次失败、错误点分布及按天/版本维度汇总（兼容旧版空请求体及未迁移 D1）。
async function recordFailed(request, env) {
  try {
    const auth = await allowClient(request, env);
    if (!auth.ok) {
      return new Response(null, { status: 204 });
    }
    let point = "";
    try {
      const raw = (await request.text()).slice(0, 512);
      if (raw) {
        const data = JSON.parse(raw);
        if (typeof data?.point === "string" && POINT_RE.test(data.point)) {
          point = data.point;
        }
      }
    } catch {
      // 旧版客户端发空请求体或非 JSON 时忽略，照常记总失败数
    }
    const day = utcDay();
    const version = clientVersion(auth.ua);
    const updateCounter = env.DB.prepare("UPDATE counter SET failed = failed + 1");
    const updatePoint = point
      ? env.DB.prepare("INSERT INTO failure_points (point, n) VALUES (?, 1) ON CONFLICT(point) DO UPDATE SET n = n + 1").bind(point)
      : null;
    const updateDaily = env.DB.prepare(
      "INSERT INTO daily_stats (day, version, n, failed) VALUES (?, ?, 0, 1) ON CONFLICT(day, version) DO UPDATE SET failed = failed + 1"
    ).bind(day, version);
    const updateVerPoint = point
      ? env.DB.prepare(
          "INSERT INTO version_failure_points (version, point, n) VALUES (?, ?, 1) ON CONFLICT(version, point) DO UPDATE SET n = n + 1"
        ).bind(version, point)
      : null;

    if (typeof env.DB.batch === "function") {
      const full = [updateCounter, updateDaily];
      if (updatePoint) full.push(updatePoint, updateVerPoint);
      try {
        await env.DB.batch(full);
        return new Response(null, { status: 204 });
      } catch {
        // 新版按天/版本表尚未迁移时，降级到 counter + failure_points，仍保持原子写入
        if (updatePoint) {
          try {
            await env.DB.batch([updateCounter, updatePoint]);
            return new Response(null, { status: 204 });
          } catch {
            // failure_points 也尚未迁移时退回只更新 counter
          }
        }
      }
    }
    await updateCounter.run();
    if (updatePoint) {
      try {
        await updatePoint.run();
      } catch {
        // 新表尚未迁移时不拖累主计数
      }
    }
    return new Response(null, { status: 204 });
  } catch {
    return text("暂时记不了\n", 503);
  }
}

// recordReport 接收经用户明确同意上传的脱敏错误日志，存入 D1 并返回短编号（仅开发者可查）。
async function recordReport(request, env) {
  try {
    const auth = await allowClient(request, env);
    if (!auth.ok) {
      return text(auth.status === 429 ? "请求过于频繁\n" : "拒绝访问\n", auth.status);
    }
    const cl = Number(request.headers.get("content-length") ?? "0");
    if (Number.isFinite(cl) && cl > MAX_REPORT_BODY) {
      return text("日志过大\n", 413);
    }
    const raw = await request.text();
    if (raw.length > MAX_REPORT_BODY) {
      return text("日志过大\n", 413);
    }
    let data;
    try {
      data = JSON.parse(raw);
    } catch {
      return text("格式不对\n", 400);
    }
    if (typeof data?.log !== "string" || data.log.trim() === "") {
      return text("缺少日志内容\n", 400);
    }
    const version = clientVersion(auth.ua);
    const mode = data.mode === "out" || data.mode === "in" ? data.mode : "";
    const point = typeof data.point === "string" && POINT_RE.test(data.point) ? data.point : "";
    const platform = typeof data.platform === "string" && PLATFORM_RE.test(data.platform) ? data.platform : "";
    const log = stripControlChars(data.log).slice(0, MAX_REPORT_LOG);
    const id = reportID();
    const createdAt = new Date().toISOString();

    await env.DB.prepare(
      "INSERT INTO reports (id, created_at, version, platform, mode, point, log) VALUES (?, ?, ?, ?, ?, ?, ?)"
    )
      .bind(id, createdAt, version, platform, mode, point, log)
      .run();

    // 写入后顺带清理过期记录；另外由定时任务（scheduled）每日独立清理，确保零上报时也兑现 30 天留存。
    try {
      await pruneReports(env);
    } catch {
      // 清理失败不影响返回编号
    }
    return text(`${id}\n`, 201);
  } catch {
    return text("暂时收不了\n", 503);
  }
}

async function pruneReports(env) {
  const cutoff = new Date(Date.now() - REPORT_TTL_DAYS * 86400 * 1000).toISOString();
  await env.DB.prepare(
    `DELETE FROM reports WHERE created_at < ?
     OR id NOT IN (SELECT id FROM reports ORDER BY created_at DESC LIMIT ${MAX_REPORTS_KEEP})`
  )
    .bind(cutoff)
    .run();
}

function reportID() {
  const b = new Uint8Array(4);
  crypto.getRandomValues(b);
  return "R-" + Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

const HEALTH_CHECKS = [
  "SELECT n, failed FROM counter LIMIT 1",
  "SELECT day, version, n, failed FROM daily_stats LIMIT 1",
  "SELECT point, n FROM failure_points LIMIT 1",
  "SELECT version, point, n FROM version_failure_points LIMIT 1",
  "SELECT id, created_at, version, platform, mode, point, log FROM reports LIMIT 1",
];

// health 供外部合成监控只读探活（不写库、不污染统计），同时核验全部必需表、必需列与 counter 计数行已就绪，
// 避免缺表、老库升级漏 failed 列或计数行为空时静默丢统计仍报绿灯。
async function health(env) {
  try {
    const checks = HEALTH_CHECKS.map((sql) => env.DB.prepare(sql));
    let counterRow;
    if (typeof env.DB.batch === "function") {
      const res = await env.DB.batch(checks);
      counterRow = res?.[0]?.results?.[0];
    } else {
      counterRow = await checks[0].first();
      for (let i = 1; i < checks.length; i++) await checks[i].first();
    }
    if (!counterRow || !Number.isSafeInteger(counterRow.n) || !Number.isSafeInteger(counterRow.failed)) {
      return text("degraded\n", 503);
    }
    return text("ok\n", 200);
  } catch {
    return text("degraded\n", 503);
  }
}

// readCount 读出成功完成迁移的次数；出了问题时为 null。
async function readCount(env) {
  try {
    const row = await env.DB.prepare("SELECT n FROM counter").first();
    const n = row?.n ?? 0;
    return Number.isSafeInteger(n) && n >= 0 ? n : null;
  } catch {
    return null;
  }
}

// within 等 p 最多 ms 毫秒，到时还没有结果时为 null。
function within(p, ms) {
  let timer;
  const late = new Promise((resolve) => (timer = setTimeout(() => resolve(null), ms)));
  return Promise.race([p, late]).finally(() => clearTimeout(timer));
}
