package publishertest

import (
	"cmp"
	"context"
	"log/slog"
	"reflect"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ConnectOption is one setting of the connection that Dial opens.
type ConnectOption struct {
	option bus.ConnectOption
}

// WithName names the connection in the server's connection list.
func WithName(name string) ConnectOption { return ConnectOption{bus.WithName(name)} }

// WithLogger sends the connection's own log lines to logger.
func WithLogger(logger *slog.Logger) ConnectOption { return ConnectOption{bus.WithLogger(logger)} }

// WithEnvironment reads the connection's credentials from environment.
func WithEnvironment(environment func(string) (string, bool)) ConnectOption {
	return ConnectOption{bus.WithEnvironment(environment)}
}

// WithInboxPrefix allocates the connection's reply and delivery inboxes under prefix.
func WithInboxPrefix(prefix string) ConnectOption { return ConnectOption{bus.WithInboxPrefix(prefix)} }

// WithConnectInBackground returns the publisher before its connection is up.
func WithConnectInBackground() ConnectOption { return ConnectOption{bus.WithConnectInBackground()} }

// WithPromptReconnect starts each reconnect attempt without the ordinary delay.
func WithPromptReconnect() ConnectOption { return ConnectOption{bus.WithPromptReconnect()} }

// WithReplicas sets how many copies the notification stream has where the publisher declares it.
func WithReplicas(copies int) ConnectOption { return ConnectOption{bus.WithReplicas(copies)} }

// WithReconnectWait sets the time between two attempts to reconnect.
func WithReconnectWait(wait time.Duration) ConnectOption {
	return ConnectOption{bus.WithReconnectWait(wait)}
}

// WithWriteDeadline ends a write that has not finished within deadline, and the connection with it.
func WithWriteDeadline(deadline time.Duration) ConnectOption {
	return ConnectOption{bus.WithWriteDeadline(deadline)}
}

// WithSilentCutDetection gives up a connection whose server stops answering pings, and dials again.
func WithSilentCutDetection() ConnectOption { return ConnectOption{bus.WithSilentCutDetection()} }

// Answered lets the connection's start and each of its requests wait until the test gives up.
func Answered(t testing.TB) []ConnectOption {
	t.Helper()
	settings := bustest.Answered(t)
	options := make([]ConnectOption, len(settings))
	for i, setting := range settings {
		options[i] = ConnectOption{setting}
	}
	return options
}

// Dial opens a publisher on urls as options set, and answers the error of a hub it cannot reach.
// The caller closes it.
func Dial(urls []string, options ...ConnectOption) (*envoybus.Publisher, error) {
	return dial(bus.Connect, urls, options)
}

// DialOwner is Dial for a publisher that also declares the notification stream, as its owner does.
func DialOwner(urls []string, options ...ConnectOption) (*envoybus.Publisher, error) {
	return dial(bus.ConnectOwningStream, urls, options)
}

func dial(connect func([]string, ...bus.ConnectOption) (*bus.Client, error), urls []string, options []ConnectOption) (*envoybus.Publisher, error) {
	settings := make([]bus.ConnectOption, len(options))
	for i, option := range options {
		settings[i] = option.option
	}
	client, err := connect(urls, settings...)
	if err != nil {
		return nil, err
	}
	publisher := new(envoybus.Publisher)
	value := reflect.ValueOf(publisher).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		if field.Type() == reflect.TypeFor[*bus.Client]() {
			reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Set(reflect.ValueOf(client))
			return publisher, nil
		}
	}
	client.Close()
	panic("publishertest: envoybus.Publisher holds no bus client")
}

// Close closes publisher and waits until its connection and its stream keeper have ended.
func Close(t testing.TB, publisher *envoybus.Publisher) {
	t.Helper()
	bustest.Close(t, clientOf(publisher))
}

func clientOf(publisher *envoybus.Publisher) *bus.Client {
	client := clientWithin(reflect.ValueOf(publisher))
	if client == nil {
		panic("publishertest: the publisher holds no bus client")
	}
	return client
}

func withinRequestWait(client *bus.Client) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), cmp.Or(client.RequestWait(), bus.RequestTimeout))
}

