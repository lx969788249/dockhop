// 看板数据聚合与脱敏日志管理 API（全部经鉴权后访问）。

const REPORT_ID_RE = /^R-[0-9a-f]{8}$/;
const VERSION_RE = /^[0-9A-Za-z._-]{1,24}$/;
const POINT_RE = /^(in|out):[a-z_]{1,24}$/;
const PLATFORM_RE = /^[a-z0-9_/-]{1,32}$/;
const ALLOWED_DAYS = new Set([7, 30, 90]);
const REPORT_TTL_DAYS = 30;
const MAX_REPORTS_KEEP = 500;

export function utcDay(date = new Date()) {
  return date.toISOString().slice(0, 10);
}

function dayList(days) {
  const out = [];
  const now = new Date();
  const base = Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate());
  for (let i = days - 1; i >= 0; i--) {
    out.push(new Date(base - i * 86400 * 1000).toISOString().slice(0, 10));
  }
  return out;
}

export async function queryOverview(env, params) {
  const daysRaw = Number(params.get("days") ?? "30");
  const days = ALLOWED_DAYS.has(daysRaw) ? daysRaw : 30;
  const verRaw = (params.get("version") ?? "").trim();
  const version = VERSION_RE.test(verRaw) ? verRaw : "";
  const dates = dayList(days);
  const since = dates[0];

  const schema = {
    counter: true,
    dailyStats: false,
    failurePoints: false,
    versionFailurePoints: false,
    reports: false,
  };

  const counterRow = await env.DB.prepare("SELECT n, failed FROM counter").first();
  const totalSuccess = Number(counterRow?.n ?? 0);
  const totalFailed = Number(counterRow?.failed ?? 0);

  // 1) 按天 + 版本趋势
  let dailyMap = new Map();
  let versions = [];
  let versionTotals = [];
  let recentSuccess = 0;
  let recentFailed = 0;
  try {
    const allVers = await env.DB.prepare(
      "SELECT version, SUM(n) AS n, SUM(failed) AS failed FROM daily_stats WHERE day >= ? GROUP BY version ORDER BY version DESC"
    )
      .bind(since)
      .all();
    schema.dailyStats = true;
    const verRows = allVers?.results ?? [];
    versionTotals = verRows.map((r) => {
      const n = Number(r.n ?? 0);
      const failed = Number(r.failed ?? 0);
      return { version: String(r.version), n, failed, rate: calcRate(n, failed) };
    });
    versions = versionTotals.map((r) => r.version);

    const dailyStmt = version
      ? env.DB.prepare(
          "SELECT day, SUM(n) AS n, SUM(failed) AS failed FROM daily_stats WHERE day >= ? AND version = ? GROUP BY day ORDER BY day ASC"
        ).bind(since, version)
      : env.DB.prepare(
          "SELECT day, SUM(n) AS n, SUM(failed) AS failed FROM daily_stats WHERE day >= ? GROUP BY day ORDER BY day ASC"
        ).bind(since);
    const dailyRes = await dailyStmt.all();
    for (const r of dailyRes?.results ?? []) {
      const n = Number(r.n ?? 0);
      const failed = Number(r.failed ?? 0);
      dailyMap.set(String(r.day), { n, failed });
      recentSuccess += n;
      recentFailed += failed;
    }
  } catch {
    // daily_stats 尚未执行 migrate.sql 时保持降级可见
  }

  const series = dates.map((day) => {
    const d = dailyMap.get(day) ?? { n: 0, failed: 0 };
    return { day, n: d.n, failed: d.failed, rate: calcRate(d.n, d.failed) };
  });

  // 2) 失败环节分布（若选中特定版本优先查 version_failure_points，否则查全量 failure_points）
  let failurePoints = [];
  if (version) {
    try {
      const vpts = await env.DB.prepare(
        "SELECT point, n FROM version_failure_points WHERE version = ? AND n > 0 ORDER BY n DESC, point ASC"
      )
        .bind(version)
        .all();
      schema.versionFailurePoints = true;
      failurePoints = (vpts?.results ?? []).map((r) => ({ point: String(r.point), n: Number(r.n ?? 0) }));
    } catch {
      // 未迁移时回退空列表
    }
  } else {
    try {
      const pts = await env.DB.prepare("SELECT point, n FROM failure_points WHERE n > 0 ORDER BY n DESC, point ASC").all();
      schema.failurePoints = true;
      failurePoints = (pts?.results ?? []).map((r) => ({ point: String(r.point), n: Number(r.n ?? 0) }));
    } catch {
      // 未迁移时忽略
    }
    try {
      await env.DB.prepare("SELECT 1 FROM version_failure_points LIMIT 1").first();
      schema.versionFailurePoints = true;
    } catch {
      // 探测表是否存在
    }
  }

  // 3) 脱敏错误日志汇总 + 平台/模式分布
  let reportCount = 0;
  let latestReportAt = "";
  let oldestReportAt = "";
  let platforms = [];
  let modes = [];
  try {
    const repMeta = await env.DB.prepare(
      "SELECT COUNT(*) AS c, MAX(created_at) AS latest, MIN(created_at) AS oldest FROM reports"
    ).first();
    schema.reports = true;
    reportCount = Number(repMeta?.c ?? 0);
    latestReportAt = repMeta?.latest ? String(repMeta.latest) : "";
    oldestReportAt = repMeta?.oldest ? String(repMeta.oldest) : "";

    const platStmt = version
      ? env.DB.prepare(
          "SELECT CASE WHEN platform = '' THEN 'unknown' ELSE platform END AS name, COUNT(*) AS n FROM reports WHERE version = ? GROUP BY name ORDER BY n DESC, name ASC"
        ).bind(version)
      : env.DB.prepare(
          "SELECT CASE WHEN platform = '' THEN 'unknown' ELSE platform END AS name, COUNT(*) AS n FROM reports GROUP BY name ORDER BY n DESC, name ASC"
        );
    const platRes = await platStmt.all();
    platforms = (platRes?.results ?? []).map((r) => ({ name: String(r.name), n: Number(r.n ?? 0) }));

    const modeStmt = version
      ? env.DB.prepare(
          "SELECT CASE WHEN mode = '' THEN 'unknown' ELSE mode END AS name, COUNT(*) AS n FROM reports WHERE version = ? GROUP BY name ORDER BY n DESC"
        ).bind(version)
      : env.DB.prepare(
          "SELECT CASE WHEN mode = '' THEN 'unknown' ELSE mode END AS name, COUNT(*) AS n FROM reports GROUP BY name ORDER BY n DESC"
        );
    const modeRes = await modeStmt.all();
    modes = (modeRes?.results ?? []).map((r) => ({ name: String(r.name), n: Number(r.n ?? 0) }));
  } catch {
    // reports 表未迁移时忽略
  }

  return {
    generatedAt: new Date().toISOString(),
    window: { days, since, version },
    totals: {
      success: totalSuccess,
      failed: totalFailed,
      total: totalSuccess + totalFailed,
      rate: calcRate(totalSuccess, totalFailed),
    },
    recent: {
      success: recentSuccess,
      failed: recentFailed,
      total: recentSuccess + recentFailed,
      rate: calcRate(recentSuccess, recentFailed),
    },
    reports: {
      count: reportCount,
      limit: MAX_REPORTS_KEEP,
      ttlDays: REPORT_TTL_DAYS,
      latestAt: latestReportAt,
      oldestAt: oldestReportAt,
    },
    versions,
    versionTotals,
    series,
    failurePoints,
    platforms,
    modes,
    schema,
  };
}

