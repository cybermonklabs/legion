//go:build unix

package sweep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two operations of an App's webhook deliveries INFRA-8403's operation set admits for the
// App's profile entry, and the code and words of the refusal Cipher's proxy answers any other
// request carrying the App's token with (internal/cipher/proxy, bound.go's APP_TOKEN_REFUSED).
var redeliveryPath = regexp.MustCompile(`^/app/hook/deliveries/([0-9]+)/attempts$`)

const (
	listPath         = "/app/hook/deliveries"
	appTokenRefused  = "APP_TOKEN_REFUSED"
	appTokenRefusal  = "the App's JSON Web Token goes into GET and HEAD under /app on api.github.com alone"
	cipherCodeHeader = "Cipher-Proxy-Code"
)

// proxyCall is one call the stand-in transport heard: its method and path, whether it admitted it,
// when on the rig's clock, and whether the call's context ended while the stand-in held it.
type proxyCall struct {
	Method, Path, URL string
	Admitted          bool
	At                time.Time
	Canceled          bool
}

// String is the call as "<method> <path>".
func (c proxyCall) String() string { return c.Method + " " + c.Path }

// standIn is the stand-in for Cipher's proxy under the App's profile entry, as INFRA-8403's
// operation set will be: it admits GitHub's two delivery operations of an App's webhook alone,
// GET /app/hook/deliveries and POST /app/hook/deliveries/<id>/attempts, carries each to the fake
// GitHub, refuses every other request 403 APP_TOKEN_REFUSED, reaching no service, as the proxy
// refuses a request its App token may not go into, and records each call it admits or refuses,
// the POST included. refuseRedelivery, where set, refuses a redelivery 403 APP_TOKEN_REFUSED, as
// the rig's real proxy does at this head (bound.go puts the App's token only into GET and HEAD
// under /app). holdRedelivery, where set, holds each redelivery until it is closed or the call's
// context ends, which the record notes.
type standIn struct {
	next             http.RoundTripper
	clock            clock.Clock
	mu               sync.Mutex
	calls            []proxyCall
	refuseRedelivery func(id string) bool
	holdRedelivery   chan struct{}
	held             chan struct{}
}

func newStandIn(next http.RoundTripper, c clock.Clock) *standIn {
	return &standIn{next: next, clock: c, held: make(chan struct{}, 16)}
}

func (s *standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	id, redelivery := redeliveryID(r)
	admitted := redelivery || (r.Method == http.MethodGet && r.URL.Path == listPath && r.URL.RawPath == "")
	s.mu.Lock()
	at := len(s.calls)
	s.calls = append(s.calls, proxyCall{Method: r.Method, Path: r.URL.Path, URL: r.URL.String(), Admitted: admitted, At: s.clock.Now()})
	refuse, hold := s.refuseRedelivery, s.holdRedelivery
	s.mu.Unlock()
	if !admitted || (redelivery && refuse != nil && refuse(id)) {
		return proxyRefusal(r), nil
	}
	if redelivery && hold != nil {
		s.held <- struct{}{}
		select {
		case <-hold:
		case <-r.Context().Done():
			s.mu.Lock()
			s.calls[at].Canceled = true
			s.mu.Unlock()
			return nil, r.Context().Err()
		}
	}
	return s.next.RoundTrip(r)
}

