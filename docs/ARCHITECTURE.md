# Architecture

One Go module, one Postgres, one schema per bounded-context module.
Modules talk only through exported contract packages; implementation is
hidden under `internal/` and enforced by the compiler. The rules the compiler
cannot see are enforced by `internal/archtest`.

## Status

Architecture settled for v0.1.0 (not yet tagged). Everything below is true in
the code.

- planned features: the wallet module (first consumer of `api.Ledger`)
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

<module>/                        ledger/, rails/; later wallet/, identity/ ...
  api/                           inbound contract: what the module offers; consumers import
  ports/                         outbound contracts: what the module needs; implementers import
  codes/                         error codes a caller can receive; leaf, zero deps
  migrations/  migrate.go        schema <module>.*, embedded, own tracking table
  module.go                      New(deps) *Module; API(); RegisterRoutes; Start/Stop; Seed
  internal/
    domain/                      entities, invariants, derived views, error constructors
    application/                 one Service; one file per use case, prefixed by what it
                                 acts on (account_, transaction_, admin_), background
                                 jobs in job_, shared helpers in shared_
      port/                      UnitOfWork, the only abstracted dependency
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

A module has only the contract packages it needs. Rails offers nothing
inbound, so it has no `api/` or `codes/`; it implements the ledger's ports.

## Dependency rules

Enforced by `internal/archtest` on every `make test`. The checker finds
every module (a top-level folder with a `module.go`) and applies the same
rules to each, including that SQL and migrations name only the module's own
schema; it is itself tested against a good and a bad fixture repository.
Module dependencies are declared in its test (today only rails → ledger), so
a new edge is a visible decision.

```
application  → domain, application/port, persistence, <module>/ports, <module>/codes
               (persistence is the concrete repos: the deliberate "repos are
               concrete" decision, not a leak; use cases never see database/sql)
persistence  → domain
domain       → <module>/codes
adapter      → application, api, domain           (only package that sees both sides)
transport    → api, codes                         (never application or domain)
<module>/api → <module>/codes
codes, ports → nothing in the module
other module → <module>/api only (never LedgerAdmin)
implementer  → <module>/ports only
platform     → nothing outside platform
main         → module roots and platform
```

Nothing imports another module's `internal/`. No transaction crosses a module
boundary; consistency across modules is idempotency keys, outcome rows and
reconciliation.

## Modules

```
ledger   accounts, transactions, entries, balances, idempotency_keys, the outbox of
         rail commands, balance checkpoints; rails as an outbound port
rails    attempts, decisions, deliveries, bank statement lines; implements ledger/ports
         (internal, rtp, card, swift); a simulator plays the networks and the bank
wallet   planned: operations; depends on ledger/api.Ledger only, never on rails.
         Picks a rail by name on the ledger call (topup, transfer, pay, refund)
```

Planned modules (README roadmap): identity, limits, wallet, risk, disputes
(Build 2); settlement, lending, promotions (Build 3). Each gets the same shape
and depends on others only through their `api/`; nothing depends on a vertical.

## Contract surfaces

- `api.Ledger`: what products call. Accounts, balance, history, Post, Reverse,
  Capture, Void, GetTransaction. Other modules get it from `Module.API()`.
- `api.LedgerAdmin`: rebuild and verify balances, reconciliation. The module
  wires it to its own transport, served only on the private admin listener
  (`ADMIN_ADDR`, default `127.0.0.1:4001`); `Module` has no accessor for it,
  so no other module can receive it.
- `codes`: every error code a caller can receive. Renaming one is a breaking change.
- `ports.Rail` / `ports.RailRegistry`: what the ledger needs from rails. A
  rail is told three things, each keyed by the ledger's transaction id:
  `Initiate`, `Cancel`, `Reverse`. An error means "try again"; a refusal is
  not an error but a decision the rail records. The registry hands out
  decisions to apply under a lease (`ClaimDue`), takes the ledger's ack
  (`MarkApplied`) and failures (`RecordFailure`), pages attempts for
  reconciliation (`Attempts`), and compares the bank's statements with the
  decisions (`StatementBreaks`).
- `rails.Simulator`: what the admin listener drives in place of the outside
  world: a network settling or bouncing a transfer, and the bank's statement.

## Background jobs

Jobs are application use cases (`job_*.go`). `module.go` schedules them via
`platform/scheduler`; `main` only calls Start/Stop. Every job must be safe on N
replicas: a lease or `SKIP LOCKED` held for the duration of the work, never
just the select.

Each job takes its "now" from the database (see Decisions).

- `rail-outbox`: sends queued rail commands (initiate, cancel, refund) every
  5 seconds, with a lease and exponential backoff
- `outcomes`: applies rail decisions to the ledger, then acks them
- `expire-holds`: one transaction per internal hold
- `checkpoint`: folds transactions older than 15 minutes into the balance
  checkpoints every 5 minutes
- `reconcile`: three-way reconciliation every 15 minutes, logs findings

## Decisions

- one repository, modular monolith. Module contracts are importable, so other
  products can use the ledger as a library without a split. A module gets its
  own `go.mod` or repository when a second consumer needs a different release
  cadence, not before; the enforced boundaries make that step mechanical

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
- business rules live in Go, not SQL. SQL keeps integrity: append-only
  triggers, and the live-balance query the cache is verified against
- balances are a rebuildable cache, verified continuously
- outbound ports are exported because Go's `internal/` rule would otherwise
  block implementers
- rail-backed holds are resolved by their rail only: never by the expirer,
  never by an HTTP capture; an HTTP void asks the rail to cancel
