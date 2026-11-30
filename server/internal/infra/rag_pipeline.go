package infra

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
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	openaiembedding "github.com/cloudwego/eino-ext/components/embedding/openai"
	"github.com/cloudwego/eino/components/embedding"
	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	ragChunkRunes     = 700
	ragChunkOverlap   = 100
	ragParentChildren = 4
)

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

// RAGBuildPipeline 将不可变文档快照解析为 Chunk、向量和关键词记录，并原子发布完整索引。
type RAGBuildPipeline struct {
	db           *gorm.DB
	vectorStore  rag.VectorStore
	tasks        *RAGTaskStore
	embedder     embedding.Embedder
	settings     config.Embedding
	objectStore  *minio.Client
	objectBucket string
	tikaURL      string
	httpClient   *http.Client
}

// NewRAGBuildPipeline 固定本 Worker 使用的 Embedding 模型和批量参数。
func NewRAGBuildPipeline(db *gorm.DB, vectorStore rag.VectorStore, taskStore *RAGTaskStore, settings config.Embedding) (*RAGBuildPipeline, error) {
	if db == nil || vectorStore == nil || taskStore == nil || strings.TrimSpace(settings.BaseURL) == "" ||
		strings.TrimSpace(settings.Model) == "" || settings.Dimensions <= 0 || settings.BatchSize <= 0 || settings.TimeoutSeconds <= 0 {
		return nil, errors.New("RAG Pipeline 缺少数据库、向量库或有效 Embedding 配置")
	}
	encodingFormat := openaiembedding.EmbeddingEncodingFormatFloat
	embedder, err := openaiembedding.NewEmbedder(context.Background(), &openaiembedding.EmbeddingConfig{
		BaseURL: settings.BaseURL, APIKey: settings.APIKey, Model: settings.Model,
		Dimensions: new(settings.Dimensions), EncodingFormat: &encodingFormat,
		Timeout: time.Duration(settings.TimeoutSeconds) * time.Second,
	})
	if err != nil {
		return nil, fmt.Errorf("创建 Embedding Provider: %w", err)
	}
	return &RAGBuildPipeline{
		db: db, vectorStore: vectorStore, tasks: taskStore, embedder: embedder, settings: settings,
		objectStore: ragObjectStoreFromEnv(), objectBucket: strings.TrimSpace(os.Getenv("RUSTFS_BUCKET")),
		tikaURL:    strings.TrimRight(strings.TrimSpace(os.Getenv("RAG_TIKA_URL")), "/"),
		httpClient: &http.Client{Timeout: 3 * time.Minute},
	}, nil
}

