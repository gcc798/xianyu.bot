// Package store 负责 RAG 知识库、索引版本和任务数据的持久化操作。
package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const ragPipelineVersion = "text-rune-700-overlap-100-v1"

func ragDocumentDigest(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// RAGKnowledgeStore 保存知识库、来源和不可变构建快照。
type RAGKnowledgeStore struct {
	db           *gorm.DB
	tasks        *RAGTaskStore
	objectStore  *minio.Client
	objectBucket string
}

// RAGTextBuild 保存文本来源创建结果及其异步构建任务。
type RAGTextBuild struct {
	Document        model.RAGDocument        `json:"document"`
	DocumentVersion model.RAGDocumentVersion `json:"documentVersion"`
	IndexVersion    model.RAGIndexVersion    `json:"indexVersion"`
	Task            rag.BuildTask            `json:"task"`
}

// RAGChunkPreview 是指定发布版本中可回溯的文档切片。
type RAGChunkPreview struct {
	ID             string `json:"id"`
	Position       int    `json:"position"`
	Content        string `json:"content"`
	SourceURI      string `json:"sourceUri"`
	IndexVersionID string `json:"indexVersionId"`
}

// NewRAGKnowledgeStore 创建知识管理存储并复用相同事务的任务 Outbox。
func NewRAGKnowledgeStore(db *gorm.DB, objectStore *minio.Client, objectBucket string) *RAGKnowledgeStore {
	return &RAGKnowledgeStore{db: db, tasks: NewRAGTaskStore(db), objectStore: objectStore, objectBucket: strings.TrimSpace(objectBucket)}
}

// CreateKnowledgeBase 校验账号归属后创建用户或平台知识库。
func (s *RAGKnowledgeStore) CreateKnowledgeBase(
	ctx context.Context,
	ownerID uint,
	scope string,
	accountID *uint,
	name, description string,
	administrator bool,
) (model.RAGKnowledgeBase, error) {
	if s == nil || s.db == nil || ownerID == 0 || strings.TrimSpace(name) == "" {
		return model.RAGKnowledgeBase{}, rag.ErrInvalidRequest
	}
	if scope != string(rag.ScopePlatform) && scope != string(rag.ScopeAccount) && scope != string(rag.ScopeProduct) {
		return model.RAGKnowledgeBase{}, rag.ErrInvalidRequest
	}
	if scope == string(rag.ScopePlatform) {
		if !administrator {
			return model.RAGKnowledgeBase{}, rag.ErrInvalidRequest
		}
		ownerID = 0
		accountID = nil
	} else {
		if accountID == nil || *accountID == 0 {
			return model.RAGKnowledgeBase{}, rag.ErrInvalidRequest
		}
		var count int64
		if err := s.db.WithContext(ctx).Table("xy_accounts").Where("id = ? AND owner_id = ?", *accountID, ownerID).Count(&count).Error; err != nil {
			return model.RAGKnowledgeBase{}, fmt.Errorf("校验知识库账号归属: %w", err)
		}
		if count != 1 {
			return model.RAGKnowledgeBase{}, rag.ErrInvalidRequest
		}
	}
	kb := model.RAGKnowledgeBase{
		OwnerID: ownerID, Scope: scope, AccountID: accountID,
		Name: strings.TrimSpace(name), Description: strings.TrimSpace(description), Status: "active",
	}
	if err := s.db.WithContext(ctx).Create(&kb).Error; err != nil {
		return model.RAGKnowledgeBase{}, fmt.Errorf("创建知识库: %w", err)
	}
	return kb, nil
}

// ListKnowledgeBases 只返回当前用户拥有的知识库，不包含其他 owner 的数据。
func (s *RAGKnowledgeStore) ListKnowledgeBases(ctx context.Context, ownerID uint, administrator ...bool) ([]model.RAGKnowledgeBase, error) {
	if ownerID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	var knowledgeBases []model.RAGKnowledgeBase
	query := s.db.WithContext(ctx).Where("owner_id = ?", ownerID)
	if len(administrator) > 0 && administrator[0] {
		query = query.Or("scope = ? AND owner_id = 0", rag.ScopePlatform)
	}
	err := query.Order("id DESC").Find(&knowledgeBases).Error
	if err != nil {
		return nil, fmt.Errorf("查询知识库: %w", err)
	}
	return knowledgeBases, nil
}

// ListDocuments 仅返回指定 owner 在该知识库内的未删除来源。
func (s *RAGKnowledgeStore) ListDocuments(ctx context.Context, ownerID, knowledgeBaseID uint, administrator ...bool) ([]model.RAGDocument, error) {
	if ownerID == 0 || knowledgeBaseID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	var documents []model.RAGDocument
	var knowledgeBase model.RAGKnowledgeBase
	kbQuery := s.db.WithContext(ctx).Where("id = ?", knowledgeBaseID)
	if len(administrator) > 0 && administrator[0] {
		kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
	} else {
		kbQuery = kbQuery.Where("owner_id = ?", ownerID)
	}
	if err := kbQuery.First(&knowledgeBase).Error; err != nil {
		return nil, mapRAGKnowledgeError(err)
	}
	err := s.db.WithContext(ctx).Where("owner_id = ? AND knowledge_base_id = ?", knowledgeBase.OwnerID, knowledgeBaseID).Order("id DESC").Find(&documents).Error
	if err != nil {
		return nil, fmt.Errorf("查询知识来源: %w", err)
	}
	return documents, nil
}

// ListBuildTasks 返回当前 owner 在指定知识库中的最近构建任务。
func (s *RAGKnowledgeStore) ListBuildTasks(ctx context.Context, ownerID, knowledgeBaseID uint) ([]rag.BuildTask, error) {
	if ownerID == 0 || knowledgeBaseID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	var tasks []rag.BuildTask
	err := s.db.WithContext(ctx).Raw(`SELECT task.* FROM rag_build_tasks AS task
		JOIN rag_index_versions AS index_version ON index_version.id = task.index_version_id
		WHERE task.owner_id = ? AND index_version.knowledge_base_id = ?
		ORDER BY task.id DESC LIMIT 50`, ownerID, knowledgeBaseID).Scan(&tasks).Error
	if err != nil {
		return nil, fmt.Errorf("查询知识库构建任务: %w", err)
	}
	return tasks, nil
}

// ListIndexVersions 返回当前 owner 可管理知识库的索引历史。
func (s *RAGKnowledgeStore) ListIndexVersions(ctx context.Context, ownerID, knowledgeBaseID uint, administrator ...bool) ([]model.RAGIndexVersion, error) {
	if ownerID == 0 || knowledgeBaseID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	var kb model.RAGKnowledgeBase
	kbQuery := s.db.WithContext(ctx).Where("id = ?", knowledgeBaseID)
	if len(administrator) > 0 && administrator[0] {
		kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
	} else {
		kbQuery = kbQuery.Where("owner_id = ?", ownerID)
	}
	if err := kbQuery.First(&kb).Error; err != nil {
		return nil, mapRAGKnowledgeError(err)
	}
	var versions []model.RAGIndexVersion
	err := s.db.WithContext(ctx).Where("knowledge_base_id = ? AND owner_id = ?", kb.ID, kb.OwnerID).
		Order("created_at DESC, id DESC").Find(&versions).Error
	if err != nil {
		return nil, fmt.Errorf("查询知识库索引历史: %w", err)
	}
	return versions, nil
}

// RollbackIndex 在知识库行锁保护下恢复保留期内的 retired 索引。
func (s *RAGKnowledgeStore) RollbackIndex(ctx context.Context, ownerID, knowledgeBaseID uint, indexVersionID string, administrator ...bool) error {
	if ownerID == 0 || knowledgeBaseID == 0 || strings.TrimSpace(indexVersionID) == "" {
		return rag.ErrInvalidRequest
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		kbQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", knowledgeBaseID)
		if len(administrator) > 0 && administrator[0] {
			kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
		} else {
			kbQuery = kbQuery.Where("owner_id = ?", ownerID)
		}
		if err := kbQuery.First(&kb).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		var target model.RAGIndexVersion
		if err := tx.Where("id = ? AND knowledge_base_id = ? AND owner_id = ? AND state = ?", indexVersionID, kb.ID, kb.OwnerID, rag.IndexRetired).First(&target).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if kb.PublishedIndexVersionID == target.ID {
			return nil
		}
		if target.Provider == "" || target.RetiredAt == nil {
			return rag.ErrInvalidRequest
		}
		if kb.PublishedIndexVersionID != "" {
			result := tx.Model(&model.RAGIndexVersion{}).Where("id = ? AND knowledge_base_id = ? AND owner_id = ? AND state = ?", kb.PublishedIndexVersionID, kb.ID, kb.OwnerID, rag.IndexPublished).
				Updates(map[string]any{"state": rag.IndexRetired, "retired_at": gorm.Expr("CURRENT_TIMESTAMP")})
			if result.Error != nil {
				return fmt.Errorf("退役当前索引版本: %w", result.Error)
			}
			if result.RowsAffected != 1 {
				return rag.ErrInvalidRequest
			}
		}
		if err := tx.Model(&target).Updates(map[string]any{"state": rag.IndexPublished, "published_at": gorm.Expr("CURRENT_TIMESTAMP"), "retired_at": nil}).Error; err != nil {
			return fmt.Errorf("恢复目标索引版本: %w", err)
		}
		if err := tx.Model(&kb).Update("published_index_version_id", target.ID).Error; err != nil {
			return fmt.Errorf("切换知识库已发布索引: %w", err)
		}
		return nil
	})
}

