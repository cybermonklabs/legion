package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func withHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.httpClient = httpClient }
}

func withLogger(logger *slog.Logger) Option {
	return func(c *Client) { c.logger = logger }
}

func TestSendDistinguishesAReceiptTimeoutFromARefusal(t *testing.T) {
	held, reached := make(chan struct{}), make(chan struct{}, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode send: %v", err)
		}
		if request.IdempotencyKey == "refused:steer" {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"listener refused the send"}`))
			return
		}
		reached <- struct{}{}
		<-held
	}))
	defer func() {
		close(held)
		listener.Close()
	}()

	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	identity := sendIdentity(t)
	fake := clocktest.New(start)
	answered := make(chan error, 1)
	go func() {
		_, err := New(listener.URL, WithClock(fake), identity).Send(context.Background(), SendInput{
			TargetSession: "s1", Message: "held past the window", IdempotencyKey: "held:steer",
		})
		answered <- err
	}()
	testwait.Receive(t, "the held send to reach the listener", reached)
	if armed := fake.AwaitArmed(t, "the send's window", 1); !armed[0].Equal(start.Add(CallWindow)) {
		t.Fatalf("the send's window ends at %v, want %v, the window every call gets", armed[0], start.Add(CallWindow))
	}
	fake.Advance(CallWindow)
	err := testwait.Receive(t, "the held send to end at its window", answered)
	if !errors.Is(err, ErrReceiptTimeout) {
		t.Fatalf("send that missed the window = %v, want ErrReceiptTimeout", err)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a receipt timeout is still a listener failure: %v", err)
	}

	_, err = New(listener.URL, WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))), identity).Send(context.Background(), SendInput{
		TargetSession: "s1", Message: "refused outright", IdempotencyKey: "refused:steer",
	})
	if err == nil || errors.Is(err, ErrReceiptTimeout) {
		t.Fatalf("refused send = %v, want a failure that is not a receipt timeout", err)
	}
}

func TestSendSeparatesNoLiveSessionFromOtherRefusals(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		notFound bool
	}{
		{name: "no live session", status: http.StatusNotFound, body: `{"error":"no live session s1"}`, notFound: true},
		{name: "a 404 with no reason", status: http.StatusNotFound},
		{name: "a capability refusal", status: http.StatusForbidden, body: `{"error":"session s1 does not advertise steer"}`},
		{name: "the listener broke", status: http.StatusInternalServerError, body: `{"error":"nats: timeout"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer listener.Close()
			_, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{TargetSession: "s1", Message: "hello"})
			if err == nil || errors.Is(err, ErrNotFound) != tc.notFound {
				t.Fatalf("send = %v, want ErrNotFound %v", err, tc.notFound)
			}
			if tc.notFound && err.Error() != "no live session s1" {
				t.Fatalf("send error = %q, want the listener's own text", err)
			}
		})
	}
}

func TestASendsWindowRunsOnTheClientsClock(t *testing.T) {
	reached, held := make(chan struct{}, 1), make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		select {
		case <-held:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(held)
		listener.Close()
	}()
	start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	identity := sendIdentity(t)
	fake := clocktest.New(start)
	sent := make(chan error, 1)
	go func() {
		_, err := New(listener.URL, WithClock(fake), identity).Send(context.Background(), SendInput{
			TargetSession: "s1", Message: "held until the window", IdempotencyKey: "held:steer",
		})
		sent <- err
	}()
	testwait.Receive(t, "the send to reach the listener", reached)
	window := start.Add(CallWindow)
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(window) {
		t.Fatalf("the clock holds %v while the listener holds the send, want the send's window alone, at %v", armed, window)
	}
	select {
	case err := <-sent:
		t.Fatalf("the send ended (%v) before its clock reached its window", err)
	default:
	}
	fake.Set(window)
	if err := testwait.Receive(t, "the send to end once its clock reached its window", sent); !errors.Is(err, ErrReceiptTimeout) {
		t.Fatalf("a send whose clock reached its window = %v, want ErrReceiptTimeout", err)
	}
}

func TestACallTheWindowEndedIsErrCallWindowAndOneItsCallerEndedIsNot(t *testing.T) {
	const token = "madeUpEnvoyToken0123"
	identity := sendIdentity(t)
	for _, form := range []struct {
		name string
		url  func(host string) string
	}{
		{"a plain listener URL", func(host string) string { return "http://" + host }},
		{"a token as the user name", func(host string) string { return "http://" + token + "@" + host }},
		{"a token in the query", func(host string) string { return "http://" + host + "?token=" + token }},
	} {
		reached, held := make(chan struct{}, 4), make(chan struct{})
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached <- struct{}{}
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}))
		t.Cleanup(func() {
			close(held)
			listener.Close()
		})
		printsNoToken := func(what string, err error) {
			t.Helper()
			for at := 0; err != nil && at+10 <= len(token); at++ {
				if strings.Contains(err.Error(), token[at:at+10]) {
					t.Fatalf("%s, %s = %q, which holds %q of the token", form.name, what, err, token[at:at+10])
				}
			}
		}
		start := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
		fake := clocktest.New(start)
		client := New(form.url(strings.TrimPrefix(listener.URL, "http://")), WithClock(fake), identity)
		send := func(ctx context.Context) error {
			_, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "held", IdempotencyKey: "held:steer"})
			return err
		}

		ended := make(chan error, 2)
		go func() { ended <- send(context.Background()) }()
		testwait.Receive(t, "the send to reach the listener", reached)
		go func() {
			_, err := client.Sessions(context.Background())
			ended <- err
		}()
		testwait.Receive(t, "the read to reach the listener", reached)
		fake.Set(start.Add(CallWindow))
		for range 2 {
			err := testwait.Receive(t, "a call to end once its clock reached its window", ended)
			printsNoToken("a call the window ended", err)
			var timeout net.Error
			if strings.Contains(err.Error(), "/v1/sessions") {
				if !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) || !strings.Contains(err.Error(), ErrCallWindow.Error()) {
					t.Fatalf("%s, a read the window ended = %v, want it to name %v and %v", form.name, err, context.DeadlineExceeded, ErrCallWindow)
				}
				continue
			}
			if !errors.Is(err, ErrCallWindow) || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &timeout) || !timeout.Timeout() {
				t.Fatalf("%s, a send the window ended = %v, want ErrCallWindow, context.DeadlineExceeded and a net.Error that is a timeout", form.name, err)
			}
		}

		caller, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		err := send(caller)
		printsNoToken("a send its caller's own deadline ended", err)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCallWindow) {
			cancel()
			t.Fatalf("%s, a send its caller's own deadline ended = %v, want context.DeadlineExceeded and not ErrCallWindow", form.name, err)
		}
		_, err = client.Sessions(caller)
		cancel()
		printsNoToken("a read its caller's own deadline ended", err)
		if err == nil || strings.Contains(err.Error(), ErrCallWindow.Error()) {
			t.Fatalf("%s, a read its caller's own deadline ended = %v, want a failure that does not name %v", form.name, err, ErrCallWindow)
		}
	}
}

