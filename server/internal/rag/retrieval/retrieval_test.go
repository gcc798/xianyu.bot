package retrieval

import (
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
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

func TestRAGRetrievalProfilesAreImmutableDatabaseSnapshots(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:rag-profiles?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.RAGRetrievalProfile{}))
	store := ragstore.NewRAGRetrievalProfileStore(db)
	baseline := model.RAGRetrievalProfile{ID: "hybrid-v1", Version: "1", RRFConstant: 60}
	require.NoError(t, db.Create(&baseline).Error)

	resolved, err := store.Resolve(t.Context(), "")
	require.NoError(t, err)
	require.Equal(t, baseline.ID, resolved.ID)
	require.Equal(t, baseline.Version, resolved.Version)

	experiment, err := store.Create(t.Context(), model.RAGRetrievalProfile{
		ID: "rewrite-parent-v2", Version: "2", RRFConstant: 42, RewriteQueries: true, ExpandParents: true,
	})
	require.NoError(t, err)
	require.Equal(t, "rewrite-parent-v2", experiment.ID)
	resolved, err = store.Resolve(t.Context(), experiment.ID)
	require.NoError(t, err)
	require.Equal(t, 42.0, resolved.RRFConstant)
	require.True(t, resolved.RewriteQueries)
	require.True(t, resolved.ExpandParents)

	_, err = store.Create(t.Context(), model.RAGRetrievalProfile{ID: experiment.ID, Version: "3", RRFConstant: 60})
	require.Error(t, err, "重复 ID 不得覆盖已记录的历史配置")
	_, err = store.Create(t.Context(), model.RAGRetrievalProfile{ID: "invalid profile", Version: "1", RRFConstant: 60})
	require.ErrorIs(t, err, rag.ErrInvalidRequest)
	_, err = store.Create(t.Context(), model.RAGRetrievalProfile{ID: "invalid-rrf", Version: "1", RRFConstant: math.NaN()})
	require.ErrorIs(t, err, rag.ErrInvalidRequest)
}

func TestRewriteRAGQueries(t *testing.T) {
	require.Equal(t, []string{"请问我的商品什么时候发货？", "我的商品什么时候发货"}, rewriteRAGQueries("请问我的商品什么时候发货？"))
	require.Equal(t, []string{"退款"}, rewriteRAGQueries("退款"))
}

func TestRAGRerankerUsesConfiguredModelAndValidatesIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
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

func TestRankRerankerCandidatesRejectsInvalidOrder(t *testing.T) {
	candidates := map[string]rag.SearchHit{
		"first":  {Document: &schema.Document{ID: "first"}},
		"second": {Document: &schema.Document{ID: "second"}},
	}
	for _, answer := range []string{`not-json`, `[]`, `["first","first"]`, `["first","unknown"]`} {
		_, err := rankRerankerCandidates(answer, candidates, len(candidates))
		require.Error(t, err, "answer=%s", answer)
	}

	ranked, err := rankRerankerCandidates(`["second","first"]`, candidates, len(candidates))
	require.NoError(t, err)
	require.Equal(t, []string{"second", "first"}, []string{ranked[0].Document.ID, ranked[1].Document.ID})
	require.Equal(t, 2.0, ranked[0].Score)
	require.Equal(t, 1.0, ranked[1].Score)
}
