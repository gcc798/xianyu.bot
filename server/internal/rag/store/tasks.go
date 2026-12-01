package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func encodeTraceContext(ctx context.Context) ([]byte, error) {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	traceHeaders := propagation.MapCarrier{}
	for key, value := range carrier {
		if key == "traceparent" || key == "tracestate" {
			traceHeaders[key] = value
		}
	}
	return json.Marshal(traceHeaders)
}

const (
	outboxPending    = "pending"
	outboxPublishing = "publishing"
	outboxPublished  = "published"
)

// RAGTaskStore 持久化构建任务、租约和 Transactional Outbox。
type RAGTaskStore struct {
	db *gorm.DB // db 是 PostgreSQL 事实库，任务和 Outbox 必须共享同一事务。
}

// DB 返回任务存储使用的数据库连接，供 Worker 在同一业务边界内执行附加状态检查。
func (s *RAGTaskStore) DB() *gorm.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// NewRAGTaskStore 创建使用现有 PostgreSQL 连接池的任务存储。
func NewRAGTaskStore(db *gorm.DB) *RAGTaskStore {
	return &RAGTaskStore{db: db}
}

// CreateBuildTask 在同一事务中幂等创建构建任务和待投递事件。
// 相同幂等键只返回已有任务，不会补发第二条 Outbox。
func (s *RAGTaskStore) CreateBuildTask(ctx context.Context, request rag.CreateBuildTaskRequest) (rag.BuildTask, bool, error) {
	if s == nil || s.db == nil {
		return rag.BuildTask{}, false, errors.New("RAG 任务存储未初始化")
	}
	if err := request.Validate(); err != nil {
		return rag.BuildTask{}, false, err
	}
	var task rag.BuildTask
	created := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		task, created, err = createBuildTaskInTransaction(ctx, tx, request)
		return err
	})
	if err != nil {
		return rag.BuildTask{}, false, err
	}
	return task, created, nil
}

// CreateBuildTaskInTransaction 在调用方事务中创建任务和 Outbox，用于与文档版本原子提交。
func (s *RAGTaskStore) CreateBuildTaskInTransaction(
	ctx context.Context,
	tx *gorm.DB,
	request rag.CreateBuildTaskRequest,
) (rag.BuildTask, bool, error) {
	if s == nil || tx == nil || s.db == nil {
		return rag.BuildTask{}, false, errors.New("RAG 任务存储或事务未初始化")
	}
	if err := request.Validate(); err != nil {
		return rag.BuildTask{}, false, err
	}
	return createBuildTaskInTransaction(ctx, tx.WithContext(ctx), request)
}