- the ledger tells rails through an outbox: a post, void or refund writes
  its rail command to `ledger.rail_commands` in the same transaction as the money,
  and the `rail-outbox` job sends it after commit. A commit can never leave
  a rail uninformed, a rail can never act on money the ledger did not
  commit, and every rail-backed write answers pending
- rails decide on their own. What a rail was asked (`attempts`) and what it
  decided (`decisions`) are insert-only facts; an attempt's state is derived
  from its decision, and it has at most one fate (settle or cancel, a unique
  index). Only `deliveries` (has the ledger applied it, lease, backoff)
  changes, and only rails writes it; the ledger acks through ports. So the
  ledger's outbox carries commands out, and rails' deliveries carry
  decisions back. Never join `ledger.*` and `rails.*` in SQL
- reconciliation is three-way: ledger against the rails' decisions, and the
  decisions against the bank's statement (`rails.statement_lines`,
  insert-only as received). It reports, it never changes either side
- repos are concrete: tests run against real Postgres, so repo interfaces
  would have one implementation and no test boundary. The only application
  port is UnitOfWork, so use cases never see a database transaction
- one `Service` struct: it is a dependency bag; what a caller may reach is
  decided by the api interfaces, not by splitting the struct
- api is designed as if remote: every mutating transaction call takes a
  required idempotency key, errors cross as codes, DTOs are plain values.
  `CreateAccount` is the exception: it is idempotent on its natural key
  (owner, type, currency), and a repeat returns `ACCOUNT_EXISTS`
- migrations are append-only from the v0.1.0 baseline. Before it they were
  squashed into one `001_schema` per module; the history is in `docs/stories`
- tests run against their own database (`fintech_test`, `make test-db`) and
  packages run serially (`-p 1`) because they share it
- connection pool: a post holds one connection; the relay holds a second
  while it calls a rail. Every replica opens its own pool, so
  replicas × DB_MAX_OPEN < max_connections − headroom (migrations, psql, admin)
- one clock: every stored or compared time comes from Postgres. Jobs read
  `now()` once per run, default expiries are computed in SQL, and archtest forbids `time.Now` in any module. Two application hosts a
  few minutes apart would otherwise each see the other's leases as expired.
  Latency is measured with `platform/obs.StartTimer`, never stored
- a transaction balances twice over: the application validates it, and
  deferred constraint triggers refuse at COMMIT any transaction with fewer
  than two entries, unequal debits and credits, or more than one currency.
  At most 100 entries, one per account: partial captures and reversals scale
  each leg against what that account has left, by largest remainder, so a
  leg is never given more than it holds
- history is append-only in the database too: entries and transactions are
  never updated, deleted or truncated, and a closing row must close a
  pending transaction and move no money. The triggers do it, grants back
  them up (UPDATE stays granted only because `SELECT ... FOR UPDATE` needs
  it), and the server refuses to run as a Postgres superuser in prod, since
  a superuser can switch both off
- idempotency keys have a scope: callers' keys are `api`, the ledger's own
  (`settle:`, `expire:`, `cancel:`, `refund-*`) are `system`, so a caller
  cannot claim a key the ledger will need. Callers' keys expire after
  `IDEMPOTENCY_KEY_TTL` (default 30 days); system keys are kept
- a rail that cannot be reached never fails a write: the command waits in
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
- products that embed the ledger keep their own transaction: they write their
  change and an intent row together, then post to the ledger with the intent
  id as the idempotency key, retrying until it lands; reconciliation catches
  what never does. No `PostInTx`: a transaction cannot cross a module
  boundary, and could not cross the network when the ledger runs as a service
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
  outcome; ledger metrics (transactions, outcomes, rail latency, worker
  backlog and lag, findings); JSON logs carrying `trace_id` and `request_id`.
  Refusals with a code are tagged, not failed: only internal errors count as
  errors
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
- idempotency keys scoped per caller: needs authentication first; Build 2
- chargebacks (rail-initiated reversals): need the disputes lifecycle; Build 2
- incremental authorization (raise a hold before capture): additive, no consumer yet; Build 3
- merchant-chosen capture amount on card holds: card settles the full authorization today; Build 3
- a fresh schema per test (dukan's `testdb.Fresh`) or testcontainers: would remove `drain()` and `-p 1`; capstone
- reconciliation watermark for rail attempts (only those changed since the last clean run): balances already use checkpoints; attempts are still paged in full, fine at this size; capstone
- real statement formats (camt.053, MT940) and statement periods: the simulator copies decisions; with a real bank
- the outbox relay and the outcome worker publishing to Kafka instead of polling: the tables stay as the outbox either way; Build 4
- statements as an async read model (CQRS): only if read load demands it; capstone
- a real status for holds settled through captures: the settlement label covers it; capstone
- `platform/` as its own repository: dukan depends on it too; when a third consumer appears
- `internal/archtest` as its own library: dukan carries a drifted copy; extract once both repos share one module layout, after evaluating `go-arch-lint` and `arch-go` (neither checks SQL schema ownership, which this one does)
- a clearer error than `INVALID_JSON` for a fractional amount: cosmetic
- period close (nothing may land before a closed month): needs an accounting calendar; with reporting
- get-or-create for accounts (callers handle `ACCOUNT_EXISTS` today): convenience; with the wallet
- alerting rules on the dashboard's signals (divergences, worker lag): with a real deployment

## Not this

- no re-exporting domain types as api types
- no transactions passed across modules
- no interfaces for structs with one implementation and no test boundary
- no product nouns inside the ledger
- no business rules in SQL
- no cross-schema SQL joins or foreign keys
- no admin surface handed to another module
