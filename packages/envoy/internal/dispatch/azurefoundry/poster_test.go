//go:build testhooks

package azurefoundry

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testToken   = "test-entra-token-never-in-errors"
	testKey     = "test-azure-key-never-in-errors"
	testSecret  = "secret-text-of-a-request"
	answerLimit = 1 << 10
)

type testAnswer struct {
	Results []int `json:"results"`
}

func testPoster(t *testing.T, server *httptest.Server, cfg Config) *Poster {
	t.Helper()
	cfg.Name, cfg.Route, cfg.AnswerLimit = "test: azure", "/v1/route", answerLimit
	if cfg.Endpoint == "" {
		cfg.Endpoint = server.URL + "/models"
	}
	if cfg.APIKey == "" && cfg.Tokens == nil {
		cfg.Tokens = TokensForTest{Value: testToken}
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = server.Client()
	}
	poster, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return poster
}

func post(ctx context.Context, poster *Poster) (testAnswer, http.Header, error) {
	var answer testAnswer
	request, err := poster.Request(ctx, map[string]string{"query": testSecret})
	if err != nil {
		return answer, nil, err
	}
	header, err := poster.Do(request, &answer)
	return answer, header, err
}

func answering(status int, body string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Request-Id", "answered")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
}

func failedAs(t *testing.T, err error, kind Kind, status int, code string) *Error {
	t.Helper()
	var failed *Error
	if !errors.As(err, &failed) || failed.Kind != kind || failed.Status != status || failed.Code != code {
		t.Fatalf("error = %#v, want an *Error of kind %s, status %d and code %q", err, kind, status, code)
	}
	for _, leak := range []string{testToken, testKey, testSecret, "planted"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error %q holds %q", err, leak)
		}
	}
	return failed
}

func TestNewRefusesAMisshapenConfig(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	valid := Config{Name: "test: azure", Endpoint: server.URL + "/models", Route: "/v1/route", APIKey: testKey, HTTPClient: server.Client(), AnswerLimit: answerLimit}
	if _, err := New(valid); err != nil {
		t.Fatalf("New(a valid config): %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Config)
	}{
		{"no endpoint", func(c *Config) { c.Endpoint = "" }},
		{"a relative endpoint", func(c *Config) { c.Endpoint = "example.services.ai.azure.com/models" }},
		{"an endpoint with no host", func(c *Config) { c.Endpoint = "https:///models" }},
		{"an unparsable endpoint", func(c *Config) { c.Endpoint = "https://exa mple/%zz" }},
		{"an endpoint with a query", func(c *Config) { c.Endpoint += "?api-version=1" }},
		{"an endpoint with a fragment", func(c *Config) { c.Endpoint += "#route" }},
		{"no credential", func(c *Config) { c.APIKey = "" }},
		{"both credentials", func(c *Config) { c.Tokens = TokensForTest{Value: testToken} }},
		{"no answer limit", func(c *Config) { c.AnswerLimit = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.change(&cfg)
			if poster, err := New(cfg); err == nil || !strings.HasPrefix(err.Error(), "test: azure: ") {
				t.Errorf("New(%s) = %+v, %v; want an error that begins with the config's name", tc.name, poster, err)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("New called the service %d times, want none", n)
	}
}

type signInKey struct{}

type callerTokens struct{}

func (callerTokens) Token(ctx context.Context) (string, error) {
	if ctx.Value(signInKey{}) != "the caller's" {
		return "", errors.New("sign-in got a context other than the caller's")
	}
	return testToken, nil
}

func TestAPosterPostsJSONToItsRouteWithOneCredential(t *testing.T) {
	t.Parallel()
	poster, err := New(Config{Endpoint: "https://Example-Resource.services.ai.azure.com/models/", Route: "/v1/route", APIKey: testKey, AnswerLimit: answerLimit})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, want := [3]string{poster.url, poster.Host(), poster.Path()}, [3]string{"https://Example-Resource.services.ai.azure.com/models/v1/route",
		"example-resource.services.ai.azure.com", "/models"}; got != want {
		t.Errorf("URL, Host and Path = %q, want %q", got, want)
	}
	for _, tc := range []struct {
		name               string
		cfg                Config
		key, authorization string
	}{
		{"the key form", Config{APIKey: testKey}, testKey, ""},
		{"the keyless form", Config{Tokens: callerTokens{}}, "", "Bearer " + testToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			var body map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = []string{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), r.Header.Get("Accept"), r.Header.Get("api-key"), r.Header.Get("Authorization")}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode request body: %v", err)
				}
				w.Header().Set("X-Request-Id", "answered")
				_, _ = io.WriteString(w, `{"results":[2,0,1]}`)
			}))
			defer server.Close()
			tc.cfg.Endpoint, tc.cfg.Query = server.URL+"/models/", url.Values{"api-version": {"2024-05-01-preview"}}
			answer, header, err := post(context.WithValue(t.Context(), signInKey{}, "the caller's"), testPoster(t, server, tc.cfg))
			if err != nil || !reflect.DeepEqual(answer.Results, []int{2, 0, 1}) || header.Get("X-Request-Id") != "answered" {
				t.Fatalf("post = %v, header %v, %v; want [2 0 1] and the answer's header", answer, header, err)
			}
			want := []string{http.MethodPost, "/models/v1/route", "api-version=2024-05-01-preview", "application/json", "application/json", tc.key, tc.authorization}
			if !reflect.DeepEqual(got, want) || body["query"] != testSecret {
				t.Errorf("request = %q with body %v, want %q with the payload", got, body, want)
			}
		})
	}
}

