// Package roleresolution publishes the listener's resolution of a role's holder (internal/roles),
// the session and claim records it reads (internal/session, internal/store) and the windows a
// deployment sets for it (internal/envconf), for code outside Envoy's tree that resolves a holder
// as the listener does, such as Dispatch's outbox and its tests. It holds only aliases of those
// packages' types, their constants and errors, and forwarders of their functions, so
// internal/roles stays the one place a resolution is described and changed. Each type is an alias,
// so a value keeps its type and a caller's type that implements ClaimStore or the session lookup
// still does.
package roleresolution

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
)

// Windows is internal/roles.Windows: the live window and gone horizon a holder's last
// registration is judged by, each the listener's default when zero.
type Windows = roles.Windows

// Buckets is internal/roles.Buckets: the role claims and the session records, read from their
// buckets on a KeyReads.
type Buckets = roles.Buckets

// KeyReads is internal/roles.KeyReads: the connection a Buckets reads its buckets on.
type KeyReads = roles.KeyReads

// ClaimStore is internal/roles.ClaimStore: where a resolution reads a role's claim.
type ClaimStore = roles.ClaimStore

// SessionLookup is internal/roles.SessionLookup: where a resolution reads the holder's session.
type SessionLookup = roles.SessionLookup

// Resolution is internal/roles.Resolution: a role's holder and the state it was judged in.
type Resolution = roles.Resolution

// State is internal/roles.State: the state a resolution judged a role's holder in.
type State = roles.State

// RoleClaim is internal/store.RoleClaim: a role's claim as its bucket holds it.
type RoleClaim = store.RoleClaim

// SessionEntry is internal/session.SessionEntry: a session's record as its bucket holds it.
type SessionEntry = session.SessionEntry

// The states of a role's resolution.
const (
	Live      = roles.Live
	Unclaimed = roles.Unclaimed
	Lapsed    = roles.Lapsed
)

// The states a session's last registration puts it in (Windows.EntryState).
const (
	SessionLive         = session.Live
	SessionUnresponsive = session.Unresponsive
	SessionGone         = session.Gone
)

// GoneHorizon is how long after its last registration a session is gone, unless a deployment sets
// another.
const GoneHorizon = session.GoneHorizon

// ForwardFenceAge is how old a resolution may be before a forward made on it is fenced.
const ForwardFenceAge = roles.ForwardFenceAge

// RoleDeliverySetting says how Dispatch sends to a role. DeliveryListener and RoleDeliveryService are its values:
// through the Envoy listener, or through the role service.
const (
	DeliveryListener    = envconf.DeliveryListener
	RoleDeliverySetting = envconf.RoleDeliverySetting
	RoleDeliveryService = envconf.RoleDeliveryService
)

var ErrForwardStoredTooLate = roles.ErrForwardStoredTooLate

func NewBuckets(reads KeyReads, windows Windows) *Buckets {
	return roles.NewBuckets(reads, windows)
}

// WatchControllerClaims is internal/roles.WatchControllerClaims: wake gets each project whose
// controller role names a holder.
func WatchControllerClaims(ctx context.Context, client *bus.Client, wake func(project string)) error {
	return roles.WatchControllerClaims(ctx, client, wake)
}

func ResolveHolder(ctx context.Context, claims ClaimStore, sessions SessionLookup, role string) (Resolution, error) {
	return roles.ResolveHolder(ctx, claims, sessions, role)
}

func Valid(role string) bool {
	return roles.Valid(role)
}

// Keepable says whether the listener keeps a message to the role key for its next holder, by the state of the role's claim.
func Keepable(key string, claim State) bool {
	return roles.Keepable(key, claim)
}

func ResolutionTooOld(resolvedAt, now time.Time) bool {
	return roles.ResolutionTooOld(resolvedAt, now)
}

func ForwardStoredTooLate(resolvedAt, storedAt time.Time, ackWindow time.Duration) bool {
	return roles.ForwardStoredTooLate(resolvedAt, storedAt, ackWindow)
}

// SessionWindows reads the live window and gone horizon a deployment sets, which a Windows judges
// a holder by.
func SessionWindows(logger *slog.Logger, environment func(string) (string, bool)) (live, horizon time.Duration, err error) {
	return envconf.SessionWindows(logger, environment)
}

// RoleDelivery reads how Dispatch sends to a role: through the listener or through the role service.
func RoleDelivery(environment func(string) (string, bool)) (string, error) {
	return envconf.RoleDelivery(environment)
}

func Delivery(environment func(string) (string, bool), setting, native string) (string, error) {
	return envconf.Delivery(environment, setting, native)
}
