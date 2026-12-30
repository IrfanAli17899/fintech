-- Ledger schema baseline (v0.1.0). The history that led here is in
-- docs/stories; from this baseline on, migrations are append-only.

CREATE SCHEMA IF NOT EXISTS ledger;

CREATE TYPE ledger.account_type AS ENUM ('asset', 'liability', 'revenue', 'expense');
CREATE TYPE ledger.transaction_status AS ENUM ('pending', 'posted', 'voided');
CREATE TYPE ledger.entry_direction AS ENUM ('debit', 'credit');
-- lineage is the ledger's; kind is the product's own word (free text)
-- settles and voids close a pending transaction: they move no money of
-- their own, they are the fact that it was decided
CREATE TYPE ledger.transaction_relation AS ENUM ('captures', 'reverses', 'settles', 'voids');
CREATE TYPE ledger.owner_type AS ENUM ('customer', 'merchant', 'system');
CREATE TYPE ledger.key_scope AS ENUM ('api', 'system');
CREATE TYPE ledger.resource_type AS ENUM ('transaction');
CREATE TYPE ledger.rail_command AS ENUM ('initiate', 'cancel', 'refund');

CREATE TABLE ledger.accounts (
  id          UUID PRIMARY KEY DEFAULT uuidv7(),
  owner_type  ledger.owner_type NOT NULL,
  owner_id    TEXT NOT NULL,        -- the product's id for the owner; opaque to the ledger
  currency    CHAR(3) NOT NULL,
  type        ledger.account_type NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (owner_type, owner_id, currency, type)
);

-- Insert-only. A pending transaction is never updated: a settles or voids
-- child closes it, and ledger.transactions_current derives the status.
CREATE TABLE ledger.transactions (
  id            UUID PRIMARY KEY DEFAULT uuidv7(),
  kind          TEXT NOT NULL,
  pending       BOOLEAN NOT NULL DEFAULT false, -- reserves until a settles or voids child closes it
  parent_id     UUID REFERENCES ledger.transactions(id),
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at    TIMESTAMPTZ,               -- pending only: when an internal hold lapses
  rail          TEXT NOT NULL DEFAULT 'internal' CHECK (rail <> ''), -- internal = never left the ledger
  reason        TEXT,                      -- voids only: expired, bounced: ..., cancelled at rail
  -- the module that runs this money's lifecycle; only it may capture, void,
  -- settle or reverse. NULL = any caller. Children carry their parent's
  managed_by    TEXT CHECK (managed_by <> ''),
  relation      ledger.transaction_relation,
  description   TEXT NOT NULL DEFAULT '',   -- the caller's words, for display
  metadata      JSONB NOT NULL DEFAULT '{}', -- the caller's string tags, for display
  effective_at  TIMESTAMPTZ NOT NULL DEFAULT now(), -- the business date; may be earlier than created_at
  -- insert order, for balance checkpoints. Not commit order: a row can
  -- commit after a higher seq, which is why checkpoints advance with a lag
  seq           BIGSERIAL,
  CONSTRAINT transactions_relation_check CHECK (relation IS NULL OR parent_id IS NOT NULL),
  CONSTRAINT transactions_child_has_relation CHECK (parent_id IS NULL OR relation IS NOT NULL),
  CONSTRAINT transactions_reason_on_voids CHECK (reason IS NULL OR relation = 'voids'),
  CONSTRAINT transactions_closing_is_final CHECK (
    relation IS NULL OR relation NOT IN ('settles', 'voids') OR (NOT pending AND expires_at IS NULL))
);
CREATE INDEX transactions_parent_relation_idx
  ON ledger.transactions(parent_id, relation) WHERE parent_id IS NOT NULL;
-- a pending transaction is closed once: settled or voided, never both
CREATE UNIQUE INDEX transactions_one_close_idx
  ON ledger.transactions(parent_id) WHERE relation IN ('settles', 'voids');
CREATE INDEX transactions_pending_expiry_idx ON ledger.transactions(expires_at) WHERE pending;
CREATE UNIQUE INDEX transactions_seq_idx ON ledger.transactions(seq);

