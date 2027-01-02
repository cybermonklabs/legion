package state

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ErrReadCutShort means that a pass of Rows did not give every key that the bucket's leader lists. The
// caller drops what the pass gave and starts another.
var ErrReadCutShort = errors.New("state: the pass over a slice's rows and marks was cut short")

var errPassStopped = errors.New("the caller stopped the pass")

const (
	defaultReadWait = 5 * time.Second
	resetAsk        = time.Second
	pullMessages    = 500
	pullBytes       = 4 << 20
	// pullFull is how the server ends a pull whose next message does not fit in pullBytes any more, for
	// which the client has no error of its own.
	pullFull = "Exceeds MaxBytes"
	// pullDone is what the server sends behind the last message of a pull that leaves some of pullBytes. The client doesn't
	// wait for it, so it can come to the next pull, and ends that one. The messages of that pull then wait for the one after.
	pullDone = "Batch Completed"
)

// EntryKind tells a session's row from its behind mark.
type EntryKind int

const (
	RowEntry EntryKind = iota
	BehindEntry
)

// Entry is one key of a slice as Rows gives it, and Written is when the bucket stored it. Ended reports a
// delete marker, so that a caller drops what it knew of the row or mark. Err says why a stored value does not decode: Kind, Session and Revision
// still hold then, and the caller can replace the value.
type Entry struct {
	Kind     EntryKind
	Session  string
	Revision uint64
	Written  time.Time
	Ended    bool
	Row      native.FanoutRow
	Behind   native.FanoutBehind
	Err      error
}

// Rows gives every row, behind mark and end of a mark of slice in one pass of the slice's provisioned
// reader (topology.FanoutRowsReaderName), which it first sets back to the bucket's first number. The pass
// is complete only where the sequence ends without an error: it then reached the newest number that the
// leader names for the rows and for the marks, and gave every key that the leader lists. The reader's own
// count of what is left can be wrong, so it only sizes a pull.
// A pass that ends early gives its error last, with a zero Entry. A key that is written during the pass
// can come twice, and its higher revision counts. Only a reader's leader answers its reset, so a reader
// that is not there, or gets no leader within five seconds, answers nothing, and the pass ends then.
func (s *State) Rows(ctx context.Context, slice int) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		err := s.pass(ctx, slice, func(entry Entry) bool { return yield(entry, nil) })
		if err != nil && !errors.Is(err, errPassStopped) {
			yield(Entry{}, err)
		}
	}
}

// setBack asks once every resetAsk, since a question from before the reader has a leader never gets an answer. A server
// that is only slow takes each question, and one that it took during the pass would set the reader back again. So the
// first answer ends the asking, and the newest question's answer is the one that counts.
func (s *State) setBack(ctx context.Context, stream, reader string) (*jetstream.ConsumerResetResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	type result struct {
		question int
		reset    *jetstream.ConsumerResetResponse
		err      error
	}
	results := make(chan result, s.readWait/resetAsk+2)
	ask := func(question int) {
		reset, err := s.js.ResetConsumerToSequence(ctx, stream, reader, 1)
		results <- result{question, reset, err}
	}
	again := time.NewTicker(resetAsk)
	defer again.Stop()
	newest := 1
	go ask(newest)
	for {
		select {
		case got := <-results:
			if got.question == newest {
				return got.reset, got.err
			}
			again.Stop()
		case <-again.C:
			newest++
			go ask(newest)
		}
	}
}

type pass struct {
	rows, marks              string
	take                     func(Entry) bool
	read                     map[string]struct{}
	delivered, last, pending uint64
}

