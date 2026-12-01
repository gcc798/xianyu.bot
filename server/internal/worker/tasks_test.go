package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestValidateWorkerSettings(t *testing.T) {
	settings := workerTestSettings()
	require.NoError(t, ValidateWorkerSettings(settings))

	settings.HeartbeatSeconds = settings.LeaseSeconds
	require.EqualError(t, ValidateWorkerSettings(settings), "Worker 心跳间隔必须小于租约时长")
}

func TestOutboxBackoffUsesExponentialCap(t *testing.T) {
	require.Equal(t, time.Second, outboxBackoff(1, 30))
	require.Equal(t, 2*time.Second, outboxBackoff(2, 30))
	require.Equal(t, 30*time.Second, outboxBackoff(10, 30))
}

func TestRetryRoutingKey(t *testing.T) {
	require.Equal(t, rag.RAGRetryShortRoutingKey, retryRoutingKey(1))
	require.Equal(t, rag.RAGRetryMediumRoutingKey, retryRoutingKey(2))
	require.Equal(t, rag.RAGRetryLongRoutingKey, retryRoutingKey(3))
}

func TestDeclareRAGTopologyRejectsInvalidRetryTTL(t *testing.T) {
	settings := workerRabbitSettings("amqp://guest:guest@127.0.0.1:5672/")
	settings.RetryMediumTTLSeconds = settings.RetryShortTTLSeconds
	require.EqualError(t, DeclareRAGTopology(nil, settings), "RabbitMQ 重试 TTL 必须按短、中、长递增")
}

func TestCustomerReplyResultRequiresEvidenceBeforeReady(t *testing.T) {
	status, result := prepareCustomerReplyResult(retrieval.RAGRetrievalResult{
		AnswerStatus: "generated", Answer: "无来源建议",
	})
	require.Equal(t, model.CustomerReplyTaskNeedsHuman, status)
	require.Equal(t, "insufficient_evidence", result.AnswerStatus)
	require.Empty(t, result.Answer)

	status, result = prepareCustomerReplyResult(retrieval.RAGRetrievalResult{
		AnswerStatus: "generated", Answer: "已核验建议", Evidence: []rag.Evidence{{ChunkID: "chunk-1"}},
	})
	require.Equal(t, model.CustomerReplyTaskReady, status)
	require.Equal(t, "已核验建议", result.Answer)
}

