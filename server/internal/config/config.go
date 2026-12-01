// Package config 加载并校验服务、存储和外部依赖配置。
package config

import (
	"flag"
	"os"

	"github.com/spf13/viper"
)

// defaultConfigFile 是未显式指定路径时读取的配置文件。
const defaultConfigFile = "config.yaml"

// Server 汇总服务启动所需的全部配置。
type Server struct {
	JWT         JWT         `mapstructure:"jwt" json:"jwt" yaml:"jwt"`                            // JWT 控制登录令牌的签名与有效期。
	Log         Log         `mapstructure:"log" json:"log" yaml:"log"`                            // Log 控制应用日志的级别与输出格式。
	Email       Email       `mapstructure:"email" json:"email" yaml:"email"`                      // Email 配置邮件发送服务器与身份信息。
	HTTP        HTTP        `mapstructure:"http" json:"http" yaml:"http"`                         // HTTP 配置 Web 服务监听参数。
	MCP         MCP         `mapstructure:"mcp" json:"mcp" yaml:"mcp"`                            // MCP 控制目录、健康和连接后台任务。
	Postgres    Postgres    `mapstructure:"postgres" json:"postgres" yaml:"postgres"`             // Postgres 配置业务数据库连接池。
	RabbitMQ    RabbitMQ    `mapstructure:"rabbitmq" json:"rabbitmq" yaml:"rabbitmq"`             // RabbitMQ 配置异步任务消息通道。
	Worker      Worker      `mapstructure:"worker" json:"worker" yaml:"worker"`                   // Worker 配置后台进程健康端口。
	Telemetry   Telemetry   `mapstructure:"telemetry" json:"telemetry" yaml:"telemetry"`          // Telemetry 配置可选 OpenTelemetry 导出。
	Vector      Vector      `mapstructure:"vector-store" json:"vector-store" yaml:"vector-store"` // Vector 配置当前使用的向量库 Provider。
	Embedding   Embedding   `mapstructure:"embedding" json:"embedding" yaml:"embedding"`          // Embedding 固定构建和查询使用的向量模型。
	ObjectStore ObjectStore `mapstructure:"object-store" json:"object-store" yaml:"object-store"` // ObjectStore 配置 RustFS 对象存储连接。
	RAG         RAG         `mapstructure:"rag" json:"rag" yaml:"rag"`                            // RAG 配置文档解析等外部服务。
}

// ObjectStore 描述 RustFS 的连接凭据与默认 Bucket。
type ObjectStore struct {
	Endpoint  string `mapstructure:"endpoint" json:"endpoint" yaml:"endpoint"` // Endpoint 是 RustFS S3 API 的 HTTP(S) 地址。
	AccessKey string `mapstructure:"access-key" json:"-" yaml:"access-key"`    // AccessKey 是 S3 访问凭据。
	SecretKey string `mapstructure:"secret-key" json:"-" yaml:"secret-key"`    // SecretKey 是 S3 密钥。
	Bucket    string `mapstructure:"bucket" json:"bucket" yaml:"bucket"`       // Bucket 是资源和知识文档默认使用的存储桶。
}

// RAG 描述检索增强生成模块使用的外部服务配置。
type RAG struct {
	TikaURL string `mapstructure:"tika-url" json:"tika-url" yaml:"tika-url"` // TikaURL 是文档解析服务地址。
}

// Telemetry 描述当前进程的可选 OpenTelemetry 导出端点。
type Telemetry struct {
	OTLPEndpoint string `mapstructure:"otlp-endpoint" json:"otlp-endpoint" yaml:"otlp-endpoint"` // OTLPEndpoint 是 OTLP/HTTP Collector 地址；为空时禁用导出。
}

// JWT 描述登录令牌的签发策略。
type JWT struct {
	SigningKey  string `mapstructure:"signing-key" json:"signing-key" yaml:"signing-key"`    // SigningKey 是 HMAC 令牌签名密钥。
	ExpiresTime string `mapstructure:"expires-time" json:"expires-time" yaml:"expires-time"` // ExpiresTime 是令牌有效期，支持 Go duration 与天数写法。
	BufferTime  string `mapstructure:"buffer-time" json:"buffer-time" yaml:"buffer-time"`    // BufferTime 是令牌到期前允许刷新的缓冲期。
	Issuer      string `mapstructure:"issuer" json:"issuer" yaml:"issuer"`                   // Issuer 写入令牌签发方声明。
}

