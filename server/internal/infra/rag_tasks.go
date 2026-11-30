package infra

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/rag"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const (
	outboxPending    = "pending"
	outboxPublishing = "publishing"
	outboxPublished  = "published"
)

// RAGTaskStore 持久化构建任务、租约和 Transactional Outbox。
type RAGTaskStore struct {
	db *gorm.DB // db 是 PostgreSQL 事实库，任务和 Outbox 必须共享同一事务。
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

	payload, err := rag.EncodeBuildTaskMessage(task)
	if err != nil {
		return rag.BuildTask{}, false, err
	}
	outboxKey := "build-task:" + strconv.FormatInt(task.ID, 10) + ":v1"
	result = tx.Exec(`INSERT INTO rag_outbox (
			idempotency_key, aggregate_type, aggregate_id, event_type, schema_version,
			routing_key, payload, status
		) VALUES (?, 'build_task', ?, ?, ?, ?, ?::jsonb, ?)`,
		outboxKey, strconv.FormatInt(task.ID, 10), rag.BuildTaskEventV1, rag.BuildTaskSchemaV1,
		RAGBuildRoutingKey, string(payload), outboxPending,
	)
	if result.Error != nil {
		return rag.BuildTask{}, false, fmt.Errorf("创建 RAG Outbox: %w", result.Error)
	}
	return task, true, nil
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