func TestRAGTaskOutboxConsumerAndLeaseRecovery(t *testing.T) {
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
	require.NoError(t, infra.MigratePostgres(t.Context(), db))
	var databaseName string
	require.NoError(t, db.Raw(`SELECT current_database()`).Scan(&databaseName).Error)
	require.Contains(t, databaseName, "_test_", "集成测试只能清理名称包含 _test_ 的隔离数据库")
	require.NoError(t, db.Exec(`TRUNCATE rag_outbox, rag_build_tasks RESTART IDENTITY`).Error)

	brokerSettings := workerRabbitSettings(rabbitURL)
	brokerSettings.RetryShortTTLSeconds = 1
	brokerSettings.RetryMediumTTLSeconds = 2
	brokerSettings.RetryLongTTLSeconds = 3
	broker, err := infra.OpenRabbitMQ(brokerSettings)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, broker.Close()) })
	require.NoError(t, DeclareRAGTopology(broker, brokerSettings))
	for _, queue := range []string{
		rag.RAGBuildQueue, "xianyu.rag.build.retry.short", "xianyu.rag.build.retry.medium",
		"xianyu.rag.build.retry.long", "xianyu.rag.build.dead",
	} {
		require.NoError(t, broker.PurgeQueue(queue))
	}

	taskStore := ragstore.NewRAGTaskStore(db)
	request := rag.CreateBuildTaskRequest{
		OwnerID: 7, DocumentVersionID: 101, IndexVersionID: "index-" + uuid.NewString(), PipelineVersion: "pipeline-v1",
		IdempotencyKey: "integration-" + uuid.NewString(), MaxAttempts: 3,
	}
	rollbackKey := "rollback-" + uuid.NewString()
	rollbackErr := errors.New("rollback integration transaction")
	err = db.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		rollbackRequest := request
		rollbackRequest.IdempotencyKey = rollbackKey
		_, _, createErr := ragstore.NewRAGTaskStore(tx).CreateBuildTask(t.Context(), rollbackRequest)
		require.NoError(t, createErr)
		return rollbackErr
	})
	require.ErrorIs(t, err, rollbackErr)
	var rollbackTaskCount, rollbackOutboxCount int64
	require.NoError(t, db.Raw(`SELECT count(*) FROM rag_build_tasks WHERE idempotency_key = ?`, rollbackKey).Scan(&rollbackTaskCount).Error)
	require.NoError(t, db.Raw(`SELECT count(*) FROM rag_outbox WHERE idempotency_key LIKE ?`, "build-task:%").Scan(&rollbackOutboxCount).Error)
	require.Zero(t, rollbackTaskCount)
	require.Zero(t, rollbackOutboxCount)

	task, created, err := taskStore.CreateBuildTask(t.Context(), request)
	require.NoError(t, err)
	require.True(t, created)
	duplicate, created, err := taskStore.CreateBuildTask(t.Context(), request)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, task.ID, duplicate.ID)
	conflictRequest := request
	conflictRequest.DocumentVersionID++
	_, _, err = taskStore.CreateBuildTask(t.Context(), conflictRequest)
	require.ErrorIs(t, err, rag.ErrInvalidRequest)

	settings := workerTestSettings()
	published, err := RelayOutboxOnce(t.Context(), taskStore, &infra.RabbitMQ{}, settings, "relay-unavailable")
	require.Error(t, err)
	require.Equal(t, 0, published)
	require.Eventually(t, func() bool {
		published, relayErr := RelayOutboxOnce(t.Context(), taskStore, broker, settings, "relay-1")
		return relayErr == nil && published == 1
	}, 3*time.Second, 50*time.Millisecond, "Broker 恢复后 Outbox 应重新投递")

	consumer, err := broker.OpenConsumer(t.Context(), rag.RAGBuildQueue, "integration-"+uuid.NewString(), "worker-test-build")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, consumer.Close()) })
	delivery := receiveWorkerDelivery(t, consumer.Deliveries)
	var executions atomic.Int64
	executor := func(context.Context, rag.BuildTask) error {
		executions.Add(1)
		return nil
	}
	require.NoError(t, HandleBuildDelivery(t.Context(), taskStore, broker, settings, "consumer-1", executor, delivery))
	completed, err := taskStore.GetBuildTask(t.Context(), task.ID)
	require.NoError(t, err)
	require.Equal(t, rag.BuildSucceeded, completed.Status)
	require.Equal(t, int64(1), executions.Load())
	_, err = taskStore.GetOwnedBuildTask(t.Context(), 8, task.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)

	require.NoError(t, broker.PublishTask(t.Context(), infra.RabbitTaskMessage{
		ID: strconv.FormatInt(task.ID, 10), Type: rag.BuildTaskEventV1, Exchange: rag.RAGTaskExchange,
		RoutingKey: rag.RAGBuildRoutingKey, Body: delivery.Body,
	}))
	redelivery := receiveWorkerDelivery(t, consumer.Deliveries)
	require.NoError(t, HandleBuildDelivery(t.Context(), taskStore, broker, settings, "consumer-2", executor, redelivery))
	require.Equal(t, int64(1), executions.Load(), "终态任务的重复消息不得再次执行 Pipeline")

	retryRequest := request
	retryRequest.DocumentVersionID = 103
	retryRequest.IdempotencyKey = "retry-" + uuid.NewString()
	retryRequest.MaxAttempts = 2
	retryTask, _, err := taskStore.CreateBuildTask(t.Context(), retryRequest)
	require.NoError(t, err)
	published, err = RelayOutboxOnce(t.Context(), taskStore, broker, settings, "relay-2")
	require.NoError(t, err)
	require.Equal(t, 1, published)
	firstAttempt := receiveWorkerDelivery(t, consumer.Deliveries)
	var retryExecutions atomic.Int64
	retryExecutor := func(context.Context, rag.BuildTask) error {
		if retryExecutions.Add(1) == 1 {
			return rag.ErrProviderUnavailable
		}
		return nil
	}
	require.NoError(t, HandleBuildDelivery(t.Context(), taskStore, broker, settings, "consumer-retry", retryExecutor, firstAttempt))
	secondAttempt := receiveWorkerDelivery(t, consumer.Deliveries)
	require.NoError(t, HandleBuildDelivery(t.Context(), taskStore, broker, settings, "consumer-retry", retryExecutor, secondAttempt))
	retriedTask, err := taskStore.GetBuildTask(t.Context(), retryTask.ID)
	require.NoError(t, err)
	require.Equal(t, rag.BuildSucceeded, retriedTask.Status)
	require.Equal(t, int64(2), retryExecutions.Load())

	deadRequest := request
	deadRequest.DocumentVersionID = 104
	deadRequest.IdempotencyKey = "dead-" + uuid.NewString()
	deadRequest.MaxAttempts = 1
	deadTask, _, err := taskStore.CreateBuildTask(t.Context(), deadRequest)
	require.NoError(t, err)
	published, err = RelayOutboxOnce(t.Context(), taskStore, broker, settings, "relay-3")
	require.NoError(t, err)
	require.Equal(t, 1, published)
	deadDelivery := receiveWorkerDelivery(t, consumer.Deliveries)
	require.NoError(t, HandleBuildDelivery(t.Context(), taskStore, broker, settings, "consumer-dead", func(context.Context, rag.BuildTask) error {
		return errors.New("invalid document")
	}, deadDelivery))
	failedTask, err := taskStore.GetBuildTask(t.Context(), deadTask.ID)
	require.NoError(t, err)
	require.Equal(t, rag.BuildFailed, failedTask.Status)
	require.Eventually(t, func() bool {
		queue, inspectErr := broker.InspectQueue("xianyu.rag.build.dead")
		return inspectErr == nil && queue.Messages >= 1
	}, 2*time.Second, 20*time.Millisecond)

	cancelRequest := request
	cancelRequest.DocumentVersionID = 105
	cancelRequest.IdempotencyKey = "cancel-" + uuid.NewString()
	cancelTask, _, err := taskStore.CreateBuildTask(t.Context(), cancelRequest)
	require.NoError(t, err)
	claim, err := taskStore.ClaimBuildTask(t.Context(), cancelTask.ID, cancelTask.DocumentVersionID, "cancel-worker", time.Minute)
	require.NoError(t, err)
	require.Equal(t, rag.BuildTaskClaimed, claim.State)
	require.ErrorIs(t, taskStore.RequestOwnedBuildTaskCancellation(t.Context(), 8, cancelTask.ID), gorm.ErrRecordNotFound)
	require.NoError(t, taskStore.RequestOwnedBuildTaskCancellation(t.Context(), 7, cancelTask.ID))
	require.ErrorIs(t, taskStore.HeartbeatBuildTask(t.Context(), cancelTask.ID, "cancel-worker", time.Minute), rag.ErrTaskCancellationRequested)
	cancelled, err := taskStore.FailBuildTask(t.Context(), cancelTask.ID, "cancel-worker", false, "cancelled")
	require.NoError(t, err)
	require.Equal(t, rag.BuildCancelled, cancelled.Task.Status)
	require.NoError(t, taskStore.RequestOwnedBuildTaskCancellation(t.Context(), 7, cancelTask.ID), "重复取消应保持幂等")

	recoveryRequest := request
	recoveryRequest.DocumentVersionID = 102
	recoveryRequest.IdempotencyKey = "recovery-" + uuid.NewString()
	recoveryTask, _, err := taskStore.CreateBuildTask(t.Context(), recoveryRequest)
	require.NoError(t, err)
	claim, err = taskStore.ClaimBuildTask(t.Context(), recoveryTask.ID, recoveryTask.DocumentVersionID, "crashed-worker", time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, rag.BuildTaskClaimed, claim.State)
	require.Eventually(t, func() bool {
		recovered, recoverErr := taskStore.RecoverExpiredBuildTasks(t.Context())
		return recoverErr == nil && recovered == 1
	}, 2*time.Second, 20*time.Millisecond)
	recoveredTask, err := taskStore.GetBuildTask(t.Context(), recoveryTask.ID)
	require.NoError(t, err)
	require.Equal(t, rag.BuildQueued, recoveredTask.Status)

	retryKey := "manual-retry-" + uuid.NewString()
	manualRetry, created, err := taskStore.RetryOwnedBuildTask(t.Context(), 7, deadTask.ID, retryKey)
	require.NoError(t, err)
	require.True(t, created)
	require.NotNil(t, manualRetry.RetryOfTaskID)
	require.Equal(t, deadTask.ID, *manualRetry.RetryOfTaskID)
	sameRetry, created, err := taskStore.RetryOwnedBuildTask(t.Context(), 7, deadTask.ID, retryKey)
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, manualRetry.ID, sameRetry.ID)
	_, _, err = taskStore.RetryOwnedBuildTask(t.Context(), 8, deadTask.ID, "other-owner-"+uuid.NewString())
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)

	verifyConcurrentTaskClaim(t, taskStore, request)
	verifyConcurrentOutboxClaim(t, db, taskStore, request)
}

