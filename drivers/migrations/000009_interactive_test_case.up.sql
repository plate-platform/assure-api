-- Manual/interactive test cases: a human chats with the agent live, assessed
-- at the end. No scripted turns or persona.
ALTER TABLE agent_test_cases ADD COLUMN interactive BOOLEAN NOT NULL DEFAULT false;