func createBuildTaskInTransaction(ctx context.Context, tx *gorm.DB, request rag.CreateBuildTaskRequest) (rag.BuildTask, bool, error) {
	var task rag.BuildTask
	result := tx.Exec(`INSERT INTO rag_build_tasks (
			owner_id, document_version_id, retry_of_task_id, index_version_id, pipeline_version, idempotency_key,
			status, stage, progress, max_attempts
		) VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', 0, ?)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		request.OwnerID, request.DocumentVersionID, request.RetryOfTaskID, request.IndexVersionID, request.PipelineVersion,
		request.IdempotencyKey, rag.BuildQueued, request.MaxAttempts,
	)
	if result.Error != nil {
		return rag.BuildTask{}, false, fmt.Errorf("创建 RAG 构建任务: %w", result.Error)
	}
	created := result.RowsAffected == 1
	if err := tx.Raw(`SELECT * FROM rag_build_tasks WHERE idempotency_key = ?`, request.IdempotencyKey).Scan(&task).Error; err != nil {
		return rag.BuildTask{}, false, fmt.Errorf("读取 RAG 构建任务: %w", err)
	}
	if task.ID == 0 {
		return rag.BuildTask{}, false, errors.New("RAG 构建任务创建后不可见")
	}
	if !created {
		if task.OwnerID != request.OwnerID || task.DocumentVersionID != request.DocumentVersionID ||
			!sameOptionalInt64(task.RetryOfTaskID, request.RetryOfTaskID) || task.IndexVersionID != request.IndexVersionID ||
			task.PipelineVersion != request.PipelineVersion || task.MaxAttempts != request.MaxAttempts {
			return rag.BuildTask{}, false, fmt.Errorf("%w: 构建任务幂等键已用于不同请求", rag.ErrInvalidRequest)
		}
		return task, false, nil
	}

	traceContext, err := encodeTraceContext(ctx)
	if err != nil {
		return rag.BuildTask{}, false, err
	}
	payload, err := rag.EncodeBuildTaskMessage(task)
	if err != nil {
		return rag.BuildTask{}, false, err
	}
	outboxKey := "build-task:" + strconv.FormatInt(task.ID, 10) + ":v1"
	result = tx.Exec(`INSERT INTO rag_outbox (
			idempotency_key, aggregate_type, aggregate_id, event_type, schema_version,
			routing_key, payload, trace_context, status
		) VALUES (?, 'build_task', ?, ?, ?, ?, ?::jsonb, ?::jsonb, ?)`,
		outboxKey, strconv.FormatInt(task.ID, 10), rag.BuildTaskEventV1, rag.BuildTaskSchemaV1,
		rag.RAGBuildRoutingKey, string(payload), string(traceContext), outboxPending,
	)
	if result.Error != nil {
		return rag.BuildTask{}, false, fmt.Errorf("创建 RAG Outbox: %w", result.Error)
	}
	return task, true, nil
}

// CreateCustomerReplyTaskInTransaction 在消息入库事务中幂等创建客服建议任务和 Outbox。
func (s *RAGTaskStore) CreateCustomerReplyTaskInTransaction(ctx context.Context, tx *gorm.DB, message model.Message) (model.CustomerReplyTask, bool, error) {
	if s == nil || s.db == nil || tx == nil {
		return model.CustomerReplyTask{}, false, errors.New("客服任务存储或事务未初始化")
	}
	if message.OwnerID == 0 || message.AccountID == 0 || message.ID == 0 ||
		strings.TrimSpace(message.SessionID) == "" || message.Direction != "inbound" || message.ContentType != 1 {
		return model.CustomerReplyTask{}, false, fmt.Errorf("%w: 客服任务需要有效的入站文本消息和会话", rag.ErrInvalidRequest)
	}
	tx = tx.WithContext(ctx)
	if tx.Dialector.Name() == "postgres" {
		lockKey := strconv.FormatUint(uint64(message.AccountID), 10) + ":" + message.SessionID
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", lockKey).Error; err != nil {
			return model.CustomerReplyTask{}, false, fmt.Errorf("串行化客服会话任务: %w", err)
		}
	}
	var productID uint
	if message.ExternalProductID != "" {
		productResult := tx.Table("xy_products").Select("id").
			Where("owner_id = ? AND account_id = ? AND external_product_id = ? AND deleted_at IS NULL",
				message.OwnerID, message.AccountID, message.ExternalProductID).
			Take(&productID)
		if productResult.Error != nil && !errors.Is(productResult.Error, gorm.ErrRecordNotFound) {
			return model.CustomerReplyTask{}, false, fmt.Errorf("解析客服任务商品授权范围: %w", productResult.Error)
		}
	}
	created := tx.Exec(`INSERT INTO xy_customer_reply_tasks (
			owner_id, account_id, product_id, message_id, message_time, session_id, status, max_attempts
		) VALUES (?, ?, ?, ?, ?, ?, ?, 3)
		ON CONFLICT (message_id) DO NOTHING`,
		message.OwnerID, message.AccountID, productID, message.ID, message.MessageTime, message.SessionID, model.CustomerReplyTaskPending,
	)
	if created.Error != nil {
		return model.CustomerReplyTask{}, false, fmt.Errorf("创建客服建议任务: %w", created.Error)
	}
	var task model.CustomerReplyTask
	if err := tx.Raw(`SELECT * FROM xy_customer_reply_tasks WHERE message_id = ?`, message.ID).Scan(&task).Error; err != nil {
		return model.CustomerReplyTask{}, false, fmt.Errorf("读取客服建议任务: %w", err)
	}
	if task.ID == 0 {
		return model.CustomerReplyTask{}, false, errors.New("客服建议任务创建后不可见")
	}
	if task.OwnerID != message.OwnerID || task.AccountID != message.AccountID || task.ProductID != productID || task.SessionID != message.SessionID {
		return model.CustomerReplyTask{}, false, fmt.Errorf("%w: 入站消息已关联到不同客服任务范围", rag.ErrInvalidRequest)
	}
	if created.RowsAffected == 0 {
		return task, false, nil
	}
	traceContext, err := encodeTraceContext(ctx)
	if err != nil {
		return model.CustomerReplyTask{}, false, err
	}
	var newerCount int64
	if err := tx.Model(&model.CustomerReplyTask{}).
		Where("account_id = ? AND session_id = ? AND (message_time > ? OR (message_time = ? AND message_id > ?)) AND status <> ?",
			message.AccountID, message.SessionID, message.MessageTime, message.MessageTime, message.ID, model.CustomerReplyTaskCancelled).
		Count(&newerCount).Error; err != nil {
		return model.CustomerReplyTask{}, false, fmt.Errorf("检查同会话更新任务: %w", err)
	}
	if newerCount > 0 {
		now := time.Now().UTC()
		if err := tx.Model(&model.CustomerReplyTask{}).Where("id = ?", task.ID).
			Updates(map[string]any{"status": model.CustomerReplyTaskCancelled, "cancel_requested": true, "completed_at": now}).Error; err != nil {
			return model.CustomerReplyTask{}, false, fmt.Errorf("取消过期客服任务: %w", err)
		}
		task.Status = model.CustomerReplyTaskCancelled
		return task, true, nil
	}
	if err := tx.Model(&model.CustomerReplyTask{}).
		Where("account_id = ? AND session_id = ? AND (message_time < ? OR (message_time = ? AND message_id < ?)) AND status IN ?",
			message.AccountID, message.SessionID, message.MessageTime, message.MessageTime, message.ID,
			[]string{model.CustomerReplyTaskPending, model.CustomerReplyTaskRunning, model.CustomerReplyTaskReady, model.CustomerReplyTaskNeedsHuman}).
		Updates(map[string]any{
			"status": model.CustomerReplyTaskCancelled, "cancel_requested": true, "completed_at": time.Now().UTC(),
		}).Error; err != nil {
		return model.CustomerReplyTask{}, false, fmt.Errorf("取消同会话旧客服任务: %w", err)
	}
	payload, err := rag.EncodeCustomerReplyTaskMessage(rag.CustomerReplyTaskMessage{
		SchemaVersion: rag.CustomerReplyTaskSchemaV1, TaskID: int64(task.ID), MessageID: int64(message.ID),
	})
	if err != nil {
		return model.CustomerReplyTask{}, false, err
	}
	outboxKey := "customer-reply-task:" + strconv.FormatUint(uint64(task.ID), 10) + ":v1"
	payloadPlaceholder := "?"
	tracePlaceholder := "?"
	if tx.Dialector.Name() == "postgres" {
		payloadPlaceholder = "?::jsonb"
		tracePlaceholder = "?::jsonb"
	}
	outboxQuery := `INSERT INTO rag_outbox (
			idempotency_key, aggregate_type, aggregate_id, event_type, schema_version,
			routing_key, payload, trace_context, status
		) VALUES (?, 'customer_reply_task', ?, ?, ?, ?, ` + payloadPlaceholder + `, ` + tracePlaceholder + `, ?)`
	if err := tx.Exec(outboxQuery,
		outboxKey, strconv.FormatUint(uint64(task.ID), 10), rag.CustomerReplyTaskEventV1,
		rag.CustomerReplyTaskSchemaV1, rag.RAGCustomerReplyRoutingKey, string(payload), string(traceContext), outboxPending,
	).Error; err != nil {
		return model.CustomerReplyTask{}, false, fmt.Errorf("创建客服任务 Outbox: %w", err)
	}
	return task, true, nil
}

// CustomerReplyTaskClaim 保存客服任务领取结果及对应任务快照。
type CustomerReplyTaskClaim struct {
	State rag.CustomerReplyTaskClaimState // 领取状态，区分成功、重复和租约占用。
	Task  model.CustomerReplyTask         // 数据库中与消息标识匹配的任务快照。
}

// ClaimCustomerReplyTask 原子领取任务并确认 Outbox 消息中的消息 ID 与数据库事实一致。
func (s *RAGTaskStore) ClaimCustomerReplyTask(ctx context.Context, taskID, messageID int64, workerID string, lease time.Duration) (CustomerReplyTaskClaim, error) {
	if taskID <= 0 || messageID <= 0 {
		return CustomerReplyTaskClaim{}, rag.ErrInvalidRequest
	}
	if err := validateLeaseOwner(workerID, lease); err != nil {
		return CustomerReplyTaskClaim{}, err
	}
	var task model.CustomerReplyTask
	result := s.db.WithContext(ctx).Raw(`UPDATE xy_customer_reply_tasks
		SET status = ?, lease_owner = ?, lease_expires_at = ?, attempt_count = attempt_count + 1,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND message_id = ? AND cancel_requested = FALSE
		  AND (status = ? OR (status = ? AND lease_expires_at < CURRENT_TIMESTAMP))
		  AND attempt_count < max_attempts
		RETURNING *`,
		model.CustomerReplyTaskRunning, workerID, time.Now().UTC().Add(lease), taskID, messageID,
		model.CustomerReplyTaskPending, model.CustomerReplyTaskRunning,
	).Scan(&task)
	if result.Error != nil {
		return CustomerReplyTaskClaim{}, fmt.Errorf("领取客服建议任务: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return CustomerReplyTaskClaim{State: rag.CustomerReplyTaskClaimed, Task: task}, nil
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return CustomerReplyTaskClaim{}, fmt.Errorf("读取客服建议任务状态: %w", err)
	}
	if task.ID == 0 {
		return CustomerReplyTaskClaim{}, gorm.ErrRecordNotFound
	}
	if int64(task.MessageID) != messageID {
		return CustomerReplyTaskClaim{}, fmt.Errorf("%w: 客服任务消息与数据库任务不匹配", rag.ErrInvalidRequest)
	}
	if task.CancelRequested || task.Status == model.CustomerReplyTaskCancelled || task.Status == model.CustomerReplyTaskFailed ||
		task.Status == model.CustomerReplyTaskReady || task.Status == model.CustomerReplyTaskNeedsHuman {
		return CustomerReplyTaskClaim{State: rag.CustomerReplyTaskDuplicate, Task: task}, nil
	}
	if task.Status == model.CustomerReplyTaskRunning {
		if task.AttemptCount >= task.MaxAttempts && task.LeaseExpiresAt != nil && !task.LeaseExpiresAt.After(time.Now()) {
			result := s.db.WithContext(ctx).Exec(`UPDATE xy_customer_reply_tasks
				SET status = ?, error_code = ?, completed_at = CURRENT_TIMESTAMP,
					lease_owner = NULL, lease_expires_at = NULL, updated_at = CURRENT_TIMESTAMP
				WHERE id = ? AND status = ? AND attempt_count >= max_attempts AND lease_expires_at <= ?`,
				model.CustomerReplyTaskFailed, "attempts_exhausted", task.ID, model.CustomerReplyTaskRunning, time.Now().UTC())
			if result.Error != nil {
				return CustomerReplyTaskClaim{}, fmt.Errorf("结束超出尝试次数的客服任务: %w", result.Error)
			}
			if result.RowsAffected == 1 {
				task.Status = model.CustomerReplyTaskFailed
				task.ErrorCode = "attempts_exhausted"
				task.LeaseOwner = ""
				task.LeaseExpiresAt = nil
				return CustomerReplyTaskClaim{State: rag.CustomerReplyTaskDuplicate, Task: task}, nil
			}
		}
		return CustomerReplyTaskClaim{State: rag.CustomerReplyTaskBusy, Task: task}, nil
	}
	if task.AttemptCount >= task.MaxAttempts {
		result := s.db.WithContext(ctx).Model(&model.CustomerReplyTask{}).Where("id = ? AND status = ?", task.ID, model.CustomerReplyTaskPending).
			Updates(map[string]any{"status": model.CustomerReplyTaskFailed, "error_code": "attempts_exhausted", "completed_at": time.Now().UTC()})
		if result.Error != nil {
			return CustomerReplyTaskClaim{}, fmt.Errorf("结束超出尝试次数的客服任务: %w", result.Error)
		}
		if result.RowsAffected == 1 {
			task.Status = model.CustomerReplyTaskFailed
			task.ErrorCode = "attempts_exhausted"
		}
		return CustomerReplyTaskClaim{State: rag.CustomerReplyTaskDuplicate, Task: task}, nil
	}
	return CustomerReplyTaskClaim{}, fmt.Errorf("客服建议任务处于不可领取状态 %q", task.Status)
}

// LoadCustomerReplyMessage 只返回任务 owner、账号及会话均匹配的入站文本。
func (s *RAGTaskStore) LoadCustomerReplyMessage(ctx context.Context, task model.CustomerReplyTask) (model.Message, error) {
	var message model.Message
	err := s.db.WithContext(ctx).Where(
		"id = ? AND owner_id = ? AND account_id = ? AND session_id = ? AND direction = ? AND content_type = ?",
		task.MessageID, task.OwnerID, task.AccountID, task.SessionID, "inbound", 1,
	).First(&message).Error
	if err != nil {
		return model.Message{}, fmt.Errorf("读取客服建议触发消息: %w", err)
	}
	return message, nil
}

// HeartbeatCustomerReplyTask 续租任务并在人工接管或新消息取消时停止模型调用。
func (s *RAGTaskStore) HeartbeatCustomerReplyTask(ctx context.Context, taskID uint, workerID string, lease time.Duration) error {
	if err := validateLeaseOwner(workerID, lease); err != nil {
		return err
	}
	result := s.db.WithContext(ctx).Exec(`UPDATE xy_customer_reply_tasks
		SET lease_expires_at = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ? AND cancel_requested = FALSE`,
		time.Now().UTC().Add(lease), taskID, model.CustomerReplyTaskRunning, workerID,
	)
	if result.Error != nil {
		return fmt.Errorf("续租客服建议任务: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var task model.CustomerReplyTask
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return fmt.Errorf("确认客服任务取消状态: %w", err)
	}
	if task.ID != 0 && task.Status == model.CustomerReplyTaskRunning && task.LeaseOwner == workerID && task.CancelRequested {
		return rag.ErrTaskCancellationRequested
	}
	return rag.ErrTaskLeaseLost
}

// ReleaseCustomerReplyTask 进程正常关闭或取消时释放租约，不消耗任务重试预算。
func (s *RAGTaskStore) ReleaseCustomerReplyTask(ctx context.Context, taskID uint, workerID string) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE xy_customer_reply_tasks
		SET status = ?, attempt_count = CASE WHEN attempt_count > 0 THEN attempt_count - 1 ELSE 0 END,
			lease_owner = NULL, lease_expires_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ? AND cancel_requested = FALSE`,
		model.CustomerReplyTaskPending, taskID, model.CustomerReplyTaskRunning, workerID,
	)
	if result.Error != nil {
		return fmt.Errorf("释放客服建议任务租约: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return nil
	}
	return rag.ErrTaskLeaseLost
}

// CompleteCustomerReplyTask 仅保存当前有效租约产生的待审核建议，不触发任何闲鱼发送操作。
func (s *RAGTaskStore) CompleteCustomerReplyTask(ctx context.Context, taskID uint, workerID, status string, resultJSON []byte) error {
	if (status != model.CustomerReplyTaskReady && status != model.CustomerReplyTaskNeedsHuman) || !json.Valid(resultJSON) {
		return rag.ErrInvalidRequest
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task model.CustomerReplyTask
		if err := tx.Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
			return fmt.Errorf("锁定客服建议任务结果: %w", err)
		}
		if task.ID == 0 {
			return gorm.ErrRecordNotFound
		}
		if tx.Dialector.Name() == "postgres" {
			lockKey := strconv.FormatUint(uint64(task.AccountID), 10) + ":" + task.SessionID
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", lockKey).Error; err != nil {
				return fmt.Errorf("锁定待完成客服会话: %w", err)
			}
			if err := tx.Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ? FOR UPDATE`, taskID).Scan(&task).Error; err != nil {
				return fmt.Errorf("锁定待完成客服任务: %w", err)
			}
		} else if err := tx.Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
			return fmt.Errorf("读取待完成客服任务: %w", err)
		}
		if task.Status != model.CustomerReplyTaskRunning || task.LeaseOwner != workerID || task.CancelRequested {
			return rag.ErrTaskLeaseLost
		}
		var blockedCount int64
		if err := tx.Model(&model.CustomerReplyTask{}).
			Where("account_id = ? AND session_id = ? AND (message_time > ? OR (message_time = ? AND message_id > ?)) AND status IN ?",
				task.AccountID, task.SessionID, task.MessageTime, task.MessageTime, task.MessageID,
				[]string{model.CustomerReplyTaskPending, model.CustomerReplyTaskRunning, model.CustomerReplyTaskReady, model.CustomerReplyTaskNeedsHuman}).
			Count(&blockedCount).Error; err != nil {
			return fmt.Errorf("复核会话最新客服任务: %w", err)
		}
		var takeoverCount int64
		if err := tx.Model(&model.ConversationTakeover{}).
			Where("owner_id = ? AND account_id = ? AND session_id = ? AND active = TRUE", task.OwnerID, task.AccountID, task.SessionID).
			Count(&takeoverCount).Error; err != nil {
			return fmt.Errorf("复核客服会话人工接管: %w", err)
		}
		if blockedCount > 0 || takeoverCount > 0 {
			if err := tx.Model(&model.CustomerReplyTask{}).Where("id = ? AND status = ? AND lease_owner = ?", taskID, model.CustomerReplyTaskRunning, workerID).
				Updates(map[string]any{"status": model.CustomerReplyTaskCancelled, "cancel_requested": true, "completed_at": time.Now().UTC()}).Error; err != nil {
				return fmt.Errorf("取消失效客服建议: %w", err)
			}
			return rag.ErrTaskCancellationRequested
		}
		placeholder := "?"
		if tx.Dialector.Name() == "postgres" {
			placeholder = "?::jsonb"
		}
		query := `UPDATE xy_customer_reply_tasks
			SET status = ?, result = ` + placeholder + `, error_code = NULL, completed_at = CURRENT_TIMESTAMP,
				lease_owner = NULL, lease_expires_at = NULL, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = ? AND lease_owner = ? AND cancel_requested = FALSE`
		return expectLeaseUpdate(tx.Exec(query, status, string(resultJSON), taskID, model.CustomerReplyTaskRunning, workerID), "完成客服建议任务")
	})
}

// FailCustomerReplyTask 安全分类失败原因，并依据任务预算决定重试或结束。
func (s *RAGTaskStore) FailCustomerReplyTask(ctx context.Context, taskID uint, workerID, errorCode string, retryable bool) (bool, error) {
	if strings.TrimSpace(errorCode) == "" {
		return false, errors.New("客服任务失败缺少稳定错误分类")
	}
	var retry bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task model.CustomerReplyTask
		lockSuffix := ""
		if tx.Dialector.Name() == "postgres" {
			lockSuffix = " FOR UPDATE"
		}
		if err := tx.Raw(`SELECT * FROM xy_customer_reply_tasks WHERE id = ?`+lockSuffix, taskID).Scan(&task).Error; err != nil {
			return fmt.Errorf("锁定客服建议任务: %w", err)
		}
		if task.ID == 0 {
			return gorm.ErrRecordNotFound
		}
		if task.Status != model.CustomerReplyTaskRunning || task.LeaseOwner != workerID {
			return rag.ErrTaskLeaseLost
		}
		retry = retryable && task.AttemptCount < task.MaxAttempts && !task.CancelRequested
		status := model.CustomerReplyTaskFailed
		var completedAt any = time.Now().UTC()
		if retry {
			status = model.CustomerReplyTaskPending
			completedAt = nil
		} else if task.CancelRequested {
			status = model.CustomerReplyTaskCancelled
		}
		result := tx.Exec(`UPDATE xy_customer_reply_tasks
			SET status = ?, error_code = ?, completed_at = ?, lease_owner = NULL, lease_expires_at = NULL,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = ? AND lease_owner = ?`,
			status, errorCode, completedAt, taskID, model.CustomerReplyTaskRunning, workerID,
		)
		return expectLeaseUpdate(result, "记录客服建议任务失败")
	})
	if err != nil {
		return false, err
	}
	return retry, nil
}

// CancelCustomerReplyTasksForConversation 取消会话中尚未发送或仍在生成的客服任务。
func (s *RAGTaskStore) CancelCustomerReplyTasksForConversation(ctx context.Context, tx *gorm.DB, accountID uint, sessionID string) error {
	if s == nil || s.db == nil || accountID == 0 || strings.TrimSpace(sessionID) == "" {
		return rag.ErrInvalidRequest
	}
	if tx == nil {
		tx = s.db
	}
	now := time.Now().UTC()
	result := tx.WithContext(ctx).Exec(`UPDATE xy_customer_reply_tasks
		SET status = CASE WHEN status = ? THEN ? ELSE status END,
			cancel_requested = CASE WHEN status = ? THEN TRUE ELSE cancel_requested END,
			completed_at = CASE WHEN status = ? THEN ? ELSE completed_at END,
			updated_at = CURRENT_TIMESTAMP
		WHERE account_id = ? AND session_id = ? AND status IN (?, ?)`,
		model.CustomerReplyTaskPending, model.CustomerReplyTaskCancelled,
		model.CustomerReplyTaskRunning, model.CustomerReplyTaskPending, now,
		accountID, sessionID, model.CustomerReplyTaskPending, model.CustomerReplyTaskRunning,
	)
	if result.Error != nil {
		return fmt.Errorf("取消会话客服建议任务: %w", result.Error)
	}
	return nil
}

// GetOwnedCustomerReplyTask 仅按 owner 和触发消息 ID 返回客服建议任务。
func (s *RAGTaskStore) GetOwnedCustomerReplyTask(ctx context.Context, ownerID, messageID uint) (model.CustomerReplyTask, error) {
	if s == nil || s.db == nil || ownerID == 0 || messageID == 0 {
		return model.CustomerReplyTask{}, rag.ErrInvalidRequest
	}
	var task model.CustomerReplyTask
	if err := s.db.WithContext(ctx).Where("owner_id = ? AND message_id = ?", ownerID, messageID).First(&task).Error; err != nil {
		return model.CustomerReplyTask{}, err
	}
	return task, nil
}

// ClaimOutbox 使用 SKIP LOCKED 批量领取到期事件，允许多个 Worker 无阻塞竞争。
func (s *RAGTaskStore) ClaimOutbox(ctx context.Context, owner string, limit int, lease time.Duration) ([]rag.OutboxEvent, error) {
	if err := validateLeaseClaim(owner, limit, lease); err != nil {
		return nil, err
	}
	leaseExpiresAt := time.Now().UTC().Add(lease)
	var events []rag.OutboxEvent
	// 空轮询是常态，只保留 Warn/Error，避免按亚秒周期写入无业务价值的 SQL 日志。
	pollDB := s.db.Session(&gorm.Session{Logger: s.db.Logger.LogMode(logger.Warn)})
	err := pollDB.WithContext(ctx).Raw(`WITH claimed AS (
		SELECT id FROM rag_outbox
		WHERE status IN (?, ?)
		  AND next_attempt_at <= CURRENT_TIMESTAMP
		  AND (lease_expires_at IS NULL OR lease_expires_at < CURRENT_TIMESTAMP)
		ORDER BY id
		FOR UPDATE SKIP LOCKED
		LIMIT ?
	)
	UPDATE rag_outbox AS event
	SET status = ?, lease_owner = ?, lease_expires_at = ?,
		attempt_count = attempt_count + 1, updated_at = CURRENT_TIMESTAMP
	FROM claimed
	WHERE event.id = claimed.id
	RETURNING event.*`, outboxPending, outboxPublishing, limit, outboxPublishing, owner, leaseExpiresAt).Scan(&events).Error
	if err != nil {
		return nil, fmt.Errorf("领取 RAG Outbox: %w", err)
	}
	return events, nil
}

// MarkOutboxPublished 只允许当前租约持有者在 Publisher Confirm 后完成事件。
func (s *RAGTaskStore) MarkOutboxPublished(ctx context.Context, eventID int64, owner string) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_outbox
		SET status = ?, published_at = CURRENT_TIMESTAMP, lease_owner = NULL,
			lease_expires_at = NULL, last_error = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ?`, outboxPublished, eventID, outboxPublishing, owner)
	return expectLeaseUpdate(result, "完成 RAG Outbox")
}

