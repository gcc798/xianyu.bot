package worker

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"gorm.io/gorm"
)

type ragMetricsCollector struct {
	db            *gorm.DB
	records       *prometheus.Desc
	indexVersions *prometheus.Desc
}

func newRAGMetricsCollector(db *gorm.DB) *ragMetricsCollector {
	return &ragMetricsCollector{
		db:            db,
		records:       prometheus.NewDesc("xianyu_rag_records", "当前持久化记录数。", []string{"kind", "status"}, nil),
		indexVersions: prometheus.NewDesc("xianyu_rag_index_versions", "按 Provider 和状态统计的索引版本数。", []string{"provider", "state"}, nil),
	}
}

func (c *ragMetricsCollector) Describe(metrics chan<- *prometheus.Desc) {
	metrics <- c.records
	metrics <- c.indexVersions
}

func (c *ragMetricsCollector) Collect(metrics chan<- prometheus.Metric) {
	if c.db == nil {
		return
	}
	ctx := context.Background()
	for _, table := range []struct {
		name string
		kind string
	}{
		{name: "rag_build_tasks", kind: "build_task"},
		{name: "xy_customer_reply_tasks", kind: "customer_reply_task"},
		{name: "rag_outbox", kind: "outbox"},
		{name: "rag_retrieval_runs", kind: "retrieval_run"},
		{name: "agent_runs", kind: "agent_run"},
		{name: "agent_run_tools", kind: "agent_tool"},
	} {
		var counts []struct {
			Status string
			Count  int64
		}
		if err := c.db.WithContext(ctx).Table(table.name).Select("status, count(*) AS count").Group("status").Scan(&counts).Error; err != nil {
			continue
		}
		for _, count := range counts {
			metrics <- prometheus.MustNewConstMetric(c.records, prometheus.GaugeValue, float64(count.Count), table.kind, count.Status)
		}
	}
	var indexes []struct {
		Provider string
		State    string
		Count    int64
	}
	if err := c.db.WithContext(ctx).Table("rag_index_versions").Select("provider, state, count(*) AS count").Group("provider, state").Scan(&indexes).Error; err != nil {
		return
	}
	for _, index := range indexes {
		metrics <- prometheus.MustNewConstMetric(c.indexVersions, prometheus.GaugeValue, float64(index.Count), index.Provider, index.State)
	}
}
