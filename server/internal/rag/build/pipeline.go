// Package build 将不可变文档快照构建为可发布的 RAG 索引版本。
package build

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	ragChunkRunes     = 700
	ragChunkOverlap   = 100
	ragParentChildren = 4
)

// ragPipelineSource 是索引清单关联的不可变文档版本快照。
type ragPipelineSource struct {
	VersionID   uint   `gorm:"column:version_id"`
	DocumentID  uint   `gorm:"column:document_id"`
	SourceType  string `gorm:"column:source_type"`
	Title       string `gorm:"column:title"`
	SourceURI   string `gorm:"column:source_uri"`
	ContentType string `gorm:"column:content_type"`
	Content     string `gorm:"column:inline_content"`
	ObjectKey   string `gorm:"column:object_key"`
}

// ragBuildChunks 保存同一来源转换出的向量记录和关键词记录。
type ragBuildChunks struct {
	vectorRecords   []rag.VectorRecord // 不包含父 Chunk 的向量记录。
	keywordRows     []map[string]any   // 包含父子 Chunk 的关键词索引记录。
	childChunkCount int                // 用于发布前核对向量索引中的子 Chunk 数量。
}

// RAGBuildPipeline 将不可变文档快照解析为 Chunk、向量和关键词记录，并原子发布完整索引。
type RAGBuildPipeline struct {
	db           *gorm.DB
	vectorStore  rag.VectorStore
	tasks        *ragstore.RAGTaskStore
	embedder     embedding.Embedder
	settings     config.Embedding
	objectStore  *minio.Client
	objectBucket string
	tikaURL      string
	httpClient   *http.Client
}

// NewBuildPipeline 校验并注入固定的 Embedding 配置及索引构建依赖。
func NewBuildPipeline(db *gorm.DB, vectorStore rag.VectorStore, taskStore *ragstore.RAGTaskStore, settings config.Embedding, embedder embedding.Embedder, objectStore *minio.Client, objectBucket, tikaURL string) (*RAGBuildPipeline, error) {
	if db == nil || vectorStore == nil || taskStore == nil || embedder == nil ||
		strings.TrimSpace(settings.Model) == "" || settings.Dimensions <= 0 || settings.BatchSize <= 0 || settings.TimeoutSeconds <= 0 {
		return nil, errors.New("RAG Pipeline 缺少数据库、向量库、Embedding 或有效模型配置")
	}
	return &RAGBuildPipeline{
		db: db, vectorStore: vectorStore, tasks: taskStore, embedder: embedder, settings: settings,
		objectStore: objectStore, objectBucket: strings.TrimSpace(objectBucket),
		tikaURL:    strings.TrimRight(strings.TrimSpace(tikaURL), "/"),
		httpClient: &http.Client{Timeout: 3 * time.Minute},
	}, nil
}

// ExecuteBuildTask 执行固定索引快照；仅完整写入并校验后切换在线版本。
func (p *RAGBuildPipeline) ExecuteBuildTask(ctx context.Context, task rag.BuildTask) error {
	// 1：读取固定索引快照及其来源，拒绝租约丢失或 Worker 模型配置不匹配。
	index, kb, sources, err := p.loadBuildSnapshot(ctx, task)
	if err != nil {
		return err
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "parsing", 10); err != nil {
		return err
	}
	// 2：使用不可变来源内容构造父子 Chunk，并为两种索引生成对应记录。
	productIDs, err := p.buildProductIDs(ctx, kb, index.OwnerID)
	if err != nil {
		return err
	}
	chunks := ragBuildChunks{}
	for _, source := range sources {
		content, err := p.sourceContent(ctx, source)
		if err != nil {
			return err
		}
		sourceChunks, err := p.buildSourceChunks(index, kb, source, content, productIDs)
		if err != nil {
			return err
		}
		chunks.vectorRecords = append(chunks.vectorRecords, sourceChunks.vectorRecords...)
		chunks.keywordRows = append(chunks.keywordRows, sourceChunks.keywordRows...)
		chunks.childChunkCount += sourceChunks.childChunkCount
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "embedding", 35); err != nil {
		return err
	}
	indexSpec := buildIndexSpec(index)
	// 3：逐批生成并校验向量后写入 staging 索引，失败时不会切换在线版本。
	if err := p.upsertChunkVectors(ctx, indexSpec, chunks.vectorRecords); err != nil {
		return err
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "keyword_index", 80); err != nil {
		return err
	}
	// 4：事务内保存关键词记录并核对向量数量，确保两路索引都完整。
	if err := p.persistKeywordChunks(ctx, indexSpec, chunks); err != nil {
		return err
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "publishing", 95); err != nil {
		return err
	}
	// 5：所有索引记录通过校验后，才原子发布该版本。
	return p.publishIndex(ctx, index, sources, int64(len(chunks.vectorRecords)))
}

