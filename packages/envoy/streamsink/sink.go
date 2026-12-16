// Package streamsink stores a JetStream stream in a database with no silent loss.
//
// Two parts do the work, and the database behind them is a Sink:
//
//   - Run reads the stream through a durable pull consumer with explicit acknowledgement, which
//     it makes itself (ConsumerConfig is its configuration), and makes again when the server
//     reports it missing. It hands each batch of messages to Sink.Apply and acknowledges the batch
//     only after Apply returns nil, so a crash, a refused write or a lost acknowledgement means a
//     redelivery, never a loss. Durability, acknowledgement and redelivery are nats.go's and the
//     server's; this package adds only the order "apply, then acknowledge". A write the sink
//     refuses is not acknowledged: Run backs off and reads it again, and the stream keeps every
//     unacknowledged message for as long as its retention does. Whether a write is refused is the
//     sink's: a sink that writes to one replica and replicates afterwards keeps writing while
//     another replica is down. Config.ReportLag reports how far the sink is behind, so a sink that
//     refuses is seen long before that retention ends; a message the stream drops before the sink
//     stores it is recorded as lost by Reconcile, never lost in silence.
//   - Reconcile compares what the sink has accounted for with what the stream holds. It asks the
//     sink for the sequences it has not accounted for (Sink.Uncovered), which the sink answers
//     from a small record it keeps on every Apply, never from a scan of the rows it stores. It
//     reads each such sequence the stream still holds and applies it; it records each one the
//     stream no longer holds as lost (Batch.Lost), once. After a database restore or a stream
//     restore it brings the database back to what the stream holds, with no step of its own for
//     either. Run reconciles on a goroutine of its own, so a reconcile pass that waits (for a
//     sink's replica to catch up before it answers Uncovered) never holds up the consumer.
//
// A sequence is accounted for when an Apply that returned nil named it in Batch.Covered or
// Batch.Lost. Run names every message a batch delivers. Reconcile names the sequences of a range
// it read from the stream, held or not, so a sequence that holds a message the consumer's filters
// do not admit, or a message the sink chose not to store, is accounted for once Reconcile has seen
// it.
package streamsink

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

// Stream names one incarnation of a stream. Deleting a stream and creating it again, or restoring
// it from a backup, gives it a new creation time, and its sequences may then repeat sequences the
// earlier incarnation used for other messages; a sink keys what it accounts for by both fields, so
// the two incarnations' sequences never meet.
type Stream struct {
	Name    string
	Created time.Time
}

// Range is the stream sequences First through Last, both included. First is at least 1 and not
// above Last.
type Range struct {
	First, Last uint64
}

// Message is one message of the stream as the server holds it.
type Message struct {
	// Sequence is the message's stream sequence.
	Sequence uint64
	Subject  string
	// Published is the time the server stored the message, to the nanosecond.
	Published time.Time
	Header    nats.Header
	Data      []byte
}

// Batch is what one Apply stores, for one incarnation of one stream.
type Batch struct {
	Stream Stream
	// Messages are in ascending sequence order, with no sequence twice. Each message's sequence is
	// in Covered. The sink chooses which of them it stores; a message it does not store is still
	// accounted for.
	Messages []Message
	// Covered are the sequences this batch accounts for as read: every message's sequence, and,
	// from Reconcile, the sequences of a range it read that hold no message to store (a message the
	// consumer's filters do not admit). Ascending, disjoint, not adjacent.
	Covered []Range
	// Lost are sequences the stream no longer holds and the sink has never accounted for: the
	// stream's limits or an operator removed them before the consumer read them, or the sink lost
	// them in a restore after the stream removed them. Only Reconcile sets it. The sink records
	// each range where a person sees it (an alert reads it) and accounts for its sequences, so it
	// is reported once. Ascending and disjoint, and disjoint from Covered; two ranges of different
	// reasons may touch.
	Lost []LostRange
}

// LostRange is a range of a Batch's Lost, with what Reconcile knows of why the stream no longer
// holds it.
type LostRange struct {
	Range
	Reason LostReason
}

// LostReason says why the stream no longer holds a lost range.
type LostReason string

const (
	// LostBelowFirst: the range is below the stream's first sequence. The stream's limits
	// (maximum age, messages or bytes) or a purge removed it.
	LostBelowFirst LostReason = "below the stream's first sequence"
	// LostDeleted: the range is at or above the stream's first sequence, and the stream reports
	// its sequences deleted, one by one.
	LostDeleted LostReason = "deleted from the stream"
	// LostBeforeFirstRead: the range is below Config.HistoryBefore's sequence, in the stream
	// incarnation it names: history the deployment declared, before the store's first read of
	// that incarnation, to be outside what the store must hold. The declaration comes from outside
	// both the stream and the database and never changes, so no restore, deletion or retention
	// moves a sequence the store read below it; with no declaration, or one for another
	// incarnation, no range has this reason. An alert need not page on it as it does on the
	// others.
	LostBeforeFirstRead LostReason = "before the store first read this stream"
)

// Sink is a database that stores a stream's messages and keeps the record of what it has
// accounted for. Run calls its methods from two goroutines, the consumer's and the reconciler's,
// whose calls may overlap.
type Sink interface {
	// Apply stores b: when it returns nil, the messages it chose to store, the lost ranges and the
	// accounting of every sequence in Covered and Lost are all durable. It may do so in one
	// transaction or in several writes; when it returns an error, the caller acknowledges nothing
	// and the stream delivers the messages again, so any part of b that did land must be harmless
	// to store again. Applying a batch, or any part of one, more than once, or two batches that
	// share sequences at once, must leave the database as applying each once does.
	Apply(ctx context.Context, b Batch) error

	// Uncovered returns the sequences of s within want that no Apply that returned nil has
	// accounted for, as ascending, disjoint, non-adjacent ranges. Its answer must reflect every
	// Apply that returned nil before Uncovered was called: a sink that reads a replica other than
	// the one an Apply wrote must wait for that replica to hold the write, or fail, never answer a
	// hole it does not have, which Reconcile would record as a loss. The sink answers it from a
	// record it keeps on every Apply, never from the messages it stores, so its cost grows with
	// the span of want in that record's units and with the ranges it returns, not with the number
	// of messages it stores.
	Uncovered(ctx context.Context, s Stream, want Range) ([]Range, error)
}
