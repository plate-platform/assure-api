-- Human review of agent runs. The automated gate produces a verdict; a human
-- reviewer can agree or disagree (with a comment). The latest review is the
-- human verdict of record; disagreement with the automated result is a
-- "conflict" surfaced by the UI — reviews never mutate the run itself.

CREATE TABLE agent_run_reviews (
    id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id     UUID NOT NULL REFERENCES agent_runs(id) ON DELETE CASCADE,
    reviewer   TEXT NOT NULL DEFAULT '',
    verdict    TEXT NOT NULL, -- passed | failed
    comment    TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_agent_run_reviews_run ON agent_run_reviews(run_id, created_at DESC);
