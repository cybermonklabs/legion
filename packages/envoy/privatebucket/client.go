package privatebucket

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// Client is a bus client as Dispatch writes the bucket through it (internal/dispatch/access): the
// server's own client or a command's, which cmd/dispatch wraps where it makes it (NewClient). It
// answers the client's state and its connection as one Connection, which opens the bucket, and it
// hands out no NATS connection, JetStream context or bus handle.
type Client struct {
	bus busClient
}

// busClient is the underlying client. Tests may wrap its JetStream calls to inject faults,
// but callers of Client still receive only an opaque Connection and bounded Handle operations.
type busClient interface {
	Connected() bool
	ConnectsBySeed() bool
	Connection() *nats.Conn
	JS() nats.JetStreamContext
}

// NewClient is client as the bucket's writer holds it.
func NewClient(client busClient) *Client {
	return &Client{bus: client}
}

// Connected reports whether the client has a live NATS connection now (bus.Client.Connected).
func (c *Client) Connected() bool {
	return c.bus.Connected()
}

// ConnectsBySeed reports whether the client connects by an nkey seed (bus.Client.ConnectsBySeed):
// a hub that stores a client's seed holds no private project, so the bucket's writer asks such a
// client for no Connection and refuses the bucket with ErrSeedClient.
func (c *Client) ConnectsBySeed() bool {
	return c.bus.ConnectsBySeed()
}

// Current is the client's connection now, as one Connection. The client replaces its connection
// and the JetStream context on it together, under its lock, so a connection that reads the same
// before and after the read of the context is that context's: a replacement between the two reads
// is read again.
func (c *Client) Current() Connection {
	for {
		conn := c.bus.Connection()
		js := c.bus.JS()
		if c.bus.Connection() == conn {
			return Connection{conn: conn, js: js}
		}
	}
}

// Connection is one connection of a Client (Client.Current): the NATS connection and the
// JetStream context on it, which nothing outside this package reads. A holder of a Handle or of a
// refusal compares it with the client's Current to tell whether the client has replaced its
// connection since, and it opens the bucket on that same connection, so the holder makes its
// cache, refusal and open decisions on one identity. Two Connections are equal when they name the
// same connection; the zero Connection names none.
type Connection struct {
	conn *nats.Conn
	js   nats.JetStreamContext
}

// Ensure opens the bucket on c, within ctx and WriteTimeout, and creates it with
// KeyValueConfig(replicas) where it does not exist (bus.EnsureKeyValue).
// Dispatch ensures it even for an empty reconcile or a delete-only write.
func (c Connection) Ensure(ctx context.Context, replicas int) (Handle, error) {
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	kv, err := bus.EnsureKeyValue(ctx, c.conn, c.js, KeyValueConfig(replicas))
	if err != nil {
		return Handle{}, err
	}
	return Handle{kv: kv, js: c.js}, nil
}

// Open opens the existing bucket on c, within ctx and WriteTimeout, and creates nothing
// (bus.OpenKeyValue): a bucket that does not exist is an error Missing reports, and the hub's
// refusal of the bucket under the connection's grant is one Refused reports.
func (c Connection) Open(ctx context.Context) (Handle, error) {
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	kv, err := bus.OpenKeyValue(ctx, c.conn, c.js, Bucket)
	if err != nil {
		return Handle{}, err
	}
	return Handle{kv: kv, js: c.js}, nil
}

// Handle is a handle on the bucket, opened on one Connection (Connection.Ensure, Connection.Open).
// Each call through it is waited for within its ctx and WriteTimeout. The zero Handle is no handle
// (Opened).
type Handle struct {
	kv bus.KeyValue
	js nats.JetStreamContext
}

// Opened reports whether h is a handle on the bucket rather than the zero Handle.
func (h Handle) Opened() bool {
	return h.kv.Opened()
}

// MaxPayload is the max payload of the connection h is on (nats.Conn.MaxPayload), the limit
// Encode holds a value to before h puts it.
func (h Handle) MaxPayload() int64 {
	return h.kv.Conn().MaxPayload()
}

// StreamState is the bucket stream's generation and last sequence, read together.
// The zero state describes no bucket.
type StreamState struct {
	Created time.Time
	LastSeq uint64
}

// ReadStreamState reads the current generation and last sequence in one bounded STREAM.INFO.
// Each call fetches the stream afresh, so a recreated bucket has its own Created time.
func (h Handle) ReadStreamState(ctx context.Context) (StreamState, error) {
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	info, err := h.kv.ReadStreamState(ctx)
	if err != nil {
		return StreamState{}, err
	}
	return StreamState{Created: info.Created, LastSeq: info.LastSeq}, nil
}

// Get is the value the bucket holds at key, and found false, with no error, where it holds none:
// a key never written, or one deleted. The read is made under the context call hands it
// (bus.KeyValue.GetWithin), so it ends once call has given it up.
func (h Handle) Get(ctx context.Context, key string) (value []byte, found bool, err error) {
	entry, _, err := call(ctx, h, func(ctx context.Context) (nats.KeyValueEntry, error) { return h.kv.GetWithin(ctx, key) })
	if errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return entry.Value(), true, nil
}

