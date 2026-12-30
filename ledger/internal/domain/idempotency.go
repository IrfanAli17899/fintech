package domain

import (
	"time"

	"github.com/google/uuid"
)

type ResourceType string

const (
	ResourceTransaction ResourceType = "transaction"
)

// KeyScope separates callers' idempotency keys from the ledger's own.
type KeyScope string

const (
	ScopeAPI    KeyScope = "api"
	ScopeSystem KeyScope = "system"
)

// KeySpace is where an idempotency key lives: the ledger's own work, or one
// caller's. The same key from two callers is two keys, so no caller can take
// a key another will use.
type KeySpace struct {
	Scope  KeyScope
	Caller string // the calling module; "" for HTTP callers and the ledger itself
}

// SpaceFor is the ledger's own space for work it starts itself, else the
// caller's.
func SpaceFor(system bool, caller string) KeySpace {
	if system {
		return KeySpace{Scope: ScopeSystem}
	}
	return KeySpace{Scope: ScopeAPI, Caller: caller}
}

type IdempotencyKey struct {
	Scope        KeyScope
	Key          string
	RequestHash  string
	ResourceType ResourceType
	ResourceID   *uuid.UUID
	CreatedAt    time.Time
}
