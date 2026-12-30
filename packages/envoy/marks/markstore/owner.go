package markstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/topology"
)

// ErrNoStore is wrapped by the error of an act that needs the identity of the store of marks, where the
// owner has no reader there or its reader carries none. Nobody could tell a loss of a mark that is set then.
var ErrNoStore = errors.New("the owner's reader does not name the store of marks")

const readerBatch = 256

// Behind is the error of Changes where a wait brought nothing, and the owner's reader has values to bring after it. That
// can be a moment: another process of the owner has just set the reader back. A reader that stays at one number stands
// still. The server that leads it may be unable to open the block of the store that holds the next value. Then a mark
// behind it that the owner does not expect stays unseen, and keeps the roles of an agent that has crashed.
//
// It says nothing about any key. Delivered is the number in Stream of the last value that the reader has brought, 0 for
// none since it was set back. A reader that was made again has another Created. Store is the identity of the store that the reader
// is in, as Owner.Store has it. It is empty for the readers of the answers, which name none.
//
// An operator of NATS finds the server that leads the reader with "nats consumer info <Stream> <Reader>", and lets another one lead it
// with "nats consumer cluster step-down <Stream> <Reader>". Where the reader then brings the rest, the first server has a damaged copy
// of the stream, to repair before it leads again. Where it does not, a request to $JS.API.STREAM.MSG.GET.<Stream> with
// {"seq":<Delivered+1>,"next_by_subj":"$KV.<bucket>.<the reader's keys>"} asks the leader of the stream for the next value. If it finds
// none, it cannot open the block either, and fan-out's log names each mark that it cannot read. "envoy-infra fanout marks end" ends one
// whose agent is gone.
type Behind struct {
	Owner, Stream, Reader, Store string
	Pending, Delivered           uint64
	Created                      time.Time
}

func (b *Behind) Error() string {
	return fmt.Sprintf("the reader %s of %s in %s has %d values to bring after number %d, and a wait brought none", b.Reader, b.Owner, b.Stream, b.Pending, b.Delivered)
}

// Connect opens one connection to NATS as the owner, and ends with ctx. The connection never comes back once it is closed:
// it has nats.NoReconnect and nats.ReconnectBufSize(-1), and nobody calls its ForceReconnect, as a keeper of credentials
// does (bus.Connect). Else a process that stood still between a look and its write could store the write days later, over
// an end that has gone by its age. Each call brings a fresh credential. The owner's side closes what it no longer uses.
type Connect func(ctx context.Context) (*nats.Conn, error)

// Owner is one owner's side of the marks: its own keys in the store of marks, and the answers of fan-out and
// the role service to them. It keeps nothing of what it finds, so any number of processes of the owner and
// of goroutines may use one beside the other. marks.Agent judges each Look.
//
// It opens its connection at its first call and another one once that is gone, one at a time. A write goes only over the
// connection of the look that it rests on.
type Owner struct {
	name    string
	connect Connect
	buckets map[string]string
	endTTL  time.Duration
	// turn is held by the call that reads or replaces present.
	turn    chan struct{}
	present *client
}

type client struct {
	conn *nats.Conn
	js   jetstream.JetStream
}

// Look is what the owner found under Key.
type Look struct {
	Key native.MarkKeyName
	marks.Found

	connection connection
}

// NewOwner returns the side of owner over the connections that connect opens.
func NewOwner(connect Connect, owner string) (*Owner, error) {
	buckets, err := bucketsOf(owner)
	if err != nil {
		return nil, fmt.Errorf("markstore: %w", err)
	}
	return &Owner{name: owner, connect: connect, buckets: buckets, endTTL: native.MarkEndedTTL, turn: make(chan struct{}, 1)}, nil
}

// Close closes the present connection. No call may follow or be under way.
func (o *Owner) Close() {
	if o.present != nil {
		o.present.conn.Close()
	}
}

func (o *Owner) client(ctx context.Context, op string) (*client, error) {
	select {
	case o.turn <- struct{}{}:
		defer func() { <-o.turn }()
	case <-ctx.Done():
		return nil, &Outage{Op: op, Err: ctx.Err()}
	}
	if o.present != nil {
		if o.present.conn.IsConnected() && o.present.conn.Stats().Reconnects == 0 {
			return o.present, nil
		}
		o.present.conn.Close()
		o.present = nil
	}
	conn, err := o.connect(ctx)
	if err != nil {
		return nil, &Outage{Op: op, Err: err}
	}
	if conn.Opts.AllowReconnect || conn.Opts.ReconnectBufSize >= 0 {
		conn.Close()
		return nil, &Refused{Op: op, Err: errors.New("the connection could come back after it is lost: set nats.NoReconnect and nats.ReconnectBufSize(-1)")}
	}
	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, &Refused{Op: op, Err: err}
	}
	o.present = &client{conn, js}
	return o.present, nil
}

