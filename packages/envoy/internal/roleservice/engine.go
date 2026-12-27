// Package roleservice applies canonical role-lease decisions within one connection-bound serving attempt.
package roleservice

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrUnavailable means that the attempt obtained no authoritative answer.
var ErrUnavailable = errors.New("roleservice: authoritative answer unavailable")

// ErrNoExecutor means that no trusted listener accepted an execution request.
var ErrNoExecutor = errors.New("roleservice: no listener executor")

// RequestError is a request refused before admission, with its transport status.
type RequestError struct {
	Status  int
	Message string
}

func (e *RequestError) Error() string { return e.Message }

// Caller carries the subject identity and the authority verified by the request boundary.
type Caller struct {
	Outer     native.RoleServiceCaller
	Effective native.VerifiedDelegatedCaller
}

// GenerationDriver supplies the exact serving version and fences every acknowledged bucket write.
type GenerationDriver interface {
	State() (generation.Result, bool)
	RightToAnswer(context.Context, generation.Result, uint64) (rolelease.RightToAnswer, error)
}

// Mailbox adds an authoritative last-subject read to the canonical stream boundary.
type Mailbox interface {
	rolelease.Mailbox
	Last(context.Context, string) (rolelease.MailboxCopy, error)
}

// PublicProbeProject is the fixed project whose classification shows that Dispatch answers at all.
// Dispatch answers for a project that it does not hold, so the project need not exist.
const PublicProbeProject = "ENVOY"

// Config binds existing stores and trusted execution to one serving attempt.
// Legacy returns nil only for confirmed absence. Budget is the shared sender budget's debit;
// a false answer carries its wait, and an error means that the debit is uncertain.
// Execute waits for the listener acknowledgement, not an outcome supplied by that acknowledgement.
// Wake builds the existing wake protocol for a canonical send's pending wake.
// IsPublicProject asks Dispatch on each call whether a project is public, and its error is no answer.
// Nil is the named-only mode: nothing asks, and a project that no record names stays out of reach.
// PublicAnswered reports whether Dispatch has classified PublicProbeProject since the process
// started. It holds back only an operator's move, and is supplied together with IsPublicProject.
// Mark reads a session's suspend mark behind a fence that the call itself takes, or behind a standing
// one where its last argument is false. A daemon's send to a lapsed holder then waits on the mark, so
// set it only once every daemon that sends takes a stored answer for a marked holder. MarkApplies
// answers whether the holder's lease or that mark's visibility names a project, and never whether the
// caller's scope does; Excluded means that both are known and neither names it.
// KeptLane reads the cursor of the kept lane on a subject.
// OwnerMarks enables R11 owner-lane mark reconciliation when non-nil.
// Logger takes one line for each suspended session that a pass wakes without a matching suspend
// record; nil selects slog.Default.
// Without Mark, MarkApplies or KeptLane, what it would have shown stays unknown.
type Config struct {
	Attempt         context.Context
	Generation      GenerationDriver
	Store           rolelease.Bucket
	Mailbox         Mailbox
	Notifications   Mailbox
	Presence        rolelease.Presence
	RetryClock      clock.Clock
	Capacity        func(context.Context, string) (int64, error)
	Clock           rolelease.Clock
	Legacy          func(context.Context, string) (*rolelease.HolderSnapshot, error)
	Budget          func(context.Context, string) (bool, time.Duration, error)
	Execute         func(context.Context, native.RoleExecuteRequest) error
	Wake            func(context.Context, rolelease.SendRecord) (string, []byte, error)
	IsPublicProject func(context.Context, string) (bool, error)
	PublicAnswered  func() bool
	Mark            func(context.Context, string, bool) (rolelease.MarkEvidence, error)
	MarkApplies     func(context.Context, string, string) (rolelease.MarkApplicability, error)
	KeptLane        func(context.Context, string, string) (*rolelease.LaneCursor, error)
	OwnerMarks      *OwnerMarksConfig
	Logger          *slog.Logger
	ControlLimit    uint64
	ControlEnded    func(context.Context, rolelease.Entry, rolelease.ControlOperation) (bool, error)
	StoreTimeout    time.Duration
	LegacyRoleRoute bool
}

// Engine owns no connection and survives no serving-attempt replacement.
type Engine struct {
	cfg        Config
	retries    *storeRetries
	ownerMarks *ownerMarksState
}

