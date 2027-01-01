package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// StoredCopy is one entry of a session's mailbox: the context whose rights it was stored under, its number
// there, and the number and time at which the log stored its message, which a gap can lack.
type StoredCopy struct {
	Session  string
	Context  string
	Seq      uint64
	Kind     string
	LogSeq   uint64
	LogTime  int64
	StoredAt int64
}

func mailboxOf(subject string) (session, context string) {
	session, context, _ = strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
	return session, context
}

// ReadCopies reads every entry of ENVOY_MAILBOXES past the number after, and refuses a mailbox that
// discarded one.
func ReadCopies(ctx context.Context, urls []string, after uint64) ([]StoredCopy, error) {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace judge"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	stream, err := openStream(ctx, js, native.MailboxStream)
	if err != nil {
		return nil, err
	}
	held := stream.CachedInfo().State
	if held.Msgs != held.LastSeq {
		return nil, fmt.Errorf("%s holds %d of the %d entries written to it, so the copies it lost cannot be judged", native.MailboxStream, held.Msgs, held.LastSeq)
	}
	if held.LastSeq <= after {
		return nil, nil
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{HeadersOnly: true, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: after + 1})
	if err != nil {
		return nil, err
	}
	entries, err := consumer.Messages()
	if err != nil {
		return nil, err
	}
	defer entries.Stop()
	copies := make([]StoredCopy, 0, held.LastSeq-after)
	for uint64(len(copies)) < held.LastSeq-after {
		entry, err := entries.Next(jetstream.NextContext(ctx))
		if err != nil {
			return nil, fmt.Errorf("read entry %d of %s: %w", len(copies)+1, native.MailboxStream, err)
		}
		meta, err := entry.Metadata()
		if err != nil {
			return nil, err
		}
		header, err := native.ParseCopyHeader(entry.Headers())
		if err != nil {
			return nil, fmt.Errorf("entry %d of %s: %w", meta.Sequence.Stream, native.MailboxStream, err)
		}
		session, context := mailboxOf(entry.Subject())
		if context == "" {
			return nil, fmt.Errorf("entry %d of %s is under %s, which names no context", meta.Sequence.Stream, native.MailboxStream, entry.Subject())
		}
		copies = append(copies, StoredCopy{Session: session, Context: context, Seq: meta.Sequence.Stream, Kind: header.Kind, LogSeq: header.LogSeq, LogTime: header.LogTime, StoredAt: meta.Timestamp.UnixNano()})
	}
	return copies, nil
}

// AwaitPlaces returns once the place of every slice is at or past seq.
func AwaitPlaces(ctx context.Context, urls []string, seq uint64) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace places"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	kv, err := openBucket(ctx, conn, js)
	if err != nil {
		return err
	}
	states := state.New(kv)
	for slice := 0; slice < native.FanoutSlices; {
		place, _, err := states.ReadPlace(ctx, slice)
		if err == nil && place.LogSeq >= seq {
			slice++
			continue
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("slice %d's place is at %d, want %d (%v): %w", slice, place.LogSeq, seq, err, ctx.Err())
		}
	}
	return nil
}

// ReadLogTimes reads when the log stored each of its numbers from from to to, or to its last one where that
// comes sooner, in nanoseconds since 1970.
func ReadLogTimes(ctx context.Context, urls []string, from, to uint64) ([]int64, error) {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace log times"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	log, err := openStream(ctx, js, bus.Stream)
	if err != nil {
		return nil, err
	}
	if to = min(to, log.CachedInfo().State.LastSeq); to < from {
		return nil, nil
	}
	consumer, err := log.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{HeadersOnly: true, DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: from})
	if err != nil {
		return nil, err
	}
	entries, err := consumer.Messages()
	if err != nil {
		return nil, err
	}
	defer entries.Stop()
	times := make([]int64, 0, to-from+1)
	for seq := from; seq <= to; seq++ {
		entry, err := entries.Next(jetstream.NextContext(ctx))
		if err != nil {
			return nil, fmt.Errorf("read number %d of %s: %w", seq, bus.Stream, err)
		}
		meta, err := entry.Metadata()
		if err != nil {
			return nil, err
		}
		if meta.Sequence.Stream != seq {
			return nil, fmt.Errorf("%s gave %d in place of %d", bus.Stream, meta.Sequence.Stream, seq)
		}
		times = append(times, meta.Timestamp.UnixNano())
	}
	return times, nil
}

// RequireNoCopies is an error where the mailboxes hold a copy.
func RequireNoCopies(ctx context.Context, urls []string) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace empty mailboxes"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	mailboxes, err := openStream(ctx, js, native.MailboxStream)
	if err != nil {
		return err
	}
	if held := mailboxes.CachedInfo().State; held.LastSeq != 0 {
		return fmt.Errorf("%s has taken %d entries, and the replica's plan knows of none", native.MailboxStream, held.LastSeq)
	}
	return nil
}

// TakeSlices gives each slice to process. The replica that had it then ends the slice by itself, with its
// next write of its place, and keeps the record of what it did.
func TakeSlices(ctx context.Context, urls []string, process string) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace stop"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	kv, err := openBucket(ctx, conn, js)
	if err != nil {
		return err
	}
	states := state.New(kv)
	for slice := 0; slice < native.FanoutSlices; {
		owner, err := states.ReadOwner(ctx, slice)
		if err == nil {
			var answer state.Answer
			if _, answer, err = states.TakeOwner(ctx, slice, process, owner.Revision); err == nil && answer.Outcome == state.Stored {
				slice++
				continue
			}
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("take slice %d: %w", slice, errors.Join(err, ctx.Err()))
		}
	}
	return nil
}
