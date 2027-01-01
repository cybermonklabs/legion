package access_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldSocketServerURL = "https://dispatch.example"

type heldSocketOptions struct {
	Store               *store.Store
	Standing            identity.StandingReader
	IdentityCache       *identity.Cache
	BrokerTokens        func(*store.Store) *ciphertoken.Verifier
	Clock               clock.Clock
	LiveSocketClock     clock.Clock
	LiveSocketPingClock clock.Clock
	CredentialCheck     time.Duration
}

type heldSocketRig struct {
	database       *store.Store
	deps           core.Deps
	finishedChecks func() int64
	url            string
}

func newHeldSocketRig(t *testing.T, options heldSocketOptions) *heldSocketRig {
	t.Helper()
	database := options.Store
	if database == nil {
		database = storetest.Open(t)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	for _, email := range []string{"alice", "bob"} {
		if err := people.Record(t.Context(), email); err != nil {
			t.Fatalf("seed person %q: %v", email, err)
		}
	}
	identityInput := apiaccess.IdentityDepsInput{People: people, Standing: options.Standing}
	if options.BrokerTokens != nil {
		identityInput.BrokerTokens = options.BrokerTokens(database)
	}
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse shared agent tokens: %v", err)
	}
	eventBroker := events.NewBroker()
	documents := docs.New(docs.Deps{
		Store: database, Events: eventBroker, Origins: text.ServerOrigins(heldSocketServerURL, nil, nil),
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := documents.Shutdown(ctx); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people}, IdentityCache: options.IdentityCache,
		AgentTokens: tokens, ServerURL: heldSocketServerURL, Events: eventBroker, Docs: documents,
		Clock: options.Clock, CredentialCheck: options.CredentialCheck, IdentityDepsInput: identityInput,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	deps.LiveSocketClock = options.LiveSocketClock
	deps.LiveSocketPingClock = options.LiveSocketPingClock
	mux := http.NewServeMux()
	finishedChecks := registerHeldSocket(t, mux, deps)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)
	return &heldSocketRig{
		database: database, deps: deps, finishedChecks: finishedChecks,
		url: "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/live",
	}
}

func heldSocketBrokerAnswer(thumbprint string, now time.Time) ciphertoken.Introspection {
	return ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_b1c2d3e4f5a6",
		Person:       "alice",
		ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects:     []string{"BRK"},
		Scope:        "dispatch.write",
		ExpiresAt:    now.Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     ciphertoken.ExchangeClientID,
		Thumbprint:   thumbprint,
	}
}

func heldSocketBrokerTokens(t *testing.T, broker *ciphertokentest.StubBroker, now func() time.Time) func(*store.Store) *ciphertoken.Verifier {
	t.Helper()
	return func(database *store.Store) *ciphertoken.Verifier {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte("dispatch-account-token"), 0o600); err != nil {
			t.Fatalf("write the token file: %v", err)
		}
		verifier, err := ciphertoken.New(ciphertoken.Options{
			BrokerURL:         broker.Server.URL,
			Account:           ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", path),
			Origins:           []string{heldSocketServerURL},
			Replay:            dpopreplay.NewDPoPProofs(database.Pool),
			Address:           auth.ForwardedAddress,
			ServesReadOnly:    true,
			ServesResults:     true,
			ServesApproveOnly: true,
			WaitArm:           testwait.BoundArm(t),
			ServesDeploys:     true,
			Now:               now,
		})
		if err != nil {
			t.Fatalf("build the broker token verifier: %v", err)
		}
		return verifier
	}
}

