-- ── workspace origin metadata ───────────────────────────────────
-- Distinguish imported (GitHub-cloned) workspaces from generated
-- workspaces projected from native test cases, and track detached
-- workspaces that the user has taken ownership of.
ALTER TABLE workspaces ADD COLUMN origin             TEXT NOT NULL DEFAULT 'imported';
ALTER TABLE workspaces ADD COLUMN framework          TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN language           TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN generator_id       TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN last_generated_at  TIMESTAMPTZ;
ALTER TABLE workspaces ADD COLUMN generator_config   JSONB NOT NULL DEFAULT '{}';
ALTER TABLE workspaces ADD COLUMN workspace_checksum TEXT NOT NULL DEFAULT '';
ALTER TABLE workspaces ADD COLUMN last_error         TEXT NOT NULL DEFAULT '';

ALTER TABLE workspaces ADD CONSTRAINT workspaces_origin_check
    CHECK (origin IN ('imported', 'generated', 'detached'));

ALTER TABLE workspaces ADD CONSTRAINT workspaces_framework_check
    CHECK (framework IN ('', 'playwright', 'selenium', 'cypress'));
