package rag

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// ExperimentProfile 固定单次检索对比所使用的策略标识及版本。
type ExperimentProfile struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// ExperimentProfileResult 保存策略的离线指标和运行耗时。
type ExperimentProfileResult struct {
	Profile       ExperimentProfile  `json:"profile"`
	Metrics       []RetrievalMetrics `json:"metrics"`
	QueryCount    int                `json:"queryCount"`
	LatencyMillis []int64            `json:"latencyMillis"`
	P50LatencyMS  int64              `json:"p50LatencyMs"`
	P95LatencyMS  int64              `json:"p95LatencyMs"`
	ExecutionMS   float64            `json:"executionMs"`      // ExecutionMS 是该 Profile 全部查询检索阶段的墙钟毫秒数。
	QueriesPerSec float64            `json:"queriesPerSecond"` // QueriesPerSec 是按检索阶段墙钟时间计算的平均吞吐。
}

// ExperimentReport 固定数据版本、核验状态和各检索策略的比较结果。
type ExperimentReport struct {
	DatasetSchemaVersion string                    `json:"datasetSchemaVersion"`       // DatasetSchemaVersion 固定评估文件结构版本。
	DatasetName          string                    `json:"datasetName"`                // DatasetName 是数据集稳定名称。
	DatasetVersion       string                    `json:"datasetVersion"`             // DatasetVersion 固定语料和标注版本。
	DatasetKind          string                    `json:"datasetKind"`                // DatasetKind 区分业务集与通用公开集。
	DatasetSource        string                    `json:"datasetSource"`              // DatasetSource 记录数据来源。
	DatasetLicense       string                    `json:"datasetLicense"`             // DatasetLicense 保留使用许可说明。
	DatasetReview        string                    `json:"datasetReviewStatus"`        // DatasetReview 阻止待审数据被误认为已核验。
	DatasetReviewers     []string                  `json:"datasetReviewers,omitempty"` // DatasetReviewers 记录人工核验人员。
	GeneratedAt          time.Time                 `json:"generatedAt"`
	Profiles             []ExperimentProfileResult `json:"profiles"`
}

// RankingExecutor 按不可变 Profile 执行一个查询并返回有序文档 ID。
type RankingExecutor func(context.Context, ExperimentProfile, EvaluationQuery) ([]RankedDocument, error)

// RunRetrievalExperiment 对固定 Qrels 和 Profile 顺序执行检索，保留逐查询耗时以便复跑比较。
func RunRetrievalExperiment(ctx context.Context, dataset EvaluationDataset, profiles []ExperimentProfile, ks []int, execute RankingExecutor) (ExperimentReport, error) {
	if err := dataset.Validate(); err != nil {
		return ExperimentReport{}, err
	}
	if len(profiles) == 0 || len(ks) == 0 || execute == nil {
		return ExperimentReport{}, errors.New("检索实验必须包含 Profile、K 值和执行器")
	}
	for _, k := range ks {
		if k <= 0 {
			return ExperimentReport{}, errors.New("检索实验 K 值必须大于零")
		}
	}
	report := ExperimentReport{
		DatasetSchemaVersion: dataset.SchemaVersion, DatasetName: dataset.Name, DatasetVersion: dataset.Version,
		DatasetKind: dataset.Kind, DatasetSource: dataset.Source, DatasetLicense: dataset.License,
		DatasetReview: dataset.ReviewStatus, DatasetReviewers: slices.Clone(dataset.Reviewers), GeneratedAt: time.Now().UTC(),
	}
	for _, profile := range profiles {
		if profile.ID == "" || profile.Version == "" {
			return ExperimentReport{}, errors.New("检索实验 Profile 必须固定 ID 和版本")
		}
		rankings := make(map[string][]RankedDocument, len(dataset.Queries))
		profileResult := ExperimentProfileResult{Profile: profile, QueryCount: len(dataset.Queries), LatencyMillis: make([]int64, 0, len(dataset.Queries))}
		executionStarted := time.Now()
		for _, query := range dataset.Queries {
			started := time.Now()
			ranking, err := execute(ctx, profile, query)
			profileResult.LatencyMillis = append(profileResult.LatencyMillis, time.Since(started).Milliseconds())
			if err != nil {
				return ExperimentReport{}, fmt.Errorf("Profile %s/%s 查询 %s: %w", profile.ID, profile.Version, query.ID, err)
			}
			rankings[query.ID] = ranking
		}
		executionDuration := time.Since(executionStarted)
		profileResult.ExecutionMS = float64(executionDuration) / float64(time.Millisecond)
		profileResult.QueriesPerSec = float64(profileResult.QueryCount) / executionDuration.Seconds()
		for _, k := range ks {
			metrics, err := EvaluateRetrieval(dataset.Qrels, rankings, k)
			if err != nil {
				return ExperimentReport{}, err
			}
			profileResult.Metrics = append(profileResult.Metrics, metrics)
		}
		profileResult.P50LatencyMS = percentile(profileResult.LatencyMillis, 50)
		profileResult.P95LatencyMS = percentile(profileResult.LatencyMillis, 95)
		report.Profiles = append(report.Profiles, profileResult)
	}
	return report, nil
}

func percentile(values []int64, percentile int) int64 {
	if len(values) == 0 {
		return 0
	}
	ordered := slices.Clone(values)
	slices.Sort(ordered)
	index := (percentile*len(ordered) + 99) / 100
	return ordered[max(0, index-1)]
}
