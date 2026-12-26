// Package roleservice applies canonical role-lease decisions within one connection-bound serving attempt.
package roleservice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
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

// Config binds existing stores and trusted execution to one serving attempt.
// Legacy returns nil only for confirmed absence. Budget is the shared sender budget's debit;
// a false answer carries its wait, and an error means that the debit is uncertain.
// Execute waits for the listener acknowledgement, not an outcome supplied by that acknowledgement.
// Wake builds the existing wake protocol for a canonical send's pending wake.
// IsPublicProject adds unlisted reach only after an authoritative public answer; nil adds no reach.
type Config struct {
	Attempt          context.Context
	Generation       GenerationDriver
	Store            rolelease.Bucket
	Mailbox          Mailbox
	Notifications    Mailbox
	Presence         rolelease.Presence
	RetryClock       clock.Clock
	Capacity         func(context.Context, string) (int64, error)
	Clock            rolelease.Clock
	Legacy           func(context.Context, string) (*rolelease.HolderSnapshot, error)
	Budget           func(context.Context, string) (bool, time.Duration, error)
	Execute          func(context.Context, native.RoleExecuteRequest) error
	Wake             func(context.Context, rolelease.SendRecord) (string, []byte, error)
	IsPublicProject  func(context.Context, string) (bool, error)
	StoreTimeout     time.Duration
	LegacyRoleRoute  bool
}

// Engine owns no connection and survives no serving-attempt replacement.
type Engine struct {
	cfg Config
	retries *storeRetries
}

// New requires attempt dependencies and creates no durable state; public authority is optional.
func New(cfg Config) (*Engine, error) {
	if cfg.Attempt == nil || cfg.Generation == nil || cfg.Store == nil || cfg.Mailbox == nil || cfg.Notifications == nil || cfg.Presence == nil || cfg.Clock == nil || cfg.Legacy == nil || cfg.Budget == nil || cfg.Execute == nil || cfg.Wake == nil || cfg.StoreTimeout <= 0 {
		return nil, errors.New("roleservice: attempt, generation, stores, presence, clock, legacy reader, sender budget, executor, wake builder and positive store timeout are required")
	}
	if (cfg.RetryClock == nil) != (cfg.Capacity == nil) {
		return nil, errors.New("roleservice: retry clock and capacity reader must be supplied together")
	}
	e := &Engine{cfg: cfg}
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
	return rolelease.LeaseRead{Key: key, Found: found, Entry: entry, Absent: !found}, nil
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
	return record.Path == rolelease.PathAction && !record.Converted() && (record.State == rolelease.SendAccepting || record.State == rolelease.SendUncertain)
}

func unavailable(id string, condition rolelease.SendCondition, legacy bool) native.RoleSendAnswer {
	answer, _ := rolelease.DecideRoleSendAnswer(rolelease.SendSituation{Condition: condition, LegacyRoleRoute: legacy})
	return native.RoleSendAnswer{PublicationID: id, Outcome: string(answer.Outcome), Reason: answer.Reason, RetryAfterMS: answer.RetryAfterMS}
}

func refused(id string, reason rolelease.RefusalReason) native.RoleSendAnswer {
	return native.RoleSendAnswer{PublicationID: id, Outcome: "refused", Reason: string(reason)}
}

func unavailableError(err error) error { return fmt.Errorf("%w: %w", ErrUnavailable, err) }
