package kvpublish

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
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
// both name the same Subject, so every writer of a session names the same wildcard.
type Condition struct {
	Subject string
	Last    uint64
}

// Message is one message of a Batch. A nil Condition is none.
type Message struct {
	Subject   string
	Header    nats.Header
	Data      []byte
	Condition *Condition
}

// Batch stores messages on their one stream, all of them or none, and answers the sequence of the
// last. One message alone is an ordinary write. The stream allows atomic publishing
// (AllowAtomicPublish). A batch past MaxBatchMessages or MaxBatchBytes is refused and not cut, since
// only the caller knows which of its messages belong together.
//
// The server lets go of a Condition once it has stored the last message that carries it, so a writer
// that lets no other in names its Condition on the first message and on the last. That Condition is
// on a wildcard or on another key: Batch refuses one on a subject that an earlier message of the
// batch is on, which the server never takes.
//
// A write whose answer did not come is an outage (IsOutage): it may be stored, and its caller reads
// before it goes on. A refusal stored nothing. It is a WrongLast, an ErrWriteUnderWay or the server's
// own jetstream.APIError, or it comes before the first message is sent:
//
//   - for the batch: it has no message, it has a Condition on a subject that an earlier message is
//     on, or it is an ErrBatchTooLarge;
//   - for one of its messages: a serverheader.ErrNamed, a nats.ErrBadSubject for a subject that is
//     empty or holds a space, a tab or a line break, a nats.ErrBadHeaderMsg for a header's key that
//     the client does not take, or a nats.ErrMaxPayload for headers and data past the server's
//     payload limit.
func Batch(ctx context.Context, conn *nats.Conn, messages ...Message) (uint64, error) {
	if len(messages) == 0 {
		return 0, errors.New("a batch of no messages")
	}
	if len(messages) > MaxBatchMessages {
		return 0, fmt.Errorf("%w: %d messages, and at most %d go in one", ErrBatchTooLarge, len(messages), MaxBatchMessages)
	}
	batch := ""
	if len(messages) > 1 {
		batch = nuid.Next()
	}
	size := 0
	msgs := make([]*nats.Msg, len(messages))
	written := make(map[string]struct{}, len(messages))
	for i, message := range messages {
		header := maps.Clone(message.Header)
		if header == nil {
			header = nats.Header{}
		}
		if condition := message.Condition; condition != nil {
			if _, before := written[condition.Subject]; before {
				return 0, fmt.Errorf("publish to %s: its condition is on %s, which an earlier message of the batch is on", message.Subject, condition.Subject)
			}
			header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(condition.Last, 10))
			header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, condition.Subject)
		}
		written[message.Subject] = struct{}{}
		if batch != "" {
			header.Set(batchIDHeader, batch)
			header.Set(batchSequenceHeader, strconv.Itoa(i+1))
			if i == len(messages)-1 {
				header.Set(batchCommitHeader, "1")
			}
		}
		msgs[i] = &nats.Msg{Subject: message.Subject, Header: header, Data: message.Data}
		size += msgs[i].Size()
	}
	if batch != "" && size > MaxBatchBytes {
		return 0, fmt.Errorf("%w: %d bytes, and at most %d go in one", ErrBatchTooLarge, size, MaxBatchBytes)
	}
	return publish(ctx, conn, msgs...)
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
