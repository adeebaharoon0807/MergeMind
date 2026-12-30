-- Model responses of runs in progress, so that a run which needs several
-- attempts continues instead of starting again. Rows are deleted when the run
-- ends. The key is a hash; prompts are never stored.
CREATE TABLE run_responses (
    run_id BIGINT NOT NULL REFERENCES review_runs (id) ON DELETE CASCADE,
    request_key CHAR(64) NOT NULL,
    response TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (run_id, request_key)
);
