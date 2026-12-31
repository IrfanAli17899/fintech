# Architecture

One Go module, one Postgres, one schema per bounded-context module.
Modules talk only through exported contract packages; implementation is
hidden under `internal/` and enforced by the compiler. The rules the compiler
cannot see are enforced by `internal/archtest`.

## Status

Architecture settled for v0.1.0 (not yet tagged). Everything below is true in
the code.

- planned features: the wallet module (first product on top of `payments/api`
  and `ledger/api`)
- known limits, deliberately out of scope for now: no authentication on any
  endpoint; rails and the bank are simulators, driven from the admin
  listener; no chargebacks yet: the card rail supports merchant refunds, and
  rail-initiated reversals arrive with disputes in Build 2

## Layout

Business modules sit at the root, one folder each; `cmd/` holds binaries,
`platform/` shared infrastructure, and the root `internal/` what is private to
this repo.

```
cmd/server/main.go               loads settings, starts telemetry, lists the modules, runs

<module>/                        ledger/, payments/, rails/; later wallet/, identity/ ...
  api/                           inbound contract: what the module offers; consumers import
  ports/                         outbound contracts: what the module needs; implementers import
  codes/                         error codes a caller can receive; leaf, zero deps
  migrations/  migrate.go        schema <module>.*, embedded, own tracking table
  module.go                      New(deps) *Module; API(); RegisterRoutes; Start/Stop; Seed
  internal/
    domain/                      entities, invariants, derived views, error constructors
    application/                 one Service; one file per use case or concern, background
                                 jobs beside the use case they run
      port/                      UnitOfWork, the only abstracted dependency (ledger)
    persistence/                 Postgres repos (concrete), Stores, the Postgres UnitOfWork
    adapter/                     api over application; the only domain <-> api mapping
    transport/http/              handlers + JSON DTOs; depend on api only

internal/app/                    the composition root: migrates, seeds, serves module
                                 routes with /healthz and /readyz, starts and stops modules
internal/config/                 this deployment's settings and their checks
internal/archtest/               tests that enforce the dependency rules below
platform/                        infrastructure with no module knowledge: config (reads
                                 .env and the environment), database, errdefs, httpx,
                                 obs (logs, traces, metrics), scheduler
deploy/grafana/                  the provisioned dashboard for the local stack
```

A module's `api/`, `codes/`, `ports/` and root package are importable by
other modules and by other repositories; its `internal/` is not, and the
compiler enforces that.

A module has only the contract packages it needs. The ledger needs nothing
from outside, so it has no `ports/`. Rails offers nothing inbound, so it has
no `api/` or `codes/`; it implements payments' ports.

## Module map

Modules sit in layers. Calls go down only; nothing depends on a module above
it. In scope today: ledger, payments, rails. The rest is the roadmap, here so
the boundaries are checked against it.

```
 edge       authentication                                    (Build 2)
 product    wallet (B2)       lending (B3)       promotions (B3)
 guards     identity (B2) -> limits (B2) -> risk (B2)          asked before money moves
 workflow   payments          disputes (B2)      settlement (B3)
 core       ledger                               rails
 consumers  reporting, notifications (capstone): events only
```

- a workflow records what it is about to do in its own transaction, then
  calls the module below with that record's id as the idempotency key, and
  repairs half-done work by retrying
- information goes up as events, and only once a second consumer exists
- guards are asked by each product, not by payments: a chargeback or a
  merchant payout must not be refused by a customer's spending limit, and
  payments would otherwise have to know users and tiers

## Dependency rules

Enforced by `internal/archtest` on every `make test`. The checker finds
every module (a top-level folder with a `module.go`) and applies the same
rules to each, including that SQL and migrations name only the module's own
schema; it is itself tested against a good and a bad fixture repository.
Module dependencies are declared in its test, so a new edge is a visible
decision:

```
payments → ledger     calls ledger/api
rails    → payments   implements payments/ports
ledger   → nothing
```

Within a module:

```
application  → domain, application/port, persistence, <module>/ports, <module>/codes,
               other modules' api and codes it declares
               (persistence is the concrete repos: the deliberate "repos are
               concrete" decision, not a leak; use cases never see database/sql)
persistence  → domain
domain       → <module>/codes
adapter      → application, api, domain           (only package that sees both sides)
transport    → api, codes                         (never application or domain)
<module>/api → <module>/codes
codes, ports → nothing in the module
other module → <module>/api only (never the Admin interface)
implementer  → <module>/ports only
platform     → nothing outside platform
main         → module roots and platform
```

