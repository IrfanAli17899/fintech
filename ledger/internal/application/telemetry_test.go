package application_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/irfanali17899/fintech/ledger/api"
	"github.com/irfanali17899/fintech/ledger/internal/adapter"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
)

// The global OpenTelemetry providers hand instruments created before any
// provider is set to the first real one. Pinning no-ops before any test runs
// keeps services from earlier tests (whose databases are closed by then) off
// the reader TestLedgerTelemetry installs.
func init() {
	otel.SetMeterProvider(metricnoop.NewMeterProvider())
	otel.SetTracerProvider(tracenoop.NewTracerProvider())
}

// points returns every data point of the named metric as attribute sets, with
// the sum (counters), count (histograms) or value (gauges) of each.
func points(t *testing.T, reader *sdkmetric.ManualReader, name string) []map[string]any {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			add := func(set attribute.Set, v float64) {
				p := map[string]any{"value": v}
				for _, kv := range set.ToSlice() {
					p[string(kv.Key)] = kv.Value.Emit()
				}
				out = append(out, p)
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					add(dp.Attributes, float64(dp.Value))
				}
			case metricdata.Gauge[int64]:
				for _, dp := range d.DataPoints {
					add(dp.Attributes, float64(dp.Value))
				}
			case metricdata.Gauge[float64]:
				for _, dp := range d.DataPoints {
					add(dp.Attributes, dp.Value)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					add(dp.Attributes, float64(dp.Count))
				}
			}
		}
	}
	return out
}

func has(ps []map[string]any, want map[string]string) bool {
	for _, p := range ps {
		ok := true
		for k, v := range want {
			if p[k] != v {
				ok = false
			}
		}
		if ok && p["value"].(float64) > 0 {
			return true
		}
	}
	return false
}

func TestLedgerTelemetry(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	t.Cleanup(func() {
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	})

	f := setup(t) // built after the providers, so its instruments use them
	l := adapter.NewLedger(f.svc)
	cash := f.account(t, domain.AccountAsset)
	ali := f.account(t, domain.AccountLiability)
	shop := f.account(t, domain.AccountLiability)
	f.post(t, transfer(cash, ali, 1000, uuid.NewString()))
	h := managedHold(t, f, l, ali, shop, 400, nil)
	_, err := l.Capture(api.AsModule(f.ctx, "payments"), api.Capture{IdempotencyKey: uuid.NewString(), HoldID: h.ID, Final: true})
	must(t, err)
	_, err = f.svc.Reconcile(f.ctx, time.Now())
	must(t, err)

	ps := points(t, reader, "ledger.transactions")
	if !has(ps, map[string]string{"managed_by": "", "status": string(domain.TransactionStatusPosted), "relation": ""}) ||
		!has(ps, map[string]string{"managed_by": "payments", "status": string(domain.TransactionStatusPending), "relation": ""}) ||
		!has(ps, map[string]string{"managed_by": "payments", "relation": "captures"}) {
		t.Fatalf("ledger.transactions: %v", ps)
	}
	if ps := points(t, reader, "ledger.reconcile.findings"); len(ps) != 2 {
		t.Fatalf("findings gauge should report both kinds: %v", ps)
	}

	names := map[string]bool{}
	for _, s := range spans.Ended() {
		names[s.Name()] = true
	}
	if !names["reconcile"] {
		t.Fatalf("no reconcile span; got %v", names)
	}
}
