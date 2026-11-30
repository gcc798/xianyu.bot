-- +goose Up
CREATE TABLE rag_retrieval_runs (
    id VARCHAR(36) PRIMARY KEY,
    owner_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    product_id BIGINT,
    query_sha256 VARCHAR(64) NOT NULL,
    status VARCHAR(32) NOT NULL,
    answer_status VARCHAR(32) NOT NULL DEFAULT '',
    profile_id VARCHAR(64) NOT NULL DEFAULT '',
    profile_version VARCHAR(64) NOT NULL DEFAULT '',
    embedding_model VARCHAR(255) NOT NULL DEFAULT '',
    reranker_model VARCHAR(255) NOT NULL DEFAULT '',
    index_version_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    evidence_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    degradations JSONB NOT NULL DEFAULT '[]'::jsonb,
    timings_ms JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_rag_retrieval_runs_owner_created ON rag_retrieval_runs (owner_id, created_at DESC);
CREATE INDEX idx_rag_retrieval_runs_account_created ON rag_retrieval_runs (account_id, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS rag_retrieval_runs;
