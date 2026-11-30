package api

import (
	"strconv"

	xyRequest "github.com/gcc798/xianyu.bot/internal/model/request"
	"github.com/gcc798/xianyu.bot/internal/model/response"
	"github.com/gcc798/xianyu.bot/internal/security"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gin-gonic/gin"
)

// MessageAPI 处理消息 HTTP 请求。
type MessageAPI struct {
	svc *service.Service // svc 提供业务能力。
}

// SuggestReply 依据当前会话可访问的知识生成客服建议，不会自动发送。
// @Tags XyMessage
// @Summary 生成带知识证据的人工回复建议
// @Security ApiKeyAuth
// @Produce application/json
// @Param id path int true "入站消息 ID"
// @Success 200 {object} response.Response{data=map[string]interface{},msg=string} "建议已生成或证据不足"
// @Router /xy/message/{id}/suggestion [post]
func (a *MessageAPI) SuggestReply(c *gin.Context) {
	messageID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || messageID == 0 {
		response.FailWithMessage("消息 ID 无效", c)
		return
	}
	suggestion, err := a.svc.Message.SuggestReply(c.Request.Context(), security.GetUserID(c), uint(messageID))
	if err != nil {
		failAccount("生成客服建议失败", err, c)
		return
	}
	response.OkWithDetailed(suggestion, "建议已生成", c)
}

// CustomerReplyTask 查询消息对应的异步客服建议任务状态。
// @Tags XyMessage
// @Summary 查询人工审核客服建议任务
// @Security ApiKeyAuth
// @Produce application/json
// @Param id path int true "入站消息 ID"
// @Success 200 {object} response.Response{data=model.CustomerReplyTask,msg=string}
// @Router /xy/message/{id}/customer-task [get]
func (a *MessageAPI) CustomerReplyTask(c *gin.Context) {
	messageID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || messageID == 0 {
		response.FailWithMessage("消息 ID 无效", c)
		return
	}
	task, err := a.svc.Message.CustomerReplyTask(c.Request.Context(), security.GetUserID(c), uint(messageID))
	if err != nil {
		failAccount("查询客服建议任务失败", err, c)
		return
	}
	response.OkWithDetailed(task, "客服建议任务状态", c)
}

// NewMessageAPI 创建 MessageAPI。
func NewMessageAPI(svc *service.Service) *MessageAPI { return &MessageAPI{svc: svc} }

// List 分页获取当前用户的闲鱼消息
// @Tags XyMessage
// @Summary 分页获取当前用户的闲鱼消息
// @Security ApiKeyAuth
// @Produce application/json
// @Param data query xyRequest.MessageSearch true "分页与筛选条件"
// @Success 200 {object} response.Response{data=response.PageResult,msg=string} "获取成功"
// @Router /xy/message/list [get]
func (a *MessageAPI) List(c *gin.Context) {
	var input xyRequest.MessageSearch
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	list, total, err := a.svc.Message.List(c.Request.Context(), security.GetUserID(c), input)
	if err != nil {
		failAccount("获取闲鱼消息失败", err, c)
		return
	}
	response.OkWithDetailed(response.PageResult{List: list, Total: total, Page: input.Page, PageSize: input.PageSize}, "获取成功", c)
}

// Reply 在指定会话中发送人工文本回复
// @Tags XyMessage
// @Summary 发送人工文本回复
// @Security ApiKeyAuth
// @Accept application/json
// @Produce application/json
// @Param data body xyRequest.SendMessage true "回复内容"
// @Success 200 {object} response.Response{msg=string} "发送成功"
// @Router /xy/message/reply [post]
func (a *MessageAPI) Reply(c *gin.Context) {
	var input xyRequest.SendMessage
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.svc.Message.Reply(c.Request.Context(), security.GetUserID(c), input); err != nil {
		failAccount("发送闲鱼消息失败", err, c)
		return
	}
	response.OkWithMessage("发送成功，当前会话已转为人工接管", c)
}

// UpdateTakeover 更新会话人工接管状态
// @Tags XyMessage
// @Summary 更新会话人工接管状态
// @Security ApiKeyAuth
// @Accept application/json
// @Produce application/json
// @Param data body xyRequest.UpdateTakeover true "接管状态"
// @Success 200 {object} response.Response{msg=string} "更新成功"
// @Router /xy/message/takeover [put]
func (a *MessageAPI) UpdateTakeover(c *gin.Context) {
	var input xyRequest.UpdateTakeover
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.svc.Message.UpdateTakeover(c.Request.Context(), security.GetUserID(c), input); err != nil {
		failAccount("更新人工接管状态失败", err, c)
		return
	}
	response.OkWithMessage("更新成功", c)
}
