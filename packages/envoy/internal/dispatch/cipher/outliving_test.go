package cipher_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func outlivingTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

func storePersonalToken(t *testing.T, database *store.Store, table, owner string, revoked bool) {
	t.Helper()
	hash := sha256.Sum256([]byte(table + " " + owner))
	scopes := []string{"person"}
	if table == "agent_read_tokens" {
		scopes = []string{"read"}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into `+table+` (owner, name, token_hash, prefix, scopes, revoked_at)
		values ($1, 'agent', $2, 'test', $3, case when $4::boolean then now() end)
	`, owner, hash[:], scopes, revoked); err != nil {
		t.Fatalf("store a personal token of %q in %s: %v", owner, table, err)
	}
}

func personAccessAnswer(t *testing.T, person string, machineLogins, signIns, exchangeEntries, podOperatorMappings int) brokerAnswer {
	t.Helper()
	body, err := json.Marshal(wire.PersonAccessResponse{
		Person: person, MachineLogins: machineLogins, SignIns: signIns,
		ExchangeEntries: exchangeEntries, PodOperatorMappings: podOperatorMappings,
	})
	if err != nil {
		t.Fatal(err)
	}
	return brokerAnswer{status: http.StatusOK, body: string(body)}
}

type brokerAnswer struct {
	status int
	body   string
}

type personAccessBroker struct {
	mu    sync.Mutex
	asks  []string
	auths []string
}

func (b *personAccessBroker) record(r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asks = append(b.asks, r.Method+" "+r.URL.RequestURI())
	b.auths = append(b.auths, r.Header.Get("Authorization"))
}

func (b *personAccessBroker) take() (asks, auths []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	asks, auths = b.asks, b.auths
	b.asks, b.auths = nil, nil
	return asks, auths
}

func (b *personAccessBroker) serve(t *testing.T, answers map[string]brokerAnswer) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.record(r)
		answer, found := answers[r.URL.Query().Get("person")]
		if r.Method != http.MethodGet || r.URL.Path != "/v1/person-access" || !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(server.Close)
	return server
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (b *personAccessBroker) silent(t *testing.T, person string) http.RoundTripper {
	empty := personAccessAnswer(t, person, 0, 0, 0, 0)
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		b.record(r)
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(4 * cipher.CallTimeout):
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(empty.body)),
				Request:    r,
			}, nil
		}
	})
}

func TestOutlivingAccessCountsTokensThenTheBroker(t *testing.T) {
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("DISPATCH_TEST_DATABASE_URL is unset: the question reads Dispatch's personal token tables, so it needs a disposable test database server")
	}
	ctx := context.Background()
	database := storetest.Open(t)
	storePersonalToken(t, database, "agent_tokens", "  Ada@Example.com ", false)
	storePersonalToken(t, database, "agent_read_tokens", "rita@example.com", false)
	storePersonalToken(t, database, "agent_tokens", "bob@example.com", true)
	storePersonalToken(t, database, "agent_read_tokens", "bob@example.com", true)
	storePersonalToken(t, database, "agent_tokens", "\u212aate@example.com", false)
	storePersonalToken(t, database, "agent_tokens", "nina@example.com\u00a0", false)

	broker := &personAccessBroker{}
	refused := brokerAnswer{status: http.StatusInternalServerError, body: `{"code":"INTERNAL","error":"boom"}`}
	server := broker.serve(t, map[string]brokerAnswer{
		"ada@example.com":   refused,
		"rita@example.com":  refused,
		"bob@example.com":   personAccessAnswer(t, "bob@example.com", 0, 0, 0, 0),
		"carol@example.com": personAccessAnswer(t, "carol@example.com", 1, 0, 0, 0),
		"dave@example.com":  personAccessAnswer(t, "dave@example.com", 0, 1, 0, 0),
		"erin@example.com":  personAccessAnswer(t, "erin@example.com", 0, 0, 1, 0),
		"kate@example.com":  personAccessAnswer(t, "kate@example.com", 0, 0, 0, 0),
		"nina@example.com":  refused,
		"pat@example.com":   personAccessAnswer(t, "pat@example.com", 0, 0, 0, 1),
		"frank@example.com": refused,
		"gina@example.com":  {status: http.StatusNotFound, body: `{"code":"NOT_FOUND","error":"not found"}`},
	})
	answering := cipher.New(server.URL, outlivingTokenFile(t, "account-token"))
	silent := cipher.New("http://broker.invalid", outlivingTokenFile(t, "account-token"))
	silent.HTTP.Transport = broker.silent(t, "jill@example.com")

	for _, row := range []struct {
		name   string
		client *cipher.Client
		person string
		has    bool
		failed bool
		status int
		gaveUp bool
		asked  bool
	}{
		{name: "an unrevoked personal token, its owner stored in another spelling", client: answering, person: "ada@example.com", has: true},
		{name: "an unrevoked read-only personal token", client: answering, person: "rita@example.com", has: true},
		{name: "revoked personal tokens and nothing at the broker", client: answering, person: "bob@example.com", asked: true},
		{name: "a machine login alone", client: answering, person: "carol@example.com", has: true, asked: true},
		{name: "a sign-in on a machine alone", client: answering, person: "dave@example.com", has: true, asked: true},
		{name: "an exchange entry alone", client: answering, person: "erin@example.com", has: true, asked: true},
		{name: "a pod account mapping alone", client: answering, person: "pat@example.com", has: true, asked: true},
		{name: "a token whose owner differs only by a KELVIN SIGN is another person's", client: answering, person: "kate@example.com", asked: true},
		{name: "a token whose owner ends in a NO-BREAK SPACE is the person's", client: answering, person: "nina@example.com", has: true},
		{name: "a broker answering 500", client: answering, person: "frank@example.com", failed: true, status: http.StatusInternalServerError, asked: true},
		{name: "a broker without the route (404)", client: answering, person: "gina@example.com", failed: true, status: http.StatusNotFound, asked: true},
		{name: "a broker that answers nothing within CallTimeout", client: silent, person: "jill@example.com", failed: true, gaveUp: true, asked: true},
		{name: "no broker client, an unrevoked personal token", person: "ada@example.com", has: true},
		{name: "no broker client, an unrevoked read-only personal token", person: "rita@example.com", has: true},
		{name: "no broker client, only revoked personal tokens", person: "bob@example.com"},
		{name: "no broker client, a machine login at the broker", person: "carol@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			began := time.Now()
			has, err := api.Outliving(ctx, database.Pool, row.client, row.person)
			took := time.Since(began)
			asks, auths := broker.take()
			if row.failed {
				if err == nil {
					t.Fatalf("Outliving(%q) = %t with no error, want an error", row.person, has)
				}
				if has {
					t.Errorf("Outliving(%q) answered true beside its error %v; an error carries no answer", row.person, err)
				}
				if !strings.Contains(err.Error(), row.person) {
					t.Errorf("Outliving(%q)'s error %q does not name the person", row.person, err)
				}
				var brokerErr *cipher.Error
				if row.status != 0 && (!errors.As(err, &brokerErr) || brokerErr.Status != row.status) {
					t.Errorf("Outliving(%q)'s error %v is not the broker's *Error of status %d", row.person, err, row.status)
				}
				if row.gaveUp && (!errors.Is(err, context.DeadlineExceeded) || took < cipher.CallTimeout) {
					t.Errorf("Outliving(%q) ended after %s with %v, want the client giving up at the end of CallTimeout (%s, context.DeadlineExceeded)", row.person, took, err, cipher.CallTimeout)
				}
			} else {
				if err != nil {
					t.Fatalf("Outliving(%q): %v", row.person, err)
				}
				if has != row.has {
					t.Errorf("Outliving(%q) = %t, want %t", row.person, has, row.has)
				}
			}
			var want []string
			if row.asked {
				want = []string{"GET /v1/person-access?person=" + url.QueryEscape(row.person)}
			}
			if !slices.Equal(asks, want) {
				t.Errorf("Outliving(%q) asked the broker %q, want %q", row.person, asks, want)
			}
			for _, auth := range auths {
				if auth != "Bearer account-token" {
					t.Errorf("the broker was asked under Authorization %q, want Dispatch's own token, Bearer account-token", auth)
				}
			}
		})
	}

	t.Run("the sign-in's ask is the same question", func(t *testing.T) {
		deps := &core.Deps{Store: database}
		deps.AgentSecrets = answering
		ask := api.OutlivingAsk(deps)
		if has, err := ask(ctx, "ada@example.com"); err != nil || !has {
			t.Errorf("OutlivingAsk for ada, who holds an unrevoked personal token = %t, %v; want true", has, err)
		}
		if has, err := ask(ctx, "bob@example.com"); err != nil || has {
			t.Errorf("OutlivingAsk for bob, who holds only revoked tokens and nothing at the broker = %t, %v; want false", has, err)
		}
		if has, err := ask(ctx, "frank@example.com"); err == nil {
			t.Errorf("OutlivingAsk for frank, whose broker answers 500 = %t with no error; want an error", has)
		}
		broker.take()
	})
}