// BindProduct 校验商品和知识库归属一致后幂等创建绑定。
func (s *RAGKnowledgeStore) BindProduct(ctx context.Context, ownerID, knowledgeBaseID, productID uint) error {
	if ownerID == 0 || knowledgeBaseID == 0 || productID == 0 {
		return rag.ErrInvalidRequest
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		if err := tx.Where("id = ? AND owner_id = ? AND scope = ? AND status = 'active'", knowledgeBaseID, ownerID, rag.ScopeProduct).First(&kb).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if kb.AccountID == nil {
			return rag.ErrInvalidRequest
		}
		var product model.Product
		if err := tx.Where("id = ? AND owner_id = ? AND account_id = ?", productID, ownerID, *kb.AccountID).First(&product).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		return tx.Exec(`INSERT INTO rag_knowledge_base_products (knowledge_base_id, owner_id, account_id, product_id)
			VALUES (?, ?, ?, ?) ON CONFLICT (knowledge_base_id, product_id) DO NOTHING`,
			knowledgeBaseID, ownerID, *kb.AccountID, productID,
		).Error
	})
}

// UnbindProduct 仅解除当前 owner 对商品级知识库的绑定，历史索引由保留期清理负责回收。
func (s *RAGKnowledgeStore) UnbindProduct(ctx context.Context, ownerID, knowledgeBaseID, productID uint) error {
	if ownerID == 0 || knowledgeBaseID == 0 || productID == 0 {
		return rag.ErrInvalidRequest
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		if err := tx.Where("id = ? AND owner_id = ? AND scope = ? AND status = 'active'", knowledgeBaseID, ownerID, rag.ScopeProduct).First(&kb).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if kb.AccountID == nil {
			return rag.ErrInvalidRequest
		}
		var product model.Product
		if err := tx.Where("id = ? AND owner_id = ? AND account_id = ?", productID, ownerID, *kb.AccountID).First(&product).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		return tx.Exec(`DELETE FROM rag_knowledge_base_products
			WHERE knowledge_base_id = ? AND owner_id = ? AND account_id = ? AND product_id = ?`,
			knowledgeBaseID, ownerID, *kb.AccountID, productID).Error
	})
}