// Put writes data at key, and reports whether the write may have reached the bucket (call): a
// failed write that may have reached it can have changed the key. The put is sent under the
// context call hands it (bus.KeyValue.PutWithin), so no part of it is sent once call has given it
// up. A value the bus refuses for its size is an error wrapping ErrValueTooLarge, naming key.
func (h Handle) Put(ctx context.Context, key string, data []byte) (sent bool, err error) {
	_, sent, err = call(ctx, h, func(ctx context.Context) (uint64, error) { return h.kv.PutWithin(ctx, key, data) })
	if errors.Is(err, bus.ErrTooLarge) {
		return sent, fmt.Errorf("%w: the value of key %q: %w", ErrValueTooLarge, key, err)
	}
	return sent, err
}

// The sequence precondition fences writes that raced the reconcile's final stream read.
func (h Handle) PutReconciled(ctx context.Context, data []byte, lastSeq uint64) error {
	message := nats.NewMsg("$KV." + Bucket + "." + ReconciledKey)
	message.Data = data
	message.Header.Set(nats.ExpectedLastSeqHdr, strconv.FormatUint(lastSeq, 10))
	_, _, err := call(ctx, h, func(ctx context.Context) (*nats.PubAck, error) {
		return h.js.PublishMsg(message, nats.Context(ctx))
	})
	return err
}

// The bounded context also stops a delete from being sent after its caller gives up.
func (h Handle) Delete(ctx context.Context, key string) error {
	_, _, err := call(ctx, h, func(ctx context.Context) (struct{}, error) { return struct{}{}, h.kv.DeleteWithin(ctx, key) })
	return err
}

// Scan hands visit the key and the value of each key the bucket holds, read by one watch of every
// key (kvwatch.ScanExistingKeys) within ctx and WriteTimeout, which also bounds the wait for each
// next key. A scan that did not reach the end of the bucket is an error. visit owns each value it
// is handed.
func (h Handle) Scan(ctx context.Context, visit func(key string, value []byte)) error {
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	_, err := kvwatch.ScanExistingKeys(ctx, h.kv, jetstream.AllKeys, "the bucket "+Bucket, WriteTimeout, slog.Default(),
		func(entry kvwatch.Entry) error {
			visit(entry.Key, entry.Value) // each watched message owns its payload (kvwatch.Entry)
			return nil
		})
	return err
}

// call is do, one call on the bucket through h, waited for within ctx and WriteTimeout
// (bus.Bounded), and whether it may have reached the bucket: a call that answered, and one still
// in flight when the wait ended, may have; one the hub refused, nats.go refused before sending it,
// or that never started while nats.go reconnects did not. do is handed the context the wait ends
// with, ctx bounded by WriteTimeout, so a write it sends under that context sends nothing after
// the wait has given it up.
func call[T any](ctx context.Context, h Handle, do func(ctx context.Context) (T, error)) (value T, sent bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, WriteTimeout)
	defer cancel()
	value, answered, err := bus.Bounded(ctx, h.kv.Conn(), func() (T, error) { return do(ctx) })
	unsent := errors.Is(err, bus.ErrReconnecting) || answered && (errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrRefused))
	return value, !unsent, err
}

// ErrSeedClient is the refusal of the bucket to a client that connects by an nkey seed
// (Client.ConnectsBySeed), which the bucket's writer makes without a request: a hub that stores a
// client's seed holds no private project. Refused reports it as it reports the hub's refusal, so
// every caller reads it as the hub's refusal of the bucket, while its text names the seed, since
// no request was sent.
var ErrSeedClient error = seedRefusal{}

// seedRefusal is ErrSeedClient's type, which matches bus.ErrPublishDenied.
type seedRefusal struct{}

func (seedRefusal) Error() string {
	return "this NATS client connects by an nkey seed, so the hub holds no private project and Dispatch asks it for no bucket"
}

func (seedRefusal) Is(target error) bool { return target == bus.ErrPublishDenied }

// Missing reports whether err says the bucket does not exist, however the legacy or the jetstream
// package of nats.go names it (bus.BucketMissing).
func Missing(err error) bool {
	return bus.BucketMissing(err)
}

// Gone reports whether err, a call's failure through a Handle, says the bucket's stream no longer
// exists: the hub answered so (Missing), or nothing answered the call's subject, as no stream
// takes a put, a delete or a direct read of a deleted bucket's keys.
func Gone(err error) bool {
	return bus.BucketMissing(err) || errors.Is(err, nats.ErrNoResponders) ||
		errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

// Refused reports whether err is the hub's refusal of a call on the bucket under the connection's
// grant (bus.ErrPublishDenied), ErrSeedClient among them.
func Refused(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied)
}
