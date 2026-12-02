-- 已有 dockhop D1 数据库（含 v1.1.2 仅含 counter(n) 的老库）的增量升级脚本（保留已有 counter.n 数据）：
--   npx wrangler@4 d1 execute dockhop --remote --file migrate.sql
-- 注：若当前库的 counter 表已包含 failed 列，SQLite 不支持 ADD COLUMN IF NOT EXISTS，只需执行其余建表语句即可。

ALTER TABLE counter ADD COLUMN failed INTEGER NOT NULL DEFAULT 0;
INSERT INTO counter (n, failed) SELECT 0, 0 WHERE NOT EXISTS (SELECT 1 FROM counter);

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
