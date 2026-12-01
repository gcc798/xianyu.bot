package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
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

// CustomerReplyTaskExecutor 为已授权入站消息生成待人工审核的回复建议。
type CustomerReplyTaskExecutor func(context.Context, model.CustomerReplyTask, model.Message) (retrieval.RAGRetrievalResult, error)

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
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
) error {
	if err := ValidateWorkerSettings(settings); err != nil {
		return err
	}
	if taskStore == nil || broker == nil {
		return errors.New("Outbox Relay 缺少任务存储或 infra.RabbitMQ")
	}
	poll := time.Duration(settings.OutboxPollMilliseconds) * time.Millisecond
	for {
		if _, err := RelayOutboxOnce(ctx, taskStore, broker, settings, workerID); err != nil && !errors.Is(err, context.Canceled) {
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
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
) (int, error) {
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	events, err := taskStore.ClaimOutbox(ctx, workerID, settings.OutboxBatchSize, lease)
	if err != nil {
		return 0, err
	}
	published := 0
	var relayErrors []error
	for _, event := range events {
		publishCtx := infra.ExtractOutboxTraceContext(ctx, event.TraceContext)
		publishCtx, span := otel.Tracer("xianyu.bot/worker").Start(publishCtx, "rag.outbox.publish", trace.WithSpanKind(trace.SpanKindProducer))
		message := infra.RabbitTaskMessage{
			ID: strconv.FormatInt(event.ID, 10), Type: event.EventType, Exchange: taskExchange(event.RoutingKey),
			RoutingKey: event.RoutingKey, Body: event.Payload,
		}
		if err := broker.PublishTask(publishCtx, message); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "outbox publish failed")
			span.End()
			nextAttemptAt := time.Now().UTC().Add(outboxBackoff(event.AttemptCount, settings.OutboxMaxBackoffSeconds))
			if retryErr := taskStore.RetryOutbox(ctx, event.ID, workerID, nextAttemptAt); retryErr != nil {
				relayErrors = append(relayErrors, errors.Join(err, retryErr))
			} else {
				relayErrors = append(relayErrors, err)
			}
			continue
		}
		span.End()
		if err := taskStore.MarkOutboxPublished(ctx, event.ID, workerID); err != nil {
			// Confirm 后落库失败会在租约到期后重复发布，Consumer 幂等领取保证安全。
			relayErrors = append(relayErrors, err)
			continue
		}
		published++
	}
	return published, errors.Join(relayErrors...)
}

// RunBuildTaskRecovery 定期回收失去心跳的任务租约。
func RunBuildTaskRecovery(ctx context.Context, taskStore *ragstore.RAGTaskStore, interval time.Duration) error {
	if taskStore == nil {
		return errors.New("任务恢复缺少 RAG 任务存储")
	}
	if interval <= 0 {
		return errors.New("任务恢复间隔必须大于零")
	}
	for {
		recovered, err := taskStore.RecoverExpiredBuildTasks(ctx)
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
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
	executor BuildTaskExecutor,
) (runErr error) {
	if err := ValidateWorkerSettings(settings); err != nil {
		return err
	}
	if taskStore == nil || broker == nil || executor == nil {
		return errors.New("构建 Consumer 缺少任务存储、infra.RabbitMQ 或 Pipeline Executor")
	}
	consumer, err := broker.OpenConsumer(ctx, rag.RAGBuildQueue, "rag-build-"+workerID, "xianyu-rag-build-consumer")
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
						return errors.New("infra.RabbitMQ 构建任务投递通道已关闭")
					}
					if err := HandleBuildDelivery(groupCtx, taskStore, broker, settings, workerID, executor, delivery); err != nil {
						return err
					}
				}
			}
		})
	}
	return group.Wait()
}

