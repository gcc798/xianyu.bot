// Command worker 启动异步任务消费者及其依赖服务。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	ragbuild "github.com/gcc798/xianyu.bot/internal/rag/build"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gcc798/xianyu.bot/internal/worker"
	"github.com/google/uuid"
	_ "go.uber.org/automaxprocs"
	"go.uber.org/zap"
)

// main 启动独立 RAG 后台进程。
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 组装 Worker 共享设施；知识构建 Consumer 在对应 Pipeline 落地后注册到此进程。
func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 1：加载并校验 Worker 配置，启动追踪并建立数据库及向量存储连接。
	settings, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载 Worker 配置: %w", err)
	}
	zap.ReplaceGlobals(infra.Zap(settings.Log))
	shutdownTelemetry, err := infra.InitTelemetry(ctx, "xianyu.bot/worker", settings.Telemetry)
	if err != nil {
		return fmt.Errorf("initialize OpenTelemetry: %w", err)
	}
	defer func() {
		shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, shutdownTelemetry(shutdownContext))
	}()
	if err := worker.ValidateWorkerSettings(settings.Worker); err != nil {
		return fmt.Errorf("校验 Worker 配置: %w", err)
	}
	db := infra.Postgres(settings.Postgres)
	if db == nil {
		return errors.New("Worker 必须配置 PostgreSQL 数据库")
	}
	if err := infra.MigratePostgres(ctx, db); err != nil {
		return fmt.Errorf("迁移 PostgreSQL: %w", err)
	}
	vectorStore, closeVectorStore, err := infra.OpenVectorStore(ctx, settings.Vector, db)
	if err != nil {
		return fmt.Errorf("初始化 VectorStore: %w", err)
	}
	defer func() {
		closeContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		runErr = errors.Join(runErr, closeVectorStore(closeContext))
	}()
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("读取 PostgreSQL 连接池: %w", err)
	}
	defer func() {
		runErr = errors.Join(runErr, sqlDB.Close())
	}()

	// 2：声明消息拓扑并创建本进程租约标识，供任务领取和重试使用。
	broker, err := infra.OpenRabbitMQ(settings.RabbitMQ)
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, broker.Close())
	}()
	if err := worker.DeclareRAGTopology(broker, settings.RabbitMQ); err != nil {
		return err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("读取 Worker 主机名: %w", err)
	}
	workerID := hostname + "-" + uuid.NewString()
	taskStore := ragstore.NewRAGTaskStore(db)
	embedder, err := infra.NewEmbeddingClient(settings.Embedding)
	if err != nil {
		return fmt.Errorf("初始化 Embedding Provider: %w", err)
	}
	objectStore, objectBucket, err := infra.NewObjectStore(settings.ObjectStore)
	if err != nil {
		return fmt.Errorf("初始化 RustFS: %w", err)
	}
	pipeline, err := ragbuild.NewBuildPipeline(db, vectorStore, taskStore, settings.Embedding, embedder, objectStore, objectBucket, settings.RAG.TikaURL)
	if err != nil {
		return fmt.Errorf("初始化 RAG 构建 Pipeline: %w", err)
	}
	knowledge, err := service.NewRAGKnowledge(db, service.RAGKnowledgeSettings{
		Provider: settings.Vector.Provider, EmbeddingModel: settings.Embedding.Model, Dimensions: settings.Embedding.Dimensions,
		VectorStore: vectorStore, Embedding: settings.Embedding, Embedder: embedder,
		ObjectStore: objectStore, ObjectBucket: objectBucket,
	})
	if err != nil {
		return fmt.Errorf("初始化客服知识服务: %w", err)
	}

	// 3：将共享存储、构建 Pipeline 和客服建议执行器交给 Worker 管理其消费生命周期。
	return worker.New(db, taskStore, broker, vectorStore, objectStore, objectBucket, settings.Vector.Provider,
		settings.Worker, workerID, pipeline.ExecuteBuildTask, knowledge.ExecuteCustomerReply).Run(ctx)
}