// CreateTextBuild 以单一事务提交内容快照、完整索引清单、构建任务和 Outbox。
func (s *RAGKnowledgeStore) CreateTextBuild(
	ctx context.Context,
	actorID, knowledgeBaseID uint,
	sourceType, title, content, provider, embeddingModel string,
	dimensions int,
	administrator ...bool,
) (RAGTextBuild, error) {
	isAdministrator := len(administrator) > 0 && administrator[0]
	if s == nil || s.db == nil || actorID == 0 || knowledgeBaseID == 0 || dimensions <= 0 ||
		(sourceType != "faq" && sourceType != "text" && sourceType != "product_snapshot") || strings.TrimSpace(title) == "" || strings.TrimSpace(content) == "" {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	if strings.TrimSpace(provider) == "" || strings.TrimSpace(embeddingModel) == "" {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	content = strings.TrimSpace(content)
	digest := sha256.Sum256([]byte(content))
	contentSHA256 := hex.EncodeToString(digest[:])
	var build RAGTextBuild
	// 1：事务内锁定知识库并复核权限和商品绑定，确保快照归属稳定。
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		kbQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND status = 'active'", knowledgeBaseID)
		if isAdministrator {
			kbQuery = kbQuery.Where("owner_id IN ?", []uint{actorID, 0})
		} else {
			kbQuery = kbQuery.Where("owner_id = ?", actorID)
		}
		if err := kbQuery.First(&kb).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if kb.Scope == string(rag.ScopePlatform) && !isAdministrator {
			return rag.ErrInvalidRequest
		}
		if kb.Scope == string(rag.ScopeProduct) {
			var bindingCount int64
			if err := tx.Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ?", kb.ID, actorID).Count(&bindingCount).Error; err != nil {
				return fmt.Errorf("校验商品知识库绑定: %w", err)
			}
			if bindingCount == 0 {
				return fmt.Errorf("%w: 商品知识库至少需要绑定一个商品", rag.ErrInvalidRequest)
			}
		}
		// 2：按来源类型和内容摘要复用文档及任务，避免重复提交相同快照。
		var document model.RAGDocument
		err := tx.Where("knowledge_base_id = ? AND source_type = ? AND title = ?", kb.ID, sourceType, strings.TrimSpace(title)).First(&document).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			document = model.RAGDocument{
				OwnerID: kb.OwnerID, KnowledgeBaseID: kb.ID, SourceType: sourceType, Title: strings.TrimSpace(title),
				SourceURI: "pending", Status: "active",
			}
			if err := tx.Create(&document).Error; err != nil {
				return fmt.Errorf("创建知识来源: %w", err)
			}
		} else if err != nil {
			return fmt.Errorf("查询知识来源: %w", err)
		}
		document.SourceURI = fmt.Sprintf("rag://knowledge-bases/%d/documents/%d", kb.ID, document.ID)
		if err := tx.Model(&document).Update("source_uri", document.SourceURI).Error; err != nil {
			return fmt.Errorf("更新知识来源 URI: %w", err)
		}

		var version model.RAGDocumentVersion
		err = tx.Where("document_id = ? AND content_sha256 = ?", document.ID, contentSHA256).First(&version).Error
		if err == nil {
			var existingTask rag.BuildTask
			if err := tx.Raw(`SELECT * FROM rag_build_tasks WHERE document_version_id = ? ORDER BY id DESC LIMIT 1`, version.ID).Scan(&existingTask).Error; err != nil {
				return fmt.Errorf("查询已有文档构建任务: %w", err)
			}
			if existingTask.ID != 0 {
				var existingIndex model.RAGIndexVersion
				if err := tx.Where("id = ?", existingTask.IndexVersionID).First(&existingIndex).Error; err != nil {
					return fmt.Errorf("查询已有文档索引版本: %w", err)
				}
				build = RAGTextBuild{Document: document, DocumentVersion: version, IndexVersion: existingIndex, Task: existingTask}
				return nil
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("查询文档版本: %w", err)
		}
		if version.ID == 0 {
			version = model.RAGDocumentVersion{
				DocumentID: document.ID, KnowledgeBaseID: kb.ID, OwnerID: kb.OwnerID,
				ContentSHA256: contentSHA256, ContentType: "text/plain; charset=utf-8",
				InlineContent: content, Status: "staging",
			}
			if err := tx.Create(&version).Error; err != nil {
				return fmt.Errorf("创建文档版本: %w", err)
			}
		}
		if err := tx.Model(&document).Update("current_version_id", version.ID).Error; err != nil {
			return fmt.Errorf("更新文档当前版本: %w", err)
		}
		document.CurrentVersionID = &version.ID

		// 3：创建 staging 索引，并固化当前知识库全部有效文档版本清单。
		indexVersion := model.RAGIndexVersion{
			ID: "idx-" + uuid.NewString(), KnowledgeBaseID: kb.ID, OwnerID: kb.OwnerID,
			Provider: provider, EmbeddingModel: embeddingModel, Dimensions: dimensions,
			Distance: string(rag.DistanceCosine), PipelineVersion: ragPipelineVersion, State: string(rag.IndexStaging),
		}
		if err := tx.Create(&indexVersion).Error; err != nil {
			return fmt.Errorf("创建索引版本: %w", err)
		}
		if err := tx.Exec(`INSERT INTO rag_index_documents (index_version_id, document_version_id)
			SELECT ?, current_version_id FROM rag_documents
			WHERE knowledge_base_id = ? AND status = 'active' AND deleted_at IS NULL AND current_version_id IS NOT NULL`,
			indexVersion.ID, kb.ID,
		).Error; err != nil {
			return fmt.Errorf("保存索引文档快照: %w", err)
		}
		index := rag.CreateBuildTaskRequest{
			OwnerID: actorID, DocumentVersionID: int64(version.ID), IndexVersionID: indexVersion.ID,
			PipelineVersion: ragPipelineVersion, IdempotencyKey: "rag-build:" + indexVersion.ID, MaxAttempts: 4,
		}
		task, _, err := s.tasks.CreateBuildTaskInTransaction(ctx, tx, index)
		if err != nil {
			return err
		}
		// 4：任务和 Outbox 与文档、索引清单同事务提交，避免留下不可调度构建。
		build = RAGTextBuild{Document: document, DocumentVersion: version, IndexVersion: indexVersion, Task: task}
		return nil
	})
	if err != nil {
		return RAGTextBuild{}, err
	}
	return build, nil
}

