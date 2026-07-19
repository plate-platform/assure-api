-- Increment 3a: browser_ui environment configuration (selectors, login,
-- lifecycle timings) — JSONB shaped by models.BrowserUIConfig.
ALTER TABLE agent_environments ADD COLUMN browser_ui JSONB;
