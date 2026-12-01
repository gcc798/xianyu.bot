package infra

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestOutboxTraceContextRoundTrip(t *testing.T) {
	previousPropagator := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	spanContext := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	})
	baggageMember, err := baggage.NewMember("credential", "must-not-persist")
	require.NoError(t, err)
	requestBaggage, err := baggage.New(baggageMember)
	require.NoError(t, err)
	requestContext := baggage.ContextWithBaggage(context.Background(), requestBaggage)
	encoded, err := encodeTraceContext(trace.ContextWithSpanContext(requestContext, spanContext))
	require.NoError(t, err)

	var headers propagation.MapCarrier
	require.NoError(t, json.Unmarshal(encoded, &headers))
	require.Equal(t, "00-0102030405060708090a0b0c0d0e0f10-0102030405060708-01", headers.Get("traceparent"))
	require.NotContains(t, headers, "baggage")
	require.NotContains(t, string(encoded), "must-not-persist")

	restoredContext := ExtractOutboxTraceContext(context.Background(), append(encoded[:len(encoded)-1], []byte(`,"baggage":"credential=must-not-persist"}`)...))
	restored := trace.SpanContextFromContext(restoredContext)
	require.Equal(t, traceID, restored.TraceID())
	require.Equal(t, spanID, restored.SpanID())
	require.True(t, restored.IsSampled())
	require.Empty(t, baggage.FromContext(restoredContext))
}

func TestExtractOutboxTraceContextIgnoresInvalidMetadata(t *testing.T) {
	ctx := context.Background()
	require.Empty(t, trace.SpanContextFromContext(ExtractOutboxTraceContext(ctx, []byte("invalid"))).TraceID())
}
