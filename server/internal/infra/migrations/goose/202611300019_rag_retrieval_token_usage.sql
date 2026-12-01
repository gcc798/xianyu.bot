-- +goose Up
ALTER TABLE rag_retrieval_runs
    ADD COLUMN token_usage JSONB NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE rag_retrieval_runs DROP COLUMN IF EXISTS token_usage;
