package natscred_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

type sessionHub struct {
	url     string
	client  *cipherclient.Client
	clock   *clocktest.Fake
	holding atomic.Bool

	mu        sync.Mutex
	admits    []string
	presented []string
	trades    []url.Values
	tradedAt  []time.Time
}

type tradeAnswer struct {
	status  int
	problem string
	differs string
	refusal string
}

// heldTrade is the broker's answer to a trade of a held person's session (R3 of the hold,
// dispatch://INFRA-4143/spec), which a later trade cures once the hold is released.
var heldTrade = tradeAnswer{status: http.StatusBadRequest, refusal: "membership_held"}

func newSessionHub(t *testing.T, answers ...tradeAnswer) *sessionHub {
	t.Helper()
	key, err := proof.NewKey()
	require.NoError(t, err)
	hub := &sessionHub{clock: clocktest.New(time.Now())}
	live := liveFor(thumbprint(t, key), func(token string) bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		hub.presented = append(hub.presented, token)
		return slices.Contains(hub.admits, token)
	})
	hub.url = newRig(t, func(ctx context.Context, token string) (oauthwire.Introspection, error) { return live(ctx, token) }, nil).url
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse the trade: %v", err)
		}
		hub.mu.Lock()
		hub.trades = append(hub.trades, r.PostForm)
		hub.tradedAt = append(hub.tradedAt, hub.clock.Now())
		trade := len(hub.trades)
		hub.mu.Unlock()
		answer := tradeAnswer{status: http.StatusOK}
		if trade <= len(answers) {
			answer = answers[trade-1]
		}
		if hub.holding.Load() {
			answer = heldTrade
		}
		body := map[string]any{"access_token": fmt.Sprintf("tok-%d", trade), "token_type": "DPoP", "expires_in": 900}
		if answer.problem != "" {
			body["envoy_path_problem"] = answer.problem
		}
		if answer.differs != "" {
			body["envoy_list_differs"] = answer.differs
		}
		switch {
		case answer.refusal != "":
			body = map[string]any{"error": answer.refusal, "error_description": "ada@example.com's credentials are held by Dispatch"}
		case answer.status != http.StatusOK:
			body = map[string]any{"error": "server_error"}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(broker.Close)
	identity := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(identity, []byte("pod-token"), 0o600))
	hub.client, err = cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker.URL), Key: key, Subject: cipherclient.NewProjectedToken(identity), Session: "ses_a",
		Paths: []string{"legacy", "native"}, Replaces: []string{"ses_before"},
		Now: hub.clock.Now, After: hub.clock.After,
	})
	require.NoError(t, err)
	return hub
}

func (h *sessionHub) admit(tokens ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.admits = tokens
}

func (h *sessionHub) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.presented)
}

func (h *sessionHub) times(token string) int {
	return len(slices.DeleteFunc(h.seen(), func(seen string) bool { return seen != token }))
}

func (h *sessionHub) asked() []url.Values {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.trades)
}

type hostHandlers struct {
	failed    atomic.Int64
	connected atomic.Int64
	option    nats.Option
}

func hostsHandlers(t *testing.T) *hostHandlers {
	t.Helper()
	handlers := &hostHandlers{}
	handled := make(chan struct{}, 1<<16)
	ended := t.Context()
	handlers.option = func(o *nats.Options) error {
		o.Timeout = 10 * time.Second
		o.MaxReconnect = -1
		o.ConnectedCB = func(*nats.Conn) { handlers.connected.Add(1) }
		o.ReconnectedCB = func(*nats.Conn) { handlers.connected.Add(1) }
		o.ReconnectErrCB = func(*nats.Conn, error) {
			handlers.failed.Add(1)
			handled <- struct{}{}
		}
		o.CustomReconnectDelayCB = func(int) time.Duration {
			select {
			case <-handled:
			case <-ended.Done():
			}
			return 5 * time.Millisecond
		}
		return nil
	}
	return handlers
}

func (h *hostHandlers) awaitConnected(t *testing.T, what string, times int64) {
	t.Helper()
	testwait.Eventually(t, what, func() bool { return h.connected.Load() == times })
}

