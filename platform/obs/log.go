// Package obs is the process's observability: structured logs now; traces
// and metrics alongside them.
package obs

import (
	"context"
	"errors"
	"io"
	"log/slog"

	"github.com/irfanali17899/fintech/platform/httpx"
	"go.opentelemetry.io/otel/trace"
)

// NewLogger returns a structured logger at level: JSON for machines (log
// collectors parse it without guessing) or key=value text for people. Every
// record logged with a request's context carries that request's id and, when
// it is traced, its trace and span ids. Each extra handler (the OpenTelemetry
// log exporter) receives the same records.
func NewLogger(w io.Writer, level slog.Level, json bool, extra ...slog.Handler) *slog.Logger {
	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler = slog.NewTextHandler(w, opts)
	if json {
		h = slog.NewJSONHandler(w, opts)
	}
	if len(extra) > 0 {
		h = fanout{level: level, handlers: append([]slog.Handler{h}, extra...)}
	}
	return slog.New(contextHandler{h})
}

// ParseLevel accepts debug, info, warn or error.
func ParseLevel(s string) (slog.Level, error) {
	var l slog.Level
	err := l.UnmarshalText([]byte(s))
	return l, err
}

// contextHandler adds what the context knows about the current request to
// every record, so call sites only pass ctx.
type contextHandler struct{ slog.Handler }

func (h contextHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := httpx.RequestIDFrom(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h contextHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return contextHandler{h.Handler.WithAttrs(as)}
}

func (h contextHandler) WithGroup(name string) slog.Handler {
	return contextHandler{h.Handler.WithGroup(name)}
}

// fanout sends each record to several handlers, at one level.
type fanout struct {
	level    slog.Level
	handlers []slog.Handler
}

func (f fanout) Enabled(_ context.Context, l slog.Level) bool { return l >= f.level }

func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range f.handlers {
		errs = append(errs, h.Handle(ctx, r.Clone()))
	}
	return errors.Join(errs...)
}

func (f fanout) WithAttrs(as []slog.Attr) slog.Handler {
	out := fanout{level: f.level}
	for _, h := range f.handlers {
		out.handlers = append(out.handlers, h.WithAttrs(as))
	}
	return out
}

func (f fanout) WithGroup(name string) slog.Handler {
	out := fanout{level: f.level}
	for _, h := range f.handlers {
		out.handlers = append(out.handlers, h.WithGroup(name))
	}
	return out
}
