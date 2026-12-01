package service

import (
	"context"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/rag"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"gorm.io/gorm"
)

// RAGTask 管理当前用户可见的知识构建任务，不负责执行后台 Pipeline。
type RAGTask struct {
	store *ragstore.RAGTaskStore // store 原子维护任务、重试链路和 Outbox。
}

// NewRAGTask 创建复用业务数据库的任务服务。
func NewRAGTask(db *gorm.DB) *RAGTask {
	return &RAGTask{store: ragstore.NewRAGTaskStore(db)}
}

// Get 返回 ownerID 名下的指定构建任务。
func (s *RAGTask) Get(ctx context.Context, ownerID uint, taskID int64) (rag.BuildTask, error) {
	if ownerID == 0 || taskID <= 0 {
		return rag.BuildTask{}, rag.ErrInvalidRequest
	}
	return s.store.GetOwnedBuildTask(ctx, ownerID, taskID)
}

// Cancel 请求停止 ownerID 名下的排队或运行任务；运行任务由心跳协作取消。
func (s *RAGTask) Cancel(ctx context.Context, ownerID uint, taskID int64) error {
	if ownerID == 0 || taskID <= 0 {
		return rag.ErrInvalidRequest
	}
	return s.store.RequestOwnedBuildTaskCancellation(ctx, ownerID, taskID)
}

// Retry 为 ownerID 名下的失败或取消任务创建新任务和 Outbox，重复请求返回同一新任务。
func (s *RAGTask) Retry(ctx context.Context, ownerID uint, taskID int64, idempotencyKey string) (rag.BuildTask, error) {
	if ownerID == 0 || taskID <= 0 || strings.TrimSpace(idempotencyKey) == "" {
		return rag.BuildTask{}, rag.ErrInvalidRequest
	}
	task, _, err := s.store.RetryOwnedBuildTask(ctx, ownerID, taskID, idempotencyKey)
	return task, err
}
