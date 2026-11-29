package response

import (
	"time"

	"github.com/gcc798/xianyu.bot/internal/rag"
)

// RAGBuildTask 是管理端可见的知识构建状态，不包含 Worker 租约标识和内部错误详情。
type RAGBuildTask struct {
	ID                int64              `json:"id"`                      // ID 是任务标识。
	DocumentVersionID int64              `json:"documentVersionId"`       // DocumentVersionID 是被构建的文档版本。
	RetryOfTaskID     *int64             `json:"retryOfTaskId,omitempty"` // RetryOfTaskID 是显式重试来源。
	IndexVersionID    string             `json:"indexVersionId"`          // IndexVersionID 是 staging 索引版本。
	PipelineVersion   string             `json:"pipelineVersion"`         // PipelineVersion 是构建参数快照版本。
	Status            rag.BuildTaskState `json:"status"`                  // Status 是任务生命周期状态。
	Stage             string             `json:"stage"`                   // Stage 是当前 Pipeline 阶段。
	Progress          int                `json:"progress"`                // Progress 是 0 至 100 的完成百分比。
	AttemptCount      int                `json:"attemptCount"`            // AttemptCount 是已执行次数。
	MaxAttempts       int                `json:"maxAttempts"`             // MaxAttempts 是自动重试上限。
	CancelRequested   bool               `json:"cancelRequested"`         // CancelRequested 表示运行任务正在协作取消。
	LastErrorCode     string             `json:"lastErrorCode,omitempty"` // LastErrorCode 是不含敏感详情的失败分类。
	CompletedAt       *time.Time         `json:"completedAt,omitempty"`   // CompletedAt 是进入终态的时间。
	CreatedAt         time.Time          `json:"createdAt"`               // CreatedAt 是任务创建时间。
	UpdatedAt         time.Time          `json:"updatedAt"`               // UpdatedAt 是最近状态更新时间。
}

// NewRAGBuildTask 从领域任务生成不暴露内部租约信息的管理端响应。
func NewRAGBuildTask(task rag.BuildTask) RAGBuildTask {
	return RAGBuildTask{
		ID: task.ID, DocumentVersionID: task.DocumentVersionID, RetryOfTaskID: task.RetryOfTaskID,
		IndexVersionID: task.IndexVersionID, PipelineVersion: task.PipelineVersion,
		Status: task.Status, Stage: task.Stage, Progress: task.Progress,
		AttemptCount: task.AttemptCount, MaxAttempts: task.MaxAttempts,
		CancelRequested: task.CancelRequested, LastErrorCode: task.LastErrorCode,
		CompletedAt: task.CompletedAt, CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt,
	}
}