// loadBuildSnapshot 读取租约对应的 staging 索引及固定来源；索引不再处于 staging 时视为租约丢失。
func (p *RAGBuildPipeline) loadBuildSnapshot(ctx context.Context, task rag.BuildTask) (model.RAGIndexVersion, model.RAGKnowledgeBase, []ragPipelineSource, error) {
	var index model.RAGIndexVersion
	if err := p.db.WithContext(ctx).Where("id = ? AND state = ?", task.IndexVersionID, rag.IndexStaging).First(&index).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.RAGIndexVersion{}, model.RAGKnowledgeBase{}, nil, rag.ErrTaskLeaseLost
		}
		return model.RAGIndexVersion{}, model.RAGKnowledgeBase{}, nil, fmt.Errorf("加载 staging 索引版本: %w", err)
	}
	if index.EmbeddingModel != p.settings.Model || index.Dimensions != p.settings.Dimensions {
		return model.RAGIndexVersion{}, model.RAGKnowledgeBase{}, nil, fmt.Errorf("%w: Worker Embedding 配置与索引快照不一致", rag.ErrInvalidRequest)
	}
	var kb model.RAGKnowledgeBase
	if err := p.db.WithContext(ctx).Where("id = ? AND owner_id = ? AND status = 'active'", index.KnowledgeBaseID, index.OwnerID).First(&kb).Error; err != nil {
		return model.RAGIndexVersion{}, model.RAGKnowledgeBase{}, nil, fmt.Errorf("加载构建知识库: %w", err)
	}
	var sources []ragPipelineSource
	if err := p.db.WithContext(ctx).Table("rag_index_documents AS snapshot").
		Select("version.id AS version_id, document.id AS document_id, document.source_type, document.title, document.source_uri, version.content_type, version.inline_content, version.object_key").
		Joins("JOIN rag_document_versions AS version ON version.id = snapshot.document_version_id").
		Joins("JOIN rag_documents AS document ON document.id = version.document_id").
		Where("snapshot.index_version_id = ? AND document.knowledge_base_id = ? AND document.owner_id = ? AND document.status = 'active'", index.ID, kb.ID, index.OwnerID).
		Order("document.id, version.id").Scan(&sources).Error; err != nil {
		return model.RAGIndexVersion{}, model.RAGKnowledgeBase{}, nil, fmt.Errorf("读取索引文档快照: %w", err)
	}
	return index, kb, sources, nil
}

// buildProductIDs 读取商品知识库绑定；商品范围为空时拒绝构建，其他范围不添加商品过滤条件。
func (p *RAGBuildPipeline) buildProductIDs(ctx context.Context, kb model.RAGKnowledgeBase, ownerID uint) ([]uint, error) {
	if kb.Scope != string(rag.ScopeProduct) {
		return nil, nil
	}
	var productIDs []uint
	if err := p.db.WithContext(ctx).Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ?", kb.ID, ownerID).Order("product_id").Pluck("product_id", &productIDs).Error; err != nil {
		return nil, fmt.Errorf("读取知识库商品绑定: %w", err)
	}
	if len(productIDs) == 0 {
		return nil, fmt.Errorf("%w: 商品知识库没有绑定商品", rag.ErrInvalidRequest)
	}
	return productIDs, nil
}