-- what every read sees: money transactions with their derived status.
-- posted_at is when it became posted; status_reason is why it was voided
CREATE VIEW ledger.transactions_current AS
SELECT t.id, t.kind, t.relation, t.parent_id, t.rail, t.managed_by, t.expires_at, t.created_at,
  t.description, t.metadata, t.effective_at,
  (CASE
    WHEN NOT t.pending THEN 'posted'
    WHEN c.relation = 'settles' THEN 'posted'
    WHEN c.relation = 'voids' THEN 'voided'
    ELSE 'pending'
  END)::ledger.transaction_status AS status,
  CASE WHEN NOT t.pending THEN t.created_at WHEN c.relation = 'settles' THEN c.created_at END AS posted_at,
  c.reason AS status_reason
FROM ledger.transactions t
LEFT JOIN ledger.transactions c ON c.parent_id = t.id AND c.relation IN ('settles', 'voids')
WHERE t.relation IS DISTINCT FROM 'settles' AND t.relation IS DISTINCT FROM 'voids';

CREATE TABLE ledger.entries (
  id             UUID PRIMARY KEY DEFAULT uuidv7(),
  transaction_id UUID NOT NULL REFERENCES ledger.transactions(id),
  account_id     UUID NOT NULL REFERENCES ledger.accounts(id),
  amount         BIGINT NOT NULL CHECK (amount > 0),   -- minor units
  direction      ledger.entry_direction NOT NULL,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- stable cursor for newest-first statements. Sequence order is not commit
  -- order: an entry can commit after a higher seq, so a forward "since seq"
  -- feed would need a lag or a commit-ordered source
  seq            BIGSERIAL
);
CREATE INDEX entries_account_seq_idx ON ledger.entries(account_id, seq DESC); -- statements
CREATE INDEX entries_transaction_id_idx ON ledger.entries(transaction_id);
CREATE UNIQUE INDEX entries_seq_idx ON ledger.entries(seq);

