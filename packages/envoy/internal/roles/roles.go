// Package roles resolves a role's holder: the session its claim names, read as the listener's
// role routes, its role lane and Dispatch's outbox all read it, so the three cannot drift.
//
// No resolution here takes anything from a holder. It reads the role's claim and the holder's
// session record and says what it found; it never deletes a claim, and it never writes to the
// role bucket at all. A holder that stopped answering keeps its role until the role-claim reaper
// finds it gone (session.Gone), which is the one place a claim is taken away (dispatch://INFRA-392,
// R4): a lookup, a publish and a role-lane delivery attempt leave the claim and its claimed_at
// exactly as they were, so a stalled session that comes back still holds the role it had.
//
// Every resolution reads the role's claim record from its ClaimStore, the role bucket itself, and
// never from a watched copy of that bucket: a copy can lack a claim the bucket holds, or keep one
// the bucket dropped, and the answer each caller acts on is the record's.
//
// A holder is judged by the state its own last registration puts it in (session.StateOf, on the
// windows the lookup runs with), never by how long a bucket keeps its record and never by a
// staleness compiled into this package.
package roles

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// ClaimStore is where a role's claim is read: the store that holds the claim, or an adapter that
// reads it another way, bounded or from the stream's leader. Reading is all a resolution asks of it.
type ClaimStore interface {
	// RoleClaim returns role's claim, read within ctx, or a zero claim without an error when the
	// role is unclaimed.
	RoleClaim(ctx context.Context, role string) (store.RoleClaim, error)
}

// SessionLookup reads a role holder's session record and judges it. How fresh the record it reads
// is, a cached copy, a direct read of the bucket or the bucket stream's leader's answer, is the
// lookup's choice, which is how one resolution (ResolveHolder) serves callers that need different
// answers; the judgement is always its own windows'.
type SessionLookup interface {
	// Holder returns sessionID's record, read within ctx, whatever state that record is in:
	// judging it is EntryState's. nats.ErrKeyNotFound says no record stands here at all; any
	// other error is a read that did not answer, on which nothing is decided about the holder.
	Holder(ctx context.Context, sessionID string) (session.SessionEntry, error)
	// EntryState is the state entry's last registration puts its session in (session.StateOf on
	// the windows this lookup runs with): session.SessionRegistry.EntryState in the listener,
	// Windows.EntryState in Buckets.
	EntryState(entry session.SessionEntry) session.State
	// LastSeen is the last registration this lookup can still name for a session whose record has
	// gone, read within ctx, and 0 when nothing here can date it.
	LastSeen(ctx context.Context, sessionID string) int64
}

// Windows are the session windows a holder's record is judged by and the clock it is judged at:
// what session.StateOf takes. A zero field is the package's own (session.LiveWindow,
// session.GoneHorizon, time.Now), so a lookup given no windows judges as a listener started with
// neither ENVOY_SESSION_LIVE_WINDOW nor ENVOY_SESSION_GONE_HORIZON does.
type Windows struct {
	Live    time.Duration
	Horizon time.Duration
	Now     func() time.Time
}

// EntryState is entry's state on these windows, which is what a SessionLookup that carries
// Windows judges a holder by (Buckets).
func (w Windows) EntryState(entry session.SessionEntry) session.State {
	now := time.Now
	if w.Now != nil {
		now = w.Now
	}
	return session.StateOf(entry, now(), cmp.Or(w.Live, session.LiveWindow), cmp.Or(w.Horizon, session.GoneHorizon))
}

// State is what a role's claim came to when its holder was resolved. The strings are what the
// listener's answers carry: the 404's reason and the publish route's recorded outcome. The two
// no-holder reasons are the shared ones the Legion daemon reads (roleholder), not package-local
// spellings, so the listener's 404, its refusal exception, the daemon's notify.Publish and its
// exception consumer all read one list. It is the listener's wire type (listenerwire.RoleState).
type State = listenerwire.RoleState

const (
	// Live: the role is claimed and its holder's record reads live.
	Live State = "live"
	// Unclaimed: the role has no claim.
	Unclaimed State = roleholder.Unclaimed
	// Lapsed: the claim's holder is not answering - unresponsive, or gone - and the claim stands
	// untouched. Resolution.HolderState says which of the two it is.
	Lapsed State = roleholder.HolderLapsed
)

