CREATE TABLE webhook_deliveries (
    id BIGSERIAL PRIMARY KEY,
    delivery_id VARCHAR(100) NOT NULL UNIQUE,
    event VARCHAR(100) NOT NULL,
    action VARCHAR(100) NOT NULL DEFAULT '',
    -- JSON, not JSONB: JSONB rejects the \u0000 escape, which user text can contain.
    payload JSON NOT NULL,
    status VARCHAR(20) NOT NULL DEFAULT 'received'
        CHECK (status IN ('received', 'processed', 'ignored', 'failed')),
    error TEXT NOT NULL DEFAULT '',
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at TIMESTAMPTZ
);

CREATE INDEX webhook_deliveries_received ON webhook_deliveries (received_at);

-- A task waiting to be sent to the queue, and the record of whether it ran.
-- Redis can be rebuilt from this table.
CREATE TABLE outbox (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_type VARCHAR(100) NOT NULL,
    payload JSONB NOT NULL,
    available_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    dispatched_at TIMESTAMPTZ,
    dispatch_count INTEGER NOT NULL DEFAULT 0,
    checked_at TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    failed_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX outbox_pending ON outbox (available_at)
    WHERE dispatched_at IS NULL AND completed_at IS NULL AND failed_at IS NULL;
CREATE INDEX outbox_in_flight ON outbox (dispatched_at)
    WHERE dispatched_at IS NOT NULL AND completed_at IS NULL AND failed_at IS NULL;
CREATE INDEX outbox_completed ON outbox (completed_at) WHERE completed_at IS NOT NULL;
