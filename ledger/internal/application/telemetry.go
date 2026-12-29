package application

import (
	"context"
	"errors"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/ledger/ports"
	"github.com/irfanali17899/fintech/platform/obs"
)

const scope = "github.com/irfanali17899/fintech/ledger"

// tracer is resolved on use, not at import: a tracer taken at program start
// stays bound to whatever provider was global then.
func tracer() trace.Tracer { return otel.Tracer(scope) }

// telemetry is the ledger's own metrics. Instruments come from the global
// meter provider: no-ops until the process starts telemetry.
type telemetry struct {
	transactions metric.Int64Counter
	outcomes     metric.Int64Counter
	railDuration metric.Float64Histogram
	findings     metric.Int64Gauge
	holdsExpired metric.Int64Counter
	unregister   func() error
}

// findingKinds are recorded on every reconcile run, at zero when absent, so a
// cleared finding does not linger on a dashboard at its last value.
var findingKinds = []domain.FindingKind{
	domain.FindingOrphanAttempt, domain.FindingDivergence, domain.FindingUnapplied,
	domain.FindingStuck, domain.FindingTrialBalance, domain.FindingBalanceDrift,
}

func newTelemetry(rails ports.RailRegistry) *telemetry {
	m := otel.Meter(scope)
	t := &telemetry{
		transactions: must(m.Int64Counter("ledger.transactions",
			metric.WithDescription("Transactions written, by rail, status and relation"))),
		outcomes: must(m.Int64Counter("ledger.outcomes",
			metric.WithDescription("Rail outcomes handled by the worker, by rail, kind and result"))),
		railDuration: must(m.Float64Histogram("ledger.rail.duration", metric.WithUnit("s"),
			metric.WithDescription("Time spent in calls to a rail, by rail, operation and result"))),
		findings: must(m.Int64Gauge("ledger.reconcile.findings",
			metric.WithDescription("Findings in the last reconciliation run, by kind"))),
		holdsExpired: must(m.Int64Counter("ledger.holds.expired",
			metric.WithDescription("Internal holds voided by expiry"))),
	}
	backlog := must(m.Int64ObservableGauge("ledger.outcomes.backlog",
		metric.WithDescription("Rail outcomes waiting: due for a decision, or decided and not yet applied")))
	age := must(m.Float64ObservableGauge("ledger.outcomes.oldest_age", metric.WithUnit("s"),
		metric.WithDescription("Age of the oldest waiting outcome, by state: the worker's lag")))
	reg, err := m.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		b, err := rails.Backlog(ctx)
		if err != nil {
			return err
		}
		due, unapplied := metric.WithAttributes(attribute.String("state", "due")), metric.WithAttributes(attribute.String("state", "unapplied"))
		o.ObserveInt64(backlog, b.Due, due)
		o.ObserveInt64(backlog, b.Unapplied, unapplied)
		o.ObserveFloat64(age, b.OldestDue.Seconds(), due)
		o.ObserveFloat64(age, b.OldestUnapplied.Seconds(), unapplied)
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
		panic("ledger telemetry: " + err.Error())
	}
	return v
}

// posted counts a transaction once it is committed.
func (t *telemetry) posted(ctx context.Context, tx *domain.Transaction) {
	relation := ""
	if tx.Relation != nil {
		relation = string(*tx.Relation)
	}
	// kind is free text chosen by callers: unbounded as a label, so it stays
	// on spans only
	t.transactions.Add(ctx, 1, metric.WithAttributes(
		attribute.String("rail", railName(tx.Rail)),
		attribute.String("status", string(tx.Status)), attribute.String("relation", relation)))
}

func (t *telemetry) outcome(ctx context.Context, o ports.Outcome, result string) {
	t.outcomes.Add(ctx, 1, metric.WithAttributes(
		attribute.String("rail", o.Rail), attribute.String("kind", string(o.Kind)), attribute.String("result", result)))
}

// railCall runs one call to a rail as a span and a duration sample, with its
// result: ok, bounced (the rail refused, a normal answer) or error.
func (t *telemetry) railCall(ctx context.Context, rail, op string, call func(context.Context) error) error {
	ctx, span := tracer().Start(ctx, "rail."+op, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("rail", rail)))
	defer span.End()
	elapsed := obs.StartTimer()
	err := call(ctx)

	result := "ok"
	var bounce *ports.RailBounce
	switch {
	case errors.As(err, &bounce):
		result = "bounced"
	case err != nil:
		result = "error"
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.SetAttributes(attribute.String("result", result))
	t.railDuration.Record(ctx, elapsed().Seconds(), metric.WithAttributes(
		attribute.String("rail", rail), attribute.String("operation", op), attribute.String("result", result)))
	return err
}

func (t *telemetry) expired(ctx context.Context, n int) { t.holdsExpired.Add(ctx, int64(n)) }

func (t *telemetry) reconciled(ctx context.Context, rep *domain.ReconciliationReport) {
	counts := map[domain.FindingKind]int64{}
	for _, f := range rep.Findings {
		counts[f.Kind]++
	}
	for _, k := range findingKinds {
		t.findings.Record(ctx, counts[k], metric.WithAttributes(attribute.String("kind", string(k))))
	}
}

func railName(r string) string {
	if r == "" {
		return domain.RailInternal
	}
	return r
}