func (h *hostHandlers) awaitFailed(t *testing.T, more int64) {
	t.Helper()
	until := h.failed.Load() + more
	testwait.Eventually(t, fmt.Sprintf("%d more failed dials", more), func() bool { return h.failed.Load() >= until })
}

func TestASessionAsksForATokenAtItsSecondRefusalOnceUntilItIsAdmitted(t *testing.T) {
	hub := newSessionHub(t)
	hub.admit("tok-1")
	handlers := hostsHandlers(t)
	option, _ := natscred.Session(hub.client)
	nc, err := nats.Connect(hub.url, handlers.option, option)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	handlers.awaitConnected(t, "the first admission", 1)

	hub.admit()
	require.NoError(t, nc.ForceReconnect())
	handlers.awaitFailed(t, 8)
	require.Equal(t, 3, hub.times("tok-1"), "the logins by the first token: the admitted one and two that were refused")
	require.GreaterOrEqual(t, hub.times("tok-2"), 5, "the logins by the token that the second refusal asked for")
	require.Len(t, hub.asked(), 2, "the refusals after the second one asked for a token too")

	hub.admit("tok-2")
	handlers.awaitConnected(t, "the admission by the second token", 2)
	refused := hub.times("tok-2")
	hub.admit("tok-3")
	require.NoError(t, nc.ForceReconnect())
	handlers.awaitConnected(t, "the admission by the token that the second refusal after an admission asked for", 3)
	require.Equal(t, refused+2, hub.times("tok-2"), "the logins by the second token after its admission")
	require.Len(t, hub.asked(), 3)
}

func TestASessionWithAnotherListDialsOnAndAsksForOneMoreTokenAlone(t *testing.T) {
	t.Parallel()
	another := tradeAnswer{status: http.StatusOK, problem: "another_list"}
	hub := newSessionHub(t, another, another, another)
	handlers := hostsHandlers(t)
	option, _ := natscred.Session(hub.client)
	nc, err := nats.Connect(hub.url, handlers.option, nats.RetryOnFailedConnect(true), option)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	handlers.awaitFailed(t, 8)
	require.Len(t, hub.asked(), 2, "the tokens that the session asked for while the other list was held")

	hub.admit("tok-2")
	handlers.awaitConnected(t, "the admission by the token that was refused before", 1)
	require.Len(t, hub.asked(), 2)
}

func TestARefusedFirstConnectionAsksForATokenAtItsSecondRefusal(t *testing.T) {
	nothing := func(string) (string, bool) { return "", false }
	for _, row := range []struct {
		name string
		dial func(t *testing.T, hub *sessionHub, option nats.Option, keeper natscred.Keeper) (*nats.Conn, error)
	}{
		{"a connection that retries its first dial", func(t *testing.T, hub *sessionHub, option nats.Option, _ natscred.Keeper) (*nats.Conn, error) {
			return nats.Connect(hub.url, hostsHandlers(t).option, nats.RetryOnFailedConnect(true), option)
		}},
		{"a host that connects again", func(t *testing.T, hub *sessionHub, option nats.Option, keeper natscred.Keeper) (*nats.Conn, error) {
			for range 2 {
				_, err := nats.Connect(hub.url, nats.Timeout(10*time.Second), option)
				require.ErrorIs(t, err, nats.ErrAuthorization)
				keeper.Failed(err)
			}
			return nats.Connect(hub.url, nats.Timeout(10*time.Second), option)
		}},
		{"a dial of the bus", func(t *testing.T, hub *sessionHub, option nats.Option, keeper natscred.Keeper) (*nats.Conn, error) {
			between := clocktest.New(time.Now())
			between.MoveAtEachArm(t)
			return bus.Dial("example-session", []string{hub.url}, nothing, bus.WithCredential(option, keeper), bus.WithDialClock(between))
		}},
		{"a dial of the bus in the background", func(t *testing.T, hub *sessionHub, option nats.Option, keeper natscred.Keeper) (*nats.Conn, error) {
			ordered := func(o *nats.Options) error {
				theirs := o.ReconnectErrCB
				require.NotNil(t, theirs, "the bus set no handler of a failed redial before the credential's option")
				if err := hostsHandlers(t).option(o); err != nil {
					return err
				}
				ours := o.ReconnectErrCB
				o.ReconnectErrCB = func(nc *nats.Conn, err error) {
					theirs(nc, err)
					ours(nc, err)
				}
				return option(o)
			}
			return bus.Dial("example-session", []string{hub.url}, nothing, bus.WithCredential(ordered, keeper), bus.WithConnectInBackground())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			hub := newSessionHub(t)
			hub.admit("tok-2")
			option, keeper := natscred.Session(hub.client)
			nc, err := row.dial(t, hub, option, keeper)
			require.NoError(t, err)
			t.Cleanup(nc.Close)
			testwait.Eventually(t, "the connection by the second token", nc.IsConnected)
			require.Equal(t, []string{"tok-1", "tok-1", "tok-2"}, hub.seen())
		})
	}
}