// Resolution is a resolved role holder. Nothing was taken from that holder to reach it.
type Resolution struct {
	// State is what the claim came to.
	State State
	// Holder is the session the claim named, on Live and Lapsed alike.
	Holder string
	// HolderState is the state the holder's own record puts it in (SessionLookup.EntryState):
	// session.Live on Live, and session.Unresponsive or session.Gone on Lapsed. A holder the
	// lookup holds no record of is session.Gone, since there is no registration to date it from.
	HolderState session.State
	// Entry is the holder's record when one was read, and the zero entry when none stands.
	Entry session.SessionEntry
	// LastSeen is when the holder last registered: its record's own time, or what the lookup
	// still remembers of a session whose record has gone (SessionLookup.LastSeen). It is 0 when
	// nothing can date the holder - no record and no memory of one - which is not the same as a
	// holder whose registration is past the gone horizon: a session bucket's maximum age can be
	// shorter than that horizon, so a caller that gives a dead holder's role up reads this before
	// it counts a holder dead.
	LastSeen int64
	// ClaimRevision is the claim store's revision of the claim record this resolution read, which
	// GET /v1/roles/<role> reports as claim_revision and a conditional claim names as its
	// precondition. A claim record stands behind every resolution that names a holder, since no
	// resolution here takes one away, so it is the revision that record was read at on Live and
	// Lapsed alike, and zero for Unclaimed.
	ClaimRevision uint64
	// HolderClientInstanceID is the client instance of the process the claim this resolution
	// read names as its holder (store.RoleClaim.ClientInstanceID), which GET /v1/roles/<role>
	// reports as client_instance_id beside the holder's session id: it is how a client sees
	// that a role is held under its own session id by another process. It is the claim's own
	// field on Live and Lapsed alike, since no resolution here releases a claim, and empty
	// where the claim names no process - a claim an earlier build wrote, or one whose claimant
	// stated none - and for Unclaimed, where there is no claim at all.
	HolderClientInstanceID string
	// HolderHandedBack is the hand-back mark the claim this resolution read carries
	// (store.RoleClaim.HandedBack), which GET /v1/roles/<role> reports as handed_back on both
	// its answers: the holder handed this role back through a release that could not free the
	// claim, so no registration renews it any more and the role claim reaper frees the role
	// one live window and up to one reap interval later. False where no such release reached
	// the claim, and for Unclaimed, where there is no claim at all.
	HolderHandedBack bool
	// HolderEpoch is the holder epoch of the claim this resolution read
	// (store.RoleClaim.HolderEpoch), which a forward to the holder this resolution names writes
	// as the envelope's holder_epoch: only a change of the role's holder raises it. It is the
	// claim's own on Live and Lapsed alike, and 0 where the claim carries none and for Unclaimed.
	HolderEpoch uint64
	// HolderClaimedAt is the moment, in milliseconds since 1970-01-01T00:00:00Z, of the grant that
	// wrote the claim this resolution read (store.RoleClaim.ClaimedAt), which GET /v1/roles/<role>
	// reports as claimed_at on both its answers: no renewal changes it, so a reader of two answers
	// tells a grant from a renewal. It is the claim's own on Live and Lapsed alike, 0 for a claim
	// whose record holds no grant time (a bare session id an earlier build stored), and 0 for
	// Unclaimed, where there is no claim at all.
	HolderClaimedAt int64
}

// Step names the read a resolution failed at.
type Step uint8

const (
	// ClaimRead: the role's claim could not be read, or the resolution's context ended before the
	// read began.
	ClaimRead Step = iota
	// SessionRead: the holder's session record could not be read (an error other than
	// nats.ErrKeyNotFound).
	SessionRead
)

// ReadError is a resolution that failed at Step, about Holder for SessionRead. Its message is
// what an HTTP route names in its answer, so it names the read rather than the resolution; Err is
// the read's own error, which the role lane logs under a line of its own per step. It unwraps to
// Err, so a caller still tells store.ErrMalformedRoleClaim and a refused or oversized read by the
// read's own error.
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

// PatternString is the shape of a role token: the pattern POST /v1/roles/set accepts, so it is
// every token a claim can name. A role message under a token it refuses can reach no holder and
// is kept for none (Valid).
const PatternString = `^[a-z0-9][a-z0-9_-]*$`

var pattern = regexp.MustCompile(PatternString)

// Valid reports whether role is a token a claim can name (PatternString). The listener's role
// routes and Dispatch's outbox both ask it, so the two cannot drift over which role a message
// may be kept for.
func Valid(role string) bool {
	return pattern.MatchString(role)
}

// ForwardFenceAge is how old the resolution that chose a role message's holder may be when the
// message's forward to that holder starts: a forward from the listener's role lane, its publish
// route or Dispatch's outbox whose resolution is this old or older resolves the holder again
// first. It is the listener's keep window (one hour, cmd/listener roleKeepWindow) less one
// interval of its kept lane's sweep (five minutes, roleWakeInterval): a takeover's copy of the
// previous holder's role messages reads them for as long as its record lives, and a forward
// fenced so is stored inside the hour the copy reads from the takeover on.
const ForwardFenceAge = 55 * time.Minute

