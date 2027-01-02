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
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	copiesPoll   = time.Second
	clocksWithin = 2 * time.Second
	listsWithin  = 10 * time.Second
	askedAgain   = 20
)

// askAgain asks until ask succeeds: a stream has no leader for some seconds after its server stopped, and one unanswered
// question after the load must not cost the play.
func askAgain(ctx context.Context, ask func() error) error {
	for try := 1; ; try++ {
		err := ask()
		if err == nil || try == askedAgain {
			return err
		}
		select {
		case <-time.After(copiesPoll):
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		}
	}
}

// Beside are the log and the mailboxes of services that run already. Others write to both, and entries of both
// can have gone, so nothing is read from how many they hold.
type Beside struct {
	log, mailboxes readStream
}

// OpenBeside opens the log on the connection log, and the mailboxes on mailboxes. It asks each leader for an entry, so
// that a login without that right ends a play before its first message.
func OpenBeside(ctx context.Context, log, mailboxes *nats.Conn) (*Beside, error) {
	b := &Beside{}
	for _, open := range []struct {
		conn *nats.Conn
		name string
		into *readStream
	}{{log, bus.Stream, &b.log}, {mailboxes, native.MailboxStream, &b.mailboxes}} {
		js, err := jetstream.New(open.conn)
		if err != nil {
			return nil, err
		}
		if *open.into, err = openRead(ctx, js, open.name); err != nil {
			return nil, fmt.Errorf("open %s: %w", open.name, err)
		}
		if _, err := open.into.leader.Next(ctx, ">", 1); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return nil, fmt.Errorf("read an entry at the leader of %s, which needs $JS.API.STREAM.MSG.GET: %w", open.name, err)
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

// StoredList is an entry by which the read service wrote a session's list, as the log holds it.
type StoredList struct {
	Seq      uint64      `json:"seq"`
	Subject  string      `json:"subject"`
	StoredAt int64       `json:"stored_at"`
	Header   nats.Header `json:"header"`
	Body     []byte      `json:"body"`
}

// ListsStood finds where the day's list changes of w came into the log past the number after, for Loaded.ListSeqs,
// and gives the entries that it found there. decoder reads them. It waits up to listsWithin for those of changes at
// the load's end.
func (b *Beside) ListsStood(ctx context.Context, decoder route.ListDecoder, w *Window, after uint64) ([]uint64, []StoredList, error) {
	if len(w.listChanges()) == 0 {
		return nil, nil, nil
	}
	for until := time.Now().Add(listsWithin); ; {
		var entries map[string][]route.ListEntry
		var stored []StoredList
		err := askAgain(ctx, func() error {
			info, err := b.log.Info(ctx)
			if err != nil {
				return err
			}
			entries, stored = map[string][]route.ListEntry{}, nil
			return b.log.eachEntry(ctx, jetstream.OrderedConsumerConfig{FilterSubjects: []string{native.SessionListPrefix + ">"}}, after+1, info.State.LastSeq, func(entry jetstream.Msg, meta *jetstream.MsgMetadata) error {
				list, err := decoder.DecodeList(entry.Subject(), entry.Headers(), entry.Data())
				if err != nil {
					return fmt.Errorf("read the list at %d of the log: %w", meta.Sequence.Stream, err)
				}
				list.Seq = meta.Sequence.Stream
				entries[list.Session] = append(entries[list.Session], list)
				stored = append(stored, StoredList{Seq: list.Seq, Subject: entry.Subject(), StoredAt: meta.Timestamp.UnixNano(), Header: entry.Headers(), Body: entry.Data()})
				return nil
			})
		})
		if err != nil {
			return nil, nil, err
		}
		seqs, absent, err := w.stood(entries)
		if err != nil || absent == 0 || time.Now().After(until) {
			return seqs, stored, err
		}
		select {
		case <-time.After(copiesPoll):
		case <-ctx.Done():
			return seqs, stored, ctx.Err()
		}
	}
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
	err := askAgain(ctx, func() error {
		return b.log.eachHeader(ctx, from+uint64(len(times)), to, func(_ jetstream.Msg, meta *jetstream.MsgMetadata) error {
			for uint64(len(times)) <= meta.Sequence.Stream-from {
				times = append(times, meta.Timestamp.UnixNano())
			}
			return nil
		})
	})
	return times, err
}

// WatchClocks is Sets.WatchClocks for the two servers that lead the log and the mailboxes. A stream has no leader for a
// while after its server stopped, so only the first reading has to succeed: a later one that fails says so.
func (b *Beside) WatchClocks(ctx context.Context) (stop func() ([]ClockReading, error), err error) {
	began := false
	return watchClocks(ctx, func(ctx context.Context) (ClockReading, error) {
		reading, err := b.readClocks(ctx)
		if err != nil && began {
			return ClockReading{At: reading.At, Failed: err.Error()}, nil
		}
		began = true
		return reading, err
	})
}

func (b *Beside) readClocks(ctx context.Context) (ClockReading, error) {
	reading := ClockReading{At: time.Now(), Ahead: make([]float64, 2), Unknown: make([]float64, 2)}
	for i, stream := range []readStream{b.log, b.mailboxes} {
		err := reading.read(i, func() (time.Time, error) {
			asking, stop := context.WithTimeout(ctx, clocksWithin)
			defer stop()
			info, err := stream.Info(asking)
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
