package slice

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/copywrite"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	mailReads    = 16
	missingTries = 20
	missingWait  = 100 * time.Millisecond
)

var errDamaged = damagedError{}

// damagedError counts as nats.ErrMsgNotFound and wraps nothing: the NATS client takes its own error for each one that
// holds an error of the same code, so an entry that has ended would count as damaged.
type damagedError struct{}

func (damagedError) Error() string {
	return "slice: an entry of a mailbox stands and nobody can read it"
}

func (damagedError) Is(target error) bool { return target == nats.ErrMsgNotFound }

type entries struct {
	js    jetstream.JetStream
	mail  copywrite.Mailboxes
	slice int
	step  time.Duration
	found func(seq uint64)

	mu      sync.Mutex
	missing map[uint64]bool
	stands  map[uint64]bool
}

func newEntries(js jetstream.JetStream, slice int) (*entries, error) {
	mail, err := copywrite.NewMailboxes(js, native.MailboxStream, js.Options().DefaultTimeout)
	return &entries{js: js, mail: mail, slice: slice, step: requestTimeout, missing: make(map[uint64]bool), stands: make(map[uint64]bool)}, err
}

func notGiven(err error) bool {
	return errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, bus.ErrUnreadableSubject)
}

func numbers(first, last uint64) iter.Seq[uint64] {
	return func(yield func(uint64) bool) {
		for seq := first; seq <= last && yield(seq); seq++ {
		}
	}
}

func (e *entries) isMissing(seq uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.missing[seq]
}

func (e *entries) goOnFrom(taken *entries, found func(seq uint64)) {
	e.found = found
	if taken != nil {
		e.missing, e.stands = taken.missing, taken.stands
	}
	for seq := range e.missing {
		found(seq)
	}
}

func (e *entries) judgeMissing(ctx context.Context, seqs []uint64) error {
	store, err := e.store(ctx)
	if err != nil {
		return err
	}
	for _, seq := range seqs {
		switch {
		case seq > store.last:
			return fmt.Errorf("slice: the mailboxes' leader ends at %d, and %d was stored", store.last, seq)
		case seq >= store.first:
			e.judgedMissing(ctx, seq, nil)
		}
	}
	return nil
}

func (e *entries) store(ctx context.Context) (storeInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, e.step)
	defer cancel()
	return storeOf(ctx, e.js, native.MailboxStream)
}

func (e *entries) judgedMissing(ctx context.Context, seq uint64, broken error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stands[seq] = e.stands[seq] || broken != nil
	if e.missing[seq] {
		return
	}
	e.missing[seq] = true
	if broken != nil {
		slog.ErrorContext(ctx, "fanout: a stored copy is not readable", "slice", e.slice, "copy", seq, "error", broken)
	} else {
		slog.ErrorContext(ctx, "fanout: the mailboxes' leader gives out no entry at a number between its first and its last, so a copy is missing", "slice", e.slice, "copy", seq)
	}
	if e.found != nil {
		e.found(seq)
	}
}

func (e *entries) isDamaged(seq uint64) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.stands[seq]
}

func (e *entries) listed(seq uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stands[seq] = true
}

func (e *entries) givenOut(seq uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.missing[seq] {
		delete(e.stands, seq)
	}
}

func (e *entries) once(ctx context.Context, seqs iter.Seq[uint64], take func(*nats.RawStreamMsg)) (missing []uint64, err error) {
	var mu sync.Mutex
	gets, at := errgroup.WithContext(ctx)
	gets.SetLimit(mailReads)
	for seq := range seqs {
		if at.Err() != nil {
			break
		}
		if e.isMissing(seq) {
			continue
		}
		gets.Go(func() error {
			ctx, cancel := context.WithTimeout(at, e.step)
			defer cancel()
			raw, err := e.mail.At(ctx, seq)
			if errors.Is(err, bus.ErrUnreadableSubject) {
				e.listed(seq)
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				e.givenOut(seq)
				take(raw)
			case notGiven(err):
				missing = append(missing, seq)
			default:
				return err
			}
			return nil
		})
	}
	if err = gets.Wait(); err == nil {
		err = ctx.Err()
	}
	slices.Sort(missing)
	return missing, err
}

