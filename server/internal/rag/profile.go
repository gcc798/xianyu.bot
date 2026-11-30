package rag

// RetrievalProfile 固定一次检索使用的融合与候选增强策略。
type RetrievalProfile struct {
	ID             string  // ID 是 API 可选择的不可变 Profile 标识。
	Version        string  // Version 是检索参数的快照版本。
	RRFConstant    float64 // RRFConstant 控制不同召回列表排名的融合权重。
	RewriteQueries bool    // RewriteQueries 决定是否尝试生成多个检索查询。
	ExpandParents  bool    // ExpandParents 决定是否将子切片扩展为结构化父段。
	Rerank         bool    // Rerank 决定是否尝试使用已配置回答模型重排候选。
}
