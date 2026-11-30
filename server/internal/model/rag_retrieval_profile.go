package model

import "time"

// RAGRetrievalProfile 保存不可变的检索实验参数快照。
type RAGRetrievalProfile struct {
	ID             string    `json:"ID" gorm:"primaryKey;size:100"`                // ID 是唯一且不可复用的检索配置标识。
	Version        string    `json:"Version" gorm:"size:64;not null"`              // Version 是该配置的实验版本标签。
	RRFConstant    float64   `json:"RRFConstant" gorm:"not null"`                  // RRFConstant 控制多路召回排名融合权重。
	RewriteQueries bool      `json:"RewriteQueries" gorm:"not null;default:false"` // RewriteQueries 决定是否尝试扩展检索查询。
	ExpandParents  bool      `json:"ExpandParents" gorm:"not null;default:false"`  // ExpandParents 决定是否扩展结构化父段。
	Rerank         bool      `json:"Rerank" gorm:"not null;default:false"`         // Rerank 决定是否对召回候选执行可选重排。
	CreatedAt      time.Time `json:"CreatedAt"`
}

// TableName 返回检索 Profile 表名。
func (RAGRetrievalProfile) TableName() string { return "rag_retrieval_profiles" }
