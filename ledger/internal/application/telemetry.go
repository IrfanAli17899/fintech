package application

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/irfanali17899/fintech/ledger/internal/domain"
)

const scope = "github.com/irfanali17899/fintech/ledger"

// tracer is resolved on use, not at import: a tracer taken at program start
// stays bound to whatever provider was global then.
func tracer() trace.Tracer { return otel.Tracer(scope) }

// telemetry is the ledger's own metrics. Instruments come from the global
// meter provider: no-ops until the process starts telemetry.
type telemetry struct {
	transactions metric.Int64Counter
	findings     metric.Int64Gauge
	holdsExpired metric.Int64Counter
}

// findingKinds are recorded on every reconcile run, at zero when absent, so a
// cleared finding does not linger on a dashboard at its last value.
var findingKinds = []domain.FindingKind{domain.FindingTrialBalance, domain.FindingBalanceDrift}

func newTelemetry() *telemetry {
	m := otel.Meter(scope)
	return &telemetry{
		transactions: must(m.Int64Counter("ledger.transactions",
			metric.WithDescription("Transactions written, by status, relation and managing module"))),
		findings: must(m.Int64Gauge("ledger.reconcile.findings",
			metric.WithDescription("Findings in the last reconciliation run, by kind"))),
		holdsExpired: must(m.Int64Counter("ledger.holds.expired",
			metric.WithDescription("Internal holds voided by expiry"))),
	}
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
	// managed_by is a module name: a handful of values, safe as a label
	t.transactions.Add(ctx, 1, metric.WithAttributes(attribute.String("managed_by", tx.ManagedBy),
		attribute.String("status", string(tx.Status)), attribute.String("relation", relation)))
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
