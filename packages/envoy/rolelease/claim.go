package rolelease

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/sessiontiming"
)

// LiveWindow is the live window of a holder's presence. HolderStateOf reads a holder live through
// this age inclusive, the same-session freshness guard refuses a claim strictly below it, and the
// reaper frees a handed-back holder once its HandBackAgeBase is this old.
const LiveWindow = sessiontiming.LiveWindow

// PresenceExpiry is the presence expiry: a holder whose presence record is this old is gone, as
// is a holder with a non-empty client_instance_id whose presence store holds no record.
const PresenceExpiry = time.Hour

// NoLeaseRetryAfter is the least retry interval of a native call that would make its caller the
// holder of a role with no lease while first-use moves are off.
const NoLeaseRetryAfter = 60 * time.Second

// ErrInvalidRequest refuses a request that names no valid session, process, context, side or
// boundary.
var ErrInvalidRequest = errors.New("rolelease: the request is malformed")

func leaseRole(key string) string {
	info, _ := ParseKey(key)
	return info.Role
}

func (r RoleRecord) write(kind WriteKind, next Lease) (*Batch, error) {
	value, err := EncodeLease(next)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{kind}, UpdateOp(r.Key, value, r.Revision))
	return &batch, nil
}

func (r RoleRecord) with(active *Active) Lease {
	return Lease{Generation: r.Lease.Generation, Role: r.Lease.Role, Active: active, Undecided: r.Lease.Undecided}
}

func (a *Active) clone() *Active {
	c := *a
	c.Projects = maps.Clone(a.Projects)
	return &c
}

func (r RoleRecord) changedHolder(holder *Holder, coordinator bool) (Lease, error) {
	a := r.Lease.Active.clone()
	next, err := NextPair(a.Pair)
	if err != nil {
		return Lease{}, fmt.Errorf("change the holder of %s: %w", r.Key, err)
	}
	a.Holder, a.Pair = holder, next
	for project, state := range a.Projects {
		state.UncertainThrough = max(state.UncertainThrough, state.ExposedThrough)
		state.Owner = nil
		a.Projects[project] = state
	}
	if !coordinator {
		a.LegacyConservative = true
	}
	return r.with(a), nil
}

type holderPresence struct {
	base time.Time
	gone bool
}

func weighHolder(ctx context.Context, presence Presence, h *Holder, now time.Time) (holderPresence, error) {
	record, err := presence.Read(ctx, h.Session, h.ClientInstanceID)
	switch {
	case err == nil:
		return holderPresence{base: record.StoredAt, gone: now.Sub(record.StoredAt) >= PresenceExpiry}, nil
	case !errors.Is(err, ErrNotFound):
		return holderPresence{}, fmt.Errorf("read the presence of %s/%q: %w", h.Session, h.ClientInstanceID, err)
	case h.ClientInstanceID == "":
		claimed := time.Time(h.ClaimedAt)
		return holderPresence{base: claimed, gone: now.Sub(claimed) >= PresenceExpiry}, nil
	default:
		return holderPresence{gone: true}, nil
	}
}

func (p holderPresence) state(now time.Time) HolderState {
	switch {
	case p.gone:
		return HolderGone
	case now.Sub(p.base) <= LiveWindow:
		return HolderLive
	default:
		return HolderUnresponsive
	}
}

func (p holderPresence) fresh(now time.Time) bool {
	return !p.gone && now.Sub(p.base) < LiveWindow
}

// HolderStateOf classifies the holder of an Active lease at now by the presence of its process:
// live through LiveWindow of age inclusive, unresponsive after it, and gone at PresenceExpiry or,
// for a holder with a non-empty client_instance_id, when the presence store holds no record. An
// empty-id holder is weighed by its session's empty-id presence alone, and with none by its
// ClaimedAt; no non-empty process's presence counts for it. A holder reads gone only once mark, on
// the basis of this decision's own fence, shows no standing suspend mark; without that it stays
// unresponsive.
func HolderStateOf(ctx context.Context, holder Holder, presence Presence, mark MarkEvidence, now time.Time) (HolderState, error) {
	p, err := weighHolder(ctx, presence, &holder, now)
	if err != nil {
		return "", err
	}
	if p.gone && !mark.toTakeRole(holder.Session).clear() {
		return HolderUnresponsive, nil
	}
	return p.state(now), nil
}

