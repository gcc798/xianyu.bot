package request

// CreateRAGKnowledgeBase 描述新知识库的作用域与展示信息。
type CreateRAGKnowledgeBase struct {
	Scope       string `json:"scope" binding:"required,oneof=account product platform"` // Scope 决定知识库的授权边界。
	AccountID   *uint  `json:"accountId"`                                               // AccountID 是账号或商品知识库的所属账号。
	Name        string `json:"name" binding:"required,max=160"`                         // Name 是知识库名称。
	Description string `json:"description" binding:"max=4000"`                          // Description 是知识库用途。
}

// CreateRAGTextDocument 描述 FAQ 或纯文本知识来源。
type CreateRAGTextDocument struct {
	KnowledgeBaseID uint   `json:"knowledgeBaseId" binding:"required,gt=0"`      // KnowledgeBaseID 是目标知识库。
	SourceType      string `json:"sourceType" binding:"required,oneof=faq text"` // SourceType 区分问答条目和自由文本。
	Title           string `json:"title" binding:"required,max=500"`             // Title 是来源标题。
	Content         string `json:"content" binding:"required,max=1000000"`       // Content 是不可变的文本快照。
}

// BindRAGKnowledgeProduct 描述商品与知识库的绑定关系。
type BindRAGKnowledgeProduct struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" binding:"required,gt=0"` // KnowledgeBaseID 是目标知识库。
	ProductID       uint `json:"productId" binding:"required,gt=0"`       // ProductID 是待绑定商品。
}

// CreateRAGProductSnapshot 指定需要快照的已绑定商品。
type CreateRAGProductSnapshot struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" binding:"required,gt=0"` // KnowledgeBaseID 是目标商品级知识库。
	ProductID       uint `json:"productId" binding:"required,gt=0"`       // ProductID 是待快照商品。
}

// RAGKnowledgeBaseID 标识当前用户名下的知识库。
type RAGKnowledgeBaseID struct {
	ID uint `json:"id" form:"id" binding:"required,gt=0"` // ID 是知识库主键。
}

// RAGDocumentsSearch 标识当前用户知识库中的来源列表。
type RAGDocumentsSearch struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" form:"knowledgeBaseId" binding:"required,gt=0"` // KnowledgeBaseID 是来源所属知识库。
}

// RAGKnowledgeTasksSearch 标识知识库下的构建任务列表。
type RAGKnowledgeTasksSearch struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" form:"knowledgeBaseId" binding:"required,gt=0"` // KnowledgeBaseID 是任务所属知识库。
}

// SearchRAGKnowledge 描述不含 owner 或索引版本控制字段的检索请求。
type SearchRAGKnowledge struct {
	AccountID   uint   `json:"accountId" binding:"required,gt=0"`
	ProductID   uint   `json:"productId"`
	Query       string `json:"query" binding:"required,max=4000"`
	TopK        int    `json:"topK" binding:"omitempty,min=1,max=100"`
	TokenBudget int    `json:"tokenBudget" binding:"omitempty,min=1,max=16000"`
	ProfileID   string `json:"profileId" binding:"omitempty,max=100"` // ProfileID 是请求的固定检索策略标识。
}

// CreateRAGRetrievalProfile 描述新增的不可变检索实验配置。
type CreateRAGRetrievalProfile struct {
	ID             string  `json:"id" binding:"required,max=100"`                 // ID 是之后可显式选择的唯一策略标识。
	Version        string  `json:"version" binding:"required,max=64"`             // Version 标记实验配置版本。
	RRFConstant    float64 `json:"rrfConstant" binding:"required,min=1,max=1000"` // RRFConstant 设置 RRF 排名常数。
	RewriteQueries bool    `json:"rewriteQueries"`                                // RewriteQueries 开启多查询扩展。
	ExpandParents  bool    `json:"expandParents"`                                 // ExpandParents 开启结构化父段扩展。
	Rerank         bool    `json:"rerank"`                                        // Rerank 开启可选候选重排。
}

// RAGDocumentMutation 标识当前用户知识库中的来源。
type RAGDocumentMutation struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" form:"knowledgeBaseId" binding:"required,gt=0"`
	DocumentID      uint `json:"documentId" form:"documentId" binding:"required,gt=0"`
}

// RebuildRAGKnowledgeBase 标识需要全量重建的知识库。
type RebuildRAGKnowledgeBase struct {
	KnowledgeBaseID uint `json:"knowledgeBaseId" binding:"required,gt=0"`
}
