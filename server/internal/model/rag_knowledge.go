package model

import "time"

// RAGKnowledgeBase 保存带所有者和业务作用域的知识集合。
type RAGKnowledgeBase struct {
	Timestamps
	OwnerID                 uint   `json:"-" gorm:"not null;index:idx_rag_knowledge_bases_owner"` // OwnerID 是知识库所属系统用户。
	AccountID               *uint  `json:"accountId,omitempty"`                                   // AccountID 是账号级和商品级知识库绑定的账号。
	PublishedIndexVersionID string `json:"publishedIndexVersionId,omitempty"`                     // PublishedIndexVersionID 是在线检索使用的已发布版本。
	Scope                   string `json:"scope" gorm:"size:32;not null"`                         // Scope 是 platform、account 或 product。
	Name                    string `json:"name" gorm:"size:160;not null"`                         // Name 是知识库显示名称。
	Description             string `json:"description" gorm:"type:text"`                          // Description 是知识库用途说明。
	Status                  string `json:"status" gorm:"size:32;not null;default:active"`         // Status 表示知识库是否可使用。
}

// TableName 返回知识库表名。
func (RAGKnowledgeBase) TableName() string { return "rag_knowledge_bases" }

// RAGDocument 保存知识库中的 FAQ、文本、商品快照或对象存储文档来源。
type RAGDocument struct {
	Timestamps
	OwnerID          uint   `json:"-" gorm:"not null;index:idx_rag_documents_owner"`                        // OwnerID 是文档所属系统用户。
	CurrentVersionID *uint  `json:"currentVersionId,omitempty"`                                             // CurrentVersionID 是最近创建的不可变版本。
	KnowledgeBaseID  uint   `json:"knowledgeBaseId" gorm:"not null;index:idx_rag_documents_knowledge_base"` // KnowledgeBaseID 是来源所属知识库。
	SourceType       string `json:"sourceType" gorm:"size:32;not null"`                                     // SourceType 是 faq、text、product_snapshot 或 file。
	Title            string `json:"title" gorm:"size:500;not null"`                                         // Title 是来源标题。
	SourceURI        string `json:"sourceUri" gorm:"type:text;not null"`                                    // SourceURI 用于证据追溯。
	Status           string `json:"status" gorm:"size:32;not null;default:active"`                          // Status 表示文档是否参与构建。
}

// TableName 返回文档表名。
func (RAGDocument) TableName() string { return "rag_documents" }

// RAGDocumentVersion 保存不可变的文档内容快照。
type RAGDocumentVersion struct {
	ID              uint      `json:"id" gorm:"primaryKey"`
	DocumentID      uint      `json:"documentId" gorm:"not null"`            // DocumentID 是稳定来源标识。
	KnowledgeBaseID uint      `json:"knowledgeBaseId" gorm:"not null"`       // KnowledgeBaseID 用于权限范围约束。
	OwnerID         uint      `json:"-" gorm:"not null;index"`               // OwnerID 用于跨用户隔离。
	ContentSHA256   string    `json:"contentSha256" gorm:"size:64;not null"` // ContentSHA256 是内容幂等摘要。
	ContentType     string    `json:"contentType" gorm:"size:128;not null"`  // ContentType 用于 Parser 选择。
	InlineContent   string    `json:"-" gorm:"type:text;not null"`           // InlineContent 保存 FAQ/文本来源或已解析内容。
	ObjectKey       string    `json:"-" gorm:"type:text;not null"`           // ObjectKey 指向 RustFS 中不可变原始文件。
	Status          string    `json:"status" gorm:"size:32;not null"`        // Status 是 staging、built 或 failed。
	CreatedAt       time.Time `json:"createdAt"`
}

// TableName 返回文档版本表名。
func (RAGDocumentVersion) TableName() string { return "rag_document_versions" }

// RAGIndexVersion 描述与单一 Embedding 配置绑定的不可变索引版本。
type RAGIndexVersion struct {
	ID              string     `json:"id" gorm:"primaryKey;size:128"`            // ID 是跨 Provider 稳定的索引版本标识。
	KnowledgeBaseID uint       `json:"knowledgeBaseId" gorm:"not null;index"`    // KnowledgeBaseID 是索引所属知识库。
	OwnerID         uint       `json:"-" gorm:"not null;index"`                  // OwnerID 用于权限过滤。
	Provider        string     `json:"provider" gorm:"size:32;not null"`         // Provider 是 pgvector 或 milvus。
	EmbeddingModel  string     `json:"embeddingModel" gorm:"size:255;not null"`  // EmbeddingModel 固定本版本所用模型。
	Dimensions      int        `json:"dimensions" gorm:"not null"`               // Dimensions 是向量维度。
	Distance        string     `json:"distance" gorm:"size:32;not null"`         // Distance 是索引距离算法。
	PipelineVersion string     `json:"pipelineVersion" gorm:"size:128;not null"` // PipelineVersion 固定处理参数版本。
	State           string     `json:"state" gorm:"size:32;not null"`            // State 是 staging、published、retired 或 failed。
	ChunkCount      int64      `json:"chunkCount" gorm:"not null;default:0"`     // ChunkCount 是已校验的 Chunk 数量。
	CreatedAt       time.Time  `json:"createdAt"`
	PublishedAt     *time.Time `json:"publishedAt,omitempty"`
	RetiredAt       *time.Time `json:"retiredAt,omitempty"`
}

// TableName 返回索引版本表名。
func (RAGIndexVersion) TableName() string { return "rag_index_versions" }
