package natscred

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

type Keeper interface {
	Keep(ctx context.Context, nc *nats.Conn)
}

func untilClosed(ctx context.Context, nc *nats.Conn) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	closed := nc.StatusChanged(nats.CLOSED)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-closed:
			cancel(nats.ErrConnectionClosed)
		case <-ctx.Done():
		}
	}()
	if nc.IsClosed() {
		cancel(nats.ErrConnectionClosed)
	}
	return ctx, func() {
		cancel(nil)
		<-watched
		nc.RemoveStatusListener(closed)
	}
}

const placeholderJWT = "-"

const signTimeout = 10 * time.Second

func Session(client *cipherclient.Client) (nats.Option, Keeper) {
	credential := &sessionCredential{
		key:     client.Key(),
		current: client.Token,
		run:     client.Run,
		renewal: client.RenewalAt,
		now:     client.Now,
	}
	return credential.option(), credential
}

type sessionCredential struct {
	key     *ecdsa.PrivateKey
	current func(context.Context) (*cipherclient.Token, error)
	run     func(context.Context, func(context.Context, *cipherclient.Token) error) error
	renewal func(*cipherclient.Token) time.Time
	now     func() time.Time

	mu        sync.Mutex
	presented string
	expiry    time.Time
}

func (c *sessionCredential) option() nats.Option {
	return allOf(
		nats.UserJWT(func() (string, error) { return placeholderJWT, nil }, c.sign),
		nats.TokenHandler(c.token),
		nats.IgnoreAuthErrorAbort(),
	)
}

func (c *sessionCredential) sign(nonce []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), signTimeout)
	defer cancel()
	token, err := c.current(ctx)
	if err != nil {
		return nil, fmt.Errorf("natscred: no broker access token for this session: %w", err)
	}
	proof, err := cipherclient.ConnectionProofAt(c.key, token.AccessToken, string(nonce), c.now())
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.presented, c.expiry = token.AccessToken, token.Expiry
	c.mu.Unlock()
	return []byte(proof), nil
}

func (c *sessionCredential) token() string {
	token, _ := c.presentedToken()
	return token
}

func (c *sessionCredential) presentedToken() (string, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.presented, c.expiry
}

func (c *sessionCredential) Keep(ctx context.Context, nc *nats.Conn) {
	ctx, stop := untilClosed(ctx, nc)
	defer stop()
	_ = c.run(ctx, c.onToken(keeperReconnect{ctx: ctx, conn: nc}))
}

type reconnector interface {
	ForceReconnect() error
}

func (c *sessionCredential) onToken(conn reconnector) func(context.Context, *cipherclient.Token) error {
	first := true
	return func(_ context.Context, token *cipherclient.Token) error {
		presented, expiry := c.presentedToken()
		outlives := first && expiry.After(c.renewal(token))
		first = false
		if outlives || token.AccessToken == presented {
			return nil
		}
		if err := conn.ForceReconnect(); err != nil {
			return fmt.Errorf("natscred: reconnect with the renewed token: %w", err)
		}
		return nil
	}
}

func allOf(options ...nats.Option) nats.Option {
	return func(o *nats.Options) error {
		for _, option := range options {
			if err := option(o); err != nil {
				return err
			}
		}
		return nil
	}
}