func TestEachServersRefusalCountsAtTheFirstConnection(t *testing.T) {
	nothing := func(string) (string, bool) { return "", false }
	down := "nats://" + testport.Refused(t)
	for name, list := range map[string]func(hub, other string) []string{
		"refuses-then-down": func(hub, _ string) []string { return []string{hub, down} },
		"down-then-refuses": func(hub, _ string) []string { return []string{down, hub} },
		"both-refuse":       func(hub, other string) []string { return []string{hub, other} },
		"one-has-no-scheme": func(hub, other string) []string { return []string{hub, strings.TrimPrefix(other, "nats://")} },
	} {
		for how, options := range map[string][]bus.DialOption{"at-once": nil, "in-the-background": {bus.WithConnectInBackground()}} {
			t.Run(name+"/"+how, func(t *testing.T) {
				hub := newSessionHub(t)
				hub.admit("tok-2")
				between := clocktest.New(time.Now())
				between.MoveAtEachArm(t)
				option, keeper := natscred.Session(hub.client)
				urls := list(hub.url, relayTo(t, hub.url))
				nc, err := bus.Dial("example-session", urls, nothing,
					append(options, bus.WithCredential(option, keeper), bus.WithDialClock(between), bus.WithReconnectWait(5*time.Millisecond))...)
				require.NoError(t, err)
				t.Cleanup(nc.Close)
				testwait.Eventually(t, "the connection by the second token", nc.IsConnected)
				require.Equal(t, []string{"tok-1", "tok-1", "tok-2"}, hub.seen())
				var known []string
				for _, server := range nc.ServerPool() {
					known = append(known, server.URL.String())
				}
				require.ElementsMatch(t, natsurl.Named(urls), known, "the servers that the connection redials")
			})
		}
	}
}

func TestAServerThatAsksForTLSKeepsTheTokenOffEveryPlainOne(t *testing.T) {
	hub := newSessionHub(t)
	hub.admit("tok-1")
	between := clocktest.New(time.Now())
	between.MoveAtEachArm(t)
	option, keeper := natscred.Session(hub.client)
	nc, err := bus.Dial("example-session", []string{hub.url, "tls://" + strings.TrimPrefix(hub.url, "nats://")},
		func(string) (string, bool) { return "", false }, bus.WithCredential(option, keeper), bus.WithDialClock(between))
	if nc != nil {
		nc.Close()
	}
	require.Empty(t, hub.seen(), "the tokens that went out without TLS")
	require.Error(t, err)
}

func TestAWebsocketServerThatAsksForTLSLeavesNoPlainGreeting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var firstBytes sync.Map
	var greeted sync.WaitGroup
	var greetings atomic.Int64
	greeted.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			greeted.Go(func() {
				defer client.Close()
				if first, err := bufio.NewReader(client).ReadByte(); err == nil {
					greetings.Add(1)
					firstBytes.Store(first, true)
				}
			})
		}
	})
	hub := newSessionHub(t)
	between := clocktest.New(time.Now())
	between.MoveAtEachArm(t)
	option, keeper := natscred.Session(hub.client)
	nc, err := bus.Dial("example-session", []string{"ws://" + listener.Addr().String(), "wss://" + listener.Addr().String()},
		func(string) (string, bool) { return "", false }, bus.WithCredential(option, keeper), bus.WithDialClock(between))
	if nc != nil {
		nc.Close()
	}
	require.Error(t, err)
	require.NoError(t, listener.Close())
	greeted.Wait()
	const tlsHandshake = byte(0x16)
	firstBytes.Delete(tlsHandshake)
	firstBytes.Range(func(first, _ any) bool {
		t.Errorf("a server of the list was greeted in plain text, with %q first", first)
		return true
	})
	require.GreaterOrEqual(t, greetings.Load(), int64(2), "the servers greeted, of two in the list")
}