-- Balance checkpoints: every account's sums as of a transaction seq (the
-- watermark). Drift is found by comparing the cache with checkpoint + the
-- delta of rows after the watermark, so a check costs the accounts and the
-- recent rows, not all of history. Work state: rebuilt from entries at will.
CREATE TABLE ledger.balance_checkpoints (
  account_id      UUID PRIMARY KEY REFERENCES ledger.accounts(id),
  debits          BIGINT NOT NULL,
  credits         BIGINT NOT NULL,
  pending_debits  BIGINT NOT NULL,
  pending_credits BIGINT NOT NULL
);
CREATE TABLE ledger.checkpoint_watermark (
  singleton   BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
  seq         BIGINT NOT NULL,
  advanced_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO ledger.checkpoint_watermark (seq) VALUES (0);

-- a transaction's status as it stood once every row up to at_seq existed;
-- null if it did not exist yet
CREATE FUNCTION ledger.status_at(seq bigint, pending boolean, close_seq bigint,
    close_rel ledger.transaction_relation, at_seq bigint)
RETURNS ledger.transaction_status LANGUAGE sql IMMUTABLE AS $$
  SELECT (CASE
    WHEN seq IS NULL OR seq > at_seq THEN NULL
    WHEN NOT pending THEN 'posted'
    WHEN close_seq <= at_seq AND close_rel = 'settles' THEN 'posted'
    WHEN close_seq <= at_seq THEN 'voided'
    ELSE 'pending'
  END)::ledger.transaction_status
$$;

-- what each account's sums gained between from_seq and to_seq. A row
-- changes an account's sums when its transaction appears, when that
-- transaction is closed, or (captures) when its hold is closed; only those
-- transactions are read. balance_delta(0, s) is the sums as of s.
-- Same rules as the balance cache: posted counts, pending reserves, and a
-- capture of a still-pending hold takes its amount back out of pending.
CREATE FUNCTION ledger.balance_delta(from_seq bigint, to_seq bigint)
RETURNS TABLE (account_id uuid, debits bigint, credits bigint, pending_debits bigint, pending_credits bigint)
LANGUAGE sql STABLE AS $$
  WITH closes AS (
    SELECT parent_id FROM ledger.transactions
    WHERE seq > from_seq AND seq <= to_seq AND relation IN ('settles', 'voids')
  ), touched AS (
    SELECT id FROM ledger.transactions
    WHERE seq > from_seq AND seq <= to_seq
      AND relation IS DISTINCT FROM 'settles' AND relation IS DISTINCT FROM 'voids'
    UNION SELECT parent_id FROM closes
    UNION SELECT c.id FROM closes k JOIN ledger.transactions c ON c.parent_id = k.parent_id AND c.relation = 'captures'
  ), sides AS (
    SELECT t.id,
      ledger.status_at(t.seq, t.pending, tc.seq, tc.relation, from_seq) AS s0,
      ledger.status_at(t.seq, t.pending, tc.seq, tc.relation, to_seq) AS s1,
      ledger.status_at(p.seq, p.pending, pc.seq, pc.relation, from_seq) AS p0,
      ledger.status_at(p.seq, p.pending, pc.seq, pc.relation, to_seq) AS p1
    FROM touched x
    JOIN ledger.transactions t ON t.id = x.id
    LEFT JOIN ledger.transactions tc ON tc.parent_id = t.id AND tc.relation IN ('settles', 'voids')
    LEFT JOIN ledger.transactions p ON p.id = t.parent_id
    LEFT JOIN ledger.transactions pc ON pc.parent_id = p.id AND pc.relation IN ('settles', 'voids')
  ), weights AS (
    SELECT id,
      COALESCE(s1 = 'posted', false)::int - COALESCE(s0 = 'posted', false)::int AS posted,
      (COALESCE(s1 = 'pending', false)::int - COALESCE(s1 = 'posted' AND p1 = 'pending', false)::int)
      - (COALESCE(s0 = 'pending', false)::int - COALESCE(s0 = 'posted' AND p0 = 'pending', false)::int) AS pending
    FROM sides
  )
  SELECT e.account_id,
    COALESCE(SUM(e.amount * w.posted)  FILTER (WHERE e.direction = 'debit'), 0)::bigint,
    COALESCE(SUM(e.amount * w.posted)  FILTER (WHERE e.direction = 'credit'), 0)::bigint,
    COALESCE(SUM(e.amount * w.pending) FILTER (WHERE e.direction = 'debit'), 0)::bigint,
    COALESCE(SUM(e.amount * w.pending) FILTER (WHERE e.direction = 'credit'), 0)::bigint
  FROM weights w
  JOIN ledger.entries e ON e.transaction_id = w.id
  WHERE w.posted <> 0 OR w.pending <> 0
  GROUP BY e.account_id
$$;

-- a rebuildable cache of per-account sums; verified against entries
CREATE TABLE ledger.balances (
  account_id      UUID PRIMARY KEY REFERENCES ledger.accounts(id),
  debits          BIGINT NOT NULL DEFAULT 0,
  credits         BIGINT NOT NULL DEFAULT 0,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  pending_debits  BIGINT NOT NULL DEFAULT 0,
  pending_credits BIGINT NOT NULL DEFAULT 0,
  -- sums of positive amounts: below zero means a release or reversal went wrong
  CONSTRAINT balances_non_negative CHECK (debits >= 0 AND credits >= 0 AND pending_debits >= 0 AND pending_credits >= 0)
);

-- scope 'api' is callers' keys, 'system' the ledger's own (settle:, expire:,
-- cancel:, ...): a caller can never claim a key the ledger will need
CREATE TABLE ledger.idempotency_keys (
  scope         ledger.key_scope NOT NULL,
  -- the module that used the key ('' for HTTP callers), so two callers'
  -- keys never collide and none can take another's
  caller        TEXT NOT NULL DEFAULT '',
  key           TEXT NOT NULL,
  request_hash  TEXT NOT NULL,
  resource_type ledger.resource_type NOT NULL,
  resource_id   UUID,                   -- null only inside the claiming transaction
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (scope, caller, key)
);
CREATE INDEX idempotency_keys_api_age_idx ON ledger.idempotency_keys(created_at) WHERE scope = 'api';

-- Rail commands, the ledger's outbox: what it has to tell a rail, written in the same
-- transaction as the money it is about, so a commit can never leave a rail
-- uninformed. The relay job sends each row through the Rail port with a
-- lease and backoff. Rows are work state, not ledger history.
CREATE TABLE ledger.rail_commands (
  id              UUID PRIMARY KEY DEFAULT uuidv7(),
  command         ledger.rail_command NOT NULL,
  rail            TEXT NOT NULL,
  transaction_id  UUID NOT NULL REFERENCES ledger.transactions(id), -- initiate: the transfer; cancel: the hold; refund: the refund child
  original_id     UUID REFERENCES ledger.transactions(id),           -- refund only: the transfer refunded
  amount          BIGINT NOT NULL CHECK (amount > 0),
  currency        CHAR(3),                                          -- initiate only
  kind            TEXT,                                             -- initiate only
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  sent_at         TIMESTAMPTZ,
  claimed_until   TIMESTAMPTZ,
  attempt_count   INT NOT NULL DEFAULT 0,
  next_attempt_at TIMESTAMPTZ,
  last_error      TEXT,
  UNIQUE (command, transaction_id),
  CONSTRAINT rail_commands_original_for_refunds CHECK ((command = 'refund') = (original_id IS NOT NULL)),
  CONSTRAINT rail_commands_initiate_complete CHECK ((command = 'initiate') = (currency IS NOT NULL AND kind IS NOT NULL))
);
CREATE INDEX rail_commands_due_idx ON ledger.rail_commands(next_attempt_at NULLS FIRST, created_at) WHERE sent_at IS NULL;

-- an internal hold whose expiry failed, so the expirer retries it later
-- instead of stopping on it. Work state, not history: cleared once it expires
CREATE TABLE ledger.hold_expiry_retries (
  transaction_id UUID PRIMARY KEY REFERENCES ledger.transactions(id),
  attempts       INT NOT NULL,
  last_error     TEXT NOT NULL,
  retry_at       TIMESTAMPTZ NOT NULL
);

-- raw sums per transaction; domain.Summarize derives Remaining and Settlement
CREATE VIEW ledger.transaction_summaries AS
SELECT
  t.id,
  COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'debit'), 0) AS total,
  COALESCE((
    SELECT SUM(ce.amount)
    FROM ledger.transactions_current c
    JOIN ledger.entries ce ON ce.transaction_id = c.id
    WHERE c.parent_id = t.id AND c.relation = 'captures' AND c.status = 'posted'
      AND ce.direction = 'debit'
  ), 0) AS captured,
  COALESCE((
    SELECT SUM(re.amount)
    FROM ledger.transactions_current r
    JOIN ledger.entries re ON re.transaction_id = r.id
    WHERE r.parent_id = t.id AND r.relation = 'reverses' AND r.status = 'posted'
      AND re.direction = 'credit'
  ), 0) AS reversed
