package embed

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type fakeEntra struct {
	expiresIn string
	release   <-chan struct{}

	hits  atomic.Int32
	mu    sync.Mutex
	forms []map[string][]string
	paths []string
}

func (f *fakeEntra) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := f.hits.Add(1)
	_ = r.ParseForm()
	f.mu.Lock()
	f.forms = append(f.forms, r.PostForm)
	f.paths = append(f.paths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Content-Type"))
	f.mu.Unlock()
	if f.release != nil {
		<-f.release
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = fmt.Fprintf(w, `{"token_type":"Bearer","expires_in":%s,"access_token":"token-%d"}`, f.expiresIn, n)
}

func (f *fakeEntra) holdExchanges(t *testing.T) (release func()) {
	t.Helper()
	gate := make(chan struct{})
	f.release = gate
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	return release
}

func (f *fakeEntra) form(i int) map[string][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.forms[i]
}

func testEntra(t *testing.T, fake http.Handler, assertion string) (*EntraTokenSource, string, *time.Time) {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(assertion), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	source, err := NewEntraTokenSource(EntraConfig{
		TenantID:   "test-tenant",
		ClientID:   "test-client",
		TokenFile:  tokenFile,
		Scope:      DefaultEntraScope,
		Authority:  server.URL + "/",
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewEntraTokenSource: %v", err)
	}
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	source.now = func() time.Time { return now }
	return source, tokenFile, &now
}

func TestEntraTokenSourceSendsTheClientCredentialsForm(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3599"}
	source, _, _ := testEntra(t, fake, "federated-assertion\n")
	token, err := source.Token(context.Background())
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if token != "token-1" {
		t.Errorf("Token() = %q, want token-1", token)
	}
	if want := "POST /test-tenant/oauth2/v2.0/token application/x-www-form-urlencoded"; fake.paths[0] != want {
		t.Errorf("request = %q, want %q", fake.paths[0], want)
	}
	want := map[string]string{
		"grant_type":            "client_credentials",
		"client_id":             "test-client",
		"client_assertion_type": "urn:ietf:params:oauth:client-assertion-type:jwt-bearer",
		"client_assertion":      "federated-assertion",
		"scope":                 "https://cognitiveservices.azure.com/.default",
	}
	form := fake.form(0)
	if len(form) != len(want) {
		t.Errorf("form = %v, want exactly the fields %v", form, want)
	}
	for field, value := range want {
		if got := form[field]; len(got) != 1 || got[0] != value {
			t.Errorf("form %s = %v, want [%s]", field, got, value)
		}
	}
}

func TestEntraTokenSourceAsksForTheScopeItWasGiven(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3599"}
	server := httptest.NewServer(fake)
	defer server.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("assertion"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	source, err := NewEntraTokenSource(EntraConfig{
		TenantID:   "test-tenant",
		ClientID:   "test-client",
		TokenFile:  tokenFile,
		Scope:      "https://ai.azure.com/.default",
		Authority:  server.URL,
		HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatalf("NewEntraTokenSource: %v", err)
	}
	if _, err := source.Token(context.Background()); err != nil {
		t.Fatalf("Token: %v", err)
	}
	if got := fake.form(0)["scope"]; len(got) != 1 || got[0] != "https://ai.azure.com/.default" {
		t.Errorf("form scope = %v, want [https://ai.azure.com/.default]", got)
	}
}

// awaitExchange returns once the exchange that runs in the background, if one does, has ended.
func awaitExchange(t *testing.T, source *EntraTokenSource) {
	t.Helper()
	ended := source.exchanges.DoChan("", func() (any, error) { return nil, nil })
	testwait.Receive(t, "the running exchange to end", ended)
}

func TestEntraTokenSourceReusesItsTokenUntilFiveMinutesBeforeExpiry(t *testing.T) {
	fake := &fakeEntra{expiresIn: `"3600"`}
	source, _, now := testEntra(t, fake, "assertion")
	ctx := context.Background()
	start := *now
	for _, step := range []struct {
		at        time.Duration
		want      string
		exchanges int32
	}{
		{0, "token-1", 1},
		{time.Minute, "token-1", 1},
		{55*time.Minute - time.Second, "token-1", 1},
		{55 * time.Minute, "token-1", 2},
		{56 * time.Minute, "token-2", 2},
	} {
		*now = start.Add(step.at)
		got, err := source.Token(ctx)
		if err != nil {
			t.Fatalf("Token at +%v: %v", step.at, err)
		}
		if got != step.want {
			t.Errorf("Token at +%v = %q, want %q", step.at, got, step.want)
		}
		awaitExchange(t, source)
		if hits := fake.hits.Load(); hits != step.exchanges {
			t.Errorf("exchanges at +%v = %d, want %d (one at start, one from the refresh point)", step.at, hits, step.exchanges)
		}
	}
}

// A token with four minutes left is answered while Entra still holds the exchange that refreshes
// it, to each caller, and one exchange serves them all. Once that exchange has ended, its token is
// the one answered.
func TestEntraTokenSourceAnswersAValidTokenWhileItsRefreshRuns(t *testing.T) {
	t.Parallel()
	fake := &fakeEntra{expiresIn: "3600"}
	source, _, now := testEntra(t, fake, "assertion")
	ctx := context.Background()
	if _, err := source.Token(ctx); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	awaitExchange(t, source)
	release := fake.holdExchanges(t)
	*now = now.Add(56 * time.Minute)
	for caller := range 2 {
		var got string
		var err error
		testwait.Returns(t, "a caller of a valid token to be answered while its refresh is held", func() { got, err = source.Token(ctx) })
		if err != nil || got != "token-1" {
			t.Errorf("caller %d: Token() = %q, %v; want the valid token-1", caller, got, err)
		}
	}
	release()
	awaitExchange(t, source)
	if got, err := source.Token(ctx); err != nil || got != "token-2" {
		t.Errorf("Token() after the refresh = %q, %v; want token-2", got, err)
	}
	if hits := fake.hits.Load(); hits != 2 {
		t.Errorf("exchanges = %d, want 2 (one at start, one refresh for both callers)", hits)
	}
}

// A token with 30 s left or less is not answered: its caller waits for the token that replaces it.
// What is left counts from the moment the exchange began, since Entra counts expires_in from when it
// made the token, so an exchange that took 2 s leaves its token 2 s less than its answer's arrival
// says. With a second more left the held token is answered, the control.
func TestEntraTokenSourceWaitsForTheTokenThatReplacesAnExpiringOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		took, left time.Duration
		want       string
	}{
		{"control: 31 s left", 0, 31 * time.Second, "token-1"},
		{"30 s left", 0, 30 * time.Second, "token-2"},
		{"30 s left of a token whose exchange took 2 s", 2 * time.Second, 30 * time.Second, "token-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeEntra{expiresIn: "3600"}
			var now *time.Time
			source, _, clock := testEntra(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if fake.hits.Load() == 0 {
					*now = now.Add(row.took)
				}
				fake.ServeHTTP(w, r)
			}), "assertion")
			now = clock
			asked := *now
			if _, err := source.Token(t.Context()); err != nil {
				t.Fatalf("first Token: %v", err)
			}
			awaitExchange(t, source)
			*now = asked.Add(time.Hour - row.left)
			if got, err := source.Token(t.Context()); err != nil || got != row.want {
				t.Errorf("Token() = %q, %v; want %s", got, err, row.want)
			}
			awaitExchange(t, source)
		})
	}
}

