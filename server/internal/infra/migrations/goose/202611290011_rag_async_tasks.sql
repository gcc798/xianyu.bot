-- +goose Up
CREATE TABLE rag_build_tasks (
    id BIGSERIAL PRIMARY KEY,
    document_version_id BIGINT NOT NULL,
    index_version_id VARCHAR(128) NOT NULL,
    pipeline_version VARCHAR(128) NOT NULL,
    idempotency_key VARCHAR(255) NOT NULL,
    status VARCHAR(32) NOT NULL,
    stage VARCHAR(64) NOT NULL,
    progress INTEGER NOT NULL DEFAULT 0,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    max_attempts INTEGER NOT NULL DEFAULT 4,
    lease_owner VARCHAR(255),
    lease_expires_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    last_error_code VARCHAR(64),
    last_error_message TEXT,
    completed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX idx_rag_build_tasks_idempotency ON rag_build_tasks (idempotency_key);
CREATE INDEX idx_rag_build_tasks_recovery ON rag_build_tasks (status, lease_expires_at)
    WHERE status = 'running';
CREATE INDEX idx_rag_build_tasks_document_version ON rag_build_tasks (document_version_id);

CREATE TABLE rag_outbox (
    id BIGSERIAL PRIMARY KEY,
    idempotency_key VARCHAR(255) NOT NULL,
    aggregate_type VARCHAR(64) NOT NULL,
    aggregate_id VARCHAR(128) NOT NULL,
    event_type VARCHAR(128) NOT NULL,
    schema_version INTEGER NOT NULL,
    routing_key VARCHAR(128) NOT NULL,
    payload JSONB NOT NULL,
    status VARCHAR(32) NOT NULL,
    attempt_count INTEGER NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    lease_owner VARCHAR(255),
    lease_expires_at TIMESTAMPTZ,
    last_error TEXT,
    published_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX idx_rag_outbox_idempotency ON rag_outbox (idempotency_key);
CREATE INDEX idx_rag_outbox_dispatch ON rag_outbox (status, next_attempt_at, lease_expires_at);

-- +goose Down
DROP TABLE IF EXISTS rag_outbox;
DROP TABLE IF EXISTS rag_build_tasks;
