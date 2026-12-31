# Story 24: Payments owns the rails

**Goal:** the ledger is a book of record and never talks to the outside
world. A `payments` module takes a request, holds the money in the ledger,
tells the rail, and closes the hold when the rail decides.

Until now a product posted to the ledger with `rail: "card"`, and the ledger
queued the rail command, ran the relay and applied the rail's decisions. The
wallet is the next module, and it would be written against whatever contract
exists. Rails in the ledger's contract then would mean touching every product
to take them out later.

**Acceptance**

- the ledger has no rail: no `rail` column or field, no rail jobs, no
  `ledger/ports`, no rail codes. It depends on no module
- archtest: `payments → ledger` (calls `ledger/api`), `rails → payments`
  (implements `payments/ports`, keyed by the payment's id). Rails never sees
  a ledger id
- managed transactions: `api.AsModule(ctx, name)` marks a call; a `Managed`
  post is stamped `managed_by`, every child inherits it (a trigger refuses a
  mismatch), and any other caller's capture, void, settle or reversal is
  `TRANSACTION_MANAGED`. `expire-holds` leaves managed holds alone
- ledger keys are scoped per calling module, so an HTTP caller sending
  `payments:<id>` gets its own key and cannot take payments' hold
- new ledger calls: `Settle` (posts a pending transaction in place),
  `Reverse` with `Pending` (a refund payments settles later; managed only,
  else `PENDING_REVERSE_UNMANAGED`), `Transactions` (pages a module's
  managed transactions for its reconciliation)
- payments: `intents`, `intent_holds`, `intent_results` insert-only, status
  derived by a view; `rail_commands` is the outbox. One `Create` for
  top-ups and payouts (rail, kind, amount, debit and credit account);
  `Refund` is an intent of its own; `Cancel` asks the rail
- every crash point of a top-up is a test: before or after the ledger hold,
  rail called but not marked sent, ledger settled with no result, result
  with no ack, the caller retrying. Two workers apply each outcome once
- jobs: `rail-outbox`, `outcomes`, `repair-intents` (an intent left
  `requested` is placed again under the same ledger key), `expire-payments`
  (asks a cancellable rail to cancel; never voids by itself),
  `reconcile-payments`
- reconciliation split: the ledger checks its own books; payments checks
  itself against the ledger, the rails against itself, the bank against the
  rails, and reports payments nothing will chase
- HTTP: `POST /payments` (201, 200 on replay), `GET /payments/{id}`,
  `POST /payments/{id}/refunds`, `POST /payments/{id}/cancel` (202: the rail
  decides), admin `GET /admin/payments/reconciliation`

**Decisions**

- the decision cursor stays with rails (`deliveries`), not in payments. A
  cursor over decisions would need a sequence, and a Postgres sequence is
  insert order, not commit order: a decision committing late behind the
  cursor would be skipped forever. Deliveries are the webhook model: rails
  retries until payments acks, and payments' apply is idempotent
- guards (limits, risk, KYC) are asked by each product, not by payments. A
  chargeback or a merchant payout must not be refused by a customer's
  spending limit, and payments would have to know users and tiers
- a rail settle is `ledger.Settle` in place, not a final capture: a refund
  must reverse the posted transaction, and in place that is the hold itself
- one `POST /payments` with `kind`, not `/payments/topups` and
  `/payments/payouts`: it mirrors the api and payments does not hard-code a
  chart of accounts
- a replay returns the payment as it stands now, not a frozen first answer
- `managed_by`, not `owner`: the ledger already uses owner for whose money
  an account holds
- trust limit: in one binary any module can claim any name. It stops HTTP
  callers and mistakes, not a hostile module; across a network the name
  comes from the peer's verified identity

**Found on the way**

- reconciliation tests caught their own reconciler: a refund's rail decision
  was first checked against the original payment's status. A refund settled
  at the rail but failed here passed clean until a test made exactly that
  case
- the Grafana dashboard still queried six metric names the rail code had
  taken with it into payments

**Still open**

- a rail decision applied to a payment that already has a different result
  moves the ledger but keeps the first result; reconciliation reports it
- reconciliation reads all of history every run
