package infra

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragbuild "github.com/gcc798/xianyu.bot/internal/rag/build"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/minio/minio-go/v7"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func testRAGObjectStore(t *testing.T) (*minio.Client, string) {
	t.Helper()
	client, bucket, err := NewObjectStore(config.ObjectStore{
		Endpoint: os.Getenv("RUSTFS_ENDPOINT"), AccessKey: os.Getenv("RUSTFS_ACCESS_KEY"),
		SecretKey: os.Getenv("RUSTFS_SECRET_KEY"), Bucket: os.Getenv("RUSTFS_BUCKET"),
	})
	require.NoError(t, err)
	return client, bucket
}

func testRAGKnowledgeStore(t *testing.T, db *gorm.DB) *ragstore.RAGKnowledgeStore {
	objectStore, bucket := testRAGObjectStore(t)
	return ragstore.NewRAGKnowledgeStore(db, objectStore, bucket)
}

func testRAGBuildPipeline(t *testing.T, db *gorm.DB, vectorStore rag.VectorStore, taskStore *ragstore.RAGTaskStore, settings config.Embedding) (*ragbuild.RAGBuildPipeline, error) {
	t.Helper()
	embedder, err := NewEmbeddingClient(settings)
	if err != nil {
		return nil, err
	}
	objectStore, bucket := testRAGObjectStore(t)
	return ragbuild.NewBuildPipeline(db, vectorStore, taskStore, settings, embedder, objectStore, bucket, os.Getenv("RAG_TIKA_URL"))
}

func testRAGRetrievalService(t *testing.T, db *gorm.DB, vectorStore rag.VectorStore, settings config.Embedding) (*ragretrieval.RAGRetrievalService, error) {
	t.Helper()
	embedder, err := NewEmbeddingClient(settings)
	if err != nil {
		return nil, err
	}
	return ragretrieval.NewRAGRetrievalService(db, vectorStore, settings, embedder)
}

func testRAGDocumentDigest(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}