// SnapshotHolder is the holder of a as a send's decision records it, in the state that
// HolderStateOf gives, or nil for a vacant role.
func SnapshotHolder(a Active, state HolderState) *HolderSnapshot {
	if a.Holder == nil {
		return nil
	}
	return &HolderSnapshot{Session: a.Holder.Session, Process: a.Holder.ClientInstanceID, State: state, Pair: a.Pair}
}

// NoLeaseDirective is what a call on a role with no lease does in place of a lease mutation.
type NoLeaseDirective string

// The directives of a confirmed absence: the real legacy bridge, the role's first-use move, or
// unavailable after NoLeaseDecision's RetryAfter.
const (
	NoLeaseLegacyBridge NoLeaseDirective = "legacy_bridge"
	NoLeaseFirstUseMove NoLeaseDirective = "first_use_move"
	NoLeaseUnavailable  NoLeaseDirective = "unavailable"
)

// NoLeaseCall is a call on a role whose lease a confirmed absence showed missing: whether its
// caller is a native session, whether the call would make its caller the role's holder, and
// whether it is a use that starts a role's first-use move, a send through the native endpoint or
// a session's claim.
type NoLeaseCall struct {
	NativeSession bool
	TakesRole     bool
	FirstUse      bool
}

// NoLeaseDecision is the typed internal directive that a confirmed absence of a role's lease
// yields. It is no success, grants no holder and permits no lease write.
type NoLeaseDecision struct {
	Role       string
	Directive  NoLeaseDirective
	RetryAfter time.Duration
}

// DecideNoLease directs a call on a role with no lease. A native call that would take the role
// never gets the legacy bridge: it starts the first-use move while firstUseMoves is true and is
// unavailable for at least NoLeaseRetryAfter while it is false. Another first use starts the
// move while firstUseMoves is true. Every other call takes the legacy bridge.
func DecideNoLease(role string, call NoLeaseCall, firstUseMoves bool) NoLeaseDecision {
	d := NoLeaseDecision{Role: role, Directive: NoLeaseLegacyBridge}
	nativeTake := call.NativeSession && call.TakesRole
	switch {
	case nativeTake && !firstUseMoves:
		d.Directive, d.RetryAfter = NoLeaseUnavailable, NoLeaseRetryAfter
	case firstUseMoves && (nativeTake || call.FirstUse):
		d.Directive = NoLeaseFirstUseMove
	}
	return d
}

// ClaimMode is how a claim treats a holder that is still live: a soft claim takes no role from a
// live holder, a hard claim takes it whatever the holder's state.
type ClaimMode string

// The two claim modes.
const (
	ClaimSoft ClaimMode = "soft"
	ClaimHard ClaimMode = "hard"
)

// ClaimRequest is one claim of a role by a process of a session from one of its contexts. Scope is what
// the context's authenticated claim showed, which its id covers and the lease records.
// Projects are the verified effective projects of the claimant's context scope: they must hold
// the role's project, and they bound the projects that the answer names. Predecessor is the
// session that a soft claim names as its predecessor. Coordinator reports that the claimant's
// role-delivery path admits through an activated coordinator, so it takes an input claim before
// each native admission. A claim with IfHolderIsClaimant lands only while the role has no holder
// or the claimant's session or its predecessor holds it; one with IfPair lands only while the
// lease holds that pair. Replaces is the context of the session that this one replaces, as after a token
// renewal or a new start, "" for none.
type ClaimRequest struct {
	Session            string
	ClientInstanceID   string
	Context            string
	Scope              HolderScope
	Replaces           string
	Projects           []string
	Mode               ClaimMode
	Predecessor        string
	NativeSession      bool
	Coordinator        bool
	IfHolderIsClaimant bool
	IfPair             *Pair
}

