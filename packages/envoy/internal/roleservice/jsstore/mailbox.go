package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// Mailbox reads copies at the stream leader and binds their coordinates to the stream identity
// captured at construction. Info exposes an identity change; other methods refuse that history.
type Mailbox struct {
	connection *connection
	stream     string
	streamID   string
}

// NewMailbox opens no connection and creates no stream. conn must use NoReconnect and
// ReconnectBufSize(-1); stream must already hold envoy_stream_id metadata.
func NewMailbox(attempt context.Context, conn *nats.Conn, stream string) (*Mailbox, error) {
	captured, err := capture(attempt, conn)
	if err != nil {
		return nil, err
	}
	if err := literal(stream); err != nil {
		return nil, err
	}
	mailbox := &Mailbox{connection: captured, stream: stream}
	info, err := mailbox.Info(attempt)
	if err != nil {
		return nil, err
	}
	mailbox.streamID = info.StreamID
	return mailbox, nil
}

func (m *Mailbox) info(ctx context.Context) (rolelease.MailboxInfo, error) {
	page, id, err := m.identified(ctx)
	if err != nil {
		return rolelease.MailboxInfo{}, err
	}
	return rolelease.MailboxInfo{StreamID: id, FirstSequence: page.State.FirstSeq, LastSequence: page.State.LastSeq}, nil
}

func (m *Mailbox) identified(ctx context.Context) (streamPage, string, error) {
	page, err := m.connection.info(ctx, m.stream, "", 0)
	if err != nil {
		return streamPage{}, "", err
	}
	id := page.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		return streamPage{}, "", fmt.Errorf("jsstore: stream %s has no %s metadata", m.stream, bus.StreamIDMetadataKey)
	}
	return page, id, nil
}

func (m *Mailbox) sameHistory(ctx context.Context) error {
	info, err := m.info(ctx)
	if err != nil {
		return err
	}
	if info.StreamID != m.streamID {
		return fmt.Errorf("jsstore: stream %s identity changed from %s to %s during this attempt", m.stream, m.streamID, info.StreamID)
	}
	return nil
}

// Info returns the leader's current identity and sequence bounds.
func (m *Mailbox) Info(ctx context.Context) (rolelease.MailboxInfo, error) {
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return rolelease.MailboxInfo{}, err
	}
	defer done()
	return m.info(ctx)
}

// RecoveryRecord returns the stream's present identity where the leader's same answer holds a
// recovery record that gave the stream that identity, and "" where it holds none. A record of
// another identity is an older recovery's and counts as none. It takes a present identity other than
// the one captured at construction, since a recovery is what changes it.
func (m *Mailbox) RecoveryRecord(ctx context.Context) (string, error) {
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	page, id, err := m.identified(ctx)
	if err != nil {
		return "", err
	}
	value, held := page.Config.Metadata[topology.RecoveryMetadataPrefix+id]
	if !held {
		return "", nil
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(value), &record); err != nil || record == nil {
		return "", fmt.Errorf("jsstore: the recovery record of stream %s for identity %s is no JSON object", m.stream, id)
	}
	return id, nil
}