func TestSendCarriesTheListenersDuplicateVerdict(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode send: %v", err)
		}
		if got := r.Header.Get(listenerwire.ReadsHeader); got != listenerwire.ReadsKeyTaken {
			t.Errorf("the send named %s %q, want %q", listenerwire.ReadsHeader, got, listenerwire.ReadsKeyTaken)
		}
		if request.IdempotencyKey == "already-held:steer" {
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","source":"","source_event_id":"","topic":"notifications.agent.s1","dedupe_key":"agent-send:s1:already-held:steer","issued_at":1795000000000,"payload_summary":"","trace_id":"","recipient":"s1","duplicate":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"event_id":"envelope-2","recipient":"s1"}`))
	}))
	defer listener.Close()

	duplicate, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{
		TargetSession: "s1", Message: "the stream already had this", IdempotencyKey: "already-held:steer",
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if !duplicate.Duplicate {
		t.Fatalf("send result = %#v, want the listener's duplicate verdict carried", duplicate)
	}

	fresh, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{
		TargetSession: "s1", Message: "the stream did not have this", IdempotencyKey: "fresh:steer",
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if fresh.Duplicate {
		t.Fatalf("send result = %#v, want an omitted duplicate read as false", fresh)
	}
}

func TestSendDoesNotCallAConnectFailureAReceiptTimeout(t *testing.T) {
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	identity := sendIdentity(t)
	answered := make(chan error, 1)
	go func() {
		_, err := New("http://203.0.113.1:9", WithClock(fake), identity).Send(context.Background(), SendInput{
			TargetSession: "s1", Message: "never left the building", IdempotencyKey: "m1:steer",
		})
		answered <- err
	}()
	var err error
	testwait.Until(t, "the send to an unroutable address to fail", func() (string, bool) {
		select {
		case err = <-answered:
			return fmt.Sprintf("the send answered %v", err), true
		default:
		}
		armed := fake.Armed()
		if len(armed) > 0 {
			fake.Advance(CallWindow)
		}
		return fmt.Sprintf("no answer yet; the send's clock had %v armed", armed), false
	})
	if err == nil {
		t.Fatal("a send to an unroutable address must fail")
	}
	if errors.Is(err, ErrReceiptTimeout) {
		t.Fatalf("connect failure = %v, want a failure that is not a receipt timeout", err)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("connect failure = %v, want it still reported as a listener failure", err)
	}
}

type callerMark struct{}

type handedTransport struct {
	mu     sync.Mutex
	handed []string
}

func (h *handedTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	mark, _ := request.Context().Value(callerMark{}).(string)
	h.mu.Lock()
	h.handed = append(h.handed, request.Method+" "+request.URL.Path+": "+mark)
	h.mu.Unlock()
	answer := httptest.NewRecorder()
	if request.URL.Path == "/v1/sessions" {
		_, _ = answer.WriteString(`[]`)
	} else {
		_, _ = answer.WriteString(`{"event_id":"envelope-1","recipient":"s1"}`)
	}
	return answer.Result(), nil
}

func (h *handedTransport) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.handed)
}

func TestEveryCallIsSentThroughTheHTTPClientWithHTTPClientNames(t *testing.T) {
	transport := &handedTransport{}
	client := New("http://"+testport.Refused(t), withHTTPClient(&http.Client{Transport: transport}), sendIdentity(t))
	ctx := context.WithValue(context.Background(), callerMark{}, "the caller's mark")
	if _, err := client.Send(ctx, SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "m1:steer"}); err != nil {
		t.Fatalf("a send through the client withHTTPClient names = %v, want the answer its transport gave", err)
	}
	if _, err := client.Sessions(ctx); err != nil {
		t.Fatalf("a sessions read through the client withHTTPClient names = %v, want the answer its transport gave", err)
	}
	want := []string{"POST /v1/messages/send: the caller's mark", "GET /v1/sessions: the caller's mark"}
	if got := transport.requests(); !slices.Equal(got, want) {
		t.Fatalf("the transport withHTTPClient names was handed %q, want %q", got, want)
	}
}

func TestASentRequestWhoseReadTimedOutIsAReceiptTimeoutInEitherShape(t *testing.T) {
	read := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "the read's own error", err: &url.Error{Op: "Post", URL: "http://listener/v1/messages/send", Err: read}},
		{name: "the read's error wrapped by the transport's read loop", err: &url.Error{Op: "Post", URL: "http://listener/v1/messages/send",
			Err: fmt.Errorf("readLoopPeekFailLocked: %w", read)}},
	} {
		if err := sendTransportError(sendRoute, tc.err, true); !errors.Is(err, ErrReceiptTimeout) {
			t.Errorf("%s (%v): sendTransportError = %v, want ErrReceiptTimeout: a written send whose answer's read timed out may already be published", tc.name, tc.err, err)
		}
	}
}