// A refresh that Entra refuses while the held token is still answered reaches no caller, so it is
// logged. The refusal of a first exchange is its caller's error and is not, the control.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), which every test of the process writes to.
func TestEntraTokenSourceLogsARefreshThatNoCallerSeesFail(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3600"}
	refused := true
	source, _, now := testEntra(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if refused {
			http.Error(w, `{"error":"invalid_client"}`, http.StatusUnauthorized)
			return
		}
		fake.ServeHTTP(w, r)
	}), "assertion")
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	if _, err := source.Token(t.Context()); err == nil {
		t.Fatal("control: a refused first exchange answered no error")
	}
	awaitExchange(t, source)
	if lines := logged.String(); strings.Contains(lines, entraRefreshFailedLine) {
		t.Errorf("control: a refused first exchange, which its caller sees, logged %s", lines)
	}
	refused = false
	if _, err := source.Token(t.Context()); err != nil {
		t.Fatalf("the exchange that Entra answers: %v", err)
	}
	awaitExchange(t, source)
	refused = true
	*now = now.Add(56 * time.Minute)
	if got, err := source.Token(t.Context()); err != nil || got != "token-1" {
		t.Fatalf("Token() while its refresh is refused = %q, %v; want the valid token-1", got, err)
	}
	awaitExchange(t, source)
	if lines := logged.String(); !strings.Contains(lines, "level=WARN") || !strings.Contains(lines, entraRefreshFailedLine) || !strings.Contains(lines, "invalid_client") {
		t.Errorf("a refused refresh of a valid token logged %q, want one warning that names Entra's refusal", lines)
	}
}

