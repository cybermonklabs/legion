package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// newestOrNone is the newest message on filter in stream, read at the stream's leader, and false
// where the stream holds none there. nats-server answers "no message" for any error loading a
// message, so that answer stands for none only where a STREAM.INFO filtered to filter, which reads
// no stored message, lists no subject under it. Where it lists one, the read is made again, and a
// second "no message" is bus.ErrUnreadableSubject, counted on unreadable under writer fanout: the
// leader lists a message it cannot read, and the read decides nothing.
func newestOrNone(ctx context.Context, client *bus.Client, unreadable *metrics.Counter, stream, filter string) (bus.SubjectMessage, bool, error) {
	for missed := false; ; missed = true {
		msg, err := client.LastBySubject(ctx, stream, filter)
		if !errors.Is(err, bus.ErrNoMessage) {
			return msg, err == nil, err
		}
		status, err := client.StreamStatus(ctx, stream, filter)
		switch {
		case err != nil:
			return bus.SubjectMessage{}, false, fmt.Errorf("store: weigh the read of the newest message on %s of %s that answered no message: %w", filter, stream, err)
		case len(status.Subjects) == 0:
			return bus.SubjectMessage{}, false, nil
		case missed:
			unreadable.Inc([2]string{"stream", stream}, [2]string{"writer", guardWriter})
			return bus.SubjectMessage{}, false, &bus.UnreadableSubjectError{Stream: stream, Subject: filter}
		}
	}
}

// CountUnreadable counts err on unreadable, under stream and writer fanout, where it is a next
// read (bus.Client.NextBySubject) whose filter the stream's leader shows a message on and cannot
// load (bus.ErrUnreadableSubject), and answers err. The bus counts nothing of it; each caller reads
// again at its own interval, so each such read is counted once.
func CountUnreadable(unreadable *metrics.Counter, stream string, err error) error {
	if errors.Is(err, bus.ErrUnreadableSubject) {
		unreadable.Inc([2]string{"stream", stream}, [2]string{"writer", guardWriter})
	}
	return err
}

// seqGone answers nil where stream no longer holds a message at seq, which a read of it at the
// stream's leader answered "no message" for: seq is below the stream's first sequence or on its
// deleted list (readGap). At any other sequence the leader holds a message it could not load, and
// the read decides nothing (ErrUndecided).
func seqGone(ctx context.Context, js jetstream.JetStream, stream string, seq uint64) error {
	gap, err := readGap(ctx, js, stream)
	if err != nil {
		return fmt.Errorf("store: weigh the read of %s at %d that answered no message: %w", stream, seq, err)
	}
	if seq < gap.first || gap.deleted[seq] {
		return nil
	}
	return fmt.Errorf("store: %w: %s's leader answered no message at %d, which is neither below its first sequence %d nor on its deleted list", ErrUndecided, stream, seq, gap.first)
}
