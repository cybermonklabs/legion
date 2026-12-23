// Package natscred is the credential a Go NATS client presents to a hub whose connections the
// auth service admits (internal/cipher/natscallout): a session's broker access token beside a
// proof of its key over the server's nonce (Session), or a service's platform identity token
// (Service). Each comes as the nats.Option a connection is dialled with and a Keeper that holds the
// open connection to a credential the server still admits, reconnecting it on a fresh one before
// the old one lapses.
//
// FromEnvironment reads the seed or service credential a process's environment names; a caller
// that read those variables itself holds them as a Credential, and both present it by one rule
// (Credential.Option). CredentialName describes the environment's credential without connecting
// or starting a keeper. HoldsSeed detects nkey seeds in values that must not carry them, and
// CheckSOCKS5Proxy uses it to refuse a proxy address that would expose a seed in a dial error.
// These rules stay outside natsurl so URL-only callers do not link the seed detector.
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

// Keeper holds an open connection to a live credential: it reconnects nc with a fresh one before
// the current one lapses. Keep returns when ctx ends or nc closes, whoever closes it (untilClosed).
type Keeper interface {
	Keep(ctx context.Context, nc *nats.Conn)
}

func untilClosed(ctx context.Context, nc *nats.Conn) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	closed := nc.StatusChanged(nats.CLOSED)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-closed:
			cancel()
		case <-ctx.Done():
		}
	}()
	if nc.IsClosed() {
		cancel()
	}
	return ctx, func() {
		cancel()
		<-watched
		nc.RemoveStatusListener(closed)
	}
}

const placeholderJWT = "-"

const signTimeout = 10 * time.Second

// Session is the credential of the session client trades for: its broker access token in the
// CONNECT's token field, and in the signature field the proof cipherclient.ConnectionProof signs
// with the client's key over the nonce the server sent this connection. The token is taken once
// per CONNECT: nats.go asks for the signature (SignatureCB) before the token (TokenHandler), so
// the signature stores the token it signed for and the token handler answers that one, and a
// renewal between the two can never send a token the proof does not name. The option sets
// IgnoreAuthErrorAbort: a refused credential is retried, not given up on, so a client whose token
// lapsed while the broker was down connects again once a live one is traded.
//
// The Keeper runs the client's renewal loop (cipherclient.Client.Run) and reconnects the
// connection on each token it lands that is not the one the connection presented, but for the
// first when the presented token outlives that one's renewal. The loop trades on its first pass,
// just after the connection presented the token the client held, which cipherclient.Client.Token
// answers until that token's renewal moment (Client.RenewalAt), and renews each token it lands at
// its Client.RenewalAt. A presented token that lapses after the first token's renewal is kept
// until the loop's second token, so the connection is not cut for nothing; one that lapses before
// it moves to the first, since the server would drop the connection at its expiry before the
// second landed. The service answers a session's user with its token's expiry, or ten minutes after
// its decision where that comes first, so the server also closes the connection then, and nats.go
// reconnects with the token the client holds, which the service decides again.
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

// Keep runs the renewal loop until ctx ends or nc closes, reconnecting nc on each token it lands
// that nc did not present. The loop's first pass trades at once (Client.Run), just after nc
// presented a token, so the first is skipped when the presented token outlives its renewal
// (Client.RenewalAt): nc then moves at the second, before the presented one lapses. It returns too
// when the broker refuses the session's identity in a way no retry cures
// (cipherclient.RefusedError.Permanent): the connection then keeps the user it has until that
// expires, and each reconnect after asks the broker again.
func (c *sessionCredential) Keep(ctx context.Context, nc *nats.Conn) {
	ctx, stop := untilClosed(ctx, nc)
	defer stop()
	_ = c.run(ctx, c.onToken(nc))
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