// ExecuteBuildTask 执行固定索引快照；仅完整写入并校验后切换在线版本。
func (p *RAGBuildPipeline) ExecuteBuildTask(ctx context.Context, task rag.BuildTask) error {
	var index model.RAGIndexVersion
	if err := p.db.WithContext(ctx).Where("id = ? AND state = ?", task.IndexVersionID, rag.IndexStaging).First(&index).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return rag.ErrTaskLeaseLost
		}
		return fmt.Errorf("加载 staging 索引版本: %w", err)
	}
	if index.EmbeddingModel != p.settings.Model || index.Dimensions != p.settings.Dimensions {
		return fmt.Errorf("%w: Worker Embedding 配置与索引快照不一致", rag.ErrInvalidRequest)
	}
	var kb model.RAGKnowledgeBase
	if err := p.db.WithContext(ctx).Where("id = ? AND owner_id = ? AND status = 'active'", index.KnowledgeBaseID, index.OwnerID).First(&kb).Error; err != nil {
		return fmt.Errorf("加载构建知识库: %w", err)
	}
	var sources []ragPipelineSource
	if err := p.db.WithContext(ctx).Table("rag_index_documents AS snapshot").
		Select("version.id AS version_id, document.id AS document_id, document.source_type, document.title, document.source_uri, version.content_type, version.inline_content, version.object_key").
		Joins("JOIN rag_document_versions AS version ON version.id = snapshot.document_version_id").
		Joins("JOIN rag_documents AS document ON document.id = version.document_id").
		Where("snapshot.index_version_id = ? AND document.knowledge_base_id = ? AND document.owner_id = ? AND document.status = 'active'", index.ID, kb.ID, index.OwnerID).
		Order("document.id, version.id").Scan(&sources).Error; err != nil {
		return fmt.Errorf("读取索引文档快照: %w", err)
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "parsing", 10); err != nil {
		return err
	}
	chunks := make([]rag.VectorRecord, 0)
	keywordRows := make([]map[string]any, 0)
	childChunkCount := 0
	var productIDs []uint
	if kb.Scope == string(rag.ScopeProduct) {
		if err := p.db.WithContext(ctx).Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ?", kb.ID, index.OwnerID).Order("product_id").Pluck("product_id", &productIDs).Error; err != nil {
			return fmt.Errorf("读取知识库商品绑定: %w", err)
		}
		if len(productIDs) == 0 {
			return fmt.Errorf("%w: 商品知识库没有绑定商品", rag.ErrInvalidRequest)
		}
	}
	for _, source := range sources {
		content, err := p.sourceContent(ctx, source)
		if err != nil {
			return err
		}
		sourceChunks := splitRAGText(content)
		for parentStart := 0; parentStart < len(sourceChunks); parentStart += ragParentChildren {
			parentEnd := min(parentStart+ragParentChildren, len(sourceChunks))
			parentID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("%s:%d:parent:%d", index.ID, source.VersionID, parentStart))).String()
			parentContent := strings.Join(sourceChunks[parentStart:parentEnd], "\n")
			accountID := kb.AccountID
			scope := rag.ScopeType(kb.Scope)
			productIDsJSON, err := json.Marshal(productIDs)
			if err != nil {
				return fmt.Errorf("编码 Chunk 商品绑定: %w", err)
			}
			parentAttributes, err := json.Marshal(map[string]string{"title": source.Title, "sourceType": source.SourceType, "kind": "parent"})
			if err != nil {
				return fmt.Errorf("编码父级 Chunk Metadata: %w", err)
			}
			keywordRows = append(keywordRows, map[string]any{
				"id": parentID, "knowledge_base_id": kb.ID, "document_id": source.DocumentID,
				"document_version_id": source.VersionID, "index_version_id": index.ID,
				"owner_id": index.OwnerID, "scope": scope, "account_id": accountID,
				"product_ids": string(productIDsJSON), "parent_chunk_id": "", "source_uri": source.SourceURI,
				"position": parentStart, "content": parentContent, "attributes": string(parentAttributes),
			})
			for position := parentStart; position < parentEnd; position++ {
				chunkContent := sourceChunks[position]
				chunkID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("%s:%d:%d", index.ID, source.VersionID, position))).String()
				chunk := &schema.Document{
					ID: chunkID, Content: chunkContent,
					MetaData: map[string]any{"title": source.Title, "sourceType": source.SourceType},
				}
				metadata := rag.ChunkMetadata{
					OwnerID: index.OwnerID, KnowledgeBaseID: kb.ID, DocumentID: source.DocumentID,
					DocumentVersionID: source.VersionID, IndexVersionID: index.ID,
					Scope: scope, AccountID: accountID, ProductIDs: productIDs,
					ParentChunkID: parentID, SourceURI: source.SourceURI, Position: position,
				}
				record := rag.VectorRecord{Document: chunk, Metadata: metadata}
				if err := metadata.Validate(); err != nil {
					return err
				}
				chunks = append(chunks, record)
				childChunkCount++
				attributesJSON, err := json.Marshal(map[string]string{"title": source.Title, "sourceType": source.SourceType, "kind": "child"})
				if err != nil {
					return fmt.Errorf("编码子级 Chunk Metadata: %w", err)
				}
				keywordRows = append(keywordRows, map[string]any{
					"id": chunkID, "knowledge_base_id": kb.ID, "document_id": source.DocumentID,
					"document_version_id": source.VersionID, "index_version_id": index.ID,
					"owner_id": index.OwnerID, "scope": scope, "account_id": accountID,
					"product_ids": string(productIDsJSON), "parent_chunk_id": parentID, "source_uri": source.SourceURI,
					"position": position, "content": chunkContent, "attributes": string(attributesJSON),
				})
			}
		}
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "embedding", 35); err != nil {
		return err
	}
	indexSpec := rag.IndexSpec{
		ID: index.ID, Provider: index.Provider, EmbeddingModel: index.EmbeddingModel,
		Dimensions: index.Dimensions, Distance: rag.DistanceMetric(index.Distance),
	}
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
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "keyword_index", 80); err != nil {
		return err
	}
	if err := p.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(keywordRows); start += p.settings.BatchSize {
			end := min(start+p.settings.BatchSize, len(keywordRows))
			if err := tx.Table("rag_chunks").Clauses(clause.OnConflict{
				Columns: []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{
					"knowledge_base_id", "document_id", "document_version_id", "index_version_id", "owner_id", "scope",
					"account_id", "product_ids", "parent_chunk_id", "source_uri", "position", "content", "attributes",
				}),
			}).Create(keywordRows[start:end]).Error; err != nil {
				return fmt.Errorf("保存关键词 Chunk: %w", err)
			}
		}
		count, err := p.vectorStore.Count(ctx, indexSpec)
		if err != nil {
			return err
		}
		if count != int64(len(chunks)) || len(chunks) != childChunkCount {
			return fmt.Errorf("索引记录数校验失败: vector=%d child_chunks=%d", count, len(chunks))
		}
		return nil
	}); err != nil {
		return err
	}
	if err := p.tasks.UpdateBuildTaskProgress(ctx, task.ID, task.LeaseOwner, "publishing", 95); err != nil {
		return err
	}
	return p.publishIndex(ctx, index, sources, int64(len(chunks)))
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

func ragObjectStoreFromEnv() *minio.Client {
	endpoint := strings.TrimSpace(os.Getenv("RUSTFS_ENDPOINT"))
	accessKey := strings.TrimSpace(os.Getenv("RUSTFS_ACCESS_KEY"))
	secretKey := strings.TrimSpace(os.Getenv("RUSTFS_SECRET_KEY"))
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || accessKey == "" || secretKey == "" {
		return nil
	}
	client, err := minio.New(parsed.Host, &minio.Options{Creds: credentials.NewStaticV4(accessKey, secretKey, ""), Secure: parsed.Scheme == "https"})
	if err != nil {
		return nil
	}
	return client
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
