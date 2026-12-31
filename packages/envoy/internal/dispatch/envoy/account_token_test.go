package envoy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/logtest"
)

func accountToken(t *testing.T, subject string, exp time.Time) string {
	t.Helper()
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode a token part: %v", err)
		}
		return base64.RawURLEncoding.EncodeToString(data)
	}
	return encode(map[string]any{"alg": "RS256", "typ": "JWT"}) + "." +
		encode(map[string]any{"sub": subject, "exp": exp.Unix()}) + ".c2lnbmF0dXJl"
}

func writeAccountToken(t *testing.T, path, token string) {
	t.Helper()
	if err := replaceAccountToken(path, token); err != nil {
		t.Fatal(err)
	}
}

func replaceAccountToken(path, token string) error {
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("write the account token: %w", err)
	}
	if err := os.Rename(next, path); err != nil {
		return fmt.Errorf("replace the account token: %w", err)
	}
	return nil
}

const testAccountToken = "dispatch-test-account-token"

func sendIdentity(t *testing.T) Option {
	t.Helper()
	path := filepath.Join(t.TempDir(), "listener-account-token")
	writeAccountToken(t, path, testAccountToken)
	return WithAccountTokenFile(path)
}

func TestARewrittenAccountTokenFileIsPresentedOnceTheHeldTokenIsRefused(t *testing.T) {
	t.Parallel()
	first := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	rotated := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(2*time.Hour))
	stand := &identityStand{takes: map[string]bool{"Bearer " + first: true}}
	listener := httptest.NewServer(http.HandlerFunc(stand.serve))
	defer listener.Close()
	path := filepath.Join(t.TempDir(), "listener-account-token")
	send := func(client *Client) error {
		_, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", ControllerDelivery: testDeliberateDelivery})
		return err
	}

	writeAccountToken(t, path, first)
	client := New(listener.URL, WithAccountTokenFile(path))
	if err := send(client); err != nil {
		t.Fatalf("send on the first token: %v", err)
	}
	writeAccountToken(t, path, rotated)
	stand.mu.Lock()
	stand.takes = map[string]bool{"Bearer " + rotated: true}
	stand.mu.Unlock()
	if err := send(client); err != nil {
		t.Fatalf("send after the rotation: %v", err)
	}
	var presented []string
	for _, call := range stand.taken() {
		presented = append(presented, call.authorization)
	}
	if want := []string{"Bearer " + first, "Bearer " + first, "Bearer " + rotated}; strings.Join(presented, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the listener was presented %q, want the first token, the held first token it then refuses, and the rotated one", presented)
	}

	refusedNaming := func(what string, err error, want string) {
		t.Helper()
		if !errors.Is(err, ErrAccountToken) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrReceiptTimeout) ||
			!strings.Contains(err.Error(), want) || strings.Contains(err.Error(), path) {
			t.Fatalf("%s = %v, want ErrAccountToken saying %q, made before any request, and no word of the path %s", what, err, want, path)
		}
	}
	expired := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(-time.Minute))
	writeAccountToken(t, path, expired)
	refusedNaming("a send on an expired token", send(New(listener.URL, WithAccountTokenFile(path))), "ENVOY_ACCOUNT_TOKEN_FILE names: it expires at ")
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the token file: %v", err)
	}
	refusedNaming("a send with no token file", send(New(listener.URL, WithAccountTokenFile(path))), "ENVOY_ACCOUNT_TOKEN_FILE names: its file cannot be read: it does not exist")
	writeAccountToken(t, path, "  ")
	_, err := New(listener.URL, WithAccountTokenFile(path)).Session(context.Background(), "s1")
	refusedNaming("a read with an empty token file", err, "ENVOY_ACCOUNT_TOKEN_FILE names: the file is empty")
	if got := stand.taken(); len(got) != 0 {
		t.Fatalf("the listener was called %+v with no token to present, want no call", got)
	}
}