// redeliveryID is the delivery id of a redelivery request, and whether r is one.
func redeliveryID(r *http.Request) (string, bool) {
	if r.Method != http.MethodPost || r.URL.RawPath != "" {
		return "", false
	}
	match := redeliveryPath.FindStringSubmatch(r.URL.Path)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// proxyRefusal is the proxy's own 403 APP_TOKEN_REFUSED, written before any byte of r left it.
func proxyRefusal(r *http.Request) *http.Response {
	body := "airlock: " + appTokenRefusal + " (answer standin)\n"
	header := http.Header{}
	header.Set("Content-Type", "text/plain; charset=utf-8")
	header.Set(cipherCodeHeader, appTokenRefused)
	header.Set("Cipher-Proxy-Forwarded", "false")
	return &http.Response{
		Status: "403 Forbidden", StatusCode: http.StatusForbidden, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: header, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r,
	}
}

// Calls is each call the stand-in heard, in order.
func (s *standIn) Calls() []proxyCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// Redeliveries is each redelivery request the stand-in heard, admitted or refused.
func (s *standIn) Redeliveries() []proxyCall {
	var posts []proxyCall
	for _, call := range s.Calls() {
		if call.Method == http.MethodPost {
			posts = append(posts, call)
		}
	}
	return posts
}

// logAttempt is one attempt of a hook's delivery log, as GET /app/hook/deliveries lists it.
type logAttempt struct {
	ID           int64     `json:"id"`
	GUID         string    `json:"guid"`
	DeliveredAt  time.Time `json:"delivered_at"`
	Redelivery   bool      `json:"redelivery"`
	Duration     float64   `json:"duration"`
	Status       string    `json:"status"`
	StatusCode   int       `json:"status_code"`
	Event        string    `json:"event"`
	Action       *string   `json:"action"`
	RepositoryID int64     `json:"repository_id"`
}

// hookLog is a fake GitHub of one App webhook's delivery log, as GitHub's REST API serves it: the
// list, newest first, pageSize attempts a page, each page but the last with a Link to the next by
// its cursor, and only the attempts within GitHub's 3-day keep of the rig's clock; and a
// redelivery request, answered 202 and recorded as a new attempt under the delivery's GUID whose
// status deliver answers, or 404 for an attempt the log does not hold. answer, where set, sees each
// request first and answers it in GitHub's place where it answers true, a rate limit for one.
type hookLog struct {
	t        *testing.T
	server   *httptest.Server
	clock    clock.Clock
	pageSize int
	deliver  func(guid, event string) int
	mu       sync.Mutex
	attempts []logAttempt
	answer   func(w http.ResponseWriter, r *http.Request) bool
}

// newHookLog is a delivery log that delivers to deliver, three attempts a page.
func newHookLog(t *testing.T, c clock.Clock, deliver func(guid, event string) int) *hookLog {
	t.Helper()
	log := &hookLog{t: t, clock: c, pageSize: 3, deliver: deliver}
	log.server = githubtest.Serve(t, githubtest.Spec{Handle: log.serve})
	return log
}

// send has GitHub send the delivery guid of event, a redelivery or the first attempt, and records
// the attempt with the status deliver answered.
func (l *hookLog) send(guid, event string, redelivery bool) logAttempt {
	status := l.deliver(guid, event)
	text := "OK"
	if status < 200 || status > 299 {
		text = fmt.Sprintf("Invalid HTTP Response: %d", status)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	attempt := logAttempt{
		ID: int64(7000 + len(l.attempts)), GUID: guid, DeliveredAt: l.clock.Now().UTC(), Redelivery: redelivery,
		Duration: 0.1, Status: text, StatusCode: status, Event: event, RepositoryID: 456,
	}
	l.attempts = append(l.attempts, attempt)
	return attempt
}

// Attempts is each attempt of guid, oldest first.
func (l *hookLog) Attempts(guid string) []logAttempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	var of []logAttempt
	for _, attempt := range l.attempts {
		if attempt.GUID == guid {
			of = append(of, attempt)
		}
	}
	return of
}

func (l *hookLog) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	answer := l.answer
	l.mu.Unlock()
	if answer != nil && answer(w, r) {
		return
	}
	id, redelivery := redeliveryID(r)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == listPath:
		l.page(w, r)
	case redelivery:
		l.redeliver(w, id)
	default:
		githubtest.Unexpected(l.t, w, r)
	}
}