// buildSourceChunks 将单个不可变来源转换为带授权元数据的父子 Chunk 及关键词行。
func (p *RAGBuildPipeline) buildSourceChunks(index model.RAGIndexVersion, kb model.RAGKnowledgeBase, source ragPipelineSource, content string, productIDs []uint) (ragBuildChunks, error) {
	chunks := ragBuildChunks{}
	sourceChunks := splitRAGText(content)
	productIDsJSON, err := json.Marshal(productIDs)
	if err != nil {
		return ragBuildChunks{}, fmt.Errorf("编码 Chunk 商品绑定: %w", err)
	}
	scope := rag.ScopeType(kb.Scope)
	for parentStart := 0; parentStart < len(sourceChunks); parentStart += ragParentChildren {
		parentEnd := min(parentStart+ragParentChildren, len(sourceChunks))
		parentID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("%s:%d:parent:%d", index.ID, source.VersionID, parentStart))).String()
		parentAttributes, err := json.Marshal(map[string]string{"title": source.Title, "sourceType": source.SourceType, "kind": "parent"})
		if err != nil {
			return ragBuildChunks{}, fmt.Errorf("编码父级 Chunk Metadata: %w", err)
		}
		chunks.keywordRows = append(chunks.keywordRows, map[string]any{
			"id": parentID, "knowledge_base_id": kb.ID, "document_id": source.DocumentID,
			"document_version_id": source.VersionID, "index_version_id": index.ID,
			"owner_id": index.OwnerID, "scope": scope, "account_id": kb.AccountID,
			"product_ids": string(productIDsJSON), "parent_chunk_id": "", "source_uri": source.SourceURI,
			"position": parentStart, "content": strings.Join(sourceChunks[parentStart:parentEnd], "\n"), "attributes": string(parentAttributes),
		})
		for position := parentStart; position < parentEnd; position++ {
			chunkContent := sourceChunks[position]
			chunkID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("%s:%d:%d", index.ID, source.VersionID, position))).String()
			metadata := rag.ChunkMetadata{
				OwnerID: index.OwnerID, KnowledgeBaseID: kb.ID, DocumentID: source.DocumentID,
				DocumentVersionID: source.VersionID, IndexVersionID: index.ID, Scope: scope,
				AccountID: kb.AccountID, ProductIDs: productIDs, ParentChunkID: parentID,
				SourceURI: source.SourceURI, Position: position,
			}
			if err := metadata.Validate(); err != nil {
				return ragBuildChunks{}, err
			}
			chunks.vectorRecords = append(chunks.vectorRecords, rag.VectorRecord{
				Document: &schema.Document{ID: chunkID, Content: chunkContent, MetaData: map[string]any{"title": source.Title, "sourceType": source.SourceType}},
				Metadata: metadata,
			})
			attributesJSON, err := json.Marshal(map[string]string{"title": source.Title, "sourceType": source.SourceType, "kind": "child"})
			if err != nil {
				return ragBuildChunks{}, fmt.Errorf("编码子级 Chunk Metadata: %w", err)
			}
			chunks.keywordRows = append(chunks.keywordRows, map[string]any{
				"id": chunkID, "knowledge_base_id": kb.ID, "document_id": source.DocumentID,
				"document_version_id": source.VersionID, "index_version_id": index.ID,
				"owner_id": index.OwnerID, "scope": scope, "account_id": kb.AccountID,
				"product_ids": string(productIDsJSON), "parent_chunk_id": parentID, "source_uri": source.SourceURI,
				"position": position, "content": chunkContent, "attributes": string(attributesJSON),
			})
			chunks.childChunkCount++
		}
	}
	return chunks, nil
}

func buildIndexSpec(index model.RAGIndexVersion) rag.IndexSpec {
	return rag.IndexSpec{ID: index.ID, Provider: index.Provider, EmbeddingModel: index.EmbeddingModel,
		Dimensions: index.Dimensions, Distance: rag.DistanceMetric(index.Distance)}
}