// ConsumerInfo reads the notification stream's consumer name on publisher's connection, within the
// wait of one request. Its error matches envoybus.ErrConsumerNotFound where the stream has none.
func ConsumerInfo(publisher *envoybus.Publisher, name string) (*envoybus.ConsumerInfo, error) {
	client := clientOf(publisher)
	ctx, cancel := withinRequestWait(client)
	defer cancel()
	return publicConsumerInfo(client.DispatchDurable(name).Info(ctx))
}

// AddConsumer declares the durable config names on the notification stream, as a previous build or
// another process would, on publisher's connection and within the wait of one request.
func AddConsumer(publisher *envoybus.Publisher, config envoybus.ConsumerConfig) (*envoybus.ConsumerInfo, error) {
	client := clientOf(publisher)
	ctx, cancel := withinRequestWait(client)
	defer cancel()
	return publicConsumerInfo(client.DispatchDurable(config.Durable).Create(ctx, bus.DispatchConsumerConfig(config)))
}

// DeleteConsumer deletes the notification stream's consumer name on publisher's connection, within
// the wait of one request.
func DeleteConsumer(publisher *envoybus.Publisher, name string) error {
	return clientOf(publisher).JS().DeleteConsumer(bus.Stream, name)
}

// DeleteConsumerWithin is DeleteConsumer with ctx as the request's bound. It sends its request once
// and does not wait for a connection that is down.
func DeleteConsumerWithin(ctx context.Context, publisher *envoybus.Publisher, name string) error {
	return clientOf(publisher).JS().DeleteConsumer(bus.Stream, name, natsgo.Context(ctx))
}

func publicConsumerInfo(info *bus.DispatchConsumerInfo, err error) (*envoybus.ConsumerInfo, error) {
	if info == nil {
		return nil, err
	}
	return &envoybus.ConsumerInfo{
		Stream: info.Stream, Name: info.Name, Created: info.Created, Config: envoybus.ConsumerConfig(info.Config),
		Delivered: envoybus.ConsumerSequence(info.Delivered), AckFloor: envoybus.ConsumerSequence(info.AckFloor),
		NumAckPending: info.NumAckPending, NumRedelivered: info.NumRedelivered, NumWaiting: info.NumWaiting,
		NumPending: info.NumPending, PushBound: info.PushBound,
	}, err
}

// StoredBySubject reads the total and per-subject message counts of the notification stream.
func StoredBySubject(publisher *envoybus.Publisher) (uint64, map[string]uint64, error) {
	info, err := clientOf(publisher).JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		return 0, nil, err
	}
	return info.State.Msgs, info.State.Subjects, nil
}

// PurgeSubject deletes the notification stream's messages on subject.
func PurgeSubject(publisher *envoybus.Publisher, subject string) error {
	return clientOf(publisher).JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: subject})
}

// OpenBucket opens the key-value bucket name on publisher's connection within ctx and answers how
// that ended.
func OpenBucket(ctx context.Context, publisher *envoybus.Publisher, name string) error {
	client := clientOf(publisher)
	_, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), name)
	return err
}

// Connection is the connection a publisher held when ConnectionOf read it. A publisher whose
// connection closes under it opens another one, so a test can tell the two apart.
type Connection struct {
	client *bus.Client
	conn   *natsgo.Conn
}

// ConnectionOf reads the connection publisher holds now.
func ConnectionOf(publisher *envoybus.Publisher) *Connection {
	client := clientOf(publisher)
	return &Connection{client: client, conn: client.Connection()}
}

// Held reports whether the publisher still holds this connection.
func (c *Connection) Held() bool { return c.client.Connection() == c.conn }

// Status is the name of the status nats.go reports for the connection, such as CONNECTED.
func (c *Connection) Status() string { return c.conn.Status().String() }

// Connected reports whether nats.go reads the connection as up.
func (c *Connection) Connected() bool { return c.conn.IsConnected() }

// Reconnects counts the times the connection came back in place.
func (c *Connection) Reconnects() uint64 { return c.conn.Stats().Reconnects }