func TestATokenFileNearItsExpiryIsRefusedByTheListenerAndTheBrokerClient(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "account-token")
	expiry := time.Now().Add(5 * time.Second)
	writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", expiry))
	for _, row := range []struct {
		name string
		call func(url string) error
	}{
		{"the listener client", func(url string) error {
			_, err := New(url, WithAccountTokenFile(path)).Session(context.Background(), "s1")
			return err
		}},
		{"the broker client", func(url string) error {
			_, err := cipher.New(url, path).Pending(context.Background(), "ada")
			return err
		}},
	} {
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		err := row.call(server.URL)
		server.Close()
		if want := expiry.UTC().Format(time.RFC3339); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s with a token that expires in 5 s = %v, want an error naming the expiry %s", row.name, err, want)
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("%s made %d requests on a token that expires in 5 s, want none", row.name, n)
		}
	}
}

func TestASendForARoleIsMadeOnlyOnDispatchsOwnIdentity(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode send: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
	}))
	defer listener.Close()
	path := filepath.Join(t.TempDir(), "listener-account-token")
	writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
	var logs logtest.Buffer
	logger := withLogger(slog.New(slog.NewJSONHandler(&logs, nil)))

	clients := []*Client{New(listener.URL, WithAccountTokenFile(path), logger), New(listener.URL, WithToken("shared"), logger), New(listener.URL, logger)}
	for i, client := range clients {
		_, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "reviewer", ControllerDelivery: testDeliberateDelivery})
		if identity := i == 0; identity && err != nil {
			t.Fatalf("the identity client's send for a role: %v", err)
		} else if !identity && (!errors.Is(err, ErrNoListenerIdentity) || errors.Is(err, ErrUnavailable) ||
			!strings.Contains(err.Error(), "ENVOY_ACCOUNT_TOKEN_FILE") || !strings.Contains(err.Error(), "Dispatch's identity at the Envoy listener")) {
			t.Fatalf("client %d's send for a role with no identity = %v, want ErrNoListenerIdentity naming ENVOY_ACCOUNT_TOKEN_FILE and the README section, and not ErrUnavailable", i, err)
		}
	}
	if _, err := clients[0].Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", ControllerDelivery: testDeliberateDelivery}); err != nil {
		t.Fatalf("control: the identity client's send with no role: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("the listener was sent %d sends, want 2: the identity client's send for a role and its send with no role: %v", len(bodies), bodies)
	}
	for i, body := range bodies {
		role, marked := body["role"]
		if wantMarked := i == 0; marked != wantMarked || (marked && role != "reviewer") {
			t.Fatalf("send %d carried role %v (present %t), want role reviewer on the identity client's role send alone: %v", i, role, marked, bodies)
		}
	}
	if n := logLines(&logs, "ERROR", refusedSendLine, map[string]any{"role": "reviewer"}); n != 2 {
		t.Fatalf("the clients with no identity wrote %d Error lines %q for their two refused sends for a role, want two:\n%s", n, refusedSendLine, logs.String())
	}
}

const refusedSendLine = "dispatch: a send is refused: this Dispatch presents no identity to the Envoy listener"

const sharedTokenLine = "dispatch: the Envoy listener did not take Dispatch's identity token on two tries, so the call is made again on the shared token"

const identityRefusedLine = "dispatch: the Envoy listener did not take Dispatch's identity token on two tries, so the call is not made on any other credential"

func logLines(logs *logtest.Buffer, level, msg string, fields map[string]any) int {
	count := 0
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["level"] != level || record["msg"] != msg {
			continue
		}
		matched := true
		for key, want := range fields {
			matched = matched && record[key] == want
		}
		if matched {
			count++
		}
	}
	return count
}

func TestASendTheListenerKeptForTheRoleNamesTheKeptCopy(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"event_id":"kept-envelope","recipient":"s1","kept":true,"kept_until":1800000000000}`))
	}))
	defer listener.Close()
	result, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", ControllerDelivery: testDeliberateDelivery})
	if err != nil {
		t.Fatalf("a kept send: %v", err)
	}
	if result.EnvelopeID != "kept-envelope" || result.Recipient != "s1" || result.State != "" {
		t.Fatalf("a kept send = %+v, want the kept copy's envelope for s1 and no state", result)
	}
}

type identityStand struct {
	mu     sync.Mutex
	takes  map[string]bool
	calls  []identityCall
	before func(n int)
}

type identityCall struct {
	route         string
	authorization string
	role          any
}

func (s *identityStand) serve(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	s.mu.Lock()
	s.calls = append(s.calls, identityCall{route: r.Method + " " + r.URL.Path, authorization: r.Header.Get("Authorization"), role: body["role"]})
	n, before, taken := len(s.calls), s.before, s.takes[r.Header.Get("Authorization")]
	s.mu.Unlock()
	if before != nil {
		before(n)
	}
	if !taken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte(`{"session_id":"s1","title":"worker","state":"live","last_seen":1}`))
		return
	}
	_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1","state":"connected"}`))
}

