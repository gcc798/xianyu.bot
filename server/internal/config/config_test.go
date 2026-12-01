package config

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

// TestServerConfigFiles 验证对应测试场景。
func TestServerConfigFiles(t *testing.T) {
	for _, name := range []string{"config.yaml", "config.docker.yaml"} {
		t.Run(name, func(t *testing.T) {
			reader := viper.New()
			reader.SetConfigFile(filepath.Join("..", "..", name))
			require.NoError(t, reader.ReadInConfig())

			var settings Server
			require.NoError(t, reader.Unmarshal(&settings))
			require.NotEmpty(t, settings.Postgres.Host)
			require.NotEmpty(t, settings.Postgres.Database)
			require.NotEmpty(t, settings.Postgres.DSN())
			require.NotEmpty(t, settings.Log.Level)
			require.NotZero(t, settings.HTTP.Port)
			require.Equal(t, 60, settings.MCP.HealthCheckIntervalSeconds)
			require.Positive(t, settings.MCP.CatalogRefreshConcurrency)
			require.NotEmpty(t, settings.RabbitMQ.URL)
			require.Positive(t, settings.RabbitMQ.Prefetch)
			require.Positive(t, settings.RabbitMQ.PublishTimeoutSeconds)
			require.Positive(t, settings.Worker.HealthPort)
			require.Positive(t, settings.Worker.OutboxPollMilliseconds)
			require.Positive(t, settings.Worker.OutboxBatchSize)
			require.Greater(t, settings.Worker.LeaseSeconds, settings.Worker.HeartbeatSeconds)
			require.Positive(t, settings.Worker.RecoveryIntervalSeconds)
			require.Positive(t, settings.Worker.OutboxMaxBackoffSeconds)
			require.NotEmpty(t, settings.Embedding.BaseURL)
			require.NotEmpty(t, settings.Embedding.Model)
			require.Positive(t, settings.Embedding.Dimensions)
			require.Positive(t, settings.Embedding.BatchSize)
		})
	}
}

// TestLoadSensitiveValuesFromEnvironment 验证敏感配置可以脱离仓库文件注入。
func TestLoadSensitiveValuesFromEnvironment(t *testing.T) {
	t.Setenv("XIANYU_CONFIG", filepath.Join("..", "..", "config.yaml"))
	t.Setenv("XIANYU_JWT_SIGNING_KEY", "test-signing-key")
	t.Setenv("XIANYU_POSTGRES_PASSWORD", "test-database-password")
	t.Setenv("XIANYU_RABBITMQ_URL", "amqp://test:test@127.0.0.1:5672/")
	t.Setenv("XIANYU_VECTOR_STORE_PROVIDER", "milvus")
	t.Setenv("XIANYU_MILVUS_ADDRESS", "127.0.0.1:19530")
	t.Setenv("XIANYU_MILVUS_API_KEY", "test-milvus-key")
	t.Setenv("XIANYU_EMBEDDING_BASE_URL", "https://embedding.example/v1")
	t.Setenv("XIANYU_EMBEDDING_API_KEY", "test-embedding-key")
	t.Setenv("XIANYU_EMBEDDING_MODEL", "test-embedding-model")
	t.Setenv("XIANYU_EMBEDDING_DIMENSIONS", "768")
	t.Setenv("RUSTFS_ENDPOINT", "http://rustfs:9000")
	t.Setenv("RUSTFS_ACCESS_KEY", "test-rustfs-access")
	t.Setenv("RUSTFS_SECRET_KEY", "test-rustfs-secret")
	t.Setenv("RUSTFS_BUCKET", "test-bucket")
	t.Setenv("RAG_TIKA_URL", "http://tika:9998")

	settings, err := Load()
	require.NoError(t, err)
	require.Equal(t, "test-signing-key", settings.JWT.SigningKey)
	require.Equal(t, "test-database-password", settings.Postgres.Password)
	require.Equal(t, "amqp://test:test@127.0.0.1:5672/", settings.RabbitMQ.URL)
	require.Equal(t, "milvus", settings.Vector.Provider)
	require.Equal(t, "127.0.0.1:19530", settings.Vector.MilvusAddress)
	require.Equal(t, "test-milvus-key", settings.Vector.MilvusAPIKey)
	require.Equal(t, "https://embedding.example/v1", settings.Embedding.BaseURL)
	require.Equal(t, "test-embedding-key", settings.Embedding.APIKey)
	require.Equal(t, "test-embedding-model", settings.Embedding.Model)
	require.Equal(t, 768, settings.Embedding.Dimensions)
	require.Equal(t, "http://rustfs:9000", settings.ObjectStore.Endpoint)
	require.Equal(t, "test-rustfs-access", settings.ObjectStore.AccessKey)
	require.Equal(t, "test-rustfs-secret", settings.ObjectStore.SecretKey)
	require.Equal(t, "test-bucket", settings.ObjectStore.Bucket)
	require.Equal(t, "http://tika:9998", settings.RAG.TikaURL)
}
