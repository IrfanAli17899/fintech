package adapter

import (
	"context"
	"errors"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/irfanali17899/fintech/platform/errdefs"
)

// the tracer is resolved on each call, not at import: one taken at program
// start stays bound to whatever provider was global then
func traced(ctx context.Context, op string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return otel.Tracer("github.com/irfanali17899/fintech/ledger/api").Start(ctx, "ledger."+op, trace.WithAttributes(attrs...))
}

// end closes a span with the call's outcome. A refusal with a code (say
// INSUFFICIENT_FUNDS) is a correct answer, tagged but not a failed span; only
// internal errors mark the span as an error, so a trace's error rate means
// something broke.
func end(span trace.Span, res resultish, err error) {
	defer span.End()
	if err == nil {
		if res.replayed {
			span.SetAttributes(attribute.Bool("replayed", true))
		}
		return
	}
	var e *errdefs.Error
	if errors.As(err, &e) {
		span.SetAttributes(attribute.String("error.code", e.Code))
		if e.Category != errdefs.Internal {
			return
		}
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

type resultish struct{ replayed bool }