func TestSessionsMapsListenerRowsAndDefaultsMissingSlices(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"session_id":"s1","machine_id":"m1","dir":"/w/legion","port":9100,"title":"planner","self_subscribed":true,"topics":["notifications.agent.s1"],"roles":["legion-planner"],"updated_at":1700000000000,"last_seen":1700000000000}]`))
	}))
	defer listener.Close()

	sessions, err := New(listener.URL + "/").Sessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []Session{{
		SessionID:    "s1",
		Title:        "planner",
		Dir:          "/w/legion",
		MachineID:    "m1",
		Roles:        []string{"legion-planner"},
		Capabilities: []string{},
		LastSeen:     1700000000000,
		State:        StateLive,
	}}
	if !reflect.DeepEqual(sessions, want) {
		t.Fatalf("sessions = %#v, want %#v", sessions, want)
	}
	encoded, err := json.Marshal(sessions[0])
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	for _, hidden := range []string{"port", "topics", "self_subscribed"} {
		if strings.Contains(string(encoded), hidden) {
			t.Fatalf("%s leaked into %s", hidden, encoded)
		}
	}
}

func TestSessionsSendsEnvoyToken(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer listener-token" {
			t.Errorf("Authorization = %q, want Bearer listener-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer listener.Close()

	sessions, err := New(listener.URL, WithToken("listener-token")).Sessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 0 {
		t.Fatalf("sessions = %#v, want no sessions", sessions)
	}
}

func TestSessionsReportsUnavailableListener(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	if _, err := New(failing.URL).Sessions(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500: err = %v, want ErrUnavailable", err)
	}

	closed := "http://" + testport.Refused(t)
	if _, err := New(closed).Sessions(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("refused: err = %v, want ErrUnavailable", err)
	}
}

func TestListInterestsMapsListenerRowsAndDefaultsMissingTopics(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/" || r.Method != http.MethodGet {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.URL.RawQuery != "" {
			t.Errorf("whole list request has query %q", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"session_id":"s1","topics":["notifications.dispatch.issue.T-1","notifications.dispatch.issue.T-1.>"],"updated_at":1700000000000},{"session_id":"s2","updated_at":1700000000001}]`))
	}))
	defer listener.Close()

	interests, err := New(listener.URL).ListInterests(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{
			SessionID: "s1",
			Topics:    []string{"notifications.dispatch.issue.T-1", "notifications.dispatch.issue.T-1.>"},
			UpdatedAt: 1700000000000,
		}},
		{Interest: listenerwire.Interest{SessionID: "s2", Topics: []string{}, UpdatedAt: 1700000000001}},
	}
	if !reflect.DeepEqual(interests, want) {
		t.Fatalf("interests = %#v, want %#v", interests, want)
	}
}

func TestListInterestsReportsUnavailableListener(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	if _, err := New(failing.URL).ListInterests(context.Background(), ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500: err = %v, want ErrUnavailable", err)
	}
}

func TestListReadsTellARefillingListenerFromAnUnavailableOne(t *testing.T) {
	reads := map[string]func(*Client) error{
		"sessions": func(c *Client) error {
			_, err := c.Sessions(context.Background())
			return err
		},
		"interests": func(c *Client) error {
			_, err := c.ListInterests(context.Background(), "")
			return err
		},
	}
	answer := func(retryAfter, body string) *httptest.Server {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(listener.Close)
		return listener
	}
	const refilling = `{"error":"envoy: the agent list is refilling; try again in a moment","code":"refilling"}`
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			for retryAfter, want := range map[string]string{"7": "7", "": ""} {
				err := read(New(answer(retryAfter, refilling).URL))
				var refused *RefillingError
				if !errors.Is(err, ErrRefilling) || errors.Is(err, ErrUnavailable) || !errors.As(err, &refused) {
					t.Fatalf("refilling 503: err = %v, want ErrRefilling and not ErrUnavailable", err)
				}
				if refused.RetryAfter != want {
					t.Fatalf("refilling 503 with Retry-After %q: RetryAfter = %q, want %q", retryAfter, refused.RetryAfter, want)
				}
			}
			for _, body := range []string{
				`{"error":"service starting","code":"starting"}`,
				`{"error":"envoy: the message bus did not answer: no responders"}`,
				"listener restarting\n",
			} {
				if err := read(New(answer("1", body).URL)); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRefilling) {
					t.Fatalf("503 %q: err = %v, want ErrUnavailable and not ErrRefilling", body, err)
				}
			}
		})
	}
}

func TestInterestReportsNotFoundForAnUnknownSession(t *testing.T) {
	for _, tc := range []struct {
		session string
		status  int
	}{
		{"ghost", http.StatusNotFound},
		{"ses:bad", http.StatusBadRequest},
		{"sess..x", http.StatusBadRequest},
		{"long", http.StatusRequestEntityTooLarge},
	} {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
		}))
		_, err := New(listener.URL).Interest(context.Background(), tc.session, "notifications.dispatch.issue.T-1.marker")
		listener.Close()
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("%d for %s: err = %v, want ErrNotFound", tc.status, tc.session, err)
		}
	}
}

const unaskedSessionLine = "dispatch: the Envoy listener answered a session the sessions read did not ask for, so the answer is refused"