func TestAFailedSignInOrEncodingGivesNoRequest(t *testing.T) {
	t.Parallel()
	server := answering(http.StatusOK, `{"results":[]}`)
	defer server.Close()
	signIn := fmt.Errorf("simulated sign-in failure: %w", context.DeadlineExceeded)
	request, err := testPoster(t, server, Config{Tokens: TokensForTest{Err: signIn}}).Request(t.Context(), map[string]string{"query": testSecret})
	failedAs(t, err, "sign_in", 0, "")
	if request != nil || !strings.Contains(err.Error(), "simulated sign-in failure") || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Request = %v, %q; want no request and the sign-in's failure, which wraps its cause", request, err)
	}
	request, err = testPoster(t, server, Config{}).Request(t.Context(), func() {})
	if failedAs(t, err, "request", 0, ""); request != nil {
		t.Errorf("Request of a payload JSON cannot encode = %v, want none", request)
	}
}

func TestAPosterRefusesAnAnswerItCannotTakeWhole(t *testing.T) {
	t.Parallel()
	answer := `{"results":[1,0]}`
	for _, tc := range []struct {
		name, body string
		status     int
		kind       Kind
		code, text string
	}{
		{name: "a 429 with Azure's error code", status: http.StatusTooManyRequests,
			body: `{"error":{"code":"RateLimitReached","message":"planted"}}`, kind: "http", code: "RateLimitReached", text: `test: azure: HTTP 429, error code "RateLimitReached"`},
		{name: "a 502 that is not JSON", status: http.StatusBadGateway, body: "<html>planted</html>", kind: "http", text: "test: azure: HTTP 502"},
		{name: "an answer past the cap", body: `{"results":[],"pad":"` + strings.Repeat("planted", answerLimit) + `"}`,
			kind: "too_large", text: "test: azure: answer exceeds 1024 bytes"},
		{name: "white space one byte past the cap", body: answer + strings.Repeat(" ", answerLimit+1-len(answer)),
			kind: "too_large", text: "test: azure: answer exceeds 1024 bytes"},
		{name: "malformed JSON", body: `{"results":[1,`, kind: "decode", text: "test: azure: decode answer: "},
		{name: "a body that is not JSON", body: "<html>planted</html>", kind: "decode", text: "test: azure: decode answer: "},
		{name: "a second JSON value after the answer", body: answer + answer, kind: "decode",
			text: "test: azure: decode answer: after the answer's JSON value: a second value"},
		{name: "bytes after the answer", body: answer + "\n<html>planted</html>", kind: "decode",
			text: "test: azure: decode answer: after the answer's JSON value: invalid character '<'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := answering(cmp.Or(tc.status, http.StatusOK), tc.body)
			defer server.Close()
			_, header, err := post(t.Context(), testPoster(t, server, Config{}))
			failedAs(t, err, tc.kind, tc.status, tc.code)
			if !strings.HasPrefix(err.Error(), tc.text) || header.Get("X-Request-Id") != "answered" {
				t.Errorf("error %q with header %v, want it to begin %q and the answer's header", err, header, tc.text)
			}
		})
	}
	for name, body := range map[string]string{
		"white space after the answer":       answer + " \r\n\t ",
		"an answer that fills the cap whole": `{"results":[1,0],"pad":"` + strings.Repeat("x", answerLimit-len(`{"results":[1,0],"pad":""}`)) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := answering(http.StatusOK, body)
			defer server.Close()
			if got, _, err := post(t.Context(), testPoster(t, server, Config{})); err != nil || !reflect.DeepEqual(got.Results, []int{1, 0}) {
				t.Fatalf("post = %v, %v; want [1 0]", got, err)
			}
		})
	}
}

