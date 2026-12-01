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
func OperationalMetricsHandler(db *gorm.DB, broker *RabbitMQ, queueNames []string, readiness ReadinessCheck, businessCollectors ...prometheus.Collector) http.Handler {
	registry := prometheus.NewRegistry()
	registeredCollectors := []prometheus.Collector{
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		newOperationalCollector(db, broker, queueNames, readiness),
	}
	registeredCollectors = append(registeredCollectors, businessCollectors...)
	registry.MustRegister(registeredCollectors...)
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{EnableOpenMetrics: true})
}

type operationalCollector struct {
	db              *gorm.DB
	broker          *RabbitMQ
	queueNames      []string
	readiness       ReadinessCheck
	queueMessages   *prometheus.Desc
	queueConsumers  *prometheus.Desc
	dependencyReady *prometheus.Desc
	scrapeSuccess   *prometheus.Desc
}

func newOperationalCollector(db *gorm.DB, broker *RabbitMQ, queueNames []string, readiness ReadinessCheck) *operationalCollector {
	return &operationalCollector{
		db: db, broker: broker, queueNames: queueNames, readiness: readiness,
		queueMessages:   prometheus.NewDesc("xianyu_rag_rabbitmq_queue_messages", "RAG RabbitMQ 队列待处理消息数。", []string{"queue"}, nil),
		queueConsumers:  prometheus.NewDesc("xianyu_rag_rabbitmq_queue_consumers", "RAG RabbitMQ 队列消费者数。", []string{"queue"}, nil),
		dependencyReady: prometheus.NewDesc("xianyu_rag_dependencies_ready", "必要依赖全部就绪时为 1。", nil, nil),
		scrapeSuccess:   prometheus.NewDesc("xianyu_rag_metrics_scrape_success", "指标来源采集成功时为 1。", []string{"source"}, nil),
	}
}

func (c *operationalCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.queueMessages
	ch <- c.queueConsumers
	ch <- c.dependencyReady
	ch <- c.scrapeSuccess
}

func (c *operationalCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	databaseOK := c.db != nil
	if c.db != nil {
		sqlDB, err := c.db.DB()
		databaseOK = err == nil && sqlDB.PingContext(ctx) == nil
	}
	ch <- prometheus.MustNewConstMetric(c.scrapeSuccess, prometheus.GaugeValue, boolMetric(databaseOK), "postgres")
	if c.broker != nil {
		queueStats, err := c.broker.QueueStats(c.queueNames)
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

func boolMetric(value bool) float64 {
	if value {
		return 1
	}
	return 0
}
