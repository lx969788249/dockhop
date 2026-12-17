import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import worker, { _resetLandingCacheForTest } from "./src/index.js";
import { renderLanding } from "./src/landing.js";

function fakeEnv({ limitOK = true, hasNewTables = true, hasFailedCol = true, hasCounterRow = true, dbDown = false } = {}) {
  const state = {
    n: 7,
    failed: 5,
    points: new Map(),
    daily: new Map(), // `${day}|${version}` -> { day, version, n, failed }
    verPoints: new Map(),
    reports: [],
    prunes: 0,
  };
  const execute = (sql, params) => {
    if (dbDown) throw new Error("d1 unavailable");
    if (sql === "SELECT n, failed FROM counter LIMIT 1") {
      if (!hasFailedCol) throw new Error("no such column: failed");
      return { success: true, results: hasCounterRow ? [{ n: state.n, failed: state.failed }] : [] };
    }
    if (sql.startsWith("SELECT ") && sql.endsWith(" LIMIT 1")) {
      if (!hasNewTables) {
        throw new Error(`no such table in: ${sql}`);
      }
      return { success: true, results: [] };
    }
    if (sql.includes("UPDATE counter SET n = n + 1")) {
      state.n++;
      return { success: true };
    }
    if (sql.includes("UPDATE counter SET failed = failed + 1")) {
      if (!hasFailedCol) throw new Error("no such column: failed");
      state.failed++;
      return { success: true };
    }
    if (sql.includes("INTO daily_stats")) {
      if (!hasNewTables) throw new Error("no such table: daily_stats");
      const [day, version] = params;
      const key = `${day}|${version}`;
      const cur = state.daily.get(key) ?? { day, version, n: 0, failed: 0 };
      if (sql.includes("VALUES (?, ?, 1, 0)")) cur.n++;
      else cur.failed++;
      state.daily.set(key, cur);
      return { success: true };
    }
    if (sql.includes("INTO version_failure_points")) {
      if (!hasNewTables) throw new Error("no such table: version_failure_points");
      const key = `${params[0]}|${params[1]}`;
      state.verPoints.set(key, (state.verPoints.get(key) ?? 0) + 1);
      return { success: true };
    }
    if (sql.includes("INTO failure_points")) {
      if (!hasNewTables) throw new Error("no such table: failure_points");
      const pt = params[0];
      state.points.set(pt, (state.points.get(pt) ?? 0) + 1);
      return { success: true };
    }
    if (sql.includes("INTO reports")) {
      if (!hasNewTables) throw new Error("no such table: reports");
      state.reports.push({
        id: params[0],
        created_at: params[1],
        version: params[2],
        platform: params[3],
        mode: params[4],
        point: params[5],
        log: params[6],
      });
      return { success: true };
    }
    if (sql.includes("DELETE FROM reports")) {
      state.prunes++;
      return { success: true };
    }
    throw new Error(`unexpected run sql: ${sql}`);
  };
  const env = {
    LIMIT: {
      async limit() {
        return { success: limitOK };
      },
    },
    DB: {
      async batch(stmts) {
        // 模拟 D1 batch 事务原子性：先整体检查，失败不落部分写入。
        const snap = {
          n: state.n,
          failed: state.failed,
          points: new Map(state.points),
          daily: new Map([...state.daily.entries()].map(([k, v]) => [k, { ...v }])),
          verPoints: new Map(state.verPoints),
        };
        try {
          const out = [];
          for (const s of stmts) out.push(execute(s._sql, s._params));
          return out;
        } catch (err) {
          state.n = snap.n;
          state.failed = snap.failed;
          state.points = snap.points;
          state.daily = snap.daily;
          state.verPoints = snap.verPoints;
          throw err;
        }
      },
      prepare(sql) {
        const stmt = {
          _sql: sql,
          _params: [],
          bind(...args) {
            stmt._params = args;
            return stmt;
          },
          async run() {
            return execute(stmt._sql, stmt._params);
          },
          async first() {
            if (dbDown) throw new Error("d1 unavailable");
            if (sql.includes("SELECT 1")) return { ok: 1 };
            if (sql.includes("SELECT n FROM counter")) {
              return { n: state.n };
            }
            throw new Error(`unexpected first sql: ${sql}`);
          },
        };
        return stmt;
      },
    },
  };
  return { env, state };
}