// CreateProductSnapshot 将已绑定商品的本地同步快照写成不可变知识来源。
func (s *RAGKnowledgeStore) CreateProductSnapshot(ctx context.Context, ownerID, knowledgeBaseID, productID uint, provider, embeddingModel string, dimensions int) (RAGTextBuild, error) {
	if ownerID == 0 || knowledgeBaseID == 0 || productID == 0 {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	var knowledgeBase model.RAGKnowledgeBase
	if err := s.db.WithContext(ctx).Where("id = ? AND owner_id = ? AND scope = ? AND status = 'active'", knowledgeBaseID, ownerID, rag.ScopeProduct).First(&knowledgeBase).Error; err != nil {
		return RAGTextBuild{}, mapRAGKnowledgeError(err)
	}
	if knowledgeBase.AccountID == nil {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	var product model.Product
	if err := s.db.WithContext(ctx).Where("id = ? AND owner_id = ? AND account_id = ?", productID, ownerID, *knowledgeBase.AccountID).First(&product).Error; err != nil {
		return RAGTextBuild{}, mapRAGKnowledgeError(err)
	}
	var bindings int64
	if err := s.db.WithContext(ctx).Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ? AND product_id = ?", knowledgeBaseID, ownerID, productID).Count(&bindings).Error; err != nil {
		return RAGTextBuild{}, fmt.Errorf("校验商品知识库绑定: %w", err)
	}
	if bindings != 1 {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	snapshot, err := json.Marshal(struct {
		ExternalProductID string `json:"externalProductId"`
		Title             string `json:"title"`
		Status            string `json:"status"`
		PriceCent         int64  `json:"priceCent"`
	}{product.ExternalProductID, product.Title, product.Status, product.PriceCent})
	if err != nil {
		return RAGTextBuild{}, fmt.Errorf("编码商品知识快照: %w", err)
	}
	return s.CreateTextBuild(ctx, ownerID, knowledgeBaseID, "product_snapshot", "商品快照 "+product.ExternalProductID, string(snapshot), provider, embeddingModel, dimensions)
}

// CreateFileBuild 保存 RustFS 原始文件引用、不可变文档版本和构建 Outbox；数据库失败时移除孤立对象。
func (s *RAGKnowledgeStore) CreateFileBuild(ctx context.Context, ownerID, knowledgeBaseID uint, administrator bool, title, contentType string, content []byte, provider, embeddingModel string, dimensions int) (RAGTextBuild, error) {
	const maxDocumentBytes = 25 << 20
	if s == nil || s.db == nil || ownerID == 0 || knowledgeBaseID == 0 || len(content) == 0 || len(content) > maxDocumentBytes ||
		strings.TrimSpace(title) == "" || strings.TrimSpace(contentType) == "" || dimensions <= 0 || strings.TrimSpace(provider) == "" || strings.TrimSpace(embeddingModel) == "" {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	if s.objectStore == nil || s.objectBucket == "" {
		return RAGTextBuild{}, errors.New("RAG 文件上传未配置 RustFS")
	}
	objectStore, bucket := s.objectStore, s.objectBucket
	var authorizedKnowledgeBase model.RAGKnowledgeBase
	kbQuery := s.db.WithContext(ctx).Where("id = ? AND status = 'active'", knowledgeBaseID)
	if administrator {
		kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
	} else {
		kbQuery = kbQuery.Where("owner_id = ?", ownerID)
	}
	if err := kbQuery.First(&authorizedKnowledgeBase).Error; err != nil {
		return RAGTextBuild{}, mapRAGKnowledgeError(err)
	}
	if authorizedKnowledgeBase.Scope == string(rag.ScopePlatform) && !administrator {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	if authorizedKnowledgeBase.Scope == string(rag.ScopeProduct) {
		var bindingCount int64
		if err := s.db.WithContext(ctx).Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ?", knowledgeBaseID, ownerID).Count(&bindingCount).Error; err != nil {
			return RAGTextBuild{}, fmt.Errorf("校验商品知识库绑定: %w", err)
		}
		if bindingCount == 0 {
			return RAGTextBuild{}, fmt.Errorf("%w: 商品知识库至少需要绑定一个商品", rag.ErrInvalidRequest)
		}
	}
	// 1：确认来源和文件参数有效后，在事务外上传对象，避免网络调用占用数据库锁。
	key := fmt.Sprintf("rag/%d/%d/%s", ownerID, knowledgeBaseID, uuid.NewString())
	if err := ensureRAGBucket(ctx, objectStore, bucket); err != nil {
		return RAGTextBuild{}, err
	}
	if _, err := objectStore.PutObject(ctx, bucket, key, bytes.NewReader(content), int64(len(content)), minio.PutObjectOptions{ContentType: contentType}); err != nil {
		return RAGTextBuild{}, fmt.Errorf("上传 RAG 原始文件: %w", err)
	}
	// 2：为事务失败或内容复用准备补偿清理，且不受请求取消影响。
	cleanupObject := func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = objectStore.RemoveObject(cleanupCtx, bucket, key, minio.RemoveObjectOptions{})
	}
	digest := ragDocumentDigest(content)
	var build RAGTextBuild
	reusedVersion := false
	// 3：事务内重新锁定并授权知识库，处理版本复用或创建新的不可变文件快照。
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var kb model.RAGKnowledgeBase
		query := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND status = 'active'", knowledgeBaseID)
		if administrator {
			query = query.Where("owner_id IN ?", []uint{ownerID, 0})
		} else {
			query = query.Where("owner_id = ?", ownerID)
		}
		if err := query.First(&kb).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if kb.Scope == string(rag.ScopePlatform) && !administrator {
			return rag.ErrInvalidRequest
		}
		if kb.Scope == string(rag.ScopeProduct) {
			var count int64
			if err := tx.Table("rag_knowledge_base_products").Where("knowledge_base_id = ? AND owner_id = ?", kb.ID, ownerID).Count(&count).Error; err != nil {
				return fmt.Errorf("校验商品知识库绑定: %w", err)
			}
			if count == 0 {
				return fmt.Errorf("%w: 商品知识库至少需要绑定一个商品", rag.ErrInvalidRequest)
			}
		}
		kbOwnerID := kb.OwnerID
		var document model.RAGDocument
		if err := tx.Where("knowledge_base_id = ? AND owner_id = ? AND source_type = 'file' AND title = ?", kb.ID, kbOwnerID, strings.TrimSpace(title)).First(&document).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("查询文件来源: %w", err)
			}
			document = model.RAGDocument{OwnerID: kbOwnerID, KnowledgeBaseID: kb.ID, SourceType: "file", Title: strings.TrimSpace(title), Status: "active", SourceURI: fmt.Sprintf("rustfs://%s/%s", bucket, key)}
			if err := tx.Create(&document).Error; err != nil {
				return fmt.Errorf("创建文件来源: %w", err)
			}
		}
		var existingVersion model.RAGDocumentVersion
		versionErr := tx.Where("document_id = ? AND content_sha256 = ?", document.ID, digest).First(&existingVersion).Error
		if versionErr != nil && !errors.Is(versionErr, gorm.ErrRecordNotFound) {
			return fmt.Errorf("查询已有文件版本: %w", versionErr)
		}
		if versionErr == nil {
			if existingVersion.ContentType != contentType {
				return fmt.Errorf("%w: 同一文件内容不能使用不同 Content-Type", rag.ErrInvalidRequest)
			}
			if document.Status == "active" && !document.DeletedAt.Valid && document.CurrentVersionID != nil && *document.CurrentVersionID == existingVersion.ID {
				var index model.RAGIndexVersion
				if err := tx.Table("rag_index_documents AS snapshot").
					Select("version.*").Joins("JOIN rag_index_versions AS version ON version.id = snapshot.index_version_id").
					Where("snapshot.document_version_id = ?", existingVersion.ID).Order("version.created_at DESC, version.id DESC").Take(&index).Error; err != nil {
					return fmt.Errorf("查询已有文件索引版本: %w", err)
				}
				var task rag.BuildTask
				if err := tx.Table("rag_build_tasks").Where("document_version_id = ? AND index_version_id = ?", existingVersion.ID, index.ID).Order("id DESC").Take(&task).Error; err != nil {
					return fmt.Errorf("查询已有文件构建任务: %w", err)
				}
				build = RAGTextBuild{Document: document, DocumentVersion: existingVersion, IndexVersion: index, Task: task}
				reusedVersion = true
				return nil
			}
			if err := tx.Model(&document).Updates(map[string]any{
				"current_version_id": existingVersion.ID, "source_uri": fmt.Sprintf("rustfs://%s/%s", bucket, existingVersion.ObjectKey),
				"status": "active", "deleted_at": nil,
			}).Error; err != nil {
				return fmt.Errorf("恢复已有文件版本: %w", err)
			}
			snapshotBuild, err := s.createSnapshotBuildInTransaction(ctx, tx, ownerID, kbOwnerID, kb.ID, int64(existingVersion.ID), provider, embeddingModel, dimensions)
			if err != nil {
				return err
			}
			document.CurrentVersionID = &existingVersion.ID
			document.SourceURI = fmt.Sprintf("rustfs://%s/%s", bucket, existingVersion.ObjectKey)
			document.Status = "active"
			document.DeletedAt = gorm.DeletedAt{}
			build = snapshotBuild
			build.Document, build.DocumentVersion = document, existingVersion
			reusedVersion = true
			return nil
		}
		version := model.RAGDocumentVersion{
			DocumentID: document.ID, KnowledgeBaseID: kb.ID, OwnerID: kbOwnerID, ContentSHA256: digest,
			ContentType: contentType, ObjectKey: key, Status: "staging",
		}
		if err := tx.Create(&version).Error; err != nil {
			return fmt.Errorf("创建文件内容版本: %w", err)
		}
		if err := tx.Model(&document).Updates(map[string]any{"current_version_id": version.ID, "source_uri": fmt.Sprintf("rustfs://%s/%s", bucket, key), "status": "active", "deleted_at": nil}).Error; err != nil {
			return fmt.Errorf("更新文件当前版本: %w", err)
		}
		// 4：创建 staging 索引清单和任务 Outbox，与文件版本一起原子提交。
		index := model.RAGIndexVersion{ID: "idx-" + uuid.NewString(), KnowledgeBaseID: kb.ID, OwnerID: kbOwnerID, Provider: provider, EmbeddingModel: embeddingModel, Dimensions: dimensions, Distance: string(rag.DistanceCosine), PipelineVersion: ragPipelineVersion, State: string(rag.IndexStaging)}
		if err := tx.Create(&index).Error; err != nil {
			return fmt.Errorf("创建文件索引版本: %w", err)
		}
		if err := tx.Exec(`INSERT INTO rag_index_documents (index_version_id, document_version_id)
			SELECT ?, current_version_id FROM rag_documents WHERE knowledge_base_id = ? AND owner_id = ? AND status = 'active' AND deleted_at IS NULL AND current_version_id IS NOT NULL`, index.ID, kb.ID, kbOwnerID).Error; err != nil {
			return fmt.Errorf("保存文件索引清单: %w", err)
		}
		task, _, err := s.tasks.CreateBuildTaskInTransaction(ctx, tx, rag.CreateBuildTaskRequest{OwnerID: ownerID, DocumentVersionID: int64(version.ID), IndexVersionID: index.ID, PipelineVersion: ragPipelineVersion, IdempotencyKey: "rag-build:" + index.ID, MaxAttempts: 4})
		if err != nil {
			return err
		}
		document.CurrentVersionID = &version.ID
		document.SourceURI = fmt.Sprintf("rustfs://%s/%s", bucket, key)
		build = RAGTextBuild{Document: document, DocumentVersion: version, IndexVersion: index, Task: task}
		return nil
	})
	if err != nil {
		cleanupObject()
		return RAGTextBuild{}, err
	}
	// 5：内容版本复用时保留数据库中的原对象，删除本次重复上传的对象。
	if reusedVersion {
		cleanupObject()
	}
	return build, nil
}

