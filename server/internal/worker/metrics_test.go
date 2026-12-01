package worker

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestRAGMetricsCollectorPreservesBusinessMetrics(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	for _, statement := range []string{
		`CREATE TABLE rag_build_tasks (status TEXT NOT NULL)`,
		`CREATE TABLE xy_customer_reply_tasks (status TEXT NOT NULL)`,
		`CREATE TABLE rag_outbox (status TEXT NOT NULL)`,
		`CREATE TABLE rag_retrieval_runs (status TEXT NOT NULL)`,
		`CREATE TABLE agent_runs (status TEXT NOT NULL)`,
		`CREATE TABLE agent_run_tools (status TEXT NOT NULL)`,
		`CREATE TABLE rag_index_versions (provider TEXT NOT NULL, state TEXT NOT NULL)`,
		`INSERT INTO rag_build_tasks (status) VALUES ('queued'), ('queued'), ('failed')`,
		`INSERT INTO agent_run_tools (status) VALUES ('waiting_approval')`,
		`INSERT INTO rag_index_versions (provider, state) VALUES ('pgvector', 'published')`,
	} {
		require.NoError(t, db.Exec(statement).Error)
	}
	registry := prometheus.NewRegistry()
	registry.MustRegister(newRAGMetricsCollector(db))
	response := httptest.NewRecorder()
	registryHandler := promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
	registryHandler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `xianyu_rag_records{kind="build_task",status="queued"} 2`)
	require.Contains(t, response.Body.String(), `xianyu_rag_records{kind="agent_tool",status="waiting_approval"} 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_index_versions{provider="pgvector",state="published"} 1`)
}
