package rag

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunRetrievalExperimentPreservesDatasetReviewAndProfileSnapshots(t *testing.T) {
	dataset := EvaluationDataset{
		SchemaVersion: "1", Name: "fixture", Version: "v1", Kind: "test", Source: "local",
		License: "internal", ReviewStatus: "pending_human_review",
		Corpus:  []EvaluationDocument{{ID: "doc-1", Text: "answer"}, {ID: "doc-2", Text: "other"}},
		Queries: []EvaluationQuery{{ID: "query-1", Text: "question"}},
		Qrels:   []RelevanceJudgment{{QueryID: "query-1", DocumentID: "doc-1", Relevance: 2}},
	}
	profiles := []ExperimentProfile{{ID: "dense", Version: "1"}, {ID: "hybrid", Version: "3"}}
	report, err := RunRetrievalExperiment(context.Background(), dataset, profiles, []int{1, 3}, func(_ context.Context, profile ExperimentProfile, _ EvaluationQuery) ([]RankedDocument, error) {
		if profile.ID == "dense" {
			return []RankedDocument{{DocumentID: "doc-1", Score: 1}}, nil
		}
		return []RankedDocument{{DocumentID: "doc-2", Score: 1}, {DocumentID: "doc-1", Score: 0.5}}, nil
	})
	require.NoError(t, err)
	require.Equal(t, "pending_human_review", report.DatasetReview)
	require.Equal(t, "1", report.DatasetSchemaVersion)
	require.Equal(t, "v1", report.DatasetVersion)
	require.Equal(t, "test", report.DatasetKind)
	require.Equal(t, "local", report.DatasetSource)
	require.Equal(t, "internal", report.DatasetLicense)
	require.Len(t, report.Profiles, 2)
	require.Equal(t, 1.0, report.Profiles[0].Metrics[0].MRR)
	require.Equal(t, 0.0, report.Profiles[1].Metrics[0].MRR)
	require.Len(t, report.Profiles[0].LatencyMillis, 1)
	require.Equal(t, report.Profiles[0].LatencyMillis[0], report.Profiles[0].P95LatencyMS)
	require.Positive(t, report.Profiles[0].ExecutionMS)
	require.Positive(t, report.Profiles[0].QueriesPerSec)
}

func TestRankEvidencePreservesDocumentIDAndScore(t *testing.T) {
	ranked := RankEvidence([]Evidence{{Source: EvidenceSource{DocumentID: 42}, Score: 0.75}})
	require.Equal(t, []RankedDocument{{DocumentID: "42", Score: 0.75}}, ranked)
}

func TestRunRetrievalExperimentRejectsUnversionedProfile(t *testing.T) {
	dataset := EvaluationDataset{SchemaVersion: "1", Name: "fixture", Version: "v1", Kind: "test", Source: "local", License: "internal", ReviewStatus: "pending_human_review",
		Corpus: []EvaluationDocument{{ID: "doc", Text: "answer"}}, Queries: []EvaluationQuery{{ID: "query", Text: "question"}},
		Qrels: []RelevanceJudgment{{QueryID: "query", DocumentID: "doc", Relevance: 1}}}
	_, err := RunRetrievalExperiment(context.Background(), dataset, []ExperimentProfile{{ID: "dense"}}, []int{1}, func(context.Context, ExperimentProfile, EvaluationQuery) ([]RankedDocument, error) {
		return nil, nil
	})
	require.ErrorContains(t, err, "固定 ID 和版本")
}

func TestXianyuBusinessEvaluationFixture(t *testing.T) {
	file, err := os.Open("testdata/xianyu-business-v1.json")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, file.Close()) })

	dataset, err := DecodeEvaluationDataset(file)
	require.NoError(t, err)
	require.Equal(t, "business_simulation", dataset.Kind)
	require.Equal(t, "pending_human_review", dataset.ReviewStatus)
	require.Len(t, dataset.Corpus, 24)
	require.Len(t, dataset.Queries, 32)
	require.Len(t, dataset.Qrels, 45)
}

