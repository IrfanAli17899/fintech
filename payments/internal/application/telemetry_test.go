package application_test

import (
	"context"
	"github.com/irfanali17899/fintech/payments/internal/domain"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// Instruments created before any provider is set bind to the first real one;
// pinning no-ops first keeps other tests' services off this test's reader.
func init() {
	otel.SetMeterProvider(metricnoop.NewMeterProvider())
	otel.SetTracerProvider(tracenoop.NewTracerProvider())
}

// metricPoints returns each data point of the named metric as its attributes
// plus its sum (counters), count (histograms) or value (gauges).
func metricPoints(t *testing.T, reader *sdkmetric.ManualReader, name string) []map[string]any {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	add := func(set attribute.Set, v float64) {
		p := map[string]any{"value": v}
		for _, kv := range set.ToSlice() {
			p[string(kv.Key)] = kv.Value.Emit()
		}
		out = append(out, p)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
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
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					add(dp.Attributes, float64(dp.Count))
				}
			}
		}
	}
	return out
}

func hasPoint(ps []map[string]any, want map[string]string) bool {
	for _, p := range ps {
		ok := p["value"].(float64) > 0
		for k, v := range want {
			ok = ok && p[k] == v
		}
		if ok {
			return true
		}
	}
	return false
}

func TestPaymentsTelemetry(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	t.Cleanup(func() {
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
	})

	f := setup(t) // built after the providers, so its instruments use them
	f.drain(t)
	clearing, ali := f.accounts(t)
	p := f.create(t, topup(clearing, ali, 500))
	f.relayAll(t, f.svc, time.Now())
	must(t, f.sim.Settle(f.ctx, p.ID))
	f.applyAll(t, f.svc, time.Now())

	if ps := metricPoints(t, reader, "payments.rail.duration"); !hasPoint(ps, map[string]string{"rail": "card", "operation": "initiate", "result": "ok"}) {
		t.Fatalf("payments.rail.duration: %v", ps)
	}
	if ps := metricPoints(t, reader, "payments.outcomes"); !hasPoint(ps, map[string]string{"rail": "card", "kind": "settle", "result": "settled"}) {
		t.Fatalf("payments.outcomes: %v", ps)
	}
	if ps := metricPoints(t, reader, "payments.outcomes.backlog"); len(ps) != 1 {
		t.Fatalf("backlog gauge: %v", ps)
	}
	_, err := f.svc.Reconcile(f.ctx, time.Now(), 500)
	must(t, err)
	kinds := map[any]bool{}
	for _, p := range metricPoints(t, reader, "payments.reconcile.findings") {
		kinds[p["kind"]] = true
	}
	for _, k := range domain.FindingKinds {
		if !kinds[string(k)] {
			t.Fatalf("payments.reconcile.findings: no %s point; every kind is recorded, at zero when absent: %v", k, kinds)
		}
	}
	names := map[string]bool{}
	for _, s := range spans.Ended() {
		names[s.Name()] = true
	}
	for _, want := range []string{"rail.initiate", "outcome.apply", "outcomes.batch", "reconcile"} {
		if !names[want] {
			t.Fatalf("no %s span; got %v", want, names)
		}
	}
}
