package worker

import (
	"errors"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/gcc798/xianyu.bot/internal/infra"
	"github.com/gcc798/xianyu.bot/internal/rag"
	amqp "github.com/rabbitmq/amqp091-go"
)

const (
	ragBuildRetryShortQueue    = "xianyu.rag.build.retry.short"
	ragBuildRetryMediumQueue   = "xianyu.rag.build.retry.medium"
	ragBuildRetryLongQueue     = "xianyu.rag.build.retry.long"
	ragBuildDeadQueue          = "xianyu.rag.build.dead"
	ragCustomerReplyDeadQueue  = "xianyu.rag.customer.reply.dead"
	ragCustomerReplyRetryQueue = "xianyu.rag.customer.reply.retry.short"
)

// RAGQueueNames 是 Worker 指标采集使用的全部稳定业务队列名。
var RAGQueueNames = []string{
	rag.RAGBuildQueue, ragBuildRetryShortQueue, ragBuildRetryMediumQueue, ragBuildRetryLongQueue,
	ragBuildDeadQueue, rag.RAGCustomerReplyQueue, ragCustomerReplyRetryQueue, ragCustomerReplyDeadQueue,
}

// DeclareRAGTopology 在 Worker 业务边界声明兼容既有名称、TTL、死信和绑定的 RAG 拓扑。
func DeclareRAGTopology(broker *infra.RabbitMQ, settings config.RabbitMQ) error {
	if settings.RetryShortTTLSeconds <= 0 || settings.RetryMediumTTLSeconds <= settings.RetryShortTTLSeconds ||
		settings.RetryLongTTLSeconds <= settings.RetryMediumTTLSeconds {
		return errors.New("RabbitMQ 重试 TTL 必须按短、中、长递增")
	}

	const ttlMillisecondsPerSecond int64 = int64(time.Second / time.Millisecond)
	queue := func(name string, arguments amqp.Table) infra.QueueDeclaration {
		return infra.QueueDeclaration{Name: name, Durable: true, Arguments: arguments}
	}
	bind := func(name, exchange, routingKey string) infra.QueueBinding {
		return infra.QueueBinding{Queue: name, Exchange: exchange, RoutingKey: routingKey}
	}
	mainQueueArgs := func(deadRoutingKey string) amqp.Table {
		return amqp.Table{"x-dead-letter-exchange": rag.RAGDeadExchange, "x-dead-letter-routing-key": deadRoutingKey}
	}
	retryQueueArgs := func(ttlSeconds int, routingKey string) amqp.Table {
		return amqp.Table{
			"x-message-ttl":          int64(ttlSeconds) * ttlMillisecondsPerSecond,
			"x-dead-letter-exchange": rag.RAGTaskExchange, "x-dead-letter-routing-key": routingKey,
		}
	}

	topology := infra.Topology{
		Exchanges: []infra.ExchangeDeclaration{
			{Name: rag.RAGTaskExchange, Kind: "topic"},
			{Name: rag.RAGRetryExchange, Kind: "direct"},
			{Name: rag.RAGDeadExchange, Kind: "direct"},
		},
		Queues: []infra.QueueDeclaration{
			queue(rag.RAGBuildQueue, mainQueueArgs(rag.RAGBuildDeadRoutingKey)),
			queue(rag.RAGCustomerReplyQueue, mainQueueArgs(rag.RAGCustomerReplyDeadRoutingKey)),
			queue(ragCustomerReplyRetryQueue, retryQueueArgs(settings.RetryShortTTLSeconds, rag.RAGCustomerReplyRoutingKey)),
			queue(ragBuildRetryShortQueue, retryQueueArgs(settings.RetryShortTTLSeconds, rag.RAGBuildRoutingKey)),
			queue(ragBuildRetryMediumQueue, retryQueueArgs(settings.RetryMediumTTLSeconds, rag.RAGBuildRoutingKey)),
			queue(ragBuildRetryLongQueue, retryQueueArgs(settings.RetryLongTTLSeconds, rag.RAGBuildRoutingKey)),
			queue(ragBuildDeadQueue, nil),
			queue(ragCustomerReplyDeadQueue, nil),
		},
		Bindings: []infra.QueueBinding{
			bind(rag.RAGBuildQueue, rag.RAGTaskExchange, rag.RAGBuildRoutingKey),
			bind(rag.RAGCustomerReplyQueue, rag.RAGTaskExchange, rag.RAGCustomerReplyRoutingKey),
			bind(ragCustomerReplyRetryQueue, rag.RAGRetryExchange, rag.RAGCustomerReplyRetryRoutingKey),
			bind(ragBuildRetryShortQueue, rag.RAGRetryExchange, rag.RAGRetryShortRoutingKey),
			bind(ragBuildRetryMediumQueue, rag.RAGRetryExchange, rag.RAGRetryMediumRoutingKey),
			bind(ragBuildRetryLongQueue, rag.RAGRetryExchange, rag.RAGRetryLongRoutingKey),
			bind(ragBuildDeadQueue, rag.RAGDeadExchange, rag.RAGBuildDeadRoutingKey),
			bind(ragCustomerReplyDeadQueue, rag.RAGDeadExchange, rag.RAGCustomerReplyDeadRoutingKey),
		},
	}
	return broker.DeclareTopology(topology)
}

func taskExchange(routingKey string) string {
	if strings.Contains(routingKey, ".retry.") {
		return rag.RAGRetryExchange
	}
	if strings.HasSuffix(routingKey, ".dead") {
		return rag.RAGDeadExchange
	}
	return rag.RAGTaskExchange
}
