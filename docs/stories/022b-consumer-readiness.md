# Story 22b: Consumer readiness

**Goal:** the products that will import the ledger (dukan, zmc) find what
they need in the contract, without reaching around it.

Collected from the reviews in those repos' own sessions, then checked against
this code.

**Acceptance**

- the module roots moved out of `internal/` so other repositories can import
  `ledger/api`, `codes` and `ports`; each module's `internal/` stays private
- a capture can be final: it posts the amount and releases the rest of the
  hold in one transaction (authorize the estimate, capture the actual)
- the database refuses a transaction with fewer than two entries or unequal
  debits and credits, at COMMIT, behind the application's own check
- `description` (up to 500 characters) and `metadata` (up to 20 string
  tags) are kept for display, returned on reads and statement lines, and
  immutable
- `effective_at`: the caller's business date, never in the future, at most
  `LEDGER_MAX_BACKDATE` back (default 30 days), immutable
- history filters by kind and by effective date (`from <= t < to`), still
  paged by entry sequence; an empty range is `INVALID_DATE_RANGE`
- every caller choice is in the idempotency hash: kind, status, rail,
  description, metadata, effective date and the entries. It used to cover
  kind and entries only, so a key reused with a different rail was replayed
- `errdefs.RateLimitedf` maps to 429 with `Retry-After`, rounded up

**Decisions**

- posting inside a caller's database transaction (zmc's `PostInTx`) is
  refused. Embedding products write their change and an intent row together,
  then post with the intent id as the idempotency key and retry until it
  lands. It keeps the "no transaction across modules" rule and still works
  when the ledger runs behind gRPC
- `effective_at`, not a free `value_date` field: the date has accounting
  meaning, so it is validated and bounded. Period close is parked

**Still open in the consuming repos**

- dukan pins fintech from October and imports `fintech/pkg/...`: on moving
  to v0.1.0 it rewrites those imports to `fintech/platform/...`, plus one path
  in its archtest
- dukan's domain declares store interfaces with one implementation and no
  test boundary, against the shared "not this" rule
