package programcalls

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	inProcessPause = 50 * time.Millisecond
	fullPause      = 300 * time.Millisecond
)

var (
	errStoredCopyUnread        = errors.New("no stored copy read")
	errStoredCopyRefused       = fmt.Errorf("%w: the listener refuses the copy", errStoredCopyUnread)
	errEarlierAttemptInProcess = errors.New("the request ended while an earlier publish under its message id was still in process")
)

type finishedBodyError struct{ size int64 }

func (e *finishedBodyError) Error() string {
	return fmt.Sprintf("%s: a message whose finished body in JSON is %d bytes, past the %d bytes a message may hold", bus.ErrTooLarge, e.size, copyrules.MaxFinishedBody)
}

func (e *finishedBodyError) Unwrap() error { return bus.ErrTooLarge }

func (f *Front) finishedBodyTooLarge(item contracts.Envelope) error {
	if !f.finishedBodyLimit {
		return nil
	}
	size, tooLarge, err := copyrules.FinishedBody(item)
	if err != nil || !tooLarge {
		return err
	}
	return &finishedBodyError{size: size}
}

func (f *Front) tooLarge(item contracts.Envelope, msgID string) error {
	if err := f.client.FirstCopyTooLarge(item, msgID, bus.Keep{}); err != nil {
		return err
	}
	return f.finishedBodyTooLarge(item)
}

type mayBeOwnUnread struct{ error }

func (e mayBeOwnUnread) Unwrap() []error { return []error{e.error, bus.ErrUnacknowledged} }

// onceTaken repeats publish, under one message id, while the stream is full or still works on an earlier
// publish under that id.
func (f *Front) onceTaken(ctx context.Context, publish func() (bus.StoredAck, error)) (bus.StoredAck, error) {
	var waited error
	ownSend := false
	for {
		ack, err := publish()
		ownSend = ownSend || mayHaveStored(err)
		full := bus.IsStreamFull(err)
		if full || errors.Is(err, bus.ErrDuplicateInProcess) {
			waited = err
			pause := inProcessPause
			if full {
				pause = fullPause
			}
			if err = f.clock.Sleep(ctx, pause); err == nil {
				continue
			}
		}
		switch {
		case waited == nil:
			return ack, err
		case err == nil:
			ack.Resent = ack.Resent || ownSend
			return ack, nil
		}
		ended := ctx.Err()
		switch {
		case !bus.IsStreamFull(waited):
			if ended != nil && !errors.Is(err, ended) {
				err = fmt.Errorf("%w: %w", ended, err)
			}
			err = fmt.Errorf("%w: %w (after %w)", errEarlierAttemptInProcess, err, waited)
		case ended != nil && errors.Is(err, ended) && !mayHaveStored(err):
			err = waited
		}
		if ownSend && !mayHaveStored(err) {
			err = fmt.Errorf("%w: %w", bus.ErrUnacknowledged, err)
		}
		return bus.StoredAck{}, err
	}
}

// store publishes item, and says whether the log already held a message under its id. Then it answers with
// what the sender may read of that one.
func (c *call) store(ctx context.Context, rec *record, sender requestSender, item *contracts.Envelope,
	publish func() (bus.StoredAck, error), copyAt func(seq uint64) (contracts.Envelope, error)) (duplicate bool, err error) {
	ack, err := c.onceTaken(ctx, publish)
	rec.charge.published(ack, err)
	rec.wrote = !neverLeft(err)
	if err != nil || !ack.Duplicate {
		return false, err
	}
	held, err := copyAt(ack.Sequence)
	if err != nil {
		if ack.Resent {
			err = mayBeOwnUnread{err}
		}
		return false, err
	}
	return c.answerStored(ctx, rec, sender, item, held), nil
}

func (c *call) answerStored(ctx context.Context, rec *record, sender requestSender, item *contracts.Envelope, held contracts.Envelope) (duplicate bool) {
	duplicate = held.EventID != item.EventID
	rec.source, rec.sourceSession, rec.held = item.Source, item.SourceSession, held.EventID
	*item = c.ofStored(ctx, sender, held, *item)
	return duplicate
}

// requestSender is who a request proves that it comes from, for the question whether a stored message is that
// sender's own.
type requestSender struct {
	item          contracts.Envelope
	tokenSession  string
	proven        bool
	daemon        bool
	readsKeyTaken bool
}

func (c *call) senderOf(r *http.Request, item contracts.Envelope) requestSender {
	return requestSender{
		item: item, tokenSession: c.caller.Token.Session, proven: c.caller.Broker, daemon: c.caller.Daemon, readsKeyTaken: readsKeyTaken(r),
	}
}

func readsKeyTaken(r *http.Request) bool {
	for _, value := range r.Header.Values(listenerwire.ReadsHeader) {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), listenerwire.ReadsKeyTaken) {
				return true
			}
		}
	}
	return false
}

func (s requestSender) sent(held contracts.Envelope) bool {
	if s.daemon {
		own := held.SourceSession == s.tokenSession || contracts.IsLegionDaemonKey(s.item.DedupeKey) && namesNoOtherSender(held, s.tokenSession)
		return own && sameSend(s.item, held)
	}
	return held.SourceSession != "" && held.Source == s.item.Source && held.SourceSession == s.item.SourceSession &&
		(!s.proven || held.SourceSession == s.tokenSession)
}

func namesNoOtherSender(held contracts.Envelope, session string) bool {
	return held.SourceSession == "" && (held.Sender == nil || held.Sender.SessionID == "" || held.Sender.SessionID == session)
}

func sameSend(item, held contracts.Envelope) bool {
	return held.Source == item.Source &&
		held.PayloadSummary == item.PayloadSummary && held.Payload == item.Payload &&
		held.InReplyTo == item.InReplyTo && held.Supersedes == item.Supersedes &&
		held.Urgency == item.Urgency && held.ExpectsReply == item.ExpectsReply
}