func relayTo(t *testing.T, server string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				upstream, err := net.Dial("tcp", strings.TrimPrefix(server, "nats://"))
				if err != nil {
					return
				}
				defer upstream.Close()
				go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
				_, _ = io.Copy(client, upstream)
			}()
		}
	}()
	return "nats://" + listener.Addr().String()
}

func silentAt(t *testing.T, hub string, times int64) (url string, ended *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	ended = &atomic.Int64{}
	pass := func(client net.Conn) {
		defer client.Close()
		server, err := net.Dial("tcp", strings.TrimPrefix(hub, "nats://"))
		if err != nil {
			return
		}
		defer server.Close()
		if ended.Load() >= times {
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			_, _ = io.Copy(client, server)
			return
		}
		info, err := bufio.NewReader(server).ReadBytes('\n')
		if err != nil {
			return
		}
		if _, err := client.Write(info); err != nil {
			return
		}
		if login, err := bufio.NewReader(client).ReadString('\n'); err == nil && strings.HasPrefix(login, "CONNECT ") {
			ended.Add(1)
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go pass(client)
		}
	}()
	return "nats://" + listener.Addr().String(), ended
}

func TestALoginWithoutAnAnswerIsNoRefusal(t *testing.T) {
	nothing := func(string) (string, bool) { return "", false }
	hub := newSessionHub(t)
	hub.admit("tok-1")
	between := clocktest.New(time.Now())
	between.MoveAtEachArm(t)
	option, keeper := natscred.Session(hub.client)
	url, ended := silentAt(t, hub.url, 3)
	nc, err := bus.Dial("example-session", []string{url}, nothing, bus.WithCredential(option, keeper), bus.WithDialClock(between))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	require.EqualValues(t, 3, ended.Load())
	require.Equal(t, []string{"tok-1"}, hub.seen())
	require.Len(t, hub.asked(), 1, "a connection that ended before the server's answer had the client drop its live token")
}

func TestARefusedTokenToTryAgainIsAskedForNoSoonerThanEachHalfMinute(t *testing.T) {
	hub := newSessionHub(t, tradeAnswer{status: http.StatusOK, problem: "try_again"}, tradeAnswer{status: http.StatusOK, problem: "try_again"})
	hub.admit("tok-3")
	handlers := hostsHandlers(t)
	option, _ := natscred.Session(hub.client)
	nc, err := nats.Connect(hub.url, handlers.option, nats.RetryOnFailedConnect(true), option)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	for asked := 1; asked <= 2; asked++ {
		handlers.awaitFailed(t, 5)
		hub.clock.Advance(29 * time.Second)
		handlers.awaitFailed(t, 5)
		require.Len(t, hub.asked(), asked, "a refusal asked for a token inside the half minute")
		hub.clock.Advance(time.Second)
		testwait.Eventually(t, "the trade at the half minute", func() bool { return len(hub.asked()) == asked+1 })
	}
	handlers.awaitConnected(t, "the admission by the token without the problem", 1)
}

func TestAFailedAskAfterARefusalPresentsTheKeptTokenAndAsksAgainAtTheEndOfTheRetryWait(t *testing.T) {
	hub := newSessionHub(t, tradeAnswer{status: http.StatusOK}, tradeAnswer{status: http.StatusInternalServerError})
	hub.admit("tok-3")
	handlers := hostsHandlers(t)
	option, _ := natscred.Session(hub.client)
	nc, err := nats.Connect(hub.url, handlers.option, nats.RetryOnFailedConnect(true), option)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	handlers.awaitFailed(t, 8)
	hub.clock.Advance(14 * time.Second)
	handlers.awaitFailed(t, 5)
	require.Len(t, hub.asked(), 2, "a redial repeated the ask that failed inside the retry wait")
	require.Empty(t, slices.DeleteFunc(hub.seen(), func(token string) bool { return token == "tok-1" }),
		"a dial after the failed ask presented another token than the kept one")
	require.GreaterOrEqual(t, hub.times("tok-1"), 13, "the dials after the failed ask presented no token: the drop discarded the live token")
	hub.clock.Advance(time.Second)
	handlers.awaitConnected(t, "the admission by the token of the ask at the end of the retry wait", 1)
	require.Len(t, hub.asked(), 3)
}

