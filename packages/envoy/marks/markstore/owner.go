package markstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrUnread is wrapped by the error of a write on a key that did not come in the last full reading, where
// that reading does not prove it missing.
var ErrUnread = errors.New("the last full reading does not prove the key missing")

// ErrNoStore is wrapped by the error of a new mark or of a complete key where the owner's reader does not
// name the store, so that nobody could tell a loss of it later.
var ErrNoStore = errors.New("the reader does not name its store")

// Owner is an owner's side of the store of marks: it reads and writes the keys of this owner alone. One
// goroutine uses an Owner.
type Owner struct {
	name        string
	conn        *nats.Conn
	reader      *Reader
	endTTL      time.Duration
	beforeFetch func(number int)
	last        OwnMarks
}

// OwnMarks is what an owner knows of its keys: its last full reading with every change since. Store is
// the identity of the store, empty where the reader does not name it. Unread counts the values that the
// store holds and that the reader did not give. While it is not 0, a key that is not here is unknown, the
// owner freezes no agent, and it writes neither a missing mark nor its complete key. IsShared says that
// another process of the owner read beside this one (Keys.IsShared): the keys here came with this reading
// and count, and nothing is known of another one until the owner reads again.
type OwnMarks struct {
	Store    string
	Complete Value
	Marks    map[string]Value
	Unread   int
	IsShared bool

	owner      string
	connection uint64
}

// NewOwner returns the side of owner over conn, which must send nothing again after a reconnect
// (nats.ReconnectBufSize(-1)).
func NewOwner(conn *nats.Conn, owner string) (*Owner, error) {
	if err := sendsOnce(conn); err != nil {
		return nil, err
	}
	if _, err := native.CompleteKey(owner); err != nil {
		return nil, fmt.Errorf("markstore: %w", err)
	}
	reader, err := NewReader(conn, native.MarksBucket, owner)
	if err != nil {
		return nil, err
	}
	return &Owner{name: owner, conn: conn, reader: reader, endTTL: native.MarkEndedTTL, beforeFetch: func(int) {}}, nil
}

// ReadAll reads all keys of the owner again (Reader.ReadAll).
func (o *Owner) ReadAll(ctx context.Context) (OwnMarks, error) {
	op := "read all marks of " + o.name
	read := OwnMarks{Marks: map[string]Value{}, owner: o.name, connection: o.conn.Stats().Reconnects}
	keys, info, err := o.reader.readAll(ctx, o.beforeFetch)
	if err != nil {
		return OwnMarks{}, err
	}
	read.Unread, read.IsShared, read.Store = keys.Unread, keys.IsShared, info.Config.Metadata[bus.StreamIDMetadataKey]
	read.take(keys.Keys)
	if err := sameConnection(o.conn, read.of("")); err != nil {
		return OwnMarks{}, &Outage{Op: op, Err: err}
	}
	o.last = read
	return o.known(), nil
}

// Read reads the mark of session by itself, for an end: the owner reads the key, then its own record, and
// ends the mark on what this gave. A server that is behind can answer with an older value, and the store
// refuses the end then.
func (o *Owner) Read(ctx context.Context, session string) (Reading, error) {
	op := "read the mark of " + session + " under " + o.name
	key, err := native.MarkKey(o.name, session)
	if err != nil {
		return Reading{}, &Refused{Op: op, Err: err}
	}
	reading := Reading{Owner: o.name, Session: session, connection: o.conn.Stats().Reconnects}
	stored, err := bus.DirectValue(ctx, bus.JetStreamAPI{Requests: o.conn}, stream, keySubject+key)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		return Reading{}, &Outage{Op: op, Err: err}
	}
	reading.Mark = Value{Data: stored.Data, Revision: stored.Seq}
	return reading, nil
}

// Next waits for changes and returns the owner's keys with them, and the same keys as before where wait
// passes without one.
func (o *Owner) Next(wait time.Duration) (OwnMarks, error) {
	changes, err := o.reader.Next(wait)
	if err != nil {
		return OwnMarks{}, err
	}
	o.last.take(changes)
	return o.known(), nil
}

func (o *Owner) known() OwnMarks {
	known := o.last
	known.Marks = maps.Clone(known.Marks)
	return known
}

func (m *OwnMarks) take(keys []Key) {
	for _, key := range keys {
		switch name, ok := native.ParseMarkKey(key.Name); {
		case !ok:
		case name.Kind == native.MarkKindComplete:
			m.Complete = key.Value
		case key.Data == nil:
			delete(m.Marks, name.Session)
		default:
			m.Marks[name.Session] = key.Value
		}
	}
}

// Of is the reading of one session's mark. isKnown is false where the mark did not come and the reading does
// not prove it missing: the owner writes nothing on it then. It starts the agent where Unread is not 0,
// and reads again where IsShared is true.
func (m OwnMarks) Of(session string) (reading Reading, isKnown bool) {
	reading = m.of(session)
	return reading, reading.Mark.Data != nil || m.isWhole()
}

// IsComplete reports whether the owner's complete key names the store. isKnown is false where the key did
// not come and the reading does not prove it missing, or where the reader does not name the store: that
// tells of no loss, so the owner sets no mark again for it.
func (m OwnMarks) IsComplete() (isComplete, isKnown bool) {
	if m.Store == "" {
		return false, false
	}
	return m.of("").IsComplete(), m.Complete.Data != nil || m.isWhole()
}

// Sessions are the sessions under the owner's marks, in order.
func (m OwnMarks) Sessions() []string { return slices.Sorted(maps.Keys(m.Marks)) }

// isWhole is true where a key that is not here is not in the store.
func (m OwnMarks) isWhole() bool { return !m.IsShared && m.Unread == 0 }

func (m OwnMarks) of(session string) Reading {
	return Reading{Owner: m.owner, Session: session, Store: m.Store, Complete: m.Complete, Mark: m.Marks[session], connection: m.connection}
}

// Set writes mark over what m holds for session, and returns the revision of the mark.
func (o *Owner) Set(ctx context.Context, m OwnMarks, session string, mark native.Mark) (uint64, error) {
	op := "set the mark of " + session + " under " + o.name
	if mark.State == native.MarkStateStands && m.Store == "" {
		return 0, &Refused{Op: op, Err: ErrNoStore}
	}
	reading, isKnown := m.Of(session)
	if !isKnown {
		return 0, &Refused{Op: op, Err: ErrUnread}
	}
	return o.writes().set(ctx, reading, mark)
}

// End ends the mark that at found (Store.End), from Read or from OwnMarks.Of.
func (o *Owner) End(ctx context.Context, at Reading, reason string, when time.Time) (uint64, error) {
	return o.writes().end(ctx, at, reason, when)
}

// SetComplete writes that every mark of the owner is right in the store that m names.
func (o *Owner) SetComplete(ctx context.Context, m OwnMarks) (uint64, error) {
	op := "write the complete key of " + o.name
	switch {
	case m.Store == "":
		return 0, &Refused{Op: op, Err: ErrNoStore}
	case !m.isWhole():
		return 0, &Refused{Op: op, Err: ErrUnread}
	}
	return o.writes().complete(ctx, m.of(""))
}

func (o *Owner) writes() writes {
	return writes{conn: o.conn, endTTL: o.endTTL, first: func(ctx context.Context, _ string, publish publish) (uint64, error) {
		return publish(ctx, 0)
	}}
}
