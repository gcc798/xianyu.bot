package infra

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/milvus-io/milvus/client/v3/column"
	"github.com/milvus-io/milvus/client/v3/entity"
	milvusindex "github.com/milvus-io/milvus/client/v3/index"
	"github.com/milvus-io/milvus/client/v3/milvusclient"
)

const (
	milvusProvider       = "milvus"
	milvusDialTimeout    = 10 * time.Second
	milvusHNSWM          = 16
	milvusHNSWEFBuild    = 200
	milvusMaxContentSize = 65535
)

var milvusMetadataKey = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// MilvusVectorStore 使用一个 Collection 承载一个不可变索引版本，并以 Strong consistency 提供发布校验语义。
type MilvusVectorStore struct {
	client *milvusclient.Client // client 是 SDK v3 的长连接客户端，由 Close 释放。
}

// OpenMilvusVectorStore 建立 Milvus SDK v3 连接；API Key 为空时用于可信内网的无认证实例。
func OpenMilvusVectorStore(ctx context.Context, address, apiKey string) (*MilvusVectorStore, error) {
	if strings.TrimSpace(address) == "" {
		return nil, fmt.Errorf("%w: Milvus 地址不能为空", rag.ErrInvalidRequest)
	}
	dialCtx, cancel := context.WithTimeout(ctx, milvusDialTimeout)
	defer cancel()
	client, err := milvusclient.New(dialCtx, &milvusclient.ClientConfig{
		Address: strings.TrimSpace(address), APIKey: strings.TrimSpace(apiKey),
	})
	if err != nil {
		return nil, classifyVectorStoreError("连接 Milvus", err)
	}
	return &MilvusVectorStore{client: client}, nil
}

// Close 关闭 Milvus 客户端连接和 SDK 后台任务。
func (s *MilvusVectorStore) Close(ctx context.Context) error {
	if s == nil || s.client == nil {
		return nil
	}
	return s.client.Close(ctx)
}

// EnsureIndex 创建带 HNSW 索引的 Collection 并等待加载完成；已有 Collection 必须与 IndexSpec 完全兼容。
func (s *MilvusVectorStore) EnsureIndex(ctx context.Context, index rag.IndexSpec) error {
	if err := validateMilvusIndex(index); err != nil {
		return err
	}
	if s == nil || s.client == nil {
		return errors.New("Milvus 未初始化")
	}
	collectionName := milvusCollectionName(index.ID)
	exists, err := s.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(collectionName))
	if err != nil {
		return classifyVectorStoreError("检查 Milvus Collection", err)
	}
	if exists {
		if err := s.compareMilvusCollection(ctx, collectionName, index); err != nil {
			return err
		}
		return s.loadMilvusCollection(ctx, collectionName)
	}

	description, err := json.Marshal(milvusIndexDescriptionFromSpec(index))
	if err != nil {
		return fmt.Errorf("编码 Milvus 索引配置: %w", err)
	}
	metric, err := milvusMetric(index.Distance)
	if err != nil {
		return err
	}
	collectionSchema := milvusSchema(string(description), index.Dimensions)
	vectorIndex := milvusclient.NewCreateIndexOption(
		collectionName, "embedding", milvusindex.NewHNSWIndex(metric, milvusHNSWM, milvusHNSWEFBuild),
	).WithIndexName("embedding_hnsw")
	option := milvusclient.NewCreateCollectionOption(collectionName, collectionSchema).
		WithConsistencyLevel(entity.ClStrong).
		WithIndexOptions(vectorIndex)
	if err := s.client.CreateCollection(ctx, option); err != nil {
		// 并发创建可能由另一实例先完成，重新读取配置后决定是否兼容。
		exists, existsErr := s.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(collectionName))
		if existsErr != nil || !exists {
			return classifyVectorStoreError("创建 Milvus Collection", err)
		}
		if err := s.compareMilvusCollection(ctx, collectionName, index); err != nil {
			return err
		}
	}
	return s.loadMilvusCollection(ctx, collectionName)
}

