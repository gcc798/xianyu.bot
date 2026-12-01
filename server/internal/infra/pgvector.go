package infra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/lib/pq"
	pgvector "github.com/pgvector/pgvector-go"
	"gorm.io/gorm"
)

const pgVectorProvider = "pgvector"

// PGVectorStore 在 PostgreSQL 中为每个不可变索引版本维护独立向量表和 HNSW 索引。
type PGVectorStore struct {
	db *gorm.DB // db 同时保存物理向量表和索引配置事实。
}

// NewPGVectorStore 创建复用现有 PostgreSQL 连接池的向量库实现。
func NewPGVectorStore(db *gorm.DB) *PGVectorStore {
	return &PGVectorStore{db: db}
}

// EnsureIndex 原子创建与 IndexSpec 绑定的物理表和 HNSW 索引；相同 ID 的不兼容配置会失败。
func (s *PGVectorStore) EnsureIndex(ctx context.Context, index rag.IndexSpec) error {
	if err := validatePGVectorIndex(index); err != nil {
		return err
	}
	if s == nil || s.db == nil {
		return errors.New("pgvector 未初始化")
	}
	physicalName := pgVectorPhysicalName(index.ID)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, index.ID).Error; err != nil {
			return fmt.Errorf("锁定 pgvector 索引版本: %w", err)
		}
		var existing pgVectorIndexRow
		if err := tx.Raw(`SELECT * FROM rag_vector_indexes WHERE id = ?`, index.ID).Scan(&existing).Error; err != nil {
			return fmt.Errorf("读取 pgvector 索引配置: %w", err)
		}
		if existing.ID != "" {
			if existing.Provider != pgVectorProvider || existing.EmbeddingModel != index.EmbeddingModel ||
				existing.Dimensions != index.Dimensions || existing.Distance != string(index.Distance) ||
				existing.PhysicalName != physicalName {
				return fmt.Errorf("%w: 索引 %s 的物理配置不兼容", rag.ErrIndexConflict, index.ID)
			}
			return nil
		}
		return createPGVectorPhysicalIndex(tx, index, physicalName)
	})
	return classifyVectorStoreError("确保 pgvector 索引", err)
}

// createPGVectorPhysicalIndex 创建物理表、查询索引并登记索引配置，调用方负责事务和并发锁。
func createPGVectorPhysicalIndex(tx *gorm.DB, index rag.IndexSpec, physicalName string) error {
	// 表名只来自索引 ID 的 SHA-256 摘要，不拼接外部可控标识。
	createTable := fmt.Sprintf(`CREATE TABLE %s (
			chunk_id VARCHAR(255) PRIMARY KEY,
			content TEXT NOT NULL,
			owner_id BIGINT NOT NULL,
			knowledge_base_id BIGINT NOT NULL,
			document_id BIGINT NOT NULL,
			document_version_id BIGINT NOT NULL,
			index_version_id VARCHAR(128) NOT NULL,
			scope VARCHAR(32) NOT NULL,
			account_id BIGINT,
			product_ids BIGINT[] NOT NULL DEFAULT '{}',
			parent_chunk_id VARCHAR(255),
			source_uri TEXT NOT NULL,
			position INTEGER NOT NULL,
			attributes JSONB NOT NULL DEFAULT '{}',
			embedding vector(%d) NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`, physicalName, index.Dimensions)
	if err := tx.Exec(createTable).Error; err != nil {
		return fmt.Errorf("创建 pgvector 物理表: %w", err)
	}
	// 权限和商品过滤索引与向量索引一起创建，确保物理索引可直接用于完整检索条件。
	metadataIndex := fmt.Sprintf(`CREATE INDEX %s_scope_idx ON %s (owner_id, scope, account_id, index_version_id)`, physicalName, physicalName)
	if err := tx.Exec(metadataIndex).Error; err != nil {
		return fmt.Errorf("创建 pgvector 权限索引: %w", err)
	}
	productIndex := fmt.Sprintf(`CREATE INDEX %s_products_idx ON %s USING GIN (product_ids)`, physicalName, physicalName)
	if err := tx.Exec(productIndex).Error; err != nil {
		return fmt.Errorf("创建 pgvector 商品索引: %w", err)
	}
	opClass, err := pgVectorOperatorClass(index.Distance)
	if err != nil {
		return err
	}
	hnswIndex := fmt.Sprintf(`CREATE INDEX %s_embedding_idx ON %s USING hnsw (embedding %s)`, physicalName, physicalName, opClass)
	if err := tx.Exec(hnswIndex).Error; err != nil {
		return fmt.Errorf("创建 pgvector HNSW 索引: %w", err)
	}
	if err := tx.Exec(`INSERT INTO rag_vector_indexes
			(id, provider, embedding_model, dimensions, distance, physical_name)
			VALUES (?, ?, ?, ?, ?, ?)`, index.ID, pgVectorProvider, index.EmbeddingModel,
		index.Dimensions, index.Distance, physicalName).Error; err != nil {
		return fmt.Errorf("登记 pgvector 索引配置: %w", err)
	}
	return nil
}