// Flush waits until the server has read everything the connection sent before it.
func (c *Connection) Flush(ctx context.Context) error { return c.conn.FlushWithContext(ctx) }

// Publish sends data on subject over core NATS, into the connection's own write buffer.
func (c *Connection) Publish(subject string, data []byte) error { return c.conn.Publish(subject, data) }

// Unwritten counts the bytes the connection has buffered and not yet written into its socket.
func (c *Connection) Unwritten() (int, error) { return c.conn.Buffered() }

// Reconnect drops the connection's socket and has nats.go dial again in place.
func (c *Connection) Reconnect() error { return c.conn.ForceReconnect() }

// Close closes the connection under its publisher, which stays open and dials another one.
func (c *Connection) Close() { c.conn.Close() }

// Closed reports whether the connection is closed for good.
func (c *Connection) Closed() bool { return c.conn.IsClosed() }

// WriteDeadline is how long one write of the connection may take before nats.go ends it.
func (c *Connection) WriteDeadline() time.Duration { return c.conn.Opts.FlusherTimeout }

// BeforeLostReport runs first with the loss's error at each report nats.go makes that the
// connection was lost, and then lets the publisher handle the report.
func (c *Connection) BeforeLostReport(first func(error)) {
	own := c.conn.DisconnectErrHandler()
	c.conn.SetDisconnectErrHandler(func(conn *natsgo.Conn, err error) {
		first(err)
		if own != nil {
			own(conn, err)
		}
	})
}

// BeforeRestoredReport runs first at each report nats.go makes that the connection came back in
// place, and then lets the publisher handle the report.
func (c *Connection) BeforeRestoredReport(first func()) {
	own := c.conn.ReconnectHandler()
	c.conn.SetReconnectHandler(func(conn *natsgo.Conn) {
		first()
		if own != nil {
			own(conn)
		}
	})
}

// HoldReconnectUntilEnded cuts the connection and holds the handshake of its reconnect, which keeps
// the connection's lock until the test ends the hold.
func (c *Connection) HoldReconnectUntilEnded(t testing.TB, hold *testnats.HandshakeHold) {
	t.Helper()
	hold.HoldReconnectUntilEnded(t, c.conn)
}

// AwaitAttempt waits until a handshake after the first after ones reaches hold and keeps the
// connection's lock.
func (c *Connection) AwaitAttempt(t testing.TB, hold *testnats.HandshakeHold, after int64) {
	t.Helper()
	hold.AwaitAttempt(t, c.conn, after)
}

// AnswersWithinAttempt makes calls while hold keeps one handshake, and fails the test unless each
// answers before that handshake lets the connection's lock go.
func (c *Connection) AnswersWithinAttempt(t testing.TB, hold *testnats.HandshakeHold, what string, calls ...func() error) []error {
	t.Helper()
	return hold.AnswersWithinAttempt(t, c.conn, what, calls...)
}

// HoldWriteLock freezes hold's link and takes the connection's lock, as a write that does not move
// keeps it, until release runs.
func (c *Connection) HoldWriteLock(t testing.TB, hold *testnats.HandshakeHold) (release func()) {
	t.Helper()
	return hold.HoldWriteLock(t, c.conn)
}

// TakeWriteLock takes the connection's lock as a write does, on a link that still moves, until
// release runs.
func (c *Connection) TakeWriteLock(hold *testnats.HandshakeHold) (release func(), err error) {
	return hold.TakeWriteLock(c.conn)
}

// HoldStalledWrite stalls a write of nats.go's own on hold's link, which keeps the connection's lock
// until release runs.
func (c *Connection) HoldStalledWrite(t *testing.T, hold *testnats.HandshakeHold) (release func()) {
	t.Helper()
	return hold.HoldStalledWrite(t, c.conn)
}

// FreezeWrite parks a write of nats.go's own on hold's frozen link, for the write deadline to end.
func (c *Connection) FreezeWrite(t *testing.T, hold *testnats.HandshakeHold) *testnats.FrozenWrite {
	t.Helper()
	return hold.FreezeWrite(t, c.conn)
}