func (s *State) pass(ctx context.Context, slice int, take func(Entry) bool) error {
	if _, err := native.FanoutOwnerKey(slice); err != nil {
		return err
	}
	stream, reader := "KV_"+s.kv.Bucket(), topology.FanoutRowsReaderName(slice)
	p := &pass{
		rows: s.subject("newest." + strconv.Itoa(slice) + "."), marks: s.subject("behind." + strconv.Itoa(slice) + "."),
		take: take, read: make(map[string]struct{}),
	}
	reset, err := s.setBack(ctx, stream, reader)
	if err != nil {
		return fmt.Errorf("state: set back the reader %s: %w", reader, err)
	}
	filters := append(slices.Clone(reset.Config.FilterSubjects), reset.Config.FilterSubject)
	for _, prefix := range []string{p.rows, p.marks} {
		if !slices.ContainsFunc(filters, func(filter string) bool { return strings.HasPrefix(filter, prefix) }) {
			return fmt.Errorf("state: the reader %s does not read %s>", reader, prefix)
		}
	}
	js, err := bus.JetStreamOn(s.js.Conn())
	if err != nil {
		return err
	}
	pulls, err := js.PullSubscribe("", reader, nats.Bind(stream, reader), nats.SkipConsumerLookup())
	if err != nil {
		return fmt.Errorf("state: pull from the reader %s: %w", reader, err)
	}
	defer func() { _ = pulls.Unsubscribe() }()
	p.pending = reset.NumPending
	for {
		newest, err := s.newestOf(ctx, p.rows, p.marks)
		if err != nil {
			return err
		}
		if p.last >= newest {
			break
		}
		for p.last < newest {
			err := p.pull(ctx, pulls, s.readWait)
			switch {
			case errors.Is(err, errPassStopped):
				return err
			case ctx.Err() != nil:
				return ctx.Err()
			case err != nil:
				return fmt.Errorf("%w: reader %s at number %d of %d: %w", ErrReadCutShort, reader, p.last, newest, err)
			}
		}
	}
	for _, prefix := range []string{p.rows, p.marks} {
		listed, err := s.kv.StoredKeys(ctx, strings.TrimPrefix(prefix, s.subject(""))+">", p.last)
		if err != nil {
			return err
		}
		missed := slices.DeleteFunc(listed, func(key string) bool {
			_, ok := p.read[s.subject(key)]
			return ok
		})
		if len(missed) > 0 {
			return fmt.Errorf("%w: reader %s gave nothing for %d keys that the leader lists, the first %s", ErrReadCutShort, reader, len(missed), missed[0])
		}
	}
	return nil
}

func (s *State) newestOf(ctx context.Context, prefixes ...string) (uint64, error) {
	var newest uint64
	for _, prefix := range prefixes {
		last, err := s.kv.LastRevisionFromLeader(ctx, strings.TrimPrefix(prefix, s.subject(""))+">")
		if err != nil {
			return 0, err
		}
		newest = max(newest, last)
	}
	return newest, nil
}

func (p *pass) pull(ctx context.Context, pulls *nats.Subscription, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	batch, err := pulls.FetchBatch(int(min(max(p.pending, 1), pullMessages)), nats.Context(ctx), nats.PullMaxBytes(pullBytes))
	if err != nil {
		return err
	}
	before := p.delivered
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			return err
		}
		if meta.Sequence.Consumer != p.delivered+1 || meta.Sequence.Stream <= p.last {
			return fmt.Errorf("delivery %d, number %d, came after delivery %d, number %d",
				meta.Sequence.Consumer, meta.Sequence.Stream, p.delivered, p.last)
		}
		p.delivered, p.last, p.pending = meta.Sequence.Consumer, meta.Sequence.Stream, meta.NumPending
		p.read[msg.Subject] = struct{}{}
		entry := p.entry(msg, p.last)
		entry.Written = meta.Timestamp
		if !p.take(entry) {
			return errPassStopped
		}
	}
	err = batch.Error()
	if err != nil && strings.Contains(err.Error(), pullDone) {
		return nil
	}
	if p.delivered == before {
		return errors.Join(errors.New("a pull brought nothing"), err)
	}
	if errors.Is(err, nats.ErrConsumerLeadershipChanged) {
		return err
	}
	if err != nil && !strings.Contains(err.Error(), pullFull) {
		slog.WarnContext(ctx, "fanout: a pull of a slice's rows and marks broke off, and the next one goes on behind it",
			"rows", p.rows, "left", p.pending, "error", err)
	}
	return nil
}

func (p *pass) entry(msg *nats.Msg, revision uint64) Entry {
	entry := Entry{Revision: revision}
	switch msg.Header.Get(operationHeader) {
	case deleteMarker, purgeMarker:
		entry.Ended = true
	}
	if session, ok := strings.CutPrefix(msg.Subject, p.rows); ok {
		entry.Kind, entry.Session = RowEntry, session
		if !entry.Ended {
			entry.Row, entry.Err = native.DecodeFanoutRow(msg.Data)
		}
		return entry
	}
	entry.Kind, entry.Session = BehindEntry, strings.TrimPrefix(msg.Subject, p.marks)
	if !entry.Ended {
		entry.Behind, entry.Err = native.DecodeFanoutBehind(msg.Data)
	}
	return entry
}