export async function queryReports(env, params) {
  const limit = Math.min(Math.max(Number(params.get("limit") ?? "50") || 50, 1), 100);
  const offset = Math.max(Number(params.get("offset") ?? "0") || 0, 0);
  const q = (params.get("q") ?? "").trim().slice(0, 64);
  const version = VERSION_RE.test((params.get("version") ?? "").trim()) ? params.get("version").trim() : "";
  const point = POINT_RE.test((params.get("point") ?? "").trim()) ? params.get("point").trim() : "";
  const modeRaw = (params.get("mode") ?? "").trim();
  const mode = modeRaw === "in" || modeRaw === "out" ? modeRaw : "";
  const platform = PLATFORM_RE.test((params.get("platform") ?? "").trim()) ? params.get("platform").trim() : "";

  const where = [];
  const binds = [];
  if (version) {
    where.push("version = ?");
    binds.push(version);
  }
  if (point) {
    where.push("point = ?");
    binds.push(point);
  }
  if (mode) {
    where.push("mode = ?");
    binds.push(mode);
  }
  if (platform) {
    where.push("platform = ?");
    binds.push(platform);
  }
  if (q) {
    where.push("(id LIKE ? OR log LIKE ?)");
    const like = `%${q}%`;
    binds.push(like, like);
  }
  const clause = where.length > 0 ? `WHERE ${where.join(" AND ")}` : "";

  try {
    const countRow = await env.DB.prepare(`SELECT COUNT(*) AS c FROM reports ${clause}`)
      .bind(...binds)
      .first();
    const listRes = await env.DB.prepare(
      `SELECT id, created_at, version, platform, mode, point, LENGTH(log) AS bytes FROM reports ${clause} ORDER BY created_at DESC LIMIT ? OFFSET ?`
    )
      .bind(...binds, limit, offset)
      .all();

    return {
      total: Number(countRow?.c ?? 0),
      limit,
      offset,
      items: (listRes?.results ?? []).map((r) => ({
        id: String(r.id),
        createdAt: String(r.created_at),
        version: String(r.version ?? ""),
        platform: String(r.platform ?? ""),
        mode: String(r.mode ?? ""),
        point: String(r.point ?? ""),
        bytes: Number(r.bytes ?? 0),
      })),
    };
  } catch {
    return { total: 0, limit, offset, items: [] };
  }
}

