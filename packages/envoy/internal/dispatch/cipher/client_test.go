package cipher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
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

	body, traversal, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	if want := (PendingTraversal{Pages: 1}); traversal != want {
		t.Errorf("traversal = %+v, want %+v", traversal, want)
	}
	if want := "/v1/pending?approver=sjawhar&limit=100&state=pending&state=expired"; captured.Method != http.MethodGet || captured.Path != want {
		t.Fatalf("request = %s %s, want GET %s", captured.Method, captured.Path, want)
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

// Pending follows every explicit page, lets an old broker's complete answer replace what it read
// before, and fails the whole read on a page that fails, the caller's cancel among them. The
// traversal it returns beside the body counts what the broker answered: the pages it read and
// decoded, every row it decoded from them, the prefix an old broker's complete answer replaces
// included, and whether the last of those pages named a continuation it did not follow.
func TestPendingTraversesEveryPageAndFailsTheWholeReadOnPageFailure(t *testing.T) {
	t.Parallel()
	entries := make([]map[string]any, 251)
	ids := make([]string, len(entries))
	for i := range entries {
		ids[i] = fmt.Sprintf("record-%03d", i)
		entries[i] = map[string]any{"record_id": ids[i], "approve_url": "https://broker.example/approve/" + ids[i], "future_field": i}
	}
	traversals := map[string]PendingTraversal{
		"new_new_new":           {Rows: 251, Pages: 3},
		"old_complete":          {Rows: 251, Pages: 1},
		"new_then_old_complete": {Rows: 351, Pages: 2},
		"full_terminal_100":     {Rows: 100, Pages: 1},
		"empty":                 {Rows: 0, Pages: 1},
		"first_failure":         {},
		"later_failure":         {Rows: 100, Pages: 1, ContinuationLeft: true},
		"caller_cancellation":   {Rows: 100, Pages: 1, ContinuationLeft: true},
	}
	for _, name := range []string{"new_new_new", "old_complete", "new_then_old_complete", "full_terminal_100", "empty", "first_failure", "later_failure", "caller_cancellation"} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := calls
				calls++
				q := r.URL.Query()
				wantAfter := ""
				if page > 0 {
					wantAfter = fmt.Sprintf("cursor-%d", page)
				}
				if q.Get("approver") != "person@example.com" || q.Get("limit") != "100" ||
					!slices.Equal(q["state"], []string{"pending", "expired"}) || q.Get("after") != wantAfter ||
					r.Header.Get("Authorization") != "Bearer account-token" {
					t.Errorf("page %d scope/auth = %s %q", page, r.URL, r.Header)
				}
				if name == "first_failure" || name == "later_failure" && page == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte(`{"code":"INTERNAL","error":"page failed"}`))
					return
				}
				if name == "caller_cancellation" && page == 1 {
					cancel()
					<-r.Context().Done()
					return
				}
				if name == "old_complete" || name == "new_then_old_complete" && page == 1 {
					_ = json.NewEncoder(w).Encode(map[string]any{"pending": entries})
					return
				}
				if name == "full_terminal_100" {
					_ = json.NewEncoder(w).Encode(map[string]any{"pending": entries[:100], "next_after": ""})
					return
				}
				if name == "empty" {
					_ = json.NewEncoder(w).Encode(map[string]any{"pending": []any{}, "next_after": ""})
					return
				}
				start, end := page*100, min((page+1)*100, len(entries))
				if start >= len(entries) {
					t.Errorf("unexpected page after terminal: %d", page)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				next := ""
				if end < len(entries) {
					next = fmt.Sprintf("cursor-%d", page+1)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"pending": entries[start:end], "next_after": next})
			}))
			defer server.Close()
			body, traversal, err := New(server.URL, tokenFile(t, "account-token")).Pending(ctx, "person@example.com")
			if traversal != traversals[name] {
				t.Errorf("traversal = %+v, want %+v", traversal, traversals[name])
			}
			switch name {
			case "first_failure", "later_failure", "caller_cancellation":
				wantCalls := 2
				if name == "first_failure" {
					wantCalls = 1
				}
				if err == nil || body != nil || calls != wantCalls {
					t.Fatalf("Pending = %s, %v, calls=%d; want whole-read failure on call %d", body, err, calls, wantCalls)
				}
				if name == "caller_cancellation" && !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var answer struct {
				Pending []map[string]any `json:"pending"`
			}
			if err := json.Unmarshal(body, &answer); err != nil {
				t.Fatal(err)
			}
			want := ids
			wantCalls := 3
			switch name {
			case "old_complete":
				wantCalls = 1
			case "new_then_old_complete":
				wantCalls = 2
			case "full_terminal_100":
				want, wantCalls = ids[:100], 1
			case "empty":
				want, wantCalls = ids[:0], 1
				if answer.Pending == nil {
					t.Errorf("empty list body = %s, want an empty pending array", body)
				}
			}
			got := make([]string, len(answer.Pending))
			for i, entry := range answer.Pending {
				got[i], _ = entry["record_id"].(string)
				if entry["approve_url"] != "https://broker.example/approve/"+got[i] || entry["future_field"] != float64(i) {
					t.Errorf("entry %d lost fields: %v", i, entry)
				}
			}
			if !slices.Equal(got, want) || calls != wantCalls {
				t.Fatalf("ids=%v calls=%d; want %d exact ids, %d calls", got, calls, len(want), wantCalls)
			}
		})
	}
}

