import assert from "node:assert/strict";
import test from "node:test";
import worker from "./src/index.js";

function fakeEnv({ limitOK = true, hasNewTables = true } = {}) {
  const state = {
    n: 7,
    failed: 5,
    points: new Map(),
    reports: [],
  };
  const env = {
    LIMIT: {
      async limit() {
        return { success: limitOK };
      },
    },
    DB: {
      prepare(sql) {
        let params = [];
        const stmt = {
          bind(...args) {
            params = args;
            return stmt;
          },
          async run() {
            if (sql.includes("UPDATE counter SET n = n + 1")) {
              state.n++;
              return { success: true };
            }
            if (sql.includes("UPDATE counter SET failed = failed + 1")) {
              state.failed++;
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
              return { success: true };
            }
            throw new Error(`unexpected run sql: ${sql}`);
          },
          async first() {
            if (sql.includes("SELECT n, failed FROM counter")) {
              return { n: state.n, failed: state.failed };
            }
            if (sql.includes("SELECT n FROM counter")) {
              return { n: state.n };
            }
            if (sql.includes("SELECT COUNT(*) AS c FROM reports")) {
              if (!hasNewTables) throw new Error("no such table: reports");
              return { c: state.reports.length };
            }
            throw new Error(`unexpected first sql: ${sql}`);
          },
          async all() {
            if (sql.includes("FROM failure_points")) {
              if (!hasNewTables) throw new Error("no such table: failure_points");
              const results = [...state.points.entries()]
                .map(([point, n]) => ({ point, n }))
                .sort((a, b) => b.n - a.n || a.point.localeCompare(b.point));
              return { results };
            }
            throw new Error(`unexpected all sql: ${sql}`);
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

test("POST /report validates client, stores report, returns ID, and /stats never leaks log content", async () => {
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

  // /stats 展示汇总、分布和脱敏日志份数，绝不包含日志原文，且 GET /report 不可访问
  await worker.fetch(
    new Request("https://dockhop.run/failed", {
      method: "POST",
      headers: { "user-agent": "DockHop/1.3.1" },
      body: JSON.stringify({ point: "in:data" }),
    }),
    env
  );
  const st = await worker.fetch(new Request("https://dockhop.run/stats"), env);
  assert.equal(st.status, 200);
  const body = await st.text();
  assert.match(body, /成功：7 次/);
  assert.match(body, /失败：6 次/);
  assert.match(body, /失败分布：/);
  assert.match(body, /in:data\s+1 次/);
  assert.match(body, /已收到脱敏错误日志：1 份/);
  assert.ok(!body.includes("示例错误"), "/stats 不应暴露任何日志原文");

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

  const st = await worker.fetch(new Request("https://dockhop.run/stats"), env);
  assert.equal(st.status, 200);
  const body = await st.text();
  assert.match(body, /成功：7 次/);
  assert.match(body, /失败：6 次/);
});
