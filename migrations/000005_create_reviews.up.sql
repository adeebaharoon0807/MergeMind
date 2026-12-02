CREATE TABLE review_runs (
    id BIGSERIAL PRIMARY KEY,
    pull_request_id BIGINT NOT NULL REFERENCES pull_requests (id) ON DELETE CASCADE,
    head_sha VARCHAR(64) NOT NULL,
    trigger VARCHAR(30) NOT NULL
        CHECK (trigger IN ('opened', 'synchronize', 'reopened', 'ready_for_review', 'comment', 'api')),
    mode VARCHAR(20) NOT NULL DEFAULT 'full' CHECK (mode IN ('full', 'incremental')),
    status VARCHAR(20) NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'publishing', 'completed', 'failed', 'skipped', 'superseded')),
    status_reason TEXT NOT NULL DEFAULT '',
    attempt INTEGER NOT NULL DEFAULT 0,
    lease_expires_at TIMESTAMPTZ,
    model VARCHAR(100) NOT NULL DEFAULT '',
    prompt_version VARCHAR(50) NOT NULL DEFAULT '',
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cost_micro_usd BIGINT NOT NULL DEFAULT 0,
    github_review_id BIGINT,
    check_run_id BIGINT,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX one_active_run_per_pr ON review_runs (pull_request_id)
    WHERE status IN ('queued', 'running', 'publishing');
CREATE INDEX review_runs_pull_request ON review_runs (pull_request_id, id DESC);

CREATE TABLE findings (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES review_runs (id) ON DELETE CASCADE,
    path TEXT NOT NULL,
    start_line INTEGER NOT NULL CHECK (start_line > 0),
    end_line INTEGER NOT NULL,
    side VARCHAR(5) NOT NULL DEFAULT 'RIGHT' CHECK (side IN ('LEFT', 'RIGHT')),
    category VARCHAR(50) NOT NULL,
    severity VARCHAR(20) NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    confidence DOUBLE PRECISION NOT NULL CHECK (confidence BETWEEN 0 AND 1),
    title TEXT NOT NULL,
    body TEXT NOT NULL,
    suggestion TEXT NOT NULL DEFAULT '',
    fingerprint VARCHAR(64) NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'candidate'
        CHECK (status IN ('candidate', 'rejected', 'suppressed', 'published', 'summary_only', 'resolved')),
    github_comment_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (end_line >= start_line)
);

CREATE INDEX findings_run ON findings (run_id);
CREATE INDEX findings_fingerprint ON findings (fingerprint, run_id);

CREATE TABLE llm_calls (
    id BIGSERIAL PRIMARY KEY,
    run_id BIGINT NOT NULL REFERENCES review_runs (id) ON DELETE CASCADE,
    stage VARCHAR(20) NOT NULL CHECK (stage IN ('review', 'verify')),
    model VARCHAR(100) NOT NULL,
    input_tokens BIGINT NOT NULL DEFAULT 0,
    output_tokens BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens BIGINT NOT NULL DEFAULT 0,
    cache_write_tokens BIGINT NOT NULL DEFAULT 0,
    cost_micro_usd BIGINT NOT NULL DEFAULT 0,
    latency_ms BIGINT NOT NULL DEFAULT 0,
    stop_reason VARCHAR(50) NOT NULL DEFAULT '',
    request_id VARCHAR(100) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX llm_calls_run ON llm_calls (run_id);

-- Spend per tenant and calendar month. Reserved cost is held while a run is
-- in progress so that concurrent runs cannot exceed the limit.
CREATE TABLE usage_periods (
    id BIGSERIAL PRIMARY KEY,
    installation_id BIGINT NOT NULL REFERENCES installations (id) ON DELETE CASCADE,
    period DATE NOT NULL CHECK (EXTRACT(DAY FROM period) = 1),
    limit_micro_usd BIGINT NOT NULL CHECK (limit_micro_usd >= 0),
    reserved_micro_usd BIGINT NOT NULL DEFAULT 0 CHECK (reserved_micro_usd >= 0),
    spent_micro_usd BIGINT NOT NULL DEFAULT 0 CHECK (spent_micro_usd >= 0),
    run_count INTEGER NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (installation_id, period)
);