// Upsert 在事务内幂等写入一批 Chunk；任一记录失败时整批回滚。
func (s *PGVectorStore) Upsert(ctx context.Context, index rag.IndexSpec, records []rag.VectorRecord) error {
	if err := validatePGVectorIndex(index); err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("%w: pgvector 写入记录不能为空", rag.ErrInvalidRequest)
	}
	physicalName, err := s.pgVectorTable(ctx, index)
	if err != nil {
		return err
	}
	statement := fmt.Sprintf(`INSERT INTO %s (
		chunk_id, content, owner_id, knowledge_base_id, document_id, document_version_id,
		index_version_id, scope, account_id, product_ids, parent_chunk_id, source_uri,
		position, attributes, embedding, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?::jsonb, ?, CURRENT_TIMESTAMP)
	ON CONFLICT (chunk_id) DO UPDATE SET
		content = EXCLUDED.content, owner_id = EXCLUDED.owner_id,
		knowledge_base_id = EXCLUDED.knowledge_base_id, document_id = EXCLUDED.document_id,
		document_version_id = EXCLUDED.document_version_id, index_version_id = EXCLUDED.index_version_id,
		scope = EXCLUDED.scope, account_id = EXCLUDED.account_id, product_ids = EXCLUDED.product_ids,
		parent_chunk_id = EXCLUDED.parent_chunk_id, source_uri = EXCLUDED.source_uri,
		position = EXCLUDED.position, attributes = EXCLUDED.attributes,
		embedding = EXCLUDED.embedding, updated_at = CURRENT_TIMESTAMP`, physicalName)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, record := range records {
			if err := record.Validate(index); err != nil {
				return err
			}
			attributes, err := json.Marshal(record.Document.MetaData)
			if err != nil {
				return fmt.Errorf("编码 Chunk Metadata: %w", err)
			}
			if err := tx.Exec(statement,
				record.Document.ID, record.Document.Content, record.Metadata.OwnerID,
				record.Metadata.KnowledgeBaseID, record.Metadata.DocumentID, record.Metadata.DocumentVersionID,
				record.Metadata.IndexVersionID, record.Metadata.Scope, record.Metadata.AccountID,
				pq.Array(uintsToInt64(record.Metadata.ProductIDs)), nullableString(record.Metadata.ParentChunkID), record.Metadata.SourceURI,
				record.Metadata.Position, string(attributes), pgvector.NewVector(float64ToFloat32(record.Vector)),
			).Error; err != nil {
				return fmt.Errorf("写入 pgvector Chunk %s: %w", record.Document.ID, err)
			}
		}
		return nil
	})
	return classifyVectorStoreError("批量写入 pgvector", err)
}

