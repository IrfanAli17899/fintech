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

	"github.com/irfanali17899/fintech/ledger/internal/application"
	"github.com/irfanali17899/fintech/ledger/internal/domain"
	"github.com/irfanali17899/fintech/rails"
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

	db := connectTestDB(t)
	m := rails.New(db)
	f := setupWith(t, db, m.Registry()) // built after the providers, so its instruments use them
	f.sim = m.Simulator()
	f.drain(t)

	h := cardHold(t, f)
	f.settle(t, h.ID)
	kids, err := f.svc.Children(f.ctx, h.ID)
	must(t, err)
	_, _, err = f.svc.Reverse(f.ctx, application.ReverseCommand{Kind: string(kindRefund), OriginalID: kids[0].ID, Amount: 1000, IdempotencyKey: uuid.NewString()})
	must(t, err)
	f.relayAll(t, time.Now())

	if ps := points(t, reader, "ledger.transactions"); !has(ps, map[string]string{"rail": "card", "status": string(domain.TransactionStatusPending), "relation": ""}) ||
		!has(ps, map[string]string{"rail": "card", "relation": "reverses"}) {
		t.Fatalf("ledger.transactions: %v", ps)
	}
	if ps := points(t, reader, "ledger.outcomes"); !has(ps, map[string]string{"rail": "card", "kind": "settle", "result": "settled"}) {
		t.Fatalf("ledger.outcomes: %v", ps)
	}
	rd := points(t, reader, "ledger.rail.duration")
	for _, op := range []string{"initiate", "refund"} {
		if !has(rd, map[string]string{"rail": "card", "operation": op, "result": "ok"}) {
			t.Fatalf("ledger.rail.duration has no card %s: %v", op, rd)
		}
	}
	if ps := points(t, reader, "ledger.outcomes.backlog"); len(ps) != 1 {
		t.Fatalf("backlog gauge should report unapplied decisions: %v", ps)
	}

	names := map[string]bool{}
	for _, s := range spans.Ended() {
		names[s.Name()] = true
	}
	for _, want := range []string{"rail.initiate", "rail.refund", "outcome.apply", "outcomes.batch"} {
		if !names[want] {
			t.Fatalf("no %s span; got %v", want, names)
		}
	}
}
