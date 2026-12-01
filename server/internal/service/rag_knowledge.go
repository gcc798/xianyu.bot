package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/gcc798/xianyu.bot/internal/model"
	"github.com/gcc798/xianyu.bot/internal/rag"
	ragretrieval "github.com/gcc798/xianyu.bot/internal/rag/retrieval"
	ragstore "github.com/gcc798/xianyu.bot/internal/rag/store"
	"gorm.io/gorm"
)

// RAGKnowledge 处理知识库归属校验和异步构建请求。
type RAGKnowledge struct {
	store     *ragstore.RAGKnowledgeStore
	retrieval *ragretrieval.RAGRetrievalService
	profiles  *ragstore.RAGRetrievalProfileStore
	settings  RAGKnowledgeSettings
}

// ExecuteCustomerReply 先隔离需要实时闲鱼数据的问题，再按既有客服策略执行知识检索。
func (s *RAGKnowledge) ExecuteCustomerReply(ctx context.Context, task model.CustomerReplyTask, message model.Message) (ragretrieval.RAGRetrievalResult, error) {
	if RequiresLiveXianyuData(message.Content) {
		return ragretrieval.RAGRetrievalResult{AnswerStatus: "requires_live_data", Evidence: []rag.Evidence{}}, nil
	}
	return s.Search(ctx, task.OwnerID, task.AccountID, task.ProductID, message.Content, 8, 1200)
}

// NewRAGKnowledge 创建绑定当前 VectorStore 与 Embedding 快照的知识服务。
func NewRAGKnowledge(db *gorm.DB, settings RAGKnowledgeSettings) (*RAGKnowledge, error) {
	service := &RAGKnowledge{
		store:    ragstore.NewRAGKnowledgeStore(db, settings.ObjectStore, settings.ObjectBucket),
		profiles: ragstore.NewRAGRetrievalProfileStore(db), settings: settings,
	}
	if settings.VectorStore != nil {
		retrieval, err := ragretrieval.NewRAGRetrievalService(db, settings.VectorStore, settings.Embedding, settings.Embedder)
		if err != nil {
			return nil, fmt.Errorf("initialize RAG retrieval: %w", err)
		}
		service.retrieval = retrieval
	}
	return service, nil
}

// Search 根据认证用户、账号与商品解析索引范围并返回带来源证据的检索结果。
func (s *RAGKnowledge) Search(ctx context.Context, ownerID, accountID, productID uint, query string, topK, tokenBudget int) (ragretrieval.RAGRetrievalResult, error) {
	return s.SearchWithProfile(ctx, ownerID, accountID, productID, query, topK, tokenBudget, "")
}

// SearchWithProfile 使用调用方明确指定的不可变检索配置执行授权检索。
func (s *RAGKnowledge) SearchWithProfile(ctx context.Context, ownerID, accountID, productID uint, query string, topK, tokenBudget int, profileID string) (ragretrieval.RAGRetrievalResult, error) {
	if s.retrieval == nil {
		return ragretrieval.RAGRetrievalResult{}, errors.New("RAG 检索配置未就绪")
	}
	return s.retrieval.Search(ctx, ragretrieval.RAGRetrievalRequest{
		OwnerID: ownerID, AccountID: accountID, ProductID: productID, Query: query, TopK: topK, TokenBudget: tokenBudget, ProfileID: profileID,
	})
}

// RetrievalProfiles 返回 API 与实验室可选择的版本化检索策略。
func (s *RAGKnowledge) RetrievalProfiles(ctx context.Context) ([]model.RAGRetrievalProfile, error) {
	return s.profiles.List(ctx)
}

// CreateRetrievalProfile 仅追加新 ID 的策略快照，确保历史运行可按原配置复现。
func (s *RAGKnowledge) CreateRetrievalProfile(ctx context.Context, profile model.RAGRetrievalProfile) (model.RAGRetrievalProfile, error) {
	return s.profiles.Create(ctx, profile)
}

// CreateKnowledgeBase 根据认证用户和角色创建知识库。
func (s *RAGKnowledge) CreateKnowledgeBase(
	ctx context.Context,
	ownerID uint,
	administrator bool,
	scope string,
	accountID *uint,
	name, description string,
) (model.RAGKnowledgeBase, error) {
	return s.store.CreateKnowledgeBase(ctx, ownerID, scope, accountID, name, description, administrator)
}

// ListKnowledgeBases 只列出认证用户拥有的知识库。
func (s *RAGKnowledge) ListKnowledgeBases(ctx context.Context, ownerID uint, administrator ...bool) ([]model.RAGKnowledgeBase, error) {
	if ownerID == 0 {
		return nil, rag.ErrInvalidRequest
	}
	return s.store.ListKnowledgeBases(ctx, ownerID, administrator...)
}

// ListDocuments 返回当前用户在指定知识库内的来源。
func (s *RAGKnowledge) ListDocuments(ctx context.Context, ownerID, knowledgeBaseID uint, administrator ...bool) ([]model.RAGDocument, error) {
	return s.store.ListDocuments(ctx, ownerID, knowledgeBaseID, administrator...)
}

// ListBuildTasks 返回当前用户在知识库内的最近构建任务。
func (s *RAGKnowledge) ListBuildTasks(ctx context.Context, ownerID, knowledgeBaseID uint) ([]rag.BuildTask, error) {
	return s.store.ListBuildTasks(ctx, ownerID, knowledgeBaseID)
}

