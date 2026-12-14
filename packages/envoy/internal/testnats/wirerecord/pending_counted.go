//go:build unix

package wirerecord

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// pendingCountBound is how long AwaitPendingCounted waits for the durables' pending counts, and
// pendingCountPoll how often it reads them again.
const (
	pendingCountBound = 5 * time.Second
	pendingCountPoll  = 10 * time.Millisecond
)

// AwaitPendingCounted waits, for at most pendingCountBound, until every durable of every stream
// conn reaches counts as pending each stored message its filters take past its delivered sequence,
// and answers any counts or scans still unresolved when the bound passes.
// A stream raises its durables' pending counts from a goroutine of its own after it acknowledges
// a publish (nats-server's signalConsumersLoop), so a store read made right after a publish can
// find a count short. The caller reads the store whatever this answers: a count that never
// settles reaches the comparison, which reports it.
func AwaitPendingCounted(ctx context.Context, conn *natsgo.Conn) ([]string, error) {
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, fmt.Errorf("open JetStream: %w", err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, pendingCountBound)
	defer cancel()
	poll := time.NewTicker(pendingCountPoll)
	defer poll.Stop()
	for {
		short, err := pendingShort(waitCtx, js)
		if ctx.Err() != nil {
			return short, ctx.Err()
		}
		if waitCtx.Err() != nil {
			return append(short, "pending-count scan reached its bound before confirming every durable"), nil
		}
		if err != nil || len(short) == 0 {
			return short, err
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return short, ctx.Err()
			}
			return short, nil
		case <-poll.C:
		}
	}
}

// pendingShort names each durable whose pending count is below the stored messages its filters
// take past its delivered sequence.
func pendingShort(ctx context.Context, js jetstream.JetStream) ([]string, error) {
	names := js.StreamNames(ctx)
	var streams []string
	for name := range names.Name() {
		streams = append(streams, name)
	}
	if err := names.Err(); err != nil {
		return nil, fmt.Errorf("list the streams: %w", err)
	}
	var short []string
	for _, name := range streams {
		stream, err := js.Stream(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("read the stream %s: %w", name, err)
		}
		consumers := stream.ListConsumers(ctx)
		for consumer := range consumers.Info() {
			if consumer.Config.Durable == "" {
				continue
			}
			counted, err := pendingCovers(ctx, stream, consumer)
			if err != nil {
				return nil, fmt.Errorf("count the messages %s/%s takes: %w", name, consumer.Name, err)
			}
			if !counted {
				short = append(short, fmt.Sprintf("%s/%s: num_pending %d is below the messages stored past delivered sequence %d",
					name, consumer.Name, consumer.NumPending, consumer.Delivered.Stream))
			}
		}
		if err := consumers.Err(); err != nil {
			return nil, fmt.Errorf("list the consumers of %s: %w", name, err)
		}
	}
	return short, nil
}

// pendingCovers reports whether consumer's pending count holds every message stream stores on its
// filters past its delivered sequence. It reads one message past the count at most, since that
// message alone shows the count short.
func pendingCovers(ctx context.Context, stream jetstream.Stream, consumer *jetstream.ConsumerInfo) (bool, error) {
	filters := consumer.Config.FilterSubjects
	if consumer.Config.FilterSubject != "" || len(filters) == 0 {
		filters = append(filters, cmp.Or(consumer.Config.FilterSubject, ">"))
	}
	stored := uint64(0)
	for _, filter := range filters {
		for seq := consumer.Delivered.Stream + 1; ; {
			msg, err := stream.GetMsg(ctx, seq, jetstream.WithGetMsgSubject(filter))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return false, err
			}
			if stored++; stored > consumer.NumPending {
				return false, nil
			}
			seq = msg.Sequence + 1
		}
	}
	return true, nil
}
