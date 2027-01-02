package state

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ErrReadCutShort means that a pass of Rows did not give every key that the bucket's leader lists. The
// caller drops what the pass gave and starts another.
var ErrReadCutShort = errors.New("state: the pass over a slice's rows and marks was cut short")

var errPassStopped = errors.New("the caller stopped the pass")

const (
	defaultReadWait = 5 * time.Second
	pullMessages    = 500
	pullBytes       = 4 << 20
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
// that is not there, or has no leader now, answers nothing and the pass ends at its wait of five seconds.
func (s *State) Rows(ctx context.Context, slice int) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		err := s.pass(ctx, slice, func(entry Entry) bool { return yield(entry, nil) })
		if err != nil && !errors.Is(err, errPassStopped) {
			yield(Entry{}, err)
		}
	}
}

func (s *State) setBack(ctx context.Context, stream, reader string) (*jetstream.ConsumerResetResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, s.readWait)
	defer cancel()
	return s.js.ResetConsumerToSequence(ctx, stream, reader, 1)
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
			err := p.pull(ctx, s.js.Conn(), "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+reader, s.readWait)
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

type pullRequest struct {
	Batch    int           `json:"batch"`
	MaxBytes int           `json:"max_bytes"`
	Expires  time.Duration `json:"expires"`
}

// pull sends its request itself, since jetstream pulls only from a consumer that it has looked up, and
// fan-out's login has no right to look one up.
func (p *pass) pull(ctx context.Context, conn *nats.Conn, next string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	size := int(min(max(p.pending, 1), pullMessages))
	request, err := json.Marshal(pullRequest{Batch: size, MaxBytes: pullBytes, Expires: wait * 9 / 10})
	if err != nil {
		return err
	}
	lost := conn.StatusChanged(nats.RECONNECTING, nats.CLOSED)
	defer conn.RemoveStatusListener(lost)
	inbox, replies := conn.NewInbox(), make(chan *nats.Msg, size+1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		return err
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(next, inbox, request); err != nil {
		return err
	}
	before := p.delivered
	var ended error
	for range size {
		var msg *nats.Msg
		select {
		case <-ctx.Done():
			ended = ctx.Err()
		case <-lost:
			ended = nats.ErrDisconnected
		case msg = <-replies:
			ended = pullEnd(msg)
		}
		if ended != nil {
			break
		}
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
	if p.delivered == before {
		return errors.Join(errors.New("a pull brought nothing"), ended)
	}
	if errors.Is(ended, jetstream.ErrConsumerLeadershipChanged) {
		return ended
	}
	if ended != nil && !errors.Is(ended, jetstream.ErrMaxBytesExceeded) && !errors.Is(ended, nats.ErrTimeout) {
		slog.WarnContext(ctx, "fanout: a pull of a slice's rows and marks broke off, and the next one goes on behind it",
			"rows", p.rows, "left", p.pending, "error", ended)
	}
	return nil
}

func pullEnd(msg *nats.Msg) error {
	if msg.Reply != "" {
		return nil
	}
	status, description := msg.Header.Get("Status"), msg.Header.Get("Description")
	switch says := strings.ToLower(description); {
	case status == "408":
		return nats.ErrTimeout
	case strings.Contains(says, "exceeds maxbytes"):
		return jetstream.ErrMaxBytesExceeded
	case strings.Contains(says, "leadership change"):
		return jetstream.ErrConsumerLeadershipChanged
	}
	return fmt.Errorf("the server ended the pull: %s %s", status, description)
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
