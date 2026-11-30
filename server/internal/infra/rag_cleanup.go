package infra

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/minio/minio-go/v7"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const ragArtifactCleanupBatchSize = 100

// ragIndexDeleting 表示索引已被清理器领取，防止其他流程把它重新发布。
const ragIndexDeleting = "deleting"

type ragStoredObject struct {
	ID        uint   `gorm:"column:id"`         // ID 是待回收文档版本的数据库标识。
	ObjectKey string `gorm:"column:object_key"` // ObjectKey 是 RustFS 中待回收的对象键。
}

// CleanupRAGArtifactsOnce 清理超出保留期的退休索引及不再被索引引用的旧文件对象。
func CleanupRAGArtifactsOnce(
	ctx context.Context,
	db *gorm.DB,
	vectorStore rag.VectorStore,
	objectStore *minio.Client,
	objectBucket string,
	retention time.Duration,
) (int, int, error) {
	if db == nil || vectorStore == nil || retention <= 0 {
		return 0, 0, errors.New("RAG 产物清理缺少数据库、向量库或有效保留期")
	}
	cutoff := time.Now().UTC().Add(-retention)
	// 1：先清理已经过期且不再被知识库发布指针引用的物理索引。
	deletedIndexes, err := cleanupRetiredRAGIndexes(ctx, db, vectorStore, cutoff)
	if err != nil {
		return deletedIndexes, 0, err
	}
	if objectStore == nil || objectBucket == "" {
		return deletedIndexes, 0, nil
	}
	// 2：只删除已软删除来源的旧对象，保留仍可能被重新构建引用的版本。
	deletedObjects, err := cleanupOrphanedRAGObjects(ctx, db, objectStore, objectBucket, cutoff)
	return deletedIndexes, deletedObjects, err
}

func cleanupRetiredRAGIndexes(ctx context.Context, db *gorm.DB, vectorStore rag.VectorStore, cutoff time.Time) (int, error) {
	activeProvider := ""
	switch vectorStore.(type) {
	case *PGVectorStore:
		activeProvider = pgVectorProvider
	case *MilvusVectorStore:
		activeProvider = milvusProvider
	default:
		return 0, errors.New("无法识别活动 RAG VectorStore Provider")
	}
	var indexes []model.RAGIndexVersion
	if err := db.WithContext(ctx).Table("rag_index_versions AS version").
		Select("version.*").Joins("JOIN rag_knowledge_bases AS kb ON kb.id = version.knowledge_base_id").
		Where("version.state IN ? AND version.retired_at < ? AND kb.published_index_version_id IS DISTINCT FROM version.id", []string{string(rag.IndexRetired), ragIndexDeleting}, cutoff).
		Order("version.retired_at").Limit(ragArtifactCleanupBatchSize).Scan(&indexes).Error; err != nil {
		return 0, fmt.Errorf("查询超期 RAG 索引: %w", err)
	}

	deleted := 0
	for _, index := range indexes {
		if index.Provider != activeProvider {
			continue
		}
		var claimed model.RAGIndexVersion
		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var knowledgeBase model.RAGKnowledgeBase
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", index.KnowledgeBaseID).First(&knowledgeBase).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			if knowledgeBase.PublishedIndexVersionID == index.ID {
				return nil
			}
			if err := tx.Raw(`SELECT version.* FROM rag_index_versions AS version
				WHERE version.id = ? AND version.knowledge_base_id = ? AND version.state IN ? AND version.retired_at < ?
				FOR UPDATE`,
				index.ID, knowledgeBase.ID, []string{string(rag.IndexRetired), ragIndexDeleting}, cutoff).Scan(&claimed).Error; err != nil {
				return err
			}
			if claimed.ID == "" {
				return nil
			}
			return tx.Model(&claimed).Update("state", ragIndexDeleting).Error
		}); err != nil {
			return deleted, fmt.Errorf("领取超期 RAG 索引清理 %s: %w", index.ID, err)
		}
		if claimed.ID == "" {
			continue
		}
		spec := rag.IndexSpec{ID: index.ID, Provider: index.Provider, EmbeddingModel: index.EmbeddingModel,
			Dimensions: index.Dimensions, Distance: rag.DistanceMetric(index.Distance)}
		if err := vectorStore.DeleteIndex(ctx, spec); err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
			return deleted, fmt.Errorf("删除超期 RAG 向量索引 %s: %w", index.ID, err)
		}
		if err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var current model.RAGIndexVersion
			if err := tx.Raw(`SELECT version.* FROM rag_index_versions AS version
				JOIN rag_knowledge_bases AS kb ON kb.id = version.knowledge_base_id
				WHERE version.id = ? AND version.state = ? AND version.retired_at < ?
				AND kb.published_index_version_id IS DISTINCT FROM version.id FOR UPDATE OF version`,
				index.ID, ragIndexDeleting, cutoff).Scan(&current).Error; err != nil {
				return err
			}
			if current.ID == "" {
				return nil
			}
			if err := tx.Exec("DELETE FROM rag_chunks WHERE index_version_id = ?", index.ID).Error; err != nil {
				return err
			}
			if err := tx.Exec("DELETE FROM rag_index_documents WHERE index_version_id = ?", index.ID).Error; err != nil {
				return err
			}
			return tx.Exec("DELETE FROM rag_index_versions WHERE id = ? AND state = ?", index.ID, ragIndexDeleting).Error
		}); err != nil {
			return deleted, fmt.Errorf("删除超期 RAG 索引元数据 %s: %w", index.ID, err)
		}
		deleted++
	}
	return deleted, nil
}