// Upsert 幂等写入一批 Chunk，并保留权限、来源和业务 Metadata 标量字段。
func (s *MilvusVectorStore) Upsert(ctx context.Context, index rag.IndexSpec, records []rag.VectorRecord) error {
	if err := validateMilvusIndex(index); err != nil {
		return err
	}
	if len(records) == 0 {
		return fmt.Errorf("%w: Milvus 写入记录不能为空", rag.ErrInvalidRequest)
	}
	if err := s.ensureMilvusCollection(ctx, index); err != nil {
		return err
	}
	batch, err := buildMilvusBatch(index, records)
	if err != nil {
		return err
	}
	option := milvusclient.NewColumnBasedInsertOption(milvusCollectionName(index.ID)).
		WithVarcharColumn("chunk_id", batch.chunkIDs).
		WithVarcharColumn("content", batch.contents).
		WithInt64Column("owner_id", batch.ownerIDs).
		WithInt64Column("knowledge_base_id", batch.knowledgeBaseIDs).
		WithInt64Column("document_id", batch.documentIDs).
		WithInt64Column("document_version_id", batch.documentVersionIDs).
		WithVarcharColumn("index_version_id", batch.indexVersionIDs).
		WithVarcharColumn("scope", batch.scopes).
		WithInt64Column("account_id", batch.accountIDs).
		WithVarcharColumn("parent_chunk_id", batch.parentChunkIDs).
		WithVarcharColumn("source_uri", batch.sourceURIs).
		WithInt64Column("position", batch.positions).
		WithFloatVectorColumn("embedding", index.Dimensions, batch.vectors).
		WithColumns(
			column.NewColumnJSONBytes("product_ids", batch.productIDs),
			column.NewColumnJSONBytes("attributes", batch.attributes),
		)
	if _, err := s.client.Upsert(ctx, option); err != nil {
		return classifyVectorStoreError("批量写入 Milvus", err)
	}
	return nil
}

// Search 在 Milvus Scalar Filter 中执行 owner、账号、商品和 Metadata 授权，再返回统一候选。
func (s *MilvusVectorStore) Search(ctx context.Context, query rag.DenseSearch) ([]rag.SearchHit, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	if err := validateMilvusIndex(query.Index); err != nil {
		return nil, err
	}
	if err := s.ensureMilvusCollection(ctx, query.Index); err != nil {
		return nil, err
	}
	filter, params, err := milvusAuthorization(query)
	if err != nil {
		return nil, err
	}
	option := milvusclient.NewSearchOption(
		milvusCollectionName(query.Index.ID), query.TopK,
		[]entity.Vector{entity.FloatVector(float64ToFloat32(query.Vector))},
	).WithANNSField("embedding").
		WithFilter(filter).
		WithOutputFields(
			"content", "owner_id", "knowledge_base_id", "document_id", "document_version_id",
			"index_version_id", "scope", "account_id", "product_ids", "parent_chunk_id",
			"source_uri", "position", "attributes",
		).
		WithConsistencyLevel(entity.ClStrong)
	for key, value := range params {
		option.WithTemplateParam(key, value)
	}
	results, err := s.client.Search(ctx, option)
	if err != nil {
		return nil, classifyVectorStoreError("检索 Milvus", err)
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("%w: Milvus 返回了 %d 组查询结果", rag.ErrProviderUnavailable, len(results))
	}
	if results[0].Err != nil {
		return nil, classifyVectorStoreError("解析 Milvus 检索结果", results[0].Err)
	}
	return milvusSearchHits(results[0], query.Index.Distance)
}

// Count 使用 Strong consistency 分页读取主键，返回逻辑存活的 Chunk 数量。
func (s *MilvusVectorStore) Count(ctx context.Context, index rag.IndexSpec) (int64, error) {
	if err := s.ensureMilvusCollection(ctx, index); err != nil {
		return 0, err
	}
	iterator, err := s.client.QueryIterator(ctx, milvusclient.NewQueryIteratorOption(milvusCollectionName(index.ID)).
		WithFilter(`chunk_id != ""`).
		WithOutputFields("chunk_id").
		WithConsistencyLevel(entity.ClStrong))
	if err != nil {
		return 0, classifyVectorStoreError("创建 Milvus Chunk 计数迭代器", err)
	}
	var count int64
	for {
		batch, err := iterator.Next(ctx)
		if errors.Is(err, io.EOF) {
			return count, nil
		}
		if err != nil {
			return 0, classifyVectorStoreError("读取 Milvus Chunk 数量", err)
		}
		count += int64(batch.ResultCount)
	}
}

