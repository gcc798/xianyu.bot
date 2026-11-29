package router

import (
	"github.com/gcc798/xianyu.bot/internal/api"
	"github.com/gin-gonic/gin"
)

// RAGTaskRouter 注册知识构建任务管理路由。
type RAGTaskRouter struct {
	api *api.API // api 提供知识构建任务处理器。
}

// NewRAGTaskRouter 创建知识构建任务路由模块。
func NewRAGTaskRouter(api *api.API) *RAGTaskRouter {
	return &RAGTaskRouter{api: api}
}

// Init 注册鉴权后的任务查询、取消和显式重试入口。
func (r *RAGTaskRouter) Init(private *gin.RouterGroup) {
	group := private.Group("xy/rag/tasks")
	group.GET("detail", r.api.RAGTask.Get)
	group.POST("cancel", r.api.RAGTask.Cancel)
	group.POST("retry", r.api.RAGTask.Retry)
}