// verifyConcurrentTaskClaim 验证两个 Worker 竞争同一任务时只有一个获得执行租约。
func verifyConcurrentTaskClaim(t *testing.T, taskStore *ragstore.RAGTaskStore, base rag.CreateBuildTaskRequest) {
	t.Helper()
	request := base
	request.DocumentVersionID = 201
	request.IdempotencyKey = "multi-worker-task-" + uuid.NewString()
	task, _, err := taskStore.CreateBuildTask(t.Context(), request)
	require.NoError(t, err)

	start := make(chan struct{})
	claims := make(chan rag.BuildTaskClaim, 2)
	errors := make(chan error, 2)
	var workers sync.WaitGroup
	for _, workerID := range []string{"worker-a", "worker-b"} {
		workers.Go(func() {
			<-start
			claim, claimErr := taskStore.ClaimBuildTask(t.Context(), task.ID, task.DocumentVersionID, workerID, time.Minute)
			claims <- claim
			errors <- claimErr
		})
	}
	close(start)
	workers.Wait()
	close(claims)
	close(errors)

	for claimErr := range errors {
		require.NoError(t, claimErr)
	}
	states := map[rag.BuildTaskClaimState]int{}
	var leaseOwner string
	for claim := range claims {
		states[claim.State]++
		if claim.State == rag.BuildTaskClaimed {
			leaseOwner = claim.Task.LeaseOwner
		}
	}
	require.Equal(t, 1, states[rag.BuildTaskClaimed])
	require.Equal(t, 1, states[rag.BuildTaskBusy])
	require.NoError(t, taskStore.ReleaseBuildTask(t.Context(), task.ID, leaseOwner))
}