// upsertChunkVectors 分批生成并验证 Embedding；任一批失败时保留 staging 状态，不发布索引。
func (p *RAGBuildPipeline) upsertChunkVectors(ctx context.Context, indexSpec rag.IndexSpec, chunks []rag.VectorRecord) error {
	if err := p.vectorStore.EnsureIndex(ctx, indexSpec); err != nil {
		return fmt.Errorf("准备向量索引: %w", err)
	}
	for start := 0; start < len(chunks); start += p.settings.BatchSize {
		end := min(start+p.settings.BatchSize, len(chunks))
		texts := make([]string, 0, end-start)
		for _, chunk := range chunks[start:end] {
			texts = append(texts, chunk.Document.Content)
		}
		vectors, err := p.embedder.EmbedStrings(ctx, texts)
		if err != nil {
			return fmt.Errorf("%w: Embedding 批次失败: %v", rag.ErrProviderUnavailable, err)
		}
		if len(vectors) != len(texts) {
			return fmt.Errorf("%w: Embedding 返回向量数量不匹配", rag.ErrProviderUnavailable)
		}
		for offset, vector := range vectors {
			chunks[start+offset].Vector = vector
			if err := chunks[start+offset].Validate(indexSpec); err != nil {
				return err
			}
		}
		if err := p.vectorStore.Upsert(ctx, indexSpec, chunks[start:end]); err != nil {
			return err
		}
	}
	return nil
}

// persistKeywordChunks 在单一事务内写入关键词记录，并核对向量数与子 Chunk 数量一致。
func (p *RAGBuildPipeline) persistKeywordChunks(ctx context.Context, indexSpec rag.IndexSpec, chunks ragBuildChunks) error {
	return p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(chunks.keywordRows); start += p.settings.BatchSize {
			end := min(start+p.settings.BatchSize, len(chunks.keywordRows))
			if err := tx.Table("rag_chunks").Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{
					"knowledge_base_id", "document_id", "document_version_id", "index_version_id", "owner_id", "scope",
					"account_id", "product_ids", "parent_chunk_id", "source_uri", "position", "content", "attributes",
				}),
			}).Create(chunks.keywordRows[start:end]).Error; err != nil {
				return fmt.Errorf("保存关键词 Chunk: %w", err)
			}
		}
		count, err := p.vectorStore.Count(ctx, indexSpec)
		if err != nil {
			return err
		}
		if count != int64(len(chunks.vectorRecords)) || len(chunks.vectorRecords) != chunks.childChunkCount {
			return fmt.Errorf("索引记录数校验失败: vector=%d child_chunks=%d", count, chunks.childChunkCount)
		}
		return nil
	})
}