// RetryOutbox 释放失败事件并设置下次领取时间；错误详情只保存稳定分类，避免泄露连接凭据。
func (s *RAGTaskStore) RetryOutbox(ctx context.Context, eventID int64, owner string, nextAttemptAt time.Time) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_outbox
		SET status = ?, next_attempt_at = ?, lease_owner = NULL, lease_expires_at = NULL,
			last_error = 'publish_failed', updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ?`,
		outboxPending, nextAttemptAt.UTC(), eventID, outboxPublishing, owner,
	)
	return expectLeaseUpdate(result, "释放 RAG Outbox")
}

// ClaimBuildTask 原子领取排队任务或租约已过期的运行任务。
func (s *RAGTaskStore) ClaimBuildTask(
	ctx context.Context,
	taskID int64,
	documentVersionID int64,
	owner string,
	lease time.Duration,
) (rag.BuildTaskClaim, error) {
	if taskID <= 0 || documentVersionID <= 0 {
		return rag.BuildTaskClaim{}, errors.New("领取构建任务缺少任务或文档版本")
	}
	if err := validateLeaseOwner(owner, lease); err != nil {
		return rag.BuildTaskClaim{}, err
	}
	leaseExpiresAt := time.Now().UTC().Add(lease)
	var task rag.BuildTask
	result := s.db.WithContext(ctx).Raw(`UPDATE rag_build_tasks
		SET status = ?, lease_owner = ?, lease_expires_at = ?, heartbeat_at = CURRENT_TIMESTAMP,
			attempt_count = attempt_count + 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND document_version_id = ? AND cancel_requested = FALSE
		  AND attempt_count < max_attempts
		  AND (status = ? OR (status = ? AND lease_expires_at < CURRENT_TIMESTAMP))
		RETURNING *`, rag.BuildRunning, owner, leaseExpiresAt, taskID, documentVersionID, rag.BuildQueued, rag.BuildRunning).Scan(&task)
	if result.Error != nil {
		return rag.BuildTaskClaim{}, fmt.Errorf("领取 RAG 构建任务: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return rag.BuildTaskClaim{State: rag.BuildTaskClaimed, Task: task}, nil
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return rag.BuildTaskClaim{}, fmt.Errorf("读取 RAG 构建任务状态: %w", err)
	}
	if task.ID == 0 {
		return rag.BuildTaskClaim{}, gorm.ErrRecordNotFound
	}
	if task.DocumentVersionID != documentVersionID {
		return rag.BuildTaskClaim{}, fmt.Errorf("%w: 构建任务消息与文档版本不匹配", rag.ErrInvalidRequest)
	}
	if task.Status == rag.BuildRunning {
		return rag.BuildTaskClaim{State: rag.BuildTaskBusy, Task: task}, nil
	}
	return rag.BuildTaskClaim{State: rag.BuildTaskDuplicate, Task: task}, nil
}

// HeartbeatBuildTask 为当前持有者续租；取消请求或租约被恢复时返回 ErrTaskLeaseLost。
func (s *RAGTaskStore) HeartbeatBuildTask(ctx context.Context, taskID int64, owner string, lease time.Duration) error {
	if err := validateLeaseOwner(owner, lease); err != nil {
		return err
	}
	heartbeatDB := s.db.Session(&gorm.Session{Logger: s.db.Logger.LogMode(logger.Warn)})
	result := heartbeatDB.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET heartbeat_at = CURRENT_TIMESTAMP, lease_expires_at = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ? AND cancel_requested = FALSE`,
		time.Now().UTC().Add(lease), taskID, rag.BuildRunning, owner,
	)
	if result.Error != nil {
		return fmt.Errorf("续租 RAG 构建任务: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var task rag.BuildTask
	if err := heartbeatDB.WithContext(ctx).Raw(`SELECT * FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return fmt.Errorf("确认 RAG 构建任务取消状态: %w", err)
	}
	if task.ID != 0 && task.Status == rag.BuildRunning && task.LeaseOwner == owner && task.CancelRequested {
		return rag.ErrTaskCancellationRequested
	}
	return rag.ErrTaskLeaseLost
}

// UpdateBuildTaskProgress 仅由有效租约持有者推进阶段，取消或租约失效时停止 Pipeline。
func (s *RAGTaskStore) UpdateBuildTaskProgress(ctx context.Context, taskID int64, owner, stage string, progress int) error {
	if taskID <= 0 || strings.TrimSpace(owner) == "" || strings.TrimSpace(stage) == "" || progress < 0 || progress > 99 {
		return rag.ErrInvalidRequest
	}
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET stage = ?, progress = GREATEST(progress, ?), updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ? AND lease_expires_at > CURRENT_TIMESTAMP AND cancel_requested = FALSE`,
		stage, progress, taskID, rag.BuildRunning, owner,
	)
	if result.Error != nil {
		return fmt.Errorf("更新 RAG 构建进度: %w", result.Error)
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var task rag.BuildTask
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return fmt.Errorf("确认 RAG 构建进度权限: %w", err)
	}
	if task.ID != 0 && task.Status == rag.BuildRunning && task.LeaseOwner == owner && task.CancelRequested {
		return rag.ErrTaskCancellationRequested
	}
	return rag.ErrTaskLeaseLost
}

// CompleteBuildTask 仅在租约仍有效且未收到取消请求时提交成功终态。
func (s *RAGTaskStore) CompleteBuildTask(ctx context.Context, taskID int64, owner string) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET status = ?, stage = 'completed', progress = 100, completed_at = CURRENT_TIMESTAMP,
			lease_owner = NULL, lease_expires_at = NULL, heartbeat_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ? AND cancel_requested = FALSE`,
		rag.BuildSucceeded, taskID, rag.BuildRunning, owner,
	)
	return expectLeaseUpdate(result, "完成 RAG 构建任务")
}

// FailBuildTask 根据错误是否可重试、尝试上限和取消请求原子决定重新排队或终态。
func (s *RAGTaskStore) FailBuildTask(
	ctx context.Context,
	taskID int64,
	owner string,
	retryable bool,
	errorCode string,
) (rag.BuildTaskFailure, error) {
	if strings.TrimSpace(errorCode) == "" {
		return rag.BuildTaskFailure{}, errors.New("构建任务失败缺少错误分类")
	}
	var failure rag.BuildTaskFailure
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var task rag.BuildTask
		if err := tx.Raw(`SELECT * FROM rag_build_tasks WHERE id = ? FOR UPDATE`, taskID).Scan(&task).Error; err != nil {
			return fmt.Errorf("锁定 RAG 构建任务: %w", err)
		}
		if task.ID == 0 {
			return gorm.ErrRecordNotFound
		}
		if task.Status != rag.BuildRunning || task.LeaseOwner != owner {
			return rag.ErrTaskLeaseLost
		}

		nextState := rag.BuildFailed
		willRetry := retryable && task.AttemptCount < task.MaxAttempts && !task.CancelRequested
		if willRetry {
			nextState = rag.BuildQueued
		} else if task.CancelRequested {
			nextState = rag.BuildCancelled
		}
		completedExpression := "CURRENT_TIMESTAMP"
		if willRetry {
			completedExpression = "NULL"
		}
		result := tx.Exec(`UPDATE rag_build_tasks
			SET status = ?, stage = ?, lease_owner = NULL, lease_expires_at = NULL, heartbeat_at = NULL,
				last_error_code = ?, last_error_message = NULL, completed_at = `+completedExpression+`,
				updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = ? AND lease_owner = ?`,
			nextState, string(nextState), errorCode, taskID, rag.BuildRunning, owner,
		)
		if err := expectLeaseUpdate(result, "记录 RAG 构建任务失败"); err != nil {
			return err
		}
		if err := tx.Raw(`SELECT * FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&failure.Task).Error; err != nil {
			return fmt.Errorf("读取失败后的 RAG 构建任务: %w", err)
		}
		failure.WillRetry = willRetry
		return nil
	})
	return failure, err
}