func (e *entries) again(ctx context.Context, missing []uint64, take func(*nats.RawStreamMsg)) error {
	for try := 1; len(missing) > 0; try++ {
		if try == missingTries {
			return e.judgeMissing(ctx, missing)
		}
		err := pause(ctx, missingWait)
		if err == nil {
			missing, err = e.once(ctx, slices.Values(missing), take)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (e *entries) at(ctx context.Context, seq uint64) (*nats.RawStreamMsg, error) {
	var found *nats.RawStreamMsg
	take := func(raw *nats.RawStreamMsg) { found = raw }
	missing, err := e.once(ctx, numbers(seq, seq), take)
	if err == nil && len(missing) > 0 {
		store, stateErr := e.store(ctx)
		if err = stateErr; err == nil && seq >= store.first {
			err = e.again(ctx, missing, take)
		}
	}
	switch {
	case err != nil:
		return nil, err
	case found != nil && e.parses(ctx, found):
		return found, nil
	case e.isDamaged(seq):
		return nil, errDamaged
	}
	return nil, nats.ErrMsgNotFound
}

func (e *entries) floor(ctx context.Context, newest *nats.RawStreamMsg, read map[uint64]*nats.RawStreamMsg) (floor *copywrite.Result, err error) {
	var unread error
	floor, err = copywrite.Floor(newest, func(seq uint64) (*nats.RawStreamMsg, error) {
		if entry := read[seq]; entry != nil {
			return entry, nil
		}
		entry, err := e.at(ctx, seq)
		if !errors.Is(err, nats.ErrMsgNotFound) {
			unread = err
		}
		return entry, err
	})
	if err != nil && unread == nil {
		slog.ErrorContext(ctx, "fanout: an entry of a mailbox cannot be decoded, so nothing under it counts as served", "slice", e.slice, "below", newest.Sequence, "error", err)
		return nil, nil
	}
	return floor, err
}

func (e *entries) newest(ctx context.Context, session string) (*nats.RawStreamMsg, error) {
	for try := 1; ; try++ {
		raw, err := e.mail.Newest(ctx, session)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			return raw, err
		}
		if try == missingTries {
			slog.ErrorContext(ctx, "fanout: the mailboxes' leader lists a session's newest entry and does not give it out, so it is damaged", "slice", e.slice, "session", session)
			return nil, err
		}
		if err := pause(ctx, missingWait); err != nil {
			return nil, err
		}
	}
}

func (e *entries) newestOf(ctx context.Context, session string, seqs []uint64) (*nats.RawStreamMsg, error) {
	slices.Sort(seqs)
	for _, seq := range slices.Backward(slices.Compact(seqs)) {
		if seq == 0 {
			break
		}
		raw, err := e.at(ctx, seq)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if name, ok := mailboxSession(raw.Subject); !ok || name != session {
			continue
		}
		return raw, nil
	}
	return nil, nats.ErrMsgNotFound
}

func (e *entries) parses(ctx context.Context, raw *nats.RawStreamMsg) bool {
	_, err := resultOf(raw)
	if err != nil {
		e.judgedMissing(ctx, raw.Sequence, err)
	}
	return err == nil
}

func (e *entries) sessions(ctx context.Context) ([]string, error) {
	api := bus.JetStreamAPI{Requests: e.js.Conn(), Prefix: e.js.Options().APIPrefix}
	subjects, err := bus.ListSubjects(ctx, api, native.MailboxStream, native.SessionMailboxPrefix+">")
	if err != nil {
		return nil, err
	}
	var sessions []string
	for _, subject := range subjects {
		if name, ok := mailboxSession(subject); ok && !slices.Contains(sessions[max(0, len(sessions)-1):], name) {
			sessions = append(sessions, name)
		}
	}
	return sessions, nil
}