func (s *identityStand) taken() []identityCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls := s.calls
	s.calls = nil
	return calls
}

func TestACallTheListenerRefusesOnTheAccountTokenIsMadeAgainOnAFreshToken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener-account-token")
	account := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	rotated := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(2*time.Hour))
	stand := &identityStand{takes: map[string]bool{"Bearer shared": true}}
	listener := httptest.NewServer(http.HandlerFunc(stand.serve))
	defer listener.Close()
	marked := SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "reviewer", ControllerDelivery: testDeliberateDelivery}
	client := func(logs *logtest.Buffer, options ...Option) *Client {
		return New(listener.URL, append(options, WithAccountTokenFile(path), withLogger(slog.New(slog.NewJSONHandler(logs, nil))))...)
	}

	t.Run("a token rotated after a 401 is taken on the second try, with its role mark", func(t *testing.T) {
		writeAccountToken(t, path, account)
		stand.mu.Lock()
		stand.takes["Bearer "+rotated] = true
		stand.before = func(n int) {
			if n == 1 {
				if err := replaceAccountToken(path, rotated); err != nil {
					t.Error(err)
				}
			}
		}
		stand.mu.Unlock()
		t.Cleanup(func() { stand.mu.Lock(); stand.before = nil; stand.mu.Unlock() })
		var logs logtest.Buffer
		if _, err := client(&logs, WithToken("shared")).Send(context.Background(), marked); err != nil {
			t.Fatalf("a send whose token was rotated after its 401: %v", err)
		}
		got := stand.taken()
		if len(got) != 2 || got[0].authorization != "Bearer "+account || got[1].authorization != "Bearer "+rotated || got[1].role != "reviewer" {
			t.Fatalf("the listener was called %+v, want the first token, then the rotated one with the role mark", got)
		}
	})

	t.Run("a send for a role refused on two tries fails naming the role and is never made on the shared token", func(t *testing.T) {
		writeAccountToken(t, path, account)
		var logs logtest.Buffer
		_, err := client(&logs, WithToken("shared")).Send(context.Background(), marked)
		if err == nil || !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "for role reviewer") {
			t.Fatalf("a send for a role refused on two tries = %v, want ErrUnavailable naming role reviewer", err)
		}
		got := stand.taken()
		if len(got) != 2 || got[0].authorization != "Bearer "+account || got[1].authorization != "Bearer "+account || got[0].role != "reviewer" || got[1].role != "reviewer" {
			t.Fatalf("the listener was called %+v, want two tries on the account token with the role mark and none on the shared token", got)
		}
		if n := logLines(&logs, "ERROR", identityRefusedLine, map[string]any{"route": "POST /v1/messages/send", "identity_alone": true}); n != 1 {
			t.Fatalf("the client wrote %d Error lines %q, want one:\n%s", n, identityRefusedLine, logs.String())
		}
		if n := logLines(&logs, "WARN", sharedTokenLine, nil); n != 0 {
			t.Fatalf("the client wrote %d WARN lines %q for a send for a role, want none", n, sharedTokenLine)
		}
	})

	t.Run("a read refused on two tries is made on the shared token", func(t *testing.T) {
		writeAccountToken(t, path, account)
		var logs logtest.Buffer
		if _, err := client(&logs, WithToken("shared")).Session(context.Background(), "s1"); err != nil {
			t.Fatalf("a read refused on the account token, with the shared token held: %v", err)
		}
		got := stand.taken()
		if len(got) != 3 || got[0].authorization != "Bearer "+account || got[1].authorization != "Bearer "+account || got[2].authorization != "Bearer shared" {
			t.Fatalf("the listener was called %+v, want two tries on the account token, then the shared token", got)
		}
		if n := logLines(&logs, "WARN", sharedTokenLine, map[string]any{"route": "GET /v1/registry/s1"}); n != 1 {
			t.Fatalf("the client wrote %d WARN lines %q, want one:\n%s", n, sharedTokenLine, logs.String())
		}
	})

	t.Run("control: with no shared token held, a read refused on two tries reports the 401", func(t *testing.T) {
		writeAccountToken(t, path, account)
		var logs logtest.Buffer
		if _, err := client(&logs).Session(context.Background(), "s1"); err == nil || !strings.Contains(err.Error(), "unauthorized") {
			t.Fatalf("a read refused on the account token with no shared token held = %v, want the listener's 401", err)
		}
		if got := stand.taken(); len(got) != 2 {
			t.Fatalf("the client with no shared token called %d times, want two", len(got))
		}
		if n := logLines(&logs, "WARN", sharedTokenLine, nil); n != 0 {
			t.Fatalf("the client with no shared token wrote %d WARN lines %q, want none", n, sharedTokenLine)
		}
	})

	t.Run("an account token that cannot be read on two tries makes a read on the shared token, and a send for a role on none", func(t *testing.T) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			t.Fatalf("remove the token file: %v", err)
		}
		var logs logtest.Buffer
		shared := client(&logs, WithToken("shared"))
		if _, err := shared.Session(context.Background(), "s1"); err != nil {
			t.Fatalf("a read with no readable account token, with the shared token held: %v", err)
		}
		if got := stand.taken(); len(got) != 1 || got[0].authorization != "Bearer shared" {
			t.Fatalf("the listener was called %+v, want one call on the shared token", got)
		}
		if _, err := shared.Send(context.Background(), marked); !errors.Is(err, ErrAccountToken) {
			t.Fatalf("a send for a role with no readable account token = %v, want ErrAccountToken", err)
		}
		if got := stand.taken(); len(got) != 0 {
			t.Fatalf("the listener was called %+v for a send for a role with no readable account token, want no call", got)
		}
	})
}

