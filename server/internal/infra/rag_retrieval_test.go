package infra

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestFuseRAGRanksCombinesDenseAndKeywordOrder(t *testing.T) {
	dense := map[string]rag.SearchHit{
		"dense-first": {Document: &schema.Document{ID: "dense-first", Content: "规则 A"}, Score: 0.9},
		"shared":      {Document: &schema.Document{ID: "shared", Content: "规则 B"}, Score: 0.8},
	}
	keyword := []rag.SearchHit{
		{Document: &schema.Document{ID: "shared", Content: "规则 B"}},
		{Document: &schema.Document{ID: "keyword-only", Content: "规则 C"}},
	}

	result := fuseRAGRanks(dense, keyword)
	require.Len(t, result, 3)
	require.Equal(t, "shared", result[0].Document.ID, "双路召回结果应累积融合分")
	require.Equal(t, "dense-first", result[1].Document.ID)
	require.Equal(t, "keyword-only", result[2].Document.ID)
	require.Greater(t, result[0].Score, result[1].Score)
}

func TestRewriteRAGQueries(t *testing.T) {
	require.Equal(t, []string{"请问我的商品什么时候发货？", "我的商品什么时候发货"}, rewriteRAGQueries("请问我的商品什么时候发货？"))
	require.Equal(t, []string{"退款"}, rewriteRAGQueries("退款"))
}

func TestRAGRerankerUsesConfiguredModelAndValidatesIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, err := writer.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"[\"second\",\"first\"]"},"finish_reason":"stop"}]}`))
		if err != nil {
			t.Errorf("write reranker fixture: %v", err)
		}
	}))
	defer server.Close()
	db, err := gorm.Open(sqlite.Open("file:rag-reranker?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AIModel{}))
	require.NoError(t, db.Create(&model.AIModel{Provider: "openai-compatible", Name: "test", APIKey: "test-key", BaseURL: server.URL,
		Model: "reranker-model", Enabled: true, Priority: 1, MaxOutputTokens: 128, RequestTimeoutSeconds: 5}).Error)
	service := &RAGRetrievalService{db: db}
	candidates := []rag.SearchHit{
		{Document: &schema.Document{ID: "first", Content: "第一条候选"}, Score: 0.9},
		{Document: &schema.Document{ID: "second", Content: "第二条候选"}, Score: 0.8},
	}
	ranked, modelName, err := service.rerankCandidates(t.Context(), "查询", candidates, 1)
	require.NoError(t, err)
	require.Equal(t, "reranker-model", modelName)
	require.Len(t, ranked, 1)
	require.Equal(t, "second", ranked[0].Document.ID)
}
