// Package roleturn fences legacy role payload steps against later writers and role activation.
package roleturn

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrLeased means that the leader found a prepared or active role lease.
var ErrLeased = errors.New("roleturn: the role has an activating or active lease")

// ErrNoStamp is a ReadLease answer: the leader holds no generation stamp, so no generation names the
// lease to read.
var ErrNoStamp = errors.New("roleturn: the lease bucket has no generation stamp")

// ErrReleaseFailed wraps a non-conflict error returned while releasing a turn after its step succeeded.
var ErrReleaseFailed = errors.New("roleturn: failed to release role turn")

// Mailbox reads the stream leader and publishes conditional fence and payload messages.
type Mailbox interface {
	Last(context.Context, string) (rolelease.MailboxCopy, error)
	Publish(context.Context, rolelease.Publish) (rolelease.Published, error)
}

// Runner acquires short role turns. ReadLease must read the role's lease in the serving generation at
// the leader, and return that read with what qualifies it: a read that is of another role, or that
// confirms neither a value nor an absence, refuses the turn. Where the leader holds no stamp it answers
// ErrNoStamp, and ListBeforeStamp lists the lease bucket for the role's rolelease.BeforeStampFilters:
// only a whole and empty listing shows that no generation ever began. A nil ListBeforeStamp refuses
// that turn.
type Runner struct {
	Mailbox         Mailbox
	ReadLease       func(context.Context, string) (rolelease.LeaseRead, error)
	ListBeforeStamp func(context.Context, string) (rolelease.Listing, error)
	Writer          string
	Duration        time.Duration
}

// FenceSubject is the listener-own fence lane of role.
func FenceSubject(role string) string { return bus.KeptTopicPrefix + "fence." + role }

// BindingSubject is the listener-own binding lane of a publication digest.
func BindingSubject(digest string) string { return bus.KeptTopicPrefix + "binding." + digest }

// Turn is one acknowledged fence sequence. Its sequence, not its local deadline, fences payload writes.
type Turn struct {
	Sequence uint64
	subject  string
	writer   string
	mailbox  Mailbox
}

// Acquire reads the fence before the lease on every acquisition attempt.
func (r Runner) Acquire(ctx context.Context, role string) (*Turn, error) {
	if r.Mailbox == nil || r.ReadLease == nil || r.Writer == "" || r.Duration <= 0 || r.Duration%time.Millisecond != 0 {
		return nil, errors.New("roleturn: mailbox, leader lease reader, writer and whole-millisecond duration are required")
	}
	if role == "" || strings.ContainsAny(role, " \t\r\n*>") || strings.HasPrefix(role, ".") || strings.HasSuffix(role, ".") || strings.Contains(role, "..") {
		return nil, fmt.Errorf("roleturn: %q is no role", role)
	}
	subject := FenceSubject(role)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		last, err := r.Mailbox.Last(ctx, subject)
		read := rolelease.FenceRead{Subject: subject}
		switch {
		case errors.Is(err, rolelease.ErrNotFound):
		case err != nil:
			return nil, err
		default:
			turn, err := rolelease.DecodeRoleTurn(last.Body)
			if err != nil {
				return nil, err
			}
			read = rolelease.FenceRead{Subject: last.Subject, Sequence: last.Sequence, Message: &turn, StoredAt: last.StoredAt}
		}
		decision, err := r.decide(ctx, role, read)
		if err != nil {
			return nil, err
		}
		if !decision.Admit {
			if read.Message != nil && read.Message.Kind == rolelease.TurnCommit {
				return nil, ErrLeased
			}
			if err := backoff(ctx); err != nil {
				return nil, err
			}
			continue
		}
		p, err := rolelease.RoleTurnWrite(subject, rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: r.Writer, Duration: r.Duration}, decision.ExpectLastSequence)
		if err != nil {
			return nil, err
		}
		ack, err := r.Mailbox.Publish(ctx, p)
		if bus.IsCASConflict(err) || errors.Is(err, rolelease.ErrConditionFailed) {
			if err := backoff(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		if ack.Duplicate || ack.Sequence == 0 {
			return nil, errors.New("roleturn: the turn has no fresh stored sequence")
		}
		return &Turn{Sequence: ack.Sequence, subject: subject, writer: r.Writer, mailbox: r.Mailbox}, nil
	}
}