// Approve and Deny send exactly the Decision Dispatch built — the approver and, for a machine
// login, the code — as the broker's strict decideBody reads it; a decision with no code carries
// no code field at all.
func TestDecisionsSendBearerPathAndTheApproverDispatchNames(t *testing.T) {
	code := "ABCD-1234"
	for _, tc := range []struct {
		name, wantPath, wantBody string
		browser                  bool
		decide                   func(*Client) (json.RawMessage, error)
	}{
		{"approve", "/v1/credential-requests/req-1/approve", `{"approver":"person@example.com"}`, true, func(c *Client) (json.RawMessage, error) {
			return c.Approve(context.Background(), "req-1", Decision{Approver: "person@example.com"}, true)
		}},
		{"deny with code", "/v1/credential-requests/req-1/deny", `{"approver":"person@example.com","code":"ABCD-1234"}`, false, func(c *Client) (json.RawMessage, error) {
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
			if string(captured.Body) != tc.wantBody {
				t.Fatalf("body = %s, want %s", captured.Body, tc.wantBody)
			}
		})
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
	if string(captured.Body) != `{"approver":"sjawhar"}` {
		t.Fatalf("body = %s, want {\"approver\":\"sjawhar\"}", captured.Body)
	}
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
	if string(captured.Body) != `{"approver":"sjawhar"}` {
		t.Fatalf("body = %s, want {\"approver\":\"sjawhar\"}", captured.Body)
	}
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

	_, _, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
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

	_, _, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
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

// TestABrokerAnswerKeepsItsRetryAfter: the broker answers 503 ISSUER_UNAVAILABLE, asking for a
// wait, when it could not check Dispatch's own account token because the key set of that token's
// issuer could not be read. The *Error keeps that Retry-After as the broker wrote it beside the
// status, the code and the body, for the routes to forward with them, a wait past a minute
// whole, since a route relays it to the page it serves. The stand-in replays the broker's own answer, captured from its server
// (unreadablekeysettest).
func TestABrokerAnswerKeepsItsRetryAfter(t *testing.T) {
	for _, row := range []struct {
		name, retryAfter string
	}{
		{"a 503 asking 5 s", "5"},
		{"a 503 asking 90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			outage := unreadablekeysettest.Read(t).JSONRoute.Asking(row.retryAfter)
			server, _ := serveCapturingAnswer(t, outage.Write)
			defer server.Close()

			_, _, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
			var brokerErr *Error
			if !errors.As(err, &brokerErr) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if brokerErr.Status != http.StatusServiceUnavailable || brokerErr.Code != "ISSUER_UNAVAILABLE" || brokerErr.RetryAfter != row.retryAfter ||
				string(brokerErr.Body) != string(outage.Body) {
				t.Fatalf("Error = %d %q Retry-After %q %s, want 503 ISSUER_UNAVAILABLE Retry-After %q and the broker's body %s",
					brokerErr.Status, brokerErr.Code, brokerErr.RetryAfter, brokerErr.Body, row.retryAfter, outage.Body)
			}
		})
	}
}

// A refusal keeps the Retry-After the broker sent with it, as its 429 RATE_LIMITED does, so a
// route can tell its own caller when to ask again; a refusal sent with none keeps none.
func TestARefusalKeepsTheBrokersRetryAfter(t *testing.T) {
	for _, test := range []struct {
		name, retryAfter string
	}{
		{"a refusal sent with Retry-After", "3"},
		{"a refusal sent with none", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if test.retryAfter != "" {
					w.Header().Set("Retry-After", test.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"code":"RATE_LIMITED","error":"too many requests"}`))
			}))
			defer server.Close()

			_, err := New(server.URL, tokenFile(t, "account-token")).Grants(context.Background(), "sjawhar")
			var brokerErr *Error
			if !errors.As(err, &brokerErr) {
				t.Fatalf("err = %v (%T), want *Error", err, err)
			}
			if brokerErr.Status != http.StatusTooManyRequests || brokerErr.Code != "RATE_LIMITED" || brokerErr.RetryAfter != test.retryAfter {
				t.Fatalf("Error = %d %q, Retry-After %q, want 429 RATE_LIMITED, Retry-After %q",
					brokerErr.Status, brokerErr.Code, brokerErr.RetryAfter, test.retryAfter)
			}
		})
	}
}

// A transport failure (here: nothing listening, at a port the test holds) must never surface as
// *Error — Task 2 treats anything that is not *cipher.Error as 503 AGENT_SECRETS_UNAVAILABLE,
// and a transport failure wrongly typed as *Error would forward a fabricated status/code to the
// browser.
func TestTransportFailureIsNotATypedError(t *testing.T) {
	_, _, err := New("http://"+testport.Refused(t), tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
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
	server, captured := serveCapturing(t, http.StatusOK, `{"requests":[]}`)
	defer server.Close()
	path := tokenFile(t, "first-token")
	client := New(server.URL, path)

	if _, _, err := client.Pending(context.Background(), "sjawhar"); err != nil {
		t.Fatalf("the first call: %v", err)
	}
	if captured.Auth != "Bearer first-token" {
		t.Fatalf("Authorization = %q, want Bearer first-token", captured.Auth)
	}
	if err := os.WriteFile(path, []byte("second-token\n"), 0o600); err != nil {
		t.Fatalf("rewrite the token file: %v", err)
	}
	if _, _, err := client.Pending(context.Background(), "sjawhar"); err != nil {
		t.Fatalf("the call inside the cache window: %v", err)
	}
	if captured.Auth != "Bearer first-token" {
		t.Fatalf("Authorization = %q within %v of the read, want the cached Bearer first-token", captured.Auth, ciphertoken.AccountTokenCacheTTL)
	}

	client.Account.TTL = 0
	if _, _, err := client.Pending(context.Background(), "sjawhar"); err != nil {
		t.Fatalf("the call after the cache lapsed: %v", err)
	}
	if captured.Auth != "Bearer second-token" {
		t.Fatalf("Authorization = %q, want the rewritten Bearer second-token, trimmed", captured.Auth)
	}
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

			_, _, err := New(server.URL, path).Pending(context.Background(), "sjawhar")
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
	if string(captured.Body) != `{"person":"sjawhar"}` {
		t.Fatalf("body = %s, want {\"person\":\"sjawhar\"}", captured.Body)
	}
}

// Capabilities is read on every page load, so what it costs the broker and what it answers when
// the broker says nothing are as much its contract as the facts it carries.
func TestCapabilitiesReadTheMetadataOnceAndKeepWhatItRead(t *testing.T) {
	const withSignIn = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine","dispatch"]}`
	const withDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine"]}`
	const withoutDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"]}`

	t.Run("the document decides, and one read answers every ask until it lapses", func(t *testing.T) {
		reads := 0
		body := withSignIn
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/.well-known/oauth-authorization-server" {
				t.Errorf("the client read %s, want the RFC 8414 document", r.URL.Path)
			}
			reads++
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		defer server.Close()
		client := New(server.URL, tokenFile(t, "account-token"))

		if got := client.Capabilities(context.Background()); got != (Capabilities{DeviceGrant: true, DispatchSignIn: true}) {
			t.Fatalf("the first ask answered %+v, want both: the document names the device code and the scope dispatch", got)
		}
		if got := client.Capabilities(context.Background()); !got.DeviceGrant || reads != 1 {
			t.Fatalf("the broker was read %d times for two asks, want 1", reads)
		}

		// The window run out, as it does seconds later in a live process, and the broker
		// redeployed with BROKER_DISPATCH_SIGNIN unset.
		body = withDevice
		client.metadata.until = time.Now().Add(-time.Second)
		if got := client.Capabilities(context.Background()); got != (Capabilities{DeviceGrant: true}) {
			t.Fatalf("a lapsed answer = %+v, want the document read again: a device grant and no Dispatch sign-in", got)
		}
		body = withoutDevice
		client.metadata.until = time.Now().Add(-time.Second)
		if got := client.Capabilities(context.Background()); got != (Capabilities{}) {
			t.Fatalf("a lapsed answer = %+v, want the document read again: neither", got)
		}
		if reads != 3 {
			t.Fatalf("the broker was read %d times, want 3", reads)
		}
	})

	t.Run("a broker that cannot be read keeps the answer it last gave", func(t *testing.T) {
		fail := false
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if fail {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(withSignIn))
		}))
		defer server.Close()
		client := New(server.URL, tokenFile(t, "account-token"))

		if got := client.Capabilities(context.Background()); !got.DispatchSignIn {
			t.Fatalf("the first ask answered %+v, want a Dispatch sign-in: the document names dispatch", got)
		}
		fail = true
		client.metadata.until = time.Now().Add(-time.Second)
		if got := client.Capabilities(context.Background()); got != (Capabilities{DeviceGrant: true, DispatchSignIn: true}) {
			t.Fatalf("a failed read answered %+v, want the answer the broker gave kept", got)
		}
	})

	t.Run("a broker never read at all keeps the page and offers no sign-in", func(t *testing.T) {
		if got := New("http://"+testport.Refused(t), tokenFile(t, "account-token")).Capabilities(context.Background()); got != (Capabilities{DeviceGrant: true}) {
			t.Fatalf("an unreadable broker answered %+v; a page that vanishes on one failed read is worse than one that lingers, and guidance toward a sign-in the broker may refuse is worse than none", got)
		}
	})

	t.Run("a document that is not the broker's is a failed read", func(t *testing.T) {
		server, _ := serveCapturing(t, http.StatusOK, `not json`)
		defer server.Close()
		client := New(server.URL, tokenFile(t, "account-token"))

		if got := client.Capabilities(context.Background()); got != unreadCapabilities {
			t.Fatalf("an unreadable document answered %+v, want the never-read answer", got)
		}
		if client.metadata.read {
			t.Fatalf("an unreadable document was remembered as an answer")
		}
	})
}
