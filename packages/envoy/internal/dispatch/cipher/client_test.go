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

	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/roundtrip"
)

type capturedRequest struct {
	Method  string
	Path    string
	Auth    string
	Body    []byte
	Browser []string
}

func serveCapturing(t *testing.T, status int, response string) (*httptest.Server, *capturedRequest) {
	t.Helper()
	return serveCapturingAnswer(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	})
}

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
		captured.Browser = r.Header.Values(cipherwire.HeaderApproverBrowser)
		write(w)
	}))
	return server, captured
}

func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	return path
}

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
	query, err := url.ParseQuery(request.RawQuery)
	states := query["state"]
	slices.Sort(states)
	if err != nil || len(query) != 2 || !slices.Equal(query["approver"], []string{"sjawhar"}) ||
		!slices.Equal(states, []string{"expired", "pending"}) {
		t.Fatalf("query = %v, %v; want approver sjawhar and both pending and expired states", query, err)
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
	for _, row := range []struct {
		name, retryAfter string
	}{
		{"a 503 asking 5 s", "5"},
		{"a 503 asking 90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			outage := ciphertest.ReadUnreadableKeySet(t).JSONRoute.Asking(row.retryAfter)
			server, _ := serveCapturingAnswer(t, outage.Write)
			defer server.Close()

			_, err := New(server.URL, tokenFile(t, "account-token")).Pending(context.Background(), "sjawhar")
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

func TestARefusalKeepsTheBrokersRetryAfter(t *testing.T) {
	const body = `{"code":"RATE_LIMITED","error":"too many requests"}`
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
				_, _ = io.WriteString(w, body)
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
			if string(brokerErr.Body) != body {
				t.Fatalf("refusal body = %s; want %s", brokerErr.Body, body)
			}
		})
	}
}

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

func brokerResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestARewrittenTokenFileReachesTheBrokerOnceTheCacheLapses(t *testing.T) {
	t.Parallel()
	path := tokenFile(t, "first-token")
	synctest.Test(t, func(t *testing.T) {
		client := New("http://broker.example", path)
		var auth string
		client.HTTP.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			auth = r.Header.Get("Authorization")
			return brokerResponse(http.StatusOK, `{"requests":[]}`), nil
		})
		check := func(want string) {
			t.Helper()
			auth = ""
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

func TestOnlyTheLossesOutlastTheCallTimeout(t *testing.T) {
	t.Parallel()
	path := tokenFile(t, "account-token")
	synctest.Test(t, func(t *testing.T) {
		client := New("http://broker.example", path)
		var takes time.Duration
		client.HTTP.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
			select {
			case <-time.After(takes):
				return brokerResponse(http.StatusNoContent, ""), nil
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		})
		tell := func() error { return client.TellLosses(t.Context(), cipherwire.AccessLosses{}) }
		pending := func() error {
			_, err := client.Pending(t.Context(), "sjawhar")
			return err
		}
		for _, tc := range []struct {
			what        string
			call        func() error
			takes, ends time.Duration
			answered    bool
		}{
			{"the losses, answered in time", tell, LossesTimeout - time.Second, LossesTimeout - time.Second, true},
			{"the losses, answered too late", tell, LossesTimeout + time.Second, LossesTimeout, false},
			{"another call", pending, CallTimeout + time.Second, CallTimeout, false},
		} {
			takes = tc.takes
			began := time.Now()
			err := tc.call()
			if ended := time.Since(began); ended != tc.ends || (err == nil) != tc.answered {
				t.Errorf("%s: ended after %s with the error %v, want an end after %s, answered %t", tc.what, ended, err, tc.ends, tc.answered)
			}
		}
	})
}

func TestOnlyA204OfTheBrokerItselfIsAYesToTheLosses(t *testing.T) {
	t.Parallel()
	elsewhere, reached := serveCapturing(t, http.StatusNoContent, "")
	defer elsewhere.Close()
	for _, status := range []int{
		http.StatusNoContent, http.StatusOK, http.StatusAccepted, http.StatusPartialContent, http.StatusMovedPermanently,
		http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		*reached = capturedRequest{}
		server, _ := serveCapturingAnswer(t, func(w http.ResponseWriter) {
			w.Header().Set("Location", elsewhere.URL)
			w.WriteHeader(status)
		})
		err := New(server.URL, tokenFile(t, "account-token")).TellLosses(t.Context(), cipherwire.AccessLosses{})
		server.Close()
		if yes := status == http.StatusNoContent; (err == nil) != yes {
			t.Errorf("an empty %d: TellLosses answers %v, want a yes: %t", status, err, yes)
		}
		if reached.Method != "" {
			t.Errorf("a %d took %s with %q to another address, want no request there", status, reached.Method, reached.Auth)
		}
	}
}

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
	requireRequestJSON(t, captured.Body, map[string]string{"person": "sjawhar"})
}