// ConsumeCustomerReplyTasks 以手动 Ack 消费人工审核客服建议任务；执行器不得发送闲鱼消息。
func ConsumeCustomerReplyTasks(
	ctx context.Context,
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
	executor CustomerReplyTaskExecutor,
) (runErr error) {
	if err := ValidateWorkerSettings(settings); err != nil {
		return err
	}
	if taskStore == nil || broker == nil || executor == nil {
		return errors.New("客服建议 Consumer 缺少任务存储、infra.RabbitMQ 或建议执行器")
	}
	consumer, err := broker.OpenConsumer(ctx, rag.RAGCustomerReplyQueue, "rag-customer-reply-"+workerID, "xianyu-rag-customer-reply-consumer")
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, consumer.Close()) }()
	group, groupCtx := errgroup.WithContext(ctx)
	for range settings.BuildConcurrency {
		group.Go(func() error {
			for {
				select {
				case <-groupCtx.Done():
					return nil
				case delivery, open := <-consumer.Deliveries:
					if !open {
						return errors.New("infra.RabbitMQ 客服建议投递通道已关闭")
					}
					if err := HandleCustomerReplyDelivery(groupCtx, taskStore, broker, settings, workerID, executor, delivery); err != nil {
						return err
					}
				}
			}
		})
	}
	return group.Wait()
}