// New requires attempt dependencies and creates no durable state; public authority is optional.
func New(cfg Config) (*Engine, error) {
	if cfg.Attempt == nil || cfg.Generation == nil || cfg.Store == nil || cfg.Mailbox == nil || cfg.Notifications == nil || cfg.Presence == nil || cfg.Clock == nil || cfg.Legacy == nil || cfg.Budget == nil || cfg.Execute == nil || cfg.Wake == nil || cfg.StoreTimeout <= 0 {
		return nil, errors.New("roleservice: attempt, generation, stores, presence, clock, legacy reader, sender budget, executor, wake builder and positive store timeout are required")
	}
	if (cfg.RetryClock == nil) != (cfg.Capacity == nil) {
		return nil, errors.New("roleservice: retry clock and capacity reader must be supplied together")
	}
	if (cfg.IsPublicProject == nil) != (cfg.PublicAnswered == nil) {
		return nil, errors.New("roleservice: the public-project reader and its first-answer state must be supplied together")
	}
	if cfg.OwnerMarks != nil {
		interval := cfg.OwnerMarks.RestoreInterval
		if interval < 0 || interval >= rolelease.CopyWindow || interval != 0 && interval%time.Second != 0 {
			return nil, errors.New("roleservice: owner wake restore interval must be whole seconds below 72 hours, or zero for the default")
		}
	}
	cfg.Logger = cmp.Or(cfg.Logger, slog.Default())
	e := &Engine{cfg: cfg}
	if cfg.OwnerMarks != nil {
		e.ownerMarks = newOwnerMarksState()
	}
	if cfg.RetryClock != nil {
		e.retries = newStoreRetries(cfg.Attempt, cfg.RetryClock, cfg.StoreTimeout, cfg.Capacity)
	}
	return e, nil
}

func (e *Engine) operation(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	stop := context.AfterFunc(e.cfg.Attempt, cancel)
	if e.cfg.Attempt.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

func (e *Engine) serving(ctx context.Context) (generation.Result, error) {
	if err := ctx.Err(); err != nil {
		return generation.Result{}, err
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return generation.Result{}, err
	}
	started, ok := e.cfg.Generation.State()
	if !ok || !started.Serving() {
		return generation.Result{}, ErrUnavailable
	}
	return started, nil
}

func (e *Engine) right(ctx context.Context, started generation.Result, ack uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return err
	}
	right, err := e.cfg.Generation.RightToAnswer(ctx, started, ack)
	if err != nil {
		return err
	}
	if right != rolelease.AnswerPermitted {
		return ErrUnavailable
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return err
	}
	return ctx.Err()
}

func (e *Engine) apply(ctx context.Context, started generation.Result, batch rolelease.Batch) error {
	current, err := e.serving(ctx)
	if err != nil {
		return err
	}
	if current.Copy.Token != started.Copy.Token {
		return ErrUnavailable
	}
	class := rolelease.ClassOf(batch.Kinds...)
	if err := e.writeAllowed(ctx, "KV_"+batch.Bucket, class, time.Time{}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := e.cfg.Attempt.Err(); err != nil {
		return err
	}
	applied, err := e.cfg.Store.Apply(ctx, batch)
	e.writeResult(ctx, "KV_"+batch.Bucket, class, time.Time{}, err)
	if err != nil {
		return err
	}
	if len(applied.Revisions) != len(batch.Ops) || len(applied.Revisions) == 0 {
		return ErrUnavailable
	}
	return e.right(ctx, started, slices.Max(applied.Revisions))
}

func (e *Engine) get(ctx context.Context, key string) (rolelease.Entry, bool, error) {
	if err := ctx.Err(); err != nil {
		return rolelease.Entry{}, false, err
	}
	entry, err := e.cfg.Store.Get(ctx, key)
	if err == nil {
		return entry, !entry.Deleted, nil
	}
	if !errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.Entry{}, false, err
	}
	absent, err := e.cfg.Store.Absent(ctx, key)
	if err != nil || absent {
		return rolelease.Entry{}, false, err
	}
	entry, err = e.cfg.Store.Get(ctx, key)
	if errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.Entry{}, false, fmt.Errorf("%w: the leader did not confirm that %s is absent: %v", ErrUnavailable, key, err)
	}
	return entry, err == nil && !entry.Deleted, err
}

func (e *Engine) leaseRead(ctx context.Context, generation uint64, role string) (rolelease.LeaseRead, error) {
	key, err := rolelease.LeaseKey(generation, role)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	entry, found, err := e.get(ctx, key)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	if found || entry.Deleted {
		return rolelease.LeaseRead{Key: key, Found: true, Entry: entry}, nil
	}
	return rolelease.LeaseRead{Key: key, Absent: true}, nil
}

// positionedLeaseRead is leaseRead with the stream position that an absence reflects. A decision that
// ends a record of a role with no lease compares it with the record's revision, and of the bucket's
// answers for a key that holds no version, only a listing states one.
func (e *Engine) positionedLeaseRead(ctx context.Context, generation uint64, role string) (rolelease.LeaseRead, error) {
	read, err := e.leaseRead(ctx, generation, role)
	if err != nil || read.Found {
		return read, err
	}
	listing, err := e.cfg.Store.List(ctx, read.Key)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	if len(listing.Entries) > 0 {
		return rolelease.LeaseRead{Key: read.Key, Found: true, Entry: listing.Entries[0]}, nil
	}
	read.UpTo = listing.LastSequence
	return read, nil
}

