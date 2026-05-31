-- Drop constraints before columns so rollback is repeatable.
ALTER TABLE workspaces DROP CONSTRAINT IF EXISTS workspaces_framework_check;
ALTER TABLE workspaces DROP CONSTRAINT IF EXISTS workspaces_origin_check;

ALTER TABLE workspaces DROP COLUMN IF EXISTS last_error;
ALTER TABLE workspaces DROP COLUMN IF EXISTS workspace_checksum;
ALTER TABLE workspaces DROP COLUMN IF EXISTS generator_config;
ALTER TABLE workspaces DROP COLUMN IF EXISTS last_generated_at;
ALTER TABLE workspaces DROP COLUMN IF EXISTS generator_id;
ALTER TABLE workspaces DROP COLUMN IF EXISTS language;
ALTER TABLE workspaces DROP COLUMN IF EXISTS framework;
ALTER TABLE workspaces DROP COLUMN IF EXISTS origin;
