package infra

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestMilvusKnowledgeBuildAndRetrieval(t *testing.T) {
	dsn, address := os.Getenv("TEST_PGVECTOR_DSN"), os.Getenv("TEST_MILVUS_ADDRESS")
	if dsn == "" || address == "" {
		t.Skip("TEST_PGVECTOR_DSN and TEST_MILVUS_ADDRESS are required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, MigratePostgres(t.Context(), db))

	embeddingServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var input struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(request.Body).Decode(&input); err != nil {
			http.Error(writer, "invalid embedding request", http.StatusBadRequest)
			return
		}
		data := make([]map[string]any, 0, len(input.Input))
		for index := range input.Input {
			data = append(data, map[string]any{"object": "embedding", "index": index, "embedding": []float64{1, 0, 0}})
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode(map[string]any{
			"object": "list", "data": data, "model": "milvus-e2e-embedding",
			"usage": map[string]int{"prompt_tokens": len(input.Input), "total_tokens": len(input.Input)},
		})
	}))
	t.Cleanup(embeddingServer.Close)

	vectorStore, closeVectorStore, err := OpenVectorStore(t.Context(), config.Vector{
		Provider: milvusProvider, MilvusAddress: address, MilvusAPIKey: os.Getenv("TEST_MILVUS_API_KEY"),
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, closeVectorStore(context.WithoutCancel(t.Context()))) })

	ownerID := uint(time.Now().UnixNano() % 1_000_000_000)
	account := model.Account{OwnerID: ownerID, Label: "Milvus RAG E2E", Status: "unconfigured", Enabled: true}
	require.NoError(t, db.Create(&account).Error)
	knowledgeStore := testRAGKnowledgeStore(t, db)
	kb, err := knowledgeStore.CreateKnowledgeBase(t.Context(), ownerID, "account", &account.ID, "Milvus pipeline", "isolated E2E", false)
	require.NoError(t, err)
	var build ragstore.RAGTextBuild
	t.Cleanup(func() {
		if build.IndexVersion.ID != "" {
			index := rag.IndexSpec{ID: build.IndexVersion.ID, Provider: milvusProvider, EmbeddingModel: "milvus-e2e-embedding", Dimensions: 3, Distance: rag.DistanceCosine}
			if err := vectorStore.DeleteIndex(context.WithoutCancel(t.Context()), index); err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
				t.Errorf("清理 Milvus E2E 索引: %v", err)
			}
			require.NoError(t, db.Exec("DELETE FROM rag_retrieval_runs WHERE owner_id = ?", ownerID).Error)
			require.NoError(t, db.Exec("DELETE FROM rag_chunks WHERE index_version_id = ?", build.IndexVersion.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM rag_index_documents WHERE index_version_id = ?", build.IndexVersion.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM rag_index_versions WHERE id = ?", build.IndexVersion.ID).Error)
		}
		if build.Task.ID != 0 {
			require.NoError(t, db.Exec("DELETE FROM rag_outbox WHERE aggregate_id = ?", strconv.FormatInt(build.Task.ID, 10)).Error)
			require.NoError(t, db.Exec("DELETE FROM rag_build_tasks WHERE id = ?", build.Task.ID).Error)
		}
		if build.DocumentVersion.ID != 0 {
			require.NoError(t, db.Exec("DELETE FROM rag_document_versions WHERE id = ?", build.DocumentVersion.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM rag_documents WHERE id = ?", build.Document.ID).Error)
		}
		if kb.ID != 0 {
			require.NoError(t, db.Exec("DELETE FROM rag_knowledge_bases WHERE id = ?", kb.ID).Error)
		}
		require.NoError(t, db.Unscoped().Delete(&account).Error)
	})
	build, err = knowledgeStore.CreateTextBuild(t.Context(), ownerID, kb.ID, "faq", "退货规则", "买家签收后七天内可申请退货。", milvusProvider, "milvus-e2e-embedding", 3)
	require.NoError(t, err)
	taskStore := ragstore.NewRAGTaskStore(db)
	claim, err := taskStore.ClaimBuildTask(t.Context(), build.Task.ID, build.Task.DocumentVersionID, "milvus-e2e-worker", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.BuildTaskClaimed, claim.State)
	pipeline, err := testRAGBuildPipeline(t, db, vectorStore, taskStore, config.Embedding{
		BaseURL: embeddingServer.URL, Model: "milvus-e2e-embedding", Dimensions: 3, BatchSize: 8, TimeoutSeconds: 5,
	})
	require.NoError(t, err)
	require.NoError(t, pipeline.ExecuteBuildTask(t.Context(), claim.Task))
	require.NoError(t, taskStore.CompleteBuildTask(t.Context(), claim.Task.ID, "milvus-e2e-worker"))

	retrieval, err := testRAGRetrievalService(t, db, vectorStore, config.Embedding{
		BaseURL: embeddingServer.URL, Model: "milvus-e2e-embedding", Dimensions: 3, TimeoutSeconds: 5,
	})
	require.NoError(t, err)
	result, err := retrieval.RankForEvaluation(t.Context(), ragretrieval.RAGRetrievalRequest{
		OwnerID: ownerID, AccountID: account.ID, Query: "退货期限是多少", TopK: 5, TokenBudget: 200,
	})
	require.NoError(t, err)
	require.Equal(t, "ok", result.Status)
	require.Len(t, result.Evidence, 1)
	require.Contains(t, result.Evidence[0].Content, "七天内可申请退货")
	require.Equal(t, build.IndexVersion.ID, result.Evidence[0].Source.IndexVersionID)
}