test("POST /failed records counter and valid failure point, ignores invalid point and empty body", async () => {
  const { env, state } = fakeEnv();

  // 带合法错误点
  const r1 = await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.1", "content-type": "application/json" },
      body: JSON.stringify({ point: "in:start" }),
    }),
    env
  );
  assert.equal(r1.status, 204);

  // 旧版空请求体仍正常计数
  const r2 = await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.0" },
    }),
    env
  );
  assert.equal(r2.status, 204);

  // 非法错误点（带隐私文字）只记总失败数，不写入 failure_points
  const r3 = await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.1" },
      body: JSON.stringify({ point: "in:start /secret/path" }),
    }),
    env
  );
  assert.equal(r3.status, 204);

  assert.equal(state.failed, 8);
  assert.equal(state.points.get("in:start"), 1);
  assert.equal(state.points.size, 1);
});

test("POST /report validates client, stores report, returns ID, and /stats + GET /report are closed publicly", async () => {
  const { env, state } = fakeEnv();

  // 非 DockHop 客户端被拒
  const badUA = await worker.fetch(
    new Request("https://dockhop.run/report", {
      method: "POST",
      headers: { "user-agent": "curl/8.0" },
      body: JSON.stringify({ log: "hello" }),
    }),
    env
  );
  assert.equal(badUA.status, 403);

  // 正常上报
  const ok = await worker.fetch(
    new Request("https://dockhop.run/report", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.1", "content-type": "application/json" },
      body: JSON.stringify({
        mode: "in",
        point: "in:data",
        platform: "linux/amd64",
        log: "===== DockHop 1.3.1 =====\n失败原因：示例错误",
      }),
    }),
    env
  );
  assert.equal(ok.status, 201);
  const id = (await ok.text()).trim();
  assert.match(id, /^R-[0-9a-f]{8}$/);
  assert.equal(state.reports.length, 1);
  assert.equal(state.reports[0].version, "1.3.1");
  assert.equal(state.reports[0].point, "in:data");

  // 公开 /stats 已关闭（CLI 返回 404，浏览器跳回项目主页），GET /report 不可访问
  const statsCLI = await worker.fetch(new Request("https://dockhop.run/stats", { headers: { "user-agent": "curl/8.0" } }), env);
  assert.equal(statsCLI.status, 404);
  const statsBrowser = await worker.fetch(
    new Request("https://dockhop.run/stats", { headers: { "user-agent": "Mozilla/5.0" } }),
    env
  );
  assert.equal(statsBrowser.status, 302);
  assert.equal(statsBrowser.headers.get("location"), "https://github.com/lx969788249/dockhop");

  const getReport = await worker.fetch(new Request("https://dockhop.run/report", { headers: { "user-agent": "curl/8.0" } }), env);
  assert.equal(getReport.status, 404);
});

test("Worker degrades gracefully before D1 migration creates new tables", async () => {
  const { env, state } = fakeEnv({ hasNewTables: false });
  const r = await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.1" },
      body: JSON.stringify({ point: "out:pack" }),
    }),
    env
  );
  assert.equal(r.status, 204);
  assert.equal(state.failed, 6);

  const cnt = await worker.fetch(new Request("https://dockhop.run/count"), env);
  assert.equal(cnt.status, 200);
  assert.equal((await cnt.text()).trim(), "7");
});

