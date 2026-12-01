package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/service"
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
	if err := infra.ValidateWorkerSettings(settings.Worker); err != nil {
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

	broker, err := infra.OpenRabbitMQ(settings.RabbitMQ)
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, broker.Close())
	}()
	if err := broker.DeclareRAGTopology(settings.RabbitMQ); err != nil {
		return err
	}
	hostname, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("读取 Worker 主机名: %w", err)
	}
	workerID := hostname + "-" + uuid.NewString()
	taskStore := infra.NewRAGTaskStore(db)
	pipeline, err := infra.NewRAGBuildPipeline(db, vectorStore, taskStore, settings.Embedding)
	if err != nil {
		return fmt.Errorf("初始化 RAG 构建 Pipeline: %w", err)
	}
	knowledge := service.NewRAGKnowledge(db, service.RAGKnowledgeSettings{
		Provider: settings.Vector.Provider, EmbeddingModel: settings.Embedding.Model, Dimensions: settings.Embedding.Dimensions,
		VectorStore: vectorStore, Embedding: settings.Embedding,
	})

	readiness := func(checkCtx context.Context) error {
		if err := sqlDB.PingContext(checkCtx); err != nil {
			return fmt.Errorf("PostgreSQL 未就绪: %w", err)
		}
		if err := broker.Health(checkCtx); err != nil {
			return err
		}
		return vectorStore.Health(checkCtx)
	}
	workerCtx, cancelWorker := context.WithCancelCause(ctx)
	var background sync.WaitGroup
	background.Go(func() {
		select {
		case fatalErr := <-broker.FatalErrors():
			cancelWorker(fmt.Errorf("RabbitMQ 自动恢复失败: %w", fatalErr))
		case <-workerCtx.Done():
		}
	})
	background.Go(func() {
		if err := infra.RunOutboxRelay(workerCtx, taskStore, broker, settings.Worker, workerID); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG Outbox Relay: %w", err))
		}
	})
	background.Go(func() {
		interval := time.Duration(settings.Worker.RecoveryIntervalSeconds) * time.Second
		if err := infra.RunBuildTaskRecovery(workerCtx, taskStore, interval); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 任务恢复: %w", err))
		}
	})
	background.Go(func() {
		if err := infra.RunRAGArtifactCleanup(workerCtx, db, vectorStore, time.Hour); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 旧产物清理: %w", err))
		}
	})
	background.Go(func() {
		if err := infra.ConsumeBuildTasks(workerCtx, taskStore, broker, settings.Worker, workerID, pipeline.ExecuteBuildTask); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 构建 Consumer: %w", err))
		}
	})
	background.Go(func() {
		executor := func(taskContext context.Context, task model.CustomerReplyTask, message model.Message) (infra.RAGRetrievalResult, error) {
			if rag.RequiresLiveXianyuData(message.Content) {
				return infra.RAGRetrievalResult{AnswerStatus: "requires_live_data", Evidence: []rag.Evidence{}}, nil
			}
			return knowledge.Search(taskContext, task.OwnerID, task.AccountID, task.ProductID, message.Content, 8, 1200)
		}
		if err := infra.ConsumeCustomerReplyTasks(workerCtx, taskStore, broker, settings.Worker, workerID, executor); err != nil {
			cancelWorker(fmt.Errorf("运行客服建议 Consumer: %w", err))
		}
	})
	zap.L().Info("RAG Worker 启动")
	metrics := infra.OperationalMetricsHandler(db, broker, readiness)
	healthErr := infra.RunHealthServer(workerCtx, settings.Worker.HealthPort, readiness, metrics)
	cancelWorker(nil)
	background.Wait()
	if healthErr != nil {
		return healthErr
	}
	if cause := context.Cause(workerCtx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	if err := workerCtx.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}