// A listener that honours the interest read's subject= but not the session read's ids=, as the
// listeners before ids= do, answers the session read with its whole list, which holds sessions the
// read did not ask for. The read refuses that answer as ErrUnavailable and returns no session,
// with one Error line naming the route, the first session it did not ask for and how many it asked
// for.
func TestTheSessionsReadRefusesASessionItDidNotAskFor(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"session_id":"asked","state":"live"},{"session_id":"unasked","state":"live"},{"session_id":"also-unasked","state":"live"}]`))
	}))
	defer listener.Close()
	var logs logtest.Buffer
	client := New(listener.URL, withLogger(slog.New(slog.NewJSONHandler(&logs, nil))))

	sessions, err := client.SessionsByID(context.Background(), []string{"asked", "gone"})
	if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRefilling) || sessions != nil {
		t.Fatalf("the sessions read of a listener that ignores ids = %+v, %v, want no session and ErrUnavailable", sessions, err)
	}
	if strings.Contains(err.Error(), "unasked") {
		t.Errorf("the refusal %q exposes a session the read did not ask for", err)
	}
	fields := map[string]any{"route": "GET /v1/sessions", "session": "unasked", "asked": float64(2)}
	if n, all := logLines(&logs, "ERROR", unaskedSessionLine, fields), strings.Count(logs.String(), `"level":"ERROR"`); n != 1 || all != 1 {
		t.Fatalf("the refused read wrote %d Error lines %q naming %v, and %d Error lines in all, want one:\n%s", n, unaskedSessionLine, fields, all, logs.String())
	}
}

// The three filtered reads, the session read by ids and the interest reads by subject, decode what a
// real listener answered them (testdata, captured by testdata/capture.sh) and send exactly the query
// each asks with.
func TestTheFilteredReadsDecodeTheListenersFixtures(t *testing.T) {
	const subject = "notifications.dispatch.issue.T-1.marker"
	var mu sync.Mutex
	queries := map[string]string{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture := map[string]string{
			"/v1/sessions":                "sessions-by-ids.json",
			"/v1/interests/":              "interests-by-subject.json",
			"/v1/interests/ses_fixture_a": "interest-of-session-by-subject.json",
		}[r.URL.Path]
		if r.Method != http.MethodGet || fixture == "" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		queries[r.URL.Path] = r.URL.RawQuery
		mu.Unlock()
		body, err := os.ReadFile(filepath.Join("testdata", fixture))
		if err != nil {
			t.Errorf("read %s: %v", fixture, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer listener.Close()
	client := New(listener.URL)
	asked := func(path string) string {
		mu.Lock()
		defer mu.Unlock()
		return queries[path]
	}

	sessions, err := client.SessionsByID(context.Background(), []string{"ses_fixture_a", "ses_fixture_b"})
	if err != nil {
		t.Fatalf("the sessions read by ids: %v", err)
	}
	if got, want := asked("/v1/sessions"), "ids=ses_fixture_a%2Cses_fixture_b&include=unresponsive"; got != want {
		t.Errorf("the sessions read sent ?%s, want ?%s", got, want)
	}
	wantSessions := []Session{
		{SessionID: "ses_fixture_a", MachineID: "fixture-listener", Host: "fixture-listener", Roles: []string{}, Capabilities: []string{}, LastSeen: 1796250110736, State: StateLive},
		{SessionID: "ses_fixture_b", MachineID: "fixture-listener", Host: "fixture-listener", Roles: []string{}, Capabilities: []string{}, LastSeen: 1796250110780, State: StateLive},
	}
	if !reflect.DeepEqual(sessions, wantSessions) {
		t.Errorf("the sessions read decodes %+v, want %+v", sessions, wantSessions)
	}

	interests, err := client.ListInterests(context.Background(), subject)
	if err != nil {
		t.Fatalf("the interest read by subject: %v", err)
	}
	if got, want := asked("/v1/interests/"), "subject="+subject; got != want {
		t.Errorf("the interest read sent ?%s, want ?%s", got, want)
	}
	wantInterests := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{SessionID: "ses_fixture_a", MachineID: "fixture-listener", Topics: []string{"notifications.dispatch.issue.T-1.>"}, UpdatedAt: 1796250110736}, LastSeen: 1796250110736},
		{Interest: listenerwire.Interest{SessionID: "ses_fixture_b", MachineID: "fixture-listener", Topics: []string{"notifications.dispatch.issue.*.marker"}, UpdatedAt: 1796250110779}, LastSeen: 1796250110780},
	}
	if !reflect.DeepEqual(interests, wantInterests) {
		t.Errorf("the interest read decodes %+v, want %+v", interests, wantInterests)
	}

	interest, err := client.Interest(context.Background(), "ses_fixture_a", subject)
	if err != nil {
		t.Fatalf("the one session's interest read by subject: %v", err)
	}
	if got, want := asked("/v1/interests/ses_fixture_a"), "subject="+subject; got != want {
		t.Errorf("the one session's interest read sent ?%s, want ?%s", got, want)
	}
	if !reflect.DeepEqual(interest, wantInterests[0]) {
		t.Errorf("the one session's interest read decodes %+v, want %+v", interest, wantInterests[0])
	}
}

// The listener takes at most listenerwire.MaxSessionQueryIDs ids in one session read, so 201 ids are
// read in two, of 200 ids and of 1, in their order, and the answer holds every row of both. No ids
// make no read.
func TestTheSessionsReadAsksInGroupsOfTheListenersBound(t *testing.T) {
	var mu sync.Mutex
	var groups [][]string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		if r.URL.Path != "/v1/sessions" || r.URL.Query().Get("include") != StateUnresponsive || len(ids) > listenerwire.MaxSessionQueryIDs {
			t.Errorf("unexpected request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		mu.Lock()
		groups = append(groups, ids)
		mu.Unlock()
		rows := make([]listenerwire.SessionInfo, len(ids))
		for index, id := range ids {
			rows[index] = listenerwire.SessionInfo{SessionID: id, State: StateLive}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer listener.Close()
	client := New(listener.URL)

	ids := make([]string, listenerwire.MaxSessionQueryIDs+1)
	for index := range ids {
		ids[index] = fmt.Sprintf("ses_%03d", index)
	}
	sessions, err := client.SessionsByID(context.Background(), ids)
	if err != nil {
		t.Fatalf("the sessions read of %d ids: %v", len(ids), err)
	}
	got := make([]string, len(sessions))
	for index, session := range sessions {
		got[index] = session.SessionID
	}
	if !slices.Equal(got, ids) {
		t.Errorf("the sessions read of %d ids answers %d sessions %v, want every id in order", len(ids), len(got), got)
	}
	mu.Lock()
	sizes := make([]int, len(groups))
	for index, group := range groups {
		sizes[index] = len(group)
	}
	mu.Unlock()
	if !slices.Equal(sizes, []int{listenerwire.MaxSessionQueryIDs, 1}) {
		t.Errorf("the sessions read of %d ids sent reads of %v ids, want %d and 1", len(ids), sizes, listenerwire.MaxSessionQueryIDs)
	}

	if none, err := client.SessionsByID(context.Background(), nil); err != nil || len(none) != 0 {
		t.Errorf("the sessions read of no ids = %+v, %v, want no session and no error", none, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(groups) != len(sizes) {
		t.Errorf("the sessions read of no ids sent the listener a read, want none")
	}
}

func TestUnsubscribePostsSessionAndTopicsAndReturnsRemoved(t *testing.T) {
	var body []byte
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/interests/unsubscribe" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			t.Errorf("read request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"removed":["notifications.dispatch.issue.T-1.>"]}`))
	}))
	defer listener.Close()

	removed, err := New(listener.URL).Unsubscribe(
		context.Background(), "s1", []string{"notifications.dispatch.issue.T-1.>"}, Asker{SessionID: "s1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"session_id":"s1","topics":["notifications.dispatch.issue.T-1.\u003e"]}`; string(body) != want {
		t.Fatalf("request body = %s, want %s", body, want)
	}
	if !reflect.DeepEqual(removed, []string{"notifications.dispatch.issue.T-1.>"}) {
		t.Fatalf("removed = %#v", removed)
	}
}

