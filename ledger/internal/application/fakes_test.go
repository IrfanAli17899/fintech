package application_test

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/irfanali17899/fintech/ledger/ports"
)

// fakeRail counts every call; with calls.fail set, the first calls.fail of
// each kind fail as a timeout would.
type fakeRail struct {
	name  string
	props ports.RailProperties
	calls *railCalls
}

type railCalls struct{ fail, initiate, cancel, reverse int }

var errRailTimeout = errors.New("rail timeout")

func (f fakeRail) Name() string                     { return f.name }
func (f fakeRail) Properties() ports.RailProperties { return f.props }

func (f fakeRail) count(n *int) error {
	*n++
	if *n <= f.calls.fail {
		return errRailTimeout
	}
	return nil
}

func (f fakeRail) Initiate(context.Context, ports.RailInitiateRequest) error {
	return f.count(&f.calls.initiate)
}
func (f fakeRail) Cancel(context.Context, uuid.UUID) error { return f.count(&f.calls.cancel) }
func (f fakeRail) Reverse(context.Context, uuid.UUID, string, int64) error {
	return f.count(&f.calls.reverse)
}

type fakeRegistry map[string]ports.Rail

func (r fakeRegistry) Get(name string) (ports.Rail, bool) { x, ok := r[name]; return x, ok }
func (fakeRegistry) ClaimDue(context.Context, time.Time, time.Duration, int) ([]ports.Outcome, error) {
	return nil, nil
}
func (fakeRegistry) MarkApplied(context.Context, ports.Outcome) error          { return nil }
func (fakeRegistry) RecordFailure(context.Context, ports.Outcome, error) error { return nil }
func (fakeRegistry) Attempts(context.Context, string, int) ([]ports.AttemptRecord, error) {
	return nil, nil
}
func (fakeRegistry) Backlog(context.Context) (ports.Backlog, error) { return ports.Backlog{}, nil }
func (fakeRegistry) StatementBreaks(context.Context, time.Time) ([]ports.StatementBreak, error) {
	return nil, nil
}

var instantInternal = fakeRail{
	name:  "internal",
	props: ports.RailProperties{Instant: true, Reversible: true},
	calls: &railCalls{},
}

// deferredFake is a card-like rail that the tests' calls can watch.
func deferredFake(calls *railCalls) fakeRegistry {
	return fakeRegistry{"internal": instantInternal, "fake": fakeRail{
		name:  "fake",
		props: ports.RailProperties{SettlementDelay: 48 * time.Hour, Reversible: true, CanCancel: true},
		calls: calls,
	}}
}
