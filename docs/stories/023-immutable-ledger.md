# Story 23: Nothing is ever updated

**Goal:** every change of state is a new row. The ledger and the rails keep
history as facts that are never updated, and derive state from them.

A line-by-line review found two models in one table. Captures and refunds
were child rows linked by `parent_id`, but a void and a settlement updated
the transaction's `status`, `posted_at` and `status_reason` in place. A
voided hold recorded no time of its own, and the audit trail for a state
change was "the row looks different now". Rails had the same split: an
attempt's state was a column the worker updated. All of it was changed
before v0.1.0, while nothing depended on the schema.

**Acceptance**

- transactions are insert-only like entries: UPDATE, DELETE and TRUNCATE
  are refused by triggers and grants. UPDATE stays granted only because
  `SELECT ... FOR UPDATE` needs it
- a pending transaction is closed by a child row, `settles` or `voids`
  (carrying the reason), with no entries. At most one close per pending
  transaction (a unique index), only a pending one can be closed (a
  trigger), and a close moves no money
- `status`, `posted_at` and `status_reason` are gone from the table;
  `ledger.transactions_current` derives them, every read goes through it,
  and closing rows never show as children
- rails: what a rail was asked (`attempts`) and what it decided
  (`decisions`) are insert-only facts, and an attempt's state is derived
  from its decision. An attempt has at most one fate, by a unique index.
  Only `deliveries` (lease, backoff, ack) changes
- rails decide on their own: no `settle_after`, no `Rail.Settle`. A
  simulator on the admin listener plays the network's webhook (settle,
  bounce) and the bank's statement. A refusal is a bounced decision, not an
  error
- an outbox: the rail command is written in the same transaction as the
  money, and a relay job sends it with a lease and backoff. Every
  rail-backed write answers pending; the 202 with a rail error is gone
- three-way reconciliation: ledger against the rails' decisions, decisions
  against the bank's statement (`rails.statement_lines`, insert-only as
  received)
- drift is found from checkpoints: every account's sums as of an
  insert-order `seq` watermark, plus only the rows after it. The watermark
  lags the clock by 15 minutes so a late commit cannot land behind it, and
  a difference is rechecked against every entry before it is reported
- Postgres 18: every id defaults to `uuidv7()`, so rows are time-ordered;
  every vocabulary is an enum

**Decisions**

- closing rows, not an events table. Three options were weighed: linked
  rows (the TigerBeetle model, where a pending transfer is posted or voided
  by another transfer), a `transaction_events` table beside transactions
  with status as a cache of the latest event, or leaving it. An events table
  would be a second history to keep in step with the first. A closing row
  is itself a ledger fact with an id, a time and a sequence, linked by the
  same `parent_id` as captures and reversals, so one table and one lineage
  cover both audit and linking
- children carry no copy of the parent's description or metadata: each row
  has only what it adds
- a work table is allowed where the state is work, not history: the
  hold-expiry retry schedule and rails' deliveries change, and nothing reads
  them as a record of what happened
- who did it (an actor audit log) waits for authentication; there is no
  actor to record yet

**Still open at the time**

- the outbox and the outcome worker lived in the ledger, so rails were part
  of its contract. [Story 24](024-payments-split.md) moved them out
- the outcome indexes are not checked with EXPLAIN under load; that waits
  for the k6 run