// verifyConcurrentOutboxClaim 验证多个 Relay 使用 SKIP LOCKED 时不会领取重复事件。
func verifyConcurrentOutboxClaim(t *testing.T, db *gorm.DB, taskStore *ragstore.RAGTaskStore, base rag.CreateBuildTaskRequest) {
	t.Helper()
	const (
		eventCount = 128
		relayCount = 8
		batchSize  = eventCount / relayCount
	)
	require.NoError(t, db.Exec(`UPDATE rag_outbox SET status = 'published', lease_owner = NULL, lease_expires_at = NULL`).Error)
	for index := range eventCount {
		request := base
		request.DocumentVersionID = int64(300 + index)
		request.IdempotencyKey = "outbox-storm-" + uuid.NewString()
		_, _, err := taskStore.CreateBuildTask(t.Context(), request)
		require.NoError(t, err)
	}

	start := make(chan struct{})
	eventBatches := make(chan []rag.OutboxEvent, relayCount)
	errors := make(chan error, relayCount)
	var relays sync.WaitGroup
	for relayIndex := range relayCount {
		relayID := "storm-relay-" + strconv.Itoa(relayIndex)
		relays.Go(func() {
			<-start
			events, claimErr := taskStore.ClaimOutbox(t.Context(), relayID, batchSize, time.Minute)
			eventBatches <- events
			errors <- claimErr
		})
	}
	close(start)
	relays.Wait()
	close(eventBatches)
	close(errors)

	for claimErr := range errors {
		require.NoError(t, claimErr)
	}
	claimed := map[int64]struct{}{}
	for events := range eventBatches {
		require.Len(t, events, batchSize)
		for _, event := range events {
			_, duplicate := claimed[event.ID]
			require.False(t, duplicate, "不同 Relay 不得领取同一 Outbox")
			claimed[event.ID] = struct{}{}
		}
	}
	require.Len(t, claimed, eventCount)
}

