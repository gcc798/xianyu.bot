package infra

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragcleanup "github.com/gcc798/xianyu.bot/internal/rag/cleanup"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestRAGFileBuildPipeline(t *testing.T) {
	dsn := os.Getenv("TEST_PGVECTOR_DSN")
	rustfsEndpoint := os.Getenv("TEST_RUSTFS_ENDPOINT")
	tikaEndpoint := os.Getenv("TEST_RAG_TIKA_URL")
	if dsn == "" || rustfsEndpoint == "" || tikaEndpoint == "" {
		t.Skip("TEST_PGVECTOR_DSN, TEST_RUSTFS_ENDPOINT and TEST_RAG_TIKA_URL are required")
	}

	t.Setenv("RUSTFS_ENDPOINT", rustfsEndpoint)
	t.Setenv("RUSTFS_ACCESS_KEY", os.Getenv("TEST_RUSTFS_ACCESS_KEY"))
	t.Setenv("RUSTFS_SECRET_KEY", os.Getenv("TEST_RUSTFS_SECRET_KEY"))
	t.Setenv("RAG_TIKA_URL", tikaEndpoint)
	bucket := "ragtest" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	t.Setenv("RUSTFS_BUCKET", bucket)

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, MigratePostgres(t.Context(), db))

	ownerID := uint(time.Now().UnixNano() % 1_000_000_000)
	account := model.Account{OwnerID: ownerID, Label: "RAG file pipeline integration", Status: "unconfigured", Enabled: true}
	require.NoError(t, db.Create(&account).Error)
	knowledge, err := testRAGKnowledgeStore(t, db).CreateKnowledgeBase(t.Context(), ownerID, "account", &account.ID, "File pipeline test", "integration", false)
	require.NoError(t, err)

	objectStore, _ := testRAGObjectStore(t)
	require.NotNil(t, objectStore)
	var builds []ragstore.RAGTextBuild
	vectorStore := NewPGVectorStore(db)
	t.Cleanup(func() {
		for _, build := range builds {
			index := rag.IndexSpec{ID: build.IndexVersion.ID, Provider: pgVectorProvider, EmbeddingModel: "test-embedding", Dimensions: 3, Distance: rag.DistanceCosine}
			if err := vectorStore.DeleteIndex(context.WithoutCancel(t.Context()), index); err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
				t.Errorf("清理 RAG 文件集成索引: %v", err)
			}
			_ = db.Exec(`DELETE FROM rag_outbox WHERE aggregate_id = ?`, fmt.Sprint(build.Task.ID)).Error
			_ = db.Exec(`DELETE FROM rag_build_tasks WHERE id = ?`, build.Task.ID).Error
			_ = db.Exec(`DELETE FROM rag_chunks WHERE index_version_id = ?`, build.IndexVersion.ID).Error
			_ = db.Exec(`DELETE FROM rag_index_documents WHERE index_version_id = ?`, build.IndexVersion.ID).Error
			_ = db.Exec(`DELETE FROM rag_index_versions WHERE id = ?`, build.IndexVersion.ID).Error
			_ = db.Exec(`DELETE FROM rag_document_versions WHERE id = ?`, build.DocumentVersion.ID).Error
			_ = db.Exec(`DELETE FROM rag_documents WHERE id = ?`, build.Document.ID).Error
			if build.DocumentVersion.ObjectKey != "" {
				_ = objectStore.RemoveObject(context.WithoutCancel(t.Context()), bucket, build.DocumentVersion.ObjectKey, minio.RemoveObjectOptions{})
			}
		}
		_ = db.Exec(`DELETE FROM rag_knowledge_bases WHERE id = ?`, knowledge.ID).Error
		_ = db.Unscoped().Delete(&account).Error
		_ = objectStore.RemoveBucket(context.WithoutCancel(t.Context()), bucket)
	})

	embeddingServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			http.Error(writer, "invalid request", http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, 0, len(input.Input))
		for index := range input.Input {
			data = append(data, map[string]any{"object": "embedding", "index": index, "embedding": []float64{1, 0, 0}})
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"object": "list", "data": data, "model": "test-embedding", "usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1},
		})
	}))
	t.Cleanup(embeddingServer.Close)

	content := ragTestDOCX(t)
	store := testRAGKnowledgeStore(t, db)
	contentType := "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	first, err := store.CreateFileBuild(t.Context(), ownerID, knowledge.ID, false, "return-policy.docx", contentType, content, pgVectorProvider, "test-embedding", 3)
	require.NoError(t, err)
	builds = append(builds, first)
	duplicate, err := store.CreateFileBuild(t.Context(), ownerID, knowledge.ID, false, "return-policy.docx", contentType, content, pgVectorProvider, "test-embedding", 3)
	require.NoError(t, err)
	require.Equal(t, first.DocumentVersion.ID, duplicate.DocumentVersion.ID)
	require.Equal(t, first.Task.ID, duplicate.Task.ID)
	require.Equal(t, first.DocumentVersion.ObjectKey, duplicate.DocumentVersion.ObjectKey)

	objects := objectStore.ListObjects(t.Context(), bucket, minio.ListObjectsOptions{Recursive: true})
	objectCount := 0
	for object := range objects {
		require.NoError(t, object.Err)
		objectCount++
	}
	require.Equal(t, 1, objectCount, "重复上传留下的临时对象必须清理")

	taskStore := ragstore.NewRAGTaskStore(db)
	claim, err := taskStore.ClaimBuildTask(t.Context(), first.Task.ID, first.Task.DocumentVersionID, "file-pipeline-test-worker", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.BuildTaskClaimed, claim.State)
	pipeline, err := testRAGBuildPipeline(t, db, vectorStore, taskStore, config.Embedding{
		BaseURL: embeddingServer.URL, Model: "test-embedding", Dimensions: 3, BatchSize: 8, TimeoutSeconds: 5,
	})
	require.NoError(t, err)
	require.NoError(t, pipeline.ExecuteBuildTask(t.Context(), claim.Task))
	require.NoError(t, taskStore.CompleteBuildTask(t.Context(), claim.Task.ID, "file-pipeline-test-worker"))

	var published model.RAGKnowledgeBase
	require.NoError(t, db.Where("id = ? AND owner_id = ?", knowledge.ID, ownerID).First(&published).Error)
	require.Equal(t, first.IndexVersion.ID, published.PublishedIndexVersionID)
	chunks, err := store.PreviewChunks(t.Context(), ownerID, knowledge.ID, first.Document.ID)
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	require.Contains(t, chunks[0].Content, "签收后七天内可以申请退货")
}

