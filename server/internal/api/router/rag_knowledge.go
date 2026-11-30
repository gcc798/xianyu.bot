package router

import (
	"github.com/gcc798/xianyu.bot/internal/api"
	"github.com/gin-gonic/gin"
)

// RAGKnowledgeRouter 注册知识库管理和构建请求路由。
type RAGKnowledgeRouter struct {
	api *api.API
}

// NewRAGKnowledgeRouter 创建知识库管理路由。
func NewRAGKnowledgeRouter(api *api.API) *RAGKnowledgeRouter {
	return &RAGKnowledgeRouter{api: api}
}

// Init 注册鉴权后的知识库管理入口。
func (r *RAGKnowledgeRouter) Init(private *gin.RouterGroup) {
	group := private.Group("xy/rag")
	group.GET("knowledge-bases", r.api.RAGKnowledge.ListKnowledgeBases)
	group.GET("profiles", r.api.RAGKnowledge.ListRetrievalProfiles)
	group.POST("profiles", r.api.RAGKnowledge.CreateRetrievalProfile)
	group.GET("documents", r.api.RAGKnowledge.ListDocuments)
	group.GET("tasks", r.api.RAGKnowledge.ListBuildTasks)
	group.GET("knowledge-bases/index-versions", r.api.RAGKnowledge.ListIndexVersions)
	group.POST("knowledge-bases", r.api.RAGKnowledge.CreateKnowledgeBase)
	group.POST("documents/text", r.api.RAGKnowledge.CreateTextDocument)
	group.POST("documents/file", r.api.RAGKnowledge.CreateFileDocument)
	group.PUT("knowledge-bases/products", r.api.RAGKnowledge.BindProduct)
	group.DELETE("knowledge-bases/products", r.api.RAGKnowledge.UnbindProduct)
	group.POST("documents/product-snapshot", r.api.RAGKnowledge.CreateProductSnapshot)
	group.POST("query", r.api.RAGKnowledge.Search)
	group.GET("chunks", r.api.RAGKnowledge.PreviewChunks)
	group.POST("knowledge-bases/rebuild", r.api.RAGKnowledge.RebuildKnowledgeBase)
	group.POST("knowledge-bases/rollback", r.api.RAGKnowledge.RollbackIndex)
	group.POST("documents/delete", r.api.RAGKnowledge.DeleteDocument)
}
