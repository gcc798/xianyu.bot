package api

import (
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/model/request"
	"github.com/gcc798/xianyu.bot/internal/model/response"
	"github.com/gcc798/xianyu.bot/internal/security"
	"github.com/gcc798/xianyu.bot/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const ragAdministratorAuthorityID = 888

// RAGKnowledgeAPI 处理知识库、商品绑定和 FAQ/文本来源请求。
type RAGKnowledgeAPI struct {
	knowledge *service.RAGKnowledge
}

// NewRAGKnowledgeAPI 创建知识库 HTTP 处理器。
func NewRAGKnowledgeAPI(knowledge *service.RAGKnowledge) *RAGKnowledgeAPI {
	return &RAGKnowledgeAPI{knowledge: knowledge}
}

// ListKnowledgeBases 返回当前用户拥有的知识库。
func (a *RAGKnowledgeAPI) ListKnowledgeBases(c *gin.Context) {
	knowledgeBases, err := a.knowledge.ListKnowledgeBases(c.Request.Context(), security.GetUserID(c), security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("查询知识库失败", err, c)
		return
	}
	response.OkWithData(knowledgeBases, c)
}

// ListDocuments 返回当前用户可管理的文本来源。
func (a *RAGKnowledgeAPI) ListDocuments(c *gin.Context) {
	var input request.RAGDocumentsSearch
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	documents, err := a.knowledge.ListDocuments(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("查询知识来源失败", err, c)
		return
	}
	response.OkWithData(documents, c)
}

// ListBuildTasks 返回当前用户知识库中的最近构建任务。
func (a *RAGKnowledgeAPI) ListBuildTasks(c *gin.Context) {
	var input request.RAGKnowledgeTasksSearch
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	tasks, err := a.knowledge.ListBuildTasks(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID)
	if err != nil {
		failRAGKnowledge("查询知识库构建任务失败", err, c)
		return
	}
	result := make([]response.RAGBuildTask, 0, len(tasks))
	for _, task := range tasks {
		result = append(result, response.NewRAGBuildTask(task))
	}
	response.OkWithData(result, c)
}

// ListIndexVersions 返回指定知识库的版本历史。
func (a *RAGKnowledgeAPI) ListIndexVersions(c *gin.Context) {
	var input request.RAGKnowledgeTasksSearch
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	versions, err := a.knowledge.ListIndexVersions(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("查询知识库索引历史失败", err, c)
		return
	}
	response.OkWithData(versions, c)
}

// RollbackIndex 确认后将知识库切回指定的保留索引版本。
func (a *RAGKnowledgeAPI) RollbackIndex(c *gin.Context) {
	var input struct {
		KnowledgeBaseID uint   `json:"knowledgeBaseId" binding:"required,gt=0"`
		IndexVersionID  string `json:"indexVersionId" binding:"required,max=128"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.knowledge.RollbackIndex(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.IndexVersionID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID); err != nil {
		failRAGKnowledge("回滚知识库索引失败", err, c)
		return
	}
	response.OkWithMessage("知识库索引已回滚", c)
}

// CreateKnowledgeBase 按认证用户和角色创建知识库。
func (a *RAGKnowledgeAPI) CreateKnowledgeBase(c *gin.Context) {
	var input request.CreateRAGKnowledgeBase
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	kb, err := a.knowledge.CreateKnowledgeBase(
		c.Request.Context(), security.GetUserID(c), security.GetUserAuthorityID(c) == ragAdministratorAuthorityID,
		input.Scope, input.AccountID, input.Name, input.Description,
	)
	if err != nil {
		failRAGKnowledge("创建知识库失败", err, c)
		return
	}
	response.OkWithDetailed(kb, "已创建知识库", c)
}

// CreateTextDocument 保存 FAQ/文本来源并返回异步构建任务。
func (a *RAGKnowledgeAPI) CreateTextDocument(c *gin.Context) {
	var input request.CreateRAGTextDocument
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	build, err := a.knowledge.CreateTextDocument(
		c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.SourceType, input.Title, input.Content,
		security.GetUserAuthorityID(c) == ragAdministratorAuthorityID,
	)
	if err != nil {
		failRAGKnowledge("创建知识来源失败", err, c)
		return
	}
	response.OkWithDetailed(map[string]any{
		"document": build.Document, "documentVersion": build.DocumentVersion,
		"indexVersion": build.IndexVersion, "task": response.NewRAGBuildTask(build.Task),
	}, "知识来源已排入构建队列", c)
}

// CreateFileDocument 接收受限大小的文件并将其交由 RustFS 与异步解析 Pipeline。
func (a *RAGKnowledgeAPI) CreateFileDocument(c *gin.Context) {
	const maxUploadBytes = 25 << 20
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadBytes+(1<<20))
	file, header, err := c.Request.FormFile("file")
	if err != nil {
		response.FailWithMessage("文件上传无效或超过 25 MiB 限制", c)
		return
	}
	defer file.Close()
	knowledgeBaseID, err := strconv.ParseUint(c.Request.FormValue("knowledgeBaseId"), 10, 64)
	if err != nil || knowledgeBaseID == 0 {
		response.FailWithMessage("知识库参数无效", c)
		return
	}
	content, err := io.ReadAll(io.LimitReader(file, maxUploadBytes+1))
	if err != nil {
		response.FailWithMessage("读取上传文件失败", c)
		return
	}
	if len(content) == 0 || len(content) > maxUploadBytes {
		response.FailWithMessage("文件不能为空且不能超过 25 MiB", c)
		return
	}
	switch strings.ToLower(filepath.Ext(header.Filename)) {
	case ".pdf", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".txt", ".md", ".html", ".csv", ".json":
	default:
		response.FailWithMessage("仅支持 PDF、Office、TXT、Markdown、HTML、CSV 和 JSON 文件", c)
		return
	}
	contentType := http.DetectContentType(content[:min(len(content), 512)])
	title := strings.TrimSpace(c.Request.FormValue("title"))
	if title == "" {
		title = filepath.Base(header.Filename)
	}
	if len([]rune(title)) > 500 {
		response.FailWithMessage("文件标题不能超过 500 个字符", c)
		return
	}
	build, err := a.knowledge.CreateFileDocument(
		c.Request.Context(), security.GetUserID(c), security.GetUserAuthorityID(c) == ragAdministratorAuthorityID,
		uint(knowledgeBaseID), title, contentType, content,
	)
	if err != nil {
		failRAGKnowledge("上传知识文件失败", err, c)
		return
	}
	response.OkWithDetailed(map[string]any{
		"document": build.Document, "documentVersion": build.DocumentVersion,
		"indexVersion": build.IndexVersion, "task": response.NewRAGBuildTask(build.Task),
	}, "文件已上传并排入构建队列", c)
}

// BindProduct 将商品绑定到当前用户的商品级知识库。
func (a *RAGKnowledgeAPI) BindProduct(c *gin.Context) {
	var input request.BindRAGKnowledgeProduct
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.knowledge.BindProduct(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.ProductID); err != nil {
		failRAGKnowledge("绑定商品失败", err, c)
		return
	}
	response.OkWithMessage("商品已绑定", c)
}

// UnbindProduct 撤销商品对知识库的访问绑定。
func (a *RAGKnowledgeAPI) UnbindProduct(c *gin.Context) {
	var input request.BindRAGKnowledgeProduct
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	if err := a.knowledge.UnbindProduct(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.ProductID); err != nil {
		failRAGKnowledge("解绑商品失败", err, c)
		return
	}
	response.OkWithMessage("商品已解绑", c)
}

// CreateProductSnapshot 将已绑定商品当前快照排入知识构建队列。
func (a *RAGKnowledgeAPI) CreateProductSnapshot(c *gin.Context) {
	var input request.CreateRAGProductSnapshot
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	build, err := a.knowledge.CreateProductSnapshot(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.ProductID)
	if err != nil {
		failRAGKnowledge("创建商品知识快照失败", err, c)
		return
	}
	response.OkWithDetailed(map[string]any{
		"document": build.Document, "documentVersion": build.DocumentVersion,
		"indexVersion": build.IndexVersion, "task": response.NewRAGBuildTask(build.Task),
	}, "商品快照已排入构建队列", c)
}

// Search 检索当前用户账号和商品获准使用的已发布知识，并返回来源证据。
func (a *RAGKnowledgeAPI) Search(c *gin.Context) {
	var input request.SearchRAGKnowledge
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	topK := input.TopK
	if topK == 0 {
		topK = 8
	}
	tokenBudget := input.TokenBudget
	if tokenBudget == 0 {
		tokenBudget = 2400
	}
	result, err := a.knowledge.SearchWithProfile(c.Request.Context(), security.GetUserID(c), input.AccountID, input.ProductID, input.Query, topK, tokenBudget, input.ProfileID)
	if err != nil {
		failRAGKnowledge("检索知识失败", err, c)
		return
	}
	response.OkWithData(result, c)
}

// ListRetrievalProfiles 返回本服务支持的固定检索策略。
func (a *RAGKnowledgeAPI) ListRetrievalProfiles(c *gin.Context) {
	profiles, err := a.knowledge.RetrievalProfiles(c.Request.Context())
	if err != nil {
		failRAGKnowledge("查询检索策略失败", err, c)
		return
	}
	response.OkWithData(profiles, c)
}

// CreateRetrievalProfile 仅允许管理员追加新的不可变检索实验配置。
func (a *RAGKnowledgeAPI) CreateRetrievalProfile(c *gin.Context) {
	if security.GetUserAuthorityID(c) != ragAdministratorAuthorityID {
		response.FailWithMessage("仅管理员可以新增检索策略", c)
		return
	}
	var input request.CreateRAGRetrievalProfile
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	profile, err := a.knowledge.CreateRetrievalProfile(c.Request.Context(), model.RAGRetrievalProfile{
		ID: input.ID, Version: input.Version, RRFConstant: input.RRFConstant,
		RewriteQueries: input.RewriteQueries, ExpandParents: input.ExpandParents, Rerank: input.Rerank,
	})
	if err != nil {
		failRAGKnowledge("新增检索策略失败", err, c)
		return
	}
	response.OkWithDetailed(profile, "已新增检索策略", c)
}

// PreviewChunks 展示当前已发布索引中的文档切片。
func (a *RAGKnowledgeAPI) PreviewChunks(c *gin.Context) {
	var input request.RAGDocumentMutation
	if err := c.ShouldBindQuery(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	chunks, err := a.knowledge.PreviewChunks(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.DocumentID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("查询文档切片失败", err, c)
		return
	}
	response.OkWithData(chunks, c)
}

// RebuildKnowledgeBase 为知识库当前来源创建完整的新索引版本。
func (a *RAGKnowledgeAPI) RebuildKnowledgeBase(c *gin.Context) {
	var input request.RebuildRAGKnowledgeBase
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	build, err := a.knowledge.RebuildKnowledgeBase(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("创建知识库重建任务失败", err, c)
		return
	}
	response.OkWithDetailed(map[string]any{"indexVersion": build.IndexVersion, "task": response.NewRAGBuildTask(build.Task)}, "已创建知识库重建任务", c)
}

// DeleteDocument 软删除来源并异步构建不再包含该来源的新索引版本。
func (a *RAGKnowledgeAPI) DeleteDocument(c *gin.Context) {
	var input request.RAGDocumentMutation
	if err := c.ShouldBindJSON(&input); err != nil {
		response.FailWithMessage(err.Error(), c)
		return
	}
	build, err := a.knowledge.DeleteDocument(c.Request.Context(), security.GetUserID(c), input.KnowledgeBaseID, input.DocumentID, security.GetUserAuthorityID(c) == ragAdministratorAuthorityID)
	if err != nil {
		failRAGKnowledge("删除知识来源失败", err, c)
		return
	}
	response.OkWithDetailed(map[string]any{"document": build.Document, "indexVersion": build.IndexVersion, "task": response.NewRAGBuildTask(build.Task)}, "来源已删除并排入索引更新", c)
}

func failRAGKnowledge(message string, err error, c *gin.Context) {
	zap.L().Error(message, zap.Error(err))
	response.FailWithMessage(message, c)
}