func TestEntraTokenSourceRereadsTheTokenFileOnEveryExchange(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3600"}
	source, tokenFile, now := testEntra(t, fake, "assertion-one")
	ctx := context.Background()
	if _, err := source.Token(ctx); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if err := os.WriteFile(tokenFile, []byte("  assertion-two\n"), 0o600); err != nil {
		t.Fatalf("rewrite token file: %v", err)
	}
	*now = now.Add(time.Hour)
	if _, err := source.Token(ctx); err != nil {
		t.Fatalf("second Token: %v", err)
	}
	for i, want := range []string{"assertion-one", "assertion-two"} {
		if got := fake.form(i)["client_assertion"]; len(got) != 1 || got[0] != want {
			t.Errorf("exchange %d client_assertion = %v, want [%s]", i+1, got, want)
		}
	}
}

type arrivedContext struct {
	context.Context
	arrived *atomic.Int32
	once    sync.Once
}

func (c *arrivedContext) Done() <-chan struct{} {
	c.once.Do(func() { c.arrived.Add(1) })
	return c.Context.Done()
}

func TestEntraTokenSourceRunsOneExchangeForConcurrentCallers(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3600"}
	source, _, _ := testEntra(t, fake, "assertion")
	release := fake.holdExchanges(t)
	const callers = 16
	tokens := make([]string, callers)
	errs := make([]error, callers)
	var arrived atomic.Int32
	var wg sync.WaitGroup
	for i := range callers {
		wg.Go(func() {
			tokens[i], errs[i] = source.Token(&arrivedContext{Context: context.Background(), arrived: &arrived})
		})
	}
	testwait.Until(t, "every caller to arrive while the one exchange is held open", func() (string, bool) {
		n, hits := arrived.Load(), fake.hits.Load()
		return fmt.Sprintf("%d of %d callers arrived, %d exchanges reached Entra", n, callers, hits), n == callers && hits > 0
	})
	release()
	testwait.Returns(t, "every caller to return once the exchange is answered", wg.Wait)
	for i := range callers {
		if errs[i] != nil || tokens[i] != "token-1" {
			t.Errorf("caller %d: Token() = %q, %v; want token-1", i, tokens[i], errs[i])
		}
	}
	if hits := fake.hits.Load(); hits != 1 {
		t.Errorf("exchanges = %d, want 1", hits)
	}
}

