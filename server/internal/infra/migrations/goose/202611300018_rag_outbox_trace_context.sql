-- +goose Up
ALTER TABLE rag_outbox
    ADD COLUMN trace_context JSONB NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE rag_outbox
    DROP COLUMN trace_context;
