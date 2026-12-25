// Package telemetry sets up logs, traces, metrics and health checks the same way for the server and the worker.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/prometheus"
	metricapi "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	oteltrace "go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/envconfig"
	temporalotel "go.temporal.io/sdk/contrib/opentelemetry"
	"go.temporal.io/sdk/interceptor"
	temporallog "go.temporal.io/sdk/log"
)

// temporalSeconds gives the Temporal SDK's latencies buckets that fit seconds. OpenTelemetry's own suit milliseconds
// and would put every activity that starts within five seconds into one bucket.
var temporalSeconds = metric.NewView(
	metric.Instrument{Name: "temporal_*latency*"},
	metric.Stream{Aggregation: metric.AggregationExplicitBucketHistogram{
		Boundaries: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300, 1800, 21600, 86400},
	}})

// Start installs JSON logs, a Prometheus meter provider and, when OTEL_EXPORTER_OTLP_ENDPOINT is set, a trace
// exporter. The returned function flushes traces that have not been sent yet.
func Start(ctx context.Context, service string) (func(), error) {
	slog.SetDefault(slog.New(withTraceID{slog.NewJSONHandler(os.Stderr, nil)}).With("service", service))
	res := resource.NewSchemaless(semconv.ServiceName(service))

	reader, err := prometheus.New()
	if err != nil {
		return nil, err
	}
	otel.SetMeterProvider(metric.NewMeterProvider(metric.WithReader(reader), metric.WithResource(res), metric.WithView(temporalSeconds)))

	otel.SetTextMapPropagator(propagation.TraceContext{})
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func() {}, nil
	}
	exporter, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	provider := trace.NewTracerProvider(trace.WithBatcher(exporter), trace.WithResource(res))
	otel.SetTracerProvider(provider)
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := provider.Shutdown(ctx); err != nil {
			slog.Warn("traces lost at shutdown", "error", err)
		}
	}, nil
}

// Decision counts one policy decision. kind is card or expense.
func Decision(ctx context.Context, kind, outcome string) {
	decisions, err := otel.Meter("spend-guard").Int64Counter("spend_guard.decisions", metricapi.WithDescription("Policy decisions made."))
	if err != nil {
		otel.Handle(err)
		return
	}
	decisions.Add(ctx, 1, metricapi.WithAttributes(attribute.String("kind", kind), attribute.String("outcome", outcome)))
}

// DialTemporal connects to the server that Temporal's own variables describe: TEMPORAL_ADDRESS, TEMPORAL_NAMESPACE,
// TEMPORAL_API_KEY and TEMPORAL_TLS_*. Its calls, workflows and activities join the caller's trace and report the
// SDK's own metrics.
func DialTemporal() (client.Client, error) {
	tracing, err := temporalotel.NewTracingInterceptor(temporalotel.TracerOptions{})
	if err != nil {
		return nil, err
	}
	o, err := envconfig.LoadDefaultClientOptions()
	if err != nil {
		return nil, fmt.Errorf("temporal settings: %w", err)
	}
	o.Logger = temporallog.NewStructuredLogger(slog.Default())
	o.Interceptors = []interceptor.ClientInterceptor{tracing}
	o.MetricsHandler = temporalotel.NewMetricsHandler(temporalotel.MetricsHandlerOptions{Meter: otel.Meter("temporal")})
	return client.Dial(o)
}

// Serve answers /metrics, /healthz and /readyz on addr until ctx is done, away from the public port. It does
// nothing when addr is empty.
func Serve(ctx context.Context, addr string, ready func(context.Context) error) {
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		check, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := errors.Join(ctx.Err(), ready(check)); err != nil {
			slog.Warn("not ready", "error", err)
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics and health checks unavailable", "error", err)
		}
	}()
}

// withTraceID adds the current trace to each log line, so a slow or failed request leads to its trace.
type withTraceID struct{ slog.Handler }

func (h withTraceID) Handle(ctx context.Context, r slog.Record) error {
	if sc := oteltrace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h withTraceID) WithAttrs(as []slog.Attr) slog.Handler {
	return withTraceID{h.Handler.WithAttrs(as)}
}
func (h withTraceID) WithGroup(name string) slog.Handler {
	return withTraceID{h.Handler.WithGroup(name)}
}
