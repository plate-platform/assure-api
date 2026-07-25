-- The environment "reset" hook (models.EnvironmentReset) restores ground-truth
-- state before each run's baseline probe. It existed on the model and was
-- exercised by unit tests (in-memory), but was never persisted — so in
-- production env.Reset was always nil and the hook silently no-op'd. Persist it.
ALTER TABLE agent_environments ADD COLUMN IF NOT EXISTS reset JSONB;
