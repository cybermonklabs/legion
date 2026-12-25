package nativeclient

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/connend"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsdial"
	"github.com/sjawhar/envoy/positions"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/publish"
)

// A Session reaches NATS through one link for each context: the context's own connection, whose
// inbox prefix is the context's reply prefix (native.SessionReplyPrefix), so every reply it takes
// comes under that prefix, which the context's grant lets it subscribe. The session subscribes
// <prefix>.*, the one-token reply subjects of its own requests, and nats.go's request mux
// subscribes <prefix>.<nuid>.* for the replies of the connection's position and presence writes,
// position reads and sends, so each reply reaches the connection once. natsLink is the real link
// over nats.go; a test hands the session a link of its own through dialFunc.

// messageBuffer is how many messages a connection holds for its session, from the moment it
// subscribes, before the session takes them: nats.go drops a message a full buffer cannot take, as
// a slow consumer's, and the machine reads again what a dropped frame or answer leaves it missing.
const messageBuffer = 8192

// link is one context's connection as a Session drives it.
type link interface {
	// Subscribe subscribes each of subjects, in order, and confirms the subscriptions with a flush
	// under ctx. The messages they take wait, in the order the connection took them, until
	// Forward hands them on.
	Subscribe(ctx context.Context, subjects []string) error
	// Forward hands deliver each message the subscriptions took, in the order the connection took
	// them, until deliver reports false, the link is closed or its connection reconnected, and
	// then returns.
	Forward(deliver func(*nats.Msg) bool)
	// DrainBarrier flushes, then queues marker behind every message the link took before the
	// flush completed. Forward delivers that same marker in order.
	DrainBarrier(ctx context.Context, marker *nats.Msg) error
	// Publish sends msg.
	Publish(msg *nats.Msg) error
	// Request sends a request of data on subject and returns its one reply, which comes under the
	// context's reply prefix through nats.go's request mux, within ctx.
	Request(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
	// Store publishes body to subject under msgID as its Nats-Msg-Id, into ENVOY_NOTIFICATIONS,
	// and answers the stream's acknowledgement as package publish names it
	// (publish.SessionSender).
	Store(ctx context.Context, subject, msgID string, body []byte) (publish.Stored, error)
	// MaxPayload is the largest message the server takes from the connection.
	MaxPayload() int64
	// ReadPosition reads the context's position (readPosition).
	ReadPosition(ctx context.Context) (positionRead, error)
	// WritePosition writes the context's position p by a compare-and-set on revision
	// (positions.UpdateNative) and returns the revision the bucket stored it at.
	WritePosition(ctx context.Context, p native.NativePosition, revision uint64) (uint64, error)
	// WritePresence writes the session's presence record p (presence.Write).
	WritePresence(ctx context.Context, p native.Presence) error
	// Close closes the connection.
	Close()
}

// linkEvents are what a link tells its session as they happen, each on a goroutine of the
// link's own: lost, once, when the connection closes or reconnects, and failed for each
// asynchronous error the connection reports, a permissions violation among them.
type linkEvents struct {
	lost   func()
	failed func(error)
}

// dialFunc dials the connection of context cid under ctx.
type dialFunc func(ctx context.Context, cid string, events linkEvents) (link, error)

// natsLink is a context's nats.go connection.
type natsLink struct {
	conn     *nats.Conn
	sid, cid string
	// sender stores the session's sends on the connection, and reads the server's refusal of
	// each under the connection's grant from its asynchronous errors.
	sender *publish.SessionSender
	// msgs is where every subscription of the link puts its messages, so they keep the one order
	// the connection took them in; stop ends Forward.
	msgs chan *nats.Msg
	stop chan struct{}
	once sync.Once
}

// dialNATS is the dial of cfg's servers through natsdial, under cfg.Plan on clk: the caller's
// options, then the context's reply prefix as the connection's inbox prefix, then the connection's
// name: the name the caller's options give, a space and this binary's build
// (buildversion.ConnectionBuild), or that name alone in a binary that names no build. That is the
// form of every other client of the module (internal/bus) and of the TypeScript library's
// clientConnectionName, since legacy-subjects-gate.sh reads each connection's build from the end of
// its name in the hub's census of connections; so a session's every dial goes through here: its
// first, its dial again after a lost connection, and a new context's on ChangeScope. The connection
// does not reconnect by itself (natsdial), and a reconnect that a holder of the connection forces
// (nats.Conn.ForceReconnect, which ignores AllowReconnect) ends the link as a close does: the
// subscriptions of a resumed connection missed what the server sent while it was away, so the
// session dials again on its own period and reads a new tail first. Each send's acknowledgement
// waits StoreAnswer on clk.
func dialNATS(cfg *SessionConfig, clk Clock) dialFunc {
	build := buildversion.ConnectionBuild()
	named := func(o *nats.Options) error {
		if build != "" {
			o.Name += " " + build
		}
		return nil
	}
	return func(ctx context.Context, cid string, events linkEvents) (link, error) {
		prefix, err := native.SessionReplyPrefix(cfg.Session, cid)
		if err != nil {
			return nil, fmt.Errorf("nativeclient: %w", err)
		}
		opts := append(slices.Clip(cfg.NATS), nats.CustomInboxPrefix(prefix), named, nats.NoReconnect())
		conn, err := natsdial.Connect(ctx, cfg.Servers, cfg.Plan, natsdial.Options{
			Clock:    clk,
			Resolver: cfg.Resolver,
			Dialer:   cfg.Dialer,
			NATS:     opts,
		})
		if err != nil {
			return nil, err
		}
		failed := conn.ErrorHandler()
		conn.SetErrorHandler(func(c *nats.Conn, sub *nats.Subscription, err error) {
			events.failed(err)
			if failed != nil {
				failed(c, sub, err)
			}
		})
		sender, err := publish.NewSessionSender(conn, publish.Options{AcknowledgementWait: cmp.Or(cfg.StoreAnswer, DefaultStoreAnswer), Clock: clk})
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("nativeclient: %w", err)
		}
		l := &natsLink{conn: conn, sid: cfg.Session, cid: cid, sender: sender, msgs: make(chan *nats.Msg, messageBuffer), stop: make(chan struct{})}
		connend.AtCloseOrReconnect(conn, events.lost)
		return l, nil
	}
}

