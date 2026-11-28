-- 已有 dockhop D1 数据库的增量升级脚本（幂等，不影响已有 counter 数据）：
--   npx wrangler@4 d1 execute dockhop --remote --file migrate.sql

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
