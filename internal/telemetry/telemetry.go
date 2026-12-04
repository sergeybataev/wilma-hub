package telemetry

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	otelprom "go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"

	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/store"
)

// Recorder encapsulates OpenTelemetry instruments plus optional Prometheus handler and StatsD forwarder.
type Recorder struct {
	exporterKind string
	provider     *sdkmetric.MeterProvider
	promHandler  http.Handler
	statsdAddr   string

	syncRuns      metric.Int64Counter
	syncDuration  metric.Float64Histogram
	llmRequests   metric.Int64Counter
	llmTokens     metric.Int64Counter
	llmDuration   metric.Float64Histogram
	notifications metric.Int64Counter
	documents     metric.Int64Counter
	configReloads metric.Int64Counter

	mu             sync.RWMutex
	domainEnabled  bool
	domainSnapshot []store.StudentGaugeSnapshot
}

// New initializes the configurable telemetry seam ("otlp" | "prometheus" | "statsd" | "none").
func New(ctx context.Context, boot config.BootConfig) (*Recorder, error) {
	rec := &Recorder{
		exporterKind: boot.TelemetryExporter,
		statsdAddr:   boot.StatsDAddr,
	}

	res, _ := resource.New(ctx,
		resource.WithAttributes(
			semconv.ServiceName(boot.ServiceName),
			semconv.ServiceVersion(boot.ServiceVersion),
		),
	)

	var opts []sdkmetric.Option
	opts = append(opts, sdkmetric.WithResource(res))

	switch boot.TelemetryExporter {
	case "otlp":
		ep := strings.TrimSpace(boot.OTLPEndpoint)
		if ep == "" {
			ep = "http://localhost:4317"
		}
		var exp sdkmetric.Exporter
		var err error
		if strings.Contains(ep, ":4318") || strings.Contains(ep, "/v1/metrics") {
			clean := strings.TrimPrefix(strings.TrimPrefix(ep, "http://"), "https://")
			clean = strings.Split(clean, "/")[0]
			httpOpts := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpoint(clean)}
			if !strings.HasPrefix(ep, "https://") {
				httpOpts = append(httpOpts, otlpmetrichttp.WithInsecure())
			}
			exp, err = otlpmetrichttp.New(ctx, httpOpts...)
		} else {
			clean := strings.TrimPrefix(strings.TrimPrefix(ep, "http://"), "https://")
			grpcOpts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(clean)}
			if !strings.HasPrefix(ep, "https://") {
				grpcOpts = append(grpcOpts, otlpmetricgrpc.WithInsecure())
			}
			exp, err = otlpmetricgrpc.New(ctx, grpcOpts...)
		}
		if err != nil {
			return nil, fmt.Errorf("init otlp metric exporter: %w", err)
		}
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp, sdkmetric.WithInterval(30*time.Second))))

	case "prometheus":
		reg := prometheus.NewRegistry()
		exp, err := otelprom.New(otelprom.WithRegisterer(reg))
		if err != nil {
			return nil, fmt.Errorf("init prometheus metric exporter: %w", err)
		}
		opts = append(opts, sdkmetric.WithReader(exp))
		rec.promHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{EnableOpenMetrics: true})

	case "statsd", "none":
		// Keep SDK meter provider active (local reader only); statsd emits UDP datagrams directly in Record*.
	default:
		return nil, fmt.Errorf("unsupported telemetry exporter %q", boot.TelemetryExporter)
	}

	mp := sdkmetric.NewMeterProvider(opts...)
	otel.SetMeterProvider(mp)
	rec.provider = mp
	meter := mp.Meter("github.com/sergeybataev/wilma-hub")

	var err error
	if rec.syncRuns, err = meter.Int64Counter("wilmahub_sync_runs_total"); err != nil {
		return nil, err
	}
	if rec.syncDuration, err = meter.Float64Histogram("wilmahub_sync_duration_seconds"); err != nil {
		return nil, err
	}
	if rec.llmRequests, err = meter.Int64Counter("wilmahub_llm_requests_total"); err != nil {
		return nil, err
	}
	if rec.llmTokens, err = meter.Int64Counter("wilmahub_llm_tokens_total"); err != nil {
		return nil, err
	}
	if rec.llmDuration, err = meter.Float64Histogram("wilmahub_llm_duration_seconds"); err != nil {
		return nil, err
	}
	if rec.notifications, err = meter.Int64Counter("wilmahub_notifications_total"); err != nil {
		return nil, err
	}
	if rec.documents, err = meter.Int64Counter("wilmahub_documents_exported_total"); err != nil {
		return nil, err
	}
	if rec.configReloads, err = meter.Int64Counter("wilmahub_config_reloads_total"); err != nil {
		return nil, err
	}

	// Observable school-state gauges (active only when export_domain_gauges is enabled in runtime config).
	unreadGauge, _ := meter.Int64ObservableGauge("wilmahub_student_unread_messages")
	unackedGauge, _ := meter.Int64ObservableGauge("wilmahub_student_unacked_actionable_items")
	examsGauge, _ := meter.Int64ObservableGauge("wilmahub_student_upcoming_exams_7d")
	absGauge, _ := meter.Int64ObservableGauge("wilmahub_student_unexplained_absences_30d")
	gradeGauge, _ := meter.Float64ObservableGauge("wilmahub_student_latest_grade_numeric")

	_, _ = meter.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		rec.mu.RLock()
		enabled := rec.domainEnabled
		snaps := rec.domainSnapshot
		rec.mu.RUnlock()
		if !enabled {
			return nil
		}
		for _, s := range snaps {
			attrs := metric.WithAttributes(attribute.String("student", s.StudentName))
			o.ObserveInt64(unreadGauge, s.UnreadMessages, attrs)
			o.ObserveInt64(unackedGauge, s.UnackedActionable, attrs)
			o.ObserveInt64(examsGauge, s.UpcomingExams7d, attrs)
			o.ObserveInt64(absGauge, s.UnexplainedAbsences30d, attrs)
			for subj, grade := range s.LatestGradesBySubject {
				o.ObserveFloat64(gradeGauge, grade, metric.WithAttributes(
					attribute.String("student", s.StudentName),
					attribute.String("subject", subj),
				))
			}
		}
		return nil
	}, unreadGauge, unackedGauge, examsGauge, absGauge, gradeGauge)

	return rec, nil
}

