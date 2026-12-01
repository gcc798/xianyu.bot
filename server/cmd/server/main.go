// Command server 启动 HTTP API 服务及其后台基础设施。
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gcc798/xianyu.bot/internal/agent"
	agenttool "github.com/gcc798/xianyu.bot/internal/agent/tool"
	"github.com/gcc798/xianyu.bot/internal/api"
	"github.com/gcc798/xianyu.bot/internal/api/router"
	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/infra/mail"
	"github.com/gcc798/xianyu.bot/internal/security"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gcc798/xianyu.bot/internal/xianyu"
	xianyutool "github.com/gcc798/xianyu.bot/internal/xianyu/agenttool"
	_ "go.uber.org/automaxprocs"
	"go.uber.org/zap"
)

// main 启动后端进程。
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 装配并运行后端服务。
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1：加载服务配置并校验 JWT，确保安全配置错误在启动基础设施前失败。
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	jwt, err := security.NewJWT(settings.JWT)
	if err != nil {
		return fmt.Errorf("invalid JWT config: %w", err)
	}

	zap.ReplaceGlobals(infra.Zap(settings.Log))
	shutdownTelemetry, err := infra.InitTelemetry(ctx, "xianyu.bot/server", settings.Telemetry)
	if err != nil {
		return fmt.Errorf("initialize OpenTelemetry: %w", err)
	}
	defer func() {
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(shutdownContext); err != nil {
			zap.L().Error("关闭 OpenTelemetry 失败", zap.Error(err))
		}
	}()
	// 2：初始化数据库迁移和向量存储，并在启动阶段确认检索依赖可用。
	db := infra.Postgres(settings.Postgres)
	if db == nil {
		return fmt.Errorf("PostgreSQL database name is required")
	}
	if err := infra.MigratePostgres(ctx, db); err != nil {
		return fmt.Errorf("migrate PostgreSQL: %w", err)
	}
	vectorStore, closeVectorStore, err := infra.OpenVectorStore(ctx, settings.Vector, db)
	if err != nil {
		return fmt.Errorf("initialize VectorStore: %w", err)
	}
	defer func() {
		closeContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := closeVectorStore(closeContext); err != nil {
			zap.L().Error("关闭 VectorStore 失败", zap.Error(err))
		}
	}()
	if err := vectorStore.Health(ctx); err != nil {
		return fmt.Errorf("VectorStore became unhealthy during startup: %w", err)
	}
	// 3：创建共享存储、模型客户端和业务服务，再初始化需要持久化状态的连接能力。
	mailSender := mail.NewSender(settings.Email)
	objectStore, objectBucket, err := infra.NewObjectStore(settings.ObjectStore)
	if err != nil {
		return fmt.Errorf("initialize RustFS: %w", err)
	}
	embedder, err := infra.NewEmbeddingClient(settings.Embedding)
	if err != nil {
		return fmt.Errorf("initialize Embedding Provider: %w", err)
	}
	var sendMail func(string, string) error
	if settings.Email.To != "" {
		sendMail = func(subject string, body string) error {
			return mailSender.Send(settings.Email.To, subject, body)
		}
	}
	svc, err := service.New(ctx, db, sendMail, service.RAGKnowledgeSettings{
		Provider: settings.Vector.Provider, EmbeddingModel: settings.Embedding.Model, Dimensions: settings.Embedding.Dimensions,
		VectorStore: vectorStore, Embedding: settings.Embedding, Embedder: embedder,
		ObjectStore: objectStore, ObjectBucket: objectBucket,
	})
	if err != nil {
		return fmt.Errorf("initialize services: %w", err)
	}
	if err := agent.Initialize(ctx, db); err != nil {
		return fmt.Errorf("initialize Agent: %w", err)
	}
	if err := xianyu.Initialize(ctx, db, svc.WebSocket); err != nil {
		return fmt.Errorf("initialize Xianyu: %w", err)
	}

	// 4：启动 MCP 与 Telegram 后台能力，注册本地及闲鱼工具并组装 Agent。
	events := agent.NewEventHub(db)
	mcpRegistry := agent.NewMCPRegistry(db)
	if err := mcpRegistry.StartCatalogRefresh(ctx, time.Duration(settings.MCP.CatalogScanIntervalSeconds)*time.Second, settings.MCP.CatalogRefreshConcurrency); err != nil {
		return fmt.Errorf("start MCP catalog refresh: %w", err)
	}
	mcpRegistry.StartHealthChecks(ctx, time.Duration(settings.MCP.HealthCheckIntervalSeconds)*time.Second, settings.MCP.HealthCheckConcurrency)
	mcpRegistry.StartRuntimeCleanup(ctx, time.Duration(settings.MCP.ConnectionSweepIntervalSeconds)*time.Second)
	defer func() {
		closeContext, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = mcpRegistry.CloseRuntimeConnections(closeContext)
	}()
	resources := agent.NewResourceCatalog(db, events, mcpRegistry, objectStore, objectBucket)
	resources.StartTelegramTasks(ctx)
	sessions := agent.NewSession(db)
	aiConfig := agent.NewAIConfig(db, mcpRegistry)
	localTools := agenttool.NewRegistry()
	if err := localTools.Register(agenttool.NewCurrentTime()); err != nil {
		return fmt.Errorf("register current time Agent tool: %w", err)
	}
	if err := localTools.Register(agenttool.NewRAGSearch(svc.RAGKnowledge.Search)); err != nil {
		return fmt.Errorf("register RAG search Agent tool: %w", err)
	}
	if err := xianyutool.Register(localTools, svc.Account, svc.Product, svc.Order, svc.Message, svc.Delivery, svc.ReplyRule, svc.DeliveryRule, svc.BusinessEvent, svc.Relist); err != nil {
		return fmt.Errorf("register Xianyu Agent tools: %w", err)
	}
	runner := agent.NewRunner(ctx, db, mcpRegistry, resources, events, localTools)
	routes := router.New(api.New(svc, jwt, aiConfig, resources, sessions, runner, events))
	// 5：将数据库与向量存储检查纳入就绪探针后启动 HTTP 服务。
	readiness := func(checkCtx context.Context) error {
		if err := db.WithContext(checkCtx).Exec("SELECT 1").Error; err != nil {
			return err
		}
		return vectorStore.Health(checkCtx)
	}
	metrics := infra.OperationalMetricsHandler(db, nil, nil, readiness)
	return infra.RunServer(ctx, routes.Engine(jwt, metrics), settings.HTTP.Port)
}