func (l *natsLink) Subscribe(ctx context.Context, subjects []string) error {
	for _, subject := range subjects {
		if _, err := l.conn.ChanSubscribe(subject, l.msgs); err != nil {
			return fmt.Errorf("nativeclient: subscribe to %s: %w", subject, err)
		}
	}
	if err := l.conn.FlushWithContext(ctx); err != nil {
		return fmt.Errorf("nativeclient: confirm the subscriptions: %w", err)
	}
	return nil
}

func (l *natsLink) Forward(deliver func(*nats.Msg) bool) {
	for {
		select {
		case <-l.stop:
			return
		case msg := <-l.msgs:
			// A reconnect ends the link (dialNATS), but the session hears of it on another
			// goroutine, so the resumed connection can resubscribe and take messages before the
			// session closes the link. nats.go counts the reconnect before it resubscribes, so a
			// message taken while the count is 0 came on the connection the session dialed.
			if l.conn.Stats().Reconnects != 0 || !deliver(msg) {
				return
			}
		}
	}
}

func (l *natsLink) DrainBarrier(ctx context.Context, marker *nats.Msg) error {
	if err := l.conn.FlushWithContext(ctx); err != nil {
		return err
	}
	select {
	case l.msgs <- marker:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-l.stop:
		return nats.ErrConnectionClosed
	}
}

func (l *natsLink) Publish(msg *nats.Msg) error {
	return l.conn.PublishMsg(msg)
}

func (l *natsLink) Request(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return l.conn.RequestWithContext(ctx, subject, data)
}

func (l *natsLink) Store(ctx context.Context, subject, msgID string, body []byte) (publish.Stored, error) {
	return l.sender.Send(ctx, subject, msgID, body)
}

func (l *natsLink) MaxPayload() int64 {
	return l.conn.MaxPayload()
}

func (l *natsLink) ReadPosition(ctx context.Context) (positionRead, error) {
	return readPosition(ctx, l.conn, l.sid, l.cid)
}

func (l *natsLink) WritePosition(ctx context.Context, p native.NativePosition, revision uint64) (uint64, error) {
	return positions.UpdateNative(ctx, l.conn, p, revision)
}