test("Worker strips ANSI/OSC control chars in /report, tracks daily version stats, and exposes /health", async () => {
  const { env, state } = fakeEnv();

  const hOK = await worker.fetch(new Request("https://dockhop.run/health"), env);
  assert.equal(hOK.status, 200);
  const down = fakeEnv({ dbDown: true });
  const hDown = await worker.fetch(new Request("https://dockhop.run/health"), down.env);
  assert.equal(hDown.status, 503);
  const missingTables = fakeEnv({ hasNewTables: false });
  const hMissing = await worker.fetch(new Request("https://dockhop.run/health"), missingTables.env);
  assert.equal(hMissing.status, 503);
  const missingFailedCol = fakeEnv({ hasFailedCol: false });
  const hMissingCol = await worker.fetch(new Request("https://dockhop.run/health"), missingFailedCol.env);
  assert.equal(hMissingCol.status, 503);
  const emptyCounter = fakeEnv({ hasCounterRow: false });
  const hEmptyCounter = await worker.fetch(new Request("https://dockhop.run/health"), emptyCounter.env);
  assert.equal(hEmptyCounter.status, 503);

  // 定时清理任务在零新上报时也能执行过期日志清理
  let waited = false;
  await worker.scheduled(null, env, {
    waitUntil(p) {
      waited = true;
      return p;
    },
  });
  assert.equal(waited, true);
  assert.equal(state.prunes, 1);

  // 成功和失败均按天+版本原子汇总
  await worker.fetch(new Request("https://dockhop.run/count", { method: "POST", headers: { "user-agent": "DockHop/1.3.2" } }), env);
  await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.2" },
      body: JSON.stringify({ point: "in:start" }),
    }),
    env
  );
  assert.equal(state.n, 8);
  assert.equal(state.failed, 6);
  assert.equal(state.verPoints.get("1.3.2|in:start"), 1);
  const today = new Date().toISOString().slice(0, 10);
  assert.deepEqual(state.daily.get(`${today}|1.3.2`), { day: today, version: "1.3.2", n: 1, failed: 1 });

  // 上报日志中的 ANSI / OSC 终端控制序列必须在入库前剥离
  const rep = await worker.fetch(
    new Request("https://dockhop.run/report", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.2", "content-type": "application/json" },
      body: JSON.stringify({
        mode: "in",
        point: "in:start",
        log: "\x1b]52;c;cHduZWQ=\x07\x1b[31m失败原因\x1b[0m\x00\n第二行\t缩进",
      }),
    }),
    env
  );
  assert.equal(rep.status, 201);
  assert.equal(state.reports[0].log, "失败原因\n第二行\t缩进");
});

test("v1.1.2 schema upgraded via migrate.sql passes /health and records both /count and /failed", async (t) => {
  let DatabaseSync;
  try {
    ({ DatabaseSync } = await import("node:sqlite"));
  } catch {
    t.skip("node:sqlite unavailable in this Node version");
    return;
  }
  const db = new DatabaseSync(":memory:");
  // 还原 v1.1.2 初始建表结构（counter 仅有 n 列）
  db.exec("CREATE TABLE counter (n INTEGER NOT NULL); INSERT INTO counter (n) VALUES (5);");
  const migrateSQL = readFileSync(new URL("./migrate.sql", import.meta.url), "utf8");
  db.exec(migrateSQL);
  const env = {
    LIMIT: { async limit() { return { success: true }; } },
    DB: {
      prepare(sql) {
        const stmt = {
          _sql: sql,
          _params: [],
          bind(...args) {
            stmt._params = args;
            return stmt;
          },
          async run() {
            db.prepare(stmt._sql).run(...stmt._params);
            return { success: true };
          },
          async first() {
            return db.prepare(stmt._sql).get(...stmt._params) ?? null;
          },
          _exec() {
            const p = db.prepare(stmt._sql);
            if (/^\s*SELECT\b/i.test(stmt._sql)) {
              return { success: true, results: p.all(...stmt._params) };
            }
            p.run(...stmt._params);
            return { success: true };
          },
        };
        return stmt;
      },
      async batch(stmts) {
        db.exec("BEGIN");
        try {
          const res = stmts.map((s) => s._exec());
          db.exec("COMMIT");
          return res;
        } catch (err) {
          db.exec("ROLLBACK");
          throw err;
        }
      },
    },
  };
  const h = await worker.fetch(new Request("https://dockhop.run/health"), env);
  assert.equal(h.status, 200);
  const ok = await worker.fetch(
    new Request("https://dockhop.run/count", { method: "POST", headers: { "user-agent": "DockHop/1.3.5" } }),
    env
  );
  assert.equal(ok.status, 204);
  const fail = await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.5", "content-type": "application/json" },
      body: JSON.stringify({ point: "in:start" }),
    }),
    env
  );
  assert.equal(fail.status, 204);
  const row = db.prepare("SELECT n, failed FROM counter").get();
  assert.equal(row.n, 6);
  assert.equal(row.failed, 1);
});

