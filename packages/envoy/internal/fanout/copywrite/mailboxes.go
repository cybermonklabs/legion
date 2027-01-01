package copywrite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Mailboxes reads single entries of the session mailboxes at their stream's leader. An answer that names
// another number or session than the one asked for counts as no answer (unanswered.Is). Each read takes the
// connection that its handle has then, so a closed one counts as no answer too: the handle's next one can give it.
type Mailboxes struct {
	js     jetstream.JetStream
	stream string
	limit  time.Duration
}

// NewMailboxes reads stream through js; each request ends at limit.
func NewMailboxes(js jetstream.JetStream, stream string, limit time.Duration) (Mailboxes, error) {
	m := Mailboxes{js: js, stream: stream, limit: limit}
	_, err := m.reads()
	return m, err
}

func (m Mailboxes) reads() (nats.JetStreamContext, error) {
	return bus.JetStreamOn(m.js.Conn(), nats.APIPrefix(m.js.Options().APIPrefix))
}

// At reads the entry at seq. Its error is nats.ErrMsgNotFound only where the leader's state holds no entry
// there, and bus.ErrUnreadableSubject where the leader holds one that two reads did not find.
func (m Mailboxes) At(ctx context.Context, seq uint64) (*nats.RawStreamMsg, error) {
	return m.read(ctx, fmt.Sprintf("entry %d", seq), func(ctx context.Context, reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetMsg(m.stream, seq, nats.Context(ctx))
	}, func(found *nats.RawStreamMsg) bool { return found.Sequence == seq }, func(leader bus.JetStreamAPI) (bool, error) {
		return bus.HoldsSequence(ctx, leader, m.stream, seq)
	})
}

// Newest reads a session's newest entry, with the errors of At: the leader's list of the session's subjects
// says whether there is one.
func (m Mailboxes) Newest(ctx context.Context, session string) (*nats.RawStreamMsg, error) {
	return m.read(ctx, "the newest entry of "+session, func(ctx context.Context, reads nats.JetStreamContext) (*nats.RawStreamMsg, error) {
		return reads.GetLastMsg(m.stream, mailbox(session)+"*", nats.Context(ctx))
	}, func(found *nats.RawStreamMsg) bool { return inMailbox(found, session) }, func(leader bus.JetStreamAPI) (bool, error) {
		subjects, err := bus.ListSubjects(ctx, leader, m.stream, mailbox(session)+"*")
		return len(subjects) > 0, err
	})
}

func (m Mailboxes) read(ctx context.Context, what string, get func(context.Context, nats.JetStreamContext) (*nats.RawStreamMsg, error), asked func(*nats.RawStreamMsg) bool, holds func(bus.JetStreamAPI) (bool, error)) (*nats.RawStreamMsg, error) {
	for again := false; ; again = true {
		reads, err := m.reads()
		if err != nil {
			return nil, err
		}
		found, err := unanswered.Ask(ctx, m.limit, func(ctx context.Context) (*nats.RawStreamMsg, error) { return get(ctx, reads) })
		if errors.Is(err, nats.ErrConnectionClosed) {
			return nil, fmt.Errorf("the connection closed before the read of %s was answered: %w", what, nats.ErrDisconnected)
		}
		if err == nil && !asked(found) {
			return nil, fmt.Errorf("%w: the read of %s was answered with entry %d on %s", bus.ErrOtherAnswer, what, found.Sequence, found.Subject)
		}
		if !bus.LeaderReturnedNoMessage(err) {
			return found, err
		}
		held, stateErr := holds(bus.JetStreamAPI{Requests: limited{ctx: ctx, limit: m.limit, to: m.js.Conn()}, Prefix: m.js.Options().APIPrefix})
		switch {
		case stateErr != nil:
			return nil, stateErr
		case !held:
			return nil, nats.ErrMsgNotFound
		case again:
			return nil, fmt.Errorf("copywrite: the server holds %s and cannot read it: %w", what, bus.ErrUnreadableSubject)
		}
	}
}

type limited struct {
	ctx   context.Context
	limit time.Duration
	to    bus.Requester
}

func (l limited) RequestWithContext(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
	return unanswered.Ask(l.ctx, l.limit, func(ctx context.Context) (*nats.Msg, error) { return l.to.RequestWithContext(ctx, subject, data) })
}

func mailbox(session string) string { return native.SessionMailboxPrefix + session + "." }

func inMailbox(raw *nats.RawStreamMsg, session string) bool {
	context, ok := strings.CutPrefix(raw.Subject, mailbox(session))
	return ok && !strings.Contains(context, ".")
}