// ProjectPrivacy is what the service read of whether a project is private. The zero value is ProjectUnread.
type ProjectPrivacy string

// The answers.
const (
	ProjectUnread  ProjectPrivacy = ""
	ProjectPublic  ProjectPrivacy = "public"
	ProjectPrivate ProjectPrivacy = "private"
)

func (req ClaimRequest) check() error {
	switch {
	case !native.ValidNativeSessionID(req.Session):
		return fmt.Errorf("%w: %q is no session id", ErrInvalidRequest, req.Session)
	case !isClientInstanceID(req.ClientInstanceID):
		return fmt.Errorf("%w: %q is no client_instance_id", ErrInvalidRequest, req.ClientInstanceID)
	case !native.ValidContextID(req.Context):
		return fmt.Errorf("%w: %q is no context id", ErrInvalidRequest, req.Context)
	case req.Mode != ClaimSoft && req.Mode != ClaimHard:
		return fmt.Errorf("%w: %q is no claim mode", ErrInvalidRequest, req.Mode)
	case req.Replaces != "" && !native.ValidContextID(req.Replaces):
		return fmt.Errorf("%w: %q, which the claim's context replaces, is no context id", ErrInvalidRequest, req.Replaces)
	}
	if err := req.Scope.check(req.Session, req.Context); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	return nil
}

func (req ClaimRequest) holder(now time.Time) *Holder {
	return &Holder{Session: req.Session, ClientInstanceID: req.ClientInstanceID, LivePushContext: req.Context, Context: &req.Scope, ClaimedAt: RecordTime(now)}
}

func (req ClaimRequest) conditionHolds(a *Active) bool {
	if req.IfPair != nil && *req.IfPair != a.Pair {
		return false
	}
	h := a.Holder
	return !req.IfHolderIsClaimant || h == nil || h.Session == req.Session || (req.Predecessor != "" && h.Session == req.Predecessor)
}

// ClaimOutcome is the outcome of a claim decision.
type ClaimOutcome string

// The claim outcomes. Held is today's refusal of a soft claim while the holder is live, and
// ConditionFailed today's holder_condition_failed; both name the current holder and pair.
const (
	ClaimGranted         ClaimOutcome = "granted"
	ClaimHeld            ClaimOutcome = "held"
	ClaimConditionFailed ClaimOutcome = "holder_condition_failed"
	ClaimForbidden       ClaimOutcome = "forbidden"
	ClaimNoLease         ClaimOutcome = "no_lease"
	ClaimUnavailable     ClaimOutcome = "unavailable"
)

// ClaimDecision is a claim decision. A granted decision carries the record that its
// compare-and-set commits, or the current record when it writes nothing, and the answer built
// from that record; a refusal carries the current record, or the one that its release commits; a
// confirmed absence carries only its NoLeaseDecision. Write is the compare-and-set on the revision read,
// nil when the decision writes nothing. Leaving is the mark in the former holder's suspend record, nil for
// none: it lies in another bucket, and Write is sent only once it landed. Withheld is what an unavailable
// claim waits for where that is not the lease's own state, "" otherwise.
type ClaimDecision struct {
	Outcome  ClaimOutcome
	Leaving  *Batch
	Write    *Batch
	Lease    *Lease
	Answer   *ClaimAnswer
	NoLease  *NoLeaseDecision
	Withheld Withheld
}

// ProjectBounds are one project's handled position and expiry floor.
type ProjectBounds struct {
	Handled uint64
	Floor   uint64
}

// ClaimAnswer is a granted claim's answer: the holder's session and client_instance_id, the pair,
// and the bounds of each project of the record in the claimant's scope.
type ClaimAnswer struct {
	Role             string
	Session          string
	ClientInstanceID string
	Pair             Pair
	Projects         map[string]ProjectBounds
}