func TestAReadThatFailsAfterTheAnswersValueKeepsItsCause(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"results":[1,0]}`)
	}))
	defer server.Close()
	_, _, err := post(t.Context(), testPoster(t, server, Config{}))
	failedAs(t, err, "decode", 0, "")
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error %q does not wrap the read's failure, so a timeout there would not read as one", err)
	}
}

func TestAPosterReadsEachAnswerToItsEndSoOneConnectionServesEveryCall(t *testing.T) {
	t.Parallel()
	answers := []struct {
		status int
		body   string
		kind   Kind
	}{
		{http.StatusOK, `{"results":[1,0]}` + strings.Repeat(" ", answerLimit/2), ""},
		{http.StatusOK, `{"results":[1,0],"pad":"` + strings.Repeat("x", 2*answerLimit) + `"}`, "too_large"},
		{http.StatusInternalServerError, `{"error":{"code":"InternalServerError"}}` + strings.Repeat(" ", 96<<10), "http"},
		{http.StatusOK, `{"results":[1,0]}`, ""},
	}
	var calls, connections atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answer := answers[calls.Add(1)-1]
		first := len(answer.body) * 3 / 4
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body[:first])
		w.(http.Flusher).Flush()
		testwait.Span(t, 100*time.Millisecond, "net/http reads on for up to 50 ms after a body's close, which would hide an answer that Do left unread")
		_, _ = io.WriteString(w, answer.body[first:])
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.Start()
	defer server.Close()
	poster := testPoster(t, server, Config{})
	for i, answer := range answers {
		_, _, err := post(t.Context(), poster)
		var failed *Error
		if answer.kind == "" && err != nil || answer.kind != "" && (!errors.As(err, &failed) || failed.Kind != answer.kind) {
			t.Fatalf("call %d = %v, want kind %q (none: no error)", i+1, err, answer.kind)
		}
	}
	if n := connections.Load(); n != 1 {
		t.Errorf("%d calls opened %d connections, want 1: an answer was not read to its end", len(answers), n)
	}
}

func TestAFailedCallPrintsNoURLItWasGiven(t *testing.T) {
	t.Parallel()
	refused := testport.Refused(t)
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer tlsServer.Close()
	const secret = "madeUpTokenInTheURL0123"
	for endpoint, want := range map[string]string{
		"http://" + secret + "@" + refused + "/models": "test: azure: connection refused",
		"http://" + refused + "/models":                "test: azure: dial tcp " + refused + ": connect: connection refused",
		tlsServer.URL + "/models":                      "test: azure: tls: failed to verify certificate: x509: ",
	} {
		query := url.Values{"api-version": {"2024-05-01-preview"}}
		_, header, err := post(t.Context(), testPoster(t, tlsServer, Config{Endpoint: endpoint, Query: query, HTTPClient: http.DefaultClient}))
		failedAs(t, err, "transport", 0, "")
		if !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), secret[:10]) || header != nil {
			t.Errorf("a call to %s = %q with header %v, want %q and no header", endpoint, err, header, want)
		}
	}
}

func TestAPosterNeverFollowsARedirectWithItsCredential(t *testing.T) {
	t.Parallel()
	for name, cfg := range map[string]Config{"the key form": {APIKey: testKey}, "the keyless form": {}} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, `{"results":[0]}`)
			}))
			defer other.Close()
			redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/models/v1/route", http.StatusTemporaryRedirect)
			}))
			defer redirecting.Close()
			_, _, err := post(t.Context(), testPoster(t, redirecting, cfg))
			failedAs(t, err, "http", http.StatusTemporaryRedirect, "")
			if n := calls.Load(); n != 0 {
				t.Errorf("the redirect's target served %d calls, want none", n)
			}
		})
	}
}

func TestACallersClientStillFollowsRedirectsAfterNew(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/done", http.StatusFound) })
	mux.HandleFunc("/done", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server := httptest.NewServer(mux)
	defer server.Close()
	caller := server.Client()
	testPoster(t, server, Config{HTTPClient: caller})
	response, err := caller.Get(server.URL + "/start")
	if err != nil {
		t.Fatalf("a GET on the caller's client after New: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("the caller's redirect returned HTTP %d, want %d from /done", response.StatusCode, http.StatusNoContent)
	}
}

func TestACancelEndsTheCallInFlight(t *testing.T) {
	t.Parallel()
	arrived, ended, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(arrived)
		select {
		case <-r.Context().Done():
			close(ended)
		case <-released:
		}
	}))
	defer func() {
		close(released)
		server.Close()
	}()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		select {
		case <-arrived:
			cancel()
		case <-ctx.Done():
		}
	}()
	_, _, err := post(ctx, testPoster(t, server, Config{}))
	failedAs(t, err, "transport", 0, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	testwait.Receive(t, "the end of the server's request context, which the cancel ends", ended)
}

func TestBadAnswerMarksAClientsRefusal(t *testing.T) {
	t.Parallel()
	refusal := errors.New("rerank: azure answered no results")
	if failed := failedAs(t, BadAnswer(refusal), "bad_answer", 0, ""); !errors.Is(failed, refusal) || failed.Error() != refusal.Error() {
		t.Errorf("BadAnswer = %v, want the refusal itself", failed)
	}
}