func TestUnsubscribeReportsUnavailableListener(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()

	if _, err := New(failing.URL).Unsubscribe(context.Background(), "s1", []string{"t"}, Asker{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("500: err = %v, want ErrUnavailable", err)
	}
}
func TestASendPreservesTheListenerDeliveryContract(t *testing.T) {
	var sent map[string]any
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch got := r.Header.Get("Authorization"); {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if got != "Bearer "+testAccountToken {
				t.Errorf("%s %s Authorization = %q, want Bearer %s, Dispatch's account token", r.Method, r.URL.Path, got, testAccountToken)
			}
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode delivery: %v", err)
			}
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	sender := New(listener.URL, WithToken("listener-token"), sendIdentity(t))

	result, err := sender.Send(context.Background(), SendInput{
		TargetSession:  "s1",
		Message:        "Can this ship?",
		Payload:        json.RawMessage(`{"event":{"type":"message.created"},"delivery":{"attempt":1,"mode":"btw"}}`),
		IdempotencyKey: "message-1:1",
		Urgency:        "high",
		ExpectsReply:   "required",
	})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if result.EnvelopeID != "envelope-1" {
		t.Fatalf("envelope id = %q", result.EnvelopeID)
	}
	if sent["target_session"] != "s1" || sent["source"] != "dispatch" || sent["message"] != "Can this ship?" ||
		sent["idempotency_key"] != "message-1:1" || sent["expects_reply"] != "required" || sent["urgency"] != "high" {
		t.Fatalf("send payload = %#v", sent)
	}
	payload, ok := sent["payload"].(string)
	if !ok {
		t.Fatalf("send payload = %#v, want JSON string delivery frame", sent)
	}
	if payload != `{"event":{"type":"message.created"},"delivery":{"attempt":1,"mode":"btw"}}` {
		t.Fatalf("payload = %q", payload)
	}
}

func TestASendReportsAStartingListenerAsUnavailable(t *testing.T) {
	identity := sendIdentity(t)
	for _, tc := range []struct {
		status      int
		body        string
		unavailable bool
		reason      string
	}{
		{status: http.StatusServiceUnavailable, body: `{"error":"service starting"}`, unavailable: true, reason: "service starting"},
		{status: http.StatusBadGateway, body: `{"error":"upstream connect error"}`, unavailable: true, reason: "upstream connect error"},
		{status: http.StatusGatewayTimeout, body: `{"error":"upstream timed out"}`, unavailable: true, reason: "upstream timed out"},
		{status: http.StatusServiceUnavailable, body: ``, unavailable: true, reason: "503"},
		{status: http.StatusBadRequest, body: `{"error":"message is required"}`, reason: "message is required"},
		{status: http.StatusForbidden, body: `{"error":"` + listenerwire.PublishDeniedPrefix + `: the bus denied the publish"}`, reason: listenerwire.PublishDeniedPrefix},
	} {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := New(listener.URL, identity).Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k"})
		if err == nil || errors.Is(err, ErrUnavailable) != tc.unavailable || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("a send answered %d %s: err = %v, want ErrUnavailable %v carrying %q", tc.status, tc.body, err, tc.unavailable, tc.reason)
		}
		if errors.Is(err, ErrReceiptTimeout) || errors.Is(err, ErrNotFound) {
			t.Errorf("a send answered %d %s: err = %v, want neither a receipt timeout nor a missing session", tc.status, tc.body, err)
		}
		listener.Close()
	}
}