// Search 在 SQL 权限条件内执行 HNSW Dense Search，并把距离统一转换为越大越相关的分数。
func (s *PGVectorStore) Search(ctx context.Context, query rag.DenseSearch) ([]rag.SearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if err := validatePGVectorIndex(query.Index); err != nil {
		return nil, err
	}
	physicalName, err := s.pgVectorTable(ctx, query.Index)
	if err != nil {
		return nil, err
	}
	operator, err := pgVectorDistanceOperator(query.Index.Distance)
	if err != nil {
		return nil, err
	}
	where, args := pgVectorAuthorization(query.Scope)
	for _, filter := range query.Filters {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.Values)), ",")
		where += fmt.Sprintf(" AND attributes ->> ? IN (%s)", placeholders)
		args = append(args, filter.Key)
		for _, value := range filter.Values {
			args = append(args, value)
		}
	}
	vector := pgvector.NewVector(float64ToFloat32(query.Vector))
	statement := fmt.Sprintf(`SELECT chunk_id, content, owner_id, knowledge_base_id, document_id,
		document_version_id, index_version_id, scope, account_id, product_ids,
		parent_chunk_id, source_uri, position, attributes,
		embedding %s ? AS distance
		FROM %s WHERE %s ORDER BY embedding %s ? LIMIT ?`, operator, physicalName, where, operator)
	args = append([]any{vector}, args...)
	args = append(args, vector, query.TopK)
	var rows []pgVectorSearchRow
	if err := s.db.WithContext(ctx).Raw(statement, args...).Scan(&rows).Error; err != nil {
		return nil, classifyVectorStoreError("检索 pgvector", err)
	}
	hits := make([]rag.SearchHit, 0, len(rows))
	for _, row := range rows {
		attributes := map[string]any{}
		if err := json.Unmarshal(row.Attributes, &attributes); err != nil {
			return nil, fmt.Errorf("解析 pgvector Chunk Metadata: %w", err)
		}
		hits = append(hits, rag.SearchHit{
			Document: &schema.Document{ID: row.ChunkID, Content: row.Content, MetaData: attributes},
			Metadata: rag.ChunkMetadata{
				OwnerID: row.OwnerID, KnowledgeBaseID: row.KnowledgeBaseID, DocumentID: row.DocumentID,
				DocumentVersionID: row.DocumentVersionID, IndexVersionID: row.IndexVersionID,
				Scope: rag.ScopeType(row.Scope), AccountID: row.AccountID, ProductIDs: int64sToUints(row.ProductIDs),
				ParentChunkID: row.ParentChunkID, SourceURI: row.SourceURI, Position: row.Position,
			},
			Score: pgVectorScore(query.Index.Distance, row.Distance),
		})
	}
	return hits, nil
}

// Count 返回目标物理索引的 Chunk 数量。
func (s *PGVectorStore) Count(ctx context.Context, index rag.IndexSpec) (int64, error) {
	physicalName, err := s.pgVectorTable(ctx, index)
	if err != nil {
		return 0, err
	}
	var count int64
	if err := s.db.WithContext(ctx).Raw(fmt.Sprintf(`SELECT count(*) FROM %s`, physicalName)).Scan(&count).Error; err != nil {
		return 0, classifyVectorStoreError("统计 pgvector 索引", err)
	}
	return count, nil
}

// ForEachBatch 按 Chunk ID 游标读取索引记录，迁移时不将完整索引载入内存。
func (s *PGVectorStore) ForEachBatch(
	ctx context.Context,
	index rag.IndexSpec,
	batchSize int,
	yield func([]rag.VectorRecord) error,
) error {
	if batchSize <= 0 || yield == nil {
		return fmt.Errorf("%w: pgvector 迁移批量大小或回调无效", rag.ErrInvalidRequest)
	}
	physicalName, err := s.pgVectorTable(ctx, index)
	if err != nil {
		return err
	}
	lastChunkID := ""
	for {
		var rows []pgVectorRecordRow
		statement := fmt.Sprintf(`SELECT chunk_id, content, owner_id, knowledge_base_id, document_id,
			document_version_id, index_version_id, scope, account_id, product_ids,
			parent_chunk_id, source_uri, position, attributes, embedding
			FROM %s WHERE chunk_id > ? ORDER BY chunk_id LIMIT ?`, physicalName)
		if err := s.db.WithContext(ctx).Raw(statement, lastChunkID, batchSize).Scan(&rows).Error; err != nil {
			return classifyVectorStoreError("分页读取 pgvector 索引", err)
		}
		if len(rows) == 0 {
			return nil
		}
		records := make([]rag.VectorRecord, 0, len(rows))
		for _, row := range rows {
			attributes := map[string]any{}
			if err := json.Unmarshal(row.Attributes, &attributes); err != nil {
				return fmt.Errorf("解析 pgvector Chunk Metadata: %w", err)
			}
			records = append(records, rag.VectorRecord{
				Document: &schema.Document{ID: row.ChunkID, Content: row.Content, MetaData: attributes},
				Metadata: rag.ChunkMetadata{
					OwnerID: row.OwnerID, KnowledgeBaseID: row.KnowledgeBaseID, DocumentID: row.DocumentID,
					DocumentVersionID: row.DocumentVersionID, IndexVersionID: row.IndexVersionID,
					Scope: rag.ScopeType(row.Scope), AccountID: row.AccountID, ProductIDs: int64sToUints(row.ProductIDs),
					ParentChunkID: row.ParentChunkID, SourceURI: row.SourceURI, Position: row.Position,
				},
				Vector: float32ToFloat64(row.Embedding.Slice()),
			})
		}
		if err := yield(records); err != nil {
			return err
		}
		lastChunkID = rows[len(rows)-1].ChunkID
		if len(rows) < batchSize {
			return nil
		}
	}
}