Nothing imports another module's `internal/`. No transaction crosses a module
boundary; consistency across modules is idempotency keys, an outbox,
outcome rows and reconciliation.

## Modules

```
ledger    accounts, transactions, entries, balances, idempotency_keys, balance
          checkpoints. A book of record: it never talks to the outside world
payments  intents (a payment or a refund), the holds they placed, their results,
          the outbox of rail commands. Owns the rail port; calls ledger/api only
rails     attempts, decisions, deliveries, bank statement lines; implements
          payments/ports (raast, sarie, card, swift); a simulator plays the
          networks and the bank. Never sees a ledger id
```

Planned modules (README roadmap): identity, limits, wallet, risk, disputes
(Build 2); settlement, lending, promotions (Build 3). Each gets the same shape
and depends on others only through their `api/`.

## Contract surfaces

- `ledger/api.Ledger`: accounts, balance, history, Post, Reverse, Capture,
  Void, Settle, GetTransaction, and `Transactions` (pages the transactions a
  module manages, for its reconciliation). Other modules get it from
  `Module.API()`.
- `ledger/api.AsModule(ctx, name)`: marks a call as coming from a module. A
  transaction posted with `Managed` is stamped `managed_by` that name, and
  every child (capture, settle, void, reversal) inherits it. Only calls
  marked with the same name may change it; anyone else gets
  `TRANSACTION_MANAGED`. Reads are not restricted.
- `payments/api.Payments`: Create (one shape for top-ups and payouts: rail,
  kind, amount, debit and credit account), Refund, Cancel, Get.
- `<module>/api.<Module>Admin` (`LedgerAdmin`, `PaymentsAdmin`): rebuild and
  verify balances, reconciliation. Each module wires its own to its own
  transport, served only on the private admin listener (`ADMIN_ADDR`,
  default `127.0.0.1:4001`); `Module` has no accessor for it, so no other
  module can receive it.
- `codes`: every error code a caller of that module can receive. Renaming
  one is a breaking change. The HTTP transport adds `INVALID_JSON`,
  `UNKNOWN_FIELD` and `INVALID_ID`.
