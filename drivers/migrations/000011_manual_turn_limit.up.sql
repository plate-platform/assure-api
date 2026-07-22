-- Manual (interactive) test cases now carry a user-message budget:
--   1  = single-turn (one message, then assess)
--   N  = multi-turn  (up to N messages)
-- Zero means "unlimited" (the pre-budget behavior).
ALTER TABLE agent_test_cases ADD COLUMN IF NOT EXISTS max_turns INTEGER NOT NULL DEFAULT 0;

-- Every existing manual case was authored as a multi-turn live chat (the only
-- kind the wizard offered), yet rendered as "Single-Turn" because it had no
-- turns/simulation to derive from. Give them a sensible default budget so they
-- read as Multi-Turn and gain an enforced cap; owners can edit it afterwards.
UPDATE agent_test_cases SET max_turns = 6 WHERE interactive = true AND max_turns = 0;