func ensureRAGBucket(ctx context.Context, store *minio.Client, bucket string) error {
	exists, err := store.BucketExists(ctx, bucket)
	if err != nil {
		return fmt.Errorf("检查 RustFS bucket: %w", err)
	}
	if exists {
		return nil
	}
	if err := store.MakeBucket(ctx, bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("创建 RustFS bucket: %w", err)
	}
	return nil
}

// PreviewChunks 只返回 owner 当前知识库已发布版本中的指定文档切片。
func (s *RAGKnowledgeStore) PreviewChunks(ctx context.Context, ownerID, knowledgeBaseID, documentID uint, administrator ...bool) ([]RAGChunkPreview, error) {
	if ownerID == 0 || knowledgeBaseID == 0 || documentID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	var knowledgeBase model.RAGKnowledgeBase
	kbQuery := s.db.WithContext(ctx).Where("id = ? AND status = 'active'", knowledgeBaseID)
	if len(administrator) > 0 && administrator[0] {
		kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
	} else {
		kbQuery = kbQuery.Where("owner_id = ?", ownerID)
	}
	if err := kbQuery.First(&knowledgeBase).Error; err != nil {
		return nil, mapRAGKnowledgeError(err)
	}
	if knowledgeBase.PublishedIndexVersionID == "" {
		return []RAGChunkPreview{}, nil
	}
	var chunks []RAGChunkPreview
	err := s.db.WithContext(ctx).Table("rag_chunks").
		Select("id, position, content, source_uri, index_version_id").
		Where("owner_id = ? AND knowledge_base_id = ? AND document_id = ? AND index_version_id = ? AND attributes->>'kind' IS DISTINCT FROM 'parent'", knowledgeBase.OwnerID, knowledgeBaseID, documentID, knowledgeBase.PublishedIndexVersionID).
		Order("position, id").Find(&chunks).Error
	if err != nil {
		return nil, fmt.Errorf("查询已发布文档切片: %w", err)
	}
	return chunks, nil
}

