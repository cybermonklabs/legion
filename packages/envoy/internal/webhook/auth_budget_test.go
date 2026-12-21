package webhook

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/metrics"
)

// route is one webhook route under test: its handler over a publisher and a budget, and how it
// sends a delivery of body signed with secret, or unsigned when secret is empty.
type route struct {
	name    string
	handler func(secret string, publisher Publisher, bodies *bodybudget.BodyBudget, opts ...HandlerOption) http.Handler
	request func(secret string, body io.Reader, size int) *http.Request
	// event is a body the route publishes once its signature checks.
	event []byte
}

// routes are the two webhook routes, each signing as its sender does.
var routes = []route{
	{
		name: "slack",
		handler: func(secret string, publisher Publisher, bodies *bodybudget.BodyBudget, opts ...HandlerOption) http.Handler {
			return SlackHandler(secret, publisher, bodies, opts...)
		},
		request: func(secret string, body io.Reader, size int) *http.Request {
			data, signed := readSigned(body, secret != "")
			req := httptest.NewRequest(http.MethodPost, "/webhook/slack", body)
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			if signed {
				req.Header.Set("X-Slack-Signature", slackSign(secret, ts, data))
				req.Body = io.NopCloser(bytes.NewReader(data))
			}
			req.ContentLength = int64(size)
			return req
		},
		event: []byte(`{"type":"event_callback","event_id":"Ev-budget","team_id":"T01234567",` +
			`"event":{"type":"message","channel":"C01234567","user":"U01234567","text":"hello","ts":"1700000000.000100"}}`),
	},
	{
		name: "github",
		handler: func(secret string, publisher Publisher, bodies *bodybudget.BodyBudget, _ ...HandlerOption) http.Handler {
			return GitHubHandler(secret, "@legion", "", publisher, &mockRecorder{}, bodies)
		},
		request: func(secret string, body io.Reader, size int) *http.Request {
			data, signed := readSigned(body, secret != "")
			req := httptest.NewRequest(http.MethodPost, "/webhook/github", body)
			req.Header.Set("X-GitHub-Delivery", "d-budget")
			req.Header.Set("X-GitHub-Event", "push")
			if signed {
				req.Header.Set("X-Hub-Signature-256", githubSign(secret, data))
				req.Body = io.NopCloser(bytes.NewReader(data))
			}
			req.ContentLength = int64(size)
			return req
		},
		event: []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("a", 40) +
			`","repository":{"name":"legion","owner":{"login":"sjawhar"},"full_name":"sjawhar/legion"}}`),
	},
}

// readSigned reads body whole when the request is to be signed, since a signature covers the
// bytes; an unsigned request keeps body as it is, a reader that may stall or fail.
func readSigned(body io.Reader, sign bool) ([]byte, bool) {
	if !sign {
		return nil, false
	}
	data, _ := io.ReadAll(body)
	return data, true
}

// routeNamed is the route under test called name.
func routeNamed(t *testing.T, name string) route {
	t.Helper()
	for _, r := range routes {
		if r.name == name {
			return r
		}
	}
	t.Fatalf("no route %q", name)
	return route{}
}

