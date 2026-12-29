-- lafaking initial schema: multi-tenant foundation with row-level security.
-- All tenant-owned rows carry space_id and are protected by RLS policies that
-- compare against the per-transaction `app.space_id` GUC (SET LOCAL).

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS spaces (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS users (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id   uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    name       text NOT NULL,
    token_hash text NOT NULL UNIQUE,          -- sha256(token); plaintext never stored
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS bots (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id      uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    slug          text NOT NULL UNIQUE,       -- external id ("demo")
    name          text NOT NULL,
    system_prompt text NOT NULL,
    approval_mode text NOT NULL CHECK (approval_mode IN ('ask','auto','never')),
    created_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS devices (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id   uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    device_id  text NOT NULL UNIQUE,          -- external id
    bot_id     uuid NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    token_hash text NOT NULL UNIQUE,
    revoked    boolean NOT NULL DEFAULT false,
    last_seen  timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS runs (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id   uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    bot_id     uuid NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    input      text NOT NULL,
    output     text,
    stop_reason text,
    usage_in   bigint NOT NULL DEFAULT 0,
    usage_out  bigint NOT NULL DEFAULT 0,
    cost_usd   numeric(10,6) NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS steps (
    id         bigserial PRIMARY KEY,
    run_id     uuid NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    space_id   uuid NOT NULL,
    seq        int NOT NULL,
    kind       text NOT NULL,                 -- llm | tool | approval | error
    tool       text,
    payload    jsonb NOT NULL DEFAULT '{}',   -- args/result/err evidence chain
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS approvals (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id        uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    bot_id          uuid NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    run_id          uuid,
    summary         text NOT NULL,
    command_preview text,
    state           text NOT NULL DEFAULT 'pending'
                    CHECK (state IN ('pending','approved','rejected','expired','cancelled')),
    decided_by      text,
    expires_at      timestamptz NOT NULL,
    decided_at      timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS sandbox_computers (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    space_id     uuid NOT NULL REFERENCES spaces(id) ON DELETE CASCADE,
    bot_id       uuid NOT NULL REFERENCES bots(id) ON DELETE CASCADE,
    provider     text NOT NULL,               -- in-memory | docker | e2b | ...
    provider_ref text NOT NULL,
    state        text NOT NULL DEFAULT 'running'
                 CHECK (state IN ('running','stopped','destroyed')),
    created_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS audit_log (
    id         bigserial PRIMARY KEY,
    space_id   uuid,
    actor      text NOT NULL,
    action     text NOT NULL,
    detail     jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);

-- ---------- row level security ----------
-- FORCE：表 owner（应用连接账号）也必须走 RLS。owner 默认绕过 RLS，
-- 若仅 ENABLE 而不 FORCE，应用以 owner 身份连接时租户隔离形同虚设。
ALTER TABLE bots            ENABLE ROW LEVEL SECURITY;
ALTER TABLE bots            FORCE ROW LEVEL SECURITY;
ALTER TABLE devices         ENABLE ROW LEVEL SECURITY;
ALTER TABLE devices         FORCE ROW LEVEL SECURITY;
ALTER TABLE runs            ENABLE ROW LEVEL SECURITY;
ALTER TABLE runs            FORCE ROW LEVEL SECURITY;
ALTER TABLE steps           ENABLE ROW LEVEL SECURITY;
ALTER TABLE steps           FORCE ROW LEVEL SECURITY;
ALTER TABLE approvals       ENABLE ROW LEVEL SECURITY;
ALTER TABLE approvals       FORCE ROW LEVEL SECURITY;
ALTER TABLE sandbox_computers ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_computers FORCE ROW LEVEL SECURITY;
ALTER TABLE audit_log       ENABLE ROW LEVEL SECURITY;
ALTER TABLE audit_log       FORCE ROW LEVEL SECURITY;
ALTER TABLE users           ENABLE ROW LEVEL SECURITY;
ALTER TABLE users           FORCE ROW LEVEL SECURITY;

DO $$
DECLARE t text;
BEGIN
    FOREACH t IN ARRAY ARRAY['bots','devices','runs','steps','approvals',
                             'sandbox_computers','audit_log','users'] LOOP
        EXECUTE format(
            'CREATE POLICY tenant_isolation ON %I USING (space_id = current_setting(''app.space_id'', true)::uuid);',
            t);
    END LOOP;
END $$;

-- seed: default space + dev bootstrap (idempotent)
INSERT INTO spaces (id, name)
VALUES ('00000000-0000-0000-0000-000000000001', '默认空间')
ON CONFLICT (id) DO NOTHING;