// RebuildKnowledgeBase 为知识库当前全部来源创建不可变快照和构建任务。
func (s *RAGKnowledgeStore) RebuildKnowledgeBase(ctx context.Context, ownerID, knowledgeBaseID uint, provider, embeddingModel string, dimensions int, administrator ...bool) (RAGTextBuild, error) {
	return s.createSnapshotBuild(ctx, ownerID, knowledgeBaseID, 0, provider, embeddingModel, dimensions, administrator...)
}

// DeleteDocument 软删除来源并为剩余来源创建独立索引版本；在线版本保持不变直到新版本发布。
func (s *RAGKnowledgeStore) DeleteDocument(ctx context.Context, ownerID, knowledgeBaseID, documentID uint, provider, embeddingModel string, dimensions int, administrator ...bool) (RAGTextBuild, error) {
	if ownerID == 0 || knowledgeBaseID == 0 || documentID == 0 || dimensions <= 0 || strings.TrimSpace(provider) == "" || strings.TrimSpace(embeddingModel) == "" {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	var build RAGTextBuild
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var document model.RAGDocument
		documentQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND knowledge_base_id = ? AND status = 'active'", documentID, knowledgeBaseID)
		if len(administrator) > 0 && administrator[0] {
			documentQuery = documentQuery.Where("owner_id IN ?", []uint{ownerID, 0})
		} else {
			documentQuery = documentQuery.Where("owner_id = ?", ownerID)
		}
		if err := documentQuery.First(&document).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		if document.CurrentVersionID == nil {
			return fmt.Errorf("%w: 文档缺少可追溯内容版本", rag.ErrInvalidRequest)
		}
		if err := tx.Model(&document).Updates(map[string]any{"status": "deleted", "deleted_at": gorm.Expr("CURRENT_TIMESTAMP")}).Error; err != nil {
			return fmt.Errorf("删除知识来源: %w", err)
		}
		var knowledgeBase model.RAGKnowledgeBase
		if err := tx.Where("id = ?", knowledgeBaseID).First(&knowledgeBase).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		snapshotBuild, err := s.createSnapshotBuildInTransaction(ctx, tx, ownerID, knowledgeBase.OwnerID, knowledgeBaseID, int64(*document.CurrentVersionID), provider, embeddingModel, dimensions)
		if err != nil {
			return err
		}
		build = snapshotBuild
		build.Document = document
		build.Document.Status = "deleted"
		return nil
	})
	if err != nil {
		return RAGTextBuild{}, err
	}
	return build, nil
}

