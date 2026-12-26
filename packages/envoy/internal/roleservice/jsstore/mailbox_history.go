package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// MailboxHistory contains every retained copy of Subject, certified by matching leader
// subject counts, stream creation times and stream-wide LastSequence bounds around the read.
// TailSequence is the last retained copy on Subject, or zero when SubjectCount is zero.
// It is storage evidence, not permission to advance a lease or delete any copy.
type MailboxHistory struct {
	StreamID     string
	Created      time.Time
	Subject      string
	LastSequence uint64
	TailSequence uint64
	SubjectCount uint64
	Copies       []rolelease.MailboxCopy
}

var errMailboxHistoryChanged = errors.New("jsstore: whole-subject mailbox evidence is inconsistent")

// History reads one literal subject whole through the leader on the captured connection.
// Changed or inconsistent evidence discards the read and retries it once without waiting.
// Any error returns a zero history; neither a short page nor a partial read proves completeness.
func (m *Mailbox) History(ctx context.Context, subject string) (MailboxHistory, error) {
	if err := literal(subject); err != nil {
		return MailboxHistory{}, err
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return MailboxHistory{}, err
	}
	defer done()
	for range 2 {
		var history MailboxHistory
		history, err = m.readHistory(ctx, subject)
		if err == nil {
			return history, nil
		}
		if !errors.Is(err, errMailboxHistoryChanged) {
			return MailboxHistory{}, err
		}
	}
	return MailboxHistory{}, fmt.Errorf("jsstore: subject %s could not be certified after two reads: %w", subject, err)
}

func (m *Mailbox) historyEvidence(ctx context.Context, subject string) (MailboxHistory, error) {
	page, err := m.connection.info(ctx, m.stream, subject, 0)
	if err != nil {
		return MailboxHistory{}, err
	}
	id := page.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" || id != m.streamID || page.Created.IsZero() || page.State.LastSeq > native.JSONSequenceMax ||
		page.Offset != 0 || page.Total != len(page.State.Subjects) || page.Total > 1 {
		return MailboxHistory{}, fmt.Errorf("%w: stream %s identity, creation, tail or subject page", errMailboxHistoryChanged, m.stream)
	}
	count := uint64(0)
	for listed, copies := range page.State.Subjects {
		if listed != subject || copies == 0 || copies > page.State.LastSeq {
			return MailboxHistory{}, fmt.Errorf("%w: invalid count for subject %s", errMailboxHistoryChanged, listed)
		}
		count = copies
	}
	return MailboxHistory{
		StreamID: id, Created: page.Created, Subject: subject,
		LastSequence: page.State.LastSeq, SubjectCount: count,
	}, nil
}

func (m *Mailbox) readHistory(ctx context.Context, subject string) (MailboxHistory, error) {
	before, err := m.historyEvidence(ctx, subject)
	if err != nil {
		return MailboxHistory{}, err
	}
	var copies []rolelease.MailboxCopy
	var after uint64
	var inconsistent error
	for after < before.LastSequence {
		msg, err := m.connection.get(ctx, m.stream, getRequest{Sequence: after + 1, Next: subject})
		if errors.Is(err, rolelease.ErrNotFound) {
			break
		}
		if err != nil {
			return MailboxHistory{}, err
		}
		if msg.Subject != subject || msg.Sequence <= after || msg.Sequence > before.LastSequence {
			inconsistent = fmt.Errorf("%w: next_by_subj answered %s at %d after %d through %d", errMailboxHistoryChanged,
				msg.Subject, msg.Sequence, after, before.LastSequence)
			break
		}
		if uint64(len(copies)) == before.SubjectCount {
			inconsistent = fmt.Errorf("%w: subject %s has more than %d copies", errMailboxHistoryChanged, subject, before.SubjectCount)
			break
		}
		copy, err := m.copyOf(msg)
		if err != nil {
			return MailboxHistory{}, err
		}
		copies = append(copies, copy)
		after = msg.Sequence
	}
	closing, err := m.historyEvidence(ctx, subject)
	if err != nil {
		return MailboxHistory{}, err
	}
	if err := m.connection.attempt.Err(); err != nil {
		return MailboxHistory{}, err
	}
	if err := ctx.Err(); err != nil {
		return MailboxHistory{}, err
	}
	if inconsistent != nil {
		return MailboxHistory{}, inconsistent
	}
	if closing.StreamID != before.StreamID || !closing.Created.Equal(before.Created) ||
		closing.LastSequence != before.LastSequence || closing.SubjectCount != before.SubjectCount ||
		uint64(len(copies)) != before.SubjectCount {
		return MailboxHistory{}, fmt.Errorf("%w: subject %s yielded %d of %d copies through %d", errMailboxHistoryChanged,
			subject, len(copies), before.SubjectCount, before.LastSequence)
	}
	before.Copies, before.TailSequence = copies, after
	return before, nil
}