// ResolutionTooOld reports whether a forward whose holder was resolved at resolvedAt must resolve
// the holder again before its publish starts at now: the resolution is ForwardFenceAge old or
// older. A zero resolvedAt - a forward that read the claim itself just before, such as the kept
// lane's walk - is never too old. The role lane, the publish route and Dispatch's outbox each ask
// it, so the fence is one rule.
func ResolutionTooOld(resolvedAt, now time.Time) bool {
	return !resolvedAt.IsZero() && now.Sub(resolvedAt) >= ForwardFenceAge
}

// ErrForwardStoredTooLate is the failure of a forward the stream acknowledged after its
// resolution's fence and acknowledgement window (ForwardStoredTooLate): the holder it was resolved
// for may have lost the role, and the takeover record that would copy the message to the next
// holder may have ended (cmd/listener takeoverRecordLife). The forward is no delivery: each path
// reports it failed and leaves the message to be sent again on a fresh resolution.
var ErrForwardStoredTooLate = errors.New("the forward was stored after its resolution's fence and acknowledgement window")

// ForwardStoredTooLate reports whether a forward whose holder was resolved at resolvedAt, and
// whose store the stream acknowledged at storedAt on the forwarding process's clock, came later
// than ForwardFenceAge and ackWindow after that resolution. A path checks the fence before it
// publishes (ResolutionTooOld), which bounds when the publish starts and not when the stream
// stores it: a process held between the two - a stall, a long flush, a reconnect - can have its
// copy stored after the takeover record that would copy it to the next holder has ended. So each
// path asks this of the acknowledgement as well, and reports a forward that is too late as failed
// (ErrForwardStoredTooLate) rather than delivered.
//
// A zero resolvedAt is never too late, as it is never too old: the caller read the claim itself
// just before, such as the kept lane's walk, which reads the claim before each copy.
//
// ackWindow is the path's own bound on that wait (cmd/listener roleForwardTimeout, the outbox's
// send budget). The sum of ForwardFenceAge, ackWindow and the claim route's budget must stay
// below a takeover record's life (cmd/listener takeoverRecordLife), so that a forward this reports
// in time is one the record's passes read; a path that adopts this rule checks that sum against
// its own constants where it can read them.
func ForwardStoredTooLate(resolvedAt, storedAt time.Time, ackWindow time.Duration) bool {
	return !resolvedAt.IsZero() && storedAt.Sub(resolvedAt) >= ForwardFenceAge+ackWindow
}

// ValidClaimKey reports whether key is the key a claim can be keyed by (store.RoleClaimKeyOf):
// a role token a claim can name (Valid), alone or, for a free-form role under a project, after
// that project's key and a dot (contracts.RoleClaimKey, read back by contracts.ParseRoleClaimKey).
// The listener's kept lane asks it of the claim key a give-up path holds, so a role message under
// a key no claim can carry is kept for none.
func ValidClaimKey(key string) bool {
	project, role := contracts.ParseRoleClaimKey(key)
	return Valid(role) && contracts.RoleClaimKey(project, role) == key
}

// ResolveHolder resolves role's holder within ctx. It reads the role's claim record from claims
// (Unclaimed when there is none), then that holder's session record through sessions, and judges
// the record by the state it puts its session in (SessionLookup.EntryState): Live when it reads
// live, and Lapsed with that state otherwise - a holder past the live window, one past the gone
// horizon, and one with no record at all. The claim is left exactly as it is on every one of them,
// so a stalled holder's role and its claimed_at outlive any number of resolutions.
//
// A read that fails returns a *ReadError naming its step, with the claim's holder in the
// Resolution when one was read. Every read waits no longer than ctx, and no resolution starts
// once ctx has ended: that is ctx's error, wrapped to name the role, at ClaimRead.
//
// One resolution is one claim read: there is no release for a second read to see past.
//
// It is the one judgement of a holder every role route makes - the role lookup, the role publish,
// the role lane, the kept lane's handover and Dispatch's outbox - so a holder inside the live
// window is live on each of them, whatever its relay subscriber does, and none of them probes its
// relay subject. Only the send route probes a session's relay subject, and its answer goes in the
// send's own state, never in a role answer's holder_state.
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
	// No record to read is no moment to measure the holder from: session.Gone, as session.StateOf
	// judges an undated record, and dated by whatever the lookup still remembers.
	state := session.Gone
	if err == nil {
		state = sessions.EntryState(entry)
	} else {
		entry = session.SessionEntry{}
	}
	lastSeen := entry.UpdatedAt
	if lastSeen == 0 {
		lastSeen = sessions.LastSeen(ctx, holder)
	}
	// The claim record stands whatever the holder's state: nothing here releases one. So the
	// revision read is the revision a conditional claim can be made against, on Lapsed as on
	// Live, which is how a scheduler takes a role from a holder that never came back, the
	// process the claim names is the process holding the role on either state, and a claim its
	// holder handed back carries that mark on either state too, since nothing here renews or
	// frees one.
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