func TestEverySendIsMadeOnDispatchsIdentityAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener-account-token")
	account := accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour))
	writeAccountToken(t, path, account)
	stand := &identityStand{takes: map[string]bool{"Bearer shared": true}}
	listener := httptest.NewServer(http.HandlerFunc(stand.serve))
	defer listener.Close()
	unmarked := SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", ControllerDelivery: testDeliberateDelivery}
	loggingTo := func(logs *logtest.Buffer) Option { return withLogger(slog.New(slog.NewJSONHandler(logs, nil))) }

	t.Run("a client that presents no identity refuses a send with no role before any call", func(t *testing.T) {
		var logs logtest.Buffer
		for _, row := range []struct {
			holding string
			client  *Client
		}{
			{"the shared token alone", New(listener.URL, WithToken("shared"), loggingTo(&logs))},
			{"no credential", New(listener.URL, loggingTo(&logs))},
		} {
			_, err := row.client.Send(context.Background(), unmarked)
			if !errors.Is(err, ErrNoListenerIdentity) || errors.Is(err, ErrUnavailable) ||
				!strings.Contains(err.Error(), "source dispatch") || !strings.Contains(err.Error(), "ENVOY_ACCOUNT_TOKEN_FILE") {
				t.Fatalf("a send with no role from a client holding %s = %v, want ErrNoListenerIdentity naming the source dispatch and ENVOY_ACCOUNT_TOKEN_FILE, and not ErrUnavailable", row.holding, err)
			}
		}
		if got := stand.taken(); len(got) != 0 {
			t.Fatalf("the listener was called %+v by clients that present no identity, want no call", got)
		}
		if n := logLines(&logs, "ERROR", refusedSendLine, map[string]any{"target_session": "s1"}); n != 2 {
			t.Fatalf("the clients with no identity wrote %d Error lines %q for their two refused sends, want two:\n%s", n, refusedSendLine, logs.String())
		}
	})

	var logs logtest.Buffer
	client := New(listener.URL, WithAccountTokenFile(path), WithToken("shared"), loggingTo(&logs))

	t.Run("a send whose identity token the listener refuses on two tries ends with that refusal, and none is made on the shared token", func(t *testing.T) {
		stand.taken()
		_, err := client.Send(context.Background(), unmarked)
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNoListenerIdentity) || !strings.Contains(err.Error(), "unauthorized") {
			t.Fatalf("a send with no role refused on the identity token on two tries = %v, want the listener's 401 as ErrUnavailable", err)
		}
		got := stand.taken()
		if len(got) != 2 || got[0].authorization != "Bearer "+account || got[1].authorization != "Bearer "+account ||
			got[0].route != "POST /v1/messages/send" || got[1].route != "POST /v1/messages/send" {
			t.Fatalf("the listener was called %+v, want two sends on the identity token and none on the shared token", got)
		}
		if n := logLines(&logs, "ERROR", identityRefusedLine, map[string]any{"route": "POST /v1/messages/send"}); n != 1 {
			t.Fatalf("the client wrote %d Error lines %q, want one:\n%s", n, identityRefusedLine, logs.String())
		}
		if n := logLines(&logs, "WARN", sharedTokenLine, nil); n != 0 {
			t.Fatalf("the client wrote %d WARN lines %q for a send, want none:\n%s", n, sharedTokenLine, logs.String())
		}
	})

	t.Run("a send the listener refuses 403 naming source is that refusal", func(t *testing.T) {
		const reason = "source is taken from Dispatch's own principal alone, and this request's credential proves system:serviceaccount:dispatch:another"
		var calls atomic.Int32
		refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"` + reason + `","expected":["source"]}`))
		}))
		defer refusing.Close()
		_, err := New(refusing.URL, WithAccountTokenFile(path), WithToken("shared")).Send(context.Background(), unmarked)
		if err == nil || err.Error() != reason || errors.Is(err, ErrUnavailable) {
			t.Fatalf("a send the listener refused 403 naming source = %v, want the listener's reason %q alone, and not ErrUnavailable", err, reason)
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("the listener was called %d times for a send it refused 403, want once", n)
		}
	})

	t.Run("control: the same client's read is made on the shared token after its two refused tries", func(t *testing.T) {
		stand.taken()
		if _, err := client.Session(context.Background(), "s1"); err != nil {
			t.Fatalf("a read refused on the identity token, with the shared token held: %v", err)
		}
		got := stand.taken()
		if len(got) != 3 || got[0].authorization != "Bearer "+account || got[1].authorization != "Bearer "+account ||
			got[2].authorization != "Bearer shared" || got[2].route != "GET /v1/registry/s1" {
			t.Fatalf("the listener was called %+v, want two reads on the identity token, then one on the shared token", got)
		}
		if n := logLines(&logs, "WARN", sharedTokenLine, map[string]any{"route": "GET /v1/registry/s1"}); n != 1 {
			t.Fatalf("the client wrote %d WARN lines %q for its read, want one:\n%s", n, sharedTokenLine, logs.String())
		}
	})
}

type writeFailingTransport struct {
	calls atomic.Int32
}

func (f *writeFailingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.calls.Add(1) == 1 {
		if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.WroteRequest != nil {
			trace.WroteRequest(httptrace.WroteRequestInfo{})
		}
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)), Header: http.Header{}, Request: r}, nil
	}
	return nil, context.DeadlineExceeded
}

func TestASecondTryThatWasNeverWrittenIsNoReceiptTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "listener-account-token")
	writeAccountToken(t, path, accountToken(t, "system:serviceaccount:dispatch:example-dispatch", time.Now().Add(time.Hour)))
	input := SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k", Role: "reviewer", ControllerDelivery: testDeliberateDelivery}

	client := New("http://listener.invalid", WithToken("shared"), WithAccountTokenFile(path), withLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	transport := &writeFailingTransport{}
	client.httpClient.Transport = transport
	_, err := client.Send(context.Background(), input)
	if transport.calls.Load() != 2 {
		t.Fatalf("the client made %d round trips, want the refused one and its second try", transport.calls.Load())
	}
	if err == nil || errors.Is(err, ErrReceiptTimeout) || !errors.Is(err, ErrUnreachable) {
		t.Fatalf("a second try that was never written = %v, want ErrUnreachable and not ErrReceiptTimeout", err)
	}

	if control := sendTransportError(sendRoute, context.DeadlineExceeded, true); !errors.Is(control, ErrReceiptTimeout) {
		t.Fatalf("control: a written send that timed out = %v, want ErrReceiptTimeout", control)
	}
}