// Delete removes only the exact copy that expected describes, after rereading it at the
// leader and checking the captured history. The caller must already hold canonical delete
// authority. NATS cannot condition a sequence delete on stream identity: the outer serving
// attempt and recovery writer hold must prevent history replacement between GET and DELETE.
// A lost or malformed delete reply returns ErrAnswerLost and is never retried here.
func (m *Mailbox) Delete(ctx context.Context, expected rolelease.MailboxCopy) error {
	if m.stream != native.MailboxStream {
		return errors.New("jsstore: exact mailbox deletion requires ENVOY_MAILBOXES")
	}
	if err := literal(expected.Subject); err != nil {
		return err
	}
	if expected.Sequence == 0 || expected.Sequence > native.JSONSequenceMax || expected.StreamID != m.streamID || expected.StoredAt.IsZero() {
		return errors.New("jsstore: exact delete requires a current-history copy at a nonzero JSON-safe sequence with its stored time")
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err := m.sameHistory(ctx); err != nil {
		return err
	}
	msg, err := m.connection.get(ctx, m.stream, getRequest{Sequence: expected.Sequence})
	if err != nil {
		return err
	}
	if msg.Sequence != expected.Sequence || msg.Subject != expected.Subject {
		return errors.New("jsstore: exact delete read another subject or sequence")
	}
	actual, err := m.copyOf(msg)
	if err != nil {
		return err
	}
	if actual.StreamID != expected.StreamID || !actual.StoredAt.Equal(expected.StoredAt) || actual.MsgID != expected.MsgID ||
		actual.PublicationID != expected.PublicationID || actual.Digest != expected.Digest ||
		!slices.Equal(actual.Headers, expected.Headers) || !slices.Equal(actual.Body, expected.Body) {
		return errors.New("jsstore: exact delete read a different stored copy")
	}
	if err := m.sameHistory(ctx); err != nil {
		return err
	}
	body, err := json.Marshal(struct {
		Sequence uint64 `json:"seq"`
	}{expected.Sequence})
	if err != nil {
		return err
	}
	answer, err := m.connection.request(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.DELETE." + m.stream, Data: body})
	if err != nil {
		return fmt.Errorf("%w: exact mailbox delete: %w", rolelease.ErrAnswerLost, err)
	}
	if err := successAnswer(answer); err != nil {
		var malformed *json.SyntaxError
		var wrongType *json.UnmarshalTypeError
		if errors.As(err, &malformed) || errors.As(err, &wrongType) {
			return fmt.Errorf("%w: exact mailbox delete reply: %w", rolelease.ErrAnswerLost, err)
		}
		return err
	}
	if err := m.sameHistory(ctx); err != nil {
		return fmt.Errorf("%w: exact mailbox delete history: %w", rolelease.ErrAnswerLost, err)
	}
	if err := m.connection.attempt.Err(); err != nil {
		return fmt.Errorf("%w: exact mailbox delete attempt: %w", rolelease.ErrAnswerLost, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%w: exact mailbox delete context: %w", rolelease.ErrAnswerLost, err)
	}
	return nil
}
