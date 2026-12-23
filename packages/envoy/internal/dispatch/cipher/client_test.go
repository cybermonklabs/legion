package cipher

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/testport"
)

// capturedRequest snapshots what the client actually put on the wire, so a subtest can assert
// on method, path (including querystring), the bearer header carrying Dispatch's ServiceAccount
// token, and the body byte-for-byte.
type capturedRequest struct {
	Method  string
	Path    string
	Auth    string
	Body    []byte
	Browser []string
}

// serveCapturing starts a broker double that records the inbound request and answers with the
// given status and body.
func serveCapturing(t *testing.T, status int, response string) (*httptest.Server, *capturedRequest) {
	t.Helper()
	return serveCapturingAnswer(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	})
}

// serveCapturingAnswer is serveCapturing answering with what write writes: its status, its
// headers and its body, such as the broker's own answer a test replays
// (unreadablekeysettest.Answer.Write).
func serveCapturingAnswer(t *testing.T, write func(http.ResponseWriter)) (*httptest.Server, *capturedRequest) {
	t.Helper()
	captured := &capturedRequest{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read request body: %v", err)
		}
		captured.Method = r.Method
		captured.Path = r.URL.RequestURI()
		captured.Auth = r.Header.Get("Authorization")
		captured.Body = body
		captured.Browser = r.Header.Values(wire.HeaderApproverBrowser)
		write(w)
	}))
	return server, captured
}

// tokenFile writes token to a file of the test's own directory and answers its path: the
// projected ServiceAccount token file a client reads its bearer from.
func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

