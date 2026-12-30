package fanouttest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// StoredCopy is one entry of a session's mailbox: its number there, and the number and time at which
// the log stored its message, which a gap can lack.
type StoredCopy struct {
	Session  string
	Seq      uint64
	Kind     string
	LogSeq   uint64
	LogTime  int64
	StoredAt int64
}

func mailboxSession(subject string) string {
	session, _, _ := strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
	return session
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
	stream, err := js.Stream(ctx, native.MailboxStream)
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
		copies = append(copies, StoredCopy{Session: mailboxSession(entry.Subject()), Seq: meta.Sequence.Stream, Kind: header.Kind, LogSeq: header.LogSeq, LogTime: header.LogTime, StoredAt: meta.Timestamp.UnixNano()})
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
	kv, err := bus.OpenKeyValue(ctx, conn, js, native.FanoutBucket)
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
