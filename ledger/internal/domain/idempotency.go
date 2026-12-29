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

// ScopeFor is ScopeSystem for work the ledger starts itself.
func ScopeFor(system bool) KeyScope {
	if system {
		return ScopeSystem
	}
	return ScopeAPI
}

type IdempotencyKey struct {
	Scope        KeyScope
	Key          string
	RequestHash  string
	ResourceType ResourceType
	ResourceID   *uuid.UUID
	CreatedAt    time.Time
}