// A route built with no secret has nothing to check a signature against, so it refuses every
// delivery 401 before it parses a byte, however the delivery is signed: a body that is not JSON
// gets the 401, never the 400 its JSON decode would answer. The listener never builds such a route,
// since its start refuses a route with no secret (LoadWebhookConfig), and this holds what each
// handler does if one is built anyway. The control rows build the route with a secret and sign the
// same body with it, which reaches the decode and is refused there, so the 401 says the signature
// check came first.
func TestARouteBuiltWithNoSecretRefusesEveryBodyUnparsed(t *testing.T) {
	notJSON := []byte("this is not JSON {")
	for _, r := range routes {
		for _, tc := range []struct {
			name, secret, signedWith string
			want                     int
		}{
			{name: "no secret, unsigned", want: http.StatusUnauthorized},
			{name: "no secret, signed with the empty key", signedWith: "", want: http.StatusUnauthorized},
			{name: "no secret, signed with some key", signedWith: "some-key", want: http.StatusUnauthorized},
			{name: "control: a secret, signed with it", secret: "s", signedWith: "s", want: http.StatusBadRequest},
		} {
			t.Run(r.name+", "+tc.name, func(t *testing.T) {
				pub := &mockPublisher{}
				req := r.request(tc.signedWith, bytes.NewReader(notJSON), len(notJSON))
				if tc.name == "no secret, signed with the empty key" {
					signEmpty(r.name, req, notJSON)
				}
				rr := httptest.NewRecorder()
				r.handler(tc.secret, pub, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)).ServeHTTP(rr, req)
				t.Logf("answered %d %q", rr.Code, strings.TrimSpace(rr.Body.String()))
				if rr.Code != tc.want || len(pub.published) != 0 {
					t.Fatalf("status %d %q, published %d; want %d and nothing published", rr.Code, strings.TrimSpace(rr.Body.String()), len(pub.published), tc.want)
				}
			})
		}
	}
}

// signEmpty signs req's body with the empty key, as route name's sender would with no secret.
func signEmpty(name string, req *http.Request, body []byte) {
	switch name {
	case "slack":
		req.Header.Set("X-Slack-Signature", slackSign("", req.Header.Get("X-Slack-Request-Timestamp"), body))
	case "github":
		req.Header.Set("X-Hub-Signature-256", githubSign("", body))
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
}

// Slack bodies draw from the one budget GitHub bodies draw from, on the terms
// TestGitHubHandlerServesADeliveryBehindSlowSenders holds the GitHub route to: a body is charged as
// it arrives, at most twice what it has sent, and given back when its handler returns. Here three
// trickling GitHub senders and one that sent only headers hold their part of the budget when a
// Slack event arrives on a slow link, pausing after 4 KiB: it adds twice what it sent to the same
// budget, is served once it resumes, gives its part back, and a signed GitHub push is still served
// at once. It runs in a testing/synctest bubble, as the budget tests with a sender that stops do
// (TestGitHubHandlerBoundsTheBodyBytesItHoldsInABurst says why): the budget is read once every
// request has done all it can, and the Slack event's answer budget and the push's 5 s pass only
// while nothing in the bubble can go on.
func TestSlackBodiesDrawFromTheBudgetGitHubBodiesDo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			secret = "s"
			sent   = 4096
		)
		bodies := bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil)
		pub := &mockPublisher{}
		github := GitHubHandler(secret, "@legion", "", pub, &mockRecorder{}, bodies)
		stall := make(chan struct{})
		var senders []*testBody
		for _, n := range []int{sent, sent, sent, 0} {
			senders = append(senders, &testBody{remaining: githubMaxBody, stallAfter: n, stall: stall})
		}
		_, done := serveUnsigned(github, senders)
		defer func() {
			close(stall)
			<-done
		}()
		const trickling = 3 * 2 * sent
		requireBudget(t, bodies, trickling, false)

		// The Slack event, padded so that it pauses with more of it still to come. The copy keeps the
		// route's own event as it is.
		slack := routeNamed(t, "slack")
		resume := make(chan struct{})
		resumeSlack := sync.OnceFunc(func() { close(resume) })
		body := append(bytes.Clone(bytes.TrimSuffix(slack.event, []byte("}"))), []byte(`,"pad":"`+strings.Repeat("p", 3*sent)+`"}`)...)
		req := slack.request(secret, bytes.NewReader(body), len(body))
		req.Body = io.NopCloser(&pausedBody{data: body, pauseAt: sent, resume: resume})
		rr := httptest.NewRecorder()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			slack.handler(secret, pub, bodies).ServeHTTP(rr, req)
		}()
		// A check that fails below still lets the event finish, or the bubble ends with it blocked.
		defer func() {
			resumeSlack()
			<-answered
		}()
		// The Slack event has read up to its pause and charged its next buffer.
		synctest.Wait()
		held := int64(trickling + 2*sent)
		requireBudget(t, bodies, held, false)
		t.Logf("a slack body paused after %d bytes: the budget holds %d bytes", sent, held)
		resumeSlack()
		<-answered
		if rr.Code != http.StatusOK {
			t.Fatalf("the Slack event: status %d %q, want 200", rr.Code, strings.TrimSpace(rr.Body.String()))
		}
		requireBudget(t, bodies, trickling, false)
		pub.mu.Lock()
		published := len(pub.published)
		pub.mu.Unlock()
		if published != 1 {
			t.Fatalf("published %d envelopes, want the Slack event's", published)
		}
		requireServedPushes(t, github, secret, "three trickling senders, one that sent only headers and a served event", 1)
	})
}

