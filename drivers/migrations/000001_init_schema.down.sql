-- Plan 03 Phase 2c — drop the OSS assure schema.
-- Dropped in reverse dependency order; CASCADE handles the FK indexes.

DROP TABLE IF EXISTS variables;
DROP TABLE IF EXISTS environments;
DROP TABLE IF EXISTS workspaces;
DROP TABLE IF EXISTS agent_suggestions;
DROP TABLE IF EXISTS rag_sources;
DROP TABLE IF EXISTS test_runs;
DROP TABLE IF EXISTS test_scenarios;
DROP TABLE IF EXISTS test_cases;
DROP TABLE IF EXISTS test_suites;
DROP TABLE IF EXISTS test_projects;
