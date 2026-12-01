package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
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
	ragbuild "github.com/gcc798/xianyu.bot/internal/rag/build"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestRAGFileUploadRejectsOversizedAndUnsupportedDocuments(t *testing.T) {
	gin.SetMode(gin.TestMode)
	api := NewRAGKnowledgeAPI(nil)

	t.Run("oversized multipart body", func(t *testing.T) {
		const boundary = "rag-upload-security-boundary"
		prefix := fmt.Sprintf("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"oversized.pdf\"\r\nContent-Type: application/pdf\r\n\r\n", boundary)
		body := io.MultiReader(strings.NewReader(prefix), bytes.NewReader(make([]byte, 27<<20)))
		recorder := httptest.NewRecorder()
		apiContext, _ := gin.CreateTestContext(recorder)
		apiContext.Request = httptest.NewRequest(http.MethodPost, "/rag/documents/file", body)
		apiContext.Request.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)

		api.CreateFileDocument(apiContext)

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Body.String(), "超过 25 MiB 限制")
	})

	t.Run("unsupported extension", func(t *testing.T) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, err := writer.CreateFormFile("file", "payload.exe")
		require.NoError(t, err)
		_, err = part.Write([]byte("not an allowed knowledge document"))
		require.NoError(t, err)
		require.NoError(t, writer.WriteField("knowledgeBaseId", "1"))
		require.NoError(t, writer.Close())
		recorder := httptest.NewRecorder()
		apiContext, _ := gin.CreateTestContext(recorder)
		apiContext.Request = httptest.NewRequest(http.MethodPost, "/rag/documents/file", &body)
		apiContext.Request.Header.Set("Content-Type", writer.FormDataContentType())

		api.CreateFileDocument(apiContext)

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Body.String(), "仅支持 PDF、Office")
	})
}

func TestRAGDocumentMutationBindsQueryParameters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	apiContext, _ := gin.CreateTestContext(httptest.NewRecorder())
	apiContext.Request = httptest.NewRequest(http.MethodGet, "/rag/chunks?knowledgeBaseId=12&documentId=34", nil)

	var input request.RAGDocumentMutation
	require.NoError(t, apiContext.ShouldBindQuery(&input))
	require.Equal(t, uint(12), input.KnowledgeBaseID)
	require.Equal(t, uint(34), input.DocumentID)
}

func TestRAGRetrievalProfileCreationIsAdminOnlyAndImmutable(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:rag-profile-api?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.RAGRetrievalProfile{}))
	knowledge, err := service.NewRAGKnowledge(db, service.RAGKnowledgeSettings{})
	require.NoError(t, err)
	api := NewRAGKnowledgeAPI(knowledge)
	gin.SetMode(gin.TestMode)

	call := func(authorityID uint, body string, create bool) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		apiContext, _ := gin.CreateTestContext(recorder)
		apiContext.Request = httptest.NewRequest(http.MethodPost, "/rag/profiles", strings.NewReader(body))
		apiContext.Request.Header.Set("Content-Type", "application/json")
		apiContext.Set("claims", &request.CustomClaims{BaseClaims: request.BaseClaims{ID: 1, AuthorityID: authorityID}})
		if create {
			api.CreateRetrievalProfile(apiContext)
		} else {
			api.ListRetrievalProfiles(apiContext)
		}
		return recorder
	}

	const profileJSON = `{"id":"customer-ablation-v1","version":"1","rrfConstant":42,"rewriteQueries":true}`
	call(9528, profileJSON, true)
	var count int64
	require.NoError(t, db.Model(&model.RAGRetrievalProfile{}).Count(&count).Error)
	require.Zero(t, count, "普通用户不得新增实验策略")

	adminResponse := call(888, profileJSON, true)
	require.Equal(t, http.StatusOK, adminResponse.Code)
	call(888, `{"id":"customer-ablation-v1","version":"2","rrfConstant":60}`, true)
	var profile model.RAGRetrievalProfile
	require.NoError(t, db.First(&profile, "id = ?", "customer-ablation-v1").Error)
	require.Equal(t, "1", profile.Version, "重复 ID 不得覆盖历史快照")
	require.Equal(t, 42.0, profile.RRFConstant)
}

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
	knowledgeStore := ragstore.NewRAGKnowledgeStore(db, nil, "")
	kb, err := knowledgeStore.CreateKnowledgeBase(t.Context(), ownerID, "account", &account.ID, "API/tool contract", "integration", false)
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

	build, err := knowledgeStore.CreateTextBuild(
		t.Context(), ownerID, kb.ID, "faq", "退货期限", "买家签收后七天内可申请退货。", "pgvector", "contract-embedding", 3,
	)
	require.NoError(t, err)
	vectorStore := infra.NewPGVectorStore(db)
	taskStore := ragstore.NewRAGTaskStore(db)
	embeddingSettings := openaiConfig.Embedding{
		BaseURL: embeddingServer.URL, Model: "contract-embedding", Dimensions: 3, BatchSize: 8, TimeoutSeconds: 5,
	}
	embedder, err := infra.NewEmbeddingClient(embeddingSettings)
	require.NoError(t, err)
	pipeline, err := ragbuild.NewBuildPipeline(db, vectorStore, taskStore, embeddingSettings, embedder, nil, "", "")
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

	knowledge, err := service.NewRAGKnowledge(db, service.RAGKnowledgeSettings{
		Provider: "pgvector", EmbeddingModel: "contract-embedding", Dimensions: 3,
		VectorStore: vectorStore, Embedder: embedder, Embedding: embeddingSettings,
	})
	require.NoError(t, err)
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
		Data ragretrieval.RAGRetrievalResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(apiRecorder.Body.Bytes(), &apiResponse))

	toolResult, err := agenttool.NewRAGSearch(knowledge.Search).Invoke(
		t.Context(), agenttool.Scope{OwnerID: ownerID}, json.RawMessage(fmt.Sprintf(`{"accountId":%d,"query":%q}`, account.ID, query)),
	)
	require.NoError(t, err)
	var agentResult ragretrieval.RAGRetrievalResult
	require.NoError(t, json.Unmarshal([]byte(toolResult), &agentResult))
	require.Equal(t, "ok", apiResponse.Data.Status)
	require.Equal(t, "hybrid-v1", apiResponse.Data.ProfileID)
	require.Equal(t, "1", apiResponse.Data.ProfileVersion)
	require.Equal(t, apiResponse.Data.Status, agentResult.Status)
	require.Equal(t, apiResponse.Data.ProfileID, agentResult.ProfileID)
	require.Equal(t, apiResponse.Data.IndexVersionIDs, agentResult.IndexVersionIDs)
	require.Equal(t, apiResponse.Data.Evidence, agentResult.Evidence)
	require.Equal(t, build.IndexVersion.ID, apiResponse.Data.Evidence[0].Source.IndexVersionID)
}