- `payments/ports.Rail` / `RailRegistry`: what payments needs from rails. A
  rail is told three things, each keyed by the payment's intent id:
  `Initiate`, `Cancel`, `Reverse` (a refund, keyed by the refund's id too).
  An error means "try again"; a refusal is not an error but a decision the
  rail records. The registry hands out decisions to apply under a lease
  (`ClaimDue`), takes payments' ack (`MarkApplied`) and failures
  (`RecordFailure`), pages attempts for reconciliation (`Attempts`), and
  compares the bank's statements with the decisions (`StatementBreaks`). A
  rail declares its behaviour as properties (instant, reversible, can
  cancel, can bounce, settlement delay), so payments never branches on a
  rail's name.
- `rails.Simulator`: what the admin listener drives in place of the outside
  world: a network settling or bouncing a payment, and the bank's statement.

## A card top-up

```
1  payments   insert the intent (status requested)            answers 201 after step 3
2  ledger     Post(pending, Managed) key payments:<intent id>  the hold, in the ledger's own transaction
3  payments   insert intent_holds + rail_commands(initiate)    status processing
4  relay      rail.Initiate(intent id)                         rails.attempts
5  network    settles or bounces                               rails.decisions + deliveries
6  outcomes   ledger.Settle or ledger.Void                     key settle:/bounce:/cancel:<intent id>
7  payments   insert intent_results                            settled, failed or cancelled
8  rails      MarkApplied                                      the ack
```

Steps 1-3 run in the request. Every step is its own transaction, and a crash
between any two is finished by something: a retry with the same key or the
`repair-intents` job (1-3), the relay (4), rails writing a decision and its
delivery together (5), the outcome worker re-claiming an unacked delivery
(6-8). The ledger key makes a
replay of step 2 land on the same hold, and a replay of step 6 on the same
closing row. Each row of that crash matrix is a test.

A refund is an intent of its own (`kind = refund`, `parent_intent_id`): a
pending reversal of the payment's ledger transaction, then a `refund`
command, then Settle or Void as above. A cancel queues a `cancel` command;
the rail decides whether the payment ends cancelled or as it had already
decided.

## Background jobs

Jobs are application use cases. `module.go` schedules them via
`platform/scheduler`; `main` only calls Start/Stop. Every job must be safe on N
replicas: a lease or `SKIP LOCKED` held for the duration of the work, never
just the select. Paged jobs walk by id, so a row that keeps failing never
blocks the rest.

Each job takes its "now" from the database (see Decisions).

Ledger:
- `expire-holds` (1m): voids unmanaged holds past their expiry, one
  transaction per hold. Managed holds are left to the module that manages them
- `checkpoint` (5m): folds transactions older than 15 minutes into the
  balance checkpoints
- `reconcile` (15m): the ledger's own books, logs findings
- `expire-keys` (1h): deletes callers' idempotency keys past their TTL

Payments:
- `rail-outbox` (5s): sends queued rail commands (initiate, cancel, refund),
  with a lease and exponential backoff
- `outcomes` (10s): applies rail decisions to the ledger and the intent, then
  acks them
- `repair-intents` (30s): places again the hold of an intent still
  `requested` after 30 seconds, under the same ledger key
- `expire-payments` (1m): asks a cancellable rail to cancel a payment past
  its settlement delay plus 48 hours. It never voids a hold itself: the
  rail's answer decides
- `reconcile-payments` (15m): payments vs ledger vs rails vs bank, logs
  findings

## Decisions

- one repository, modular monolith. Module contracts are importable, so other
  products can use the ledger as a library without a split. A module gets its
  own `go.mod` or repository when a second consumer needs a different release
  cadence, not before; the enforced boundaries make that step mechanical
- the ledger is a book of record and never talks to the outside world.
  Payments owns everything that does: the rail port, the outbox, the relay,
  applying decisions, rail-side reconciliation. So rails are not in the
  ledger's public contract, and a product never names a rail to the ledger
- kind is product vocabulary (free text); lineage is ledger-owned
  (relation + parent_id); every child carries a relation (CHECK)
- three lifecycle states: pending | posted | voided, derived, never stored.
  A pending transaction is closed by a child row: `settles` or `voids`
  (carrying the reason), with no entries, at most one per pending
  transaction. `ledger.transactions_current` derives status, `posted_at` and
  `status_reason`, and every read goes through it. A hold settled through
  capture children ends voided; `domain.Summarize` labels it
  `settled_via_children` or `partially_settled`
- why closing rows and not an events table: the state change is itself a
  ledger fact with an id, a time and a sequence, linked by the same
  `parent_id` as captures and reversals, so one table and one lineage cover
  both audit and linking (the TigerBeetle model: a pending transfer is
  posted or voided by another transfer). A separate events table would be a
  second history to keep in step with the first
- payments follows the same model: `intents`, `intent_holds` and
  `intent_results` are insert-only, and `payments.intents_current` derives
  status (`requested` with no hold, `processing` with a hold and no result,
  then the result). Only `rail_commands` changes: it is work state (lease,
  backoff, sent), not history
- managed transactions: a hold payments places is stamped `managed_by =
  'payments'`, a database trigger makes every child carry its parent's
  value, and the ledger refuses any change from another caller. So an HTTP
  capture or void cannot close money a rail is still moving, and the ledger
  still knows nothing about rails. There is no bypass: an operator fixes a
  stuck payment through payments, so the rail is told
- ⚠ trust limit: in one binary any module can call `AsModule(ctx,
  "payments")`. This stops HTTP callers and mistakes, not a hostile module.
  Across a network the name comes from the peer's verified identity (mTLS),
  and the rule and the code do not change
- business rules live in Go, not SQL. SQL keeps integrity: append-only
  triggers, and the live-balance query the cache is verified against
- balances are a rebuildable cache, verified continuously
- outbound ports are exported because Go's `internal/` rule would otherwise
  block implementers
- payments never decides a rail's outcome: it never voids its own hold on a
  timer and never settles one without a decision. Expiry asks the rail to
  cancel; a rail that cannot cancel is reported by reconciliation as
  `overdue`, for an operator
- payments tells rails through an outbox: the request writes the hold to the
  ledger, then the rail command to `payments.rail_commands` with the hold's
  id, and the `rail-outbox` job sends it. A rail can never act on money the
  ledger did not hold, and every payment answers `processing` until the rail
  decides
- rails decide on their own. What a rail was asked (`attempts`) and what it
  decided (`decisions`) are insert-only facts; an attempt has at most one
  fate (settle or cancel, a unique index). Only `deliveries` (has payments
  applied it, lease, backoff) changes, and only rails writes it; payments
  acks through ports. That is the webhook model: the sender retries until the
  receiver acks, and the receiver's apply is idempotent. A consumer-side
  cursor over decisions would skip a decision that commits late behind it,
  since a Postgres sequence is insert order, not commit order
- reconciliation reports, it never changes anything. Each check reads both
  sides through their owners' api, paged, never a cross-schema join. The
  ledger checks its own books. Payments runs five passes: payments vs the
  ledger's managed transactions (missing, amount, currency, status, a ledger
  hold no payment knows), rails vs payments (an attempt no payment knows, a
  decision payments has not applied, one applied against the wrong state),
  rail commands stuck after ten failures, payments overdue that nothing will
  chase, and the bank's statement vs the rails' decisions. A disagreement
  that could be a payment caught between two writes is read again before it
  is reported, and orphans get ten minutes' grace