// ReleaseBuildTask 在 Worker 退出时立即归还租约，避免等待过期扫描。
func (s *RAGTaskStore) ReleaseBuildTask(ctx context.Context, taskID int64, owner string) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET status = CASE WHEN attempt_count >= max_attempts THEN ? ELSE ? END,
			stage = CASE WHEN attempt_count >= max_attempts THEN 'failed' ELSE 'queued' END,
			completed_at = CASE WHEN attempt_count >= max_attempts THEN CURRENT_TIMESTAMP ELSE NULL END,
			lease_owner = NULL, lease_expires_at = NULL, heartbeat_at = NULL,
			last_error_code = 'worker_stopped', updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND lease_owner = ?`,
		rag.BuildFailed, rag.BuildQueued, taskID, rag.BuildRunning, owner,
	)
	return expectLeaseUpdate(result, "归还 RAG 构建任务")
}

// RecoverExpiredBuildTasks 将失去心跳的运行任务重新排队，取消中的任务直接进入取消终态。
func (s *RAGTaskStore) RecoverExpiredBuildTasks(ctx context.Context) (int64, error) {
	// 没有过期租约是常态，恢复数量由上层单独记录。
	recoveryDB := s.db.Session(&gorm.Session{Logger: s.db.Logger.LogMode(logger.Warn)})
	result := recoveryDB.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET status = CASE
				WHEN cancel_requested THEN ?
				WHEN attempt_count >= max_attempts THEN ?
				ELSE ?
			END,
			stage = CASE
				WHEN cancel_requested THEN 'cancelled'
				WHEN attempt_count >= max_attempts THEN 'failed'
				ELSE 'queued'
			END,
			lease_owner = NULL, lease_expires_at = NULL, heartbeat_at = NULL,
			last_error_code = CASE
				WHEN cancel_requested THEN 'cancelled'
				WHEN attempt_count >= max_attempts THEN 'lease_expired_max_attempts'
				ELSE 'lease_expired'
			END,
			completed_at = CASE WHEN cancel_requested OR attempt_count >= max_attempts THEN CURRENT_TIMESTAMP ELSE NULL END,
			updated_at = CURRENT_TIMESTAMP
		WHERE status = ? AND lease_expires_at < CURRENT_TIMESTAMP`,
		rag.BuildCancelled, rag.BuildFailed, rag.BuildQueued, rag.BuildRunning,
	)
	if result.Error != nil {
		return 0, fmt.Errorf("恢复过期 RAG 构建任务: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// RequestBuildTaskCancellation 标记运行任务协作取消；尚未运行或失败任务立即进入取消终态。
func (s *RAGTaskStore) RequestBuildTaskCancellation(ctx context.Context, taskID int64) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET cancel_requested = TRUE,
			status = CASE WHEN status IN (?, ?) THEN ? ELSE status END,
			stage = CASE WHEN status IN (?, ?) THEN 'cancelled' ELSE stage END,
			completed_at = CASE WHEN status IN (?, ?) THEN CURRENT_TIMESTAMP ELSE completed_at END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status IN (?, ?, ?)`,
		rag.BuildQueued, rag.BuildFailed, rag.BuildCancelled,
		rag.BuildQueued, rag.BuildFailed,
		rag.BuildQueued, rag.BuildFailed,
		taskID, rag.BuildQueued, rag.BuildRunning, rag.BuildFailed,
	)
	if result.Error != nil {
		return fmt.Errorf("取消 RAG 构建任务: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		var count int64
		if err := s.db.WithContext(ctx).Raw(`SELECT count(*) FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&count).Error; err != nil {
			return fmt.Errorf("确认 RAG 构建任务: %w", err)
		}
		if count == 0 {
			return gorm.ErrRecordNotFound
		}
	}
	return nil
}