// Store returns the identity of the store of marks, which the owner's reader there carries. An owner asks for
// it before each pass, and compares it with the one in its record.
func (o *Owner) Store(ctx context.Context) (string, error) {
	op := "read the identity of the store of marks for " + o.name
	over, err := o.client(ctx, op)
	if err != nil {
		return "", err
	}
	reader, err := o.reader(ctx, over, native.MarksBucket)
	if errors.Is(err, jetstream.ErrConsumerNotFound) || errors.Is(err, jetstream.ErrStreamNotFound) {
		return "", &Refused{Op: op, Err: fmt.Errorf("%w: %w", ErrNoStore, err)}
	}
	if err != nil {
		return "", &Outage{Op: op, Err: err}
	}
	store := reader.CachedInfo().Config.Metadata[bus.StreamIDMetadataKey]
	if store == "" {
		return "", &Refused{Op: op, Err: ErrNoStore}
	}
	return store, nil
}

// Look asks for one key: the mark of session, the answer of fan-out or of the role service to it, or, with an
// empty session, the owner's complete key. kind is the key's MarkKind. Any server that holds the store can
// answer, also with an older value, and it answers with nothing for a value that it cannot read. A look that
// nobody answers is an Outage.
func (o *Owner) Look(ctx context.Context, kind, session string) (Look, error) {
	op := fmt.Sprintf("look at the %s key of %s under %s", kind, session, o.name)
	bucket, key, err := o.key(kind, session)
	if err != nil {
		return Look{}, &Refused{Op: op, Err: err}
	}
	over, err := o.client(ctx, op)
	if err != nil {
		return Look{}, err
	}
	look := Look{Key: native.MarkKeyName{Kind: kind, Owner: o.name, Session: session}, connection: connection{conn: over.conn}}
	if look.Found, err = directGet(ctx, over.conn, bucket, key); err != nil {
		return Look{}, &Outage{Op: op, Err: err}
	}
	return look, nil
}

// Brought is what one wait for the owner's reader has brought. IsThrough says that the reader had nothing left to bring
// after that: it had come to the end of its store.
type Brought struct {
	Looks     []Look
	IsThrough bool
}

// Changes waits for what the owner's reader brings next in the store that holds the keys of kind, and returns
// nothing where wait passes first. It makes a wake fast, and no more: a value can come late, go to another
// process of the owner, be left out where the server cannot read it, or stay behind a block of the store that
// the server cannot open. So what it does not bring says nothing, and the owner looks at the keys of each agent
// that does not run in each of its passes. An owner that may not ask its reader is Refused: without that, each
// wake would wait for a pass and nobody would know why. A reader that has values to bring and brings none is
// Behind.
func (o *Owner) Changes(ctx context.Context, kind string, wait time.Duration) (Brought, error) {
	op := fmt.Sprintf("read the changes of the %s keys under %s", kind, o.name)
	bucket, err := o.bucket(kind)
	if err != nil {
		return Brought{}, &Refused{Op: op, Err: err}
	}
	over, err := o.client(ctx, op)
	if err != nil {
		return Brought{}, err
	}
	at, before := connection{conn: over.conn}, over.conn.LastError()
	reader, err := o.reader(ctx, over, bucket)
	if err != nil {
		return Brought{}, &Outage{Op: op, Err: err}
	}
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	batch, err := reader.Fetch(1, jetstream.FetchContext(waiting))
	if err != nil {
		return Brought{}, &Outage{Op: op, Err: err}
	}
	brought, err := broughtBy(batch, bucket, at)
	isEmpty := len(brought.Looks) == 0 && (err == nil || errors.Is(err, context.DeadlineExceeded))
	if isEmpty && ctx.Err() == nil {
		next := "$JS.API.CONSUMER.MSG.NEXT.KV_" + bucket + "." + topology.OwnerReaderName(o.name)
		if err = kvpublish.GrantRefusal(over.conn, before, next); err != nil {
			return Brought{}, &Refused{Op: op, Err: err}
		}
		err = o.behind(ctx, op, over, bucket)
		return Brought{IsThrough: err == nil}, err
	}
	if err == nil && len(brought.Looks) > 0 {
		if batch, err = reader.FetchNoWait(readerBatch); err == nil {
			var more Brought
			if more, err = broughtBy(batch, bucket, at); len(more.Looks) > 0 {
				brought = Brought{Looks: append(brought.Looks, more.Looks...), IsThrough: more.IsThrough}
			}
		}
	}
	if err != nil {
		return brought, &Outage{Op: op, Err: err}
	}
	return brought, nil
}

func (o *Owner) behind(ctx context.Context, op string, over *client, bucket string) error {
	reader, err := o.reader(ctx, over, bucket)
	if err != nil {
		return &Outage{Op: op, Err: err}
	}
	now := reader.CachedInfo()
	if now.NumPending == 0 {
		return nil
	}
	return &Behind{Owner: o.name, Stream: now.Stream, Reader: now.Name, Store: now.Config.Metadata[bus.StreamIDMetadataKey], Pending: now.NumPending,
		Delivered: now.Delivered.Stream, Created: now.Created}
}

