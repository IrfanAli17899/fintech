# Story 22a: Operability

**Goal:** the ledger can be run, configured and watched like a real service,
and a load test can explain its own numbers.

**Acceptance**

- `internal/app` composes modules without naming them: migrates in order,
  seeds those that seed, serves module routes, stops in reverse. `/healthz`
  (liveness, never checks dependencies) and `/readyz` (readiness, pings the
  database) are served outside the access log and untraced
- middleware: a request id on every request (a caller's safe
  `X-Request-Id` is kept), panic recovery that returns a 500 with the usual
  body and never the panic value, a 15s request deadline
- settings are read once at start-up, every problem reported in one failed
  start. `platform/config` is the reusable reader and `FromEnv`;
  `internal/config` lists this deployment's settings. `.env`, or the file
  named by `ENV_FILE` (which must then exist), fills variables the
  environment lacks; a real environment variable wins and start-up logs each
  `.env` key it ignored
- logs are `slog`: key=value text in dev, JSON in prod, at `LOG_LEVEL`. Every
  line logged during a request carries `request_id`, and `trace_id` /
  `span_id` when traced. One access line per module request (route pattern,
  status, bytes, duration; 5xx at ERROR). Divergences are WARN with rail,
  ref and transaction id
- OpenTelemetry over OTLP/HTTP to `OTEL_EXPORTER_OTLP_ENDPOINT`, no-op when
  empty; traces sampled at `TRACE_SAMPLE_PERCENT` (parent-based)
- spans: every module request (named by route), `ledger.Post/Reverse/
  Capture/Void`, every SQL query, `rail.initiate/settle/reverse/cancel`,
  `outcomes.batch`, `outcome.apply`, `holds.expire`, `reconcile`
- metrics: HTTP rate and latency per route; pool use and waits; ledger
  transactions, outcomes by result, rail latency, worker backlog and oldest
  age, reconciliation findings by kind, holds expired
- `make up` starts `grafana/otel-lgtm` (collector, Prometheus, Tempo, Loki,
  Grafana) with the provisioned **Fintech ledger** dashboard
- one clock: no module reads the wall clock (archtest), every stored or
  compared time is Postgres's

**Design**

- refusals such as `INSUFFICIENT_FUNDS` are tagged on their span with the
  code but are not errors; only internal failures are. The 5xx panel and the
  trace error rate then mean something broke
- `ledger.transactions` counts rows written, after commit, so a rolled-back
  transaction never inflates it
- the worker's backlog gauge reads through a read-only
  `RailRegistry.Backlog`, ages computed by the database clock
- tracers are resolved when used, not at import: one taken at program start
  stays bound to whatever provider was global then

**Found along the way**

- Docker's VM clock drifted five minutes after the laptop slept, and three
  timing tests failed. Cause: leases, backoff and grace windows mixed the
  application's clock with Postgres's. Two replicas a few minutes apart would
  each have taken the other's leases. Fixed by the one-clock rule above
- expiry tests voided one batch of 100 and missed their own hold once the
  shared test database held more than a batch of expired holds; they now
  drain. Reproduced with 150 planted holds
- the outcome worker counted a settle that found its transaction no longer
  pending as both settled and diverged; one result per outcome now
- the dashboard's 5xx panel showed "No data" when there were no errors, the
  moment it should show 0%: `or vector(0)`

**Verified**

- every Prometheus query in the dashboard was evaluated against live data
  from the running server; the Loki and Tempo queries were validated
