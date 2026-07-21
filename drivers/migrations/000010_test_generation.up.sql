-- Test-case generation (Phase 8): category (what's tested, independent of
-- provenance), provenance columns, agent tool declarations, and a status
-- backfill so the new "only active is executable" guard can't disable
-- existing cases.
ALTER TABLE agent_test_cases ADD COLUMN category          TEXT  NOT NULL DEFAULT '';
ALTER TABLE agent_test_cases ADD COLUMN scenario_tags     JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE agent_test_cases ADD COLUMN generation_source TEXT  NOT NULL DEFAULT 'manual';
ALTER TABLE agent_test_cases ADD COLUMN generated_at      TIMESTAMPTZ;

ALTER TABLE qa_agents ADD COLUMN tools JSONB NOT NULL DEFAULT '[]'::jsonb;

-- Belt-and-suspenders: every pre-existing case becomes executable. New rows
-- default to 'active' at the storage layer already; drafts are only produced
-- by the generator.
UPDATE agent_test_cases SET status = 'active' WHERE status NOT IN ('draft', 'archived');