// HandleCustomerReplyDelivery 领取、执行、持久化并 Ack 一条建议任务，全程禁止发送回复。
func HandleCustomerReplyDelivery(
	ctx context.Context,
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
	executor CustomerReplyTaskExecutor,
	delivery infra.RabbitDelivery,
) (runErr error) {
	// 1：恢复消息追踪上下文并校验协议，格式错误的消息直接拒绝且不进入任务执行。
	ctx = infra.ExtractTraceContext(ctx, delivery.Headers)
	ctx, span := otel.Tracer("xianyu.bot/worker").Start(ctx, "customer.reply_task.consume", trace.WithSpanKind(trace.SpanKindConsumer))
	defer span.End()
	defer func() {
		if runErr != nil {
			span.SetStatus(codes.Error, "customer reply task failed")
		}
	}()
	if delivery.Type != rag.CustomerReplyTaskEventV1 || strings.TrimSpace(delivery.MessageId) == "" {
		return delivery.Reject(false)
	}
	message, err := rag.DecodeCustomerReplyTaskMessage(delivery.Body)
	if err != nil {
		return delivery.Reject(false)
	}
	span.SetAttributes(attribute.Int64("customer.task.id", message.TaskID), attribute.Int64("customer.message.id", message.MessageID))
	claim, err := taskStore.ClaimCustomerReplyTask(ctx, message.TaskID, message.MessageID, workerID, time.Duration(settings.LeaseSeconds)*time.Second)
	if err != nil {
		if errors.Is(err, rag.ErrInvalidRequest) {
			return delivery.Reject(false)
		}
		return delivery.Nack(false, true)
	}
	switch claim.State {
	case rag.CustomerReplyTaskDuplicate:
		return delivery.Ack(false)
	case rag.CustomerReplyTaskBusy:
		return republishCustomerReplyDelivery(ctx, broker, delivery)
	case rag.CustomerReplyTaskClaimed:
	default:
		return delivery.Reject(false)
	}
	// 2：领取后加载原始消息，并在执行前确认该建议仍对应会话中的最新消息。
	trigger, err := taskStore.LoadCustomerReplyMessage(ctx, claim.Task)
	if err != nil {
		_, failErr := taskStore.FailCustomerReplyTask(ctx, claim.Task.ID, workerID, "trigger_message_unavailable", false)
		if failErr != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Ack(false)
	}
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	if err := customerReplyIsCurrent(ctx, taskStore, claim.Task, lease); err != nil {
		if errors.Is(err, context.Canceled) {
			releaseContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if releaseErr := taskStore.ReleaseCustomerReplyTask(releaseContext, claim.Task.ID, workerID); releaseErr != nil && !errors.Is(releaseErr, rag.ErrTaskLeaseLost) {
				return errors.Join(err, releaseErr)
			}
			return delivery.Nack(false, true)
		}
		if errors.Is(err, rag.ErrTaskCancellationRequested) || errors.Is(err, rag.ErrTaskLeaseLost) {
			return delivery.Ack(false)
		}
		return delivery.Nack(false, true)
	}
	// 3：执行期间续租；取消和租约丢失不重试，其他执行失败按错误类型决定重试。
	result, executeErr := executeCustomerReplyTaskWithHeartbeat(ctx, taskStore, settings, workerID, claim.Task, func(taskContext context.Context) (retrieval.RAGRetrievalResult, error) {
		return executor(taskContext, claim.Task, trigger)
	})
	if executeErr != nil {
		if errors.Is(executeErr, context.Canceled) && !errors.Is(executeErr, rag.ErrTaskCancellationRequested) {
			releaseContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			if releaseErr := taskStore.ReleaseCustomerReplyTask(releaseContext, claim.Task.ID, workerID); releaseErr != nil && !errors.Is(releaseErr, rag.ErrTaskLeaseLost) {
				return errors.Join(executeErr, releaseErr)
			}
			return delivery.Nack(false, true)
		}
		if errors.Is(executeErr, rag.ErrTaskCancellationRequested) || errors.Is(executeErr, rag.ErrTaskLeaseLost) {
			return delivery.Ack(false)
		}
		retryable := errors.Is(executeErr, rag.ErrProviderUnavailable) || errors.Is(executeErr, context.DeadlineExceeded)
		willRetry, failErr := taskStore.FailCustomerReplyTask(ctx, claim.Task.ID, workerID, customerReplyErrorCode(executeErr), retryable)
		if failErr != nil {
			return delivery.Nack(false, true)
		}
		if !willRetry {
			return delivery.Reject(false)
		}
		return republishCustomerReplyDelivery(ctx, broker, delivery)
	}
	// 4：仅持久化有证据的建议，并在提交前复核会话状态，防止过期结果覆盖新消息。
	status, result := prepareCustomerReplyResult(result)
	resultJSON, err := json.Marshal(result)
	if err != nil {
		_, failErr := taskStore.FailCustomerReplyTask(ctx, claim.Task.ID, workerID, "result_encode_failed", false)
		if failErr != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Reject(false)
	}
	if err := customerReplyIsCurrent(ctx, taskStore, claim.Task, lease); err != nil {
		if errors.Is(err, rag.ErrTaskCancellationRequested) || errors.Is(err, rag.ErrTaskLeaseLost) {
			return delivery.Ack(false)
		}
		return delivery.Nack(false, true)
	}
	if err := taskStore.CompleteCustomerReplyTask(ctx, claim.Task.ID, workerID, status, resultJSON); err != nil {
		if errors.Is(err, rag.ErrTaskCancellationRequested) {
			return delivery.Ack(false)
		}
		return delivery.Nack(false, true)
	}
	return delivery.Ack(false)
}

func prepareCustomerReplyResult(result retrieval.RAGRetrievalResult) (string, retrieval.RAGRetrievalResult) {
	if result.AnswerStatus != "generated" || strings.TrimSpace(result.Answer) == "" || len(result.Evidence) == 0 {
		if result.AnswerStatus == "generated" && len(result.Evidence) == 0 {
			result.AnswerStatus = "insufficient_evidence"
		}
		result.Answer = ""
		return model.CustomerReplyTaskNeedsHuman, result
	}
	return model.CustomerReplyTaskReady, result
}