// Subjects returns, sorted, each subject that filter matches and that holds a retained message, from
// every page of the leader's subject listing. Other messages may be appended meanwhile. A subject that
// appears, or a message that leaves the stream, between two pages can move the subjects under the page
// offsets, so the listing is then read again from its first page while ctx lasts. A short or
// inconsistent page, and an identity other than the one captured at construction, are errors.
func (m *Mailbox) Subjects(ctx context.Context, filter string) ([]string, error) {
	if err := bus.CheckFilterSubject(filter); err != nil {
		return nil, err
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	for {
		subjects, stable, err := m.listSubjects(ctx, filter)
		if err != nil {
			return nil, err
		}
		if stable {
			return subjects, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

func (m *Mailbox) listSubjects(ctx context.Context, filter string) ([]string, bool, error) {
	var subjects []string
	var first streamPage
	var left uint64
	for {
		page, err := m.connection.info(ctx, m.stream, filter, len(subjects))
		if err != nil {
			return nil, false, err
		}
		if id := page.Config.Metadata[bus.StreamIDMetadataKey]; id != m.streamID {
			return nil, false, fmt.Errorf("jsstore: stream %s identity changed from %s to %q during this attempt", m.stream, m.streamID, id)
		}
		if page.State.Messages == nil || *page.State.Messages > page.State.LastSeq {
			return nil, false, fmt.Errorf("jsstore: the subject listing of stream %s states no valid message count", m.stream)
		}
		gone := page.State.LastSeq - *page.State.Messages
		if len(subjects) == 0 {
			first, left = page, gone
		} else if page.Total != first.Total || !page.Created.Equal(first.Created) || gone != left {
			return nil, false, nil
		}
		if page.Total < 0 || page.Total > 0 && page.Offset != len(subjects) || len(page.State.Subjects) > page.Total-len(subjects) {
			return nil, false, fmt.Errorf("jsstore: incomplete or inconsistent subject page of stream %s", m.stream)
		}
		for subject, count := range page.State.Subjects {
			if count == 0 || !bus.SubjectContains(filter, subject) {
				return nil, false, fmt.Errorf("jsstore: unexpected subject %s in the leader's listing of %s", subject, filter)
			}
			subjects = append(subjects, subject)
		}
		if len(subjects) == page.Total {
			break
		}
		if len(page.State.Subjects) == 0 {
			return nil, false, fmt.Errorf("jsstore: subject page of stream %s stopped at %d of %d", m.stream, len(subjects), page.Total)
		}
	}
	slices.Sort(subjects)
	if len(slices.Compact(slices.Clone(subjects))) != len(subjects) {
		return nil, false, fmt.Errorf("jsstore: the subject listing of stream %s names a subject twice", m.stream)
	}
	return subjects, true, nil
}

// Get returns the leader-stored copy at sequence, or ErrNotFound. It preserves the stored body,
// headers, sequence and server timestamp rather than reconstructing them from a publication.
func (m *Mailbox) Get(ctx context.Context, sequence uint64) (rolelease.MailboxCopy, error) {
	if sequence == 0 {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	defer done()
	msg, err := m.connection.get(ctx, m.stream, getRequest{Sequence: sequence})
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if msg.Sequence != sequence {
		return rolelease.MailboxCopy{}, errors.New("jsstore: leader answered another message sequence")
	}
	if err := m.sameHistory(ctx); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return m.copyOf(msg)
}

// Last reads last_by_subj from the stream leader. A 404 takes the four-step subject guard before
// it is reported as absence or as an unreadable subject.
func (m *Mailbox) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	if err := literal(subject); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	defer done()
	msg, err := m.last(ctx, subject)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	if err := m.sameHistory(ctx); err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return m.copyOf(msg)
}

func (m *Mailbox) last(ctx context.Context, subject string) (storedMessage, error) {
	msg, err := m.connection.get(ctx, m.stream, getRequest{Last: subject})
	if errors.Is(err, rolelease.ErrNotFound) {
		read, _, readErr := m.connection.readSubject(ctx, m.stream, subject, 0)
		if readErr != nil {
			return storedMessage{}, readErr
		}
		if !read.Listed {
			return storedMessage{}, rolelease.ErrNotFound
		}
		msg, err = m.connection.get(ctx, m.stream, getRequest{Sequence: read.Seq})
	}
	if err == nil && msg.Subject != subject {
		return storedMessage{}, errors.New("jsstore: last_by_subj answered another subject")
	}
	return msg, err
}

// Copies reads up to limit copies above after, in order, through the subject tail captured at
// the leader. One transient 404 cannot silently truncate a prefix whose tail still stands.
func (m *Mailbox) Copies(ctx context.Context, subject string, after uint64, limit int) ([]rolelease.MailboxCopy, error) {
	if err := literal(subject); err != nil {
		return nil, err
	}
	if limit < 0 {
		return nil, errors.New("jsstore: a negative copy limit")
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if limit == 0 {
		return []rolelease.MailboxCopy{}, nil
	}
	tail, err := m.last(ctx, subject)
	if errors.Is(err, rolelease.ErrNotFound) {
		return nil, m.sameHistory(ctx)
	}
	if err != nil {
		return nil, err
	}
	var copies []rolelease.MailboxCopy
	for len(copies) < limit && after < tail.Sequence {
		msg, err := m.connection.nextStored(ctx, m.stream, subject, after+1)
		if errors.Is(err, rolelease.ErrNotFound) {
			read, _, readErr := m.connection.readSubject(ctx, m.stream, subject, 0)
			if readErr != nil {
				return nil, readErr
			}
			if read.Listed && read.Seq > after {
				return nil, fmt.Errorf("%w: subject %s still has a tail beyond %d", rolelease.ErrUnreadableSubject, subject, after)
			}
			break
		}
		if err != nil {
			return nil, err
		}
		if msg.Subject != subject || msg.Sequence <= after {
			return nil, fmt.Errorf("jsstore: next_by_subj answered %s at %d after %d", msg.Subject, msg.Sequence, after)
		}
		if msg.Sequence > tail.Sequence {
			break
		}
		stored, err := m.copyOf(msg)
		if err != nil {
			return nil, err
		}
		copies = append(copies, stored)
		after = msg.Sequence
	}
	if err := m.sameHistory(ctx); err != nil {
		return nil, err
	}
	return copies, nil
}

func (m *Mailbox) copyOf(msg storedMessage) (rolelease.MailboxCopy, error) {
	headers, err := decodeHeaders(msg.Header)
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	stored := rolelease.MailboxCopy{
		StreamID: m.streamID, Sequence: msg.Sequence, StoredAt: msg.Time, Subject: msg.Subject,
		MsgID: header(headers, native.HeaderNatsMsgID), Headers: headers, Body: msg.Data,
	}
	if digest := header(headers, native.HeaderPublicationDigest); digest != "" {
		stored.Digest, err = native.ParsePublicationDigest(digest)
		if err != nil {
			return rolelease.MailboxCopy{}, err
		}
	}
	if header(headers, native.HeaderMarker) == "" {
		if _, wrapper, err := rolelease.DecodeStoredRoleCopy(msg.Data); err == nil {
			stored.PublicationID = wrapper.PublicationID
		}
	}
	return stored, nil
}

// Publish preserves native headers and the server's duplicate flag. A duplicate's actual copy
// still needs the caller's subject/digest verification before it proves a stored outcome.
func (m *Mailbox) Publish(ctx context.Context, publish rolelease.Publish) (rolelease.Published, error) {
	if err := literal(publish.Subject); err != nil {
		return rolelease.Published{}, err
	}
	if publish.Stopped(time.Now()) {
		return rolelease.Published{}, rolelease.ErrCopyStopped
	}
	headers := make(nats.Header, len(publish.Headers)+2)
	for _, field := range publish.Headers {
		headers.Add(field.Name, field.Value)
	}
	if publish.MsgID != "" {
		if existing := headers.Values(native.HeaderNatsMsgID); len(existing) > 0 && !slices.Equal(existing, []string{publish.MsgID}) {
			return rolelease.Published{}, errors.New("jsstore: message id differs from its header")
		}
		headers.Set(native.HeaderNatsMsgID, publish.MsgID)
	}
	if expected := publish.ExpectLastSubjectSequence; expected != nil {
		value := strconv.FormatUint(*expected, 10)
		if existing := headers.Values(native.HeaderNatsExpectedLastSubjectSequence); len(existing) > 0 && !slices.Equal(existing, []string{value}) {
			return rolelease.Published{}, errors.New("jsstore: predecessor differs from its header")
		}
		headers.Set(native.HeaderNatsExpectedLastSubjectSequence, value)
	}
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return rolelease.Published{}, err
	}
	defer done()
	if !publish.StopAt.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, publish.StopAt)
		defer cancel()
	}
	backoff := time.Second
	for {
		if publish.Stopped(time.Now()) {
			return rolelease.Published{}, rolelease.ErrCopyStopped
		}
		if publish.ExpectLastSubjectSequence != nil && *publish.ExpectLastSubjectSequence == 0 {
			read, _, err := m.connection.readSubject(ctx, m.stream, publish.Subject, 0)
			if err != nil {
				return rolelease.Published{}, err
			}
			if read.Listed {
				stored, err := m.connection.get(ctx, m.stream, getRequest{Sequence: read.Seq})
				if err != nil {
					return rolelease.Published{}, err
				}
				existing, err := m.copyOf(stored)
				if err != nil {
					return rolelease.Published{}, err
				}
				if publish.MsgID != "" && existing.MsgID == publish.MsgID {
					if err := m.sameHistory(ctx); err != nil {
						return rolelease.Published{}, err
					}
					return rolelease.Published{StreamID: m.streamID, Sequence: existing.Sequence, StoredAt: existing.StoredAt, Duplicate: true}, nil
				}
				return rolelease.Published{}, rolelease.ErrConditionFailed
			}
		}
		if err := m.sameHistory(ctx); err != nil {
			return rolelease.Published{}, err
		}
		answer, err := m.connection.request(ctx, &nats.Msg{Subject: publish.Subject, Header: headers, Data: publish.Body})
		if err != nil {
			if errors.Is(err, nats.ErrNoResponders) {
				return rolelease.Published{}, fmt.Errorf("%w: %w", rolelease.ErrSubjectNotDeployed, err)
			}
			return rolelease.Published{}, fmt.Errorf("%w: publication on %s: %w", rolelease.ErrAnswerLost, publish.Subject, err)
		}
		ack, err := decodeAck(answer.Data)
		if err == nil {
			if ack.Stream != m.stream || ack.Sequence == 0 {
				return rolelease.Published{}, fmt.Errorf("%w: inconsistent publication acknowledgement", rolelease.ErrAnswerLost)
			}
			stored, err := m.Get(ctx, ack.Sequence)
			if err != nil {
				return rolelease.Published{}, fmt.Errorf("%w: acknowledged copy: %w", rolelease.ErrAnswerLost, err)
			}
			return rolelease.Published{StreamID: m.streamID, Sequence: ack.Sequence, StoredAt: stored.StoredAt, Duplicate: ack.Duplicate}, nil
		}
		if !errors.Is(err, rolelease.ErrConditionFailed) || publish.ExpectLastSubjectSequence == nil || *publish.ExpectLastSubjectSequence != 0 {
			return rolelease.Published{}, err
		}
		if pauseErr := pause(ctx, backoff); pauseErr != nil {
			return rolelease.Published{}, fmt.Errorf("jsstore: guarded publish conflict remains unknown: %w", pauseErr)
		}
		backoff = min(2*backoff, 10*time.Second)
	}
}