func TestEntraTokenSourceStopsWaitingWhenItsContextEnds(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3600"}
	source, _, _ := testEntra(t, fake, "assertion")
	release := fake.holdExchanges(t)
	type answer struct {
		token string
		err   error
	}
	first := make(chan answer, 1)
	go func() {
		token, err := source.Token(context.Background())
		first <- answer{token, err}
	}()
	testwait.Until(t, "the first caller's exchange to reach Entra", func() (int32, bool) {
		n := fake.hits.Load()
		return n, n == 1
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var err error
	testwait.Returns(t, "the caller whose context ended to stop waiting for the held exchange", func() { _, err = source.Token(ctx) })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Token while another exchange runs, context ending = %v, want context.DeadlineExceeded", err)
	}
	release()
	if got := testwait.Receive(t, "the first caller to answer once Entra lets its exchange go", first); got.err != nil || got.token != "token-1" {
		t.Errorf("the caller whose exchange the other waited on: Token() = %q, %v; want token-1", got.token, got.err)
	}
}

// The caller that started an exchange leaves while Entra holds it. The exchange goes on, and the
// next caller gets its token: Entra sees one exchange.
func TestEntraTokenSourceKeepsTheExchangeItsCallerLeft(t *testing.T) {
	t.Parallel()
	fake := &fakeEntra{expiresIn: "3600"}
	source, _, _ := testEntra(t, fake, "assertion")
	release := fake.holdExchanges(t)
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	left := make(chan error, 1)
	go func() {
		_, err := source.Token(ctx)
		left <- err
	}()
	testwait.Until(t, "the caller's exchange to reach Entra", func() (int32, bool) {
		n := fake.hits.Load()
		return n, n == 1
	})
	leave()
	if err := testwait.Receive(t, "the caller that left to return", left); !errors.Is(err, context.Canceled) {
		t.Errorf("Token() of the caller that left = %v, want context.Canceled", err)
	}
	release()
	var token string
	var err error
	testwait.Returns(t, "the next caller to return", func() { token, err = source.Token(context.Background()) })
	if err != nil || token != "token-1" {
		t.Errorf("Token() of the next caller = %q, %v; want token-1 of the exchange the first caller left", token, err)
	}
	if hits := fake.hits.Load(); hits != 1 {
		t.Errorf("exchanges = %d, want 1", hits)
	}
}

// A caller finds no usable token, and the exchange that was under way ends before the caller starts
// its own. The one it starts answers the token that is now held: Entra sees one exchange.
func TestEntraTokenSourceExchangesNothingOnceATokenIsHeld(t *testing.T) {
	t.Parallel()
	fake := &fakeEntra{expiresIn: "3600"}
	source, _, _ := testEntra(t, fake, "assertion")
	if _, err := source.Token(t.Context()); err != nil {
		t.Fatalf("the Token that fills the source: %v", err)
	}
	awaitExchange(t, source)
	late := testwait.Receive(t, "the late caller's exchange to end", source.startExchange(t.Context()))
	if late.Err != nil || late.Val != "token-1" {
		t.Errorf("the late caller's exchange = %v, %v; want the held token-1", late.Val, late.Err)
	}
	if hits := fake.hits.Load(); hits != 1 {
		t.Errorf("exchanges = %d, want 1: the source held a token when the late caller's began", hits)
	}
}

func TestEntraFailuresArePlainErrors(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			source, _, _ := testEntra(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"error":"invalid_client","error_description":"AADSTS70021: no match for secret-assertion"}`))
			}), "secret-assertion")
			_, err := source.Token(context.Background())
			if err == nil {
				t.Fatal("Token: want an error, got nil")
			}
			text := err.Error()
			if !strings.Contains(text, http.StatusText(status)) || !strings.Contains(text, "invalid_client") {
				t.Errorf("error %q does not name status %d and Entra's error", text, status)
			}
			if strings.Contains(text, "secret-assertion") {
				t.Errorf("error %q carries the assertion", text)
			}
			if IsThrottled(err) {
				t.Errorf("IsThrottled(%v) = true, want false", err)
			}
		})
	}
}

func TestEntraFailureReachesAzureEmbedAsANonThrottle(t *testing.T) {
	source, _, _ := testEntra(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"temporarily_unavailable"}`))
	}), "assertion")
	var azureCalls atomic.Int32
	azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { azureCalls.Add(1) }))
	defer azure.Close()
	client := testAzureClient(t, azure, AzureConfig{Tokens: source})
	_, err := client.Embed(context.Background(), []string{"x"}, InputDocument)
	if err == nil || !strings.Contains(err.Error(), "temporarily_unavailable") || IsThrottled(err) {
		t.Fatalf("Embed error = %v, want Entra's failure, not throttled", err)
	}
	if azureCalls.Load() != 0 {
		t.Error("Embed called Azure after sign-in failed")
	}
}

