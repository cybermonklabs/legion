package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ConnectOption configures a client: Connect takes every one.
type ConnectOption interface{ apply(*connectOpts) }

// DialOption is a ConnectOption Dial honours too.
type DialOption func(*connectOpts)

func (o DialOption) apply(opts *connectOpts) { o(opts) }

// connectOpts holds a client's options as its ConnectOptions set them.
type connectOpts struct {
	name    string           // the connection's name
	clock   envoyclock.Clock // nil for the wall clock
	timeout time.Duration
}

// WithName names the client's connection.
func WithName(name string) DialOption {
	return func(o *connectOpts) { o.name = name }
}

// WithClock gives the client a clock of its own.
func WithClock(clock envoyclock.Clock) DialOption {
	return func(o *connectOpts) { o.clock = clock }
}

// The transports a subscription can take.

// subscriptionTransport is the transport of one subscription.
type subscriptionTransport int

const (
	jetStreamSubscription subscriptionTransport = iota
	coreSubscription
)

// Client is one connection to NATS and its JetStream.
type Client struct {
	mu     sync.Mutex
	conn   *nats.Conn
	stopCh chan struct{}
	name   string
}

// Dial connects to url.
func Dial(ctx context.Context, url string, options ...DialOption) (*Client, error) {
	var o connectOpts
	for _, option := range options {
		option(&o)
	}
	conn, err := nats.Connect(url, nats.Name(o.name))
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", url, err)
	}
	return &Client{conn: conn, stopCh: make(chan struct{}), name: o.name}, nil
}

const streamSubjectsRefresh = time.Minute // how often the deployed subjects are read again

// ensureStream reads the stream until the client stops.
func (c *Client) ensureStream() error {
	ctx, cancel := c.untilStopped()
	defer cancel()
	return lookOnce(ctx)
}

// untilStopped is a context that ends when the client stops.
func (c *Client) untilStopped() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-c.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func lookOnce(ctx context.Context) error { return ctx.Err() }

// Connected reports whether the client holds a connection.
func (c *Client) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil && c.conn.IsConnected()
}

// Subscribe calls handle with each message on subject.
func (c *Client) Subscribe(subject string, handle func(*nats.Msg)) (*nats.Subscription, error) {
	if err := checkSubject(subject); err != nil {
		return nil, err
	}
	return c.conn.Subscribe(subject, handle)
}

// errStopped refuses work after Close.
var errStopped = errors.New("bus: client stopped")

// Close stops the client.
func (c *Client) Close() {
	close(c.stopCh)
	c.conn.Close()
}

// ErrRefused is the error every refusal wraps.
var ErrRefused = errors.New("bus: refused")

// ErrTooLarge refuses a message larger than the server takes.
var ErrTooLarge = fmt.Errorf("%w: too large", ErrRefused)
var ErrInvalidSubject = fmt.Errorf("%w: invalid subject", ErrRefused)

// checkSubject refuses an empty subject.
func checkSubject(subject string) error {
	if subject == "" {
		return ErrInvalidSubject
	}
	return nil
}

// Publish publishes item on subject.
func (c *Client) Publish(ctx context.Context, subject string, item contracts.Envelope) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errStopped
	}
	return c.conn.Publish(subject, []byte(item.ID))
}

// A comment after the last declaration stays at the end of nats.go.
