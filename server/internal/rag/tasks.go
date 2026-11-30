package rag

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

var (
	// ErrTaskLeaseLost 表示当前 Worker 已无权更新任务，通常由租约过期或恢复竞争导致。
	ErrTaskLeaseLost = errors.New("RAG 任务租约已失效")
	// ErrTaskCancellationRequested 表示管理端已请求停止当前运行任务。
	ErrTaskCancellationRequested = errors.New("RAG 任务已请求取消")
)

const (
	// BuildTaskEventV1 是文档构建消息的首个稳定协议版本。
	BuildTaskEventV1 = "rag.document.build.v1"
	// BuildTaskSchemaV1 是文档构建消息正文的结构版本。
	BuildTaskSchemaV1 = 1
)

// BuildTask 保存一个文档版本的可恢复构建状态。
type BuildTask struct {
	ID                int64          // ID 是数据库生成的任务标识。
	OwnerID           uint           // OwnerID 是有权查询、取消和重试任务的系统用户。
	DocumentVersionID int64          // DocumentVersionID 指向待构建的不可变文档版本。
	RetryOfTaskID     *int64         // RetryOfTaskID 指向显式重试来源；首次构建时为空。
	IndexVersionID    string         // IndexVersionID 是本次写入的 staging 索引版本。
	PipelineVersion   string         // PipelineVersion 固定解析、切片和向量配置版本。
	IdempotencyKey    string         // IdempotencyKey 阻止同一构建请求重复创建任务。
	Status            BuildTaskState // Status 是任务当前生命周期状态。
	Stage             string         // Stage 是当前 Pipeline 阶段，初始为 queued。
	Progress          int            // Progress 是 0 至 100 的可观测完成百分比。
	AttemptCount      int            // AttemptCount 是已经领取执行的次数。
	MaxAttempts       int            // MaxAttempts 是进入失败终态前允许的最大执行次数。
	LeaseOwner        string         // LeaseOwner 是当前持有任务的 Worker 实例。
	LeaseExpiresAt    *time.Time     // LeaseExpiresAt 是任务可被其他 Worker 恢复的时间。
	HeartbeatAt       *time.Time     // HeartbeatAt 是持有者最后一次续租时间。
	CancelRequested   bool           // CancelRequested 表示运行任务应尽快停止。
	LastErrorCode     string         // LastErrorCode 是稳定的失败分类，不保存凭据。
	LastErrorMessage  string         // LastErrorMessage 是截断后的诊断信息。
	CompletedAt       *time.Time     // CompletedAt 是任务进入成功、失败或取消终态的时间。
	CreatedAt         time.Time      // CreatedAt 是任务创建时间。
	UpdatedAt         time.Time      // UpdatedAt 是任务最后状态更新时间。
}

// BuildTaskClaimState 描述 Consumer 收到消息后的幂等领取结果。
type BuildTaskClaimState string

const (
	// BuildTaskClaimed 表示当前 Worker 已获得执行租约。
	BuildTaskClaimed BuildTaskClaimState = "claimed"
	// BuildTaskDuplicate 表示任务已进入终态，重复消息应直接确认。
	BuildTaskDuplicate BuildTaskClaimState = "duplicate"
	// BuildTaskBusy 表示其他 Worker 仍持有有效租约，消息应延后重试。
	BuildTaskBusy BuildTaskClaimState = "busy"
)

// BuildTaskClaim 保存一次幂等领取的任务快照和处理决定。
type BuildTaskClaim struct {
	State BuildTaskClaimState // State 决定 Consumer 执行、确认或延后消息。
	Task  BuildTask           // Task 是 PostgreSQL 中的最新事实状态。
}

// BuildTaskFailure 保存执行失败后的数据库状态和消息处理决定。
type BuildTaskFailure struct {
	Task      BuildTask // Task 是失败状态更新后的任务快照。
	WillRetry bool      // WillRetry 表示任务已重新排队，应投递延迟重试消息。
}

