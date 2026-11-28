-- dockhop.run 统计与脱敏错误日志用的 D1 数据库。
-- 统计趋势、失败分布与脱敏错误日志通过独立鉴权看板 https://dash.dockhop.run（dashboard/）查看；
-- 主入口 dockhop.run 不再公开 /stats。
--
-- 新建库与表：
--   npx wrangler@4 d1 create dockhop --location apac（把输出的 database_id 写进 wrangler.toml）
--   npx wrangler@4 d1 execute dockhop --remote --file schema.sql
--
-- 已有数据库升级（保留 counter 数据，新增 failure_points / daily_stats / version_failure_points / reports 表）：
--   npx wrangler@4 d1 execute dockhop --remote --file migrate.sql
--
-- 常用查询（仅开发者通过 D1 查看，不对公网暴露日志原文）：
--   查看汇总：
--     SELECT n AS 成功, failed AS 失败, ROUND(100.0 * n / (n + failed), 1) AS 成功率 FROM counter;
--   查看最近 20 份脱敏错误日志摘要：
--     SELECT id, created_at, version, platform, mode, point FROM reports ORDER BY created_at DESC LIMIT 20;
--   按编号查看某份完整脱敏日志：
--     SELECT log FROM reports WHERE id = 'R-xxxxxxxx';

CREATE TABLE IF NOT EXISTS counter (
  n INTEGER NOT NULL,
  failed INTEGER NOT NULL DEFAULT 0
);
INSERT INTO counter (n) SELECT 0 WHERE NOT EXISTS (SELECT 1 FROM counter);

CREATE TABLE IF NOT EXISTS failure_points (
  point TEXT PRIMARY KEY,
  n INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS daily_stats (
  day TEXT NOT NULL,
  version TEXT NOT NULL,
  n INTEGER NOT NULL DEFAULT 0,
  failed INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (day, version)
);

CREATE TABLE IF NOT EXISTS version_failure_points (
  version TEXT NOT NULL,
  point TEXT NOT NULL,
  n INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (version, point)
);

CREATE TABLE IF NOT EXISTS reports (
  id TEXT PRIMARY KEY,
  created_at TEXT NOT NULL,
  version TEXT NOT NULL DEFAULT '',
  platform TEXT NOT NULL DEFAULT '',
  mode TEXT NOT NULL DEFAULT '',
  point TEXT NOT NULL DEFAULT '',
  log TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_reports_created_at ON reports (created_at);
