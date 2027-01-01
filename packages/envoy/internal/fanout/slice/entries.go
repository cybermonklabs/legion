package slice

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/copywrite"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	mailReads    = 16
	missingTries = 20
	missingWait  = 100 * time.Millisecond
)

type entries struct {
	js    jetstream.JetStream
	mail  copywrite.Mailboxes
	slice int
	found func()

	mu      sync.Mutex
	missing map[uint64]bool
}

func newEntries(js jetstream.JetStream, slice int) (*entries, error) {
	mail, err := copywrite.NewMailboxes(js, native.MailboxStream, js.Options().DefaultTimeout)
	return &entries{js: js, mail: mail, slice: slice, missing: make(map[uint64]bool)}, err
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

func (e *entries) goOnFrom(taken *entries, found func()) int {
	e.found = found
	if taken != nil {
		e.missing = taken.missing
	}
	return len(e.missing)
}

func (e *entries) judgeMissing(ctx context.Context, seqs []uint64) error {
	store, err := storeOf(ctx, e.js, native.MailboxStream)
	if err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, seq := range seqs {
		if seq < store.first || e.missing[seq] {
			continue
		}
		e.missing[seq] = true
		slog.ErrorContext(ctx, "fanout: the mailboxes' leader gives out no entry at a number between its first and its last, so a copy is missing", "slice", e.slice, "copy", seq)
		if e.found != nil {
			e.found()
		}
	}
	return nil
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
			ctx, cancel := context.WithTimeout(at, requestTimeout)
			defer cancel()
			raw, err := e.mail.At(ctx, seq)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				take(raw)
			case notGiven(err):
				missing = append(missing, seq)
			default:
				return err
			}
			return nil
		})
	}
	err = gets.Wait()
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
		store, stateErr := storeOf(ctx, e.js, native.MailboxStream)
		if err = stateErr; err == nil && seq >= store.first {
			err = e.again(ctx, missing, take)
		}
	}
	if err == nil && found == nil {
		err = nats.ErrMsgNotFound
	}
	return found, err
}

func (e *entries) floor(ctx context.Context, newest *nats.RawStreamMsg, read map[uint64]*nats.RawStreamMsg) (floor *copywrite.Result, gaps []copywrite.Result, err error) {
	var unread error
	floor, gaps, err = copywrite.Floor(newest, func(seq uint64) (*nats.RawStreamMsg, error) {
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
		return nil, nil, nil
	}
	return floor, gaps, err
}

func (e *entries) newest(ctx context.Context, session string) (*nats.RawStreamMsg, error) {
	for try := 1; ; try++ {
		raw, err := e.mail.Newest(ctx, session)
		if !errors.Is(err, bus.ErrUnreadableSubject) {
			return raw, err
		}
		if try == missingTries {
			slog.ErrorContext(ctx, "fanout: the mailboxes' leader does not give out a session's newest entry, so a copy is missing", "slice", e.slice, "session", session)
			return nil, nats.ErrMsgNotFound
		}
		if err := pause(ctx, missingWait); err != nil {
			return nil, err
		}
	}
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
