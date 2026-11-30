-- +goose Up
CREATE TABLE rag_knowledge_bases (
    id BIGSERIAL PRIMARY KEY,
    owner_id BIGINT NOT NULL,
    scope VARCHAR(32) NOT NULL,
    account_id BIGINT,
    name VARCHAR(160) NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    published_index_version_id VARCHAR(128),
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_rag_knowledge_bases_owner ON rag_knowledge_bases (owner_id, id);
CREATE INDEX idx_rag_knowledge_bases_scope ON rag_knowledge_bases (scope, account_id, status);
CREATE INDEX idx_rag_knowledge_bases_deleted_at ON rag_knowledge_bases (deleted_at);

CREATE TABLE rag_knowledge_base_products (
    knowledge_base_id BIGINT NOT NULL,
    owner_id BIGINT NOT NULL,
    account_id BIGINT NOT NULL,
    product_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (knowledge_base_id, product_id)
);
CREATE INDEX idx_rag_knowledge_base_products_owner ON rag_knowledge_base_products (owner_id, account_id, product_id);

CREATE TABLE rag_documents (
    id BIGSERIAL PRIMARY KEY,
    knowledge_base_id BIGINT NOT NULL,
    owner_id BIGINT NOT NULL,
    source_type VARCHAR(32) NOT NULL,
    title VARCHAR(500) NOT NULL,
    source_uri TEXT NOT NULL,
    current_version_id BIGINT,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_rag_documents_knowledge_base ON rag_documents (knowledge_base_id, status, id);
CREATE INDEX idx_rag_documents_owner ON rag_documents (owner_id, id);
CREATE INDEX idx_rag_documents_deleted_at ON rag_documents (deleted_at);
CREATE UNIQUE INDEX idx_rag_documents_source_identity ON rag_documents (knowledge_base_id, source_type, title) WHERE deleted_at IS NULL;

CREATE TABLE rag_document_versions (
    id BIGSERIAL PRIMARY KEY,
    document_id BIGINT NOT NULL,
    knowledge_base_id BIGINT NOT NULL,
    owner_id BIGINT NOT NULL,
    content_sha256 VARCHAR(64) NOT NULL,
    content_type VARCHAR(128) NOT NULL,
    inline_content TEXT NOT NULL DEFAULT '',
    object_key TEXT NOT NULL DEFAULT '',
    status VARCHAR(32) NOT NULL DEFAULT 'staging',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE UNIQUE INDEX idx_rag_document_versions_content ON rag_document_versions (document_id, content_sha256);
CREATE INDEX idx_rag_document_versions_owner ON rag_document_versions (owner_id, document_id, id);

CREATE TABLE rag_index_versions (
    id VARCHAR(128) PRIMARY KEY,
    knowledge_base_id BIGINT NOT NULL,
    owner_id BIGINT NOT NULL,
    provider VARCHAR(32) NOT NULL,
    embedding_model VARCHAR(255) NOT NULL,
    dimensions INTEGER NOT NULL,
    distance VARCHAR(32) NOT NULL,
    pipeline_version VARCHAR(128) NOT NULL,
    state VARCHAR(32) NOT NULL,
    chunk_count BIGINT NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    published_at TIMESTAMPTZ,
    retired_at TIMESTAMPTZ
);
CREATE INDEX idx_rag_index_versions_knowledge_base ON rag_index_versions (knowledge_base_id, state, created_at DESC);
CREATE INDEX idx_rag_index_versions_owner ON rag_index_versions (owner_id, id);

CREATE TABLE rag_index_documents (
    index_version_id VARCHAR(128) NOT NULL,
    document_version_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (index_version_id, document_version_id)
);
CREATE INDEX idx_rag_index_documents_document_version ON rag_index_documents (document_version_id);

CREATE TABLE rag_chunks (
    id VARCHAR(128) PRIMARY KEY,
    knowledge_base_id BIGINT NOT NULL,
    document_id BIGINT NOT NULL,
    document_version_id BIGINT NOT NULL,
    index_version_id VARCHAR(128) NOT NULL,
    owner_id BIGINT NOT NULL,
    scope VARCHAR(32) NOT NULL,
    account_id BIGINT,
    product_ids JSONB NOT NULL DEFAULT '[]'::jsonb,
    parent_chunk_id VARCHAR(128) NOT NULL DEFAULT '',
    source_uri TEXT NOT NULL,
    position INTEGER NOT NULL,
    content TEXT NOT NULL,
    attributes JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_rag_chunks_index_version ON rag_chunks (index_version_id, document_id, position);
CREATE INDEX idx_rag_chunks_owner_scope ON rag_chunks (owner_id, scope, account_id, knowledge_base_id);
CREATE INDEX idx_rag_chunks_content_trgm ON rag_chunks USING gin (content gin_trgm_ops);

-- +goose Down
DROP TABLE IF EXISTS rag_chunks;
DROP TABLE IF EXISTS rag_index_documents;
DROP TABLE IF EXISTS rag_index_versions;
DROP TABLE IF EXISTS rag_document_versions;
DROP TABLE IF EXISTS rag_documents;
DROP TABLE IF EXISTS rag_knowledge_base_products;
DROP TABLE IF EXISTS rag_knowledge_bases;
