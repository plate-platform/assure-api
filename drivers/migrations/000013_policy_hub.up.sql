-- Track B (Policy Hub) Increment 1 — policy ingestion data model.
--
-- The net-new half of the Air Canada pilot: an authoritative policy document is
-- ingested as an immutable, content-hashed snapshot, split into clauses, and
-- (later) compiled into approved, versioned rules. Track A never needed any of
-- this — the policy was expressed directly as checks. These four tables are the
-- foundation the Policy Compiler (Increment 2) and change-impact analysis
-- (Increment 3) build on. Postgres-only, mirroring the Agent QA tables.

CREATE TABLE policy_sources (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id    UUID NOT NULL,
    title         TEXT NOT NULL,
    provider      TEXT NOT NULL DEFAULT 'file',   -- file | confluence | sharepoint
    authoritative BOOLEAN NOT NULL DEFAULT true,
    owner         TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT 'active',  -- active | archived
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_policy_sources_project ON policy_sources(project_id, created_at DESC);

-- Snapshots are immutable: a given (source, content) is inserted once. Re-uploading
-- identical content is idempotent via the content-hash unique constraint.
CREATE TABLE policy_snapshots (
    id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    source_id      UUID NOT NULL REFERENCES policy_sources(id) ON DELETE CASCADE,
    source_version TEXT NOT NULL DEFAULT '',
    content_hash   TEXT NOT NULL,                 -- 'sha256:...'
    content        TEXT NOT NULL,                 -- immutable raw policy text
    retrieved_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (source_id, content_hash)
);
CREATE INDEX idx_policy_snapshots_source ON policy_snapshots(source_id, created_at DESC);

CREATE TABLE policy_clauses (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    snapshot_id UUID NOT NULL REFERENCES policy_snapshots(id) ON DELETE CASCADE,
    ordinal     INT NOT NULL DEFAULT 0,
    heading     TEXT NOT NULL DEFAULT '',
    text        TEXT NOT NULL,
    locator     JSONB NOT NULL DEFAULT '{}',      -- {section, page}
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_policy_clauses_snapshot ON policy_clauses(snapshot_id, ordinal);

-- Rules are the human-approved, executable interpretation of clauses. Never
-- activated autonomously — a policy owner moves them draft → approved → active.
CREATE TABLE policy_rules (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id       UUID NOT NULL,
    source_id        UUID NOT NULL REFERENCES policy_sources(id) ON DELETE CASCADE,
    snapshot_id      UUID NOT NULL REFERENCES policy_snapshots(id) ON DELETE CASCADE,
    rule_key         TEXT NOT NULL DEFAULT '',    -- e.g. AC-REFUND-001
    name             TEXT NOT NULL DEFAULT '',
    status           TEXT NOT NULL DEFAULT 'draft', -- draft|needs_clarification|reviewed|approved|active|retired
    severity         TEXT NOT NULL DEFAULT 'major',
    config           JSONB NOT NULL DEFAULT '{}',  -- applicability / expected outcome / evidence
    source_citations JSONB NOT NULL DEFAULT '[]',  -- [{clause_id, label}]
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    approved_by      TEXT NOT NULL DEFAULT '',
    approved_at      TIMESTAMPTZ
);
CREATE INDEX idx_policy_rules_source ON policy_rules(source_id, created_at DESC);
CREATE INDEX idx_policy_rules_project ON policy_rules(project_id, status);