// PrometheusHandler returns the OpenMetrics handler when TELEMETRY_EXPORTER=prometheus, else nil.
func (r *Recorder) PrometheusHandler() http.Handler { return r.promHandler }

// SetDomainGauges updates the optional school-state gauge snapshot.
func (r *Recorder) SetDomainGauges(enabled bool, snaps []store.StudentGaugeSnapshot) {
	r.mu.Lock()
	r.domainEnabled = enabled
	r.domainSnapshot = snaps
	r.mu.Unlock()
	if enabled && r.exporterKind == "statsd" && r.statsdAddr != "" {
		for _, s := range snaps {
			r.sendStatsD(fmt.Sprintf("wilmahub.student.unread_messages:%d|g", s.UnreadMessages))
			r.sendStatsD(fmt.Sprintf("wilmahub.student.upcoming_exams_7d:%d|g", s.UpcomingExams7d))
		}
	}
}

func (r *Recorder) RecordSync(ctx context.Context, account, status string, dur time.Duration) {
	r.syncRuns.Add(ctx, 1, metric.WithAttributes(attribute.String("account", account), attribute.String("status", status)))
	r.syncDuration.Record(ctx, dur.Seconds(), metric.WithAttributes(attribute.String("account", account)))
	r.sendStatsD(fmt.Sprintf("wilmahub.sync.runs:1|c\nwilmahub.sync.duration:%d|ms", dur.Milliseconds()))
}

func (r *Recorder) RecordLLM(ctx context.Context, tier, model, status string, dur time.Duration, promptTok, compTok int64) {
	attrs := metric.WithAttributes(attribute.String("tier", tier), attribute.String("model", model), attribute.String("status", status))
	r.llmRequests.Add(ctx, 1, attrs)
	r.llmDuration.Record(ctx, dur.Seconds(), metric.WithAttributes(attribute.String("tier", tier), attribute.String("model", model)))
	if promptTok > 0 {
		r.llmTokens.Add(ctx, promptTok, metric.WithAttributes(attribute.String("tier", tier), attribute.String("model", model), attribute.String("direction", "prompt")))
	}
	if compTok > 0 {
		r.llmTokens.Add(ctx, compTok, metric.WithAttributes(attribute.String("tier", tier), attribute.String("model", model), attribute.String("direction", "completion")))
	}
	r.sendStatsD(fmt.Sprintf("wilmahub.llm.requests:1|c\nwilmahub.llm.duration:%d|ms", dur.Milliseconds()))
}

func (r *Recorder) RecordNotification(ctx context.Context, channel, kind, status string) {
	r.notifications.Add(ctx, 1, metric.WithAttributes(attribute.String("channel", channel), attribute.String("kind", kind), attribute.String("status", status)))
	r.sendStatsD("wilmahub.notifications:1|c")
}

func (r *Recorder) RecordDocument(ctx context.Context, student, kind, status string) {
	r.documents.Add(ctx, 1, metric.WithAttributes(attribute.String("student", student), attribute.String("kind", kind), attribute.String("status", status)))
}

func (r *Recorder) RecordConfigReload(ctx context.Context, source string) {
	r.configReloads.Add(ctx, 1, metric.WithAttributes(attribute.String("source", source)))
}

func (r *Recorder) Shutdown(ctx context.Context) error {
	if r.provider != nil {
		return r.provider.Shutdown(ctx)
	}
	return nil
}

func (r *Recorder) sendStatsD(payload string) {
	if r.exporterKind != "statsd" || r.statsdAddr == "" {
		return
	}
	conn, err := net.DialTimeout("udp", r.statsdAddr, 500*time.Millisecond)
	if err != nil {
		return
	}
	_, _ = conn.Write([]byte(payload))
	_ = conn.Close()
}