- repos are concrete: tests run against real Postgres, so repo interfaces
  would have one implementation and no test boundary. The ledger's only
  application port is UnitOfWork, so use cases never see a database
  transaction. Payments needs none: a write is one statement, or one repo
  call's own transaction (a hold's record and its rail command)
- one `Service` struct per module: it is a dependency bag; what a caller may
  reach is decided by the api interfaces, not by splitting the struct
- api is designed as if remote: every mutating call takes a required
  idempotency key, errors cross as codes, DTOs are plain values.
  `CreateAccount` is the exception: it is idempotent on its natural key
  (owner, type, currency), and a repeat returns `ACCOUNT_EXISTS`. Cancel is
  idempotent on the payment: asking twice queues one command
- a replayed payment returns the payment as it stands now (`200`, not
  `201`), not a frozen copy of the first answer: a frozen `processing` after
  the payment settled would be a lie. A key reused with a different request
  is refused, as in the ledger
- migrations are append-only from the v0.1.0 baseline. Before it they are
  squashed into one `001_schema` per module and edited in place, so a local
  database from before a schema change needs `make db-reset`; the history
  is in `docs/stories`
- tests run against their own database (`fintech_test`, `make test-db`) and
  packages run serially (`-p 1`) because they share it
- connection pool: nothing holds a database transaction while it calls
  another module or a rail. A ledger post holds one connection; payments
  holds one per statement, between calls. Every replica opens its own pool,
  so replicas × DB_MAX_OPEN < max_connections − headroom (migrations, psql,
  admin)
- one clock: every stored or compared time comes from Postgres. Jobs read
  `now()` once per run, default expiries are computed in SQL, and archtest
  forbids `time.Now` in any module. Two application hosts a few minutes
  apart would otherwise each see the other's leases as expired. Latency is
  measured with `platform/obs.StartTimer`, never stored
- a transaction balances twice over: the application validates it, and
  deferred constraint triggers refuse at COMMIT any transaction with fewer
  than two entries, unequal debits and credits, or more than one currency.
  At most 100 entries, one per account: partial captures and reversals scale
  each leg against what that account has left, by largest remainder, so a
  leg is never given more than it holds
- refunds never exceed the original, even concurrently: the ledger locks
  the original while it reverses it, and pending refunds count against what
  is left, so two racing refunds serialise and the second is refused
- history is append-only in the database too: entries and transactions are
  never updated, deleted or truncated, and a closing row must close a
  pending transaction and move no money. The triggers do it, grants back
  them up (UPDATE stays granted only because `SELECT ... FOR UPDATE` needs
  it), and the server refuses to run as a Postgres superuser in prod, since
  a superuser can switch both off
- idempotency keys have a scope and a caller. Callers' keys are `api`, the
  ledger's own (`expire:` ...) are `system`, so a caller cannot claim a key
  the ledger will need. Within a scope, keys belong to the calling module
  (`''` for HTTP), so an HTTP caller sending `payments:<id>` gets a key of
  its own and payments' retry still replays its own hold. Callers' keys
  expire after `IDEMPOTENCY_KEY_TTL` (default 30 days); system keys are kept
- a rail that cannot be reached never fails a payment: the command waits in
  the outbox and is retried with backoff; reconciliation reports a command
  stuck after ten failures