func (r Runner) decide(ctx context.Context, role string, read rolelease.FenceRead) (rolelease.TurnDecision, error) {
	lease, err := r.ReadLease(ctx, role)
	if errors.Is(err, ErrNoStamp) && r.ListBeforeStamp != nil {
		return r.decideBeforeStamp(ctx, role, read)
	}
	if err != nil {
		return rolelease.TurnDecision{}, err
	}
	held, err := lease.Record()
	if err != nil {
		return rolelease.TurnDecision{}, err
	}
	key, err := rolelease.ParseKey(lease.Key)
	if err != nil {
		return rolelease.TurnDecision{}, err
	}
	if key.Role != role || read.Subject != FenceSubject(role) {
		return rolelease.TurnDecision{}, fmt.Errorf("roleturn: the reads of %q and %q are not both of role %s", read.Subject, lease.Key, role)
	}
	if held.State != rolelease.RecordAbsent {
		return rolelease.TurnDecision{}, ErrLeased
	}
	return rolelease.DecideTurn(read, lease, time.Now()), nil
}

func (r Runner) decideBeforeStamp(ctx context.Context, role string, read rolelease.FenceRead) (rolelease.TurnDecision, error) {
	keys, err := r.ListBeforeStamp(ctx, role)
	if err != nil {
		return rolelease.TurnDecision{}, err
	}
	stamped := slices.ContainsFunc(keys.Entries, func(e rolelease.Entry) bool { return e.Key == rolelease.StampKey })
	if len(keys.Entries) > 0 && !stamped && keys.LastSequence >= keys.Tail {
		return rolelease.TurnDecision{}, fmt.Errorf("%w, and it holds %s", ErrNoStamp, keys.Entries[0].Key)
	}
	return rolelease.DecideTurnBeforeStamp(read, keys, time.Now()), nil
}

func backoff(ctx context.Context) error {
	t := time.NewTimer(time.Duration(10+rand.IntN(41)) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Headers replaces any caller-supplied sequence conditions with this turn's cross-subject fence.
func (t *Turn) Headers(headers native.Headers) native.Headers {
	out := make(native.Headers, 0, len(headers)+2)
	for _, h := range headers {
		if !strings.EqualFold(h.Name, native.HeaderNatsExpectedLastSubjectSequence) &&
			!strings.EqualFold(h.Name, native.HeaderNatsExpectedLastSubjectSequenceSubject) {
			out = append(out, h)
		}
	}
	return append(out,
		native.HeaderField{Name: native.HeaderNatsExpectedLastSubjectSequenceSubject, Value: t.subject},
		native.HeaderField{Name: native.HeaderNatsExpectedLastSubjectSequence, Value: strconv.FormatUint(t.Sequence, 10)},
	)
}

// Publish stores a payload only while this turn remains the last fence message.
func (t *Turn) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	p.Headers = t.Headers(p.Headers)
	p.ExpectLastSubjectSequence = nil
	return t.mailbox.Publish(ctx, p)
}

// Release ends this turn only if no later writer or move has replaced it.
func (t *Turn) Release(ctx context.Context) error {
	p, err := rolelease.RoleTurnWrite(t.subject, rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: t.writer, Releases: t.Sequence}, t.Sequence)
	if err != nil {
		return err
	}
	_, err = t.mailbox.Publish(ctx, p)
	return err
}

// Run acquires and releases one turn around one payload step on the caller's context.
// If step fails, its error is returned. If step succeeds and Release fails with a non-CAS error,
// the error is returned wrapped in ErrReleaseFailed.
func (r Runner) Run(ctx context.Context, role string, step func(context.Context, *Turn) error) error {
	turn, err := r.Acquire(ctx, role)
	if err != nil {
		return err
	}
	err = step(ctx, turn)
	releaseErr := turn.Release(ctx)
	if err != nil {
		return err
	}
	if releaseErr != nil && !bus.IsCASConflict(releaseErr) && !errors.Is(releaseErr, rolelease.ErrConditionFailed) {
		return fmt.Errorf("%w: %w", ErrReleaseFailed, releaseErr)
	}
	return nil
}