// ofStored is what the sender of asked may read of held, which the log holds under the same id. Another
// sender's text never comes back: that sender hears at most that the key is taken.
func (c *call) ofStored(ctx context.Context, sender requestSender, held, asked contracts.Envelope) contracts.Envelope {
	own := sender.sent(held)
	switch {
	case held.EventID == sender.item.EventID, own && c.sees(ctx, held.SourceSession) && c.hold.publishRefusal(held.Topic) == nil:
		return c.shownEnvelope(ctx, held)
	case own && held.Topic == asked.Topic && held.PayloadSummary == asked.PayloadSummary && held.Payload == asked.Payload:
		return c.shownEnvelope(ctx, storedAs(asked, held))
	case sender.readsKeyTaken:
		return storedAs(contracts.Envelope{Topic: asked.Topic, DedupeKey: held.DedupeKey}, held)
	}
	return c.shownEnvelope(ctx, asked)
}

func storedAs(item, held contracts.Envelope) contracts.Envelope {
	item.EventID, item.IssuedAt, item.ExpiresAt, item.KeptAt, item.ExpectsReply = held.EventID, held.IssuedAt, held.ExpiresAt, held.KeptAt, held.ExpectsReply
	return item
}

func (c *call) shownEnvelope(ctx context.Context, item contracts.Envelope) contracts.Envelope {
	if item.Sender == nil {
		return item
	}
	sender := contracts.EnvelopeSender{SessionID: item.Sender.SessionID}
	if c.sees(ctx, sender.SessionID) {
		sender = *item.Sender
		if held, err := c.hold.shownRoles(sender.Roles); err != nil || len(held) == 0 {
			sender.Roles = nil
		} else {
			sender.Roles = held
		}
	}
	item.Sender = &sender
	return item
}

func (c *call) copyOn(ctx context.Context, subject, dedupeKey string, seq uint64) (contracts.Envelope, error) {
	if session := contracts.SubjectSession(subject); session != "" {
		return c.keyedCopy(ctx, session, dedupeKey, seq)
	}
	if seq == 0 {
		return contracts.Envelope{}, fmt.Errorf("%w: the stream's duplicate verdict on %s named no number", errStoredCopyUnread, subject)
	}
	stored, err := c.client.StoredMessageAt(ctx, subject, seq)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: read number %d of %s: %w", errStoredCopyUnread, seq, subject, err)
	}
	if stored.Subject != subject {
		return contracts.Envelope{}, fmt.Errorf("%w: the message at number %d is on another subject than %s", errStoredCopyRefused, seq, subject)
	}
	return decodeCopy(stored, dedupeKey)
}

// keyedCopy reads the copy for session at seq. Dispatch stores a copy for a session on a form of its own,
// under the same ids, so a repeat can find either.
func (c *call) keyedCopy(ctx context.Context, session, dedupeKey string, seq uint64) (contracts.Envelope, error) {
	if seq == 0 {
		return contracts.Envelope{}, fmt.Errorf("%w: the stream's duplicate verdict on a copy for session %s named no number", errStoredCopyUnread, session)
	}
	agent := contracts.LegacyAgentSubject(session)
	stored, err := c.client.StoredCopyAt(bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, session), seq, agent, native.DispatchAgentPrefix+"*."+session)
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: read number %d for session %s: %w", errStoredCopyUnread, seq, session, err)
	}
	if stored.Subject != agent && !contracts.DispatchFormFor(stored.Subject, session) {
		return contracts.Envelope{}, fmt.Errorf("%w: the stream holds no copy for session %s at number %d", errStoredCopyRefused, session, seq)
	}
	return decodeCopy(stored, dedupeKey)
}

func decodeCopy(stored bus.StoredMessage, dedupeKey string) (contracts.Envelope, error) {
	frame, why := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if why != "" {
		return contracts.Envelope{}, fmt.Errorf("%w: number %d: %s", errStoredCopyRefused, stored.Sequence, why)
	}
	held, err := roleframe.DecodeEnvelope(frame.Data())
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: decode number %d: %v", errStoredCopyRefused, stored.Sequence, err)
	}
	if held.DedupeKey != dedupeKey {
		return contracts.Envelope{}, fmt.Errorf("%w: number %d holds another key than %q", errStoredCopyRefused, stored.Sequence, dedupeKey)
	}
	return held, nil
}

type keyedRepeat struct {
	held   contracts.Envelope
	unread error
}

// repeatOf finds the message that the log already holds under the id of a keyed send, or nil. It asks before
// the send is judged, so that a repeat gets the answer of its first try although the session ended since.
func (c *call) repeatOf(ctx context.Context, item contracts.Envelope, session, msgID string) (*keyedRepeat, error) {
	lane := bus.ExceptionTopicPrefix + item.Topic
	if c.client.UndeployedRefusal(ctx, lane) != nil {
		c.laneTold.Do(func() {
			c.logger.Warn("listener looks up no keyed send, since the deployed stream does not capture the lane of the lookup", slog.String("lane", lane))
		})
		return nil, nil
	}
	ack, err := c.onceTaken(ctx, func() (bus.StoredAck, error) {
		seq, found, err := c.client.StoredUnderID(ctx, lane, msgID)
		return bus.StoredAck{Sequence: seq, Duplicate: found}, err
	})
	if err != nil {
		return nil, fmt.Errorf("the keyed send lookup failed: %w", err)
	}
	if !ack.Duplicate {
		return nil, nil
	}
	held, err := c.keyedCopy(ctx, session, item.DedupeKey, ack.Sequence)
	return &keyedRepeat{held: held, unread: err}, nil
}