test("Browser GET / serves landing page with SWR cache & security headers, while CLI GET / and /run.sh still return run.sh", async () => {
  const origFetch = globalThis.fetch;
  const origCaches = globalThis.caches;
  _resetLandingCacheForTest();
  let fetchCalls = 0;
  let upstreamVersion = "1.3.9";
  globalThis.fetch = async () => {
    fetchCalls += 1;
    return new Response(`#!/usr/bin/env bash\nVERSION="${upstreamVersion}"\nCOUNT=""\nPREFER=""\necho ok\n`, { status: 200 });
  };
  const edgeStore = new Map();
  globalThis.caches = {
    default: {
      async match(req) {
        const entry = edgeStore.get(typeof req === "string" ? req : req.url);
        return entry ? entry.clone() : undefined;
      },
      async put(req, res) {
        edgeStore.set(typeof req === "string" ? req : req.url, res.clone());
      },
    },
  };
  try {
    const { env } = fakeEnv();
    const browserReq = () =>
      new Request("https://dockhop.run/", {
        headers: { "user-agent": "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)" },
      });

    const browserRes = await worker.fetch(browserReq(), env);
    assert.equal(browserRes.status, 200);
    assert.match(browserRes.headers.get("content-type"), /^text\/html/);
    assert.equal(browserRes.headers.get("cache-control"), "public, max-age=300, stale-while-revalidate=86400");
    assert.equal(browserRes.headers.get("vary"), "User-Agent");
    assert.equal(browserRes.headers.get("strict-transport-security"), "max-age=31536000");
    assert.ok(browserRes.headers.get("permissions-policy")?.includes("camera=()"));
    assert.ok(browserRes.headers.get("content-security-policy")?.includes("default-src 'none'"));
    const html = await browserRes.text();
    assert.ok(html.includes("v1.3.9"));
    assert.ok(html.includes("换服务器迁 Docker"));
    assert.ok(html.includes("bash &lt;(curl -fsSL https://dockhop.run)"));
    assert.ok(!html.includes("审查引导脚本"));
    assert.ok(!html.includes("nav-en"));
    assert.ok(!html.includes("容器名或 Compose 项目名"));
    assert.equal(fetchCalls, 1);

    // 紧接着第二次浏览器访问直接命中实例内存缓存，不再请求上游 GitHub
    const warmRes = await worker.fetch(browserReq(), env);
    assert.equal(warmRes.status, 200);
    assert.ok((await warmRes.text()).includes("v1.3.9"));
    assert.equal(fetchCalls, 1);

    // 模拟冷实例命中过期边缘版本号缓存：立刻返回旧版本页面，同时在 ctx.waitUntil 后台刷新成 1.4.0
    _resetLandingCacheForTest();
    edgeStore.set(
      "https://dockhop.run/__cache/version-v1",
      new Response("1.3.9", { headers: { "x-fetched-at": "1" } })
    );
    upstreamVersion = "1.4.0";
    const bgTasks = [];
    const staleRes = await worker.fetch(browserReq(), env, { waitUntil: (p) => bgTasks.push(p) });
    assert.equal(staleRes.status, 200);
    assert.ok((await staleRes.text()).includes("v1.3.9"));
    assert.equal(bgTasks.length, 1);
    await Promise.all(bgTasks);
    assert.equal(fetchCalls, 2);

    const refreshedRes = await worker.fetch(browserReq(), env);
    assert.ok((await refreshedRes.text()).includes("v1.4.0"));
    assert.equal(fetchCalls, 2);

    // CLI 访问 / 照旧返回 run.sh 并填入 COUNT
    const cliRes = await worker.fetch(
      new Request("https://dockhop.run/", { headers: { "user-agent": "curl/8.7.1" } }),
      env
    );
    assert.equal(cliRes.status, 200);
    assert.match(cliRes.headers.get("content-type"), /^text\/plain/);
    assert.equal(cliRes.headers.get("vary"), "User-Agent");
    const script = await cliRes.text();
    assert.ok(script.includes('COUNT="7"'));

    // 浏览器访问 /run.sh 可直接审查原脚本
    const viewScript = await worker.fetch(
      new Request("https://dockhop.run/run.sh", { headers: { "user-agent": "Mozilla/5.0" } }),
      env
    );
    assert.equal(viewScript.status, 200);
    assert.match(viewScript.headers.get("content-type"), /^text\/plain/);
    assert.ok((await viewScript.text()).includes('VERSION="1.4.0"'));

    // 异常版本号绝不被注入到 HTML
    const sanitized = renderLanding({ version: '1.0"<script>alert(1)</script>' });
    assert.ok(!sanitized.includes("<script>alert(1)"));
    assert.ok(sanitized.includes("最新版"));
  } finally {
    globalThis.fetch = origFetch;
    globalThis.caches = origCaches;
    _resetLandingCacheForTest();
  }
});
