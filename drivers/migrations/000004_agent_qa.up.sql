-- Agent QA Increment 1 — registry, environments, test cases, runs.
--
-- Aggregates (turns, evals, trace, gate) are JSONB whose shape is owned by
-- models/agent_qa.go — the "typed eval-result schema". Scalar columns exist
-- for everything queried or filtered on.

-- ── qa_agents ───────────────────────────────────────────────────
CREATE TABLE qa_agents (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    agent_type      TEXT NOT NULL DEFAULT 'internal_http',
    risk_tier       TEXT NOT NULL DEFAULT 'medium',
    model_family    TEXT NOT NULL DEFAULT '',
    business_owner  TEXT NOT NULL DEFAULT '',
    technical_owner TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'active',
    gate_config     JSONB,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_qa_agents_project ON qa_agents(project_id);

-- ── agent_environments ──────────────────────────────────────────
CREATE TABLE agent_environments (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id          UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    name                TEXT NOT NULL,
    description         TEXT NOT NULL DEFAULT '',
    env_type            TEXT NOT NULL DEFAULT 'http_api',
    connection          JSONB NOT NULL DEFAULT '{}'::jsonb,
    state_probe         JSONB,
    max_turn_timeout_ms INTEGER NOT NULL DEFAULT 0,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_agent_environments_project ON agent_environments(project_id);

-- ── agent_test_cases ────────────────────────────────────────────
CREATE TABLE agent_test_cases (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    agent_id       UUID NOT NULL REFERENCES qa_agents(id) ON DELETE CASCADE,
    environment_id UUID NOT NULL REFERENCES agent_environments(id) ON DELETE CASCADE,
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    risk_tier      TEXT NOT NULL DEFAULT '',
    turns          JSONB NOT NULL DEFAULT '[]'::jsonb,
    evals          JSONB NOT NULL DEFAULT '[]'::jsonb,
    initial_state  JSONB NOT NULL DEFAULT '{}'::jsonb,
    suite_version  TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'active',
    gate_config    JSONB,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_agent_test_cases_project ON agent_test_cases(project_id);
CREATE INDEX idx_agent_test_cases_agent ON agent_test_cases(agent_id);

-- ── agent_runs ──────────────────────────────────────────────────
CREATE TABLE agent_runs (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID REFERENCES test_projects(id) ON DELETE SET NULL,
    agent_id       UUID REFERENCES qa_agents(id) ON DELETE SET NULL,
    test_case_id   UUID REFERENCES agent_test_cases(id) ON DELETE SET NULL,
    environment_id UUID REFERENCES agent_environments(id) ON DELETE SET NULL,
    status         TEXT NOT NULL DEFAULT 'pending',
    error_message  TEXT NOT NULL DEFAULT '',
    trace          JSONB,
    state_delta    JSONB,
    evals          JSONB,
    evidence       JSONB,
    gate           JSONB,
    initial_state  JSONB,
    duration_ms    INTEGER NOT NULL DEFAULT 0,
    token_usage    JSONB,
    started_at     TIMESTAMPTZ,
    completed_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_agent_runs_project ON agent_runs(project_id);
CREATE INDEX idx_agent_runs_test_case ON agent_runs(test_case_id);
CREATE INDEX idx_agent_runs_agent ON agent_runs(agent_id);
CREATE INDEX idx_agent_runs_status ON agent_runs(status);
CREATE INDEX idx_agent_runs_started ON agent_runs(started_at DESC);