// ForEachBatch 使用强一致查询迭代器读取完整索引，迁移时仅保留一个批次。
func (s *MilvusVectorStore) ForEachBatch(
	ctx context.Context,
	index rag.IndexSpec,
	batchSize int,
	yield func([]rag.VectorRecord) error,
) error {
	if batchSize <= 0 || yield == nil {
		return fmt.Errorf("%w: Milvus 迁移批量大小或回调无效", rag.ErrInvalidRequest)
	}
	if err := s.ensureMilvusCollection(ctx, index); err != nil {
		return err
	}
	iterator, err := s.client.QueryIterator(ctx, milvusclient.NewQueryIteratorOption(milvusCollectionName(index.ID)).
		WithFilter(`chunk_id != ""`).
		WithOutputFields(
			"content", "owner_id", "knowledge_base_id", "document_id", "document_version_id",
			"index_version_id", "scope", "account_id", "product_ids", "parent_chunk_id",
			"source_uri", "position", "attributes", "embedding",
		).
		WithBatchSize(batchSize).
		WithConsistencyLevel(entity.ClStrong))
	if err != nil {
		return classifyVectorStoreError("创建 Milvus 索引迁移迭代器", err)
	}
	for {
		batch, err := iterator.Next(ctx)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return classifyVectorStoreError("读取 Milvus 索引迁移批次", err)
		}
		records, err := milvusVectorRecords(batch)
		if err != nil {
			return err
		}
		if err := yield(records); err != nil {
			return err
		}
	}
}

func milvusVectorRecords(result milvusclient.ResultSet) ([]rag.VectorRecord, error) {
	vectorColumn, ok := result.GetColumn("embedding").(*column.ColumnFloatVector)
	if !ok {
		return nil, fmt.Errorf("%w: Milvus 迁移结果缺少 FloatVector embedding", rag.ErrProviderUnavailable)
	}
	productColumn, attributesColumn := result.GetColumn("product_ids"), result.GetColumn("attributes")
	if productColumn == nil || attributesColumn == nil {
		return nil, fmt.Errorf("%w: Milvus 迁移结果缺少 JSON Metadata", rag.ErrProviderUnavailable)
	}
	records := make([]rag.VectorRecord, 0, result.ResultCount)
	for row := range result.ResultCount {
		chunkID, err := milvusString(result, "chunk_id", row)
		if err != nil {
			return nil, err
		}
		content, err := milvusString(result, "content", row)
		if err != nil {
			return nil, err
		}
		ownerID, err := milvusInt64(result, "owner_id", row)
		if err != nil {
			return nil, err
		}
		knowledgeBaseID, err := milvusInt64(result, "knowledge_base_id", row)
		if err != nil {
			return nil, err
		}
		documentID, err := milvusInt64(result, "document_id", row)
		if err != nil {
			return nil, err
		}
		documentVersionID, err := milvusInt64(result, "document_version_id", row)
		if err != nil {
			return nil, err
		}
		indexVersionID, err := milvusString(result, "index_version_id", row)
		if err != nil {
			return nil, err
		}
		scope, err := milvusString(result, "scope", row)
		if err != nil {
			return nil, err
		}
		accountID, err := milvusInt64(result, "account_id", row)
		if err != nil {
			return nil, err
		}
		parentChunkID, err := milvusString(result, "parent_chunk_id", row)
		if err != nil {
			return nil, err
		}
		sourceURI, err := milvusString(result, "source_uri", row)
		if err != nil {
			return nil, err
		}
		position, err := milvusInt64(result, "position", row)
		if err != nil {
			return nil, err
		}
		productJSON, err := milvusColumnJSON(productColumn, row)
		if err != nil {
			return nil, err
		}
		var productIDs []uint
		if err := json.Unmarshal(productJSON, &productIDs); err != nil {
			return nil, classifyVectorStoreError("解析 Milvus 迁移商品范围", err)
		}
		attributeJSON, err := milvusColumnJSON(attributesColumn, row)
		if err != nil {
			return nil, err
		}
		attributes := map[string]any{}
		if err := json.Unmarshal(attributeJSON, &attributes); err != nil {
			return nil, classifyVectorStoreError("解析 Milvus 迁移 Metadata", err)
		}
		vectorValue, err := vectorColumn.Get(row)
		if err != nil {
			return nil, classifyVectorStoreError("读取 Milvus 迁移向量", err)
		}
		vector, ok := vectorValue.(entity.FloatVector)
		if !ok {
			return nil, fmt.Errorf("%w: Milvus 迁移向量类型无效", rag.ErrProviderUnavailable)
		}
		var account *uint
		if accountID > 0 {
			value := uint(accountID)
			account = &value
		}
		records = append(records, rag.VectorRecord{
			Document: &schema.Document{ID: chunkID, Content: content, MetaData: attributes},
			Metadata: rag.ChunkMetadata{
				OwnerID: uint(ownerID), KnowledgeBaseID: uint(knowledgeBaseID), DocumentID: uint(documentID),
				DocumentVersionID: uint(documentVersionID), IndexVersionID: indexVersionID,
				Scope: rag.ScopeType(scope), AccountID: account, ProductIDs: productIDs,
				ParentChunkID: parentChunkID, SourceURI: sourceURI, Position: int(position),
			},
			Vector: float32ToFloat64(vector),
		})
	}
	return records, nil
}

