CREATE TABLE pull_requests (
    id BIGSERIAL PRIMARY KEY,
    repository_id BIGINT NOT NULL REFERENCES repositories (id) ON DELETE CASCADE,
    number INTEGER NOT NULL CHECK (number > 0),
    title TEXT NOT NULL DEFAULT '',
    author_login VARCHAR(255) NOT NULL,
    author_association VARCHAR(40) NOT NULL DEFAULT 'NONE',
    head_sha VARCHAR(64) NOT NULL,
    base_sha VARCHAR(64) NOT NULL,
    base_ref VARCHAR(255) NOT NULL,
    is_fork BOOLEAN NOT NULL DEFAULT FALSE,
    draft BOOLEAN NOT NULL DEFAULT FALSE,
    state VARCHAR(20) NOT NULL CHECK (state IN ('open', 'closed', 'merged')),
    last_reviewed_sha VARCHAR(64),
    -- GitHub's own timestamp, used to ignore events that arrive out of order.
    github_updated_at TIMESTAMPTZ NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (repository_id, number)
);