// Log 描述 Zap 日志输出策略。
type Log struct {
	Level    string `mapstructure:"level" json:"level" yaml:"level"`             // Level 是最低输出级别。
	Format   string `mapstructure:"format" json:"format" yaml:"format"`          // Format 选择 json 或控制台格式。
	ShowLine bool   `mapstructure:"show-line" json:"show-line" yaml:"show-line"` // ShowLine 决定日志是否记录调用位置。
}

// Email 描述 SMTP 发信配置。
type Email struct {
	To          string `mapstructure:"to" json:"to" yaml:"to"`                               // To 是默认收件人列表，多个地址以逗号分隔。
	From        string `mapstructure:"from" json:"from" yaml:"from"`                         // From 是发件邮箱及认证用户名。
	Host        string `mapstructure:"host" json:"host" yaml:"host"`                         // Host 是 SMTP 服务器主机名。
	Secret      string `mapstructure:"secret" json:"secret" yaml:"secret"`                   // Secret 是 SMTP 认证凭据。
	Nickname    string `mapstructure:"nickname" json:"nickname" yaml:"nickname"`             // Nickname 是邮件中展示的发件人名称。
	Port        int    `mapstructure:"port" json:"port" yaml:"port"`                         // Port 是 SMTP 服务端口。
	IsSSL       bool   `mapstructure:"is-ssl" json:"is-ssl" yaml:"is-ssl"`                   // IsSSL 决定是否直接使用 TLS 连接。
	IsLoginAuth bool   `mapstructure:"is-loginauth" json:"is-loginauth" yaml:"is-loginauth"` // IsLoginAuth 决定是否使用 LOGIN 认证机制。
}

// HTTP 描述 Web 服务监听配置。
type HTTP struct {
	Port int `mapstructure:"port" json:"port" yaml:"port"` // Port 是 HTTP 监听端口。
}

// RabbitMQ 描述异步任务 Broker、消费预取和重试队列策略。
type RabbitMQ struct {
	URL                   string `mapstructure:"url" json:"url" yaml:"url"`                                                                // URL 是 AMQP 连接地址，生产密码必须通过环境变量注入。
	Prefetch              int    `mapstructure:"prefetch" json:"prefetch" yaml:"prefetch"`                                                 // Prefetch 是单个 Consumer 最多持有的未确认消息数。
	PublishTimeoutSeconds int    `mapstructure:"publish-timeout-seconds" json:"publish-timeout-seconds" yaml:"publish-timeout-seconds"`    // PublishTimeoutSeconds 是等待 Publisher Confirm 的最长秒数。
	RetryShortTTLSeconds  int    `mapstructure:"retry-short-ttl-seconds" json:"retry-short-ttl-seconds" yaml:"retry-short-ttl-seconds"`    // RetryShortTTLSeconds 是短暂故障的首次退避秒数。
	RetryMediumTTLSeconds int    `mapstructure:"retry-medium-ttl-seconds" json:"retry-medium-ttl-seconds" yaml:"retry-medium-ttl-seconds"` // RetryMediumTTLSeconds 是持续故障的中档退避秒数。
	RetryLongTTLSeconds   int    `mapstructure:"retry-long-ttl-seconds" json:"retry-long-ttl-seconds" yaml:"retry-long-ttl-seconds"`       // RetryLongTTLSeconds 是接近重试上限时的长档退避秒数。
}