FROM ledger.transactions t
JOIN ledger.entries e ON e.transaction_id = t.id
GROUP BY t.id;

-- History is append-only: entries and transactions are never updated,
-- deleted or truncated. UPDATE stays granted on transactions only because
-- SELECT ... FOR UPDATE needs it; the trigger refuses the update itself.
CREATE FUNCTION ledger.reject_mutation() RETURNS trigger AS $$
BEGIN
  RAISE EXCEPTION 'ledger tables are append-only: % on % not allowed', TG_OP, TG_TABLE_NAME
    USING ERRCODE = 'restrict_violation';
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER entries_immutable
  BEFORE UPDATE OR DELETE ON ledger.entries
  FOR EACH ROW EXECUTE FUNCTION ledger.reject_mutation();

CREATE TRIGGER transactions_immutable
  BEFORE UPDATE OR DELETE ON ledger.transactions
  FOR EACH ROW EXECUTE FUNCTION ledger.reject_mutation();

-- TRUNCATE skips row triggers, so it is refused separately
CREATE TRIGGER entries_no_truncate
  BEFORE TRUNCATE ON ledger.entries
  FOR EACH STATEMENT EXECUTE FUNCTION ledger.reject_mutation();

CREATE TRIGGER transactions_no_truncate
  BEFORE TRUNCATE ON ledger.transactions
  FOR EACH STATEMENT EXECUTE FUNCTION ledger.reject_mutation();

-- only a pending transaction can be closed
CREATE FUNCTION ledger.assert_closes_pending() RETURNS trigger AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM ledger.transactions WHERE id = NEW.parent_id AND pending) THEN
    RAISE EXCEPTION 'transaction % is not pending and cannot be closed', NEW.parent_id
      USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER transactions_close_pending_only
  BEFORE INSERT ON ledger.transactions
  FOR EACH ROW WHEN (NEW.relation IN ('settles', 'voids'))
  EXECUTE FUNCTION ledger.assert_closes_pending();