func executeCustomerReplyTaskWithHeartbeat(
	ctx context.Context,
	taskStore *ragstore.RAGTaskStore,
	settings config.Worker,
	workerID string,
	task model.CustomerReplyTask,
	execute func(context.Context) (retrieval.RAGRetrievalResult, error),
) (retrieval.RAGRetrievalResult, error) {
	taskContext, cancelTask := context.WithCancelCause(ctx)
	defer cancelTask(nil)
	heartbeatInterval := time.Duration(settings.HeartbeatSeconds) * time.Second
	lease := time.Duration(settings.LeaseSeconds) * time.Second
	var result retrieval.RAGRetrievalResult
	var executionErr error
	var heartbeat sync.WaitGroup
	heartbeat.Go(func() {
		for {
			select {
			case <-taskContext.Done():
				return
			case <-time.After(heartbeatInterval):
				if err := taskStore.HeartbeatCustomerReplyTask(taskContext, task.ID, workerID, lease); err != nil {
					cancelTask(err)
					return
				}
			}
		}
	})
	result, executionErr = execute(taskContext)
	if executionErr == nil {
		executionErr = context.Cause(taskContext)
	}
	cancelTask(executionErr)
	heartbeat.Wait()
	return result, executionErr
}

func customerReplyIsCurrent(ctx context.Context, taskStore *ragstore.RAGTaskStore, task model.CustomerReplyTask, lease time.Duration) error {
	if err := taskStore.HeartbeatCustomerReplyTask(ctx, task.ID, task.LeaseOwner, lease); err != nil {
		return err
	}
	var newerCount int64
	if err := taskStore.DB().WithContext(ctx).Model(&model.CustomerReplyTask{}).
		Where("account_id = ? AND session_id = ? AND (message_time > ? OR (message_time = ? AND message_id > ?)) AND status IN ?",
			task.AccountID, task.SessionID, task.MessageTime, task.MessageTime, task.MessageID,
			[]string{model.CustomerReplyTaskPending, model.CustomerReplyTaskRunning, model.CustomerReplyTaskReady, model.CustomerReplyTaskNeedsHuman}).
		Count(&newerCount).Error; err != nil {
		return fmt.Errorf("检查会话最新客服任务: %w", err)
	}
	if newerCount > 0 {
		_ = taskStore.DB().WithContext(ctx).Model(&model.CustomerReplyTask{}).Where("id = ? AND status = ?", task.ID, model.CustomerReplyTaskRunning).
			Updates(map[string]any{"status": model.CustomerReplyTaskCancelled, "cancel_requested": true, "completed_at": time.Now().UTC()}).Error
		return rag.ErrTaskCancellationRequested
	}
	var takeoverCount int64
	if err := taskStore.DB().WithContext(ctx).Model(&model.ConversationTakeover{}).
		Where("owner_id = ? AND account_id = ? AND session_id = ? AND active = TRUE", task.OwnerID, task.AccountID, task.SessionID).
		Count(&takeoverCount).Error; err != nil {
		return fmt.Errorf("检查客服会话人工接管: %w", err)
	}
	if takeoverCount > 0 {
		if err := taskStore.DB().WithContext(ctx).Model(&model.CustomerReplyTask{}).Where("id = ? AND status = ?", task.ID, model.CustomerReplyTaskRunning).
			Updates(map[string]any{"status": model.CustomerReplyTaskCancelled, "cancel_requested": true, "completed_at": time.Now().UTC()}).Error; err != nil {
			return fmt.Errorf("取消人工接管会话建议: %w", err)
		}
		return rag.ErrTaskCancellationRequested
	}
	return nil
}

func customerReplyErrorCode(err error) string {
	if errors.Is(err, rag.ErrProviderUnavailable) {
		return "provider_unavailable"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "provider_timeout"
	}
	return "suggestion_failed"
}

func republishCustomerReplyDelivery(ctx context.Context, broker *infra.RabbitMQ, delivery infra.RabbitDelivery) error {
	if err := broker.PublishTask(ctx, infra.RabbitTaskMessage{
		ID: delivery.MessageId, Type: delivery.Type, Exchange: taskExchange(rag.RAGCustomerReplyRetryRoutingKey),
		RoutingKey: rag.RAGCustomerReplyRetryRoutingKey, Body: delivery.Body,
	}); err != nil {
		return delivery.Nack(false, true)
	}
	return delivery.Ack(false)
}

