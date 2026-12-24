package envoyload

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type hopTestUpstream struct {
	held    chan struct{}
	release chan struct{}

	mu        sync.Mutex
	method    string
	uri       string
	header    http.Header
	body      string
	wroteAt   time.Time
	cancelled error
}

const hopTestAnswer = `{"event_id":"hop-test"}`

func (u *hopTestUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	u.mu.Lock()
	u.method, u.uri, u.header, u.body = r.Method, r.URL.RequestURI(), r.Header.Clone(), string(body)
	u.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if u.held != nil {
		u.held <- struct{}{}
		<-u.release
	}
	u.mu.Lock()
	u.wroteAt, u.cancelled = time.Now().UTC(), r.Context().Err()
	u.mu.Unlock()
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, hopTestAnswer)
}

func newHopTest(t *testing.T, upstream *hopTestUpstream) (*answerHop, *http.Client) {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	hop, err := newAnswerHop(target, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hop.Close() })
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return hop, &http.Client{Transport: transport}
}

// The hop forwards the sender's request whole and reads the listener's whole answer before it cuts
// the sender's connection: the listener takes the method, the path and query, every header the
// sender set with its Authorization, and the body; the sender gets a transport error and no status,
// only after the listener wrote its answer; and the hop records the listener's 200 and its answer.
func TestTheAnswerHopForwardsTheWholeRequestAndCutsTheSenderAfterTheAnswer(t *testing.T) {
	t.Parallel()
	upstream := &hopTestUpstream{held: make(chan struct{}, 1), release: make(chan struct{})}
	hop, client := newHopTest(t, upstream)
	body := `{"target_session":"load-session-1","message":"fault lost_publish_answer 7 1","dedupe_key":"fault-7-1"}`
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, hop.URL()+"/v1/messages/send?trace=1", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	bearer := "Bearer " + strings.Repeat("t", 16)
	request.Header.Set("Authorization", bearer)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Load-Test", "hop")
	type sent struct {
		response *http.Response
		err      error
		failedAt time.Time
	}
	done := make(chan sent, 1)
	go func() {
		response, err := client.Do(request)
		done <- sent{response, err, time.Now().UTC()}
	}()
	testwait.Receive(t, "the listener to take the forwarded request", upstream.held)
	select {
	case early := <-done:
		close(upstream.release)
		t.Fatalf("the sender's request ended with %v before the listener answered", early.err)
	default:
	}
	close(upstream.release)
	result := testwait.Receive(t, "the sender's request through the hop to end", done)
	response, err, failedAt := result.response, result.err, result.failedAt
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("the sender got the status %d through the hop, want a transport error", response.StatusCode)
	}
	if response != nil {
		t.Fatalf("the sender got an answer beside its error %v", err)
	}
	upstream.mu.Lock()
	method, uri, header, got, wroteAt := upstream.method, upstream.uri, upstream.header, upstream.body, upstream.wroteAt
	upstream.mu.Unlock()
	if method != http.MethodPost || uri != "/v1/messages/send?trace=1" || got != body ||
		header.Get("Authorization") != bearer || header.Get("Content-Type") != "application/json" || header.Get("X-Load-Test") != "hop" {
		t.Errorf("the listener took %s %s with headers %v and body %q; want the sender's whole request", method, uri, header, got)
	}
	if err := hop.Close(); err != nil {
		t.Fatal(err)
	}
	answers := hop.Answers()
	if len(answers) != 1 {
		t.Fatalf("the hop recorded %+v, want one answer", answers)
	}
	a := answers[0]
	if a.Status != http.StatusOK || a.AnswerBytes != len(hopTestAnswer) || a.AnsweredAt == nil || a.Error != "" || a.Method != http.MethodPost || a.Path != "/v1/messages/send?trace=1" {
		t.Fatalf("the hop recorded %+v, want the listener's 200 and its whole answer", a)
	}
	if wroteAt.IsZero() || a.AnsweredAt.Before(wroteAt) || a.CutAt.Before(*a.AnsweredAt) || failedAt.Before(a.CutAt) {
		t.Errorf("the listener wrote at %v, the hop read the answer at %v and cut at %v, and the sender failed at %v; want them in that order", wroteAt, a.AnsweredAt, a.CutAt, failedAt)
	}
}

// A sender that gives up on its request cancels nothing the hop forwarded: the listener's request
// context is still live when it answers, and the hop records that answer.
func TestASenderThatGivesUpDoesNotCancelTheForwardedRequest(t *testing.T) {
	t.Parallel()
	upstream := &hopTestUpstream{held: make(chan struct{}, 1), release: make(chan struct{})}
	hop, client := newHopTest(t, upstream)
	ctx, giveUp := context.WithCancel(testwait.Context(t))
	defer giveUp()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, hop.URL()+"/v1/messages/publish", strings.NewReader(`{"topic":"notifications.role.load-role-0"}`))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		response, err := client.Do(request)
		if response != nil {
			_ = response.Body.Close()
		}
		done <- err
	}()
	select {
	case <-upstream.held:
	case <-testwait.Context(t).Done():
		t.Fatal("the listener never took the forwarded request")
	}
	giveUp()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the sender that gave up got %v, want its cancellation", err)
	}
	close(upstream.release)
	if err := hop.Close(); err != nil {
		t.Fatal(err)
	}
	upstream.mu.Lock()
	cancelled, wroteAt := upstream.cancelled, upstream.wroteAt
	upstream.mu.Unlock()
	if wroteAt.IsZero() || cancelled != nil {
		t.Fatalf("the listener answered at %v with its request context ended by %v; want an answer to a live request", wroteAt, cancelled)
	}
	answers := hop.Answers()
	if len(answers) != 1 || answers[0].Status != http.StatusOK || answers[0].AnsweredAt == nil {
		t.Fatalf("the hop recorded %+v, want the listener's 200 to the request its sender gave up on", answers)
	}
}