// AnswerClaim builds a claim's answer from the Active record that the claim committed, naming the
// bounds of each of its projects that scope sees and of no other.
func AnswerClaim(lease Lease, scope []string) ClaimAnswer {
	a := lease.Active
	answer := ClaimAnswer{Role: lease.Role, Pair: a.Pair, Projects: map[string]ProjectBounds{}}
	if a.Holder != nil {
		answer.Session, answer.ClientInstanceID = a.Holder.Session, a.Holder.ClientInstanceID
	}
	for project, state := range a.Projects {
		if visible(project, scope) {
			answer.Projects[project] = ProjectBounds{Handled: state.Handled, Floor: state.Floor}
		}
	}
	return answer
}

func roleProject(role string) string {
	claim, _ := contracts.RoleClaimOf(role)
	return claim.Project
}

func instanceMatches(stored, requested string) bool {
	return stored == "" || requested == "" || stored == requested
}

// DecideClaim decides one claim on a read of the role's lease, reading presence only for the
// process that the lease names.
//
// A confirmed absence yields its NoLeaseDecision; Activating, and a read with no confirmed
// absence or an unreadable one, are unavailable; a malformed lease refuses with its
// *DecodeError. On an Active lease the claimant's projects must hold the role's project. The
// holder itself (the same session with the same non-empty client_instance_id, or for an empty-id
// holder an empty-id connection of the same session) claiming from the live-push context writes
// nothing and is answered from the current record; from another context it commits one
// compare-and-set that records that context, its ClaimedAt and no hand-back mark, with the pair
// and every project unchanged. An empty-id connection that is not the live-push context's takes
// that way only once the session's empty-id presence, or with none the ClaimedAt, is LiveWindow
// old. Every other grant is a holder change: the count rises by one, or the claim is ErrCountExhausted
// where the generation has none left, and each project keeps K at
// least E with O cleared. A soft claim by another process of the holder's session is refused
// while the holder is fresher than LiveWindow; one by another session is refused while the
// holder is live, unless it names the holder's session as its predecessor and the processes
// match as today's instance match does. A soft claim by another session that is not refused so
// needs mark, the evidence of the holder's suspend mark on the basis of this decision's own fence:
// a standing mark refuses it, whatever predecessor it names, and an unknown one makes it
// unavailable, with the lease that was read. A hard claim takes the role whatever the holder's
// state and mark.
//
// A claim from a read-only context is forbidden and changes nothing. So is one whose projects lack the
// role's, unless the project is private and the holder's session claims from the recorded context or from
// one that replaces it: then the lease is released, before a repeated claim is answered. While privacy is
// unread such a claim is unavailable.
//
// A claim that takes the role from another session needs suspended, the holder's suspend record. It marks
// the role there as leaving, since the record would otherwise give the role back to that session after a
// loss of the leases, and notes in the lease the succession link that it owes. It is unavailable, and
// writes nothing, where the lease has no room for that note, where the record was not read, and where the
// record's pair for the role is not the lease's. A new process of the holder's session marks nothing: the
// next pass makes the record again.
func DecideClaim(ctx context.Context, read LeaseRead, req ClaimRequest, presence Presence, mark MarkEvidence, suspended SuspendRead, privacy ProjectPrivacy, now time.Time, firstUseMoves bool) (ClaimDecision, error) {
	if err := req.check(); err != nil {
		return ClaimDecision{}, err
	}
	r, gate, err := read.gate()
	if err != nil {
		return ClaimDecision{}, err
	}
	switch {
	case gate == MutationUnavailable:
		return ClaimDecision{Outcome: ClaimUnavailable}, nil
	case req.Scope.ReadOnly:
		d := ClaimDecision{Outcome: ClaimForbidden}
		if gate == MutationLeased {
			d.Lease = &r.Lease
		}
		return d, nil
	case gate == MutationNoLease:
		directive := DecideNoLease(leaseRole(r.Key), NoLeaseCall{NativeSession: req.NativeSession, TakesRole: true, FirstUse: true}, firstUseMoves)
		return ClaimDecision{Outcome: ClaimNoLease, NoLease: &directive}, nil
	}
	current := r.Lease
	refuse := func(outcome ClaimOutcome) (ClaimDecision, error) {
		return ClaimDecision{Outcome: outcome, Lease: &current}, nil
	}
	withhold := func(withheld Withheld) (ClaimDecision, error) {
		return ClaimDecision{Outcome: ClaimUnavailable, Lease: &current, Withheld: withheld}, nil
	}
	a := current.Active
	h := a.Holder
	if !visible(roleProject(current.Role), req.Projects) {
		switch {
		case privacy != ProjectPublic && privacy != ProjectPrivate:
			return withhold(WithheldRoleProject)
		case privacy == ProjectPublic || h == nil || h.Session != req.Session || h.LivePushContext != req.Context && h.LivePushContext != req.Replaces:
			return refuse(ClaimForbidden)
		}
		released, err := DecideRelease(ctx, read, ReleaseRequest{Session: req.Session, Force: true}, presence, suspended)
		if err != nil {
			return ClaimDecision{}, err
		}
		if released.Withheld != "" {
			return withhold(released.Withheld)
		}
		return ClaimDecision{Outcome: ClaimForbidden, Leaving: released.Leaving, Write: released.Write, Lease: released.Lease}, nil
	}
	if !req.conditionHolds(a) {
		return refuse(ClaimConditionFailed)
	}
	take := func() (ClaimDecision, error) {
		takes := h != nil && h.Session != req.Session
		var leaving *Batch
		if takes {
			if a.RoomForOwedLink() != nil {
				return withhold(WithheldOwedLinks)
			}
			taking := suspended.take(h.Session)
			if withheld := taking.leave(current.Role, a.Pair); withheld != "" {
				return withhold(withheld)
			}
			if leaving, err = taking.batch(); err != nil {
				return ClaimDecision{}, err
			}
		}
		next, err := r.changedHolder(req.holder(now), req.Coordinator)
		if err != nil {
			return ClaimDecision{}, err
		}
		if takes {
			next.Active.OwedLinks = append(slices.Clone(next.Active.OwedLinks), OwedLink{Successor: req.Session, Predecessor: h.Session, ClaimedAt: RecordTime(now)})
		}
		d, err := r.grant(next, req.Projects)
		if err != nil {
			return ClaimDecision{}, err
		}
		d.Leaving = leaving
		return d, nil
	}
	switch {
	case h == nil || req.Mode == ClaimHard && (h.Session != req.Session || h.ClientInstanceID != req.ClientInstanceID):
		return take()
	case h.Session == req.Session && h.ClientInstanceID == req.ClientInstanceID:
		if req.Context == h.LivePushContext {
			answer := AnswerClaim(current, req.Projects)
			return ClaimDecision{Outcome: ClaimGranted, Lease: &current, Answer: &answer}, nil
		}
		if h.ClientInstanceID == "" && req.Mode == ClaimSoft {
			p, err := weighHolder(ctx, presence, h, now)
			if err != nil {
				return ClaimDecision{}, err
			}
			if p.fresh(now) {
				return refuse(ClaimHeld)
			}
		}
		moved := r.Lease.Active.clone()
		moved.Holder = req.holder(now)
		if !req.Coordinator {
			moved.LegacyConservative = true
		}
		return r.grant(r.with(moved), req.Projects)
	}
	p, err := weighHolder(ctx, presence, h, now)
	if err != nil {
		return ClaimDecision{}, err
	}
	switch {
	case h.Session == req.Session && p.fresh(now):
		return refuse(ClaimHeld)
	case h.Session != req.Session && p.state(now) == HolderLive && (req.Predecessor != h.Session || !instanceMatches(h.ClientInstanceID, req.ClientInstanceID)):
		return refuse(ClaimHeld)
	case h.Session != req.Session:
		switch marked := mark.toTakeRole(h.Session); {
		case marked == MarkStanding:
			return refuse(ClaimHeld)
		case !marked.clear():
			return refuse(ClaimUnavailable)
		}
	}
	return take()
}

