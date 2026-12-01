package infra

import (
	"context"
	"testing"

	"github.com/gcc798/xianyu.bot/internal/config"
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

	child := ExtractTraceContext(context.Background(), injectTraceHeaders(parent))
	received := trace.SpanContextFromContext(child)
	require.Equal(t, traceID, received.TraceID())
	require.Equal(t, spanID, received.SpanID())
	require.Equal(t, trace.FlagsSampled, received.TraceFlags())
	require.True(t, received.IsRemote())
}

func TestOpenRabbitMQValidatesSettingsBeforeConnecting(t *testing.T) {
	_, err := OpenRabbitMQ(config.RabbitMQ{})
	require.EqualError(t, err, "RabbitMQ URL 不能为空")

}

func rabbitMQTestSettings(url string) config.RabbitMQ {
	return config.RabbitMQ{
		URL: url, Prefetch: 2, PublishTimeoutSeconds: 5,
		RetryShortTTLSeconds: 10, RetryMediumTTLSeconds: 60, RetryLongTTLSeconds: 300,
	}
}
