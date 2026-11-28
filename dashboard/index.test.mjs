import assert from "node:assert/strict";
import test from "node:test";
import dashboard from "./src/index.js";

function isoDaysAgo(daysAgo) {
  return new Date(Date.now() - daysAgo * 86400 * 1000).toISOString();
}

function dayDaysAgo(daysAgo) {
  return isoDaysAgo(daysAgo).slice(0, 10);
}

function fakeEnv({
  adminUser = "admin",
  adminPass = "StrongPass#2026",
  sessionSecret = "0123456789abcdef0123456789abcdef",
  limitOK = true,
  hasNewTables = true,
  dbDown = false,
} = {}) {
  const today = dayDaysAgo(0);
  const yesterday = dayDaysAgo(1);
  const state = {
    n: 42,
    failed: 8,
    daily: [
      { day: yesterday, version: "1.3.1", n: 6, failed: 2 },
      { day: today, version: "1.3.2", n: 9, failed: 1 },
      { day: today, version: "1.3.1", n: 1, failed: 1 },
    ],
    points: [
      { point: "in:start", n: 5 },
      { point: "in:data", n: 2 },
      { point: "out:pack", n: 1 },
    ],
    verPoints: [
      { version: "1.3.2", point: "in:start", n: 1 },
      { version: "1.3.1", point: "in:data", n: 2 },
    ],
    reports: [
      {
        id: "R-a1b2c3d4",
        created_at: isoDaysAgo(0),
        version: "1.3.2",
        platform: "linux/amd64",
        mode: "in",
        point: "in:start",
        log: "===== DockHop 1.3.2 =====\n失败原因：startup timeout\n详细：container exited",
      },
      {
        id: "R-11223344",
        created_at: isoDaysAgo(2),
        version: "1.3.1",
        platform: "linux/arm64",
        mode: "out",
        point: "out:pack",
        log: "===== DockHop 1.3.1 =====\n失败原因：disk full",
      },
      {
        id: "R-deadbeef",
        created_at: isoDaysAgo(45),
        version: "1.3.0",
        platform: "",
        mode: "",
        point: "in:data",
        log: "===== DockHop 1.3.0 =====\n旧日志",
      },
    ],
  };

  function filterReports(sql, params) {
    let idx = 0;
    let list = [...state.reports];
    if (sql.includes("version = ?")) {
      const v = params[idx++];
      list = list.filter((r) => r.version === v);
    }
    if (sql.includes("point = ?")) {
      const p = params[idx++];
      list = list.filter((r) => r.point === p);
    }
    if (sql.includes("mode = ?")) {
      const m = params[idx++];
      list = list.filter((r) => r.mode === m);
    }
    if (sql.includes("platform = ?")) {
      const pl = params[idx++];
      list = list.filter((r) => r.platform === pl);
    }
    if (sql.includes("(id LIKE ? OR log LIKE ?)")) {
      const pat = String(params[idx++]).replace(/^%|%$/g, "").toLowerCase();
      idx++;
      list = list.filter((r) => r.id.toLowerCase().includes(pat) || r.log.toLowerCase().includes(pat));
    }
    return { list, nextIdx: idx };
  }

  const env = {
    ADMIN_USER: adminUser,
    ADMIN_PASS: adminPass,
    SESSION_SECRET: sessionSecret,
    AUTH_LIMIT: {
      async limit() {
        return { success: limitOK };
      },
    },
    DB: {
      prepare(sql) {
        const stmt = {
          _params: [],
          bind(...args) {
            stmt._params = args;
            return stmt;
          },
          async first() {
            if (dbDown) throw new Error("d1 unavailable");
            if (sql.includes("SELECT 1 AS ok")) return { ok: 1 };
            if (sql.includes("SELECT n, failed FROM counter")) return { n: state.n, failed: state.failed };
            if (sql.includes("FROM version_failure_points LIMIT 1")) {
              if (!hasNewTables) throw new Error("no such table: version_failure_points");
              return state.verPoints.length > 0 ? { 1: 1 } : null;
            }
            if (sql.includes("MAX(created_at) AS latest")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              const sorted = [...state.reports].sort((a, b) => a.created_at.localeCompare(b.created_at));
              return {
                c: sorted.length,
                oldest: sorted[0]?.created_at ?? null,
                latest: sorted[sorted.length - 1]?.created_at ?? null,
              };
            }
            if (sql.startsWith("SELECT COUNT(*) AS c FROM reports")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              const { list } = filterReports(sql, stmt._params);
              return { c: list.length };
            }
            if (sql.includes("FROM reports WHERE id = ?")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              return state.reports.find((r) => r.id === stmt._params[0]) ?? null;
            }
            throw new Error(`unexpected first sql: ${sql}`);
          },
          async all() {
            if (dbDown) throw new Error("d1 unavailable");
            if (sql.includes("FROM daily_stats") && sql.includes("GROUP BY version")) {
              if (!hasNewTables) throw new Error("no such table: daily_stats");
              const since = stmt._params[0];
              const m = new Map();
              for (const r of state.daily) {
                if (r.day < since) continue;
                const cur = m.get(r.version) ?? { version: r.version, n: 0, failed: 0 };
                cur.n += r.n;
                cur.failed += r.failed;
                m.set(r.version, cur);
              }
              return { results: [...m.values()].sort((a, b) => b.version.localeCompare(a.version)) };
            }
            if (sql.includes("FROM daily_stats") && sql.includes("GROUP BY day")) {
              if (!hasNewTables) throw new Error("no such table: daily_stats");
              const since = stmt._params[0];
              const ver = sql.includes("AND version = ?") ? stmt._params[1] : "";
              const m = new Map();
              for (const r of state.daily) {
                if (r.day < since) continue;
                if (ver && r.version !== ver) continue;
                const cur = m.get(r.day) ?? { day: r.day, n: 0, failed: 0 };
                cur.n += r.n;
                cur.failed += r.failed;
                m.set(r.day, cur);
              }
              return { results: [...m.values()].sort((a, b) => a.day.localeCompare(b.day)) };
            }
            if (sql.includes("FROM version_failure_points")) {
              if (!hasNewTables) throw new Error("no such table: version_failure_points");
              const ver = stmt._params[0];
              return {
                results: state.verPoints
                  .filter((r) => r.version === ver && r.n > 0)
                  .map(({ point, n }) => ({ point, n }))
                  .sort((a, b) => b.n - a.n || a.point.localeCompare(b.point)),
              };
            }
            if (sql.includes("FROM failure_points")) {
              if (!hasNewTables) throw new Error("no such table: failure_points");
              return {
                results: state.points.filter((r) => r.n > 0).sort((a, b) => b.n - a.n || a.point.localeCompare(b.point)),
              };
            }
            if (sql.includes("CASE WHEN platform = ''")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              const ver = sql.includes("WHERE version = ?") ? stmt._params[0] : "";
              const m = new Map();
              for (const r of state.reports) {
                if (ver && r.version !== ver) continue;
                const k = r.platform || "unknown";
                m.set(k, (m.get(k) ?? 0) + 1);
              }
              return {
                results: [...m.entries()]
                  .map(([name, n]) => ({ name, n }))
                  .sort((a, b) => b.n - a.n || a.name.localeCompare(b.name)),
              };
            }
            if (sql.includes("CASE WHEN mode = ''")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              const ver = sql.includes("WHERE version = ?") ? stmt._params[0] : "";
              const m = new Map();
              for (const r of state.reports) {
                if (ver && r.version !== ver) continue;
                const k = r.mode || "unknown";
                m.set(k, (m.get(k) ?? 0) + 1);
              }
              return {
                results: [...m.entries()].map(([name, n]) => ({ name, n })).sort((a, b) => b.n - a.n),
              };
            }
            if (sql.includes("LENGTH(log) AS bytes FROM reports")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              const { list, nextIdx } = filterReports(sql, stmt._params);
              const limit = stmt._params[nextIdx];
              const offset = stmt._params[nextIdx + 1];
              const sorted = list.sort((a, b) => b.created_at.localeCompare(a.created_at));
              return {
                results: sorted.slice(offset, offset + limit).map((r) => ({
                  id: r.id,
                  created_at: r.created_at,
                  version: r.version,
                  platform: r.platform,
                  mode: r.mode,
                  point: r.point,
                  bytes: r.log.length,
                })),
              };
            }
            throw new Error(`unexpected all sql: ${sql}`);
          },
          async run() {
            if (dbDown) throw new Error("d1 unavailable");
            if (sql === "DELETE FROM reports WHERE id = ?") {
              const before = state.reports.length;
              state.reports = state.reports.filter((r) => r.id !== stmt._params[0]);
              return { meta: { changes: before - state.reports.length } };
            }
            if (sql.startsWith("DELETE FROM reports WHERE created_at < ?")) {
              const cutoff = stmt._params[0];
              const before = state.reports.length;
              state.reports = state.reports.filter((r) => r.created_at >= cutoff);
              return { meta: { changes: before - state.reports.length } };
            }
            throw new Error(`unexpected run sql: ${sql}`);
          },
        };
        return stmt;
      },
    },
  };
  return { env, state };
}

