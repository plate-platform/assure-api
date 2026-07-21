ALTER TABLE qa_agents DROP COLUMN IF EXISTS tools;
ALTER TABLE agent_test_cases DROP COLUMN IF EXISTS generated_at;
ALTER TABLE agent_test_cases DROP COLUMN IF EXISTS generation_source;
ALTER TABLE agent_test_cases DROP COLUMN IF EXISTS scenario_tags;
ALTER TABLE agent_test_cases DROP COLUMN IF EXISTS category;