func TestCustomerReplyTaskOutboxAndRabbitMQWorkerIntegration(t *testing.T) {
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
	require.NoError(t, infra.MigratePostgres(t.Context(), db))

	brokerSettings := workerRabbitSettings(rabbitURL)
	broker, err := infra.OpenRabbitMQ(brokerSettings)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, broker.Close()) })
	require.NoError(t, DeclareRAGTopology(broker, brokerSettings))

	message := model.Message{
		OwnerID: 7, AccountID: 9, PNMID: "integration-" + uuid.NewString(),
		SessionID: "customer-reply-integration-" + uuid.NewString(), ContentType: 1,
		Content: "商品有什么特点？", SenderUserID: "integration-buyer", MessageTime: time.Now().UnixMilli(),
		Direction: "inbound", Source: "remote",
	}
	taskStore := ragstore.NewRAGTaskStore(db)
	var task model.CustomerReplyTask
	err = db.WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&message).Error; err != nil {
			return err
		}
		var createErr error
		task, _, createErr = taskStore.CreateCustomerReplyTaskInTransaction(t.Context(), tx, message)
		return createErr
	})
	require.NoError(t, err)
	require.Equal(t, model.CustomerReplyTaskPending, task.Status)

	consumer, err := broker.OpenConsumer(t.Context(), rag.RAGCustomerReplyQueue, "integration-customer-reply-"+uuid.NewString(), "worker-test-customer-reply")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, consumer.Close()) })
	published, err := RelayOutboxOnce(t.Context(), taskStore, broker, workerTestSettings(), "customer-reply-relay-"+uuid.NewString())
	require.NoError(t, err)
	require.Equal(t, 1, published, "Outbox 必须在 Broker Confirm 后标记成功")
	delivery := receiveWorkerDelivery(t, consumer.Deliveries)
	require.Equal(t, rag.CustomerReplyTaskEventV1, delivery.Type)

	var executions atomic.Int64
	executor := func(_ context.Context, receivedTask model.CustomerReplyTask, trigger model.Message) (retrieval.RAGRetrievalResult, error) {
		require.Equal(t, task.ID, receivedTask.ID)
		require.Equal(t, message.ID, trigger.ID)
		executions.Add(1)
		return retrieval.RAGRetrievalResult{
			Status: "completed", AnswerStatus: "generated", Answer: "已核验建议",
			Evidence: []rag.Evidence{{ChunkID: "integration-chunk", Content: "商品特征说明", SourceURI: "kb://integration"}},
		}, nil
	}
	require.NoError(t, HandleCustomerReplyDelivery(t.Context(), taskStore, broker, workerTestSettings(), "customer-reply-worker", executor, delivery))
	completed, err := taskStore.GetOwnedCustomerReplyTask(t.Context(), message.OwnerID, message.ID)
	require.NoError(t, err)
	require.Equal(t, model.CustomerReplyTaskReady, completed.Status)
	var result retrieval.RAGRetrievalResult
	require.NoError(t, json.Unmarshal(completed.Result, &result))
	require.Equal(t, "generated", result.AnswerStatus)
	require.Equal(t, "已核验建议", result.Answer)
	require.EqualValues(t, 1, executions.Load())
	_, err = taskStore.GetOwnedCustomerReplyTask(t.Context(), message.OwnerID+1, message.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func workerRabbitSettings(url string) config.RabbitMQ {
	return config.RabbitMQ{URL: url, Prefetch: 10, PublishTimeoutSeconds: 5,
		RetryShortTTLSeconds: 5, RetryMediumTTLSeconds: 30, RetryLongTTLSeconds: 300}
}

func receiveWorkerDelivery(t *testing.T, deliveries <-chan infra.RabbitDelivery) infra.RabbitDelivery {
	t.Helper()
	select {
	case delivery, open := <-deliveries:
		if !open {
			t.Fatal("RabbitMQ delivery channel closed")
		}
		return delivery
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RabbitMQ delivery")
		return infra.RabbitDelivery{}
	}
}

func workerTestSettings() config.Worker {
	return config.Worker{
		HealthPort: 8889, BuildConcurrency: 2, ProviderConcurrency: map[string]int{"embedding": 2, "reranker": 1},
		OutboxPollMilliseconds: 20, OutboxBatchSize: 10,
		LeaseSeconds: 5, HeartbeatSeconds: 1, RecoveryIntervalSeconds: 1,
		OutboxMaxBackoffSeconds: 30,
	}
}