async function loginCookie(env, username = "admin", password = "StrongPass#2026") {
  const res = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: {
        "content-type": "application/json",
        origin: "https://dash.dockhop.run",
      },
      body: JSON.stringify({ username, password }),
    }),
    env
  );
  assert.equal(res.status, 200);
  const raw = res.headers.get("set-cookie") ?? "";
  return raw.split(";")[0];
}

async function makePBKDF2Hash(password, iterations = 100000) {
  const salt = new Uint8Array(16);
  crypto.getRandomValues(salt);
  const key = await crypto.subtle.importKey("raw", new TextEncoder().encode(password), "PBKDF2", false, ["deriveBits"]);
  const bits = new Uint8Array(
    await crypto.subtle.deriveBits({ name: "PBKDF2", hash: "SHA-256", salt, iterations }, key, 256)
  );
  const hex = (b) => Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
  return `pbkdf2:sha256:${iterations}:${hex(salt)}:${hex(bits)}`;
}

test("Static shell, CSP security headers, HTTPS redirect, /health, and served app.js syntax", async () => {
  const { env } = fakeEnv();

  const redir = await dashboard.fetch(new Request("http://dash.dockhop.run/"), env);
  assert.equal(redir.status, 301);
  assert.equal(redir.headers.get("location"), "https://dash.dockhop.run/");

  const page = await dashboard.fetch(new Request("https://dash.dockhop.run/"), env);
  assert.equal(page.status, 200);
  assert.match(page.headers.get("content-type"), /text\/html/);
  const csp = page.headers.get("content-security-policy") ?? "";
  assert.match(csp, /script-src 'self'/);
  assert.ok(!csp.includes("unsafe-inline"), "CSP 不应允许 unsafe-inline");
  assert.equal(page.headers.get("x-frame-options"), "DENY");
  assert.match(page.headers.get("strict-transport-security") ?? "", /max-age=31536000/);

  const css = await dashboard.fetch(new Request("https://dash.dockhop.run/assets/app.css"), env);
  assert.equal(css.status, 200);
  assert.match(css.headers.get("content-type"), /text\/css/);

  const jsRes = await dashboard.fetch(new Request("https://dash.dockhop.run/assets/app.js"), env);
  assert.equal(jsRes.status, 200);
  assert.match(jsRes.headers.get("content-type"), /application\/javascript/);
  const jsText = await jsRes.text();
  // 验证模板字符串输出的浏览器端 JS 无语法错误，且换行分割未被双重转义
  assert.doesNotThrow(() => new Function(jsText));
  assert.ok(jsText.includes('split("\\n")'), "日志按行拆分应使用 \\n");

  const hOK = await dashboard.fetch(new Request("https://dash.dockhop.run/health"), env);
  assert.equal(hOK.status, 200);
  const hDown = await dashboard.fetch(new Request("https://dash.dockhop.run/health"), fakeEnv({ dbDown: true }).env);
  assert.equal(hDown.status, 503);
});

