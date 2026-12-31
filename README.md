# fintech

A double-entry ledger and a payments module in Go, built as a modular
monolith. The ledger is a book of record: money moves through balanced,
append-only transactions, and the ledger never talks to the outside world.
Payments does: it takes a request, places a hold in the ledger, tells a
payment rail (simulated card, SWIFT and instant bank transfers), and closes
the hold when the rail decides.

> **Not production software.** There is no authentication and the payment
> rails are simulators. It is a study in getting the
> money path right: idempotency, holds, refunds, crash recovery, and keeping
> a ledger, a workflow and an external rail from silently disagreeing.

## What it does

- **Double-entry, append-only.** Every transaction balances; neither entries
  nor transactions are ever updated or deleted (enforced by database
  triggers). A hold is settled or voided by a closing row, not an update.
- **Idempotent writes.** Every write takes an idempotency key, scoped to the
  caller; a retry returns the original result, a reused key with a different
  request is rejected.
- **Holds and refunds.** Reserve funds, capture all or part, void the rest,
  or let them expire. Refunds never go past what was paid, even when two
  race. Available balance accounts for outgoing holds and pending refunds.
- **Payments over rails.** One request shape for top-ups and payouts on any
  rail: instant and irreversible (Raast, SARIE), card (settles later, can be
  cancelled or refunded) and SWIFT (slow, can bounce). The payment answers
  `processing`; the rail decides later.
- **Managed money.** A hold payments places belongs to payments: the ledger
  refuses a capture, void, settle or refund of it from anyone else, so an
  HTTP caller cannot close money a rail is still moving.
- **Crash-safe at every step.** Payments records the request first, then
  calls the ledger with the payment id as the key, then queues the rail
  command. A crash anywhere is finished by a retry or a repair job, and the
  ledger key makes a replay land on the same hold.
- **Outbox both ways.** Rail commands wait in payments' outbox until a rail
  takes them; rails record their own decisions, and payments applies each
  one to the ledger, then acknowledges.
- **Reconciliation on both sides.** The ledger checks its own books (trial
  balance, and the balance cache against the entries through checkpoints).
  Payments checks itself against the ledger, the rails against itself, and
  the bank's statement against the rails, and reports payments nothing will
  ever chase.

## Architecture

```mermaid
flowchart LR
  main["cmd/server"] --> ledger
  main --> payments
  main --> rails

  payments -- "ledger/api" --> ledger
  rails -. "implements payments/ports" .-> payments

  ledger --> pgl[("ledger.*")]
  payments --> pgp[("payments.*")]
  rails --> pgr[("rails.*")]
```

- Calls go one way: payments calls the ledger, rails implement the port
  payments owns. The ledger depends on no module.
- Each module owns a Postgres schema; no SQL ever joins across them, and no
  database transaction crosses a module. Consistency across modules is
  idempotency keys, an outbox, and reconciliation.
- One repository, modular monolith. Other modules, and other repositories,
  use a module only through its `api` (or implement its `ports`). Everything
  else is under each module's `internal/`, which the compiler keeps private.
  A module moves to its own repository when a second consumer needs a
  different release cadence, not before.
- The dependency rules are tested: `internal/archtest` fails the build when a
  layer reaches somewhere it should not.