func TestRAGOrphanObjectCleanupPreservesMetadataOnRustFSFailure(t *testing.T) {
	dsn := os.Getenv("TEST_PGVECTOR_DSN")
	rustfsEndpoint := os.Getenv("TEST_RUSTFS_ENDPOINT")
	accessKey := os.Getenv("TEST_RUSTFS_ACCESS_KEY")
	secretKey := os.Getenv("TEST_RUSTFS_SECRET_KEY")
	if dsn == "" || rustfsEndpoint == "" || accessKey == "" || secretKey == "" {
		t.Skip("TEST_PGVECTOR_DSN and TEST_RUSTFS_* are required")
	}
	t.Setenv("RUSTFS_ENDPOINT", rustfsEndpoint)
	t.Setenv("RUSTFS_ACCESS_KEY", accessKey)
	t.Setenv("RUSTFS_SECRET_KEY", secretKey)

	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, MigratePostgres(t.Context(), db))

	objectStore, _ := testRAGObjectStore(t)
	require.NotNil(t, objectStore)
	bucket := "ragcleanup" + strings.ReplaceAll(uuid.NewString(), "-", "")[:20]
	require.NoError(t, objectStore.MakeBucket(t.Context(), bucket, minio.MakeBucketOptions{}))
	ownerID := uint(time.Now().UnixNano() % 1_000_000_000)
	knowledge := model.RAGKnowledgeBase{OwnerID: ownerID, Scope: "account", Name: "Cleanup integration", Status: "active"}
	require.NoError(t, db.Create(&knowledge).Error)
	olderThanRetention := time.Now().UTC().Add(-2 * time.Hour)
	deletedAt := gorm.DeletedAt{Time: olderThanRetention, Valid: true}
	document := model.RAGDocument{
		OwnerID: ownerID, KnowledgeBaseID: knowledge.ID, SourceType: "file", Title: "deleted.pdf", SourceURI: "rustfs://test/deleted.pdf",
		Timestamps: model.Timestamps{CreatedAt: olderThanRetention, UpdatedAt: olderThanRetention, DeletedAt: deletedAt},
	}
	require.NoError(t, db.Create(&document).Error)
	objectKey := "rag-cleanup/" + uuid.NewString() + ".pdf"
	_, err = objectStore.PutObject(t.Context(), bucket, objectKey, strings.NewReader("private test content"), -1, minio.PutObjectOptions{})
	require.NoError(t, err)
	version := model.RAGDocumentVersion{
		DocumentID: document.ID, KnowledgeBaseID: knowledge.ID, OwnerID: ownerID,
		ContentSHA256: testRAGDocumentDigest([]byte("private test content")), ContentType: "application/pdf",
		ObjectKey: objectKey, Status: "built", CreatedAt: olderThanRetention,
	}
	require.NoError(t, db.Create(&version).Error)
	vectorStore := NewPGVectorStore(db)
	t.Cleanup(func() {
		_ = objectStore.RemoveObject(context.WithoutCancel(t.Context()), bucket, objectKey, minio.RemoveObjectOptions{})
		_ = objectStore.RemoveBucket(context.WithoutCancel(t.Context()), bucket)
		_ = db.Unscoped().Delete(&model.RAGDocumentVersion{}, version.ID).Error
		_ = db.Unscoped().Delete(&model.RAGDocument{}, document.ID).Error
		_ = db.Unscoped().Delete(&knowledge).Error
	})

	deletedIndexes, deletedObjects, err := ragcleanup.CleanupArtifactsOnce(t.Context(), db, vectorStore, objectStore, "missing-"+bucket, pgVectorProvider, time.Hour)
	require.Error(t, err, "RustFS 删除失败必须保留版本元数据以便下轮重试")
	require.Zero(t, deletedIndexes)
	require.Zero(t, deletedObjects)
	var retainedVersionCount int64
	require.NoError(t, db.Model(&model.RAGDocumentVersion{}).Where("id = ?", version.ID).Count(&retainedVersionCount).Error)
	require.EqualValues(t, 1, retainedVersionCount)

	deletedIndexes, deletedObjects, err = ragcleanup.CleanupArtifactsOnce(t.Context(), db, vectorStore, objectStore, bucket, pgVectorProvider, time.Hour)
	require.NoError(t, err)
	require.Zero(t, deletedIndexes)
	require.Equal(t, 1, deletedObjects)
	var removedVersionCount int64
	require.NoError(t, db.Model(&model.RAGDocumentVersion{}).Where("id = ?", version.ID).Count(&removedVersionCount).Error)
	require.Zero(t, removedVersionCount)
}

func ragTestDOCX(t *testing.T) []byte {
	t.Helper()
	var content bytes.Buffer
	archive := zip.NewWriter(&content)
	files := map[string]string{
		"[Content_Types].xml": `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`,
		"_rels/.rels":         `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`,
		"word/document.xml":   `<?xml version="1.0" encoding="UTF-8"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>退货政策：签收后七天内可以申请退货。保留订单凭证以便核验。</w:t></w:r></w:p><w:sectPr/></w:body></w:document>`,
	}
	for name, value := range files {
		file, err := archive.Create(name)
		require.NoError(t, err)
		_, err = file.Write([]byte(value))
		require.NoError(t, err)
	}
	require.NoError(t, archive.Close())
	return content.Bytes()
}