// RequireLockHeld fails the test unless a handshake or a write holds the connection's lock now.
func (c *Connection) RequireLockHeld(t testing.TB) {
	t.Helper()
	testnats.RequireLockHeld(t, c.conn)
}

// AwaitLockFree waits until nothing holds the connection's lock.
func (c *Connection) AwaitLockFree(t testing.TB) {
	t.Helper()
	testnats.AwaitLockFree(t, c.conn)
}

// ResendRefusedCore sends publisher's core subscription again if the server refused it, and reads
// the connection's status with the publisher's own lock held.
func ResendRefusedCore(publisher *envoybus.Publisher) error {
	return clientOf(publisher).ResendRefusedCore()
}

// CarriesUnconfirmed reports whether publisher's connection still carries a hand-back that no flush
// has confirmed.
func CarriesUnconfirmed(publisher *envoybus.Publisher) bool {
	return clientOf(publisher).CarriesUnconfirmed()
}

// AfterSeverReset runs reset each time a sever in this process has reset its connection's sockets.
// The returned function ends that.
func AfterSeverReset(reset func()) (restore func()) { return bus.AfterSeverResetForTest(reset) }

// ReconnectHooks answers a channel that receives once for each run of publisher's reconnect hooks
// from now on, and drops a run that finds eight unread. The hooks run once the publisher has
// restored its subscriptions, on a connection that came back or on the one it opened in its place.
func ReconnectHooks(publisher *envoybus.Publisher) <-chan struct{} {
	ran := make(chan struct{}, 8)
	clientOf(publisher).AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		select {
		case ran <- struct{}{}:
		default:
		}
		return nil
	})
	return ran
}

// Subscriptions lists the server's subscriptions that a message on subject reaches in publisher's
// account.
func Subscriptions(t testing.TB, publisher *envoybus.Publisher, subject string) []string {
	t.Helper()
	return testnats.Subscriptions(t, clientOf(publisher).Connection(), subject)
}

// Bound reports whether publisher's connection is open and the server took the durable binding it
// keeps across its connections.
func Bound(publisher *envoybus.Publisher) bool { return clientOf(publisher).SubOK() }

// BoundAt is the deliver subject of the durable binding that publisher keeps across its
// connections, and empty while it has no live one.
func BoundAt(publisher *envoybus.Publisher) string { return clientOf(publisher).SubSubject() }

// Buffered counts the messages the server handed to sub that wait in the client for its callback.
func Buffered(sub *envoybus.DurableSubscription) (int, error) {
	held := reachedFrom[natsgo.Subscription](reflect.ValueOf(sub))
	if held == nil {
		panic("publishertest: the durable subscription holds no nats.go subscription")
	}
	messages, _, err := held.Pending()
	return messages, err
}

// DeliveredAt is the deliver subject of the binding that handed message on.
func DeliveredAt(message *envoybus.DurableMessage) string {
	delivered := reachedFrom[natsgo.Msg](reflect.ValueOf(message))
	if delivered == nil || delivered.Sub == nil {
		panic("publishertest: no binding delivered the message")
	}
	return delivered.Sub.Subject
}

func reachedFrom[T any](owner reflect.Value) *T {
	if owner.Kind() == reflect.Pointer {
		if owner.IsNil() {
			return nil
		}
		if owner.Type() == reflect.TypeFor[*T]() {
			return (*T)(owner.UnsafePointer())
		}
		owner = owner.Elem()
	}
	if owner.Kind() != reflect.Struct {
		return nil
	}
	for i := range owner.NumField() {
		if reached := reachedFrom[T](owner.Field(i)); reached != nil {
			return reached
		}
	}
	return nil
}

// HoldFirstConnect holds the first connect callback of each publisher that connects in the
// background in this process until gate closes. The returned function ends the hold for the
// publishers opened after it.
func HoldFirstConnect(gate <-chan struct{}) (restore func()) {
	return bus.HoldFirstConnectForTest(gate)
}

// AwaitingFirstConnect reports whether publisher's first connect callback has still to run.
func AwaitingFirstConnect(publisher *envoybus.Publisher) bool {
	return clientOf(publisher).AwaitingConnectionForTest()
}