func TestPersonAccessDecodesTheFourCountsAndReadsA404AsAnError(t *testing.T) {
	answerOf := func(answer cipherwire.PersonAccessResponse) string {
		t.Helper()
		body, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	for _, answer := range []cipherwire.PersonAccessResponse{
		{Person: "ada@example.com", MachineLogins: 1},
		{Person: "ada@example.com", SignIns: 2},
		{Person: "ada@example.com", ExchangeEntries: 3},
		{Person: "ada@example.com", PodOperatorMappings: 4},
	} {
		body := answerOf(answer)
		server, captured := serveCapturing(t, http.StatusOK, body)
		got, err := New(server.URL, tokenFile(t, "account-token")).PersonAccess(context.Background(), "ada@example.com")
		server.Close()
		if err != nil {
			t.Fatalf("PersonAccess on the broker's answer %s: %v", body, err)
		}
		want := PersonAccess{MachineLogins: answer.MachineLogins, SignIns: answer.SignIns, ExchangeEntries: answer.ExchangeEntries, PodOperatorMappings: answer.PodOperatorMappings}
		if got != want || !got.Any() {
			t.Errorf("PersonAccess on the broker's answer %s = %+v (Any %t), want %+v (Any true)", body, got, got.Any(), want)
		}
		if captured.Method != http.MethodGet || captured.Path != "/v1/person-access?person=ada%40example.com" || captured.Auth != "Bearer account-token" {
			t.Fatalf("request = %s %s with %q, want GET /v1/person-access?person=ada%%40example.com with Bearer account-token", captured.Method, captured.Path, captured.Auth)
		}
	}
	if (PersonAccess{}).Any() {
		t.Error("PersonAccess{}.Any() = true, want false: a person with no count holds nothing at the broker")
	}

	server, _ := serveCapturing(t, http.StatusOK, answerOf(cipherwire.PersonAccessResponse{Person: "ada@example.com", SignIns: 1}))
	got, err := New(server.URL, tokenFile(t, "account-token")).PersonAccess(context.Background(), " Ada@Example.com")
	server.Close()
	if err != nil || got != (PersonAccess{SignIns: 1}) {
		t.Errorf("PersonAccess(%q) on the broker's answer for ada@example.com = %+v, %v; want one sign-in", " Ada@Example.com", got, err)
	}

	for _, c := range []struct {
		what         string
		status       int
		body         string
		brokerStatus int
	}{
		{"a broker answering 404", http.StatusNotFound, "404 page not found", http.StatusNotFound},
		{"a broker answering 203 for the person", http.StatusNonAuthoritativeInfo, answerOf(cipherwire.PersonAccessResponse{Person: "ada@example.com"}), http.StatusNonAuthoritativeInfo},
		{"a broker answering for another person", http.StatusOK, answerOf(cipherwire.PersonAccessResponse{Person: "grace@example.com", MachineLogins: 1}), 0},
		{"a broker answering 200 naming the person and no count", http.StatusOK, `{"person":"ada@example.com"}`, 0},
	} {
		server, _ := serveCapturing(t, c.status, c.body)
		got, err := New(server.URL, tokenFile(t, "account-token")).PersonAccess(context.Background(), "ada@example.com")
		server.Close()
		var brokerErr *Error
		switch {
		case err == nil:
			t.Errorf("PersonAccess on %s = %+v and no error, want an error", c.what, got)
		case c.brokerStatus != 0 && (!errors.As(err, &brokerErr) || brokerErr.Status != c.brokerStatus):
			t.Errorf("PersonAccess on %s answered the error %v, want an *Error of status %d", c.what, err, c.brokerStatus)
		}
		if got != (PersonAccess{}) {
			t.Errorf("PersonAccess on %s = %+v alongside its error, want no counts", c.what, got)
		}
	}
}

func TestCapabilitiesReadTheMetadataOnceAndKeepWhatItRead(t *testing.T) {
	const withSignIn = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine","dispatch"]}`
	const withDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine"]}`
	const withoutDevice = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"]}`

	t.Run("reload and outage recovery, with no account token to read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "no-account-token")
		synctest.Test(t, func(t *testing.T) {
			reads := 0
			status, body := http.StatusOK, withSignIn
			client := New("http://broker.example", path)
			client.HTTP.Transport = roundtrip.Func(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/.well-known/oauth-authorization-server" {
					t.Errorf("request = %s %s; want GET /.well-known/oauth-authorization-server", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "" {
					t.Errorf("the public metadata page was asked for with Authorization %q, want none", got)
				}
				reads++
				return brokerResponse(status, body), nil
			})
			check := func(want Capabilities, calls int) {
				t.Helper()
				if got := client.Capabilities(t.Context()); got != want || reads != calls {
					t.Fatalf("capabilities = %+v after %d reads; want %+v after %d reads", got, reads, want, calls)
				}
			}
			both := Capabilities{DeviceGrant: true, DispatchSignIn: true}
			check(both, 1)
			status = http.StatusInternalServerError
			synctest.Sleep(5*time.Second - time.Millisecond)
			check(both, 1)
			synctest.Sleep(time.Millisecond)
			check(both, 2)
			status, body = http.StatusOK, withDevice
			check(Capabilities{DeviceGrant: true}, 3)
			body = withoutDevice
			synctest.Sleep(5 * time.Second)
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
		client.HTTP.Transport = roundtrip.Func(func(*http.Request) (*http.Response, error) {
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