func cleanupOrphanedRAGObjects(ctx context.Context, db *gorm.DB, objectStore *minio.Client, bucket string, cutoff time.Time) (int, error) {
	var objects []ragStoredObject
	query := `SELECT version.id, version.object_key
		FROM rag_document_versions AS version
		JOIN rag_documents AS document ON document.id = version.document_id
		WHERE version.object_key <> '' AND version.created_at < ? AND document.deleted_at < ?
		AND NOT EXISTS (SELECT 1 FROM rag_index_documents snapshot WHERE snapshot.document_version_id = version.id)
		AND NOT EXISTS (SELECT 1 FROM rag_build_tasks task WHERE task.document_version_id = version.id AND task.status IN (?, ?))
		ORDER BY version.id LIMIT ?`
	if err := db.WithContext(ctx).Raw(query, cutoff, cutoff, rag.BuildQueued, rag.BuildRunning, ragArtifactCleanupBatchSize).Scan(&objects).Error; err != nil {
		return 0, fmt.Errorf("查询无引用 RAG 文档对象: %w", err)
	}

	deleted := 0
	for _, object := range objects {
		if err := objectStore.RemoveObject(ctx, bucket, object.ObjectKey, minio.RemoveObjectOptions{}); err != nil {
			return deleted, fmt.Errorf("删除 RustFS RAG 对象 %d: %w", object.ID, err)
		}
		result := db.WithContext(ctx).Exec(`DELETE FROM rag_document_versions AS version
			USING rag_documents AS document
			WHERE version.id = ? AND version.object_key = ? AND document.id = version.document_id
			AND version.created_at < ? AND document.deleted_at < ?
			AND NOT EXISTS (SELECT 1 FROM rag_index_documents snapshot WHERE snapshot.document_version_id = version.id)
			AND NOT EXISTS (SELECT 1 FROM rag_build_tasks task WHERE task.document_version_id = version.id AND task.status IN (?, ?))`,
			object.ID, object.ObjectKey, cutoff, cutoff, rag.BuildQueued, rag.BuildRunning)
		if result.Error != nil {
			return deleted, fmt.Errorf("删除 RAG 文档版本元数据 %d: %w", object.ID, result.Error)
		}
		if result.RowsAffected == 1 {
			deleted++
		}
	}
	return deleted, nil
}

// RunRAGArtifactCleanup 定期清理已超过 30 天保留期的退休索引与已删除文档对象。
func RunRAGArtifactCleanup(ctx context.Context, db *gorm.DB, vectorStore rag.VectorStore, interval time.Duration) error {
	if interval <= 0 {
		return errors.New("RAG 产物清理间隔必须大于零")
	}
	const retention = 30 * 24 * time.Hour
	objectStore := ragObjectStoreFromEnv()
	bucket := os.Getenv("RUSTFS_BUCKET")
	if objectStore == nil || bucket == "" {
		zap.L().Warn("RAG RustFS 配置不可用，旧对象清理本轮跳过")
	}
	for {
		indexes, objects, err := CleanupRAGArtifactsOnce(ctx, db, vectorStore, objectStore, bucket, retention)
		if err != nil && !errors.Is(err, context.Canceled) {
			// 单轮清理失败保留元数据，下个周期可以安全重试。
			zap.L().Warn("RAG 旧产物清理失败", zap.Error(err))
		} else if indexes+objects > 0 {
			zap.L().Info("已清理 RAG 旧产物", zap.Int("indexes", indexes), zap.Int("objects", objects))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}