func (r RoleRecord) grant(next Lease, scope []string) (ClaimDecision, error) {
	write, err := r.write(WriteClaim, next)
	if err != nil {
		return ClaimDecision{}, err
	}
	answer := AnswerClaim(next, scope)
	return ClaimDecision{Outcome: ClaimGranted, Write: write, Lease: &next, Answer: &answer}, nil
}

// ReleaseRequest is a release of a role by a process of a session. Pair is the pair the caller
// states it holds, nil when it states none and the decision takes the pair it read. Force
// releases whatever process of the session holds the role. NamesLaneTopic reports that the
// release names the role's lane topic; a deregistration that names no topic does not.
type ReleaseRequest struct {
	Session          string
	ClientInstanceID string
	Pair             *Pair
	Force            bool
	NamesLaneTopic   bool
}

func (req ReleaseRequest) check() error {
	switch {
	case !native.ValidNativeSessionID(req.Session):
		return fmt.Errorf("%w: %q is no session id", ErrInvalidRequest, req.Session)
	case !isClientInstanceID(req.ClientInstanceID):
		return fmt.Errorf("%w: %q is no client_instance_id", ErrInvalidRequest, req.ClientInstanceID)
	}
	return nil
}

// ReleaseOutcome is the outcome of a release decision.
type ReleaseOutcome string