// Restart sets the owner's reader in the store of marks back to the first number, so that Changes brings every
// key again. So an owner finds a mark that its record does not expect, as one that an old process wrote late.
func (o *Owner) Restart(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	op := "set back the reader of " + o.name
	over, err := o.client(ctx, op)
	if err != nil {
		return err
	}
	if _, err := over.js.ResetConsumerToSequence(ctx, stream, topology.OwnerReaderName(o.name), 1); err != nil {
		return &Outage{Op: op, Err: err}
	}
	return nil
}

// Set writes mark over what at found, and returns its number. store is what Store answered: without it the
// owner sets no mark (ErrNoStore). An end needs none, and goes by itself after native.MarkEndedTTL.
func (o *Owner) Set(ctx context.Context, store string, at Look, mark native.Mark) (uint64, error) {
	op := "set the mark of " + at.Key.Session + " under " + o.name
	switch {
	case mark.State == native.MarkStateEnded:
		op = "end the mark of " + at.Key.Session + " under " + o.name
	case store == "":
		return 0, &Refused{Op: op, Err: ErrNoStore}
	}
	return o.put(ctx, op, at, mark)
}

// SetComplete writes over what at found that every mark of the owner is right in store.
func (o *Owner) SetComplete(ctx context.Context, store string, at Look) (uint64, error) {
	op := "write the complete key of " + o.name
	if store == "" {
		return 0, &Refused{Op: op, Err: ErrNoStore}
	}
	_, write, err := completeWrite(at.connection.conn, o.name, native.Complete{Store: store})
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return o.write(ctx, op, at, native.MarkKindComplete, write)
}

func (o *Owner) put(ctx context.Context, op string, at Look, mark native.Mark) (uint64, error) {
	goesAfter := time.Duration(0)
	if mark.State == native.MarkStateEnded {
		goesAfter = o.endTTL
	}
	_, write, err := markWrite(at.connection.conn, o.name, at.Key.Session, mark, goesAfter)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	return o.write(ctx, op, at, native.MarkKindMark, write)
}

func (o *Owner) write(ctx context.Context, op string, at Look, kind string, write publish) (uint64, error) {
	if at.Key.Kind != kind || at.Key.Owner != o.name {
		return 0, &Refused{Op: op, Err: fmt.Errorf("the look was at the %s key of %s", at.Key.Kind, at.Key.Owner)}
	}
	return written(op, at.connection.conn, at.connection, func() (uint64, error) { return write(ctx, at.Revision) })
}

func (o *Owner) reader(ctx context.Context, over *client, bucket string) (jetstream.Consumer, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	return over.js.Consumer(ctx, "KV_"+bucket, topology.OwnerReaderName(o.name))
}

// bucketsOf names the store of each kind of key that owner reads, as its fixed readers declare them.
func bucketsOf(owner string) (map[string]string, error) {
	readers, err := topology.OwnerReaders("", owner)
	if err != nil {
		return nil, err
	}
	buckets := map[string]string{}
	for _, reader := range readers {
		bucket := strings.TrimPrefix(reader.Stream, "KV_")
		for _, subject := range reader.Consumer.Config.FilterSubjects {
			kind, _, _ := strings.Cut(strings.TrimPrefix(subject, "$KV."+bucket+"."), ".")
			buckets[kind] = bucket
		}
	}
	return buckets, nil
}

func (o *Owner) bucket(kind string) (string, error) {
	bucket, isRead := o.buckets[kind]
	if !isRead {
		return "", fmt.Errorf("an owner reads no key of the kind %q", kind)
	}
	return bucket, nil
}

func (o *Owner) key(kind, session string) (bucket, key string, err error) {
	if bucket, err = o.bucket(kind); err != nil {
		return "", "", err
	}
	switch kind {
	case native.MarkKindComplete:
		key, err = native.CompleteKey(o.name)
	case native.MarkKindMark:
		key, err = native.MarkKey(o.name, session)
	case native.MarkKindMail:
		key, err = native.MailKey(o.name, session)
	case native.MarkKindRoles:
		key, err = native.RolesKey(o.name, session)
	}
	return bucket, key, err
}

func broughtBy(batch jetstream.MessageBatch, bucket string, at connection) (brought Brought, err error) {
	for msg := range batch.Messages() {
		meta, err := msg.Metadata()
		if err != nil {
			return brought, err
		}
		brought.IsThrough = meta.NumPending == 0
		if key, ok := native.ParseMarkKey(strings.TrimPrefix(msg.Subject(), "$KV."+bucket+".")); ok {
			brought.Looks = append(brought.Looks, Look{Key: key, Found: found(meta.Sequence.Stream, msg.Headers(), msg.Data()), connection: at})
		}
	}
	return brought, batch.Error()
}
