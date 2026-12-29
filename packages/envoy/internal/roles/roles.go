package roles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/roleholder"
)

type ClaimStore interface {
	RoleClaim(ctx context.Context, role string) (store.RoleClaim, error)
}

type SessionLookup interface {
	Holder(ctx context.Context, sessionID string) (session.SessionEntry, error)
	EntryState(entry session.SessionEntry) session.State
	LastSeen(sessionID string) int64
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
	LastSeen               int64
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

const PatternString = `^[a-z0-9][a-z0-9_-]*$`

var pattern = regexp.MustCompile(PatternString)

func Valid(role string) bool {
	return pattern.MatchString(role)
}

const ForwardFenceAge = 55 * time.Minute

func ResolutionTooOld(resolvedAt, now time.Time) bool {
	return !resolvedAt.IsZero() && now.Sub(resolvedAt) >= ForwardFenceAge
}

var ErrForwardStoredTooLate = errors.New("the forward was stored after its resolution's fence and acknowledgement window")

func ForwardStoredTooLate(resolvedAt, storedAt time.Time, ackWindow time.Duration) bool {
	return !resolvedAt.IsZero() && storedAt.Sub(resolvedAt) >= ForwardFenceAge+ackWindow
}

func ValidClaimKey(key string) bool {
	project, role := contracts.ParseRoleClaimKey(key)
	return Valid(role) && contracts.RoleClaimKey(project, role) == key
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
	entry, err := sessions.Holder(ctx, holder)
	if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
		return Resolution{Holder: holder}, &ReadError{Step: SessionRead, Holder: holder, Err: err}
	}
	state := session.Gone
	if err == nil {
		state = sessions.EntryState(entry)
	} else {
		entry = session.SessionEntry{}
	}
	lastSeen := entry.UpdatedAt
	if lastSeen == 0 {
		lastSeen = sessions.LastSeen(holder)
	}
	resolved := Resolution{
		State:                  Lapsed,
		Holder:                 holder,
		HolderState:            state,
		Entry:                  entry,
		LastSeen:               lastSeen,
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