// HandleBuildDelivery 完成单条消息的幂等领取、心跳、状态落库和 Ack/重试/死信。
func HandleBuildDelivery(
	ctx context.Context,
	taskStore *ragstore.RAGTaskStore,
	broker *infra.RabbitMQ,
	settings config.Worker,
	workerID string,
	executor BuildTaskExecutor,
	delivery infra.RabbitDelivery,
) (runErr error) {
	// 1：提取追踪信息并验证消息类型和载荷，无法解码的消息直接拒绝。
	ctx = infra.ExtractTraceContext(ctx, delivery.Headers)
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
	claim, err := taskStore.ClaimBuildTask(ctx, message.TaskID, message.DocumentVersionID, workerID, lease)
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
		return republishBuildDelivery(ctx, broker, delivery, rag.RAGRetryShortRoutingKey)
	case rag.BuildTaskClaimed:
		// 继续执行。
	default:
		return delivery.Reject(false)
	}

	// 2：执行期间续租；成功先提交任务状态，主动取消时释放租约并重投消息。
	executionErr := executeBuildTaskWithHeartbeat(ctx, taskStore, settings, workerID, claim.Task, executor)
	if executionErr == nil {
		if err := taskStore.CompleteBuildTask(ctx, claim.Task.ID, workerID); err != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Ack(false)
	}
	if errors.Is(executionErr, context.Canceled) {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := taskStore.ReleaseBuildTask(releaseCtx, claim.Task.ID, workerID); err != nil && !errors.Is(err, rag.ErrTaskLeaseLost) {
			return errors.Join(executionErr, err)
		}
		return delivery.Nack(false, true)
	}
	if errors.Is(executionErr, rag.ErrTaskCancellationRequested) {
		if _, err := taskStore.FailBuildTask(ctx, claim.Task.ID, workerID, false, "cancelled"); err != nil {
			return delivery.Nack(false, true)
		}
		return delivery.Ack(false)
	}
	if errors.Is(executionErr, rag.ErrTaskLeaseLost) {
		return delivery.Nack(false, true)
	}

	// 3：记录构建失败及重试策略；达到重试上限的任务拒绝进入死信队列。
	retryable := errors.Is(executionErr, rag.ErrProviderUnavailable)
	errorCode := "pipeline_failed"
	if retryable {
		errorCode = "provider_unavailable"
	}
	failure, err := taskStore.FailBuildTask(ctx, claim.Task.ID, workerID, retryable, errorCode)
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
	taskStore *ragstore.RAGTaskStore,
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
				if err := taskStore.HeartbeatBuildTask(taskCtx, task.ID, workerID, lease); err != nil {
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

func republishBuildDelivery(ctx context.Context, broker *infra.RabbitMQ, delivery infra.RabbitDelivery, routingKey string) error {
	if err := broker.PublishTask(ctx, infra.RabbitTaskMessage{
		ID: delivery.MessageId, Type: delivery.Type, Exchange: taskExchange(routingKey), RoutingKey: routingKey, Body: delivery.Body,
	}); err != nil {
		return delivery.Nack(false, true)
	}
	return delivery.Ack(false)
}

func retryRoutingKey(attempt int) string {
	switch attempt {
	case 1:
		return rag.RAGRetryShortRoutingKey
	case 2:
		return rag.RAGRetryMediumRoutingKey
	default:
		return rag.RAGRetryLongRoutingKey
	}
}

func outboxBackoff(attempt, maxSeconds int) time.Duration {
	seconds := 1
	for range max(attempt-1, 0) {
		seconds = min(seconds*2, maxSeconds)
	}
	return time.Duration(min(seconds, maxSeconds)) * time.Second
}
