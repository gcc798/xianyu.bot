package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func TestOpenTelemetryExtractsW3CTraceContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	engine := gin.New()
	engine.Use(OpenTelemetry())
	engine.GET("/trace", func(c *gin.Context) {
		traceID := trace.SpanFromContext(c.Request.Context()).SpanContext().TraceID().String()
		c.String(200, traceID)
	})
	request := httptest.NewRequest("GET", "/trace", nil)
	request.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, request)
	require.Equal(t, 200, recorder.Code)
	require.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", recorder.Body.String())
}
