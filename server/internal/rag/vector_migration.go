package rag

import (
	"context"
	"fmt"
	"strings"
)

// VectorSearchComparison 保存两个 Provider 对同一查询的召回差异。
type VectorSearchComparison struct {
	Primary        []SearchHit // Primary 是当前 Provider 返回的主召回列表。
	Candidate      []SearchHit // Candidate 是待切换 Provider 返回的对照列表。
	SharedChunkIDs []string    // SharedChunkIDs 是两边均命中的 Chunk ID，顺序跟随主列表。
	PrimaryOnly    []string    // PrimaryOnly 是仅由当前 Provider 召回的 Chunk ID。
	CandidateOnly  []string    // CandidateOnly 是仅由待切换 Provider 召回的 Chunk ID。
}

// CopyVectorIndex 将不可变索引完整复制到另一个 Provider，并用两侧记录数验证结果。
func CopyVectorIndex(
	ctx context.Context,
	source VectorStore,
	reader VectorStoreReader,
	sourceIndex IndexSpec,
	target VectorStore,
	targetIndex IndexSpec,
	batchSize int,
) (int64, error) {
	if source == nil || reader == nil || target == nil {
		return 0, invalidRequest("索引迁移缺少源、读取器或目标 Provider")
	}
	if batchSize <= 0 {
		return 0, invalidRequest("索引迁移批量大小必须大于零")
	}
	if err := compatibleProviderIndexes(sourceIndex, targetIndex); err != nil {
		return 0, err
	}
	if err := sourceIndex.Validate(); err != nil {
		return 0, err
	}
	if err := targetIndex.Validate(); err != nil {
		return 0, err
	}
	if err := target.EnsureIndex(ctx, targetIndex); err != nil {
		return 0, err
	}
	if err := reader.ForEachBatch(ctx, sourceIndex, batchSize, func(records []VectorRecord) error {
		if len(records) == 0 {
			return nil
		}
		return target.Upsert(ctx, targetIndex, records)
	}); err != nil {
		return 0, err
	}
	sourceCount, err := source.Count(ctx, sourceIndex)
	if err != nil {
		return 0, err
	}
	targetCount, err := target.Count(ctx, targetIndex)
	if err != nil {
		return 0, err
	}
	if targetCount != sourceCount {
		return targetCount, fmt.Errorf("%w: 迁移索引记录数不匹配，源 %d，目标 %d", ErrIndexConflict, sourceCount, targetCount)
	}
	return targetCount, nil
}

// CompareVectorSearch 分别执行同一向量查询并返回两侧候选差异。
func CompareVectorSearch(
	ctx context.Context,
	primary VectorStore,
	primaryIndex IndexSpec,
	candidate VectorStore,
	candidateIndex IndexSpec,
	query DenseSearch,
) (VectorSearchComparison, error) {
	if primary == nil || candidate == nil {
		return VectorSearchComparison{}, invalidRequest("双读比较缺少 VectorStore")
	}
	if err := compatibleProviderIndexes(primaryIndex, candidateIndex); err != nil {
		return VectorSearchComparison{}, err
	}
	query.Index = primaryIndex
	primaryHits, err := primary.Search(ctx, query)
	if err != nil {
		return VectorSearchComparison{}, err
	}
	query.Index = candidateIndex
	candidateHits, err := candidate.Search(ctx, query)
	if err != nil {
		return VectorSearchComparison{}, err
	}
	comparison := VectorSearchComparison{Primary: primaryHits, Candidate: candidateHits}
	primaryIDs := make(map[string]struct{}, len(primaryHits))
	candidateIDs := make(map[string]struct{}, len(candidateHits))
	for _, hit := range primaryHits {
		if hit.Document == nil {
			return VectorSearchComparison{}, fmt.Errorf("%w: 主 Provider 返回了无文档结果", ErrProviderUnavailable)
		}
		primaryIDs[hit.Document.ID] = struct{}{}
	}
	for _, hit := range candidateHits {
		if hit.Document == nil {
			return VectorSearchComparison{}, fmt.Errorf("%w: 候选 Provider 返回了无文档结果", ErrProviderUnavailable)
		}
		candidateIDs[hit.Document.ID] = struct{}{}
	}
	for _, hit := range primaryHits {
		if _, exists := candidateIDs[hit.Document.ID]; exists {
			comparison.SharedChunkIDs = append(comparison.SharedChunkIDs, hit.Document.ID)
		} else {
			comparison.PrimaryOnly = append(comparison.PrimaryOnly, hit.Document.ID)
		}
	}
	for _, hit := range candidateHits {
		if _, exists := primaryIDs[hit.Document.ID]; !exists {
			comparison.CandidateOnly = append(comparison.CandidateOnly, hit.Document.ID)
		}
	}
	return comparison, nil
}

func compatibleProviderIndexes(source, target IndexSpec) error {
	if source.ID != target.ID || source.EmbeddingModel != target.EmbeddingModel ||
		source.Dimensions != target.Dimensions || source.Distance != target.Distance ||
		strings.EqualFold(strings.TrimSpace(source.Provider), strings.TrimSpace(target.Provider)) {
		return fmt.Errorf("%w: 迁移索引必须保持版本、Embedding、维度和距离不变且更换 Provider", ErrInvalidRequest)
	}
	return nil
}
