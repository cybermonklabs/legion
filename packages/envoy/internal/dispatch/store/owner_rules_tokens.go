package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

const (
	OwnerManagesPersonalTokens   = ownerrule.ManagesPersonalTokens
	OwnerRevokesAnyPersonalToken = ownerrule.RevokesAnyPersonalToken
)