// The release outcomes. Superseded refuses a release that states an older pair, or that names
// another holder at the lease's pair; it changes nothing.
const (
	ReleaseReleased    ReleaseOutcome = "released"
	ReleaseHandedBack  ReleaseOutcome = "handed_back"
	ReleaseUnchanged   ReleaseOutcome = "unchanged"
	ReleaseSuperseded  ReleaseOutcome = "superseded"
	ReleaseNoLease     ReleaseOutcome = "no_lease"
	ReleaseUnavailable ReleaseOutcome = "unavailable"
)

// ReleaseDecision is a release decision: its outcome, the compare-and-set on the revision read
// (nil when it writes nothing), the record that the write commits or the current record, and for
// a confirmed absence its NoLeaseDecision. Leaving and Withheld are as on a ClaimDecision.
type ReleaseDecision struct {
	Outcome  ReleaseOutcome
	Leaving  *Batch
	Write    *Batch
	Lease    *Lease
	NoLease  *NoLeaseDecision
	Withheld Withheld
}

// DecideRelease decides one release on a read of the role's lease. A release that states another
// pair than the lease's, or that comes from another session, or that names another process than
// the holder's, is superseded; a release of a vacant lease at its pair changes nothing. A forced
// release, or one that names the holder's process, makes the lease vacant: the count rises by one, or the
// release is ErrCountExhausted where the generation has none left,
// and each project keeps K at least E with O cleared. A release with an empty client_instance_id
// that names the role's lane topic without force marks the holder handed back, freezing as
// HandBackAgeBase the last canonical server-stored presence time of the holder's process, or its
// ClaimedAt where it has none; a repeated mark writes nothing. A deregistration with an empty id
// that names no topic changes nothing. A release that makes the lease vacant marks the role as leaving in
// the session's suspend record first, as a claim by another session does, and is unavailable where that
// claim is.
func DecideRelease(ctx context.Context, read LeaseRead, req ReleaseRequest, presence Presence, suspended SuspendRead) (ReleaseDecision, error) {
	taking := suspended.take(req.Session)
	d, err := decideRelease(read, req, taking, func(h *Holder) (time.Time, error) {
		record, err := presence.Read(ctx, h.Session, h.ClientInstanceID)
		switch {
		case err == nil:
			return record.StoredAt, nil
		case errors.Is(err, ErrNotFound):
			return time.Time(h.ClaimedAt), nil
		default:
			return time.Time{}, fmt.Errorf("read the presence of %s/%q: %w", h.Session, h.ClientInstanceID, err)
		}
	})
	if err != nil {
		return ReleaseDecision{}, err
	}
	if d.Leaving, err = taking.batch(); err != nil {
		return ReleaseDecision{}, err
	}
	return d, nil
}