func milvusColumnJSON(value column.Column, row int) ([]byte, error) {
	data, err := value.Get(row)
	if err != nil {
		return nil, classifyVectorStoreError("读取 Milvus JSON 字段", err)
	}
	switch value := data.(type) {
	case []byte:
		return value, nil
	case string:
		return []byte(value), nil
	default:
		encoded, err := json.Marshal(data)
		if err != nil {
			return nil, classifyVectorStoreError("编码 Milvus JSON 字段", err)
		}
		return encoded, nil
	}
}

// DeleteIndex 删除一个不可变索引版本对应的 Collection。
func (s *MilvusVectorStore) DeleteIndex(ctx context.Context, index rag.IndexSpec) error {
	if err := validateMilvusIndex(index); err != nil {
		return err
	}
	collectionName := milvusCollectionName(index.ID)
	exists, err := s.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(collectionName))
	if err != nil {
		return classifyVectorStoreError("检查待删除 Milvus Collection", err)
	}
	if !exists {
		return fmt.Errorf("%w: %s", rag.ErrIndexNotFound, index.ID)
	}
	if err := s.compareMilvusCollection(ctx, collectionName, index); err != nil {
		return err
	}
	if err := s.client.DropCollection(ctx, milvusclient.NewDropCollectionOption(collectionName)); err != nil {
		return classifyVectorStoreError("删除 Milvus Collection", err)
	}
	return nil
}

// Health 验证 Milvus 控制面可响应请求。
func (s *MilvusVectorStore) Health(ctx context.Context) error {
	if s == nil || s.client == nil {
		return errors.New("Milvus 未初始化")
	}
	_, err := s.client.HasCollection(ctx, milvusclient.NewHasCollectionOption("rag_vector_store_health"))
	return classifyVectorStoreError("检查 Milvus 健康", err)
}

type milvusIndexDescription struct {
	ID             string             `json:"id"`
	Provider       string             `json:"provider"`
	EmbeddingModel string             `json:"embeddingModel"`
	Dimensions     int                `json:"dimensions"`
	Distance       rag.DistanceMetric `json:"distance"`
}

type milvusBatch struct {
	chunkIDs           []string
	contents           []string
	ownerIDs           []int64
	knowledgeBaseIDs   []int64
	documentIDs        []int64
	documentVersionIDs []int64
	indexVersionIDs    []string
	scopes             []string
	accountIDs         []int64
	productIDs         [][]byte
	parentChunkIDs     []string
	sourceURIs         []string
	positions          []int64
	attributes         [][]byte
	vectors            [][]float32
}

