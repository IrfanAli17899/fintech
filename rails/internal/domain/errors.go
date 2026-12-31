package domain

import "errors"

var (
	ErrAttemptNotFound  = errors.New("rail attempt not found")
	ErrNotReversible    = errors.New("rail does not support reversal")
	ErrWrongState       = errors.New("rail attempt is not in the expected state")
	ErrCannotCancel     = errors.New("rail does not support cancellation")
	ErrCannotBounce     = errors.New("rail does not bounce transfers")
	ErrUnknownRail      = errors.New("unknown rail")
	ErrConflictingRetry = errors.New("a retry differs from the request already recorded")
)
