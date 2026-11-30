package infra

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"golang.org/x/sync/errgroup"
)

// BuildTaskExecutor 执行已经获得租约的文档构建 Pipeline。
// Phase 04 注册真实实现前，生产 Worker 不启动构建 Consumer，避免空实现产生虚假成功。
type BuildTaskExecutor func(context.Context, rag.BuildTask) error

// ValidateWorkerSettings 校验 Outbox、心跳和恢复循环不会形成忙轮询或失效租约。
func ValidateWorkerSettings(settings config.Worker) error {
	if settings.HealthPort <= 0 {
		return errors.New("Worker 健康端口必须大于零")
	}
	if settings.BuildConcurrency <= 0 {
		return errors.New("Worker 构建并发数必须大于零")
	}
	if _, err := rag.NewProviderLimiter(settings.ProviderConcurrency); err != nil {
		return fmt.Errorf("校验 Worker Provider 并发配置: %w", err)
	}
	if settings.OutboxPollMilliseconds <= 0 || settings.OutboxBatchSize <= 0 {
		return errors.New("Worker Outbox 轮询间隔和批量必须大于零")
	}
	if settings.LeaseSeconds <= 0 || settings.HeartbeatSeconds <= 0 || settings.RecoveryIntervalSeconds <= 0 {
		return errors.New("Worker 租约、心跳和恢复间隔必须大于零")
	}
	if settings.HeartbeatSeconds >= settings.LeaseSeconds {
		return errors.New("Worker 心跳间隔必须小于租约时长")
	}
	if settings.OutboxMaxBackoffSeconds <= 0 {
		return errors.New("Worker Outbox 最大退避必须大于零")
	}
	return nil
}