func decideRelease(read LeaseRead, req ReleaseRequest, taking *suspendTake, handBackBase func(h *Holder) (time.Time, error)) (ReleaseDecision, error) {
	if err := req.check(); err != nil {
		return ReleaseDecision{}, err
	}
	r, gate, err := read.gate()
	if err != nil {
		return ReleaseDecision{}, err
	}
	switch gate {
	case MutationNoLease:
		directive := DecideNoLease(leaseRole(r.Key), NoLeaseCall{}, false)
		return ReleaseDecision{Outcome: ReleaseNoLease, NoLease: &directive}, nil
	case MutationUnavailable:
		return ReleaseDecision{Outcome: ReleaseUnavailable}, nil
	}
	current := r.Lease
	unchanged := func(outcome ReleaseOutcome) (ReleaseDecision, error) {
		return ReleaseDecision{Outcome: outcome, Lease: &current}, nil
	}
	a := current.Active
	h := a.Holder
	expected := a.Pair
	if req.Pair != nil {
		expected = *req.Pair
	}
	switch {
	case expected != a.Pair:
		return unchanged(ReleaseSuperseded)
	case h == nil:
		return unchanged(ReleaseUnchanged)
	case h.Session != req.Session:
		return unchanged(ReleaseSuperseded)
	case req.Force || req.ClientInstanceID != "" && req.ClientInstanceID == h.ClientInstanceID:
		next, err := r.changedHolder(nil, true)
		if err != nil {
			return ReleaseDecision{}, err
		}
		write, err := r.write(WriteRelease, next)
		if err != nil {
			return ReleaseDecision{}, err
		}
		if withheld := taking.leave(current.Role, a.Pair); withheld != "" {
			return ReleaseDecision{Outcome: ReleaseUnavailable, Lease: &current, Withheld: withheld}, nil
		}
		return ReleaseDecision{Outcome: ReleaseReleased, Write: write, Lease: &next}, nil
	case req.ClientInstanceID != "":
		return unchanged(ReleaseSuperseded)
	case !req.NamesLaneTopic || h.HandBack != nil:
		return unchanged(ReleaseUnchanged)
	}
	base, err := handBackBase(h)
	if err != nil {
		return ReleaseDecision{}, err
	}
	marked := a.clone()
	holder := *h
	holder.HandBack = &HandBack{AgeBase: RecordTime(base)}
	marked.Holder = &holder
	next := r.with(marked)
	write, err := r.write(WriteHandBackMark, next)
	if err != nil {
		return ReleaseDecision{}, err
	}
	return ReleaseDecision{Outcome: ReleaseHandedBack, Write: write, Lease: &next}, nil
}

// ReleaseAllRequest is a deregistration of a process of a session that names no topic: it
// releases each role that the process holds, or with Force that the session holds, and marks
// none handed back. Pairs holds the pair the caller states for a lease key; a key with none takes
// the pair read.
type ReleaseAllRequest struct {
	Session          string
	ClientInstanceID string
	Force            bool
	Pairs            map[string]Pair
}

// ReleaseAllDecision is a decision on a release of all: one decision for each read in order, and in
// Leaving, in place of a mark on each of them, the one mark of all in the session's suspend record, which
// lands before any of their writes.
type ReleaseAllDecision struct {
	Leaving  *Batch
	Releases []ReleaseDecision
}

