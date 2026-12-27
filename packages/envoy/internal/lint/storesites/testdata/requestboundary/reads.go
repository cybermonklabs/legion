package requestboundary

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/siterecord"
)

var Legacy nats.JetStreamContext

type lookup func(string, ...nats.JSOpt) (*nats.StreamInfo, error)

func Named(replace bool) (*nats.StreamInfo, error) {
	return chooseNamed(Legacy.StreamInfo, replace)
}

func chooseNamed(callback lookup, replace bool) (*nats.StreamInfo, error) {
	if replace {
		callback = alternate
	}
	return callback("S")
}

func alternate(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
	return Legacy.StreamInfo("S")
}

func Literal(replace bool) (*nats.StreamInfo, error) {
	return chooseLiteral(Legacy.StreamInfo, replace)
}

func chooseLiteral(callback lookup, replace bool) (*nats.StreamInfo, error) {
	if replace {
		callback = func(_ string, _ ...nats.JSOpt) (*nats.StreamInfo, error) {
			return Legacy.StreamInfo("S")
		}
	}
	return callback("S")
}

func Transparent() (*nats.StreamInfo, error) {
	return transparentOuter(Legacy.StreamInfo)
}

func transparentOuter(callback lookup) (*nats.StreamInfo, error) {
	return transparentMiddle(callback)
}

func transparentMiddle(callback lookup) (*nats.StreamInfo, error) {
	return transparentLeaf(callback, "S")
}

func transparentLeaf(callback lookup, name string) (*nats.StreamInfo, error) {
	return callback(name)
}

func ObserverInner() (*nats.StreamInfo, error) {
	return Legacy.StreamInfo("S")
}

func ObserverOuter(filter string) (*nats.StreamInfo, error) {
	return Legacy.StreamInfo("S", &nats.StreamInfoRequest{SubjectsFilter: filter})
}

func ObserverHelperOuter(filter string) (*nats.StreamInfo, error) {
	return observerHelper("S", filter)
}

func observerHelper(name, filter string) (*nats.StreamInfo, error) {
	return Legacy.StreamInfo(name, &nats.StreamInfoRequest{SubjectsFilter: filter})
}

type streamLookup interface {
	StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error)
}

type forwardedLookup struct {
	client nats.JetStreamContext
}

func newLookup(client nats.JetStreamContext) streamLookup {
	return forwardedLookup{client: client}
}

func (lookup forwardedLookup) StreamInfo(name string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return forwardLookup(lookup.client, name, opts...)
}

func forwardLookup(client nats.JetStreamContext, name string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	return client.StreamInfo(name, opts...)
}

func Interface() (*nats.StreamInfo, error) {
	return interfaceWithin(newLookup(Legacy), "S")
}

func interfaceWithin(inspector streamLookup, name string) (*nats.StreamInfo, error) {
	return func() (*nats.StreamInfo, error) {
		return inspector.StreamInfo(name)
	}()
}

type baseLookup interface {
	marker()
}

func (forwardedLookup) marker() {}

func newBase(client nats.JetStreamContext) baseLookup {
	return forwardedLookup{client: client}
}

func Asserted() (*nats.StreamInfo, error) {
	return assertedWithin(newBase(Legacy), "S")
}

func assertedWithin(base baseLookup, name string) (*nats.StreamInfo, error) {
	if inspector, ok := base.(streamLookup); ok {
		return inspector.StreamInfo(name)
	}
	return nil, nil
}

func MultiOperation() error {
	return multiOperation(Legacy, "S")
}

func multiOperation(client nats.JetStreamContext, name string) error {
	_, _ = client.StreamInfo(name)
	return client.DeleteStream(name)
}

func SiblingOperations() error {
	return errors.Join(multiOperation(Legacy, "S"), multiOperation(Legacy, "S"))
}

type nativeLookup interface {
	StreamInfo(string, ...nats.JSOpt) (*nats.StreamInfo, error)
}

func NativeInterface() (*nats.StreamInfo, error) {
	return nativeWithin(Legacy, "S")
}

func nativeWithin(inspector nativeLookup, name string) (*nats.StreamInfo, error) {
	return inspector.StreamInfo(name)
}

func RawUnhooked(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
	return conn.RequestWithContext(ctx, "$JS.API.STREAM.INFO.S", nil)
}

func RawCallback(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
	return rawMessage(ctx, conn, "$JS.API.STREAM.INFO.S", conn.PublishMsg)
}

func rawMessage(ctx context.Context, conn *nats.Conn, subject string, publish func(*nats.Msg) error) (*nats.Msg, error) {
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer replies.Unsubscribe()
	msg := &nats.Msg{Subject: subject, Reply: inbox}
	recorded := siterecord.Raw(ctx, conn, msg.Subject)
	if err := publishMessage(publish, msg); err != nil {
		recorded.Returned(err)
		return nil, err
	}
	recorded.Published()
	answer, err := replies.NextMsgWithContext(ctx)
	if answer != nil {
		recorded.Answered()
	}
	recorded.Returned(err)
	return answer, err
}

func publishMessage(publish func(*nats.Msg) error, msg *nats.Msg) error {
	return publish(msg)
}