Read [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for how it works and the
decisions behind it. [docs/stories](docs/stories/README.md) is the build
journal: why it ended up this way, one story at a time, with five picked as
the place to start. The best single read is the "Found on first run" section
of [story 21c](docs/stories/021c-reconciliation.md): the reconciler's first run
found a real bug in a migration written two stories earlier.

## Run it

Requires Go 1.26 and Docker. Postgres is 18 (for `uuidv7()`); its data lives
in the `pgdata18` volume.

```bash
make up      # Postgres in Docker
make run     # migrates, seeds system accounts, serves on :4000 (admin on :4001)
```

Schemas are still a single squashed migration per module until v0.1.0. If
your local database predates a schema change, `make db-reset` starts it over.

Every setting has a dev default. To change one, copy `.env.example` to `.env`;
the server loads it at start-up, and a variable set in the real environment
wins. A misconfigured start fails with every problem listed.

```bash
# open two accounts: the card network's clearing account, and Ali's wallet
curl -s localhost:4000/accounts -d '{"owner_type":"system","owner_id":"card-clearing","currency":"PKR","type":"asset"}'
curl -s localhost:4000/accounts -d '{"owner_type":"customer","owner_id":"ali","currency":"PKR","type":"liability"}'

# top up Ali by card: 201, status processing; the ledger holds the money,
# and within ~5s the outbox tells the card network
curl -s localhost:4000/payments -d '{
  "idempotency_key": "topup-1", "rail": "card", "kind": "topup", "amount": 5000,
  "debit_account_id": "<clearing id>", "credit_account_id": "<ali id>"}'

# play the card network: it settles the payment (admin listener, ADMIN_ADDR).
# 404 means the network has not been told yet: wait a few seconds
curl -s -X POST localhost:4001/admin/rails/payments/<payment id>/settle

# within ~10s payments applies the decision: settled, and Ali has 5000
curl -s localhost:4000/payments/<payment id>
curl -s localhost:4000/accounts/<ali id>/balance

# refund part of it: a payment of its own; the card network decides as soon
# as it is told, and within ~15s the refund is settled and Ali has 3000
curl -s localhost:4000/payments/<payment id>/refunds -d '{"idempotency_key":"refund-1","amount":2000}'

# play the bank: a statement of what settled, then reconcile both sides
curl -s -X POST localhost:4001/admin/rails/card/statements
curl -s localhost:4001/admin/payments/reconciliation
curl -s localhost:4001/admin/reconciliation
```

| Endpoint | |
|---|---|
| `POST /payments`, `GET /payments/{id}` | create a payment on a rail, read it |
| `POST /payments/{id}/refunds` · `/cancel` | refund part or all of it, ask the rail to withdraw it |
| `POST /accounts`, `GET /accounts?owner_type=&owner_id=`, `GET /accounts/{id}` | accounts |
| `GET /accounts/{id}/balance`, `GET /accounts/{id}/transactions` | balance, statement |
| `POST /transactions`, `GET /transactions/{id}` | post straight to the ledger (no rail), read |
| `POST /transactions/{id}/reverse` · `/capture` · `/void` | refund, settle a hold, release a hold (not on payments' holds) |
| `GET /admin/balances/verify`, `POST /admin/balances/rebuild` | balance cache (admin listener) |
| `GET /admin/reconciliation` | the ledger's own books (admin listener) |
| `GET /admin/payments/reconciliation` | payments vs ledger vs rails vs bank (admin listener) |
| `POST /admin/rails/payments/{id}/settle` · `/bounce` | simulator: the network decides (admin listener) |
| `POST /admin/rails/{rail}/statements` · `/statements/lines` | simulator: the bank's statement, or one line of it (admin listener) |

Amounts are integers in minor units. Errors come back as
`{"code": "...", "message": "..."}`. Every code a module can return is in
its `codes` package: [ledger/codes](ledger/codes/codes.go),
[payments/codes](payments/codes/codes.go). The transport adds three of its
own: `INVALID_JSON`, `UNKNOWN_FIELD`, `INVALID_ID`.

## Observe it

`make up` also starts Grafana's all-in-one observability image (an
OpenTelemetry collector, Prometheus, Tempo and Loki). Point the server at it:

```bash
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318 make run
```

Then open [localhost:3000](http://localhost:3000) and the **Fintech ledger**
dashboard: requests and p99 latency per route, transactions per second by
managing module and status, rail-call latency, the outcome worker's backlog
and lag, reconciliation findings from both modules, and the connection pool. Every log line carries the
`trace_id` of its request, so Grafana jumps from a log line to its trace and
back. Telemetry is off when the endpoint is unset.

## Test

```bash
make test
```

Tests run against a real Postgres in their own database (`fintech_test`,
created on first run), with the race detector on.

## Layout

```
cmd/server/            binaries: the composition root
ledger/                the ledger module: api, codes, migrations, internal/
payments/              the payments module: api, codes, ports, migrations, internal/
rails/                 rail simulators implementing payments' ports
platform/              shared infrastructure: database, errors, http helpers, scheduler
internal/archtest/     dependency-rule tests, private to this repository
docs/                  architecture and the build journal
```

Every other top-level folder is a business module with the same shape.

## Roadmap

v0.1.0 is the ledger, payments and the rails. The verticals arrive as
modules in this repository, each depending on the others only through their
`api/`:

- **Build 2, wallet and compliance:** `identity` (users, KYC states, tiers),
  `limits` (per-tier caps checked before posting), `wallet` (top-up, P2P by
  phone, pay merchant), `risk` (rule engine: allow, review, block),
  `disputes` (chargebacks as rail-initiated reversals), authentication
- **Build 3, marketplace and lending:** `settlement` (multi-leg orders,
  merchant payouts, clawback after chargebacks), `lending` (BNPL: credit
  lines, installment schedules, collection), `promotions` (vouchers, cashback)
- **Capstone:** domain events, real settlement file formats, reporting,
  load numbers
- **Build 4, distributed:** the same `api` interfaces served over gRPC from
  separate binaries, events through Kafka, sagas with reversal as compensation
