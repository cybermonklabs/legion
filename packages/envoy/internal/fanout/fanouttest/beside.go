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
)

// TakeoverWithin is the longest that a slice may take to go on in another process once its own has ended. It is what
// fan-out is held to, and not how long a takeover took when one was timed.
const TakeoverWithin = 15 * time.Second

// SecondWithin is how long after the owed copies a second one can still come: where their slice is taken just then, as
// late as it may be, the process that takes it writes its copies within CopyWithin, as any other does.
const SecondWithin = TakeoverWithin + CopyWithin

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
	info, err := b.mailboxes.state(ctx)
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

// ListsAt finds where the day's list changes of w stand in the log after a load that began at began, for
// Loaded.ListSeqs, and how many of them have no entry among entries, which are in the log's order. decoder reads them.
func (w *Window) ListsAt(decoder route.ListDecoder, began time.Time, entries []StoredList) (seqs []uint64, absent int, err error) {
	by := map[string][]route.ListEntry{}
	for _, entry := range entries {
		list, err := decoder.DecodeList(entry.Subject, entry.Header, entry.Body)
		if err != nil {
			return nil, 0, fmt.Errorf("read the list at %d of the log: %w", entry.Seq, err)
		}
		list.Seq, list.StoredAt = entry.Seq, entry.StoredAt
		by[list.Session] = append(by[list.Session], list)
	}
	return w.stood(began, by)
}

// ListsStood finds where the day's list changes of w came into the log past the number after, in a load that began at
// began, for Loaded.ListSeqs, and gives the entries that it found there. decoder reads them. It reads on for a while,
// for those of changes at the load's end, and where that fails it gives what it has beside the error.
func (b *Beside) ListsStood(ctx context.Context, decoder route.ListDecoder, w *Window, began time.Time, after uint64) ([]uint64, []StoredList, error) {
	if len(w.listChanges()) == 0 {
		return nil, nil, nil
	}
	var stored []StoredList
	for until := time.Now().Add(listsWithin); ; {
		info, readErr := b.log.state(ctx)
		if readErr == nil {
			readErr = b.log.eachEntry(ctx, native.SessionListPrefix+">", false, after+1, info.State.LastSeq, func(entry jetstream.Msg, meta *jetstream.MsgMetadata) error {
				after = meta.Sequence.Stream
				stored = append(stored, StoredList{Seq: after, Subject: entry.Subject(), StoredAt: meta.Timestamp.UnixNano(), Header: entry.Headers(), Body: entry.Data()})
				return nil
			})
		}
		seqs, absent, err := w.ListsAt(decoder, began, stored)
		if err = errors.Join(readErr, err); err != nil || absent == 0 || time.Now().After(until) {
			return seqs, stored, err
		}
		select {
		case <-time.After(copiesPoll):
		case <-ctx.Done():
			return seqs, stored, ctx.Err()
		}
	}
}

// CopiesPast reads what the mailboxes hold past the number after.
func (b *Beside) CopiesPast(ctx context.Context, after uint64) ([]StoredCopy, error) {
	last, err := b.LastCopy(ctx)
	if err != nil {
		return nil, err
	}
	return readCopies(ctx, b.mailboxes, after, last)
}

// AwaitCopies reads the mailboxes past the number after. It returns CopyWithin after they hold each copy that l
// owes, or once none of these came for LostAfter, or with what they hold at the end of waiting. A second copy can
// come later still, for SecondWithin, and only CopiesPast then shows it. The time without a copy begins with the
// call, and not with the last message, so that fan-out may start again after the load and write for longer than
// LostAfter.
func (b *Beside) AwaitCopies(ctx, waiting context.Context, w *Window, l *Loaded, after uint64) ([]StoredCopy, error) {
	owed, _ := owedTo(w.As(l))
	missing, seen := 0, map[string][]bool{}
	for session, o := range owed {
		missing, seen[session] = missing+len(o.seqs), make([]bool, len(o.seqs))
	}
	var copies []StoredCopy
	came := time.Now()
	for {
		more, err := b.CopiesPast(ctx, after)
		copies = append(copies, more...)
		for _, c := range more {
			after = c.Seq
			if o := owed[c.Session]; o != nil {
				if i, isOwed := slices.BinarySearch(o.seqs, c.LogSeq); isOwed && !seen[c.Session][i] {
					seen[c.Session][i], came = true, time.Now()
					missing--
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
	err := b.log.eachHeader(ctx, from, to, func(_ jetstream.Msg, meta *jetstream.MsgMetadata) error {
		for uint64(len(times)) <= meta.Sequence.Stream-from {
			times = append(times, meta.Timestamp.UnixNano())
		}
		return nil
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
			info, err := stream.ofLeader(asking)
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