func TestSessionPluginReadsOnlyTheRegisteredPluginAndVersion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body      string
		plugin, version string
		status          int
		err             error
	}{
		{"current registry", `{"id":"s1","plugin":"@legion/stand-in","plugin_version":"1.2.3"}`, "@legion/stand-in", "1.2.3", http.StatusOK, nil},
		{"old registry", `{"id":"s1"}`, "", "", http.StatusOK, nil},
		{"missing", `{"error":"not found"}`, "", "", http.StatusNotFound, ErrNotFound},
		{"unavailable", `{"error":"not ready"}`, "", "", http.StatusServiceUnavailable, ErrUnavailable},
		{"invalid JSON", `{`, "", "", http.StatusOK, ErrUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.EscapedPath() != "/v1/registry/s1" || r.URL.Query().Get("include") != "unresponsive" {
					t.Errorf("unexpected registry request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(row.status)
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			plugin, version, err := New(listener.URL).SessionPlugin(t.Context(), "s1")
			if !errors.Is(err, row.err) || plugin != row.plugin || version != row.version {
				t.Fatalf("SessionPlugin = %q %q (%v), want %q %q (%v)", plugin, version, err, row.plugin, row.version, row.err)
			}
		})
	}
}

func TestSessionDecodesTheListenerRowAndFillsWhatItOmits(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want Session
	}{
		{
			name: "a full row",
			body: `{"session_id":"s1","machine_id":"m1","host":"h1","dir":"/w/legion","port":9100,` +
				`"title":"planner","self_subscribed":true,"topics":["notifications.agent.s1"],` +
				`"roles":["legion-planner"],"capabilities":["aside","btw"],` +
				`"updated_at":1700000000000,"last_seen":1700000000001}`,
			want: Session{
				SessionID: "s1", Title: "planner", Dir: "/w/legion", MachineID: "m1", Host: "h1",
				Roles: []string{"legion-planner"}, Capabilities: []string{"aside", "btw"},
				LastSeen: 1700000000001, State: StateLive,
			},
		},
		{
			name: "a row naming neither the session nor any role or capability",
			body: `{"machine_id":"m1","host":"h1","dir":"/w/legion","title":"planner","last_seen":42}`,
			want: Session{
				SessionID: "s1", Title: "planner", Dir: "/w/legion", MachineID: "m1", Host: "h1",
				Roles: []string{}, Capabilities: []string{}, LastSeen: 42, State: StateLive,
			},
		},
		{
			name: "a row the listener names unresponsive",
			body: `{"session_id":"s1","title":"planner","state":"unresponsive","last_seen":1700000000002}`,
			want: Session{
				SessionID: "s1", Title: "planner", Roles: []string{}, Capabilities: []string{},
				LastSeen: 1700000000002, State: StateUnresponsive,
			},
		},
	} {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/registry/s1" || r.Method != http.MethodGet {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			if got := r.Header.Get("Authorization"); got != "Bearer listener-token" {
				t.Errorf("Authorization = %q, want Bearer listener-token", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(tc.body))
		}))
		session, err := New(listener.URL, WithToken("listener-token")).Session(context.Background(), "s1")
		listener.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(session, tc.want) {
			t.Fatalf("%s: session = %#v, want %#v", tc.name, session, tc.want)
		}
	}
}

func TestSessionSeparatesNoRecordFromNoAnswer(t *testing.T) {
	const busSilent = "envoy: the message bus did not answer: context deadline exceeded"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
		reason string
	}{
		{name: "unknown session", status: http.StatusNotFound, body: `{"error":"no live session s1"}`, want: ErrNotFound},
		{name: "id NATS refuses as a key", status: http.StatusBadRequest, body: `{"error":"session_id is invalid"}`, want: ErrNotFound},
		{name: "id too long for a key", status: http.StatusRequestEntityTooLarge, body: `{"error":"session_id is too long"}`, want: ErrNotFound},
		{name: "the bus did not answer", status: http.StatusServiceUnavailable, body: `{"error":"` + busSilent + `"}`,
			want: ErrUnavailable, reason: busSilent},
		{name: "the listener broke", status: http.StatusInternalServerError, body: ``, want: ErrUnavailable},
		{name: "a body that does not decode", status: http.StatusOK, body: `{"session_id":`, want: ErrUnavailable},
	} {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := New(listener.URL).Session(context.Background(), "s1")
		listener.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s (%d): err = %v, want %v", tc.name, tc.status, err, tc.want)
		}
		if tc.reason != "" && !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("%s (%d): err = %q, want it to carry the listener's reason %q", tc.name, tc.status, err, tc.reason)
		}
	}
}

func TestASessionLookupsNotFoundCarriesTheListenersHandoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		notFound bool
		handoff  bool
	}{
		{name: "a send would be handed off", status: http.StatusNotFound,
			body: `{"error":"no live session s1","state":"gone","last_seen":42,"handoff":true}`, notFound: true, handoff: true},
		{name: "control: no handoff, as an older listener answers", status: http.StatusNotFound,
			body: `{"error":"no live session s1","state":"gone"}`, notFound: true},
		{name: "control: handoff false", status: http.StatusNotFound,
			body: `{"error":"no live session s1","state":"gone","handoff":false}`, notFound: true},
		{name: "control: a 404 that does not decode", status: http.StatusNotFound, body: `{"handoff":tru`, notFound: true},
		{name: "control: an id the bucket refuses", status: http.StatusBadRequest, body: `{"error":"session_id is invalid","handoff":true}`, notFound: true},
		{name: "control: an id too long", status: http.StatusRequestEntityTooLarge, body: `{"error":"session_id is too long","handoff":true}`, notFound: true},
		{name: "control: a bus that did not answer", status: http.StatusServiceUnavailable, body: `{"error":"nats: timeout","handoff":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/registry/s1" || r.URL.Query().Get("include") != "unresponsive,stopped" {
					t.Errorf("unexpected request %s %s, want the delivery's session read", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer listener.Close()

			_, err := New(listener.URL).SessionIncludingStopped(context.Background(), "s1")
			if err == nil || errors.Is(err, ErrNotFound) != tc.notFound || HandsOff(err) != tc.handoff {
				t.Fatalf("session error = %v (ErrNotFound %v, HandsOff %v), want ErrNotFound %v and HandsOff %v",
					err, errors.Is(err, ErrNotFound), HandsOff(err), tc.notFound, tc.handoff)
			}
			if tc.notFound && err.Error() != ErrNotFound.Error() {
				t.Fatalf("session error = %q, want ErrNotFound's own words %q", err, ErrNotFound)
			}
		})
	}
}

func TestSessionReportsAnUnreachableListenerAsUnavailable(t *testing.T) {
	closed := "http://" + testport.Refused(t)

	if _, err := New(closed).Session(context.Background(), "s1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("refused: err = %v, want ErrUnavailable", err)
	} else if errors.Is(err, ErrNotFound) {
		t.Fatalf("refused: err = %v, want it not to read as a missing session", err)
	}
}

func TestEverySessionReadAsksForTheUnresponsiveSessionsToo(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include") != "unresponsive" {
			switch r.URL.Path {
			case "/v1/sessions":
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session s1","reason":"holder_lapsed"}`))
			}
			return
		}
		switch r.URL.Path {
		case "/v1/sessions":
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","state":"unresponsive","last_seen":42}]`))
		case "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","state":"unresponsive","last_seen":42}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	client := New(listener.URL)

	sessions, err := client.Sessions(context.Background())
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if len(sessions) != 1 || sessions[0].State != StateUnresponsive || sessions[0].LastSeen != 42 {
		t.Fatalf("sessions = %#v, want the unresponsive session listed with its last_seen", sessions)
	}
	session, err := client.Session(context.Background(), "s1")
	if err != nil {
		t.Fatalf("read session s1: %v", err)
	}
	if session.State != StateUnresponsive || session.LastSeen != 42 {
		t.Fatalf("session = %#v, want it unresponsive with its last_seen", session)
	}
}

