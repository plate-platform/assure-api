-- Optional target-app pre-authentication for analyze/generate capture.
-- Stores login-sequence STRUCTURE only (steps, selectors, URL patterns,
-- variable keys, timeout) — never credentials. Credentials live in the
-- variables table (var_type='secret') and are referenced by key.
ALTER TABLE test_projects ADD COLUMN auth_config JSONB;