test("Fail-closed when admin secrets are missing or SESSION_SECRET is too short", async () => {
  const { env } = fakeEnv({ adminUser: "", adminPass: "", sessionSecret: "short" });

  const me = await dashboard.fetch(new Request("https://dash.dockhop.run/api/me"), env);
  assert.equal(me.status, 200);
  assert.deepEqual(await me.json(), { configured: false, authenticated: false, username: "" });

  const login = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://dash.dockhop.run" },
      body: JSON.stringify({ username: "admin", password: "any" }),
    }),
    env
  );
  assert.equal(login.status, 503);

  const ov = await dashboard.fetch(new Request("https://dash.dockhop.run/api/overview"), env);
  assert.equal(ov.status, 401);
});

test("Login supports plain & PBKDF2 passwords, enforces rate limit, CSRF Origin, cookie integrity, and logout", async () => {
  const { env } = fakeEnv();

  // 错误密码被拒
  const bad = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://dash.dockhop.run" },
      body: JSON.stringify({ username: "admin", password: "wrong" }),
    }),
    env
  );
  assert.equal(bad.status, 401);

  // 跨站 Origin 被拒
  const csrf = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://evil.example" },
      body: JSON.stringify({ username: "admin", password: "StrongPass#2026" }),
    }),
    env
  );
  assert.equal(csrf.status, 403);

  // 触发登录限流返回 429
  const limited = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://dash.dockhop.run" },
      body: JSON.stringify({ username: "admin", password: "StrongPass#2026" }),
    }),
    fakeEnv({ limitOK: false }).env
  );
  assert.equal(limited.status, 429);

  // 正常登录颁布安全 Cookie
  const okRes = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://dash.dockhop.run" },
      body: JSON.stringify({ username: "admin", password: "StrongPass#2026" }),
    }),
    env
  );
  assert.equal(okRes.status, 200);
  const setCookie = okRes.headers.get("set-cookie") ?? "";
  assert.match(setCookie, /^dockhop_session=/);
  assert.match(setCookie, /HttpOnly/);
  assert.match(setCookie, /Secure/);
  assert.match(setCookie, /SameSite=Strict/);
  const cookie = setCookie.split(";")[0];

  // /api/me 识别有效会话
  const me = await dashboard.fetch(new Request("https://dash.dockhop.run/api/me", { headers: { cookie } }), env);
  assert.deepEqual(await me.json(), { configured: true, authenticated: true, username: "admin" });

  // 篡改签名后的 Cookie 被拒
  const tampered = cookie.slice(0, -1) + (cookie.endsWith("A") ? "B" : "A");
  const rejected = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/overview", { headers: { cookie: tampered } }),
    env
  );
  assert.equal(rejected.status, 401);

  // PBKDF2-SHA256 哈希口令校验
  const hashed = await makePBKDF2Hash("Pbkdf2Secret!99");
  const { env: hashEnv } = fakeEnv({ adminPass: hashed });
  const hashBad = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/login", {
      method: "POST",
      headers: { "content-type": "application/json", origin: "https://dash.dockhop.run" },
      body: JSON.stringify({ username: "admin", password: "wrong" }),
    }),
    hashEnv
  );
  assert.equal(hashBad.status, 401);
  const hashCookie = await loginCookie(hashEnv, "admin", "Pbkdf2Secret!99");
  assert.match(hashCookie, /^dockhop_session=/);

  // 登出清 Cookie 且校验同源
  const badLogout = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/logout", {
      method: "POST",
      headers: { cookie, origin: "https://evil.example" },
    }),
    env
  );
  assert.equal(badLogout.status, 403);
  const logout = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/logout", {
      method: "POST",
      headers: { cookie, origin: "https://dash.dockhop.run" },
    }),
    env
  );
  assert.equal(logout.status, 200);
  assert.match(logout.headers.get("set-cookie") ?? "", /Max-Age=0/);
});