// A delivery whose body does not fit the budget waits its route's room wait for room, and is then
// answered 503 with Retry-After, having published nothing, and the budget counts the refusal by
// route. Here an unsigned GitHub sender has sent twice a 64 KiB budget and stalled, holding the
// budget past its limit, and a signed delivery to each route is refused. The room waits are
// shortened, and only a room wait answers 503 (bodybudget.ErrNoRoom), so the 503 itself says the room wait
// ended the wait. Each request carries a 5 s deadline, so a wait for room that nothing bounds ends
// in a failed status rather than a hung test. A delivery that waits while the holder finishes gets
// the room and is served.
//
// It runs in a testing/synctest bubble, so a room wait runs out only while nothing in the bubble
// can go on, and the last delivery is shown to be waiting for room before the holder finishes.
// A bubble's t runs no subtest, so the routes are one loop whose failures name the route.
func TestADeliveryThatFindsNoRoomIsAnswered503AfterItsRoomWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const (
			secret = "s"
			budget = 64 << 10
		)
		const roomWait = 50 * time.Millisecond
		oldGitHubWait := githubRoomWait
		githubRoomWait = roomWait
		t.Cleanup(func() { githubRoomWait = oldGitHubWait })
		opts := []HandlerOption{WithSlackRoomWait(roomWait)}
		refusedCount := metrics.New()
		bodies := bodybudget.NewBodyBudget(budget, refusedCount.NewCounter("refused", "test"))
		pub := &mockPublisher{}
		stall := make(chan struct{})
		stallOnce := sync.OnceFunc(func() { close(stall) })
		holder := GitHubHandler(secret, "@legion", "", pub, &mockRecorder{}, bodies)
		codes, done := serveUnsigned(holder, []*testBody{{remaining: githubMaxBody, stallAfter: 2 * budget, stall: stall}})
		// A check that fails below still lets the holder end, and waits for it: a goroutine left
		// blocked when the bubble's root ends panics the whole test binary.
		defer func() {
			stallOnce()
			<-done
		}()
		requireBudget(t, bodies, 4*budget, true)

		for _, r := range routes {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			req := r.request(secret, bytes.NewReader(r.event), len(r.event)).WithContext(ctx)
			rr := httptest.NewRecorder()
			r.handler(secret, pub, bodies, opts...).ServeHTTP(rr, req)
			cancel()
			t.Logf("%s: answered %d %q, Retry-After %q", r.name, rr.Code, strings.TrimSpace(rr.Body.String()), rr.Header().Get("Retry-After"))
			if rr.Code != http.StatusServiceUnavailable || rr.Header().Get("Retry-After") != "1" {
				t.Fatalf("%s: status %d, Retry-After %q; want 503 with Retry-After 1", r.name, rr.Code, rr.Header().Get("Retry-After"))
			}
		}
		pub.mu.Lock()
		refused := len(pub.published)
		pub.mu.Unlock()
		if refused != 0 {
			t.Fatalf("published %d envelopes from refused deliveries, want none", refused)
		}
		scrape := httptest.NewRecorder()
		refusedCount.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, path := range []string{"/webhook/slack", "/webhook/github"} {
			if want := `refused{path="` + path + `"} 1`; !strings.Contains(scrape.Body.String(), want) {
				t.Fatalf("the refusal counter reads\n%s\nwant a line %s", scrape.Body.String(), want)
			}
		}

		// The waiting delivery gets a room wait long enough to outlast the holder's end.
		githubRoomWait = 10 * time.Second
		github := routeNamed(t, "github")
		req := github.request(secret, bytes.NewReader(github.event), len(github.event))
		rr := httptest.NewRecorder()
		answered := make(chan struct{})
		go func() {
			github.handler(secret, pub, bodies).ServeHTTP(rr, req)
			close(answered)
		}()
		defer func() {
			stallOnce()
			<-answered
		}()
		// The delivery has read its body and waits for room: it is unanswered, and the holder still
		// holds the budget and the right.
		synctest.Wait()
		select {
		case <-answered:
			t.Fatalf("the delivery was answered %d before the holder finished, want it waiting for room", rr.Code)
		default:
		}
		requireBudget(t, bodies, 4*budget, true)
		stallOnce()
		<-answered
		<-done
		t.Logf("the delivery waiting while the holder finished answered %d; the holder answered %d", rr.Code, codes[0])
		if rr.Code != http.StatusOK {
			t.Fatalf("status %d %q, want 200 once the holder finished", rr.Code, strings.TrimSpace(rr.Body.String()))
		}
		requireBudget(t, bodies, 0, false)
	})
}