// sourceContent 读取文本快照或从 RustFS 取回原文件，并将 Office/PDF 交由 Tika 提取文本。
func (p *RAGBuildPipeline) sourceContent(ctx context.Context, source ragPipelineSource) (string, error) {
	if source.SourceType != "file" {
		if !strings.HasPrefix(source.ContentType, "text/") && source.ContentType != "application/json" {
			return "", fmt.Errorf("%w: 当前 Pipeline 不支持内容类型 %s", rag.ErrInvalidRequest, source.ContentType)
		}
		return source.Content, nil
	}
	if p.objectStore == nil || p.objectBucket == "" || source.ObjectKey == "" {
		return "", errors.New("文件来源的 RustFS 配置或对象引用缺失")
	}
	object, err := p.objectStore.GetObject(ctx, p.objectBucket, source.ObjectKey, minio.GetObjectOptions{})
	if err != nil {
		return "", fmt.Errorf("读取 RustFS 原始文档: %w", err)
	}
	defer object.Close()
	const maxDocumentBytes = 25 << 20
	raw, err := io.ReadAll(io.LimitReader(object, maxDocumentBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取 RustFS 原始文档内容: %w", err)
	}
	if len(raw) > maxDocumentBytes {
		return "", fmt.Errorf("%w: 文档超过 25 MiB 解析限制", rag.ErrInvalidRequest)
	}
	if p.tikaURL == "" {
		return "", errors.New("PDF/Office 解析器未配置 RAG_TIKA_URL")
	}
	return p.parseWithTika(ctx, raw, source.ContentType, source.Title)
}

func (p *RAGBuildPipeline) parseWithTika(ctx context.Context, raw []byte, contentType, filename string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, p.tikaURL+"/tika", bytes.NewReader(raw))
	if err != nil {
		return "", fmt.Errorf("构造 Tika 请求: %w", err)
	}
	request.Header.Set("Accept", "text/plain; charset=utf-8")
	request.Header.Set("Content-Type", contentType)
	request.Header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	response, err := p.httpClient.Do(request)
	if err != nil {
		return "", fmt.Errorf("调用 Tika 文档解析: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("Tika 文档解析失败: HTTP %d", response.StatusCode)
	}
	const maxExtractedBytes = 50 << 20
	extracted, err := io.ReadAll(io.LimitReader(response.Body, maxExtractedBytes+1))
	if err != nil {
		return "", fmt.Errorf("读取 Tika 解析结果: %w", err)
	}
	if len(extracted) > maxExtractedBytes {
		return "", fmt.Errorf("Tika 解析结果超过 50 MiB 限制")
	}
	if strings.TrimSpace(string(extracted)) == "" {
		return "", errors.New("Tika 未从文件中提取到文本")
	}
	return string(extracted), nil
}

func ragDocumentDigest(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

func (p *RAGBuildPipeline) publishIndex(ctx context.Context, index model.RAGIndexVersion, sources []ragPipelineSource, chunkCount int64) error {
	return p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND owner_id = ?", index.KnowledgeBaseID, index.OwnerID).First(&kb).Error; err != nil {
			return fmt.Errorf("锁定知识库发布指针: %w", err)
		}
		var latest model.RAGIndexVersion
		if kb.PublishedIndexVersionID != "" {
			if err := tx.Where("id = ?", kb.PublishedIndexVersionID).First(&latest).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("读取当前发布版本: %w", err)
			}
		}
		var current model.RAGIndexVersion
		if err := tx.Where("id = ? AND state = ?", index.ID, rag.IndexStaging).First(&current).Error; err != nil {
			return fmt.Errorf("确认 staging 索引状态: %w", err)
		}
		if latest.ID != "" && latest.CreatedAt.After(current.CreatedAt) {
			return tx.Model(&current).Updates(map[string]any{"state": rag.IndexRetired, "retired_at": gorm.Expr("CURRENT_TIMESTAMP")}).Error
		}
		if latest.ID != "" && latest.ID != current.ID {
			if err := tx.Model(&latest).Updates(map[string]any{"state": rag.IndexRetired, "retired_at": gorm.Expr("CURRENT_TIMESTAMP")}).Error; err != nil {
				return fmt.Errorf("退役旧索引版本: %w", err)
			}
		}
		if err := tx.Model(&current).Updates(map[string]any{
			"state": rag.IndexPublished, "chunk_count": chunkCount, "published_at": gorm.Expr("CURRENT_TIMESTAMP"),
		}).Error; err != nil {
			return fmt.Errorf("发布索引版本: %w", err)
		}
		if err := tx.Model(&kb).Update("published_index_version_id", current.ID).Error; err != nil {
			return fmt.Errorf("切换知识库已发布索引: %w", err)
		}
		versionIDs := make([]uint, 0, len(sources))
		for _, source := range sources {
			versionIDs = append(versionIDs, source.VersionID)
		}
		return tx.Table("rag_document_versions").Where("id IN ?", versionIDs).Update("status", "built").Error
	})
}

func splitRAGText(content string) []string {
	content = strings.TrimSpace(strings.ToValidUTF8(content, "�"))
	if content == "" {
		return nil
	}
	runes := []rune(content)
	chunks := make([]string, 0, (utf8.RuneCountInString(content)+ragChunkRunes-1)/ragChunkRunes)
	for start := 0; start < len(runes); {
		end := min(start+ragChunkRunes, len(runes))
		if end < len(runes) {
			for boundary := end; boundary > start+ragChunkRunes/2; boundary-- {
				if runes[boundary-1] == '\n' || runes[boundary-1] == '。' || runes[boundary-1] == '！' || runes[boundary-1] == '？' {
					end = boundary
					break
				}
			}
		}
		chunk := strings.TrimSpace(string(runes[start:end]))
		if chunk != "" {
			chunks = append(chunks, chunk)
		}
		if end == len(runes) {
			break
		}
		start = max(end-ragChunkOverlap, start+1)
	}
	return chunks
}
