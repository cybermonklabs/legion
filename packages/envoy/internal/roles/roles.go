package roles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

type ClaimStore interface {
	RoleClaim(ctx context.Context, role string) (store.RoleClaim, error)
}

type SessionLookup interface {
	Holder(ctx context.Context, sessionID string) (session.SessionEntry, error)
	EntryState(entry session.SessionEntry) session.State
	LastSeenEntry(ctx context.Context, sessionID string) session.SessionEntry
}

// ProcessLookup is a SessionLookup that tells the processes of a session apart. ResolveHolder asks it about the
// one that took the role, since another process of the session can take messages in other modes.
type ProcessLookup interface {
	HolderProcess(ctx context.Context, sessionID, clientInstanceID string) (session.SessionEntry, error)
}

type Windows struct {
	Live    time.Duration
	Horizon time.Duration
	Now     func() time.Time
}

func (w Windows) EntryState(entry session.SessionEntry) session.State {
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	return session.StateOf(entry, now(), cmp.Or(w.Live, session.LiveWindow), cmp.Or(w.Horizon, session.GoneHorizon))
}

type State = listenerwire.RoleState

const (
	Live      State = "live"
	Unclaimed State = roleholder.Unclaimed
	Lapsed    State = roleholder.HolderLapsed
)

type Resolution struct {
	State                  State
	Holder                 string
	HolderState            session.State
	Entry                  session.SessionEntry
	EntryListed            bool
	LastSeen               int64
	LastSeenEntry          session.SessionEntry
	ClaimRevision          uint64
	HolderClientInstanceID string
	HolderHandedBack       bool
	HolderEpoch            uint64
	HolderClaimedAt        int64
}

type Step uint8

const (
	ClaimRead Step = iota
	SessionRead
)

type ReadError struct {
	Step   Step
	Holder string
	Err    error
}

func (e *ReadError) Error() string {
	if e.Step == SessionRead {
		return "read role holder session: " + e.Err.Error()
	}
	return e.Err.Error()
}

func (e *ReadError) Unwrap() error { return e.Err }

const PatternString = contracts.RoleNamePattern

func Valid(role string) bool { return contracts.ValidRoleName(role) }

// NameMaxBytes is the most bytes that the name of a new claim's role holds, its project not counted.
// A role's mailbox subject can hold a longer name (native.RoleMaxBytes), but a claim's key past 3,736
// bytes cannot be read under every reply prefix: that is the longest key whose direct get fits the
// server's control line under the inbox of a Dispatch with the longest machine id. This bound is far
// below that. Valid does not hold a name to it, since Valid also reads names that are already stored.
const NameMaxBytes = 255

// ClaimRefusal says why no new claim can take role, a name without its project. It is empty where one can.
func ClaimRefusal(role string) string {
	switch {
	case !Valid(role):
		return "role must match " + PatternString + ", after its project and a dot when it names one"
	case len(role) > NameMaxBytes:
		return fmt.Sprintf("role must be at most %d bytes, after its project and a dot when it names one", NameMaxBytes)
	}
	return ""
}

// Keepable reports whether a session can still take a copy that is kept for the role of key, whose claim
// was read as claim. A claim that stands is enough, also under a name that no new claim can take, since
// its holder can come back.
func Keepable(key string, claim State) bool {
	_, role := contracts.ParseRoleClaimKey(key)
	return ValidClaimKey(key) && (claim != Unclaimed || ClaimRefusal(role) == "")
}

const ForwardFenceAge = 55 * time.Minute

func ResolutionTooOld(resolvedAt, now time.Time) bool {
	return !resolvedAt.IsZero() && now.Sub(resolvedAt) >= ForwardFenceAge
}

var ErrForwardStoredTooLate = errors.New("the forward was stored after its resolution's fence and acknowledgement window")

func ForwardStoredTooLate(resolvedAt, storedAt time.Time, ackWindow time.Duration) bool {
	return !resolvedAt.IsZero() && storedAt.Sub(resolvedAt) >= ForwardFenceAge+ackWindow
}

func ValidClaimKey(key string) bool { return contracts.ValidRoleClaimKey(key) }

func readHolder(ctx context.Context, sessions SessionLookup, claim store.RoleClaim) (session.SessionEntry, error) {
	if processes, ok := sessions.(ProcessLookup); ok {
		return processes.HolderProcess(ctx, claim.HolderSessionID, claim.ClientInstanceID)
	}
	return sessions.Holder(ctx, claim.HolderSessionID)
}

func ResolveHolder(ctx context.Context, claims ClaimStore, sessions SessionLookup, role string) (Resolution, error) {
	if err := ctx.Err(); err != nil {
		return Resolution{}, &ReadError{Step: ClaimRead, Err: fmt.Errorf("resolve role %s's holder: %w", role, err)}
	}
	claim, err := claims.RoleClaim(ctx, role)
	if err != nil {
		return Resolution{}, &ReadError{Step: ClaimRead, Err: err}
	}
	holder := claim.HolderSessionID
	if holder == "" {
		return Resolution{State: Unclaimed}, nil
	}
	entry, err := readHolder(ctx, sessions, claim)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return Resolution{Holder: holder}, &ReadError{Step: SessionRead, Holder: holder, Err: err}
	}
	state := session.Gone
	if err == nil {
		state = sessions.EntryState(entry)
	} else {
		entry = session.SessionEntry{}
	}
	lastSeen := entry
	if lastSeen.UpdatedAt == 0 {
		lastSeen = sessions.LastSeenEntry(ctx, holder)
	}
	resolved := Resolution{
		State:                  Lapsed,
		Holder:                 holder,
		HolderState:            state,
		Entry:                  entry,
		LastSeen:               lastSeen.UpdatedAt,
		LastSeenEntry:          lastSeen,
		ClaimRevision:          claim.Revision,
		HolderClientInstanceID: claim.ClientInstanceID,
		HolderHandedBack:       claim.HandedBack,
		HolderEpoch:            claim.HolderEpoch(),
		HolderClaimedAt:        claim.ClaimedAt,
	}
	if state == session.Live {
		resolved.State = Live
	}
	return resolved, nil
}