func buildMilvusBatch(index rag.IndexSpec, records []rag.VectorRecord) (milvusBatch, error) {
	batch := milvusBatch{
		chunkIDs: make([]string, 0, len(records)), contents: make([]string, 0, len(records)),
		ownerIDs: make([]int64, 0, len(records)), knowledgeBaseIDs: make([]int64, 0, len(records)),
		documentIDs: make([]int64, 0, len(records)), documentVersionIDs: make([]int64, 0, len(records)),
		indexVersionIDs: make([]string, 0, len(records)), scopes: make([]string, 0, len(records)),
		accountIDs: make([]int64, 0, len(records)), productIDs: make([][]byte, 0, len(records)),
		parentChunkIDs: make([]string, 0, len(records)), sourceURIs: make([]string, 0, len(records)),
		positions: make([]int64, 0, len(records)), attributes: make([][]byte, 0, len(records)),
		vectors: make([][]float32, 0, len(records)),
	}
	for _, record := range records {
		if err := record.Validate(index); err != nil {
			return milvusBatch{}, err
		}
		if len(record.Document.Content) > milvusMaxContentSize {
			return milvusBatch{}, fmt.Errorf("%w: Chunk %s 超过 Milvus 文本长度上限", rag.ErrInvalidRequest, record.Document.ID)
		}
		productIDs, err := json.Marshal(record.Metadata.ProductIDs)
		if err != nil {
			return milvusBatch{}, fmt.Errorf("编码 Milvus 商品范围: %w", err)
		}
		attributes, err := json.Marshal(record.Document.MetaData)
		if err != nil {
			return milvusBatch{}, fmt.Errorf("编码 Milvus Chunk Metadata: %w", err)
		}
		accountID := int64(0)
		if record.Metadata.AccountID != nil {
			accountID = int64(*record.Metadata.AccountID)
		}
		batch.chunkIDs = append(batch.chunkIDs, record.Document.ID)
		batch.contents = append(batch.contents, record.Document.Content)
		batch.ownerIDs = append(batch.ownerIDs, int64(record.Metadata.OwnerID))
		batch.knowledgeBaseIDs = append(batch.knowledgeBaseIDs, int64(record.Metadata.KnowledgeBaseID))
		batch.documentIDs = append(batch.documentIDs, int64(record.Metadata.DocumentID))
		batch.documentVersionIDs = append(batch.documentVersionIDs, int64(record.Metadata.DocumentVersionID))
		batch.indexVersionIDs = append(batch.indexVersionIDs, record.Metadata.IndexVersionID)
		batch.scopes = append(batch.scopes, string(record.Metadata.Scope))
		batch.accountIDs = append(batch.accountIDs, accountID)
		batch.productIDs = append(batch.productIDs, productIDs)
		batch.parentChunkIDs = append(batch.parentChunkIDs, record.Metadata.ParentChunkID)
		batch.sourceURIs = append(batch.sourceURIs, record.Metadata.SourceURI)
		batch.positions = append(batch.positions, int64(record.Metadata.Position))
		batch.attributes = append(batch.attributes, attributes)
		batch.vectors = append(batch.vectors, float64ToFloat32(record.Vector))
	}
	return batch, nil
}