test("Authenticated /api/overview aggregates trends, version filter, and degrades gracefully before migration", async () => {
  const { env } = fakeEnv();
  const cookie = await loginCookie(env);

  const res = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/overview?days=7", { headers: { cookie } }),
    env
  );
  assert.equal(res.status, 200);
  const ov = await res.json();
  assert.equal(ov.window.days, 7);
  assert.equal(ov.series.length, 7);
  assert.equal(ov.totals.success, 42);
  assert.equal(ov.totals.failed, 8);
  assert.equal(ov.totals.rate, 84);
  assert.equal(ov.recent.success, 16);
  assert.equal(ov.recent.failed, 4);
  assert.equal(ov.recent.rate, 80);
  assert.deepEqual(ov.versions, ["1.3.2", "1.3.1"]);
  assert.equal(ov.failurePoints[0].point, "in:start");
  assert.equal(ov.reports.count, 3);
  assert.equal(ov.schema.dailyStats, true);
  assert.equal(ov.schema.reports, true);

  // 按版本筛选：切到 version_failure_points 与对应版本趋势
  const verRes = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/overview?days=7&version=1.3.2", { headers: { cookie } }),
    env
  );
  assert.equal(verRes.status, 200);
  const vOv = await verRes.json();
  assert.equal(vOv.window.version, "1.3.2");
  assert.equal(vOv.recent.success, 9);
  assert.equal(vOv.recent.failed, 1);
  assert.deepEqual(vOv.failurePoints, [{ point: "in:start", n: 1 }]);
  assert.deepEqual(vOv.platforms, [{ name: "linux/amd64", n: 1 }]);

  // 未执行 migrate.sql 时降级返回累计计数与 schema 状态提示
  const { env: oldEnv } = fakeEnv({ hasNewTables: false });
  const oldCookie = await loginCookie(oldEnv);
  const deg = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/overview?days=30", { headers: { cookie: oldCookie } }),
    oldEnv
  );
  assert.equal(deg.status, 200);
  const degData = await deg.json();
  assert.equal(degData.totals.success, 42);
  assert.equal(degData.schema.dailyStats, false);
  assert.equal(degData.schema.reports, false);
});

