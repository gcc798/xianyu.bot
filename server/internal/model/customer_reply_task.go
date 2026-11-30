package model

import (
	"encoding/json"
	"time"
)

const (
	// CustomerReplyTaskPending 表示客服建议任务等待 Worker 领取。
	CustomerReplyTaskPending = "pending"
	// CustomerReplyTaskRunning 表示 Worker 正在生成建议。
	CustomerReplyTaskRunning = "running"
	// CustomerReplyTaskReady 表示建议已生成并等待人工审核。
	CustomerReplyTaskReady = "ready"
	// CustomerReplyTaskNeedsHuman 表示问题需要实时业务数据或证据不足。
	CustomerReplyTaskNeedsHuman = "needs_human"
	// CustomerReplyTaskFailed 表示建议生成达到重试上限。
	CustomerReplyTaskFailed = "failed"
	// CustomerReplyTaskCancelled 表示任务被新消息、人工接管或取消操作终止。
	CustomerReplyTaskCancelled = "cancelled"
)

// CustomerReplyTask 持久化入站消息触发的人工审核客服建议任务。
type CustomerReplyTask struct {
	ID              uint            `json:"id" gorm:"primarykey"`                                                                                                                // ID 是客服任务标识。
	OwnerID         uint            `json:"-" gorm:"not null;index:idx_xy_customer_reply_tasks_owner_status"`                                                                    // OwnerID 是任务所属系统用户。
	AccountID       uint            `json:"accountId" gorm:"not null;index:idx_xy_customer_reply_tasks_session_status;index:idx_xy_customer_reply_tasks_session_order"`          // AccountID 是接收消息的闲鱼账号。
	ProductID       uint            `json:"productId" gorm:"not null;default:0;index"`                                                                                           // ProductID 是消息到达时匹配的 owner 商品，0 表示仅账号范围。
	MessageID       uint            `json:"messageId" gorm:"not null;uniqueIndex:idx_xy_customer_reply_tasks_message"`                                                           // MessageID 是幂等触发消息标识。
	MessageTime     int64           `json:"-" gorm:"not null;default:0;index:idx_xy_customer_reply_tasks_session_order"`                                                         // MessageTime 用闲鱼消息时间决定同会话的新旧顺序。
	SessionID       string          `json:"sessionId" gorm:"size:255;not null;index:idx_xy_customer_reply_tasks_session_status;index:idx_xy_customer_reply_tasks_session_order"` // SessionID 用于同会话串行和取消。
	Status          string          `json:"status" gorm:"size:32;not null;index:idx_xy_customer_reply_tasks_owner_status;index:idx_xy_customer_reply_tasks_session_status"`      // Status 是任务生命周期状态。
	AttemptCount    int             `json:"-" gorm:"not null;default:0"`                                                                                                         // AttemptCount 是已领取次数。
	MaxAttempts     int             `json:"-" gorm:"not null;default:3"`                                                                                                         // MaxAttempts 是 Worker 最大尝试次数。
	LeaseOwner      string          `json:"-" gorm:"size:255"`                                                                                                                   // LeaseOwner 是当前 Worker 实例标识。
	LeaseExpiresAt  *time.Time      `json:"-"`                                                                                                                                   // LeaseExpiresAt 是当前任务租约的 UTC 过期时间。
	CancelRequested bool            `json:"-" gorm:"not null;default:false"`                                                                                                     // CancelRequested 表示任务应停止生成。
	Result          json.RawMessage `json:"result,omitempty" gorm:"serializer:json;type:jsonb"`                                                                                  // Result 是待人工审核的答案与证据快照。
	ErrorCode       string          `json:"errorCode,omitempty" gorm:"size:64"`                                                                                                  // ErrorCode 仅保存稳定错误分类，不保存外部错误原文。
	CompletedAt     *time.Time      `json:"completedAt,omitempty"`                                                                                                               // CompletedAt 是任务进入终态的时间。
	CreatedAt       time.Time       `json:"createdAt"`                                                                                                                           // CreatedAt 是任务创建时间。
	UpdatedAt       time.Time       `json:"updatedAt"`                                                                                                                           // UpdatedAt 是任务最后更新时间。
}

// TableName 返回客服建议任务表名。
func (CustomerReplyTask) TableName() string { return "xy_customer_reply_tasks" }
