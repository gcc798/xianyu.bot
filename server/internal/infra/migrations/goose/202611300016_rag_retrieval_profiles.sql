-- +goose Up
CREATE TABLE rag_retrieval_profiles (
    id VARCHAR(100) PRIMARY KEY,
    version VARCHAR(64) NOT NULL,
    rrf_constant DOUBLE PRECISION NOT NULL,
    rewrite_queries BOOLEAN NOT NULL DEFAULT FALSE,
    expand_parents BOOLEAN NOT NULL DEFAULT FALSE,
    rerank BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO rag_retrieval_profiles (id, version, rrf_constant, rewrite_queries, expand_parents, rerank)
VALUES
    ('hybrid-v1', '1', 60, FALSE, FALSE, FALSE),
    ('rewrite-v1', '1', 60, TRUE, FALSE, FALSE),
    ('parent-child-v1', '1', 60, FALSE, TRUE, FALSE),
    ('rerank-experiment-v1', '1', 60, FALSE, FALSE, TRUE);

-- +goose Down
DROP TABLE IF EXISTS rag_retrieval_profiles;
