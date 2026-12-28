package kvpublish

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/serverheader"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	batchIDHeader       = "Nats-Batch-Id"
	batchSequenceHeader = "Nats-Batch-Sequence"
	batchCommitHeader   = "Nats-Batch-Commit"
)

// The most that a Batch of two messages or more takes, whichever comes first; one message alone is no
// batch, and only the server's own payload limit holds for it. The bytes are those of each message's
// subject, its headers with the ones that Batch adds, and its data, which is what the server and the
// stream take of it. The server keeps an open batch of a replicated stream in memory, and sets no
// limit of its own in bytes.
const (
	MaxBatchMessages = 1000
	MaxBatchBytes    = 4 << 20
)

// ErrBatchTooLarge is wrapped by the refusal of a Batch past MaxBatchMessages or MaxBatchBytes, which
// names the limit and what was given. Nothing of it was sent.
var ErrBatchTooLarge = errors.New("the batch is too large")

// Condition holds while the last sequence of Subject in the message's stream is Last, or while
// Subject has no message where Last is 0. Subject may hold wildcards, and may be another key of the
// stream than the message's own. The server holds a write back for one that is under way only where
// both name the same Subject, so every writer of a session names the same wildcard. The server does not
// say when Subject is outside the stream: no message is there, so a Condition with Last 0 always holds.
//
// Subject is not > alone. For it the server looks at the stream's last number and at no other, so it
// finds no message once that one is gone. <prefix>.> does not have this limit, and covers the whole
// stream where all its subjects share the prefix.
type Condition struct {
	Subject string
	Last    uint64
}

// Message is one message of a Batch. Its Header holds none of the headers that the server acts on
// (serverheader.Names): Batch alone sets them, from the other fields. The stream keeps them with a
// message, so the writer of a copy takes them off first.
//
// A nil Condition is none.
//
// Purge removes every earlier message of Subject and leaves this one as the marker, as nats.go's
// KeyValue.Purge does. It takes no Data, and no earlier message of the batch is on Subject.
//
// TTL is how long the stream keeps the message, in whole seconds from one on, and 0 is for as long as
// it keeps any. A stream that does not allow a TTL or a purge refuses the whole write. One that keeps
// more than one message for each subject and has a TTL for its markers (SubjectDeleteMarkerTTL, a
// bucket's LimitMarkerTTL) raises a shorter TTL to that one.
type Message struct {
	Subject   string
	Header    nats.Header
	Data      []byte
	Condition *Condition
	Purge     bool
	TTL       time.Duration
}

func (m Message) headers() (nats.Header, error) {
	for name := range serverheader.Names() {
		if _, held := m.Header[name]; held {
			return nil, fmt.Errorf("%w: %s", serverheader.ErrNamed, name)
		}
	}
	header := maps.Clone(m.Header)
	if header == nil {
		header = nats.Header{}
	}
	if m.Condition != nil {
		if err := checkConditionSubject(m.Condition.Subject); err != nil {
			return nil, fmt.Errorf("its condition is on %q: %w", m.Condition.Subject, err)
		}
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(m.Condition.Last, 10))
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, m.Condition.Subject)
	}
	if m.Purge {
		if len(m.Data) > 0 {
			return nil, fmt.Errorf("a purge takes no data, and this one has %d bytes", len(m.Data))
		}
		header.Set(operationHeader, purgeOperation)
		header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
	}
	if m.TTL != 0 {
		if m.TTL < time.Second || m.TTL%time.Second != 0 {
			return nil, fmt.Errorf("a TTL is of whole seconds from one on, and this one is %s", m.TTL)
		}
		header.Set(jetstream.MsgTTLHeader, m.TTL.String())
	}
	return header, nil
}

func checkConditionSubject(subject string) error {
	if subject == ">" {
		return fmt.Errorf("%w: name the prefix of the stream's subjects, as in %q", nats.ErrBadSubject, "<prefix>.>")
	}
	for token := range strings.SplitSeq(strings.TrimSuffix(subject, ".>"), ".") {
		if token != "*" && !native.ValidSubjectToken(token) {
			return nats.ErrBadSubject
		}
	}
	return nil
}