func TestEvaluationDatasetValidate(t *testing.T) {
	dataset := EvaluationDataset{
		SchemaVersion: "1", Name: "xianyu", Version: "v1", Kind: "business_simulation",
		Source: "synthetic", License: "project fixture", ReviewStatus: "pending_human_review",
		Corpus:  []EvaluationDocument{{ID: "d1", Text: "七天退货"}},
		Queries: []EvaluationQuery{{ID: "q1", Text: "可以退货吗"}},
		Qrels:   []RelevanceJudgment{{QueryID: "q1", DocumentID: "d1", Relevance: 1}},
	}
	require.NoError(t, dataset.Validate())

	dataset.Qrels[0].DocumentID = "missing"
	require.ErrorContains(t, dataset.Validate(), "不存在的文档")
}

func TestEvaluationDatasetValidateRequiresCompleteUniqueQrels(t *testing.T) {
	dataset := EvaluationDataset{
		SchemaVersion: "1", Name: "xianyu", Version: "v1", Kind: "business_simulation",
		Source: "synthetic", License: "project fixture", ReviewStatus: "pending_human_review",
		Corpus: []EvaluationDocument{{ID: "d1", Text: "七天退货"}},
		Queries: []EvaluationQuery{
			{ID: "q1", Text: "可以退货吗"},
			{ID: "q2", Text: "还没发货能退款吗"},
		},
		Qrels: []RelevanceJudgment{{QueryID: "q1", DocumentID: "d1", Relevance: 1}},
	}
	require.ErrorContains(t, dataset.Validate(), "评估查询缺少 Qrel: q2")

	dataset.Queries = dataset.Queries[:1]
	dataset.Qrels = append(dataset.Qrels, dataset.Qrels[0])
	require.ErrorContains(t, dataset.Validate(), "重复查询文档对")
}

func TestEvaluationDatasetValidateRequiresReviewerAfterHumanReview(t *testing.T) {
	dataset := EvaluationDataset{
		SchemaVersion: "1", Name: "xianyu", Version: "v1", Kind: "business_simulation",
		Source: "synthetic", License: "project fixture", ReviewStatus: "human_reviewed",
		Corpus:  []EvaluationDocument{{ID: "d1", Text: "七天退货"}},
		Queries: []EvaluationQuery{{ID: "q1", Text: "可以退货吗"}},
		Qrels:   []RelevanceJudgment{{QueryID: "q1", DocumentID: "d1", Relevance: 1}},
	}

	require.EqualError(t, dataset.Validate(), "人工核验完成的数据必须记录核验人")

	dataset.Reviewers = []string{"domain-owner"}
	require.NoError(t, dataset.Validate())
}

func TestDecodeEvaluationDatasetRejectsInvalidJSON(t *testing.T) {
	_, err := DecodeEvaluationDataset(strings.NewReader(`{"name":`))
	require.ErrorContains(t, err, "解析 RAG 评估数据")

	_, err = DecodeEvaluationDataset(strings.NewReader(`{} {}`))
	require.ErrorContains(t, err, "多个 JSON 值")
}

func TestEvaluateRetrieval(t *testing.T) {
	qrels := []RelevanceJudgment{
		{QueryID: "q1", DocumentID: "d1", Relevance: 1},
		{QueryID: "q1", DocumentID: "d2", Relevance: 1},
		{QueryID: "q2", DocumentID: "d4", Relevance: 2},
	}
	rankings := map[string][]RankedDocument{
		"q1": {{DocumentID: "d1", Score: 0.9}, {DocumentID: "d3", Score: 0.8}, {DocumentID: "d2", Score: 0.7}},
		"q2": {{DocumentID: "d5", Score: 0.9}, {DocumentID: "d4", Score: 0.8}},
	}

	metrics, err := EvaluateRetrieval(qrels, rankings, 2)
	require.NoError(t, err)
	require.Equal(t, 2, metrics.QueryCount)
	require.InDelta(t, 0.75, metrics.Recall, 1e-9)
	require.InDelta(t, 0.5, metrics.Precision, 1e-9)
	require.InDelta(t, 0.75, metrics.MRR, 1e-9)
	require.InDelta(t, 0.622038473168458, metrics.NDCG, 1e-9)
}

func TestEvaluateRetrievalIgnoresDuplicateCandidates(t *testing.T) {
	metrics, err := EvaluateRetrieval(
		[]RelevanceJudgment{{QueryID: "q1", DocumentID: "d1", Relevance: 1}},
		map[string][]RankedDocument{"q1": {{DocumentID: "d1"}, {DocumentID: "d1"}, {DocumentID: "d2"}}},
		2,
	)
	require.NoError(t, err)
	require.Equal(t, 1.0, metrics.Recall)
	require.Equal(t, 0.5, metrics.Precision)
}