func milvusSchema(description string, dimensions int) *entity.Schema {
	return entity.NewSchema().WithDescription(description).
		WithField(entity.NewField().WithName("chunk_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(255).WithIsPrimaryKey(true)).
		WithField(entity.NewField().WithName("content").WithDataType(entity.FieldTypeVarChar).WithMaxLength(milvusMaxContentSize)).
		WithField(entity.NewField().WithName("owner_id").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("knowledge_base_id").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("document_id").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("document_version_id").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("index_version_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(128)).
		WithField(entity.NewField().WithName("scope").WithDataType(entity.FieldTypeVarChar).WithMaxLength(32)).
		WithField(entity.NewField().WithName("account_id").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("product_ids").WithDataType(entity.FieldTypeJSON)).
		WithField(entity.NewField().WithName("parent_chunk_id").WithDataType(entity.FieldTypeVarChar).WithMaxLength(255)).
		WithField(entity.NewField().WithName("source_uri").WithDataType(entity.FieldTypeVarChar).WithMaxLength(4096)).
		WithField(entity.NewField().WithName("position").WithDataType(entity.FieldTypeInt64)).
		WithField(entity.NewField().WithName("attributes").WithDataType(entity.FieldTypeJSON)).
		WithField(entity.NewField().WithName("embedding").WithDataType(entity.FieldTypeFloatVector).WithDim(int64(dimensions)))
}

func (s *MilvusVectorStore) ensureMilvusCollection(ctx context.Context, index rag.IndexSpec) error {
	if err := validateMilvusIndex(index); err != nil {
		return err
	}
	collectionName := milvusCollectionName(index.ID)
	exists, err := s.client.HasCollection(ctx, milvusclient.NewHasCollectionOption(collectionName))
	if err != nil {
		return classifyVectorStoreError("检查 Milvus Collection", err)
	}
	if !exists {
		return fmt.Errorf("%w: %s", rag.ErrIndexNotFound, index.ID)
	}
	return s.compareMilvusCollection(ctx, collectionName, index)
}

func (s *MilvusVectorStore) compareMilvusCollection(ctx context.Context, collectionName string, index rag.IndexSpec) error {
	collection, err := s.client.DescribeCollection(ctx, milvusclient.NewDescribeCollectionOption(collectionName))
	if err != nil {
		return classifyVectorStoreError("读取 Milvus Collection", err)
	}
	var description milvusIndexDescription
	if collection.Schema == nil || json.Unmarshal([]byte(collection.Schema.Description), &description) != nil ||
		description != milvusIndexDescriptionFromSpec(index) {
		return fmt.Errorf("%w: 索引 %s 的 Milvus Collection 配置不兼容", rag.ErrIndexConflict, index.ID)
	}
	return nil
}

func (s *MilvusVectorStore) loadMilvusCollection(ctx context.Context, collectionName string) error {
	task, err := s.client.LoadCollection(ctx, milvusclient.NewLoadCollectionOption(collectionName))
	if err != nil {
		return classifyVectorStoreError("加载 Milvus Collection", err)
	}
	return classifyVectorStoreError("等待 Milvus Collection 加载", task.Await(ctx))
}

func milvusAuthorization(query rag.DenseSearch) (string, map[string]any, error) {
	branches := make([]string, 0, 3)
	params := map[string]any{}
	if query.Scope.IncludePlatform {
		branches = append(branches, `scope == "platform"`)
	}
	if query.Scope.AccountID != nil {
		branches = append(branches, `(scope == "account" and owner_id == {owner_id} and account_id == {account_id})`)
		params["owner_id"] = int64(query.Scope.OwnerID)
		params["account_id"] = int64(*query.Scope.AccountID)
	}
	if query.Scope.AccountID != nil && query.Scope.ProductID != nil {
		branches = append(branches, `(scope == "product" and owner_id == {owner_id} and account_id == {account_id} and json_contains(product_ids, {product_id}))`)
		params["product_id"] = int64(*query.Scope.ProductID)
	}
	filter := "false"
	if len(branches) > 0 {
		filter = "(" + strings.Join(branches, " or ") + ")"
	}
	for index, metadata := range query.Filters {
		key := strings.TrimSpace(metadata.Key)
		if !milvusMetadataKey.MatchString(key) {
			return "", nil, fmt.Errorf("%w: Milvus Metadata Filter 键无效: %s", rag.ErrInvalidRequest, key)
		}
		param := fmt.Sprintf("metadata_%d", index)
		filter += fmt.Sprintf(` and attributes["%s"] in {%s}`, key, param)
		params[param] = metadata.Values
	}
	return filter, params, nil
}

func milvusSearchHits(result milvusclient.ResultSet, metric rag.DistanceMetric) ([]rag.SearchHit, error) {
	hits := make([]rag.SearchHit, 0, result.Len())
	productColumn, ok := result.GetColumn("product_ids").(*column.ColumnJSONBytes)
	if !ok {
		return nil, fmt.Errorf("%w: Milvus 结果缺少 product_ids", rag.ErrProviderUnavailable)
	}
	attributeColumn, ok := result.GetColumn("attributes").(*column.ColumnJSONBytes)
	if !ok {
		return nil, fmt.Errorf("%w: Milvus 结果缺少 attributes", rag.ErrProviderUnavailable)
	}
	for index := range result.Len() {
		chunkID, err := result.IDs.GetAsString(index)
		if err != nil {
			return nil, classifyVectorStoreError("读取 Milvus Chunk ID", err)
		}
		content, err := milvusString(result, "content", index)
		if err != nil {
			return nil, err
		}
		ownerID, err := milvusInt64(result, "owner_id", index)
		if err != nil {
			return nil, err
		}
		knowledgeBaseID, err := milvusInt64(result, "knowledge_base_id", index)
		if err != nil {
			return nil, err
		}
		documentID, err := milvusInt64(result, "document_id", index)
		if err != nil {
			return nil, err
		}
		documentVersionID, err := milvusInt64(result, "document_version_id", index)
		if err != nil {
			return nil, err
		}
		indexVersionID, err := milvusString(result, "index_version_id", index)
		if err != nil {
			return nil, err
		}
		scope, err := milvusString(result, "scope", index)
		if err != nil {
			return nil, err
		}
		accountValue, err := milvusInt64(result, "account_id", index)
		if err != nil {
			return nil, err
		}
		parentChunkID, err := milvusString(result, "parent_chunk_id", index)
		if err != nil {
			return nil, err
		}
		sourceURI, err := milvusString(result, "source_uri", index)
		if err != nil {
			return nil, err
		}
		position, err := milvusInt64(result, "position", index)
		if err != nil {
			return nil, err
		}
		productJSON, err := productColumn.Value(index)
		if err != nil {
			return nil, classifyVectorStoreError("读取 Milvus 商品范围", err)
		}
		var productIDs []uint
		if err := json.Unmarshal(productJSON, &productIDs); err != nil {
			return nil, classifyVectorStoreError("解析 Milvus 商品范围", err)
		}
		attributeJSON, err := attributeColumn.Value(index)
		if err != nil {
			return nil, classifyVectorStoreError("读取 Milvus Chunk Metadata", err)
		}
		attributes := map[string]any{}
		if err := json.Unmarshal(attributeJSON, &attributes); err != nil {
			return nil, classifyVectorStoreError("解析 Milvus Chunk Metadata", err)
		}
		var accountID *uint
		if accountValue > 0 {
			value := uint(accountValue)
			accountID = &value
		}
		hits = append(hits, rag.SearchHit{
			Document: &schema.Document{ID: chunkID, Content: content, MetaData: attributes},
			Metadata: rag.ChunkMetadata{
				OwnerID: uint(ownerID), KnowledgeBaseID: uint(knowledgeBaseID), DocumentID: uint(documentID),
				DocumentVersionID: uint(documentVersionID), IndexVersionID: indexVersionID,
				Scope: rag.ScopeType(scope), AccountID: accountID, ProductIDs: productIDs,
				ParentChunkID: parentChunkID, SourceURI: sourceURI, Position: int(position),
			},
			Score: milvusScore(metric, float64(result.Scores[index])),
		})
	}
	return hits, nil
}

func milvusString(result milvusclient.ResultSet, field string, index int) (string, error) {
	value, err := result.GetColumn(field).GetAsString(index)
	if err != nil {
		return "", classifyVectorStoreError("读取 Milvus 字段 "+field, err)
	}
	return value, nil
}

func milvusInt64(result milvusclient.ResultSet, field string, index int) (int64, error) {
	value, err := result.GetColumn(field).GetAsInt64(index)
	if err != nil {
		return 0, classifyVectorStoreError("读取 Milvus 字段 "+field, err)
	}
	return value, nil
}

func validateMilvusIndex(index rag.IndexSpec) error {
	if err := index.Validate(); err != nil {
		return err
	}
	if !strings.EqualFold(index.Provider, milvusProvider) {
		return fmt.Errorf("%w: Milvus 不能处理 Provider %s", rag.ErrInvalidRequest, index.Provider)
	}
	return nil
}

func milvusIndexDescriptionFromSpec(index rag.IndexSpec) milvusIndexDescription {
	return milvusIndexDescription{
		ID: index.ID, Provider: milvusProvider, EmbeddingModel: index.EmbeddingModel,
		Dimensions: index.Dimensions, Distance: index.Distance,
	}
}

func milvusCollectionName(indexID string) string {
	digest := sha256.Sum256([]byte(indexID))
	return "rag_vec_" + hex.EncodeToString(digest[:8])
}

func milvusMetric(metric rag.DistanceMetric) (entity.MetricType, error) {
	switch metric {
	case rag.DistanceCosine:
		return entity.COSINE, nil
	case rag.DistanceInnerProduct:
		return entity.IP, nil
	case rag.DistanceL2:
		return entity.L2, nil
	default:
		return "", fmt.Errorf("%w: 不支持的 Milvus 距离 %s", rag.ErrInvalidRequest, metric)
	}
}

func milvusScore(metric rag.DistanceMetric, score float64) float64 {
	if metric == rag.DistanceL2 {
		return 1 / (1 + score)
	}
	return score
}