// DeleteIndex 原子删除指定版本的物理表和配置记录，不影响其他不可变索引版本。
func (s *PGVectorStore) DeleteIndex(ctx context.Context, index rag.IndexSpec) error {
	if err := validatePGVectorIndex(index); err != nil {
		return err
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext(?))`, index.ID).Error; err != nil {
			return err
		}
		var row pgVectorIndexRow
		if err := tx.Raw(`SELECT * FROM rag_vector_indexes WHERE id = ?`, index.ID).Scan(&row).Error; err != nil {
			return err
		}
		if row.ID == "" {
			return fmt.Errorf("%w: %s", rag.ErrIndexNotFound, index.ID)
		}
		if err := comparePGVectorIndex(row, index); err != nil {
			return err
		}
		if err := tx.Exec(fmt.Sprintf(`DROP TABLE %s`, row.PhysicalName)).Error; err != nil {
			return err
		}
		if err := tx.Exec(`DELETE FROM rag_vector_indexes WHERE id = ?`, index.ID).Error; err != nil {
			return err
		}
		return nil
	})
	return classifyVectorStoreError("删除 pgvector 索引", err)
}

// Health 验证 PostgreSQL 可访问且 vector 扩展已安装。
func (s *PGVectorStore) Health(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("pgvector 未初始化")
	}
	var version string
	if err := s.db.WithContext(ctx).Raw(`SELECT extversion FROM pg_extension WHERE extname = 'vector'`).Scan(&version).Error; err != nil {
		return classifyVectorStoreError("检查 pgvector 扩展", err)
	}
	if version == "" {
		return fmt.Errorf("%w: PostgreSQL 未安装 vector 扩展", rag.ErrProviderUnavailable)
	}
	return nil
}

type pgVectorIndexRow struct {
	ID             string
	Provider       string
	EmbeddingModel string
	Dimensions     int
	Distance       string
	PhysicalName   string
}

type pgVectorSearchRow struct {
	ChunkID           string
	Content           string
	OwnerID           uint
	KnowledgeBaseID   uint
	DocumentID        uint
	DocumentVersionID uint
	IndexVersionID    string
	Scope             string
	AccountID         *uint
	ProductIDs        pq.Int64Array `gorm:"type:bigint[]"`
	ParentChunkID     string
	SourceURI         string
	Position          int
	Attributes        []byte
	Distance          float64
}

type pgVectorRecordRow struct {
	ChunkID           string
	Content           string
	OwnerID           uint
	KnowledgeBaseID   uint
	DocumentID        uint
	DocumentVersionID uint
	IndexVersionID    string
	Scope             string
	AccountID         *uint
	ProductIDs        pq.Int64Array `gorm:"type:bigint[]"`
	ParentChunkID     string
	SourceURI         string
	Position          int
	Attributes        []byte
	Embedding         pgvector.Vector
}

func (s *PGVectorStore) pgVectorTable(ctx context.Context, index rag.IndexSpec) (string, error) {
	if err := validatePGVectorIndex(index); err != nil {
		return "", err
	}
	var row pgVectorIndexRow
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM rag_vector_indexes WHERE id = ?`, index.ID).Scan(&row).Error; err != nil {
		return "", classifyVectorStoreError("读取 pgvector 索引", err)
	}
	if row.ID == "" {
		return "", fmt.Errorf("%w: %s", rag.ErrIndexNotFound, index.ID)
	}
	if err := comparePGVectorIndex(row, index); err != nil {
		return "", err
	}
	return row.PhysicalName, nil
}

