package request

// RAGTaskID 标识当前用户名下的知识构建任务。
type RAGTaskID struct {
	ID int64 `json:"id" form:"id" binding:"required,gt=0"` // ID 是知识构建任务主键。
}

// RetryRAGTask 描述一次具备幂等保护的管理端显式重试。
type RetryRAGTask struct {
	ID             int64  `json:"id" binding:"required,gt=0"`                // ID 是失败或取消的来源任务。
	IdempotencyKey string `json:"idempotencyKey" binding:"required,max=255"` // IdempotencyKey 由调用端为本次重试稳定生成。
}