func (s *RAGKnowledgeStore) createSnapshotBuild(ctx context.Context, ownerID, knowledgeBaseID uint, targetVersionID int64, provider, embeddingModel string, dimensions int, administrator ...bool) (RAGTextBuild, error) {
	if ownerID == 0 || knowledgeBaseID == 0 || dimensions <= 0 || strings.TrimSpace(provider) == "" || strings.TrimSpace(embeddingModel) == "" {
		return RAGTextBuild{}, rag.ErrInvalidRequest
	}
	var build RAGTextBuild
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var knowledgeBase model.RAGKnowledgeBase
		kbQuery := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND status = 'active'", knowledgeBaseID)
		if len(administrator) > 0 && administrator[0] {
			kbQuery = kbQuery.Where("owner_id IN ?", []uint{ownerID, 0})
		} else {
			kbQuery = kbQuery.Where("owner_id = ?", ownerID)
		}
		if err := kbQuery.First(&knowledgeBase).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		var latestVersionID int64
		if err := tx.Table("rag_documents").Where("knowledge_base_id = ? AND owner_id = ? AND status = 'active' AND deleted_at IS NULL AND current_version_id IS NOT NULL", knowledgeBaseID, knowledgeBase.OwnerID).
			Order("id").Limit(1).Pluck("current_version_id", &latestVersionID).Error; err != nil {
			return fmt.Errorf("选择构建任务文档版本: %w", err)
		}
		if targetVersionID == 0 {
			targetVersionID = latestVersionID
		}
		if targetVersionID == 0 {
			return fmt.Errorf("%w: 知识库没有可构建的文档版本", rag.ErrInvalidRequest)
		}
		var documentVersion model.RAGDocumentVersion
		if err := tx.Where("id = ? AND knowledge_base_id = ? AND owner_id = ?", targetVersionID, knowledgeBaseID, knowledgeBase.OwnerID).First(&documentVersion).Error; err != nil {
			return mapRAGKnowledgeError(err)
		}
		var document model.RAGDocument
		if err := tx.Where("id = ?", documentVersion.DocumentID).First(&document).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("读取重建文档来源: %w", err)
		}
		snapshotBuild, err := s.createSnapshotBuildInTransaction(ctx, tx, ownerID, knowledgeBase.OwnerID, knowledgeBaseID, targetVersionID, provider, embeddingModel, dimensions)
		if err != nil {
			return err
		}
		build = snapshotBuild
		build.Document = document
		build.DocumentVersion = documentVersion
		return nil
	})
	if err != nil {
		return RAGTextBuild{}, err
	}
	return build, nil
}

