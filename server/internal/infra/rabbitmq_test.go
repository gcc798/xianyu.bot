package infra

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestRabbitTaskTraceHeadersRoundTrip(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))

	traceID, err := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("00f067aa0ba902b7")
	require.NoError(t, err)
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled})
	parent := trace.ContextWithSpanContext(context.Background(), spanContext)

	child := extractTraceContext(context.Background(), injectTraceHeaders(parent))
	received := trace.SpanContextFromContext(child)
	require.Equal(t, traceID, received.TraceID())
	require.Equal(t, spanID, received.SpanID())
	require.Equal(t, trace.FlagsSampled, received.TraceFlags())
	require.True(t, received.IsRemote())
}

func TestOpenRabbitMQValidatesSettingsBeforeConnecting(t *testing.T) {
	_, err := OpenRabbitMQ(config.RabbitMQ{})
	require.EqualError(t, err, "RabbitMQ URL 不能为空")

	settings := rabbitMQTestSettings("amqp://guest:guest@127.0.0.1:5672/")
	settings.RetryMediumTTLSeconds = settings.RetryShortTTLSeconds
	_, err = OpenRabbitMQ(settings)
	require.EqualError(t, err, "RabbitMQ 重试 TTL 必须按短、中、长递增")
}

func TestRabbitMQTopologyConfirmAndManualAck(t *testing.T) {
	url := os.Getenv("TEST_RABBITMQ_URL")
	if url == "" {
		t.Skip("TEST_RABBITMQ_URL is required")
	}
	settings := rabbitMQTestSettings(url)
	broker, err := OpenRabbitMQ(settings)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, broker.Close()) })
	require.NoError(t, broker.DeclareRAGTopology(settings))

	broker.publishMu.Lock()
	_, err = broker.publisher.QueuePurge(RAGBuildQueue, false)
	broker.publishMu.Unlock()
	require.NoError(t, err)
	for _, queue := range []string{ragBuildRetryShortQueue, ragBuildRetryMediumQueue, ragBuildRetryLongQueue, ragBuildDeadQueue} {
		_, err := broker.publisher.QueueInspect(queue)
		require.NoError(t, err)
	}

	messageID := uuid.NewString()
	firstConsumer, err := broker.OpenBuildConsumer(t.Context(), "integration-first-"+messageID)
	require.NoError(t, err)
	require.NoError(t, broker.PublishTask(t.Context(), RabbitTaskMessage{
		ID: messageID, Type: "rag.document.build.v1", RoutingKey: RAGBuildRoutingKey,
		Body: []byte(`{"schemaVersion":1,"taskId":42}`),
	}))

	firstDelivery := receiveRabbitDelivery(t, firstConsumer.Deliveries)
	require.Equal(t, messageID, firstDelivery.MessageId)
	require.Equal(t, "rag.document.build.v1", firstDelivery.Type)
	require.False(t, firstDelivery.Redelivered)
	require.NoError(t, firstConsumer.Close())

	secondConsumer, err := broker.OpenBuildConsumer(t.Context(), "integration-second-"+messageID)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, secondConsumer.Close()) })
	redelivery := receiveRabbitDelivery(t, secondConsumer.Deliveries)
	require.Equal(t, messageID, redelivery.MessageId)
	require.True(t, redelivery.Redelivered)
	require.NoError(t, redelivery.Ack(false))
	stats, err := broker.RAGQueueStats()
	require.NoError(t, err)
	require.Len(t, stats, 8)
	require.Contains(t, stats, RabbitQueueStats{Name: RAGBuildQueue, Consumers: 1})
	require.Contains(t, stats, RabbitQueueStats{Name: RAGCustomerReplyQueue})
}

func receiveRabbitDelivery(t *testing.T, deliveries <-chan RabbitDelivery) RabbitDelivery {
	t.Helper()
	select {
	case delivery, open := <-deliveries:
		require.True(t, open)
		return delivery
	case <-time.After(5 * time.Second):
		t.Fatal("等待 RabbitMQ 消息超时")
		return RabbitDelivery{}
	}
}

func rabbitMQTestSettings(url string) config.RabbitMQ {
	return config.RabbitMQ{
		URL: url, Prefetch: 2, PublishTimeoutSeconds: 5,
		RetryShortTTLSeconds: 10, RetryMediumTTLSeconds: 60, RetryLongTTLSeconds: 300,
	}
}