// Worker 描述独立后台进程的运行、Outbox 和任务租约参数。
type Worker struct {
	HealthPort              int            `mapstructure:"health-port" json:"health-port" yaml:"health-port"`                                              // HealthPort 是 Worker 存活和就绪探针端口。
	BuildConcurrency        int            `mapstructure:"build-concurrency" json:"build-concurrency" yaml:"build-concurrency"`                            // BuildConcurrency 是单个 Worker 同时执行的文档构建任务上限。
	ProviderConcurrency     map[string]int `mapstructure:"provider-concurrency" json:"provider-concurrency" yaml:"provider-concurrency"`                   // ProviderConcurrency 按 Provider 名称限制单实例并发调用数。
	OutboxPollMilliseconds  int            `mapstructure:"outbox-poll-milliseconds" json:"outbox-poll-milliseconds" yaml:"outbox-poll-milliseconds"`       // OutboxPollMilliseconds 是无待投递事件时的轮询间隔。
	OutboxBatchSize         int            `mapstructure:"outbox-batch-size" json:"outbox-batch-size" yaml:"outbox-batch-size"`                            // OutboxBatchSize 是一次竞争领取的事件上限。
	LeaseSeconds            int            `mapstructure:"lease-seconds" json:"lease-seconds" yaml:"lease-seconds"`                                        // LeaseSeconds 是任务和 Outbox 单次租约秒数。
	HeartbeatSeconds        int            `mapstructure:"heartbeat-seconds" json:"heartbeat-seconds" yaml:"heartbeat-seconds"`                            // HeartbeatSeconds 是运行任务续租间隔，必须小于租约。
	RecoveryIntervalSeconds int            `mapstructure:"recovery-interval-seconds" json:"recovery-interval-seconds" yaml:"recovery-interval-seconds"`    // RecoveryIntervalSeconds 是扫描过期任务租约的间隔。
	OutboxMaxBackoffSeconds int            `mapstructure:"outbox-max-backoff-seconds" json:"outbox-max-backoff-seconds" yaml:"outbox-max-backoff-seconds"` // OutboxMaxBackoffSeconds 限制发布失败退避上限。
}

// Vector 描述向量库选择和可选 Milvus 连接；pgvector 复用 PostgreSQL 配置。
type Vector struct {
	Provider      string `mapstructure:"provider" json:"provider" yaml:"provider"`                   // Provider 是 pgvector 或 milvus。
	MilvusAddress string `mapstructure:"milvus-address" json:"milvus-address" yaml:"milvus-address"` // MilvusAddress 是启用 Milvus 时的 gRPC 地址。
	MilvusAPIKey  string `mapstructure:"milvus-api-key" json:"milvus-api-key" yaml:"milvus-api-key"` // MilvusAPIKey 仅通过环境变量注入，空值表示无认证内网实例。
}

// Embedding 描述 Worker 调用 OpenAI-compatible 向量服务的固定模型配置。
type Embedding struct {
	BaseURL        string `mapstructure:"base-url" json:"base-url" yaml:"base-url"`                      // BaseURL 是 Embedding API 地址。
	APIKey         string `mapstructure:"api-key" json:"-" yaml:"api-key"`                               // APIKey 是模型服务凭据，不序列化暴露。
	Model          string `mapstructure:"model" json:"model" yaml:"model"`                               // Model 是固定的 Embedding 模型名。
	Dimensions     int    `mapstructure:"dimensions" json:"dimensions" yaml:"dimensions"`                // Dimensions 是输出向量维度。
	BatchSize      int    `mapstructure:"batch-size" json:"batch-size" yaml:"batch-size"`                // BatchSize 是单次向量化文本数量。
	TimeoutSeconds int    `mapstructure:"timeout-seconds" json:"timeout-seconds" yaml:"timeout-seconds"` // TimeoutSeconds 限制单次 API 调用时长。
}

// MCP 描述 MCP 后台刷新、健康检查和连接回收节奏。
type MCP struct {
	CatalogScanIntervalSeconds     int `mapstructure:"catalog-scan-interval-seconds" json:"catalog-scan-interval-seconds" yaml:"catalog-scan-interval-seconds"`             // CatalogScanIntervalSeconds 是目录过期扫描周期。
	CatalogRefreshConcurrency      int `mapstructure:"catalog-refresh-concurrency" json:"catalog-refresh-concurrency" yaml:"catalog-refresh-concurrency"`                   // CatalogRefreshConcurrency 是并发刷新目录的服务数。
	HealthCheckIntervalSeconds     int `mapstructure:"health-check-interval-seconds" json:"health-check-interval-seconds" yaml:"health-check-interval-seconds"`             // HealthCheckIntervalSeconds 是健康探测周期。
	HealthCheckConcurrency         int `mapstructure:"health-check-concurrency" json:"health-check-concurrency" yaml:"health-check-concurrency"`                            // HealthCheckConcurrency 是并发健康探测服务数。
	ConnectionSweepIntervalSeconds int `mapstructure:"connection-sweep-interval-seconds" json:"connection-sweep-interval-seconds" yaml:"connection-sweep-interval-seconds"` // ConnectionSweepIntervalSeconds 是执行连接回收扫描周期。
}

