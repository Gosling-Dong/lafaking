-- 002_server_records.sql — 应用层记录持久化（run 审批 证据链）
-- 应用引用 ID（run-xxx / apr-xxx / sp-1 / demo）与 PG uuid 外键解耦；
-- RLS 以 space_ref 文本比较实现 per-space 隔离（与 001 的 uuid 语义一致）。

CREATE TABLE IF NOT EXISTS server_records (
    id         text PRIMARY KEY,           -- 应用层 ID（run-xxx / apr-xxx）
    kind       text NOT NULL,              -- 'run' | 'approval'
    space_ref  text NOT NULL,              -- 应用空间引用（sp-1）
    bot_ref    text,                       -- 应用 bot 引用（demo）
    payload    jsonb NOT NULL,             -- RunRecord / Approval 快照（含证据链）
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_server_records_space
    ON server_records (space_ref, kind, created_at DESC);

ALTER TABLE server_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE server_records FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON server_records
    USING (space_ref = current_setting('app.space_id_ref', true));
