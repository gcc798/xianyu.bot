-- +goose Up
ALTER TABLE rag_build_tasks
    ADD COLUMN owner_id BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN retry_of_task_id BIGINT;

ALTER TABLE rag_build_tasks
    ALTER COLUMN owner_id DROP DEFAULT;

CREATE INDEX idx_rag_build_tasks_owner ON rag_build_tasks (owner_id, id);
CREATE INDEX idx_rag_build_tasks_retry_of ON rag_build_tasks (retry_of_task_id)
    WHERE retry_of_task_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS idx_rag_build_tasks_retry_of;
DROP INDEX IF EXISTS idx_rag_build_tasks_owner;

ALTER TABLE rag_build_tasks
    DROP COLUMN IF EXISTS retry_of_task_id,
    DROP COLUMN IF EXISTS owner_id;