// ListIndexVersions 返回当前用户知识库的索引版本历史。
func (s *RAGKnowledge) ListIndexVersions(ctx context.Context, ownerID, knowledgeBaseID uint, administrator ...bool) ([]model.RAGIndexVersion, error) {
	return s.store.ListIndexVersions(ctx, ownerID, knowledgeBaseID, administrator...)
}

// RollbackIndex 将知识库发布指针原子切换到保留期内的历史索引。
func (s *RAGKnowledge) RollbackIndex(ctx context.Context, ownerID, knowledgeBaseID uint, indexVersionID string, administrator ...bool) error {
	return s.store.RollbackIndex(ctx, ownerID, knowledgeBaseID, indexVersionID, administrator...)
}

// BindProduct 在 Service 信任边界内校验 owner、账号和商品绑定。
func (s *RAGKnowledge) BindProduct(ctx context.Context, ownerID, knowledgeBaseID, productID uint) error {
	return s.store.BindProduct(ctx, ownerID, knowledgeBaseID, productID)
}

// UnbindProduct 撤销商品级知识的检索授权，但不提前清除保留期内的索引和来源文件。
func (s *RAGKnowledge) UnbindProduct(ctx context.Context, ownerID, knowledgeBaseID, productID uint) error {
	return s.store.UnbindProduct(ctx, ownerID, knowledgeBaseID, productID)
}

// PreviewChunks 返回 owner 当前已发布索引中的指定文档切片。
func (s *RAGKnowledge) PreviewChunks(ctx context.Context, ownerID, knowledgeBaseID, documentID uint, administrator ...bool) ([]ragstore.RAGChunkPreview, error) {
	return s.store.PreviewChunks(ctx, ownerID, knowledgeBaseID, documentID, administrator...)
}

// RebuildKnowledgeBase 为当前来源创建全量不可变快照并异步重建。
func (s *RAGKnowledge) RebuildKnowledgeBase(ctx context.Context, ownerID, knowledgeBaseID uint, administrator ...bool) (ragstore.RAGTextBuild, error) {
	if s.settings.Provider == "" || s.settings.EmbeddingModel == "" || s.settings.Dimensions <= 0 {
		return ragstore.RAGTextBuild{}, errors.New("RAG Embedding 或 VectorStore 配置未就绪")
	}
	return s.store.RebuildKnowledgeBase(ctx, ownerID, knowledgeBaseID, s.settings.Provider, s.settings.EmbeddingModel, s.settings.Dimensions, administrator...)
}

// DeleteDocument 软删除指定来源并排入移除旧内容的全量索引构建。
func (s *RAGKnowledge) DeleteDocument(ctx context.Context, ownerID, knowledgeBaseID, documentID uint, administrator ...bool) (ragstore.RAGTextBuild, error) {
	if s.settings.Provider == "" || s.settings.EmbeddingModel == "" || s.settings.Dimensions <= 0 {
		return ragstore.RAGTextBuild{}, errors.New("RAG Embedding 或 VectorStore 配置未就绪")
	}
	return s.store.DeleteDocument(ctx, ownerID, knowledgeBaseID, documentID, s.settings.Provider, s.settings.EmbeddingModel, s.settings.Dimensions, administrator...)
}

// CreateTextDocument 创建不可变 FAQ/文本版本并原子排入 Worker 构建。
func (s *RAGKnowledge) CreateTextDocument(
	ctx context.Context,
	ownerID, knowledgeBaseID uint,
	sourceType, title, content string,
	administrator ...bool,
) (ragstore.RAGTextBuild, error) {
	if s.settings.Provider == "" || s.settings.EmbeddingModel == "" || s.settings.Dimensions <= 0 {
		return ragstore.RAGTextBuild{}, errors.New("RAG Embedding 或 VectorStore 配置未就绪")
	}
	return s.store.CreateTextBuild(
		ctx, ownerID, knowledgeBaseID, sourceType, title, content,
		s.settings.Provider, s.settings.EmbeddingModel, s.settings.Dimensions, administrator...,
	)
}

// CreateFileDocument 保存上传文件并按当前 Embedding 配置异步创建索引版本。
func (s *RAGKnowledge) CreateFileDocument(ctx context.Context, ownerID uint, administrator bool, knowledgeBaseID uint, title, contentType string, content []byte) (ragstore.RAGTextBuild, error) {
	if s.settings.Provider == "" || s.settings.EmbeddingModel == "" || s.settings.Dimensions <= 0 {
		return ragstore.RAGTextBuild{}, errors.New("RAG Embedding 或 VectorStore 配置未就绪")
	}
	return s.store.CreateFileBuild(ctx, ownerID, knowledgeBaseID, administrator, title, contentType, content, s.settings.Provider, s.settings.EmbeddingModel, s.settings.Dimensions)
}

// CreateProductSnapshot 为已绑定到商品级知识库的商品生成索引快照。
func (s *RAGKnowledge) CreateProductSnapshot(ctx context.Context, ownerID, knowledgeBaseID, productID uint) (ragstore.RAGTextBuild, error) {
	if s.settings.Provider == "" || s.settings.EmbeddingModel == "" || s.settings.Dimensions <= 0 {
		return ragstore.RAGTextBuild{}, errors.New("RAG Embedding 或 VectorStore 配置未就绪")
	}
	return s.store.CreateProductSnapshot(ctx, ownerID, knowledgeBaseID, productID, s.settings.Provider, s.settings.EmbeddingModel, s.settings.Dimensions)
}
