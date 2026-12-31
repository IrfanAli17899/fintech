package application

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/irfanali17899/fintech/payments/internal/domain"
	"github.com/irfanali17899/fintech/payments/ports"
	"github.com/irfanali17899/fintech/platform/obs"
)

const scope = "github.com/irfanali17899/fintech/payments"

// tracer is resolved on use, not at import: a tracer taken at program start
// stays bound to whatever provider was global then.
func tracer() trace.Tracer { return otel.Tracer(scope) }

// telemetry is payments' own metrics: what it asks the rails and what it
// does with their answers. Instruments come from the global meter provider:
// no-ops until the process starts telemetry.
type telemetry struct {
	outcomes     metric.Int64Counter
	railDuration metric.Float64Histogram
	findings     metric.Int64Gauge
	unregister   func() error
}

func newTelemetry(rails ports.RailRegistry) *telemetry {
	m := otel.Meter(scope)
	t := &telemetry{
		outcomes: must(m.Int64Counter("payments.outcomes",
			metric.WithDescription("Rail outcomes handled by the worker, by rail, kind and result"))),
		railDuration: must(m.Float64Histogram("payments.rail.duration", metric.WithUnit("s"),
			metric.WithDescription("Time spent in calls to a rail, by rail, operation and result"))),
		findings: must(m.Int64Gauge("payments.reconcile.findings",
			metric.WithDescription("Findings in the last reconciliation run, by kind"))),
	}
	backlog := must(m.Int64ObservableGauge("payments.outcomes.backlog",
		metric.WithDescription("Rail decisions not yet applied")))
	age := must(m.Float64ObservableGauge("payments.outcomes.oldest_age", metric.WithUnit("s"),
		metric.WithDescription("Age of the oldest unapplied decision: the worker's lag")))
	reg, err := m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		b, err := rails.Backlog(ctx)
		if err != nil {
			return err
		}
		o.ObserveInt64(backlog, b.Unapplied)
		o.ObserveFloat64(age, b.OldestUnapplied.Seconds())
		return nil
	}, backlog, age)
	must(struct{}{}, err)
	t.unregister = reg.Unregister
	return t
}

// must stops start-up on an instrument the SDK refuses: only an invalid
// static name can cause it, which is a programming error.
func must[T any](v T, err error) T {
	if err != nil {
		panic("payments telemetry: " + err.Error())
	}
	return v
}

func (t *telemetry) outcome(ctx context.Context, o ports.Outcome, result string) {
	t.outcomes.Add(ctx, 1, metric.WithAttributes(
		attribute.String("rail", o.Rail), attribute.String("kind", string(o.Kind)), attribute.String("result", result)))
}

// railCall runs one call to a rail as a span and a duration sample, with its
// result: ok or error. A refusal is a decision the rail records, not a
// result of the call.
func (t *telemetry) railCall(ctx context.Context, rail, op string, call func(context.Context) error) error {
	ctx, span := tracer().Start(ctx, "rail."+op, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("rail", rail)))
	defer span.End()
	elapsed := obs.StartTimer()
	err := call(ctx)

	result := "ok"
	if err != nil {
		result = "error"
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.SetAttributes(attribute.String("result", result))
	t.railDuration.Record(ctx, elapsed().Seconds(), metric.WithAttributes(
		attribute.String("rail", rail), attribute.String("operation", op), attribute.String("result", result)))
	return err
}

// reconciled records every kind on every run, at zero when absent, so a
// cleared finding does not linger on a dashboard at its last value.
func (t *telemetry) reconciled(ctx context.Context, rep *domain.ReconciliationReport) {
	counts := map[domain.FindingKind]int64{}
	for _, f := range rep.Findings {
		counts[f.Kind]++
	}
	for _, k := range domain.FindingKinds {
		t.findings.Record(ctx, counts[k], metric.WithAttributes(attribute.String("kind", string(k))))
	}
}
