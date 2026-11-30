-- +goose Up
CREATE EXTENSION IF NOT EXISTS vector;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE rag_vector_indexes (
    id VARCHAR(128) PRIMARY KEY,
    provider VARCHAR(32) NOT NULL,
    embedding_model VARCHAR(255) NOT NULL,
    dimensions INTEGER NOT NULL,
    distance VARCHAR(32) NOT NULL,
    physical_name VARCHAR(63) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE UNIQUE INDEX idx_rag_vector_indexes_physical_name ON rag_vector_indexes (physical_name);

-- +goose Down
DO $$
DECLARE
    index_row RECORD;
BEGIN
    FOR index_row IN SELECT physical_name FROM rag_vector_indexes LOOP
        EXECUTE format('DROP TABLE IF EXISTS %I', index_row.physical_name);
    END LOOP;
END $$;

DROP TABLE IF EXISTS rag_vector_indexes;