func TestOnlyTheDeliveryReadAsksForStoppedSessions(t *testing.T) {
	var mu sync.Mutex
	queries := map[string][]string{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries[r.URL.Path] = append(queries[r.URL.Path], r.URL.RawQuery)
		mu.Unlock()
		switch {
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/v1/registry/s1" && r.URL.Query().Get("include") == "unresponsive,stopped":
			_, _ = w.Write([]byte(`{"session_id":"s1","state":"stopped","last_seen":42,"title":"planner","capabilities":["steer"],"topics":["t"]}`))
		case r.URL.Path == "/v1/roles/legion-planner":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live holder for role legion-planner"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session s1","state":"gone"}`))
		}
	}))
	defer listener.Close()
	client := New(listener.URL)
	ctx := context.Background()

	if sessions, err := client.Sessions(ctx); err != nil || len(sessions) != 0 {
		t.Fatalf("Sessions = %#v, %v; want none", sessions, err)
	}
	if _, err := client.Session(ctx, "s1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Session(s1) error = %v, want ErrNotFound: a stopped session is no registry entry", err)
	}
	if _, err := client.Role(ctx, "legion-planner"); err == nil {
		t.Fatal("Role resolved a holder for a role nobody running holds")
	}
	stopped, err := client.SessionIncludingStopped(ctx, "s1")
	if err != nil {
		t.Fatalf("SessionIncludingStopped(s1): %v", err)
	}
	if stopped.SessionID != "s1" || stopped.State != StateStopped || stopped.LastSeen != 42 || stopped.Title != "planner" ||
		!reflect.DeepEqual(stopped.Capabilities, []string{"steer"}) || stopped.Roles == nil || len(stopped.Roles) != 0 {
		t.Fatalf("SessionIncludingStopped(s1) = %#v, want the record: stopped, last seen 42, planner, steer, no roles", stopped)
	}

	mu.Lock()
	defer mu.Unlock()
	want := map[string][]string{
		"/v1/sessions":             {"include=unresponsive"},
		"/v1/registry/s1":          {"include=unresponsive", "include=unresponsive,stopped"},
		"/v1/roles/legion-planner": {"include=unresponsive"},
	}
	if !reflect.DeepEqual(queries, want) {
		t.Fatalf("queries = %#v, want %#v", queries, want)
	}
}

func TestSendCarriesTheListenersStateAndAsksConnectedOnlyWhenSet(t *testing.T) {
	for _, tc := range []struct {
		name          string
		connectedOnly bool
		answer        string
		wantState     string
	}{
		{name: "a send to a stopped session", answer: `{"event_id":"e1","recipient":"s1","recipient_state":"gone","state":"stopped","last_seen":42}`, wantState: SendStateStopped},
		{name: "a switch to a connected session", connectedOnly: true, answer: `{"event_id":"e2","recipient":"s1","recipient_state":"live","state":"connected"}`, wantState: SendStateConnected},
		{name: "a listener that predates the field", answer: `{"event_id":"e3","recipient":"s1"}`, wantState: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode the send: %v", err)
				}
				if asked, present := body["connected_only"]; present != tc.connectedOnly || (present && asked != true) {
					t.Errorf("connected_only in the body = %v (present %v), want present only when set", asked, present)
				}
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer listener.Close()
			result, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{
				TargetSession: "s1", Message: "body", IdempotencyKey: "k", ConnectedOnly: tc.connectedOnly,
			})
			if err != nil {
				t.Fatalf("send: %v", err)
			}
			if result.State != tc.wantState {
				t.Fatalf("state = %q, want %q", result.State, tc.wantState)
			}
		})
	}
}

func TestSuccessorsReadsTheListenersListAndTellsAnUnansweredRead(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.EscapedPath() != "/v1/sessions/ses-old/successors" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.EscapedPath())
		}
		_, _ = w.Write([]byte(`{"session_id":"ses-old","principal":"ada@example.com","successors":["ses-a","ses-b"]}`))
	}))
	defer listener.Close()
	successors, err := New(listener.URL).Successors(context.Background(), "ses-old")
	if err != nil || !slices.Equal(successors.Successors, []string{"ses-a", "ses-b"}) || successors.Principal != "ada@example.com" {
		t.Fatalf("Successors = %+v, %v; want [ses-a ses-b] for ada@example.com", successors, err)
	}

	for _, tc := range []struct {
		status      int
		body        string
		unavailable bool
		reason      string
	}{
		{http.StatusServiceUnavailable, `{"error":"envoy: the message bus did not answer: timeout"}`, true, "did not answer"},
		{http.StatusInternalServerError, `{"error":"envoy: broken"}`, true, "broken"},
		{http.StatusOK, `{"successors":`, true, "decode"},
		{http.StatusRequestTimeout, `<html>408 Request Timeout</html>`, true, "408"},
		{http.StatusTooManyRequests, `{"error":"slow down"}`, true, "slow down"},
		{http.StatusMethodNotAllowed, `{"error":"method not allowed"}`, false, "405"},
		{http.StatusForbidden, `{"error":"forbidden"}`, false, "it names no successor"},
		{http.StatusNotFound, ``, false, "it names no successor"},
	} {
		answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		successors, err := New(answering.URL).Successors(context.Background(), "ses-old")
		answering.Close()
		if err == nil || errors.Is(err, ErrUnavailable) != tc.unavailable || successors.Successors != nil || successors.Principal != "" || !strings.Contains(err.Error(), tc.reason) {
			t.Fatalf("Successors on a %d %s = %+v, %v; want an error carrying %q, ErrUnavailable %t", tc.status, tc.body, successors, err, tc.reason, tc.unavailable)
		}
	}
	if _, err := New("http://"+testport.Refused(t)).Successors(context.Background(), "ses-old"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Successors on an unreachable listener: %v, want ErrUnavailable", err)
	}
}

func TestOnlyATakeOverIsUnreachable(t *testing.T) {
	identity := sendIdentity(t)
	calls := map[string]func(*Client) error{
		"session": func(client *Client) error {
			_, err := client.Session(context.Background(), "s1")
			return err
		},
		"send": func(client *Client) error {
			_, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k"})
			return err
		},
	}
	closed := "http://" + testport.Refused(t)
	for name, call := range calls {
		err := call(New(closed, identity))
		if !errors.Is(err, ErrUnreachable) || !errors.Is(err, ErrUnavailable) ||
			!strings.HasPrefix(err.Error(), "envoy listener unavailable: ") {
			t.Errorf("%s refused: err = %v, want ErrUnreachable and ErrUnavailable with ErrUnavailable's text", name, err)
		}
	}
	for _, tc := range []struct {
		status      int
		body        string
		cutShort    bool
		unreachable bool
	}{
		{status: http.StatusServiceUnavailable, body: `{"error":"service starting"}`, unreachable: true},
		{status: http.StatusServiceUnavailable, body: `{"error":"the message bus`, cutShort: true, unreachable: true},
		{status: http.StatusBadGateway, body: ``, unreachable: true},
		{status: http.StatusGatewayTimeout, body: `{"error":"upstream timed out"}`, unreachable: true},
		{status: http.StatusRequestTimeout, body: `<html>408 Request Timeout</html>`, unreachable: true},
		{status: http.StatusRequestTimeout, body: `{"error":"request timed out"}`, unreachable: true},
		{status: http.StatusTooManyRequests, body: `<html>429 Too Many Requests</html>`, unreachable: true},
		{status: http.StatusNotImplemented, body: ``, unreachable: true},
		{status: http.StatusHTTPVersionNotSupported, body: `{"error":"HTTP version not supported"}`, unreachable: true},
		{status: 599, body: ``, unreachable: true},
		{status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`},
		{status: http.StatusUnauthorized, body: ``},
		{status: http.StatusForbidden, body: `{"error":"forbidden"}`},
		{status: http.StatusInternalServerError, body: ``},
		{status: http.StatusInternalServerError, body: `{"error":"envoy: the claim record of role legion-planner is unreadable: …"}`},
		{status: http.StatusOK, body: `{"session_id":`},
	} {
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.cutShort {
				w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+1))
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		for name, call := range calls {
			err := call(New(listener.URL, identity))
			if err == nil || errors.Is(err, ErrUnreachable) != tc.unreachable {
				t.Errorf("%s answered %d %s: err = %v, want ErrUnreachable %v", name, tc.status, tc.body, err, tc.unreachable)
			}
			if tc.unreachable && !errors.Is(err, ErrUnavailable) {
				t.Errorf("%s answered %d %s: err = %v, want it ErrUnavailable too", name, tc.status, tc.body, err)
			}
		}
		listener.Close()
	}
}

func TestNoListenerCallPrintsATokenInTheListenersURL(t *testing.T) {
	const token = "madeUpEnvoyToken0123"
	identity := sendIdentity(t)
	refused := testport.Refused(t)
	calls := map[string]func(*Client) error{
		"sessions": func(client *Client) error {
			_, err := client.Sessions(context.Background())
			return err
		},
		"session": func(client *Client) error {
			_, err := client.Session(context.Background(), "s1")
			return err
		},
		"interests": func(client *Client) error {
			_, err := client.ListInterests(context.Background(), "")
			return err
		},
		"unsubscribe": func(client *Client) error {
			_, err := client.Unsubscribe(context.Background(), "s1", []string{"notifications.issue.x"}, Asker{})
			return err
		},
		"send": func(client *Client) error {
			_, err := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k"})
			return err
		},
	}
	for form, listenerURL := range map[string]string{
		"a token as the user name": "http://" + token + "@" + refused,
		"a token in the query":     "http://" + refused + "?token=" + token,
	} {
		for name, call := range calls {
			err := call(New(listenerURL, identity))
			if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrUnreachable) {
				t.Fatalf("%s, %s: err = %v, want ErrUnavailable and ErrUnreachable", form, name, err)
			}
			if strings.Contains(err.Error(), token[:10]) {
				t.Errorf("%s, %s: err = %q, which holds part of the token", form, name, err)
			}
		}
	}
}
