package githuboauth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/runlimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oauthExpiring = `{"access_token":"replaced-access-token-not-a-secret","expires_in":28800,` +
		`"refresh_token":"replaced-refresh-token-not-a-secret","refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`
	oauthNonExpiring  = `{"access_token":"replaced-access-token-not-a-secret","scope":"","token_type":"bearer"}`
	oauthBadCode      = `{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired.","error_uri":"/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors/#bad-verification-code"}`
	refreshInvalid    = `{"error":"bad_refresh_token"}`
	tokenWrongSecret  = `{"error":"incorrect_client_credentials","error_description":"The client_id and/or client_secret passed are incorrect.","error_uri":"https://docs.github.com/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors/#incorrect-client-credentials"}`
	tokenUnknown      = `{"error":"Not Found"}`
	githubUserExample = `{"login":"octocat","id":1,"node_id":"MDQ6VXNlcjE=","type":"User","site_admin":false,"name":"monalisa octocat"}`
	userBadCreds      = `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest","status":"401"}`
)

func TestTokenAnswersReadAsThePairARefusalOrNeither(t *testing.T) {
	t.Parallel()
	expiring, err := parseTokens(http.StatusOK, []byte(oauthExpiring))
	if err != nil || expiring != (Tokens{
		AccessToken: "replaced-access-token-not-a-secret", RefreshToken: "replaced-refresh-token-not-a-secret",
		AccessExpiresIn: 28800 * time.Second, RefreshExpiresIn: 15897600 * time.Second,
	}) {
		t.Errorf("oauth-expiring: %+v, %v", expiring, err)
	}
	nonExpiring, err := parseTokens(http.StatusOK, []byte(oauthNonExpiring))
	if err != nil || nonExpiring != (Tokens{AccessToken: "replaced-access-token-not-a-secret"}) {
		t.Errorf("oauth-nonexpiring: %+v, %v", nonExpiring, err)
	}
	for name, row := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"oauth-error bad_verification_code": {http.StatusOK, oauthBadCode, ErrRefused},
		"refresh-invalid bad_refresh_token": {http.StatusOK, refreshInvalid, ErrRefused},
		"incorrect_client_credentials":      {http.StatusOK, tokenWrongSecret, ErrClient},
		"an unknown client's 404":           {http.StatusNotFound, tokenUnknown, ErrClient},
		"a server error":                    {http.StatusBadGateway, `<html>bad gateway</html>`, nil},
		"a 200 that is no JSON":             {http.StatusOK, `access_token=x&token_type=bearer`, nil},
		"a 200 with no access token":        {http.StatusOK, `{"token_type":"bearer"}`, nil},
	} {
		tokens, err := parseTokens(row.status, []byte(row.body))
		if err == nil || tokens != (Tokens{}) {
			t.Errorf("%s: %+v, %v, want an error and no tokens", name, tokens, err)
			continue
		}
		for _, kind := range []error{ErrRefused, ErrClient, ErrUnsent} {
			if errors.Is(err, kind) != (kind == row.want) {
				t.Errorf("%s: %v, is %v = %t, want %t", name, err, kind, errors.Is(err, kind), kind == row.want)
			}
		}
	}
}

func TestUserAnswersNameTheNumericAccountOrRefuseTheToken(t *testing.T) {
	t.Parallel()
	user, err := parseUser(http.StatusOK, []byte(githubUserExample))
	if err != nil || user != (User{ID: 1, Login: "octocat"}) {
		t.Errorf("github-user example: %+v, %v", user, err)
	}
	if _, err := parseUser(http.StatusUnauthorized, []byte(userBadCreds)); !errors.Is(err, ErrRefused) {
		t.Errorf("github-user-bad-credentials: %v, want ErrRefused", err)
	}
	for name, row := range map[string]struct {
		status int
		body   string
	}{
		"a rate limit's 403": {http.StatusForbidden, `{"message":"API rate limit exceeded for user ID 1."}`},
		"no numeric id":      {http.StatusOK, `{"login":"octocat"}`},
		"no login":           {http.StatusOK, `{"id":1}`},
	} {
		if _, err := parseUser(row.status, []byte(row.body)); err == nil || errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want an error that is not ErrRefused", name, err)
		}
	}
}