func (s *RAGKnowledgeStore) createSnapshotBuildInTransaction(ctx context.Context, tx *gorm.DB, ownerID, knowledgeBaseOwnerID, knowledgeBaseID uint, documentVersionID int64, provider, embeddingModel string, dimensions int) (RAGTextBuild, error) {
	index := model.RAGIndexVersion{
		ID: "idx-" + uuid.NewString(), KnowledgeBaseID: knowledgeBaseID, OwnerID: knowledgeBaseOwnerID,
		Provider: provider, EmbeddingModel: embeddingModel, Dimensions: dimensions,
		Distance: string(rag.DistanceCosine), PipelineVersion: ragPipelineVersion, State: string(rag.IndexStaging),
	}
	if err := tx.Create(&index).Error; err != nil {
		return RAGTextBuild{}, fmt.Errorf("创建索引版本: %w", err)
	}
	if err := tx.Exec(`INSERT INTO rag_index_documents (index_version_id, document_version_id)
			SELECT ?, current_version_id FROM rag_documents
			WHERE knowledge_base_id = ? AND owner_id = ? AND status = 'active' AND deleted_at IS NULL AND current_version_id IS NOT NULL`,
		index.ID, knowledgeBaseID, knowledgeBaseOwnerID).Error; err != nil {
		return RAGTextBuild{}, fmt.Errorf("保存索引文档快照: %w", err)
	}
	task, _, err := s.tasks.CreateBuildTaskInTransaction(ctx, tx, rag.CreateBuildTaskRequest{
		OwnerID: ownerID, DocumentVersionID: documentVersionID, IndexVersionID: index.ID,
		PipelineVersion: ragPipelineVersion, IdempotencyKey: "rag-build:" + index.ID, MaxAttempts: 4,
	})
	if err != nil {
		return RAGTextBuild{}, err
	}
	return RAGTextBuild{IndexVersion: index, Task: task}, nil
}

func mapRAGKnowledgeError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return rag.ErrInvalidRequest
	}
	return err
}
