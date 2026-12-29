// Package jetstream stands in for nats.go's jetstream package in the census's -jsapi test.
package jetstream

import (
	"context"

	"github.com/nats-io/nats.go"
)

type JetStream interface {
	Stream(ctx context.Context, name string) (Stream, error)
}

type Stream interface {
	OrderedConsumer(ctx context.Context) (Consumer, error)
}

type Consumer interface {
	Fetch(batch int) (MessageBatch, error)
}

type MessageBatch interface{}

func New(nc *nats.Conn) (JetStream, error) {
	return &jetStream{conn: nc}, nil
}

type jetStream struct {
	conn *nats.Conn
}

func (js *jetStream) apiRequest(ctx context.Context, subj string, data ...[]byte) (*nats.Msg, error) {
	return js.conn.RequestWithContext(ctx, subj, nil)
}

func (js *jetStream) Stream(ctx context.Context, name string) (Stream, error) {
	_, err := js.apiRequest(ctx, "$JS.API.STREAM.INFO."+name)
	return &stream{js: js, name: name}, err
}

type stream struct {
	js   *jetStream
	name string
}

func (s *stream) OrderedConsumer(ctx context.Context) (Consumer, error) {
	return &orderedConsumer{js: s.js, stream: s.name}, nil
}

type orderedConsumer struct {
	js     *jetStream
	stream string
}

// Fetch creates the consumer again before it pulls, as nats.go's ordered consumer resets itself:
// a pull, which reaches an API request all the same.
func (c *orderedConsumer) Fetch(batch int) (MessageBatch, error) {
	_, err := c.js.apiRequest(context.Background(), "$JS.API.CONSUMER.CREATE."+c.stream)
	return nil, err
}

// KeyWatcher is a watch of a bucket's keys.
type KeyWatcher interface {
	Stop() error
}

// watcher's Stop unsubscribes the consumer nats.go made for the watch through its legacy context,
// which deletes it, as the jetstream package's key-value watcher's does.
type watcher struct {
	sub *nats.Subscription
}

func (w *watcher) Stop() error {
	return w.sub.Unsubscribe()
}