// RunOutboxRelay 持续领取待投递事件，并仅在 Publisher Confirm 后标记完成。
// 单次数据库或 Broker 故障只保留事件待重试，不终止 Worker。
func RunOutboxRelay(
	ctx context.Context,
	store *RAGTaskStore,
	broker *RabbitMQ,
	settings config.Worker,
	workerID string,
) error {
	if err := ValidateWorkerSettings(settings); err != nil {
		return err
	}
	if store == nil || broker == nil {
		return errors.New("Outbox Relay 缺少任务存储或 RabbitMQ")
	}
	poll := time.Duration(settings.OutboxPollMilliseconds) * time.Millisecond
	for {
		if _, err := RelayOutboxOnce(ctx, store, broker, settings, workerID); err != nil && !errors.Is(err, context.Canceled) {
			zap.L().Warn("RAG Outbox 投递失败，事件将保留重试", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// RelayOutboxOnce 竞争领取一批事件并逐条等待 Broker Confirm，返回成功落库数量。
func RelayOutboxOnce(
	ctx context.Context,
	store *RAGTaskStore,
	broker *RabbitMQ,
	settings config.Worker,
	workerID string,
) (int, error) {
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	events, err := store.ClaimOutbox(ctx, workerID, settings.OutboxBatchSize, lease)
	if err != nil {
		return 0, err
	}
	published := 0
	var relayErrors []error
	for _, event := range events {
		message := RabbitTaskMessage{
			ID: strconv.FormatInt(event.ID, 10), Type: event.EventType,
			RoutingKey: event.RoutingKey, Body: event.Payload,
		}
		if err := broker.PublishTask(ctx, message); err != nil {
			nextAttemptAt := time.Now().UTC().Add(outboxBackoff(event.AttemptCount, settings.OutboxMaxBackoffSeconds))
			if retryErr := store.RetryOutbox(ctx, event.ID, workerID, nextAttemptAt); retryErr != nil {
				relayErrors = append(relayErrors, errors.Join(err, retryErr))
			} else {
				relayErrors = append(relayErrors, err)
			}
			continue
		}
		if err := store.MarkOutboxPublished(ctx, event.ID, workerID); err != nil {
			// Confirm 后落库失败会在租约到期后重复发布，Consumer 幂等领取保证安全。
			relayErrors = append(relayErrors, err)
			continue
		}
		published++
	}
	return published, errors.Join(relayErrors...)
}

// RunBuildTaskRecovery 定期回收失去心跳的任务租约。
func RunBuildTaskRecovery(ctx context.Context, store *RAGTaskStore, interval time.Duration) error {
	if store == nil {
		return errors.New("任务恢复缺少 RAG 任务存储")
	}
	if interval <= 0 {
		return errors.New("任务恢复间隔必须大于零")
	}
	for {
		recovered, err := store.RecoverExpiredBuildTasks(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			zap.L().Warn("恢复过期 RAG 构建任务失败", zap.Error(err))
		} else if recovered > 0 {
			zap.L().Info("已恢复过期 RAG 构建任务", zap.Int64("count", recovered))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
	}
}

// ConsumeBuildTasks 使用手动 Ack 消费构建任务；调用方必须提供真实 Pipeline Executor。
func ConsumeBuildTasks(
	ctx context.Context,
	store *RAGTaskStore,
	broker *RabbitMQ,
	settings config.Worker,
	workerID string,
	executor BuildTaskExecutor,
) (runErr error) {
	if err := ValidateWorkerSettings(settings); err != nil {
		return err
	}
	if store == nil || broker == nil || executor == nil {
		return errors.New("构建 Consumer 缺少任务存储、RabbitMQ 或 Pipeline Executor")
	}
	consumer, err := broker.OpenBuildConsumer(ctx, "rag-build-"+workerID)
	if err != nil {
		return err
	}
	defer func() {
		runErr = errors.Join(runErr, consumer.Close())
	}()
	group, groupCtx := errgroup.WithContext(ctx)
	for range settings.BuildConcurrency {
		group.Go(func() error {
			for {
				select {
				case <-groupCtx.Done():
					return nil
				case delivery, open := <-consumer.Deliveries:
					if !open {
						return errors.New("RabbitMQ 构建任务投递通道已关闭")
					}
					if err := HandleBuildDelivery(groupCtx, store, broker, settings, workerID, executor, delivery); err != nil {
						return err
					}
				}
			}
		})
	}
	return group.Wait()
}

// HandleBuildDelivery 完成单条消息的幂等领取、心跳、状态落库和 Ack/重试/死信。
func HandleBuildDelivery(
	ctx context.Context,
	store *RAGTaskStore,
	broker *RabbitMQ,
	settings config.Worker,
	workerID string,
	executor BuildTaskExecutor,
	delivery RabbitDelivery,
) (runErr error) {
	ctx = extractTraceContext(ctx, delivery.Headers)
	ctx, span := otel.Tracer("xianyu.bot/worker").Start(ctx, "rag.build_task.consume", trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	defer func() {
		if runErr != nil {
			span.SetStatus(codes.Error, "build task delivery failed")
		}
	}()
	if delivery.Type != rag.BuildTaskEventV1 || strings.TrimSpace(delivery.MessageId) == "" {
		return delivery.Reject(false)
	}
	message, err := rag.DecodeBuildTaskMessage(delivery.Body)
	if err != nil {
		return delivery.Reject(false)
	}
	span.SetAttributes(attribute.Int64("rag.task.id", message.TaskID), attribute.Int64("rag.document_version.id", message.DocumentVersionID))
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	claim, err := store.ClaimBuildTask(ctx, message.TaskID, message.DocumentVersionID, workerID, lease)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return delivery.Nack(false, true)
		}
		if errors.Is(err, rag.ErrInvalidRequest) {
			return delivery.Reject(false)
		}
		return delivery.Nack(false, true)
	}
	switch claim.State {
	case rag.BuildTaskDuplicate:
		return delivery.Ack(false)
	case rag.BuildTaskBusy:
		return republishBuildDelivery(ctx, broker, delivery, RAGRetryShortRoutingKey)
	case rag.BuildTaskClaimed:
		// 继续执行。
	default:
		return delivery.Reject(false)
	}

	executionErr := executeBuildTaskWithHeartbeat(ctx, store, settings, workerID, claim.Task, executor)
	if executionErr == nil {
		if err := store.CompleteBuildTask(ctx, claim.Task.ID, workerID); err != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Ack(false)
	}
	if errors.Is(executionErr, context.Canceled) {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := store.ReleaseBuildTask(releaseCtx, claim.Task.ID, workerID); err != nil && !errors.Is(err, rag.ErrTaskLeaseLost) {
			return errors.Join(executionErr, err)
		}
		return delivery.Nack(false, true)
	}
	if errors.Is(executionErr, rag.ErrTaskCancellationRequested) {
		if _, err := store.FailBuildTask(ctx, claim.Task.ID, workerID, false, "cancelled"); err != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Ack(false)
	}
	if errors.Is(executionErr, rag.ErrTaskLeaseLost) {
		return delivery.Nack(false, true)
	}

	retryable := errors.Is(executionErr, rag.ErrProviderUnavailable)
	errorCode := "pipeline_failed"
	if retryable {
		errorCode = "provider_unavailable"
	}
	failure, err := store.FailBuildTask(ctx, claim.Task.ID, workerID, retryable, errorCode)
	if err != nil {
		return delivery.Nack(false, true)
	}
	if !failure.WillRetry {
		return delivery.Reject(false)
	}
	return republishBuildDelivery(ctx, broker, delivery, retryRoutingKey(failure.Task.AttemptCount))
}

// executeBuildTaskWithHeartbeat 让 Pipeline 与租约续期共享取消原因；任一方失败都会停止另一方。
func executeBuildTaskWithHeartbeat(
	ctx context.Context,
	store *RAGTaskStore,
	settings config.Worker,
	workerID string,
	task rag.BuildTask,
	executor BuildTaskExecutor,
) error {
	taskCtx, cancelTask := context.WithCancelCause(ctx)
	heartbeatInterval := time.Duration(settings.HeartbeatSeconds) * time.Second
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	var heartbeat sync.WaitGroup
	heartbeat.Go(func() {
		for {
			select {
			case <-taskCtx.Done():
				return
			case <-time.After(heartbeatInterval):
				if err := store.HeartbeatBuildTask(taskCtx, task.ID, workerID, lease); err != nil {
					cancelTask(err)
					return
				}
			}
		}
	})
	executionErr := executor(taskCtx, task)
	if executionErr == nil {
		executionErr = context.Cause(taskCtx)
	}
	cancelTask(executionErr)
	heartbeat.Wait()
	return executionErr
}

func republishBuildDelivery(ctx context.Context, broker *RabbitMQ, delivery RabbitDelivery, routingKey string) error {
	if err := broker.PublishTask(ctx, RabbitTaskMessage{
		ID: delivery.MessageId, Type: delivery.Type, RoutingKey: routingKey, Body: delivery.Body,
	}); err != nil {
		return delivery.Nack(false, true)
	}
	return delivery.Ack(false)
}

func retryRoutingKey(attempt int) string {
	switch attempt {
	case 1:
		return RAGRetryShortRoutingKey
	case 2:
		return RAGRetryMediumRoutingKey
	default:
		return RAGRetryLongRoutingKey
	}
}

func outboxBackoff(attempt, maxSeconds int) time.Duration {
	seconds := 1
	for range max(attempt-1, 0) {
		seconds = min(seconds*2, maxSeconds)
	}
	return time.Duration(min(seconds, maxSeconds)) * time.Second
}
