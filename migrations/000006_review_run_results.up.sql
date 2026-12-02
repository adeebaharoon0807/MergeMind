-- The budget a run holds in usage_periods while it is in progress. It is
-- stored on the run so that a retried run never reserves twice and a finished
-- run releases exactly what it held.
ALTER TABLE review_runs
    ADD COLUMN reserved_micro_usd BIGINT NOT NULL DEFAULT 0 CHECK (reserved_micro_usd >= 0),
    -- Overall assessment and notes, such as files that were not reviewed.
    ADD COLUMN summary TEXT NOT NULL DEFAULT '';