// RequestOwnedBuildTaskCancellation 只允许任务所属用户发起取消，避免通过任务 ID 越权操作。
func (s *RAGTaskStore) RequestOwnedBuildTaskCancellation(ctx context.Context, ownerID uint, taskID int64) error {
	if ownerID == 0 || taskID <= 0 {
		return rag.ErrInvalidRequest
	}
	result := s.db.WithContext(ctx).Exec(`UPDATE rag_build_tasks
		SET cancel_requested = TRUE,
			status = CASE WHEN status IN (?, ?) THEN ? ELSE status END,
			stage = CASE WHEN status IN (?, ?) THEN 'cancelled' ELSE stage END,
			completed_at = CASE WHEN status IN (?, ?) THEN CURRENT_TIMESTAMP ELSE completed_at END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND owner_id = ? AND status IN (?, ?, ?)`,
		rag.BuildQueued, rag.BuildFailed, rag.BuildCancelled,
		rag.BuildQueued, rag.BuildFailed,
		rag.BuildQueued, rag.BuildFailed,
		taskID, ownerID, rag.BuildQueued, rag.BuildRunning, rag.BuildFailed,
	)
	if result.Error != nil {
		return fmt.Errorf("取消所属用户的 RAG 构建任务: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return s.confirmOwnedTaskExists(ctx, ownerID, taskID)
	}
	return nil
}

// RetryOwnedBuildTask 为失败或取消任务创建独立的新任务和 Outbox，并保留来源任务不变。
func (s *RAGTaskStore) RetryOwnedBuildTask(
	ctx context.Context,
	ownerID uint,
	taskID int64,
	idempotencyKey string,
) (rag.BuildTask, bool, error) {
	if ownerID == 0 || taskID <= 0 || strings.TrimSpace(idempotencyKey) == "" {
		return rag.BuildTask{}, false, rag.ErrInvalidRequest
	}
	var retried rag.BuildTask
	var created bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var source rag.BuildTask
		if err := tx.Raw(`SELECT * FROM rag_build_tasks WHERE id = ? AND owner_id = ? FOR UPDATE`, taskID, ownerID).Scan(&source).Error; err != nil {
			return fmt.Errorf("锁定待重试 RAG 构建任务: %w", err)
		}
		if source.ID == 0 {
			return gorm.ErrRecordNotFound
		}
		if source.Status != rag.BuildFailed && source.Status != rag.BuildCancelled {
			return fmt.Errorf("%w: 只有失败或取消的构建任务可以显式重试", rag.ErrInvalidRequest)
		}
		retryOfTaskID := source.ID
		request := rag.CreateBuildTaskRequest{
			OwnerID: ownerID, DocumentVersionID: source.DocumentVersionID, RetryOfTaskID: &retryOfTaskID,
			IndexVersionID: source.IndexVersionID, PipelineVersion: source.PipelineVersion,
			IdempotencyKey: idempotencyKey, MaxAttempts: source.MaxAttempts,
		}
		var err error
		retried, created, err = NewRAGTaskStore(tx).CreateBuildTask(ctx, request)
		return err
	})
	return retried, created, err
}

