package api

import (
	"github.com/gcc798/xianyu.bot/internal/model/request"
	"github.com/gcc798/xianyu.bot/internal/model/response"
	"github.com/gcc798/xianyu.bot/internal/security"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// RAGTaskAPI 处理当前用户的知识构建任务查询、取消和显式重试。
type RAGTaskAPI struct {
	tasks *service.RAGTask // tasks 在业务边界校验 owner_id。
}

// NewRAGTaskAPI 创建知识构建任务 HTTP 处理器。
func NewRAGTaskAPI(tasks *service.RAGTask) *RAGTaskAPI {
	return &RAGTaskAPI{tasks: tasks}
}

// Get 返回当前用户名下的知识构建任务。
func (a *RAGTaskAPI) Get(c *gin.Context) {
	var input request.RAGTaskID
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	task, err := a.tasks.Get(c.Request.Context(), security.GetUserID(c), input.ID)
	if err != nil {
		failRAGTask("获取知识构建任务失败", err, c)
		return
	}
	response.OkWithData(response.NewRAGBuildTask(task), c)
}

// Cancel 请求取消当前用户名下的知识构建任务。
func (a *RAGTaskAPI) Cancel(c *gin.Context) {
	var input request.RAGTaskID
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.tasks.Cancel(c.Request.Context(), security.GetUserID(c), input.ID); err != nil {
		failRAGTask("取消知识构建任务失败", err, c)
		return
	}
	response.OkWithMessage("已请求取消", c)
}

// Retry 为当前用户名下的失败或取消任务创建新的构建尝试。
func (a *RAGTaskAPI) Retry(c *gin.Context) {
	var input request.RetryRAGTask
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	task, err := a.tasks.Retry(c.Request.Context(), security.GetUserID(c), input.ID, input.IdempotencyKey)
	if err != nil {
		failRAGTask("重试知识构建任务失败", err, c)
		return
	}
	response.OkWithDetailed(response.NewRAGBuildTask(task), "已创建重试任务", c)
}

func failRAGTask(message string, err error, c *gin.Context) {
	zap.L().Error(message, zap.Error(err))
	response.FailWithMessage(message, c)
}