test("Authenticated /api/reports filter/detail/delete/purge and /api/export (CSV & JSON)", async () => {
  const { env } = fakeEnv();
  const cookie = await loginCookie(env);

  // 条件检索：列表不返回大段 log 正文，只返回字节数
  const listRes = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports?q=timeout&point=in:start&mode=in&platform=linux/amd64", {
      headers: { cookie },
    }),
    env
  );
  assert.equal(listRes.status, 200);
  const list = await listRes.json();
  assert.equal(list.total, 1);
  assert.equal(list.items[0].id, "R-a1b2c3d4");
  assert.equal("log" in list.items[0], false);
  assert.ok(list.items[0].bytes > 0);

  // 查看单条脱敏日志详情
  const det = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/R-a1b2c3d4", { headers: { cookie } }),
    env
  );
  assert.equal(det.status, 200);
  const detData = await det.json();
  assert.match(detData.log, /startup timeout/);

  // 非法编码路径返回 404 而非 503
  const badUri = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/%E0%A4%A", { headers: { cookie } }),
    env
  );
  assert.equal(badUri.status, 404);

  // 跨站 DELETE 被拒，同源 DELETE 删除成功
  const badDel = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/R-a1b2c3d4", {
      method: "DELETE",
      headers: { cookie, origin: "https://evil.example" },
    }),
    env
  );
  assert.equal(badDel.status, 403);

  const del = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/R-a1b2c3d4", {
      method: "DELETE",
      headers: { cookie, origin: "https://dash.dockhop.run" },
    }),
    env
  );
  assert.equal(del.status, 200);
  const afterDel = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/R-a1b2c3d4", { headers: { cookie } }),
    env
  );
  assert.equal(afterDel.status, 404);

  // 清理超过 30 天的过期日志
  const purge = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/reports/purge", {
      method: "POST",
      headers: { cookie, origin: "https://dash.dockhop.run" },
    }),
    env
  );
  assert.equal(purge.status, 200);
  const purgeData = await purge.json();
  assert.equal(purgeData.ok, true);
  assert.equal(purgeData.deleted, 1);

  // 导出 CSV 与 JSON
  const csv = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/export?days=7&format=csv", { headers: { cookie } }),
    env
  );
  assert.equal(csv.status, 200);
  assert.match(csv.headers.get("content-type"), /text\/csv/);
  assert.match(csv.headers.get("content-disposition") ?? "", /dockhop-stats-.*\.csv/);
  const csvText = await csv.text();
  assert.ok(csvText.startsWith("day,success,failed,success_rate_pct\n"));

  const jsExport = await dashboard.fetch(
    new Request("https://dash.dockhop.run/api/export?days=7&format=json", { headers: { cookie } }),
    env
  );
  assert.equal(jsExport.status, 200);
  assert.match(jsExport.headers.get("content-disposition") ?? "", /dockhop-stats-.*\.json/);
  const exported = await jsExport.json();
  assert.equal(exported.totals.success, 42);
});
