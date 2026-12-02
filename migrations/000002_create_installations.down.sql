ALTER TABLE repositories
    DROP COLUMN installation_id,
    DROP COLUMN private,
    DROP COLUMN default_branch,
    DROP COLUMN enabled,
    DROP COLUMN settings,
    DROP COLUMN removed_at;

DROP TABLE installations;