func validatePGVectorIndex(index rag.IndexSpec) error {
	if err := index.Validate(); err != nil {
		return err
	}
	if !strings.EqualFold(index.Provider, pgVectorProvider) {
		return fmt.Errorf("%w: pgvector 不能处理 Provider %s", rag.ErrInvalidRequest, index.Provider)
	}
	return nil
}

func comparePGVectorIndex(row pgVectorIndexRow, index rag.IndexSpec) error {
	if row.Provider != pgVectorProvider || row.EmbeddingModel != index.EmbeddingModel ||
		row.Dimensions != index.Dimensions || row.Distance != string(index.Distance) {
		return fmt.Errorf("%w: 索引 %s 的配置不兼容", rag.ErrIndexConflict, index.ID)
	}
	return nil
}

func pgVectorPhysicalName(indexID string) string {
	digest := sha256.Sum256([]byte(indexID))
	return "rag_vec_" + hex.EncodeToString(digest[:8])
}

func pgVectorOperatorClass(metric rag.DistanceMetric) (string, error) {
	switch metric {
	case rag.DistanceCosine:
		return "vector_cosine_ops", nil
	case rag.DistanceInnerProduct:
		return "vector_ip_ops", nil
	case rag.DistanceL2:
		return "vector_l2_ops", nil
	default:
		return "", fmt.Errorf("%w: 不支持的 pgvector 距离 %s", rag.ErrInvalidRequest, metric)
	}
}

func pgVectorDistanceOperator(metric rag.DistanceMetric) (string, error) {
	switch metric {
	case rag.DistanceCosine:
		return "<=>", nil
	case rag.DistanceInnerProduct:
		return "<#>", nil
	case rag.DistanceL2:
		return "<->", nil
	default:
		return "", fmt.Errorf("%w: 不支持的 pgvector 距离 %s", rag.ErrInvalidRequest, metric)
	}
}

func pgVectorAuthorization(scope rag.RetrievalScope) (string, []any) {
	branches := make([]string, 0, 3)
	args := make([]any, 0, 8)
	if scope.IncludePlatform {
		branches = append(branches, "scope = ?")
		args = append(args, rag.ScopePlatform)
	}
	if scope.AccountID != nil {
		branches = append(branches, "(scope = ? AND owner_id = ? AND account_id = ?)")
		args = append(args, rag.ScopeAccount, scope.OwnerID, *scope.AccountID)
	}
	if scope.AccountID != nil && scope.ProductID != nil {
		branches = append(branches, "(scope = ? AND owner_id = ? AND account_id = ? AND ? = ANY(product_ids))")
		args = append(args, rag.ScopeProduct, scope.OwnerID, *scope.AccountID, *scope.ProductID)
	}
	if len(branches) == 0 {
		return "FALSE", args
	}
	return "(" + strings.Join(branches, " OR ") + ")", args
}

func pgVectorScore(metric rag.DistanceMetric, distance float64) float64 {
	switch metric {
	case rag.DistanceInnerProduct:
		return -distance
	case rag.DistanceCosine:
		return 1 - distance
	default:
		return 1 / (1 + distance)
	}
}

func float64ToFloat32(values []float64) []float32 {
	converted := make([]float32, len(values))
	for index, value := range values {
		converted[index] = float32(value)
	}
	return converted
}

func float32ToFloat64(values []float32) []float64 {
	converted := make([]float64, len(values))
	for index, value := range values {
		converted[index] = float64(value)
	}
	return converted
}

func uintsToInt64(values []uint) []int64 {
	converted := make([]int64, len(values))
	for index, value := range values {
		converted[index] = int64(value)
	}
	return converted
}

func int64sToUints(values []int64) []uint {
	converted := make([]uint, len(values))
	for index, value := range values {
		converted[index] = uint(value)
	}
	return converted
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func classifyVectorStoreError(operation string, err error) error {
	if err == nil || errors.Is(err, rag.ErrInvalidRequest) || errors.Is(err, rag.ErrIndexNotFound) || errors.Is(err, rag.ErrIndexConflict) {
		return err
	}
	return fmt.Errorf("%w: %s: %v", rag.ErrProviderUnavailable, operation, err)
}
