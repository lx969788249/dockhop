// dockhop-dash：部署在 Cloudflare Workers（dash.dockhop.run）的独立运维看板。
// 与主入口 dockhop.run 路由彻底隔离，共用 D1 数据库 dockhop；所有统计和脱敏错误日志均需登录后访问。

import {
  allowLoginAttempt,
  clearSessionCookie,
  createSessionCookie,
  isConfigured,
  readSession,
  verifyCredentials,
  verifySameOrigin,
} from "./auth.js";
import {
  deleteReportById,
  getReportById,
  overviewToCSV,
  purgeExpiredReports,
  queryOverview,
  queryReports,
} from "./api.js";
import { APP_JS } from "./app.js";
import { PAGE_HTML } from "./html.js";
import { STYLES_CSS } from "./styles.js";

const SECURITY_HEADERS = {
  "strict-transport-security": "max-age=31536000; includeSubDomains",
  "x-content-type-options": "nosniff",
  "x-frame-options": "DENY",
  "referrer-policy": "no-referrer",
  "permissions-policy": "geolocation=(), microphone=(), camera=()",
  "content-security-policy":
    "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'",
};

function respond(body, { status = 200, contentType = "text/plain; charset=utf-8", cacheControl = "no-store", headers = {} } = {}) {
  return new Response(body, {
    status,
    headers: {
      ...SECURITY_HEADERS,
      "content-type": contentType,
      "cache-control": cacheControl,
      ...headers,
    },
  });
}

function json(data, status = 200, extraHeaders = {}) {
  return respond(JSON.stringify(data), {
    status,
    contentType: "application/json; charset=utf-8",
    headers: extraHeaders,
  });
}

export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    if (url.protocol === "http:") {
      url.protocol = "https:";
      return Response.redirect(url.toString(), 301);
    }

    // 静态前端壳与资源（零业务数据，不含任何统计信息）
    if (request.method === "GET") {
      if (url.pathname === "/" || url.pathname === "/login") {
        return respond(PAGE_HTML, { contentType: "text/html; charset=utf-8" });
      }
      if (url.pathname === "/assets/app.css") {
        return respond(STYLES_CSS, { contentType: "text/css; charset=utf-8", cacheControl: "public, max-age=300" });
      }
      if (url.pathname === "/assets/app.js") {
        return respond(APP_JS, { contentType: "application/javascript; charset=utf-8", cacheControl: "public, max-age=300" });
      }
      if (url.pathname === "/health") {
        return handleHealth(env);
      }
    }

    // 鉴权与会话接口
    if (url.pathname === "/api/me" && request.method === "GET") {
      const session = await readSession(request, env);
      return json({
        configured: isConfigured(env),
        authenticated: Boolean(session),
        username: session?.username ?? "",
      });
    }
    if (url.pathname === "/api/login" && request.method === "POST") {
      return handleLogin(request, env);
    }
    if (url.pathname === "/api/logout" && request.method === "POST") {
      if (!verifySameOrigin(request)) return json({ error: "非法来源请求" }, 403);
      return json({ ok: true }, 200, { "set-cookie": clearSessionCookie() });
    }

    // 以下全部为受保护 API
    if (url.pathname.startsWith("/api/")) {
      const session = await readSession(request, env);
      if (!session) {
        return json({ error: "未登录或会话已过期" }, 401);
      }
      if (request.method !== "GET" && request.method !== "HEAD" && !verifySameOrigin(request)) {
        return json({ error: "非法来源请求" }, 403);
      }
      return handleProtectedAPI(request, env, url);
    }

    return respond("Not Found\n", { status: 404 });
  },
};

async function handleHealth(env) {
  try {
    await env.DB.prepare("SELECT 1 AS ok").first();
    return respond("ok\n", { status: 200 });
  } catch {
    return respond("degraded\n", { status: 503 });
  }
}

async function handleLogin(request, env) {
  if (!verifySameOrigin(request)) {
    return json({ error: "非法来源请求" }, 403);
  }
  if (!isConfigured(env)) {
    return json({ error: "管理员密钥尚未配置，请先通过 wrangler secret 设置 ADMIN_USER / ADMIN_PASS / SESSION_SECRET" }, 503);
  }
  if (!(await allowLoginAttempt(request, env))) {
    return json({ error: "尝试次数过多，请一分钟后再试" }, 429);
  }
  let body;
  try {
    body = await request.json();
  } catch {
    return json({ error: "请求格式错误" }, 400);
  }
  const ok = await verifyCredentials(env, body?.username, body?.password);
  if (!ok) {
    return json({ error: "账号或密码错误" }, 401);
  }
  const username = env.ADMIN_USER.trim();
  const cookie = await createSessionCookie(env, username);
  return json({ ok: true, username }, 200, { "set-cookie": cookie });
}

async function handleProtectedAPI(request, env, url) {
  try {
    if (url.pathname === "/api/overview" && request.method === "GET") {
      const data = await queryOverview(env, url.searchParams);
      return json(data);
    }
    if (url.pathname === "/api/reports" && request.method === "GET") {
      const data = await queryReports(env, url.searchParams);
      return json(data);
    }
    if (url.pathname === "/api/reports/purge" && request.method === "POST") {
      const res = await purgeExpiredReports(env);
      return json({ ok: true, ...res });
    }
    if (url.pathname.startsWith("/api/reports/")) {
      let id;
      try {
        id = decodeURIComponent(url.pathname.slice("/api/reports/".length));
      } catch {
        return json({ error: "未找到该日志" }, 404);
      }
      if (request.method === "GET") {
        const rep = await getReportById(env, id);
        return rep ? json(rep) : json({ error: "未找到该日志" }, 404);
      }
      if (request.method === "DELETE") {
        const deleted = await deleteReportById(env, id);
        return deleted ? json({ ok: true, id }) : json({ error: "未找到该日志" }, 404);
      }
    }
    if (url.pathname === "/api/export" && request.method === "GET") {
      const data = await queryOverview(env, url.searchParams);
      const format = (url.searchParams.get("format") ?? "json").toLowerCase();
      const stamp = new Date().toISOString().slice(0, 10);
      if (format === "csv") {
        return respond(overviewToCSV(data), {
          contentType: "text/csv; charset=utf-8",
          headers: { "content-disposition": `attachment; filename="dockhop-stats-${stamp}.csv"` },
        });
      }
      return respond(JSON.stringify(data, null, 2), {
        contentType: "application/json; charset=utf-8",
        headers: { "content-disposition": `attachment; filename="dockhop-stats-${stamp}.json"` },
      });
    }
    return json({ error: "接口不存在" }, 404);
  } catch {
    return json({ error: "数据库暂时不可用" }, 503);
  }
}