export async function getReportById(env, id) {
  if (!REPORT_ID_RE.test(id)) return null;
  try {
    const row = await env.DB.prepare(
      "SELECT id, created_at, version, platform, mode, point, log FROM reports WHERE id = ?"
    )
      .bind(id)
      .first();
    if (!row) return null;
    return {
      id: String(row.id),
      createdAt: String(row.created_at),
      version: String(row.version ?? ""),
      platform: String(row.platform ?? ""),
      mode: String(row.mode ?? ""),
      point: String(row.point ?? ""),
      log: String(row.log ?? ""),
    };
  } catch {
    return null;
  }
}

export async function deleteReportById(env, id) {
  if (!REPORT_ID_RE.test(id)) return false;
  const res = await env.DB.prepare("DELETE FROM reports WHERE id = ?").bind(id).run();
  return (res?.meta?.changes ?? 1) > 0;
}

export async function purgeExpiredReports(env) {
  const cutoff = new Date(Date.now() - REPORT_TTL_DAYS * 86400 * 1000).toISOString();
  const res = await env.DB.prepare(
    `DELETE FROM reports WHERE created_at < ? OR id NOT IN (SELECT id FROM reports ORDER BY created_at DESC LIMIT ${MAX_REPORTS_KEEP})`
  )
    .bind(cutoff)
    .run();
  return { cutoff, deleted: Number(res?.meta?.changes ?? 0) };
}

export function overviewToCSV(ov) {
  const lines = ["day,success,failed,success_rate_pct"];
  for (const row of ov.series) {
    lines.push(`${row.day},${row.n},${row.failed},${row.rate === null ? "" : row.rate}`);
  }
  return lines.join("\n") + "\n";
}

function calcRate(n, failed) {
  const total = n + failed;
  if (total <= 0) return null;
  return Math.round((1000 * n) / total) / 10;
}