func (l *natsLink) WritePresence(ctx context.Context, p native.Presence) error {
	_, err := presence.Write(ctx, l.conn, l.sid, p)
	return err
}

func (l *natsLink) Close() {
	l.once.Do(func() {
		close(l.stop)
		l.conn.Close()
	})
}

// positionRead is what a read of a context's position found: the position its key holds and that
// position's value as the bucket holds it, both nil when the key holds none, and the key's
// revision, the sequence of its last message, 0 when its subject holds nothing.
type positionRead struct {
	Position *native.NativePosition
	Value    []byte
	Revision uint64
}

// holds says the read found p, byte for byte as its writer encodes it.
func (r positionRead) holds(p native.NativePosition) bool {
	value, err := native.EncodeNativePosition(p)
	return err == nil && r.Value != nil && string(value) == string(r.Value)
}

// positionsStream is the stream behind the positions bucket, which a direct get names.
const positionsStream = "KV_" + native.PositionsBucket

// The headers of a direct get's answer the read takes (nats-server's direct get), the header that
// marks a KV delete or purge marker (nats.go v1.55.0 jetstream/kv.go), and the status of the
// empty reply NATS sends to a request of the session's that no responder took.
const (
	statusHeader      = "Status"
	descriptionHeader = "Description"
	notFoundStatus    = "404"
	noRespondersCode  = "503"
	kvOperationHeader = "KV-Operation"
)

// readPosition reads session sid's context cid's position on conn: one direct get of the exact
// key, $JS.API.DIRECT.GET.KV_envoy_session_positions.<key subject>, the key subject from
// native.NativePositionKeySubject, which the context's grant names alone, so the read follows the
// key builder wherever it puts the key. A key with no message, or whose last message is a delete
// or purge marker, holds no position.
//
// Any replica can answer a direct get, so Session confirms a stored record at the leader before
// using it as the floor of later writes.
func readPosition(ctx context.Context, conn *nats.Conn, sid, cid string) (positionRead, error) {
	key, err := native.NativePositionKeySubject(sid, cid)
	if err != nil {
		return positionRead{}, fmt.Errorf("nativeclient: %w", err)
	}
	subject, err := native.NativePositionDirectGetSubject(sid, cid)
	if err != nil {
		return positionRead{}, fmt.Errorf("nativeclient: %w", err)
	}
	msg, err := conn.RequestWithContext(ctx, subject, nil)
	if errors.Is(err, nats.ErrNoResponders) {
		return positionRead{}, fmt.Errorf("nativeclient: read the position %s: no stream answered: %w", key, err)
	}
	if err != nil {
		return positionRead{}, fmt.Errorf("nativeclient: read the position %s: %w", key, err)
	}
	return positionAnswer(key, msg)
}

// positionAnswer is what msg, the answer to the direct get of key subject key, says the key holds:
// a 404 status is a key with no message, and a message whose header names a KV operation is a
// delete or purge marker, which holds no position but has a revision.
func positionAnswer(key string, msg *nats.Msg) (positionRead, error) {
	op := "nativeclient: read the position " + key
	if len(msg.Data) == 0 {
		switch status := msg.Header.Get(statusHeader); status {
		case notFoundStatus:
			return positionRead{}, nil
		case "":
		default:
			return positionRead{}, fmt.Errorf("%s: the stream answered %s %s", op, status, msg.Header.Get(descriptionHeader))
		}
	}
	if stream, subject := msg.Header.Get(native.HeaderNatsStream), msg.Header.Get(native.HeaderNatsSubject); stream != positionsStream || subject != key {
		return positionRead{}, fmt.Errorf("%s: the answer names %q of %q", op, subject, stream)
	}
	revision, err := strconv.ParseUint(msg.Header.Get(native.HeaderNatsSequence), 10, 64)
	if err != nil || revision == 0 {
		return positionRead{}, fmt.Errorf("%s: the answer names no revision: %q", op, msg.Header.Get(native.HeaderNatsSequence))
	}
	if msg.Header.Get(kvOperationHeader) != "" {
		return positionRead{Revision: revision}, nil
	}
	p, err := native.DecodeNativePosition(msg.Data)
	if err != nil {
		return positionRead{}, fmt.Errorf("%s: %w", op, err)
	}
	return positionRead{Position: &p, Value: msg.Data, Revision: revision}, nil
}
