// Package worker 管理后台任务调度与 Worker 进程生命周期。
package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragcleanup "github.com/gcc798/xianyu.bot/internal/rag/cleanup"
	"github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/minio/minio-go/v7"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// Worker 持有任务调度依赖，但数据库与 Broker 资源仍由 cmd 创建和关闭。
type Worker struct {
	db               *gorm.DB
	taskStore        *store.RAGTaskStore
	broker           *infra.RabbitMQ
	vectorStore      rag.VectorStore
	objectStore      *minio.Client
	objectBucket     string
	vectorProvider   string
	settings         config.Worker
	workerID         string
	buildExecutor    BuildTaskExecutor
	customerExecutor CustomerReplyTaskExecutor
}

// New 使用 cmd 初始化的进程级依赖创建后台任务执行器。
func New(
	db *gorm.DB,
	taskStore *store.RAGTaskStore,
	broker *infra.RabbitMQ,
	vectorStore rag.VectorStore,
	objectStore *minio.Client,
	objectBucket string,
	vectorProvider string,
	settings config.Worker,
	workerID string,
	buildExecutor BuildTaskExecutor,
	customerExecutor CustomerReplyTaskExecutor,
) *Worker {
	return &Worker{
		db: db, taskStore: taskStore, broker: broker, vectorStore: vectorStore,
		objectStore: objectStore, objectBucket: objectBucket, vectorProvider: vectorProvider,
		settings: settings, workerID: workerID,
		buildExecutor: buildExecutor, customerExecutor: customerExecutor,
	}
}

// Run 启动后台循环和健康服务，并等待进程取消或不可恢复的依赖错误。
func (w *Worker) Run(ctx context.Context) error {
	readiness := func(checkCtx context.Context) error {
		sqlDB, err := w.db.DB()
		if err != nil {
			return fmt.Errorf("读取 PostgreSQL 连接池: %w", err)
		}
		if err := sqlDB.PingContext(checkCtx); err != nil {
			return fmt.Errorf("PostgreSQL 未就绪: %w", err)
		}
		if err := w.broker.Health(checkCtx); err != nil {
			return err
		}
		return w.vectorStore.Health(checkCtx)
	}
	workerCtx, cancelWorker := context.WithCancelCause(ctx)
	var background sync.WaitGroup
	background.Go(func() {
		select {
		case fatalErr := <-w.broker.FatalErrors():
			cancelWorker(fmt.Errorf("RabbitMQ 自动恢复失败: %w", fatalErr))
		case <-workerCtx.Done():
		}
	})
	background.Go(func() {
		if err := RunOutboxRelay(workerCtx, w.taskStore, w.broker, w.settings, w.workerID); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG Outbox Relay: %w", err))
		}
	})
	background.Go(func() {
		interval := time.Duration(w.settings.RecoveryIntervalSeconds) * time.Second
		if err := RunBuildTaskRecovery(workerCtx, w.taskStore, interval); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 任务恢复: %w", err))
		}
	})
	background.Go(func() {
		if err := w.runArtifactCleanup(workerCtx); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 旧产物清理: %w", err))
		}
	})
	background.Go(func() {
		if err := ConsumeBuildTasks(workerCtx, w.taskStore, w.broker, w.settings, w.workerID, w.buildExecutor); err != nil {
			cancelWorker(fmt.Errorf("运行 RAG 构建 Consumer: %w", err))
		}
	})
	background.Go(func() {
		if err := ConsumeCustomerReplyTasks(workerCtx, w.taskStore, w.broker, w.settings, w.workerID, w.customerExecutor); err != nil {
			cancelWorker(fmt.Errorf("运行客服建议 Consumer: %w", err))
		}
	})

	zap.L().Info("RAG Worker 启动")
	metrics := infra.OperationalMetricsHandler(w.db, w.broker, RAGQueueNames, readiness, newRAGMetricsCollector(w.db))
	healthErr := infra.RunHealthServer(workerCtx, w.settings.HealthPort, readiness, metrics)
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

func (w *Worker) runArtifactCleanup(ctx context.Context) error {
	const (
		cleanupInterval   = time.Hour
		artifactRetention = 30 * 24 * time.Hour
	)
	for {
		indexes, objects, err := ragcleanup.CleanupArtifactsOnce(
			ctx, w.db, w.vectorStore, w.objectStore, w.objectBucket, w.vectorProvider, artifactRetention,
		)
		if err != nil && !errors.Is(err, context.Canceled) {
			zap.L().Warn("RAG 旧产物清理失败", zap.Error(err))
		} else if indexes+objects > 0 {
			zap.L().Info("已清理 RAG 旧产物", zap.Int("indexes", indexes), zap.Int("objects", objects))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(cleanupInterval):
		}
	}
}
