package infra

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"gorm.io/gorm"
)

// OperationalMetricsHandler 返回独立注册表的 Prometheus 端点，汇总数据库事实、队列和进程资源。
func OperationalMetricsHandler(db *gorm.DB, broker *RabbitMQ, readiness ReadinessCheck) http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		newOperationalCollector(db, broker, readiness),
	)
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

type operationalCollector struct {
	db              *gorm.DB
	broker          *RabbitMQ
	readiness       ReadinessCheck
	records         *prometheus.Desc
	indexVersions   *prometheus.Desc
	queueMessages   *prometheus.Desc
	queueConsumers  *prometheus.Desc
	dependencyReady *prometheus.Desc
	scrapeSuccess   *prometheus.Desc
}

func newOperationalCollector(db *gorm.DB, broker *RabbitMQ, readiness ReadinessCheck) *operationalCollector {
	return &operationalCollector{
		db: db, broker: broker, readiness: readiness,
		records:         prometheus.NewDesc("xianyu_rag_records", "当前持久化记录数。", []string{"kind", "status"}, nil),
		indexVersions:   prometheus.NewDesc("xianyu_rag_index_versions", "按 Provider 和状态统计的索引版本数。", []string{"provider", "state"}, nil),
		queueMessages:   prometheus.NewDesc("xianyu_rag_rabbitmq_queue_messages", "RAG RabbitMQ 队列待处理消息数。", []string{"queue"}, nil),
		queueConsumers:  prometheus.NewDesc("xianyu_rag_rabbitmq_queue_consumers", "RAG RabbitMQ 队列消费者数。", []string{"queue"}, nil),
		dependencyReady: prometheus.NewDesc("xianyu_rag_dependencies_ready", "必要依赖全部就绪时为 1。", nil, nil),
		scrapeSuccess:   prometheus.NewDesc("xianyu_rag_metrics_scrape_success", "指标来源采集成功时为 1。", []string{"source"}, nil),
	}
}

func (c *operationalCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.records
	ch <- c.indexVersions
	ch <- c.queueMessages
	ch <- c.queueConsumers
	ch <- c.dependencyReady
	ch <- c.scrapeSuccess
}

func (c *operationalCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	databaseOK := c.collectDatabase(ctx, ch)
	ch <- prometheus.MustNewConstMetric(c.scrapeSuccess, prometheus.GaugeValue, boolMetric(databaseOK), "postgres")
	if c.broker != nil {
		queueStats, err := c.broker.RAGQueueStats()
		for _, queue := range queueStats {
			ch <- prometheus.MustNewConstMetric(c.queueMessages, prometheus.GaugeValue, float64(queue.Messages), queue.Name)
			ch <- prometheus.MustNewConstMetric(c.queueConsumers, prometheus.GaugeValue, float64(queue.Consumers), queue.Name)
		}
		ch <- prometheus.MustNewConstMetric(c.scrapeSuccess, prometheus.GaugeValue, boolMetric(err == nil), "rabbitmq")
	}
	if c.readiness != nil {
		ch <- prometheus.MustNewConstMetric(c.dependencyReady, prometheus.GaugeValue, boolMetric(c.readiness(ctx) == nil))
	}
}

func (c *operationalCollector) collectDatabase(ctx context.Context, ch chan<- prometheus.Metric) bool {
	if c.db == nil {
		return false
	}
	tables := []struct {
		name string
		kind string
	}{
		{name: "rag_build_tasks", kind: "build_task"},
		{name: "xy_customer_reply_tasks", kind: "customer_reply_task"},
		{name: "rag_outbox", kind: "outbox"},
		{name: "rag_retrieval_runs", kind: "retrieval_run"},
		{name: "agent_runs", kind: "agent_run"},
		{name: "agent_run_tools", kind: "agent_tool"},
	}
	for _, table := range tables {
		var counts []struct {
			Status string
			Count  int64
		}
		if err := c.db.WithContext(ctx).Table(table.name).Select("status, count(*) AS count").Group("status").Scan(&counts).Error; err != nil {
			return false
		}
		for _, count := range counts {
			ch <- prometheus.MustNewConstMetric(c.records, prometheus.GaugeValue, float64(count.Count), table.kind, count.Status)
		}
	}
	var indexes []struct {
		Provider string
		State    string
		Count    int64
	}
	if err := c.db.WithContext(ctx).Table("rag_index_versions").Select("provider, state, count(*) AS count").Group("provider, state").Scan(&indexes).Error; err != nil {
		return false
	}
	for _, index := range indexes {
		ch <- prometheus.MustNewConstMetric(c.indexVersions, prometheus.GaugeValue, float64(index.Count), index.Provider, index.State)
	}
	return true
}

func boolMetric(value bool) float64 {
	if value {
		return 1
	}
	return 0
}