func holdPerson(t *testing.T, database *store.Store, email, earlier string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update people set held_since = clock_timestamp(), held_earlier_sub = nullif($2, '')
		where email = $1
	`, email, earlier)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s: %v (%d rows)", email, err, tag.RowsAffected())
	}
}

func awaitHeldArmedAt(t testing.TB, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Until(t, what+" armed for "+at.Format(time.RFC3339Nano), func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, slices.ContainsFunc(armed, at.Equal)
	})
}

func awaitHeldArmedCountAt(t testing.TB, fake *clocktest.Fake, what string, at time.Time, count int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s armed %d times for %s", what, count, at.Format(time.RFC3339Nano)), func() ([]time.Time, bool) {
		armed := fake.ArmedChannelTimers()
		return armed, heldArmedCountAt(armed, at) >= count
	})
}

func heldArmedCountAt(armed []time.Time, at time.Time) int {
	count := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			count++
		}
	}
	return count
}

func driveHeldHeartbeats(t testing.TB, rig *heldSocketRig, fake *clocktest.Fake, first time.Time, n int, every time.Duration, sockets int) time.Time {
	t.Helper()
	at := first
	for range n {
		checkHeldHeartbeatsAt(t, rig, fake, at, at.Add(every), sockets)
		at = at.Add(every)
	}
	awaitHeldArmedCountAt(t, fake, "the sockets' next check", at, sockets)
	return at
}

func heldSocketProof(presented *http.Request) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", presented.Header.Get("Authorization"))
	headers.Set("DPoP", presented.Header.Get("DPoP"))
	return headers
}

func (c *heldSocketClient) CloseCode(t *testing.T) (code, messages int) {
	t.Helper()
	messages = c.awaitEnd(t)
	var closed *gws.CloseError
	if errors.As(c.err, &closed) {
		return closed.Code, messages
	}
	t.Logf("the socket ended with an error that carries no close code: %v", c.err)
	return 0, messages
}

func (c *heldSocketClient) awaitEnd(t *testing.T) int {
	t.Helper()
	messages := 0
	return testwait.Until(t, "the socket's end (messages taken so far)", func() (int, bool) {
		for {
			select {
			case <-c.frames:
				messages++
			case <-c.Ended:
				return messages + len(c.frames), true
			default:
				return messages, false
			}
		}
	})
}

func newHeldSocketClient(conn *gws.Conn) *heldSocketClient {
	return &heldSocketClient{conn: conn, frames: make(chan []byte, 4096), Ended: make(chan struct{})}
}

func (c *heldSocketClient) read() *heldSocketClient {
	go func() {
		defer close(c.Ended)
		for {
			kind, data, err := c.conn.ReadMessage()
			if err != nil {
				c.err = err
				return
			}
			if kind != gws.TextMessage {
				c.err = fmt.Errorf("a message of kind %d", kind)
				return
			}
			c.frames <- data
		}
	}()
	return c
}

func heldSocketBearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

type heldSocketClient struct {
	conn   *gws.Conn
	frames chan []byte
	Ended  chan struct{}
	err    error
}

func (c *heldSocketClient) Open() bool {
	select {
	case <-c.Ended:
		return false
	default:
		return true
	}
}

func (rig *heldSocketRig) Dial(t *testing.T, header http.Header) *heldSocketClient {
	t.Helper()
	conn, response, err := gws.DefaultDialer.DialContext(testwait.Context(t), rig.url, header)
	if err != nil {
		t.Fatalf("open %s: %v (response %v)", rig.url, err, response)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return newHeldSocketClient(conn).read()
}

func (c *heldSocketClient) SentNothingUnread(t *testing.T, what string) {
	t.Helper()
	for {
		select {
		case data := <-c.frames:
			var frame struct{ Type string }
			if err := json.Unmarshal(data, &frame); err != nil || frame.Type != "heartbeat" {
				t.Fatalf("%s: the socket sent %.200s", what, data)
			}
		default:
			if !c.Open() {
				t.Fatalf("%s: the socket ended (%v)", what, c.err)
			}
			return
		}
	}
}

func heldSocketPersonalToken(t *testing.T, database *store.Store, owner string, scopes ...string) string {
	t.Helper()
	plaintext, hash := heldSocketAgentToken()
	if scopes == nil {
		scopes = []string{}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
	`, owner, "probe", hash[:], plaintext[len("dsp_"):len("dsp_")+heldSocketAgentTokenPrefixLength], scopes); err != nil {
		t.Fatalf("insert a personal token: %v", err)
	}
	return plaintext
}