-- a child is managed by whoever manages its parent, so a capture, refund or
-- close can never slip a managed transaction out of its module's hands
CREATE FUNCTION ledger.assert_parent_manager() RETURNS trigger AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM ledger.transactions
                 WHERE id = NEW.parent_id AND managed_by IS NOT DISTINCT FROM NEW.managed_by) THEN
    RAISE EXCEPTION 'transaction % must be managed like its parent %', NEW.id, NEW.parent_id
      USING ERRCODE = 'restrict_violation';
  END IF;
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER transactions_child_managed_like_parent
  BEFORE INSERT ON ledger.transactions
  FOR EACH ROW WHEN (NEW.parent_id IS NOT NULL)
  EXECUTE FUNCTION ledger.assert_parent_manager();

-- Every transaction balances: at least two entries, debits equal to credits,
-- all in one currency. A settles or voids row moves no money: no entries.
-- The application validates this first; these triggers are the backstop
-- against a manual insert or a bug. They are deferred to COMMIT, when all of a
-- transaction's entries are written, and fire on both tables so a transaction
-- with no entries at all is refused too.
CREATE FUNCTION ledger.assert_balanced(txn uuid) RETURNS void AS $$
DECLARE
  n int;
  debits bigint;
  credits bigint;
  currencies int;
  closing boolean;
BEGIN
  SELECT relation IN ('settles', 'voids') INTO closing FROM ledger.transactions WHERE id = txn;
  SELECT count(*),
         COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'debit'), 0),
         COALESCE(SUM(e.amount) FILTER (WHERE e.direction = 'credit'), 0),
         count(DISTINCT a.currency)
    INTO n, debits, credits, currencies
    FROM ledger.entries e JOIN ledger.accounts a ON a.id = e.account_id
    WHERE e.transaction_id = txn;
  IF closing THEN
    IF n > 0 THEN
      RAISE EXCEPTION 'transaction % closes its parent and may not move money', txn
        USING ERRCODE = 'check_violation';
    END IF;
    RETURN;
  END IF;
  IF n < 2 OR debits <> credits THEN
    RAISE EXCEPTION 'transaction % does not balance: % entries, debits %, credits %', txn, n, debits, credits
      USING ERRCODE = 'check_violation';
  END IF;
  IF currencies > 1 THEN
    RAISE EXCEPTION 'transaction % mixes % currencies', txn, currencies
      USING ERRCODE = 'check_violation';
  END IF;
END;
$$ LANGUAGE plpgsql;

CREATE FUNCTION ledger.entries_balanced() RETURNS trigger AS $$
BEGIN
  PERFORM ledger.assert_balanced(NEW.transaction_id);
  RETURN NULL;
END;
$$ LANGUAGE plpgsql;

CREATE FUNCTION ledger.transactions_balanced() RETURNS trigger AS $$
BEGIN
  PERFORM ledger.assert_balanced(NEW.id);
  RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- per row, so a transaction is checked once per entry: quadratic, but bounded
-- by the application's 100-entry cap, and it keeps the trigger deferrable
CREATE CONSTRAINT TRIGGER entries_balanced
  AFTER INSERT ON ledger.entries DEFERRABLE INITIALLY DEFERRED
  FOR EACH ROW EXECUTE FUNCTION ledger.entries_balanced();

CREATE CONSTRAINT TRIGGER transactions_balanced
  AFTER INSERT ON ledger.transactions DEFERRABLE INITIALLY DEFERRED
  FOR EACH ROW EXECUTE FUNCTION ledger.transactions_balanced();

-- belt and braces under the triggers, for whichever role runs migrations
-- (and so owns the tables). A superuser ignores both, which is why the
-- server refuses to run as one in prod.
DO $$
BEGIN
  EXECUTE format('REVOKE UPDATE, DELETE, TRUNCATE ON ledger.entries FROM %I', current_user);
  EXECUTE format('REVOKE DELETE, TRUNCATE ON ledger.transactions FROM %I', current_user);
END $$;