// GetBuildTask 读取任务最新状态，供管理端查询和集成测试使用。
func (s *RAGTaskStore) GetBuildTask(ctx context.Context, taskID int64) (rag.BuildTask, error) {
	var task rag.BuildTask
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM rag_build_tasks WHERE id = ?`, taskID).Scan(&task).Error; err != nil {
		return rag.BuildTask{}, fmt.Errorf("读取 RAG 构建任务: %w", err)
	}
	if task.ID == 0 {
		return rag.BuildTask{}, gorm.ErrRecordNotFound
	}
	return task, nil
}

// GetOwnedBuildTask 按任务 ID 和所属用户读取任务，不向其他用户泄露任务是否存在。
func (s *RAGTaskStore) GetOwnedBuildTask(ctx context.Context, ownerID uint, taskID int64) (rag.BuildTask, error) {
	if ownerID == 0 || taskID <= 0 {
		return rag.BuildTask{}, rag.ErrInvalidRequest
	}
	var task rag.BuildTask
	if err := s.db.WithContext(ctx).Raw(`SELECT * FROM rag_build_tasks WHERE id = ? AND owner_id = ?`, taskID, ownerID).Scan(&task).Error; err != nil {
		return rag.BuildTask{}, fmt.Errorf("读取所属用户的 RAG 构建任务: %w", err)
	}
	if task.ID == 0 {
		return rag.BuildTask{}, gorm.ErrRecordNotFound
	}
	return task, nil
}

func (s *RAGTaskStore) confirmOwnedTaskExists(ctx context.Context, ownerID uint, taskID int64) error {
	var task rag.BuildTask
	if err := s.db.WithContext(ctx).Raw(`SELECT id, status FROM rag_build_tasks WHERE id = ? AND owner_id = ?`, taskID, ownerID).Scan(&task).Error; err != nil {
		return fmt.Errorf("确认所属用户的 RAG 构建任务: %w", err)
	}
	if task.ID == 0 {
		return gorm.ErrRecordNotFound
	}
	if task.Status == rag.BuildCancelled {
		return nil
	}
	return fmt.Errorf("%w: 当前任务状态不允许取消", rag.ErrInvalidRequest)
}

func validateLeaseClaim(owner string, limit int, lease time.Duration) error {
	if err := validateLeaseOwner(owner, lease); err != nil {
		return err
	}
	if limit <= 0 {
		return errors.New("领取批量必须大于零")
	}
	return nil
}

func validateLeaseOwner(owner string, lease time.Duration) error {
	if strings.TrimSpace(owner) == "" {
		return errors.New("任务租约缺少 Worker 标识")
	}
	if lease <= 0 {
		return errors.New("任务租约时长必须大于零")
	}
	return nil
}

func expectLeaseUpdate(result *gorm.DB, operation string) error {
	if result.Error != nil {
		return fmt.Errorf("%s: %w", operation, result.Error)
	}
	if result.RowsAffected != 1 {
		return rag.ErrTaskLeaseLost
	}
	return nil
}

func sameOptionalInt64(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}