func (e *Engine) forward(ctx context.Context, generation uint64) (*rolelease.ForwardRead, error) {
	key, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindForward, Generation: generation})
	if err != nil {
		return nil, err
	}
	entry, found, err := e.get(ctx, key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, rolelease.ErrForwardUnread
	}
	read, err := rolelease.ReadForward(key, entry)
	return &read, err
}

func (e *Engine) projects(ctx context.Context, c Caller, project string) ([]string, error) {
	scope := c.Effective.Scope
	switch scope.Scope {
	case native.RoleScopeAll:
		return []string{project}, nil
	case native.RoleScopeNone, native.RoleScopeResults:
		return nil, nil
	case native.RoleScopeNamed, native.RoleScopeConsented:
		return scope.Projects, nil
	case native.RoleScopePerson, native.RoleScopePublic:
		if project == contracts.NoProject || slices.Contains(scope.Projects, project) {
			return []string{project}, nil
		}
		if e.cfg.IsPublicProject == nil {
			return nil, ErrUnavailable
		}
		public, err := e.cfg.IsPublicProject(ctx, project)
		if err != nil {
			return nil, err
		}
		if public {
			return []string{project}, nil
		}
		return nil, nil
	default:
		return nil, ErrUnavailable
	}
}

func (e *Engine) markEvidence(ctx context.Context, session string, decisionFence bool) rolelease.MarkEvidence {
	if e.cfg.Mark == nil {
		return rolelease.MarkEvidence{}
	}
	evidence, err := e.cfg.Mark(ctx, session, decisionFence)
	if err != nil {
		return rolelease.MarkEvidence{}
	}
	return evidence
}

// holderState reads the mark only of a holder that is not live, since each fresh read stores a fence.
func (e *Engine) holderState(ctx context.Context, holder rolelease.Holder, now time.Time) (rolelease.HolderState, rolelease.MarkEvidence, error) {
	state, err := rolelease.HolderStateOf(ctx, holder, e.cfg.Presence, rolelease.MarkEvidence{}, now)
	if err != nil || state == rolelease.HolderLive || e.cfg.Mark == nil {
		return state, rolelease.MarkEvidence{}, err
	}
	mark := e.markEvidence(ctx, holder.Session, true)
	state, err = rolelease.HolderStateOf(ctx, holder, e.cfg.Presence, mark, now)
	return state, mark, err
}

func (e *Engine) markApplicability(ctx context.Context, session, project string) rolelease.MarkApplicability {
	if e.cfg.MarkApplies == nil {
		return rolelease.MarkApplicability{}
	}
	applies, err := e.cfg.MarkApplies(ctx, session, project)
	if err != nil {
		return rolelease.MarkApplicability{}
	}
	return applies
}

func (e *Engine) recordedApplicability(ctx context.Context, session, project string) rolelease.ApplicabilityState {
	answer := e.markApplicability(ctx, session, project)
	if answer.Session != session || answer.Project != project {
		return rolelease.ApplicabilityUnknown
	}
	switch answer.State {
	case rolelease.ApplicabilityIncluded, rolelease.ApplicabilityExcluded:
		return answer.State
	}
	return rolelease.ApplicabilityUnknown
}

type publicAnswer struct {
	project string
	public  bool
}

type publicAnswerKey struct{}

func (e *Engine) seenByHolder(ctx context.Context, session, project string) (rolelease.ApplicabilityState, error) {
	state := e.recordedApplicability(ctx, session, project)
	if state == rolelease.ApplicabilityIncluded || project == contracts.NoProject || e.cfg.IsPublicProject == nil {
		return state, nil
	}
	answer, ok := ctx.Value(publicAnswerKey{}).(publicAnswer)
	if !ok || answer.project != project {
		public, err := e.cfg.IsPublicProject(ctx, project)
		if err != nil {
			return rolelease.ApplicabilityUnknown, err
		}
		answer.public = public
	}
	if answer.public {
		return rolelease.ApplicabilityIncluded, nil
	}
	return state, nil
}

func (e *Engine) moveGate(ctx context.Context, key string) (rolelease.KeyRead, error) {
	store, leader := e.cfg.Store.(interface {
		GetFromLeader(context.Context, string) (rolelease.Entry, error)
	})
	if !leader {
		entry, found, err := e.get(ctx, key)
		return rolelease.KeyRead{Entry: entry, Found: found}, err
	}
	entry, err := store.GetFromLeader(ctx, key)
	if errors.Is(err, rolelease.ErrNotFound) {
		return rolelease.KeyRead{}, nil
	}
	return rolelease.KeyRead{Entry: entry, Found: err == nil}, err
}

