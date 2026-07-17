-- Agent QA Increment 2 groundwork — N-sample run groups.
--
-- A group executes one test case N times and stores the distribution
-- summary (gate pass rate, pass^k, critical-failure runs, per-eval rates).
-- Baselines are approved groups: single runs are never baselines because
-- agents are stochastic — a baseline is a distribution.

CREATE TABLE agent_run_groups (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id     UUID REFERENCES test_projects(id) ON DELETE SET NULL,
    agent_id       UUID REFERENCES qa_agents(id) ON DELETE SET NULL,
    test_case_id   UUID REFERENCES agent_test_cases(id) ON DELETE SET NULL,
    environment_id UUID REFERENCES agent_environments(id) ON DELETE SET NULL,
    samples        INTEGER NOT NULL DEFAULT 1,
    status         TEXT NOT NULL DEFAULT 'pending',
    error_message  TEXT NOT NULL DEFAULT '',
    summary        JSONB,
    is_baseline    BOOLEAN NOT NULL DEFAULT false,
    approved_by    TEXT NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ
);
CREATE INDEX idx_agent_run_groups_project ON agent_run_groups(project_id);
CREATE INDEX idx_agent_run_groups_test_case ON agent_run_groups(test_case_id);
CREATE INDEX idx_agent_run_groups_baseline ON agent_run_groups(test_case_id) WHERE is_baseline;

-- Individual runs link back to their group (NULL for one-off runs).
ALTER TABLE agent_runs ADD COLUMN group_id UUID REFERENCES agent_run_groups(id) ON DELETE SET NULL;
CREATE INDEX idx_agent_runs_group ON agent_runs(group_id);
