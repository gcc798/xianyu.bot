package rag

import (
	"cmp"
	"errors"
	"slices"
	"strings"
)

// RetrievalProfile 固定一次检索使用的融合与候选增强策略。
type RetrievalProfile struct {
	ID             string  // ID 是 API 可选择的不可变 Profile 标识。
	Version        string  // Version 是检索参数的快照版本。
	RRFConstant    float64 // RRFConstant 控制不同召回列表排名的融合权重。
	RewriteQueries bool    // RewriteQueries 决定是否尝试生成多个检索查询。
	ExpandParents  bool    // ExpandParents 决定是否将子切片扩展为结构化父段。
	Rerank         bool    // Rerank 决定是否尝试使用已配置回答模型重排候选。
}

var retrievalProfiles = map[string]RetrievalProfile{
	"hybrid-v1":            {ID: "hybrid-v1", Version: "1", RRFConstant: 60},
	"rewrite-v1":           {ID: "rewrite-v1", Version: "1", RRFConstant: 60, RewriteQueries: true},
	"parent-child-v1":      {ID: "parent-child-v1", Version: "1", RRFConstant: 60, ExpandParents: true},
	"rerank-experiment-v1": {ID: "rerank-experiment-v1", Version: "1", RRFConstant: 60, Rerank: true},
}

// ResolveRetrievalProfile 返回已发布的不可变检索配置；未知标识必须拒绝而不是静默改变策略。
func ResolveRetrievalProfile(id string) (RetrievalProfile, error) {
	if strings.TrimSpace(id) == "" {
		id = "hybrid-v1"
	}
	profile, ok := retrievalProfiles[id]
	if !ok {
		return RetrievalProfile{}, errors.New("未知 RAG Retrieval Profile")
	}
	return profile, nil
}

// RetrievalProfiles 返回按标识排序的受支持策略，供实验界面明确选择。
func RetrievalProfiles() []RetrievalProfile {
	profiles := make([]RetrievalProfile, 0, len(retrievalProfiles))
	for _, profile := range retrievalProfiles {
		profiles = append(profiles, profile)
	}
	slices.SortFunc(profiles, func(left, right RetrievalProfile) int {
		return cmp.Compare(left.ID, right.ID)
	})
	return profiles
}