// OutboxEvent 保存等待 Publisher Confirm 的业务事件。
type OutboxEvent struct {
	ID             int64      // ID 同时作为 RabbitMQ Message ID。
	IdempotencyKey string     // IdempotencyKey 阻止同一业务事件重复创建。
	AggregateType  string     // AggregateType 标识事件所属领域对象类型。
	AggregateID    string     // AggregateID 是领域对象的稳定标识。
	EventType      string     // EventType 是带版本的消息协议名称。
	SchemaVersion  int        // SchemaVersion 是消息正文结构版本。
	RoutingKey     string     // RoutingKey 选择 RabbitMQ 任务队列。
	Payload        []byte     // Payload 只保存任务定位信息，不包含文档原文或凭据。
	TraceContext   []byte     // TraceContext 只保存 W3C traceparent/tracestate，不包含业务上下文。
	Status         string     // Status 是 pending、publishing 或 published。
	AttemptCount   int        // AttemptCount 是 Outbox Relay 领取次数。
	NextAttemptAt  time.Time  // NextAttemptAt 是失败后允许再次领取的时间。
	LeaseOwner     string     // LeaseOwner 是当前发布者实例。
	LeaseExpiresAt *time.Time // LeaseExpiresAt 到期后允许其他实例恢复发布。
	LastError      string     // LastError 是截断后的最近一次发布错误。
	PublishedAt    *time.Time // PublishedAt 是收到 Broker Confirm 后的落库时间。
	CreatedAt      time.Time  // CreatedAt 是事件创建时间。
	UpdatedAt      time.Time  // UpdatedAt 是事件最后状态更新时间。
}

// CreateBuildTaskRequest 描述事务内创建构建任务和 Outbox 所需的不变量。
type CreateBuildTaskRequest struct {
	OwnerID           uint   // OwnerID 必须是发起构建的系统用户。
	DocumentVersionID int64  // DocumentVersionID 必须指向已持久化的不可变文档版本。
	RetryOfTaskID     *int64 // RetryOfTaskID 仅在管理端显式重试时记录来源任务。
	IndexVersionID    string // IndexVersionID 必须是尚未发布的 staging 版本。
	PipelineVersion   string // PipelineVersion 固定本次构建参数快照。
	IdempotencyKey    string // IdempotencyKey 由文档版本和 Pipeline 配置共同生成。
	MaxAttempts       int    // MaxAttempts 必须大于零。
}

// Validate 拒绝无法安全排队或恢复的构建请求。
func (r CreateBuildTaskRequest) Validate() error {
	if r.OwnerID == 0 {
		return errors.New("构建任务缺少所属用户")
	}
	if r.DocumentVersionID <= 0 {
		return errors.New("构建任务缺少文档版本")
	}
	if strings.TrimSpace(r.IndexVersionID) == "" || strings.TrimSpace(r.PipelineVersion) == "" {
		return errors.New("构建任务缺少索引版本或 Pipeline 版本")
	}
	if strings.TrimSpace(r.IdempotencyKey) == "" {
		return errors.New("构建任务缺少幂等键")
	}
	if r.MaxAttempts <= 0 {
		return errors.New("构建任务最大尝试次数必须大于零")
	}
	if r.RetryOfTaskID != nil && *r.RetryOfTaskID <= 0 {
		return errors.New("构建任务重试来源无效")
	}
	return nil
}

// BuildTaskMessage 是 RabbitMQ 中只携带任务定位信息的稳定消息正文。
type BuildTaskMessage struct {
	SchemaVersion     int   `json:"schemaVersion"`     // SchemaVersion 决定 Consumer 使用的解码规则。
	TaskID            int64 `json:"taskId"`            // TaskID 指向 PostgreSQL 中的事实任务。
	DocumentVersionID int64 `json:"documentVersionId"` // DocumentVersionID 用于拒绝错误关联的消息。
}

// EncodeBuildTaskMessage 生成不包含原文或凭据的任务消息。
func EncodeBuildTaskMessage(task BuildTask) ([]byte, error) {
	if task.ID <= 0 || task.DocumentVersionID <= 0 {
		return nil, errors.New("构建任务消息缺少任务或文档版本")
	}
	body, err := json.Marshal(BuildTaskMessage{
		SchemaVersion: BuildTaskSchemaV1, TaskID: task.ID, DocumentVersionID: task.DocumentVersionID,
	})
	if err != nil {
		return nil, fmt.Errorf("编码构建任务消息: %w", err)
	}
	return body, nil
}

// DecodeBuildTaskMessage 严格校验来自 RabbitMQ 的任务定位消息。
func DecodeBuildTaskMessage(body []byte) (BuildTaskMessage, error) {
	var message BuildTaskMessage
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&message); err != nil {
		return BuildTaskMessage{}, fmt.Errorf("解析构建任务消息: %w", err)
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		if err == nil {
			return BuildTaskMessage{}, errors.New("构建任务消息包含多个 JSON 值")
		}
		return BuildTaskMessage{}, fmt.Errorf("解析构建任务消息尾部: %w", err)
	}
	if message.SchemaVersion != BuildTaskSchemaV1 {
		return BuildTaskMessage{}, fmt.Errorf("不支持的构建任务消息版本: %d", message.SchemaVersion)
	}
	if message.TaskID <= 0 || message.DocumentVersionID <= 0 {
		return BuildTaskMessage{}, errors.New("构建任务消息缺少任务或文档版本")
	}
	return message, nil
}
