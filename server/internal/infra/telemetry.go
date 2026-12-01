package infra

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gcc798/xianyu.bot/internal/config"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/semconv/v1.37.0"
)

// InitTelemetry 初始化可选 OTLP/HTTP Trace 导出；空端点保留全局 no-op Provider。
func InitTelemetry(ctx context.Context, serviceName string, settings config.Telemetry) (func(context.Context) error, error) {
	endpoint := strings.TrimSpace(settings.OTLPEndpoint)
	if endpoint == "" {
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
		return func(context.Context) error { return nil }, nil
	}
	exporter, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(endpoint))
	if err != nil {
		return nil, err
	}
	serviceResource, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName(serviceName)))
	if err != nil {
		return nil, errors.Join(err, exporter.Shutdown(ctx))
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(2*time.Second)),
		sdktrace.WithResource(serviceResource),
	)
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return provider.Shutdown, nil
}

func encodeTraceContext(ctx context.Context) ([]byte, error) {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)
	traceHeaders := propagation.MapCarrier{}
	for key, value := range carrier {
		if key == "traceparent" || key == "tracestate" {
			traceHeaders[key] = value
		}
	}
	payload, err := json.Marshal(traceHeaders)
	if err != nil {
		return nil, errors.Join(errors.New("encode trace context"), err)
	}
	return payload, nil
}

// ExtractOutboxTraceContext restores the W3C trace fields persisted with an Outbox event.
func ExtractOutboxTraceContext(ctx context.Context, payload []byte) context.Context {
	var carrier propagation.MapCarrier
	if len(payload) == 0 || json.Unmarshal(payload, &carrier) != nil {
		return ctx
	}
	traceHeaders := propagation.MapCarrier{}
	for key, value := range carrier {
		if key == "traceparent" || key == "tracestate" {
			traceHeaders[key] = value
		}
	}
	return otel.GetTextMapPropagator().Extract(ctx, traceHeaders)
}