// PrepareMove starts the move of a role with no lease. Behind both move gates, one batch closes the
// role's CONTROL head and holds the role for activationID; a repeat under the same id answers the
// value that the first stored. Beginning an operator's move answers ErrUnavailable until
// PublicAnswered; resuming an already-begun move under the same id and a first-use move do not wait
// for it. A refusal and a failed read write nothing.
func (e *Engine) PrepareMove(ctx context.Context, role, activationID string, mover rolelease.Mover) (rolelease.Activating, error) {
	if _, err := rolelease.LeaseKey(1, role); err != nil {
		return rolelease.Activating{}, &RequestError{Status: 400, Message: err.Error()}
	}
	ctx, cancel := e.operation(ctx, time.Second)
	defer cancel()
	started, err := e.serving(ctx)
	if err != nil {
		return rolelease.Activating{}, unavailableError(err)
	}
	body := started.Copy.Body
	rebuiltKey, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindRebuilt, Generation: body.Generation})
	if err != nil {
		return rolelease.Activating{}, err
	}
	for {
		request := rolelease.PrepareRequest{Generation: body.Generation, RecoveryID: body.RecoveryID, Role: role, ActivationID: activationID, Mover: mover, At: e.cfg.Clock.Now()}
		if request.AccountsMoved, err = e.moveGate(ctx, rolelease.AccountsMovedKey); err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		if request.Rebuilt, err = e.moveGate(ctx, rebuiltKey); err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		lease, err := e.leaseRead(ctx, body.Generation, role)
		if err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		if request.Lease, err = lease.Record(); err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		if request.Lease.State == rolelease.RecordAbsent && mover == rolelease.MoverOperator && e.cfg.PublicAnswered != nil && !e.cfg.PublicAnswered() {
			return rolelease.Activating{}, fmt.Errorf("%w: Dispatch has not classified a project since this process started", ErrUnavailable)
		}
		route, err := e.legacyRoute(ctx, body.Generation, role, lease)
		if err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		request.Head = route.Head
		prepared, err := rolelease.DecidePrepare(request)
		if err != nil {
			return rolelease.Activating{}, err
		}
		err = e.mutationApply(ctx, started, lease, prepared.Batch)
		if errors.Is(err, rolelease.ErrConditionFailed) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return rolelease.Activating{}, unavailableError(err)
		}
		return prepared.Activating, nil
	}
}

func sender(c Caller, projects []string) rolelease.VerifiedSender {
	effective := rolelease.VerifiedCaller{Kind: rolelease.CallerKind(c.Effective.Kind), Identity: c.Effective.Identity, Session: c.Effective.Session, Process: c.Effective.Process, Projects: projects}
	if c.Outer.Kind == "listener" && c.Effective.Kind != "listener" {
		return rolelease.VerifiedSender{Caller: rolelease.VerifiedCaller{Kind: rolelease.CallerListener, Identity: c.Outer.Identity}, Delegated: &effective}
	}
	return rolelease.VerifiedSender{Caller: effective}
}

func roleKey(project, role string) (string, error) {
	if _, err := native.RoleMailboxSubject(project, role); err != nil {
		return "", err
	}
	key := contracts.RoleClaimKey(project, role)
	_, err := rolelease.LeaseKey(1, key)
	return key, err
}

func randomID() (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(bytes[:]), nil
}

func admission(read rolelease.Entry) (rolelease.SendRecord, error) {
	if read.Deleted {
		return rolelease.SendRecord{}, rolelease.ErrNotFound
	}
	record, err := rolelease.DecodeAdmissionRecord(read.Key, read.Value)
	if err != nil {
		return rolelease.SendRecord{}, err
	}
	if record.Send == nil {
		return rolelease.SendRecord{}, rolelease.ErrAdmissionReuse
	}
	return *record.Send, nil
}

func openAction(record rolelease.SendRecord) bool {
	return record.Path == rolelease.PathAction && !record.Converted && (record.State == rolelease.SendAccepting || record.State == rolelease.SendUncertain)
}

func unavailable(id string, condition rolelease.SendCondition, legacy bool) native.RoleSendAnswer {
	answer, _ := rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: condition, LegacyRoleRoute: legacy})
	return native.RoleSendAnswer{PublicationID: id, Outcome: string(answer.Outcome), Reason: answer.Reason, RetryAfterMS: answer.RetryAfterMS}
}

func refused(id string, reason rolelease.RefusalReason) native.RoleSendAnswer {
	return native.RoleSendAnswer{PublicationID: id, Outcome: "refused", Reason: string(reason)}
}

func unavailableError(err error) error { return fmt.Errorf("%w: %w", ErrUnavailable, err) }