// Batch stores messages on their one stream, all of them or none unless it ends as an outage, and
// answers the sequence of the last. One message alone is an ordinary write. The stream allows atomic
// publishing (AllowAtomicPublish) and keeps by limits: one that keeps by interest answers a sequence for
// a message that no consumer wants, and stores nothing. A batch past MaxBatchMessages or MaxBatchBytes is
// refused and not cut, since only the caller knows which of its messages belong together.
//
// The server lets go of a Condition once it has stored the last message that carries it, so a writer
// that lets no other in names its Condition on the first message and on the last. That Condition is
// on a wildcard or on another key: Batch refuses one on a subject that an earlier message of the
// batch is on, which the server never takes.
//
// A write whose answer did not come, cannot be read, or is an error that is Unavailable, is an outage
// (IsOutage): it may be stored, and its caller reads before it goes on. A batch may then be stored in
// part, since a stream with one copy commits it message by message and stops where its store fails.
//
// A refusal stored nothing, with one exception: while a subject of the stream is replaced by another that
// covers the same messages, the server can take one write twice and answer with the refusal of the
// second. So a caller that was refused reads before it writes again. It may leave that out where its
// Condition covers the subject of the write itself, since a stored write then makes the same Condition
// fail.
//
// The refusal is a WrongLast, an ErrWriteUnderWay, a nats.ErrPermissionViolation for the first or the last
// subject where the connection may not publish to it, or another jetstream.APIError of the server, or it
// comes before the first message is sent:
//
//   - for the batch: it has no message, it has a Condition on a subject that an earlier message is on
//     or a Purge of one, or it is an ErrBatchTooLarge;
//   - for one of its messages: its Purge or its TTL is none that a Message takes, or it is a
//     serverheader.ErrNamed, a nats.ErrBadSubject for its subject or its Condition's, a
//     nats.ErrBadHeaderMsg for a header's key that the client does not take, or a nats.ErrMaxPayload
//     for headers and data past the server's payload limit.
//
// A subject is a nats.ErrBadSubject unless each of its tokens is a native.ValidSubjectToken. A
// Condition's may also have wildcards as whole tokens, with > at its end only and not alone.
func Batch(ctx context.Context, conn *nats.Conn, messages ...Message) (uint64, error) {
	if len(messages) == 0 {
		return 0, errors.New("a batch of no messages")
	}
	if len(messages) > MaxBatchMessages {
		return 0, fmt.Errorf("%w: %d messages, and at most %d go in one", ErrBatchTooLarge, len(messages), MaxBatchMessages)
	}
	msgs := make([]*nats.Msg, len(messages))
	written := make(map[string]struct{}, len(messages))
	for i, message := range messages {
		header, err := message.headers()
		if err != nil {
			return 0, fmt.Errorf("publish to %q: %w", message.Subject, err)
		}
		if message.Condition != nil {
			if _, before := written[message.Condition.Subject]; before {
				return 0, fmt.Errorf("publish to %s: its condition is on %s, which an earlier message of the batch is on", message.Subject, message.Condition.Subject)
			}
		}
		if _, before := written[message.Subject]; before && message.Purge {
			return 0, fmt.Errorf("publish to %s: a purge, and an earlier message of the batch is on the same subject", message.Subject)
		}
		written[message.Subject] = struct{}{}
		msgs[i] = &nats.Msg{Subject: message.Subject, Header: header, Data: message.Data}
	}
	if len(msgs) == 1 {
		return publish(ctx, conn, msgs[0])
	}
	batch, size := nuid.Next(), 0
	msgs[len(msgs)-1].Header.Set(batchCommitHeader, "1")
	for i, msg := range msgs {
		msg.Header.Set(batchIDHeader, batch)
		msg.Header.Set(batchSequenceHeader, strconv.Itoa(i+1))
		size += msg.Size()
	}
	if size > MaxBatchBytes {
		return 0, fmt.Errorf("%w: %d bytes, and at most %d go in one", ErrBatchTooLarge, size, MaxBatchBytes)
	}
	return publishBatch(ctx, conn, batch, msgs)
}

func publishBatch(ctx context.Context, conn *nats.Conn, batch string, msgs []*nats.Msg) (uint64, error) {
	if err := checkSend(conn, msgs...); err != nil {
		return 0, err
	}
	ctx, cancel := bounded(ctx)
	defer cancel()
	before := conn.LastError()
	first, last := msgs[0], msgs[len(msgs)-1]
	opened, err := conn.RequestMsgWithContext(ctx, first)
	if err != nil {
		return 0, unanswered(conn, before, first.Subject, msgs, err)
	}
	if len(opened.Data) > 0 {
		if _, err := acknowledged(first.Subject, opened.Data, batch, len(msgs)); err != nil {
			return 0, err
		}
		return 0, unreadable(first.Subject, opened.Data)
	}
	for _, msg := range msgs[1 : len(msgs)-1] {
		if err := conn.PublishMsg(msg); err != nil {
			return 0, unanswered(conn, before, msg.Subject, msgs, err)
		}
	}
	committed, err := conn.RequestMsgWithContext(ctx, last)
	if err != nil {
		return 0, unanswered(conn, before, last.Subject, msgs, err)
	}
	return acknowledged(last.Subject, committed.Data, batch, len(msgs))
}

// WrongLast is the refusal of a write whose condition does not hold. Last is the sequence that the
// server names as the last one of the condition's subject, or 0 for none. It also is a
// jetstream.ErrKeyRevisionMismatch.
//
// A read that finds no message at Last, or above it, does not prove that there is none: the server
// that named Last can be ahead of the one that answers the read, and a server gives the same answer
// for a message that it cannot load at the moment. The message is gone only where the stream begins
// behind it.
type WrongLast struct {
	Last uint64
	err  error
}

func (e *WrongLast) Error() string { return e.err.Error() }

func (e *WrongLast) Unwrap() error { return e.err }

// ErrWriteUnderWay is wrapped by the refusal of a condition that names no sequence: the server is
// still storing another write under the same condition's subject. The caller reads, and tries again.
// It also is a jetstream.ErrKeyRevisionMismatch.
var ErrWriteUnderWay = errors.New("another write on the condition's subject is under way")