// Postgres 描述 PostgreSQL 连接与连接池配置。
type Postgres struct {
	Host            string `mapstructure:"host" json:"host" yaml:"host"`                                        // Host 是数据库主机名。
	Port            string `mapstructure:"port" json:"port" yaml:"port"`                                        // Port 是数据库端口。
	Database        string `mapstructure:"database" json:"database" yaml:"database"`                            // Database 是业务数据库名称。
	Username        string `mapstructure:"username" json:"username" yaml:"username"`                            // Username 是数据库登录用户。
	Password        string `mapstructure:"password" json:"password" yaml:"password"`                            // Password 是数据库登录密码。
	Parameters      string `mapstructure:"parameters" json:"parameters" yaml:"parameters"`                      // Parameters 是附加到 DSN 的 PostgreSQL 参数。
	LogLevel        string `mapstructure:"log-level" json:"log-level" yaml:"log-level"`                         // LogLevel 是 GORM 的 SQL 日志级别。
	MaxIdleConns    int    `mapstructure:"max-idle-conns" json:"max-idle-conns" yaml:"max-idle-conns"`          // MaxIdleConns 是连接池最大空闲连接数。
	MaxOpenConns    int    `mapstructure:"max-open-conns" json:"max-open-conns" yaml:"max-open-conns"`          // MaxOpenConns 是连接池最大连接数。
	ConnMaxLifetime int    `mapstructure:"conn-max-lifetime" json:"conn-max-lifetime" yaml:"conn-max-lifetime"` // ConnMaxLifetime 是连接最大存活秒数。
}

// DSN 生成供 PostgreSQL 驱动使用的连接字符串。
func (p Postgres) DSN() string {
	return "host=" + p.Host + " user=" + p.Username + " password=" + p.Password + " dbname=" + p.Database + " port=" + p.Port + " " + p.Parameters
}

// Load 从命令行、环境变量或默认路径加载服务配置。
func Load() (Server, error) {
	v := viper.New()
	v.SetConfigFile(configPath())
	v.SetConfigType("yaml")
	if err := v.BindEnv("jwt.signing-key", "XIANYU_JWT_SIGNING_KEY"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("postgres.password", "XIANYU_POSTGRES_PASSWORD"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("rabbitmq.url", "XIANYU_RABBITMQ_URL"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("vector-store.milvus-api-key", "XIANYU_MILVUS_API_KEY"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("vector-store.provider", "XIANYU_VECTOR_STORE_PROVIDER"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("vector-store.milvus-address", "XIANYU_MILVUS_ADDRESS"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("embedding.base-url", "XIANYU_EMBEDDING_BASE_URL"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("embedding.api-key", "XIANYU_EMBEDDING_API_KEY"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("embedding.model", "XIANYU_EMBEDDING_MODEL"); err != nil {
		return Server{}, err
	}
	if err := v.BindEnv("embedding.dimensions", "XIANYU_EMBEDDING_DIMENSIONS"); err != nil {
		return Server{}, err
	}
	for key, environment := range map[string]string{
		"object-store.endpoint": "RUSTFS_ENDPOINT", "object-store.access-key": "RUSTFS_ACCESS_KEY",
		"object-store.secret-key": "RUSTFS_SECRET_KEY", "object-store.bucket": "RUSTFS_BUCKET",
		"rag.tika-url": "RAG_TIKA_URL",
	} {
		if err := v.BindEnv(key, environment); err != nil {
			return Server{}, err
		}
	}
	if err := v.BindEnv("telemetry.otlp-endpoint", "XIANYU_OTEL_EXPORTER_OTLP_ENDPOINT"); err != nil {
		return Server{}, err
	}
	if err := v.ReadInConfig(); err != nil {
		return Server{}, err
	}
	var settings Server
	if err := v.Unmarshal(&settings); err != nil {
		return Server{}, err
	}
	return settings, nil
}

// configPath 按命令行、环境变量、默认值的顺序选择配置路径。
func configPath() string {
	var path string
	flag.StringVar(&path, "c", "", "choose config file")
	flag.Parse()
	if path != "" {
		return path
	}
	if path = os.Getenv("XIANYU_CONFIG"); path != "" {
		return path
	}
	return defaultConfigFile
}