// A delivery that ends before its handler publishes anything gives back everything its body
// charged, so the room it held goes to the next delivery and is not lost to the budget for good.
// Each row's body goes past a 16 KiB budget before it ends, so the budget held it (Stats), and
// the budget holds nothing once the handler has returned.
func TestADeliveryThatEndsEarlyGivesBackWhatItCharged(t *testing.T) {
	const budget = 16 << 10
	failed := make(chan struct{})
	close(failed)
	for _, r := range routes {
		for _, tc := range []struct {
			name string
			req  func() *http.Request
			want int
		}{
			{
				name: "a wrong signature",
				req: func() *http.Request {
					body := bytes.Repeat([]byte("x"), 4*budget)
					req := r.request("other-secret", bytes.NewReader(body), len(body))
					return req
				},
				want: http.StatusUnauthorized,
			},
			{
				name: "a body cut short",
				req: func() *http.Request {
					return r.request("", &testBody{remaining: 4 * budget, stallAfter: 2 * budget, stall: failed}, 4*budget)
				},
				want: http.StatusBadRequest,
			},
			{
				name: "an undeclared body over the route's cap",
				req: func() *http.Request {
					req := r.request("", &testBody{remaining: githubMaxBody + 1, stallAfter: -1}, 0)
					req.ContentLength = -1
					return req
				},
				want: http.StatusRequestEntityTooLarge,
			},
		} {
			t.Run(r.name+", "+tc.name, func(t *testing.T) {
				bodies := bodybudget.NewBodyBudget(budget, nil)
				rr := httptest.NewRecorder()
				r.handler("s", &mockPublisher{}, bodies).ServeHTTP(rr, tc.req())
				held, most, taken := bodies.Stats()
				t.Logf("answered %d %q; held at most %d bytes, now %d", rr.Code, strings.TrimSpace(rr.Body.String()), most, held)
				if rr.Code != tc.want {
					t.Fatalf("status %d, want %d", rr.Code, tc.want)
				}
				if most <= budget {
					t.Fatalf("the body charged at most %d bytes, want past the %d-byte budget, or this row tests no release", most, budget)
				}
				if held != 0 || taken {
					t.Fatalf("after the handler returned the budget holds %d bytes with the right to go past it taken %t, want nothing", held, taken)
				}
			})
		}
	}
}
