-- +goose Up
CREATE TABLE xy_customer_reply_tasks (
    id BIGSERIAL PRIMARY KEY,
    owner_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    product_id BIGINT NOT NULL DEFAULT 0,
    message_id BIGINT NOT NULL,
    message_time BIGINT NOT NULL DEFAULT 0,
    session_id VARCHAR(255) NOT NULL,
    status VARCHAR(32) NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 3,
    lease_owner VARCHAR(255),
    lease_expires_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    result JSONB,
    error_code VARCHAR(64),
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX idx_xy_customer_reply_tasks_message ON xy_customer_reply_tasks (message_id);
CREATE INDEX idx_xy_customer_reply_tasks_owner_status ON xy_customer_reply_tasks (owner_id, status, created_at DESC);
CREATE INDEX idx_xy_customer_reply_tasks_session_status ON xy_customer_reply_tasks (account_id, session_id, status);
CREATE INDEX idx_xy_customer_reply_tasks_session_order ON xy_customer_reply_tasks (account_id, session_id, message_time);
CREATE INDEX idx_xy_customer_reply_tasks_recovery ON xy_customer_reply_tasks (status, lease_expires_at)
    WHERE status = 'running';

-- +goose Down
DROP TABLE IF EXISTS xy_customer_reply_tasks;