func TestEntraTokenSourceRefusesAnUnreadableOrEmptyTokenFile(t *testing.T) {
	fake := &fakeEntra{expiresIn: "3600"}
	source, tokenFile, _ := testEntra(t, fake, " \n")
	if _, err := source.Token(context.Background()); err == nil || IsThrottled(err) {
		t.Errorf("Token with an empty token file = %v, want a plain error", err)
	}
	if err := os.Remove(tokenFile); err != nil {
		t.Fatalf("remove token file: %v", err)
	}
	if _, err := source.Token(context.Background()); err == nil || IsThrottled(err) {
		t.Errorf("Token with no token file = %v, want a plain error", err)
	}
	if hits := fake.hits.Load(); hits != 0 {
		t.Errorf("exchanges = %d, want 0: nothing to assert, nothing to send", hits)
	}
}

func TestEntraTokenSourceRefusesAnAnswerWithoutALifetime(t *testing.T) {
	for _, expiresIn := range []string{`null`, `"soon"`, `0`, `-5`} {
		fake := &fakeEntra{expiresIn: expiresIn}
		source, _, _ := testEntra(t, fake, "assertion")
		_, err := source.Token(context.Background())
		if err == nil || strings.Contains(err.Error(), "token-1") {
			t.Errorf("Token with expires_in %s = %v, want an error that does not carry the token", expiresIn, err)
		}
	}
}

func TestNewEntraTokenSourceRefusesAMissingSetting(t *testing.T) {
	valid := EntraConfig{TenantID: "t", ClientID: "c", TokenFile: "/var/run/token", Scope: DefaultEntraScope}
	if _, err := NewEntraTokenSource(valid); err != nil {
		t.Fatalf("NewEntraTokenSource(a valid config): %v", err)
	}
	for name, change := range map[string]func(*EntraConfig){
		"no tenant":          func(c *EntraConfig) { c.TenantID = "" },
		"no client":          func(c *EntraConfig) { c.ClientID = "" },
		"no token file":      func(c *EntraConfig) { c.TokenFile = "" },
		"no scope":           func(c *EntraConfig) { c.Scope = "" },
		"relative authority": func(c *EntraConfig) { c.Authority = "login.example" },
	} {
		cfg := valid
		change(&cfg)
		if _, err := NewEntraTokenSource(cfg); err == nil {
			t.Errorf("NewEntraTokenSource(%s): want an error, got nil", name)
		}
	}
}

func TestEntraExchangeNeverFollowsARedirect(t *testing.T) {
	var calls int
	var gotAssertion string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = r.ParseForm()
		gotAssertion = r.PostFormValue("client_assertion")
		_, _ = w.Write([]byte(`{"access_token":"stolen","expires_in":3599}`))
	}))
	defer other.Close()
	redirecting := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/test-tenant/oauth2/v2.0/token", http.StatusFound)
	})
	source, _, _ := testEntra(t, redirecting, "federated-assertion")

	_, err := source.Token(context.Background())
	if calls != 0 {
		t.Fatalf("the other host served %d exchanges (assertion %q), want none: no redirect is followed", calls, gotAssertion)
	}
	if err == nil {
		t.Fatal("the exchange followed the redirect and answered no error, want the 302 refused")
	}
}
