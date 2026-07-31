-- Agent scope for policy rules (Increment 6).
--
-- Rules were project-wide, so a refund policy could bind to a baggage-claim
-- agent's tests through free-form tagging and fail runs for a policy that was
-- never relevant. A policy document governs a domain; express that structurally.
--
-- Empty array = all agents (genuine cross-cutting safety guardrails).
-- Otherwise the rule only binds to tests whose agent is listed.
ALTER TABLE policy_rules ADD COLUMN IF NOT EXISTS agent_scope JSONB NOT NULL DEFAULT '[]';
