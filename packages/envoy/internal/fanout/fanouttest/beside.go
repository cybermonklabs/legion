package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	copiesPoll   = time.Second
	clocksWithin = time.Minute
)

// Beside are the log and the mailboxes of services that run already. Others write to both, and entries of both
// can have gone, so nothing is read from how many they hold.
type Beside struct {
	log, mailboxes jetstream.Stream
}

// OpenBeside opens the log on the connection log, and the mailboxes on mailboxes.
func OpenBeside(ctx context.Context, log, mailboxes *nats.Conn) (*Beside, error) {
	b := &Beside{}
	for _, open := range []struct {
		conn *nats.Conn
		name string
		into *jetstream.Stream
	}{{log, bus.Stream, &b.log}, {mailboxes, native.MailboxStream, &b.mailboxes}} {
		js, err := jetstream.New(open.conn)
		if err != nil {
			return nil, err
		}
		if *open.into, err = openStream(ctx, js, open.name); err != nil {
			return nil, fmt.Errorf("open %s: %w", open.name, err)
		}
	}
	return b, nil
}

// LastCopy is the number of the newest entry of the mailboxes.
func (b *Beside) LastCopy(ctx context.Context) (uint64, error) {
	info, err := b.mailboxes.Info(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the last number of %s: %w", native.MailboxStream, err)
	}
	return info.State.LastSeq, nil
}

// AwaitCopies reads the mailboxes past the number after. It returns CopyWithin after they hold each copy that l
// owes, in which a second one would show, or once none of these came for LostAfter, or with what they hold at the
// end of waiting. The time without a copy begins with the call, and not with the last message, so that fan-out
// may start again after the load and write for longer than LostAfter.
func (b *Beside) AwaitCopies(ctx, waiting context.Context, w *Window, l *Loaded, after uint64) ([]StoredCopy, error) {
	owed, _ := owedTo(w.As(l))
	missing, seen := 0, map[string][]bool{}
	for session, o := range owed {
		missing, seen[session] = missing+len(o.seqs), make([]bool, len(o.seqs))
	}
	var copies []StoredCopy
	came := time.Now()
	for {
		last, err := b.LastCopy(ctx)
		var more []StoredCopy
		if err == nil {
			more, err = readCopies(ctx, b.mailboxes, after, last)
		}
		if err == nil {
			copies, after = append(copies, more...), max(after, last)
			for _, c := range more {
				if o := owed[c.Session]; o != nil {
					if i, isOwed := slices.BinarySearch(o.seqs, c.LogSeq); isOwed && !seen[c.Session][i] {
						seen[c.Session][i], came = true, time.Now()
						missing--
					}
				}
			}
		}
		quiet := time.Since(came)
		if waiting.Err() != nil || ctx.Err() != nil || quiet > LostAfter || err == nil && missing == 0 && quiet > CopyWithin {
			return copies, err
		}
		select {
		case <-time.After(copiesPoll):
		case <-waiting.Done():
		}
	}
}

// LogTimes reads when the log stored each of its numbers from from to to, in nanoseconds since 1970. An entry that
// is gone has the time of the next one.
func (b *Beside) LogTimes(ctx context.Context, from, to uint64) ([]int64, error) {
	times := make([]int64, 0, to-from+1)
	err := eachHeader(ctx, b.log, from, to, func(_ jetstream.Msg, meta *jetstream.MsgMetadata) error {
		for uint64(len(times)) <= meta.Sequence.Stream-from {
			times = append(times, meta.Timestamp.UnixNano())
		}
		return nil
	})
	return times, err
}

// WatchClocks is Sets.WatchClocks for the two servers that lead the log and the mailboxes. While a stream has no
// leader it asks again, for a minute at most.
func (b *Beside) WatchClocks(ctx context.Context) (stop func() ([]ClockReading, error), err error) {
	return watchClocks(ctx, func(ctx context.Context) (ClockReading, error) {
		asking, stop := context.WithTimeout(ctx, clocksWithin)
		defer stop()
		for {
			reading, err := b.readClocks(asking)
			if err == nil {
				return reading, nil
			}
			select {
			case <-time.After(time.Second):
			case <-asking.Done():
				return reading, err
			}
		}
	})
}

func (b *Beside) readClocks(ctx context.Context) (ClockReading, error) {
	reading := ClockReading{At: time.Now(), Ahead: make([]float64, 2), Unknown: make([]float64, 2)}
	for i, stream := range []jetstream.Stream{b.log, b.mailboxes} {
		err := reading.read(i, func() (time.Time, error) {
			info, err := stream.Info(ctx)
			switch {
			case err != nil:
				return time.Time{}, fmt.Errorf("ask the leader of %s for its time: %w", stream.CachedInfo().Config.Name, err)
			case info.TimeStamp.IsZero():
				return time.Time{}, errors.New("the servers do not say when they answer")
			}
			return info.TimeStamp, nil
		})
		if err != nil {
			return reading, err
		}
	}
	return reading, nil
}