// Pending asks for both states on every call, the pending rows and the expired ones nobody has
// dismissed, whatever the browser asked Dispatch for: Dispatch's own list URL stays ?approver=me.
func TestPendingSendsBearerApproverAndBothStates(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"requests":[]}`)
	defer server.Close()

	body, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	request, err := url.ParseRequestURI(captured.Path)
	if err != nil || captured.Method != http.MethodGet || request.Path != "/v1/pending" {
		t.Fatalf("request = %s %s, %v; want GET /v1/pending", captured.Method, captured.Path, err)
	}
	query := request.Query()
	states := query["state"]
	slices.Sort(states)
	if len(query) != 2 || !slices.Equal(query["approver"], []string{"sjawhar"}) ||
		!slices.Equal(states, []string{"expired", "pending"}) {
		t.Fatalf("query = %v; want approver sjawhar and both pending and expired states", query)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
	if len(captured.Browser) != 0 {
		t.Fatalf("browser header on a list = %q, want none", captured.Browser)
	}
	if string(body) != `{"requests":[]}` {
		t.Fatalf("body = %s, want the broker's response relayed verbatim", body)
	}
}

// Approve and Deny send exactly the Decision Dispatch built — the approver and, for a machine
// login, the code — as the broker's strict decideBody reads it; a decision with no code carries
// no code field at all.
func TestDecisionsSendBearerPathAndTheApproverDispatchNames(t *testing.T) {
	code := "ABCD-1234"
	for _, tc := range []struct {
		name, wantPath string
		wantBody       map[string]string
		browser        bool
		decide         func(*Client) (json.RawMessage, error)
	}{
		{"approve", "/v1/credential-requests/req-1/approve", map[string]string{"approver": "person@example.com"}, true, func(c *Client) (json.RawMessage, error) {
			return c.Approve(context.Background(), "req-1", Decision{Approver: "person@example.com"}, true)
		}},
		{"deny with code", "/v1/credential-requests/req-1/deny", map[string]string{"approver": "person@example.com", "code": "ABCD-1234"}, false, func(c *Client) (json.RawMessage, error) {
			return c.Deny(context.Background(), "req-1", Decision{Approver: "person@example.com", Code: &code}, false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, captured := serveCapturing(t, http.StatusOK, `{"ok":true}`)
			defer server.Close()
			if _, err := tc.decide(New(server.URL, tokenFile(t, "account-token"))); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if captured.Method != http.MethodPost || captured.Path != tc.wantPath {
				t.Fatalf("request = %s %s, want POST %s", captured.Method, captured.Path, tc.wantPath)
			}
			if captured.Auth != "Bearer account-token" {
				t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
			}
			if tc.browser && (len(captured.Browser) != 1 || captured.Browser[0] != "true") ||
				!tc.browser && len(captured.Browser) != 0 {
				t.Fatalf("browser header = %q, want it present as true only when browser is %t", captured.Browser, tc.browser)
			}
			requireRequestJSON(t, captured.Body, tc.wantBody)
		})
	}
}

func requireRequestJSON(t *testing.T, data []byte, want map[string]string) {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal(data, &got); err != nil || !maps.Equal(got, want) {
		t.Fatalf("request fields = %v, %v; want %v", got, err, want)
	}
}

func TestMachineLookupSendsBearerAndPath(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"login":"sjawhar"}`)
	defer server.Close()

	requestBody := json.RawMessage(`{"public_key":"ssh-ed25519 AAAA..."}`)
	if _, err := New(server.URL, tokenFile(t, "account-token")).MachineLookup(context.Background(), requestBody, true); err != nil {
		t.Fatalf("MachineLookup: %v", err)
	}
	if captured.Method != http.MethodPost || captured.Path != "/v1/machine-logins/lookup" {
		t.Fatalf("request = %s %s, want POST /v1/machine-logins/lookup", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
	if len(captured.Browser) != 1 || captured.Browser[0] != "true" {
		t.Fatalf("browser header = %q, want [true]", captured.Browser)
	}
	if string(captured.Body) != string(requestBody) {
		t.Fatalf("relayed body = %s, want byte-identical %s", captured.Body, requestBody)
	}
}

func TestGrantsSendsBearerAndApproverQuery(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"grants":[]}`)
	defer server.Close()

	if _, err := New(server.URL, tokenFile(t, "account-token")).Grants(context.Background(), "sjawhar"); err != nil {
		t.Fatalf("Grants: %v", err)
	}
	if captured.Method != http.MethodGet || captured.Path != "/v1/grants?approver=sjawhar" {
		t.Fatalf("request = %s %s, want GET /v1/grants?approver=sjawhar", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
}

func TestRevokeByApproverSendsBearerPathAndTheApprover(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"ok":true}`)
	defer server.Close()

	if _, err := New(server.URL, tokenFile(t, "account-token")).RevokeByApprover(context.Background(), "grant-1", "sjawhar"); err != nil {
		t.Fatalf("RevokeByApprover: %v", err)
	}
	if captured.Method != http.MethodPost || captured.Path != "/v1/grants/grant-1/revoke-by-approver" {
		t.Fatalf("request = %s %s, want POST /v1/grants/grant-1/revoke-by-approver", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
	requireRequestJSON(t, captured.Body, map[string]string{"approver": "sjawhar"})
}

// Dismiss sends the approver Dispatch names and nothing else, as a revoke does, to the record's
// own dismiss route.
func TestDismissSendsBearerPathAndTheApprover(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"record_id":"rec-1"}`)
	defer server.Close()

	body, err := New(server.URL, tokenFile(t, "account-token")).Dismiss(context.Background(), "rec-1", "sjawhar")
	if err != nil {
		t.Fatalf("Dismiss: %v", err)
	}
	if captured.Method != http.MethodPost || captured.Path != "/v1/credential-requests/rec-1/dismiss" {
		t.Fatalf("request = %s %s, want POST /v1/credential-requests/rec-1/dismiss", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
	requireRequestJSON(t, captured.Body, map[string]string{"approver": "sjawhar"})
	if string(body) != `{"record_id":"rec-1"}` {
		t.Fatalf("answer = %s, want the broker's response relayed verbatim", body)
	}
}

// A broker refusal must come back typed, with its status, code and full body preserved, so
// Task 2's proxy handlers can forward the broker's exact verdict to the browser rather than
// flattening it into a generic error string.
func TestNonTwoXXResponseReturnsTypedErrorWithStatusCodeAndBody(t *testing.T) {
	responseBody := `{"code":"NOT_APPROVER","error":"only the record's approver may decide it"}`
	server, _ := serveCapturing(t, http.StatusForbidden, responseBody)
	defer server.Close()

	_, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
	var brokerErr *Error
	if !errors.As(err, &brokerErr) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if brokerErr.Status != http.StatusForbidden {
		t.Fatalf("Status = %d, want %d", brokerErr.Status, http.StatusForbidden)
	}
	if brokerErr.Code != "NOT_APPROVER" {
		t.Fatalf("Code = %q, want NOT_APPROVER", brokerErr.Code)
	}
	if string(brokerErr.Body) != responseBody {
		t.Fatalf("Body = %s, want the broker's response preserved verbatim: %s", brokerErr.Body, responseBody)
	}
}

// A response body that doesn't parse as {"code": "..."} still preserves the raw bytes; only
// Code is left empty. Best-effort decoding must never turn an opaque broker failure into a
// dropped body.
func TestNonTwoXXResponseWithUnparsableBodyPreservesBodyWithEmptyCode(t *testing.T) {
	server, _ := serveCapturing(t, http.StatusInternalServerError, "not json at all")
	defer server.Close()

	_, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
	var brokerErr *Error
	if !errors.As(err, &brokerErr) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if brokerErr.Status != http.StatusInternalServerError {
		t.Fatalf("Status = %d, want 500", brokerErr.Status)
	}
	if brokerErr.Code != "" {
		t.Fatalf("Code = %q, want empty for an unparsable body", brokerErr.Code)
	}
	if string(brokerErr.Body) != "not json at all" {
		t.Fatalf("Body = %s, want the raw bytes preserved", brokerErr.Body)
	}
}

func TestABrokerAnswerKeepsItsRetryAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, retryAfter, code string
		status                 int
	}{
		{"outage asking five seconds", "5", "ISSUER_UNAVAILABLE", http.StatusServiceUnavailable},
		{"outage asking more than a minute", "90", "ISSUER_UNAVAILABLE", http.StatusServiceUnavailable},
		{"rate limited with a delay", "3", "RATE_LIMITED", http.StatusTooManyRequests},
		{"rate limited without a delay", "", "RATE_LIMITED", http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantBody := `{"code":"RATE_LIMITED","error":"too many requests"}`
			write := func(w http.ResponseWriter) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, wantBody)
			}
			if tc.status == http.StatusServiceUnavailable {
				outage := unreadablekeysettest.Read(t).JSONRoute.Asking(tc.retryAfter)
				write, wantBody = outage.Write, string(outage.Body)
			}
			server, _ := serveCapturingAnswer(t, write)
			t.Cleanup(server.Close)
			client := New(server.URL, tokenFile(t, "account-token"))
			var err error
			if tc.status == http.StatusServiceUnavailable {
				_, err = client.Pending(t.Context(), "sjawhar")
			} else {
				_, err = client.Grants(t.Context(), "sjawhar")
			}
			var refusal *Error
			if !errors.As(err, &refusal) {
				t.Fatalf("broker refusal = %v (%T); want *Error", err, err)
			}
			if refusal.Status != tc.status || refusal.Code != tc.code || refusal.RetryAfter != tc.retryAfter || string(refusal.Body) != wantBody {
				t.Fatalf("broker refusal = %d %q, Retry-After %q, body %s; want %d %q, %q, %s",
					refusal.Status, refusal.Code, refusal.RetryAfter, refusal.Body, tc.status, tc.code, tc.retryAfter, wantBody)
			}
		})
	}
}

// A transport failure (here: nothing listening, at a port the test holds) must never surface as
// *Error — Task 2 treats anything that is not *cipher.Error as 503 AGENT_SECRETS_UNAVAILABLE,
// and a transport failure wrongly typed as *Error would forward a fabricated status/code to the
// browser.
func TestTransportFailureIsNotATypedError(t *testing.T) {
	_, err := New("http://"+testport.Refused(t), tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
	if err == nil {
		t.Fatal("Pending against a port nothing listens on: got nil error")
	}
	var brokerErr *Error
	if errors.As(err, &brokerErr) {
		t.Fatalf("err = %v, want a plain transport error, not *Error", err)
	}
}

// A projected token is rewritten in place by the kubelet, so the client sends what the file
// holds now: the copy it cached stands until the cache lapses, and the next call after that
// reads the file again.
func TestARewrittenTokenFileReachesTheBrokerOnceTheCacheLapses(t *testing.T) {
	t.Parallel()
	path := tokenFile(t, "first-token")
	synctest.Test(t, func(t *testing.T) {
		client := New("http://broker.example", path)
		var auth string
		client.HTTP.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
			auth = r.Header.Get("Authorization")
			return brokerResponse(http.StatusOK, `{"requests":[]}`), nil
		})
		check := func(want string) {
			t.Helper()
			if _, err := client.Pending(t.Context(), "sjawhar"); err != nil {
				t.Fatal(err)
			}
			if auth != want {
				t.Fatalf("Authorization = %q; want %q", auth, want)
			}
		}
		check("Bearer first-token")
		if err := os.WriteFile(path, []byte("second-token\n"), 0o600); err != nil {
			t.Fatalf("rewrite the token file: %v", err)
		}
		synctest.Sleep(30*time.Second - time.Millisecond)
		check("Bearer first-token")
		synctest.Sleep(time.Millisecond)
		check("Bearer second-token")
	})
}

// A token file Dispatch cannot read, or that holds nothing, fails the call naming the setting that
// holds the file and why, and sends the broker nothing: an empty bearer would be refused there as
// an unauthenticated caller, hiding Dispatch's own misconfiguration behind the broker's verdict.
// The path is never printed: each row's is a made-up token, as one pasted where the path goes is.
func TestAMissingOrEmptyTokenFileFailsNamingItsSettingAndSendsNothing(t *testing.T) {
	const pasted = "madeUpAccountTokenPath0123456789"
	for _, tc := range []struct {
		name, want string
		path       func(t *testing.T) string
	}{
		{"missing", "its file cannot be read: it does not exist", func(t *testing.T) string { return filepath.Join(t.TempDir(), pasted) }},
		{"empty", "the file is empty", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), pasted)
			if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, captured := serveCapturing(t, http.StatusOK, `{"requests":[]}`)
			defer server.Close()
			path := tc.path(t)

			_, err := New(server.URL, path).Pending(context.Background(), "sjawhar")
			if want := TokenFileSetting + " names: " + tc.want; err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), pasted[:10]) {
				t.Fatalf("Pending with a %s token file: err = %v, want a refusal naming %q and not the path", tc.name, err, want)
			}
			var brokerErr *Error
			if errors.As(err, &brokerErr) {
				t.Fatalf("err = %v, want a plain error, not a broker verdict", err)
			}
			if captured.Method != "" {
				t.Fatalf("the broker received %s %s, want no request at all", captured.Method, captured.Path)
			}
		})
	}
}

func TestSignInsSendsBearerAndPersonQuery(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"signins":[]}`)
	defer server.Close()

	if _, err := New(server.URL, tokenFile(t, "account-token")).SignIns(context.Background(), "sjawhar"); err != nil {
		t.Fatalf("SignIns: %v", err)
	}
	if captured.Method != http.MethodGet || captured.Path != "/v1/person-signins?person=sjawhar" {
		t.Fatalf("request = %s %s, want GET /v1/person-signins?person=sjawhar", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
}

func TestRevokeSignInSendsBearerPathAndThePerson(t *testing.T) {
	server, captured := serveCapturing(t, http.StatusOK, `{"state":"revoked","tokens_ended":2}`)
	defer server.Close()

	_, err := New(server.URL, tokenFile(t, "account-token")).RevokeSignIn(context.Background(), "signin-1", "sjawhar")
	if err != nil {
		t.Fatalf("RevokeSignIn: %v", err)
	}
	if captured.Method != http.MethodPost || captured.Path != "/v1/person-signins/signin-1/revoke" {
		t.Fatalf("request = %s %s, want POST /v1/person-signins/signin-1/revoke", captured.Method, captured.Path)
	}
	if captured.Auth != "Bearer account-token" {
		t.Fatalf("Authorization = %q, want Bearer account-token", captured.Auth)
	}
	requireRequestJSON(t, captured.Body, map[string]string{"person": "sjawhar"})
}

type testTransport func(*http.Request) (*http.Response, error)

func (send testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func brokerResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestCapabilitiesReadTheMetadataOnceAndKeepWhatItRead(t *testing.T) {
	const withSignIn = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine","dispatch"]}`
	const withDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine"]}`
	const withoutDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"]}`

	t.Run("reload and outage recovery", func(t *testing.T) {
		path := tokenFile(t, "account-token")
		synctest.Test(t, func(t *testing.T) {
			reads := 0
			status, body := http.StatusOK, withSignIn
			client := New("http://broker.example", path)
			client.HTTP.Transport = testTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/.well-known/oauth-authorization-server" {
					t.Errorf("request = %s %s; want GET /.well-known/oauth-authorization-server", r.Method, r.URL.Path)
				}
				reads++
				return brokerResponse(status, body), nil
			})
			check := func(want Capabilities, calls int) {
				t.Helper()
				if got := client.Capabilities(t.Context()); got != want || reads != calls {
					t.Fatalf("capabilities = %+v after %d upstream reads; want %+v after %d reads", got, reads, want, calls)
				}
			}
			both := Capabilities{DeviceGrant: true, DispatchSignIn: true}
			check(both, 1)
			body = withDevice
			synctest.Sleep(4*time.Second + 999*time.Millisecond)
			check(both, 1)
			synctest.Sleep(time.Millisecond)
			check(Capabilities{DeviceGrant: true}, 2)
			status = http.StatusInternalServerError
			synctest.Sleep(5 * time.Second)
			check(Capabilities{DeviceGrant: true}, 3)
			status, body = http.StatusOK, withoutDevice
			check(Capabilities{}, 4)
			check(Capabilities{}, 4)
		})
	})

	t.Run("a broker never read at all keeps the page and offers no sign-in", func(t *testing.T) {
		if got := New("http://"+testport.Refused(t), tokenFile(t, "account-token")).Capabilities(context.Background()); got != (Capabilities{DeviceGrant: true}) {
			t.Fatalf("an unreadable broker answered %+v; a page that vanishes on one failed read is worse than one that lingers, and guidance toward a sign-in the broker may refuse is worse than none", got)
		}
	})

	t.Run("a document that is not the broker's is a failed read", func(t *testing.T) {
		client := New("http://broker.example", tokenFile(t, "account-token"))
		reads := 0
		client.HTTP.Transport = testTransport(func(*http.Request) (*http.Response, error) {
			reads++
			if reads == 1 {
				return brokerResponse(http.StatusOK, "not json"), nil
			}
			return brokerResponse(http.StatusOK, withSignIn), nil
		})
		if got := client.Capabilities(t.Context()); got != (Capabilities{DeviceGrant: true}) {
			t.Fatalf("unreadable metadata = %+v; want the never-read fallback", got)
		}
		if got := client.Capabilities(t.Context()); got != (Capabilities{DeviceGrant: true, DispatchSignIn: true}) || reads != 2 {
			t.Fatalf("valid metadata after unreadable metadata = %+v after %d reads; want both capabilities after two reads", got, reads)
		}
	})
}