- two dates per transaction: `created_at` / `posted_at` are the ledger's
  (immutable, drive ordering and audit); `effective_at` is the caller's
  business date, never in the future, at most `LEDGER_MAX_BACKDATE` (default
  30 days) in the past. Statements order by entry sequence and filter by
  effective date. No period close yet
- `description` and `metadata` belong to the caller, for display; the ledger
  never reads them. Everything the caller chose is in the idempotency hash,
  so a key reused with a different request is refused, not replayed
- no `PostInTx`: a transaction cannot cross a module boundary, and could not
  cross the network when the ledger runs as a service. Payments is the
  pattern every product follows instead (see "A card top-up")
- drift is found from checkpoints, not a full scan: every account's sums
  as of a transaction `seq` watermark, plus `ledger.balance_delta`, which
  reads only the transactions after it and those their closes touch.
  Accounts that differ are rechecked against every entry before anything is
  reported, so a stale checkpoint costs a recheck, never a false finding.
  The watermark lags the clock by 15 minutes because `seq` is insert order,
  not commit order; that assumes no ledger transaction runs longer. The
  trial balance sums the balance cache, one row per account
- observability is OpenTelemetry over OTLP, off when no endpoint is set:
  a span per request (named by route), use case, query, rail call and worker
  outcome; ledger metrics (transactions by managing module, holds expired,
  findings), payments metrics (rail latency, outcomes, worker backlog and
  lag, findings); JSON logs carrying `trace_id` and `request_id`. Refusals
  with a code are tagged, not failed: only internal errors count as errors
- configuration is read once at start-up from the environment, with `.env`
  (or `ENV_FILE`) filling gaps; a real environment variable always wins, and
  a bad start reports every problem at once. Prod requires TLS to Postgres
- request bodies are at most 1 MiB, exactly one JSON value, with no field
  the endpoint does not know
- docs: this file and the code always describe the system as it is now, and
  every change updates them. `docs/stories` is a dated journal of why; a story
  is never rewritten to match later code
- deployment shapes: in-process today; later, `cmd/ledger-svc` with a gRPC
  adapter implementing the same api interfaces

## Parked

Deliberately not done yet. Each line: what, why it waits, where it lands.

- authentication (API keys for products, JWT for users): nothing is exposed yet; Build 2
- module identity from a verified peer instead of `AsModule`: needs a network boundary; Build 4
- guard approval on customer payments (`initiated_by`, an opaque `approval_ref` from identity, limits and risk): the guards do not exist yet; Build 2
- chargebacks (rail-initiated reversals): need the disputes lifecycle; Build 2
- refusing a rail decision that contradicts a payment's recorded result, instead of keeping the first result: reconciliation reports it today; before real rails
- telling an expiry apart from a user cancel in the ledger's void reason: the log line says which; with disputes
- incremental authorization (raise a hold before capture): additive, no consumer yet; Build 3
- merchant-chosen capture amount on card holds: card settles the full authorization today; Build 3
- a fresh schema per test (dukan's `testdb.Fresh`) or testcontainers: would remove `drain()` and `-p 1`; capstone
- reconciliation watermarks for payments, attempts and managed transactions (only what changed since the last clean run): every run reads all of history, fine at this size; balances already use checkpoints; capstone
- real statement formats (camt.053, MT940) and statement periods: the simulator copies decisions; with a real bank
- the outbox relay and the outcome worker publishing to Kafka instead of polling: the tables stay as the outbox either way; Build 4
- statements as an async read model (CQRS): only if read load demands it; capstone
- a real status for holds settled through captures: the settlement label covers it; capstone
- `platform/` as its own repository: dukan depends on it too; when a third consumer appears
- `internal/archtest` as its own library: dukan carries a drifted copy; extract once both repos share one module layout, after evaluating `go-arch-lint` and `arch-go` (neither checks SQL schema ownership, which this one does)
- a clearer error than `INVALID_JSON` for a fractional amount: cosmetic
- period close (nothing may land before a closed month): needs an accounting calendar; with reporting
- get-or-create for accounts (callers handle `ACCOUNT_EXISTS` today): convenience; with the wallet
- alerting rules on the dashboard's signals (findings, worker lag): with a real deployment

## Not this

- no re-exporting domain types as api types
- no transactions passed across modules
- no interfaces for structs with one implementation and no test boundary
- no product nouns inside the ledger, and no rail inside it either
- no business rules in SQL
- no cross-schema SQL joins or foreign keys
- no admin surface handed to another module