// R4 of the hold (dispatch://INFRA-4143/spec): the Go broker client discards no credential because of
// a hold. Through the hold the hub refuses the person's token and the broker refuses each trade.
func TestTwoRefusalsDuringAHoldKeepTheTokenAndTradeAtMostOncePerRetryWait(t *testing.T) {
	t.Parallel()
	hub := newSessionHub(t)
	option, _ := natscred.Session(hub.client)
	options := nats.GetDefaultOptions()
	require.NoError(t, option(&options))
	ctx, stop := context.WithCancel(t.Context())
	renewing := make(chan struct{})
	go func() {
		defer close(renewing)
		_ = hub.client.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil })
	}()
	t.Cleanup(func() {
		stop()
		<-renewing
	})
	dial := func(what string) string {
		t.Helper()
		token, err := presentedAtLogin(&options)
		require.NoError(t, err, what)
		return token
	}
	testwait.Eventually(t, "the renewal loop's first trade", func() bool { return len(hub.asked()) == 1 })
	require.Equal(t, "tok-1", dial("the first dial"))
	options.ReconnectedCB(nil)

	hub.holding.Store(true)
	for range 2 {
		require.Equal(t, "tok-1", dial("a dial that the hub refuses during the hold"))
		options.ReconnectErrCB(nil, nats.ErrAuthorization)
	}
	dropped := hub.clock.Now()
	const heldFor = 8 * time.Minute
	for second := range int(heldFor / time.Second) {
		require.Equal(t, "tok-1", dial(fmt.Sprintf("the dial %d s after the hub's second refusal", second)),
			"the second refusal during a hold discarded the live token: a hold discards no credential (R4)")
		options.ReconnectErrCB(nil, nats.ErrAuthorization)
		hub.clock.Advance(time.Second)
	}
	hub.mu.Lock()
	var offsets []time.Duration
	for _, at := range hub.tradedAt[1:] {
		offsets = append(offsets, at.Sub(dropped))
	}
	hub.mu.Unlock()
	const s = time.Second
	require.Equal(t,
		[]time.Duration{0, 15 * s, 45 * s, 105 * s, 165 * s, 225 * s, 285 * s, 345 * s, 405 * s, 465 * s},
		offsets,
		"the trades of the hold, after the hub's second refusal: one at once, then one at the end of each retry wait, 15 s doubling to a minute, from the dials and the renewal loop together")

	hub.holding.Store(false)
	released := hub.clock.Now()
	require.Equal(t, "tok-1", dial("the first dial after the release"))
	options.ReconnectedCB(nil)
	require.LessOrEqual(t, hub.clock.Now().Sub(released), 40*time.Second, "the release seen at the hub within R4's 40 seconds")
	for hub.clock.Now().Sub(dropped) < 525*s {
		hub.clock.Advance(time.Second)
		require.NotEmpty(t, dial("a dial after the release"))
		options.ReconnectedCB(nil)
	}
	require.NotEqual(t, "tok-1", dial("the dial after the end of the retry wait that ran at the release"),
		"no token landed at the end of the retry wait that ran at the release")
}

func TestAnAdmissionEndsTheNamingOfReplacedSessions(t *testing.T) {
	hub := newSessionHub(t)
	hub.admit("tok-2")
	handlers := hostsHandlers(t)
	option, _ := natscred.Session(hub.client)
	nc, err := nats.Connect(hub.url, handlers.option, nats.RetryOnFailedConnect(true), option)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	handlers.awaitConnected(t, "the first admission", 1)
	hub.clock.Advance(8 * time.Minute)
	_, err = hub.client.Token(t.Context())
	require.NoError(t, err)
	var named []string
	for _, form := range hub.asked() {
		named = append(named, strings.Join(form["envoy_replaces"], ","))
		require.Equal(t, "legacy native", form.Get("envoy_paths"))
	}
	require.Equal(t, []string{"ses_before", "ses_before", ""}, named)
}
