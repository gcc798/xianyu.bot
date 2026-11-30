package api

import (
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

	agenttool "github.com/gcc798/xianyu.bot/internal/agent/tool"
	openaiConfig "github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/model/request"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestRAGAPISearchAndAgentToolShareScopeAndEvidence(t *testing.T) {
	dsn := os.Getenv("TEST_PGVECTOR_DSN")
	if dsn == "" {
		t.Skip("TEST_PGVECTOR_DSN is required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, infra.MigratePostgres(t.Context(), db))

	ownerID := uint(time.Now().UnixNano() % 1_000_000_000)
	account := model.Account{OwnerID: ownerID, Label: "RAG API/tool contract", Status: "unconfigured", Enabled: true}
	require.NoError(t, db.Create(&account).Error)
	kb, err := infra.NewRAGKnowledgeStore(db).CreateKnowledgeBase(t.Context(), ownerID, "account", &account.ID, "API/tool contract", "integration", false)
	require.NoError(t, err)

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
		_ = json.NewEncoder(writer).Encode(map[string]any{"object": "list", "data": data, "model": "contract-embedding"})
	}))
	t.Cleanup(embeddingServer.Close)

	build, err := infra.NewRAGKnowledgeStore(db).CreateTextBuild(
		t.Context(), ownerID, kb.ID, "faq", "退货期限", "买家签收后七天内可申请退货。", "pgvector", "contract-embedding", 3,
	)
	require.NoError(t, err)
	vectorStore := infra.NewPGVectorStore(db)
	taskStore := infra.NewRAGTaskStore(db)
	pipeline, err := infra.NewRAGBuildPipeline(db, vectorStore, taskStore, openaiConfig.Embedding{
		BaseURL: embeddingServer.URL, Model: "contract-embedding", Dimensions: 3, BatchSize: 8, TimeoutSeconds: 5,
	})
	require.NoError(t, err)
	claim, err := taskStore.ClaimBuildTask(t.Context(), build.Task.ID, build.Task.DocumentVersionID, "api-tool-contract-worker", time.Minute)
	require.NoError(t, err)
	require.NoError(t, pipeline.ExecuteBuildTask(t.Context(), claim.Task))
	require.NoError(t, taskStore.CompleteBuildTask(t.Context(), build.Task.ID, "api-tool-contract-worker"))

	t.Cleanup(func() {
		index := rag.IndexSpec{ID: build.IndexVersion.ID, Provider: "pgvector", EmbeddingModel: "contract-embedding", Dimensions: 3, Distance: rag.DistanceCosine}
		if err := vectorStore.DeleteIndex(context.WithoutCancel(t.Context()), index); err != nil && !errors.Is(err, rag.ErrIndexNotFound) {
			t.Errorf("清理 API/tool 合约索引: %v", err)
		}
		_ = db.Exec("DELETE FROM rag_retrieval_runs WHERE owner_id = ?", ownerID).Error
		_ = db.Exec("DELETE FROM rag_outbox WHERE aggregate_id = ?", fmt.Sprint(build.Task.ID)).Error
		_ = db.Exec("DELETE FROM rag_build_tasks WHERE id = ?", build.Task.ID).Error
		_ = db.Exec("DELETE FROM rag_chunks WHERE index_version_id = ?", build.IndexVersion.ID).Error
		_ = db.Exec("DELETE FROM rag_index_documents WHERE index_version_id = ?", build.IndexVersion.ID).Error
		_ = db.Exec("DELETE FROM rag_index_versions WHERE id = ?", build.IndexVersion.ID).Error
		_ = db.Exec("DELETE FROM rag_document_versions WHERE id = ?", build.DocumentVersion.ID).Error
		_ = db.Exec("DELETE FROM rag_documents WHERE id = ?", build.Document.ID).Error
		_ = db.Exec("DELETE FROM rag_knowledge_bases WHERE id = ?", kb.ID).Error
		_ = db.Unscoped().Delete(&account).Error
	})

	knowledge := service.NewRAGKnowledge(db, service.RAGKnowledgeSettings{
		Provider: "pgvector", EmbeddingModel: "contract-embedding", Dimensions: 3,
		VectorStore: vectorStore,
		Embedding:   openaiConfig.Embedding{BaseURL: embeddingServer.URL, Model: "contract-embedding", Dimensions: 3, TimeoutSeconds: 5},
	})
	const query = "退货期限"
	gin.SetMode(gin.TestMode)
	apiRecorder := httptest.NewRecorder()
	apiContext, _ := gin.CreateTestContext(apiRecorder)
	apiContext.Request = httptest.NewRequest(http.MethodPost, "/rag/knowledge/search", strings.NewReader(fmt.Sprintf(`{"accountId":%d,"query":%q}`, account.ID, query)))
	apiContext.Request.Header.Set("Content-Type", "application/json")
	apiContext.Set("claims", &request.CustomClaims{BaseClaims: request.BaseClaims{ID: ownerID}})
	NewRAGKnowledgeAPI(knowledge).Search(apiContext)
	require.Equal(t, http.StatusOK, apiRecorder.Code)
	var apiResponse struct {
		Data infra.RAGRetrievalResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(apiRecorder.Body.Bytes(), &apiResponse))

	toolResult, err := agenttool.NewRAGSearch(knowledge.Search).Invoke(
		t.Context(), agenttool.Scope{OwnerID: ownerID}, json.RawMessage(fmt.Sprintf(`{"accountId":%d,"query":%q}`, account.ID, query)),
	)
	require.NoError(t, err)
	var agentResult infra.RAGRetrievalResult
	require.NoError(t, json.Unmarshal([]byte(toolResult), &agentResult))
	require.Equal(t, "ok", apiResponse.Data.Status)
	require.Equal(t, apiResponse.Data.Status, agentResult.Status)
	require.Equal(t, apiResponse.Data.ProfileID, agentResult.ProfileID)
	require.Equal(t, apiResponse.Data.IndexVersionIDs, agentResult.IndexVersionIDs)
	require.Equal(t, apiResponse.Data.Evidence, agentResult.Evidence)
	require.Equal(t, build.IndexVersion.ID, apiResponse.Data.Evidence[0].Source.IndexVersionID)
}
