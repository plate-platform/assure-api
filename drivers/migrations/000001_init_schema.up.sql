-- Plan 03 Phase 2c — OSS Postgres schema for the assure service.
--
-- This is a clean greenfield schema that faithfully implements the
-- drivers.Storage contract. It deliberately does NOT replicate the legacy
-- Supabase/PostgREST workarounds (e.g. stashing self_healing_enabled inside
-- test_data JSONB) — every model field gets a real column.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- ── test_projects ───────────────────────────────────────────────
CREATE TABLE test_projects (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name           TEXT NOT NULL,
    description    TEXT NOT NULL DEFAULT '',
    base_url       TEXT NOT NULL DEFAULT '',
    framework      TEXT NOT NULL DEFAULT '',
    language       TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'active',
    repository_url TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── test_suites ─────────────────────────────────────────────────
CREATE TABLE test_suites (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id  UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'draft',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_test_suites_project ON test_suites(project_id);

-- ── test_cases ──────────────────────────────────────────────────
CREATE TABLE test_cases (
    id                        UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    suite_id                  UUID NOT NULL REFERENCES test_suites(id) ON DELETE CASCADE,
    name                      TEXT NOT NULL,
    description               TEXT NOT NULL DEFAULT '',
    status                    TEXT NOT NULL DEFAULT 'draft',
    priority                  TEXT NOT NULL DEFAULT '',
    tags                      JSONB NOT NULL DEFAULT '[]'::jsonb,
    test_type                 TEXT NOT NULL DEFAULT '',
    source_file               TEXT NOT NULL DEFAULT '',
    source_line               INTEGER NOT NULL DEFAULT 0,
    generated_code            TEXT NOT NULL DEFAULT '',
    steps                     JSONB NOT NULL DEFAULT '[]'::jsonb,
    self_healing_enabled      BOOLEAN NOT NULL DEFAULT false,
    visual_validation_enabled BOOLEAN NOT NULL DEFAULT false,
    robust_click_enabled      BOOLEAN NOT NULL DEFAULT false,
    feature_toggles           JSONB,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_test_cases_suite ON test_cases(suite_id);

-- ── test_scenarios ──────────────────────────────────────────────
CREATE TABLE test_scenarios (
    id                        UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id                UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    name                      TEXT NOT NULL,
    description               TEXT NOT NULL DEFAULT '',
    status                    TEXT NOT NULL DEFAULT 'draft',
    generated_steps           JSONB NOT NULL DEFAULT '[]'::jsonb,
    test_data                 JSONB NOT NULL DEFAULT '{}'::jsonb,
    self_healing_enabled      BOOLEAN NOT NULL DEFAULT false,
    visual_validation_enabled BOOLEAN NOT NULL DEFAULT false,
    robust_click_enabled      BOOLEAN NOT NULL DEFAULT false,
    feature_toggles           JSONB,
    created_at                TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_test_scenarios_project ON test_scenarios(project_id);

-- ── test_runs ───────────────────────────────────────────────────
CREATE TABLE test_runs (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    scenario_id    UUID REFERENCES test_scenarios(id) ON DELETE SET NULL,
    suite_id       UUID REFERENCES test_suites(id) ON DELETE SET NULL,
    project_id     UUID REFERENCES test_projects(id) ON DELETE SET NULL,
    status         TEXT NOT NULL DEFAULT 'pending',
    error_message  TEXT NOT NULL DEFAULT '',
    duration_ms    INTEGER NOT NULL DEFAULT 0,
    total_tests    INTEGER NOT NULL DEFAULT 0,
    passed_tests   INTEGER NOT NULL DEFAULT 0,
    failed_tests   INTEGER NOT NULL DEFAULT 0,
    session_replay TEXT NOT NULL DEFAULT '',
    execution_mode TEXT NOT NULL DEFAULT '',
    environment    TEXT NOT NULL DEFAULT '',
    session_id     TEXT NOT NULL DEFAULT '',
    steps_executed JSONB,
    results        JSONB,
    token_usage    JSONB,
    started_at     TIMESTAMPTZ,
    completed_at   TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_test_runs_suite ON test_runs(suite_id);
CREATE INDEX idx_test_runs_scenario ON test_runs(scenario_id);
CREATE INDEX idx_test_runs_project ON test_runs(project_id);
CREATE INDEX idx_test_runs_status ON test_runs(status);
CREATE INDEX idx_test_runs_started ON test_runs(started_at DESC);

-- ── rag_sources ─────────────────────────────────────────────────
CREATE TABLE rag_sources (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id    UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    type          TEXT NOT NULL DEFAULT '',
    name          TEXT NOT NULL DEFAULT '',
    url           TEXT NOT NULL DEFAULT '',
    file_path     TEXT NOT NULL DEFAULT '',
    content       TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'pending',
    error_message TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_rag_sources_project ON rag_sources(project_id);

-- ── agent_suggestions ───────────────────────────────────────────
CREATE TABLE agent_suggestions (
    id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id   UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    test_case_id UUID,
    run_id       UUID,
    step_index   INTEGER NOT NULL DEFAULT 0,
    trigger      TEXT NOT NULL DEFAULT '',
    agent_type   TEXT NOT NULL DEFAULT '',
    confidence   DOUBLE PRECISION NOT NULL DEFAULT 0,
    status       TEXT NOT NULL DEFAULT 'pending',
    payload      JSONB NOT NULL DEFAULT '{}'::jsonb,
    accepted_by  TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    resolved_at  TIMESTAMPTZ
);
CREATE INDEX idx_agent_suggestions_project ON agent_suggestions(project_id);
CREATE INDEX idx_agent_suggestions_status ON agent_suggestions(status);

-- ── workspaces ──────────────────────────────────────────────────
-- One workspace per project — UpsertWorkspace / Get / Delete / Mark* all key
-- on project_id, so it carries the uniqueness constraint.
CREATE TABLE workspaces (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID NOT NULL UNIQUE REFERENCES test_projects(id) ON DELETE CASCADE,
    repo_url       TEXT NOT NULL DEFAULT '',
    branch         TEXT NOT NULL DEFAULT '',
    commit_sha     TEXT NOT NULL DEFAULT '',
    status         TEXT NOT NULL DEFAULT 'ready',
    dirty_state    BOOLEAN NOT NULL DEFAULT false,
    last_synced_at TIMESTAMPTZ,
    last_opened_at TIMESTAMPTZ,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- ── environments ────────────────────────────────────────────────
CREATE TABLE environments (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    is_default BOOLEAN NOT NULL DEFAULT false,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, name)
);
CREATE INDEX idx_environments_project ON environments(project_id);

-- ── variables ───────────────────────────────────────────────────
CREATE TABLE variables (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID NOT NULL REFERENCES test_projects(id) ON DELETE CASCADE,
    environment_id UUID REFERENCES environments(id) ON DELETE CASCADE,
    name           TEXT NOT NULL,
    value          TEXT NOT NULL DEFAULT '',
    var_type       TEXT NOT NULL DEFAULT 'string',
    source         TEXT NOT NULL DEFAULT '',
    required       BOOLEAN NOT NULL DEFAULT false,
    description    TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_variables_project ON variables(project_id);
-- A variable name is unique per (project, environment). environment_id NULL
-- means a project-global variable — partial unique indexes handle the NULL
-- case since SQL UNIQUE treats NULLs as distinct.
CREATE UNIQUE INDEX idx_variables_global_name
    ON variables(project_id, name)
    WHERE environment_id IS NULL;
CREATE UNIQUE INDEX idx_variables_env_name
    ON variables(project_id, environment_id, name)
    WHERE environment_id IS NOT NULL;
