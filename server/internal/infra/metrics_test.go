package infra

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestOperationalMetricsHandlerExportsDatabaseAndReadinessFacts(t *testing.T) {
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
		`INSERT INTO rag_outbox (status) VALUES ('pending')`,
		`INSERT INTO rag_retrieval_runs (status) VALUES ('ok')`,
		`INSERT INTO agent_runs (status) VALUES ('completed')`,
		`INSERT INTO agent_run_tools (status) VALUES ('waiting_approval')`,
		`INSERT INTO rag_index_versions (provider, state) VALUES ('pgvector', 'published')`,
	} {
		require.NoError(t, db.Exec(statement).Error)
	}

	handler := OperationalMetricsHandler(db, nil, func(context.Context) error { return nil })
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `xianyu_rag_records{kind="build_task",status="queued"} 2`)
	require.Contains(t, response.Body.String(), `xianyu_rag_records{kind="agent_tool",status="waiting_approval"} 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_index_versions{provider="pgvector",state="published"} 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_dependencies_ready 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_metrics_scrape_success{source="postgres"} 1`)
}

func TestOperationalMetricsHandlerWithPostgresAndRabbitMQ(t *testing.T) {
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	rabbitURL := os.Getenv("TEST_RABBITMQ_URL")
	if dsn == "" || rabbitURL == "" {
		t.Skip("TEST_POSTGRES_DSN and TEST_RABBITMQ_URL are required")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	var databaseName string
	require.NoError(t, db.Raw(`SELECT current_database()`).Scan(&databaseName).Error)
	require.Contains(t, databaseName, "_test_", "集成测试只能使用名称包含 _test_ 的隔离数据库")
	require.NoError(t, MigratePostgres(t.Context(), db))
	brokerSettings := rabbitMQTestSettings(rabbitURL)
	broker, err := OpenRabbitMQ(brokerSettings)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, broker.Close()) })
	require.NoError(t, broker.DeclareRAGTopology(brokerSettings))

	handler := OperationalMetricsHandler(db, broker, func(context.Context) error { return nil })
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, response.Code)
	require.Contains(t, response.Body.String(), `xianyu_rag_metrics_scrape_success{source="postgres"} 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_metrics_scrape_success{source="rabbitmq"} 1`)
	require.Contains(t, response.Body.String(), `xianyu_rag_rabbitmq_queue_messages{queue="xianyu.rag.build"} 0`)
}