// page answers a page of the list, newest first, from the offset its cursor names.
func (l *hookLog) page(w http.ResponseWriter, r *http.Request) {
	size := l.pageSize
	if asked, err := strconv.Atoi(r.URL.Query().Get("per_page")); err == nil && asked < size {
		size = asked
	}
	offset, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Query().Get("cursor"), "c"))
	kept := l.clock.Now().Add(-sweep.Keep)
	l.mu.Lock()
	var listed []logAttempt
	for i := len(l.attempts) - 1; i >= 0; i-- {
		if !l.attempts[i].DeliveredAt.Before(kept) {
			listed = append(listed, l.attempts[i])
		}
	}
	l.mu.Unlock()
	offset = min(offset, len(listed))
	end := min(offset+size, len(listed))
	if end < len(listed) {
		w.Header().Set("Link", fmt.Sprintf(`<%s%s?per_page=%d&cursor=c%d>; rel="next"`, l.server.URL, listPath, size, end))
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(nonNilAttempts(listed[offset:end])); err != nil {
		l.t.Errorf("answer a page of the delivery log: %v", err)
	}
}

func nonNilAttempts(attempts []logAttempt) []logAttempt {
	if attempts == nil {
		return []logAttempt{}
	}
	return attempts
}

// redeliver sends the delivery of the attempt id again, as a new attempt, and answers 202; an id
// the log does not hold is GitHub's 404.
func (l *hookLog) redeliver(w http.ResponseWriter, id string) {
	l.mu.Lock()
	var found *logAttempt
	for i := range l.attempts {
		if strconv.FormatInt(l.attempts[i].ID, 10) == id {
			found = &l.attempts[i]
		}
	}
	var of logAttempt
	if found != nil {
		of = *found
	}
	l.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if found == nil {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/apps/webhooks#redeliver-a-delivery-for-an-app-webhook","status":"404"}`)
		return
	}
	l.send(of.GUID, of.Event, true)
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, `{}`)
}

// unreachable is a deliver of a receiver GitHub cannot reach, which GitHub records as a 502.
func unreachable(string, string) int { return http.StatusBadGateway }

// toReceiver is a deliver that sends each delivery of hook to the receiver to, its body body,
// signed and headed as GitHub sends an App's delivery, and answers the receiver's status.
func toReceiver(t *testing.T, to *intaketest.Receiver, hook hooks.Hook, body []byte) func(guid, event string) int {
	return func(guid, event string) int {
		return intaketest.Send(t, intaketest.GitHubRequest(t, to.URL(t, delivery.GitHub), event, guid, body, proctest.GitHubHeaders(hook)))
	}
}

// passOutcome is what a pass answered.
type passOutcome struct {
	report sweep.Report
	err    error
}

// passAtPace is one pass of s, which must not fail, with the rig's clock moved by
// sweep.RedeliveryPace each time the sweep waits that long before its next redelivery request,
// as the clock would move while it waits.
func (r *sweepRig) passAtPace(t *testing.T, s *sweep.Sweeper) sweep.Report {
	t.Helper()
	outcome := r.passMoving(t, s)
	require.NoError(t, outcome.err, "a pass of the sweep")
	return outcome.report
}

// passMoving is passAtPace's pass, whatever it answered.
func (r *sweepRig) passMoving(t *testing.T, s *sweep.Sweeper) passOutcome {
	return r.passMovingContext(t, s, t.Context())
}

func (r *sweepRig) passMovingContext(t *testing.T, s *sweep.Sweeper, ctx context.Context) passOutcome {
	t.Helper()
	done := make(chan passOutcome, 1)
	go func() {
		report, err := s.Pass(ctx)
		done <- passOutcome{report: report, err: err}
	}()
	for {
		ended := testwait.Until(t, "the pass to end or to wait for its next redelivery request", func() (*passOutcome, bool) {
			select {
			case outcome := <-done:
				return &outcome, true
			default:
			}
			return nil, slices.Contains(r.clock.Armed(), r.clock.Now().Add(sweep.RedeliveryPace))
		})
		if ended != nil {
			return *ended
		}
		r.clock.Advance(sweep.RedeliveryPace)
	}
}
