CREATE TABLE installations (
    id BIGSERIAL PRIMARY KEY,
    github_id BIGINT NOT NULL UNIQUE,
    account_id BIGINT NOT NULL,
    account_login VARCHAR(255) NOT NULL,
    account_type VARCHAR(20) NOT NULL CHECK (account_type IN ('User', 'Organization')),
    status VARCHAR(20) NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended', 'deleted')),
    suspended_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- NOT NULL without a default fails if rows exist. That is intended: a
-- repository without an owner must never be guessed into a tenant.
ALTER TABLE repositories
    ADD COLUMN installation_id BIGINT NOT NULL REFERENCES installations (id) ON DELETE CASCADE,
    ADD COLUMN private BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN default_branch VARCHAR(255) NOT NULL DEFAULT '',
    ADD COLUMN enabled BOOLEAN NOT NULL DEFAULT TRUE,
    ADD COLUMN settings JSONB NOT NULL DEFAULT '{}',
    ADD COLUMN removed_at TIMESTAMPTZ;

CREATE INDEX repositories_installation ON repositories (installation_id);