// DecideReleaseAll decides a release of all on reads of the roles' leases and one read of the caller's own
// suspend record, one decision for each read in order, each as DecideRelease decides a release that names
// no topic. A lease that another session holds, and that the caller states no pair for, is not the
// caller's role and is left unchanged. A read that refuses, as a malformed lease does, refuses the whole
// call.
func DecideReleaseAll(reads []LeaseRead, req ReleaseAllRequest, suspended SuspendRead) (ReleaseAllDecision, error) {
	taking := suspended.take(req.Session)
	all := ReleaseAllDecision{Releases: make([]ReleaseDecision, 0, len(reads))}
	for _, read := range reads {
		one := ReleaseRequest{Session: req.Session, ClientInstanceID: req.ClientInstanceID, Force: req.Force}
		if pair, stated := req.Pairs[read.Key]; stated {
			one.Pair = &pair
		} else if r, err := read.Record(); err == nil && r.State == RecordActive && (r.Lease.Active.Holder == nil || r.Lease.Active.Holder.Session != req.Session) {
			all.Releases = append(all.Releases, ReleaseDecision{Outcome: ReleaseUnchanged, Lease: &r.Lease})
			continue
		}
		d, err := decideRelease(read, one, taking, nil)
		if err != nil {
			return ReleaseAllDecision{}, err
		}
		all.Releases = append(all.Releases, d)
	}
	leaving, err := taking.batch()
	if err != nil {
		return ReleaseAllDecision{}, err
	}
	all.Leaving = leaving
	return all, nil
}

// ReapOutcome is the outcome of a reap decision.
type ReapOutcome string

// The reap outcomes. Withheld keeps a holder that is due, for want of evidence of its suspend mark or
// because of its suspend record.
const (
	ReapReaped   ReapOutcome = "reaped"
	ReapKept     ReapOutcome = "kept"
	ReapWithheld ReapOutcome = "withheld"
)

// ReapDecision is a reap decision: its outcome, the compare-and-set on the revision read (nil
// when it writes nothing), and the record that the write commits or the current record. Leaving and
// Withheld are as on a ClaimDecision.
type ReapDecision struct {
	Outcome  ReapOutcome
	Leaving  *Batch
	Write    *Batch
	Lease    *Lease
	Withheld Withheld
}

// DecideReap decides the reaper's pass over one role with no claimant. A holder marked handed
// back is reaped once its HandBackAgeBase is LiveWindow old, whatever its presence; an unmarked
// holder is kept until it is gone. A holder that is due so is still kept while mark, the evidence
// of its suspend mark on the basis of this decision's own fence, stands, and withheld while that is
// unknown. A reap makes the lease vacant as a release does, and is withheld where a release is
// unavailable for the holder's suspend record. Anything but a held Active lease is kept.
func DecideReap(ctx context.Context, read LeaseRead, presence Presence, mark MarkEvidence, suspended SuspendRead, now time.Time) (ReapDecision, error) {
	r, gate, err := read.gate()
	if err != nil {
		return ReapDecision{}, err
	}
	if gate != MutationLeased {
		return ReapDecision{Outcome: ReapKept}, nil
	}
	current := r.Lease
	kept := ReapDecision{Outcome: ReapKept, Lease: &current}
	h := current.Active.Holder
	switch {
	case h == nil:
		return kept, nil
	case h.HandBack != nil:
		if now.Sub(time.Time(h.HandBack.AgeBase)) < LiveWindow {
			return kept, nil
		}
	default:
		p, err := weighHolder(ctx, presence, h, now)
		if err != nil {
			return ReapDecision{}, err
		}
		if !p.gone {
			return kept, nil
		}
	}
	switch marked := mark.toTakeRole(h.Session); {
	case marked == MarkStanding:
		return kept, nil
	case !marked.clear():
		return ReapDecision{Outcome: ReapWithheld, Lease: &current}, nil
	}
	taking := suspended.take(h.Session)
	if withheld := taking.leave(current.Role, current.Active.Pair); withheld != "" {
		return ReapDecision{Outcome: ReapWithheld, Lease: &current, Withheld: withheld}, nil
	}
	leaving, err := taking.batch()
	if err != nil {
		return ReapDecision{}, err
	}
	next, err := r.changedHolder(nil, true)
	if err != nil {
		return ReapDecision{}, err
	}
	write, err := r.write(WriteReap, next)
	if err != nil {
		return ReapDecision{}, err
	}
	return ReapDecision{Outcome: ReapReaped, Leaving: leaving, Write: write, Lease: &next}, nil
}
