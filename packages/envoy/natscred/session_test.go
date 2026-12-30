package natscred_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

func stubBroker(t *testing.T, firstLife time.Duration) (url string, trades *atomic.Int64) {
	t.Helper()
	trades = &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != cipherclient.TokenPath {
			http.NotFound(w, r)
			return
		}
		trade := trades.Add(1)
		life := 15 * time.Minute
		if trade == 1 {
			life = firstLife
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("tok-%d", trade), "token_type": "DPoP",
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token", "expires_in": int(life.Seconds()),
		})
	}))
	t.Cleanup(server.Close)
	return server.URL, trades
}

func halfLeft(token *cipherclient.Token) time.Time {
	now := time.Now()
	return now.Add(max(token.Expiry.Sub(now), 0) / 2)
}

func connect(t *testing.T, url string, options ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	nc, err := nats.Connect(url, append([]nats.Option{nats.Timeout(10 * time.Second), nats.NoReconnect()}, options...)...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

func watchReconnects(count *atomic.Int64) (<-chan struct{}, nats.Option) {
	first := make(chan struct{})
	return first, nats.ReconnectHandler(func(*nats.Conn) {
		if count.Add(1) == 1 {
			close(first)
		}
	})
}

func awaitReconnect(t *testing.T, reconnected <-chan struct{}, within time.Duration, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	select {
	case <-reconnected:
	case <-ctx.Done():
		t.Fatalf("wait for %s: %v", what, ctx.Err())
	}
}

func TestConnectionProofVerifiesWithBrokertoken(t *testing.T) {
	key, err := proof.NewKey()
	require.NoError(t, err)
	tokens := func(token string) bool {
		return strings.HasPrefix(token, "tok-") || strings.HasPrefix(token, "rotated-") || strings.HasPrefix(token, "control-")
	}
	rig := newRig(t, liveFor(thumbprint(t, key), tokens), nil)

	t.Run("a session trading at its broker", func(t *testing.T) {
		brokerURL, trades := stubBroker(t, 15*time.Minute)
		identity := filepath.Join(t.TempDir(), "token")
		require.NoError(t, os.WriteFile(identity, []byte("pod-token"), 0o600))
		client, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(brokerURL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: "ses_a"})
		require.NoError(t, err)
		option, _ := natscred.Session(client)
		nc, err := connect(t, rig.url, option)
		require.NoError(t, err, "the session's credential was refused:\n%s", rig.log.String())
		_, err = nc.SubscribeSync(bus.DeliverSubject("ses_a"))
		require.NoError(t, err)
		require.NoError(t, nc.Flush())
		require.EqualValues(t, 1, trades.Load())
	})

	rotating := func(first, second string) (func(context.Context) (string, error), *atomic.Int64) {
		reads := &atomic.Int64{}
		return func(context.Context) (string, error) {
			if reads.Add(1) == 1 {
				return first, nil
			}
			return second, nil
		}, reads
	}
	t.Run("a token rotated between the signature and the token", func(t *testing.T) {
		current, reads := rotating("rotated-1", "rotated-2")
		option, _ := natscred.SessionFrom(key, current)
		_, err := connect(t, rig.url, option)
		require.NoError(t, err, "the snapshot's connection was refused:\n%s", rig.log.String())
		require.EqualValues(t, 1, reads.Load(), "the CONNECT read the token more than once")
		rotated, _ := current(t.Context())
		require.Equal(t, "rotated-2", rotated, "the token did rotate after the signature")
	})
	t.Run("control: a token handler that reads the token again", func(t *testing.T) {
		current, _ := rotating("control-1", "control-2")
		_, sign := natscred.SessionFrom(key, current)
		_, err := connect(t, rig.url,
			nats.UserJWT(func() (string, error) { return natscred.PlaceholderJWT, nil }, sign),
			nats.TokenHandler(func() string { token, _ := current(context.Background()); return token }))
		require.ErrorIs(t, err, nats.ErrAuthorization)
		require.Eventually(t, func() bool { return rig.refused(t, "proof_invalid") >= 1 },
			5*time.Second, 50*time.Millisecond, "the service did not refuse the rotated token for its proof:\n%s", rig.log.String())
	})
}

func TestSessionKeeperReconnectsOnEachTokenAfterTheFirst(t *testing.T) {
	_, url := testnats.Start(t)
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(url, nats.Timeout(10*time.Second), nats.ReconnectWait(50*time.Millisecond), onReconnect)
	require.NoError(t, err)
	defer nc.Close()
	reconnecting := nc.StatusChanged(nats.RECONNECTING)
	defer nc.RemoveStatusListener(reconnecting)

	landed, handled := make(chan string), make(chan struct{})
	run := func(ctx context.Context, onToken func(context.Context, *cipherclient.Token) error) error {
		for {
			select {
			case <-ctx.Done():
				return nil
			case token := <-landed:
				if err := onToken(ctx, &cipherclient.Token{AccessToken: token, Expiry: landedAt.Add(15 * time.Minute)}); err != nil {
					return err
				}
				select {
				case handled <- struct{}{}:
				case <-ctx.Done():
					return nil
				}
			}
		}
	}
	presented := &cipherclient.Token{AccessToken: "presented-not-a-secret", Expiry: landedAt.Add(15 * time.Minute)}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	kept := keepUntilEnded(ctx, natscred.SessionKeeper(run, renewedAt, presented), nc)
	defer func() {
		cancel()
		requireEnded(t, kept, "the test canceled it")
	}()
	land := func(token string) {
		t.Helper()
		select {
		case landed <- token:
		case <-kept:
			t.Fatalf("the keeper stopped before %s landed", token)
		case <-ctx.Done():
			t.Fatalf("wait to land %s: %v", token, ctx.Err())
		}
		select {
		case <-handled:
		case <-kept:
			t.Fatalf("the keeper stopped on %s", token)
		case <-ctx.Done():
			t.Fatalf("wait for the keeper to handle %s: %v", token, ctx.Err())
		}
	}

	land("tok-first")
	select {
	case <-reconnecting:
		t.Fatal("the keeper cut the connection on its first token")
	default:
	}
	land("tok-second")
	awaitReconnect(t, firstReconnect, 5*time.Second, "the keeper's reconnect with the second token")
	require.EqualValues(t, 1, reconnected.Load())
}

func TestSessionKeeperMovesOffAPresentedTokenThatLapsesFirst(t *testing.T) {
	key, err := proof.NewKey()
	require.NoError(t, err)
	rig := newRig(t, liveFor(thumbprint(t, key), func(token string) bool { return strings.HasPrefix(token, "tok-") }), nil)
	identity := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(identity, []byte("pod-token"), 0o600))
	brokerURL, trades := stubBroker(t, 7*time.Minute)
	fake := clocktest.New(time.Now())
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: "ses_a",
		Now: fake.Now, After: fake.After,
	})
	require.NoError(t, err)
	option, keeper := natscred.Session(client)
	var reconnected atomic.Int64
	firstReconnect, onReconnect := watchReconnects(&reconnected)
	nc, err := nats.Connect(rig.url, option, nats.Timeout(10*time.Second), nats.ReconnectWait(50*time.Millisecond), onReconnect)
	require.NoError(t, err, "the session's credential was refused:\n%s", rig.log.String())
	defer nc.Close()
	ctx, cancel := context.WithCancel(t.Context())
	kept := keepUntilEnded(ctx, keeper, nc)
	defer func() {
		cancel()
		requireEnded(t, kept, "the test canceled it")
	}()
	awaitReconnect(t, firstReconnect, 5*time.Second, "the keeper's reconnect off the presented token that lapses first")
	require.True(t, nc.IsConnected())
	require.EqualValues(t, 1, reconnected.Load())
	require.EqualValues(t, 2, trades.Load(), "the reconnect traded again rather than presenting the loop's token")
}
