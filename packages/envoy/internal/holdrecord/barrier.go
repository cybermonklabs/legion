package holdrecord

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/topology"
)

// ENVOY_MAILBOXES has no age limit, so the barrier on it carries its own.
const mailboxBarrierTTL = 72 * time.Hour

// BarrierMessage is the message the hold's barrier on stream is: its subject, and the bytes of its
// header, 0 for none; its value is the hold's id. ok is false for a stream with no barrier subject,
// one that is neither a bucket's nor captures one.
func BarrierMessage(stream string) (subject string, header int, ok bool) {
	if bucket, isBucket := strings.CutPrefix(stream, "KV_"); isBucket {
		return "$KV." + bucket + ".hold.barrier", 0, true
	}
	switch stream {
	case topology.Stream:
		return topology.NotificationsBarrier, 0, true
	case topology.MailboxStream:
		return topology.MailboxesBarrier, len("NATS/1.0\r\nNats-TTL: " + mailboxBarrierTTL.String() + "\r\n\r\n"), true
	}
	return "", 0, false
}

// Barrier is StreamBarrier on bucket's stream.
func Barrier(ctx context.Context, js jetstream.JetStream, bucket, holdID string) (uint64, error) {
	return StreamBarrier(ctx, js, "KV_"+bucket, holdID)
}

// StreamBarrier puts the hold's barrier on stream (BarrierMessage) and returns the sequence its
// leader acknowledged it at, which the leader does only once it has applied every write before it:
// the floor of any later read of the stream. An answer whose last sequence is below it comes from a
// server that has not applied them all.
func StreamBarrier(ctx context.Context, js jetstream.JetStream, stream, holdID string) (uint64, error) {
	if js == nil {
		return 0, errors.New("holdrecord: the barrier needs a JetStream context")
	}
	for name, token := range map[string]string{"stream": stream, "hold id": holdID} {
		if token == "" || token == "KV_" || strings.ContainsAny(token, ".*> \t\r\n") {
			return 0, fmt.Errorf("holdrecord: the barrier's %s %q is not one subject token", name, token)
		}
	}
	subject, header, ok := BarrierMessage(stream)
	if !ok {
		return 0, fmt.Errorf("holdrecord: the hold has no barrier subject on %s", stream)
	}
	var options []jetstream.PublishOpt
	if header > 0 {
		options = append(options, jetstream.WithMsgTTL(mailboxBarrierTTL))
	}
	ack, err := js.Publish(ctx, subject, []byte(holdID), options...)
	if err != nil {
		return 0, fmt.Errorf("holdrecord: the barrier put to %s: %w", subject, err)
	}
	if ack.Stream != stream {
		return 0, fmt.Errorf("holdrecord: the barrier put to %s was stored by %s, not %s", subject, ack.Stream, stream)
	}
	return ack.Sequence, nil
}