func TestRequestsCarryTheirGrantAndLostAnswersAreUncertain(t *testing.T) {
	t.Parallel()
	const secret = "client-secret-not-a-secret"
	type seen struct {
		method, path, accept, authorization string
		form                                url.Values
	}
	requests := make(chan seen, 8)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- seen{r.Method, r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Authorization"), r.PostForm}
		switch {
		case r.URL.Path == "/login/oauth/access_token" && r.PostForm.Get("grant_type") == "refresh_token":
			w.Header().Set("Content-Length", "200")
			_, _ = w.Write([]byte(`{"access_token":"`))
		case r.URL.Path == "/login/oauth/access_token":
			_, _ = w.Write([]byte(oauthExpiring))
		case r.URL.Path == "/applications/Iv1.client/token":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	client := New("Iv1.client", secret, github.URL, github.URL)

	tokens, err := client.Exchange(t.Context(), "the-code", "the-verifier", "https://dispatch.example/auth/github/callback")
	if err != nil || tokens.AccessToken != "replaced-access-token-not-a-secret" {
		t.Fatalf("the exchange: %+v, %v", tokens, err)
	}
	exchange := <-requests
	if exchange.method != http.MethodPost || exchange.path != "/login/oauth/access_token" || exchange.accept != "application/json" ||
		exchange.form.Get("client_id") != "Iv1.client" || exchange.form.Get("client_secret") != secret ||
		exchange.form.Get("code") != "the-code" || exchange.form.Get("code_verifier") != "the-verifier" ||
		exchange.form.Get("redirect_uri") != "https://dispatch.example/auth/github/callback" || exchange.form.Has("grant_type") {
		t.Errorf("the exchange sent %+v", exchange)
	}

	_, err = client.Refresh(t.Context(), "the-refresh-token")
	if err == nil || errors.Is(err, ErrRefused) || errors.Is(err, ErrClient) || errors.Is(err, ErrUnsent) {
		t.Errorf("a refresh whose answer was cut off: %v, want an error of neither kind", err)
	}
	if refresh := <-requests; refresh.form.Get("grant_type") != "refresh_token" || refresh.form.Get("refresh_token") != "the-refresh-token" {
		t.Errorf("the refresh sent %+v", refresh)
	}
	if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "the-refresh-token")) {
		t.Errorf("the refresh's error %q quotes a credential", err)
	}

	if err := client.Revoke(t.Context(), "the-access-token"); err != nil {
		t.Errorf("the revocation: %v", err)
	}
	revoke := <-requests
	request, _ := http.NewRequest(http.MethodDelete, "/", nil)
	request.SetBasicAuth("Iv1.client", secret)
	if revoke.method != http.MethodDelete || revoke.path != "/applications/Iv1.client/token" || revoke.authorization != request.Header.Get("Authorization") {
		t.Errorf("the revocation sent %+v", revoke)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	_ = listener.Close()
	if _, err := New("Iv1.client", secret, closed, closed).Refresh(t.Context(), "the-refresh-token"); !errors.Is(err, ErrUnsent) {
		t.Errorf("a refresh to an address nothing listens at: %v, want ErrUnsent", err)
	}
}

func TestARefreshWaitingForAConnectionIsUnsentAtItsRequestsLimit(t *testing.T) {
	t.Parallel()
	var refreshes atomic.Int64
	held, release := make(chan struct{}, 1), make(chan struct{})
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/held" {
			held <- struct{}{}
			<-release
			return
		}
		refreshes.Add(1)
		_, _ = w.Write([]byte(oauthExpiring))
	}))
	t.Cleanup(github.Close)
	defer close(release)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxConnsPerHost = 1
	t.Cleanup(transport.CloseIdleConnections)
	client := New("Iv1.client", "client-secret-not-a-secret", github.URL, github.URL)
	client.http.Transport = transport
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, github.URL+"/held", nil)
	if err != nil {
		t.Fatal(err)
	}
	holder := make(chan error, 1)
	go func() {
		response, err := client.http.Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		holder <- err
	}()
	testwait.Receive(t, "the request holding the transport's only connection", held)
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	limited, end := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(t.Context())
	defer end()
	waiting := make(chan struct{}, 1)
	var connected atomic.Bool
	limited = httptrace.WithClientTrace(limited, &httptrace.ClientTrace{
		GetConn: func(string) { waiting <- struct{}{} },
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	answered := make(chan error, 1)
	go func() {
		_, err := client.Refresh(limited, "refresh-token-not-a-secret")
		answered <- err
	}()
	testwait.Receive(t, "the refresh to ask for the occupied connection", waiting)
	runs.Advance(10 * time.Minute)
	err = testwait.Receive(t, "the waiting refresh to end at its request's limit", answered)
	if !errors.Is(err, ErrUnsent) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the refresh waiting for a connection: %v, want ErrUnsent and deadline exceeded", err)
	}
	if connected.Load() || refreshes.Load() != 0 {
		t.Errorf("the waiting refresh got a connection %t and sent %d requests, want neither", connected.Load(), refreshes.Load())
	}
	select {
	case err := <-holder:
		t.Errorf("the connection holder ended before its release: %v", err)
	default:
	}
}

func TestARefreshWhoseTLSHandshakeFailsBeforeAConnectionIsUnsent(t *testing.T) {
	t.Parallel()
	var received atomic.Int64
	github := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		received.Add(1)
	}))
	t.Cleanup(github.Close)
	var connected atomic.Bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	})
	_, err := New("Iv1.client", "client-secret-not-a-secret", github.URL, github.URL).Refresh(ctx, "refresh-token-not-a-secret")
	if !errors.Is(err, ErrUnsent) {
		t.Errorf("the refresh whose TLS handshake failed: %v, want ErrUnsent", err)
	}
	if connected.Load() || received.Load() != 0 {
		t.Errorf("the failed handshake got a connection %t and sent %d requests, want neither", connected.Load(), received.Load())
	}
}
