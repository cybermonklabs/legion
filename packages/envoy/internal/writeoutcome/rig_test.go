package writeoutcome_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/internal/writeoutcome"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	anyValue    = -1
	ordinaryKey = "11111111-1111-4111-8111-111111111111"
	grantKey    = "6041bc1025cc00a518507a9545f61e00"
	target      = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	sendRoute   = "/v1/messages/send"
	bearer      = "fixwire-canary-bearer"
	settle      = 200 * time.Millisecond
	inPause     = 60 * time.Millisecond
)

type cancelAt int

const (
	noCancel cancelAt = iota
	cancelBefore
	cancelReached
	cancelBodyReached
	cancelBlocked
	cancelInPause
)

type outcome struct {
	done       bool
	applied    string
	code       string
	notCode    string
	status     int
	key        bool
	requests   int
	effects    int
	dials      int
	detail     []string
	raw        string
	minElapsed time.Duration
	trips      int
	silent     bool
}

func failure(applied string, status, requests int) outcome {
	return outcome{applied: applied, status: status, requests: requests, effects: anyValue, dials: anyValue, key: applied == listenerclient.AppliedUnknown}
}

func success(requests, effects int) outcome {
	return outcome{done: true, status: anyValue, requests: requests, effects: effects, dials: anyValue}
}

func silent(requests int) outcome {
	return outcome{silent: true, status: anyValue, requests: requests, effects: anyValue, dials: anyValue}
}

func (o outcome) with(change func(*outcome)) outcome {
	change(&o)
	return o
}

type connFault struct {
	conns   []int
	prefix  int
	refused bool
}

func (f connFault) applies(n int) bool { return slices.Contains(f.conns, n) }

func allConns() []int { return []int{1, 2, 3, 4, 5, 6, 7, 8} }

type listenerCase struct {
	id         string
	answers    []listenerclienttest.Answer
	fault      connFault
	key        string
	cancel     cancelAt
	roundTrip  bool
	refuseFrom int
	only2      bool
	want       outcome
}

type transportCase struct {
	name string
	new  func(testing.TB) *listenerclienttest.Server
	tls  bool
}

func transports() []transportCase {
	return []transportCase{{"L1", listenerclienttest.New, false}, {"L2", listenerclienttest.NewHTTP2, true}}
}

type canceller struct {
	cancel context.CancelFunc
	fired  atomic.Bool
}

func (c *canceller) now() {
	c.fired.Store(true)
	c.cancel()
}

func (c *canceller) after(d time.Duration) {
	go func() {
		time.Sleep(d)
		c.now()
	}()
}

type erringTransport struct{ trips atomic.Int32 }

func (e *erringTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	e.trips.Add(1)
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, errors.New("the connection broke, and how much of the request went out is not known")
}

type permitTransport struct {
	base  http.RoundTripper
	from  int32
	trips atomic.Int32
}

func (p *permitTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if p.trips.Add(1) >= p.from {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, fmt.Errorf("checking the write permit: %w", &writeoutcome.Refusal{Code: "turn_over", Status: http.StatusConflict, Err: errors.New("the turn is over")})
	}
	return p.base.RoundTrip(r)
}

func runListener(t *testing.T, tc listenerCase, tr transportCase) {
	t.Helper()
	f := tr.new(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &canceller{cancel: cancel}
	reached := make(chan struct{}, 8)
	answers := slices.Clone(tc.answers)
	if tc.cancel == cancelReached || tc.cancel == cancelBodyReached || tc.cancel == cancelInPause {
		for i := range answers {
			answers[i].Reached = reached
		}
	}
	f.Script(http.MethodPost, sendRoute, answers...)
	dial := func(n int, open func() (net.Conn, error)) (net.Conn, error) {
		if !tc.fault.applies(n) {
			return open()
		}
		if tc.fault.refused {
			return nil, listenerclienttest.ErrRefused
		}
		conn, err := open()
		if err != nil {
			return nil, err
		}
		var blocked func()
		switch tc.cancel {
		case cancelBlocked:
			blocked = c.now
		case cancelInPause:
			blocked = func() { c.after(inPause) }
		}
		return listenerclienttest.CutWrites(conn, tr.tls, tc.fault.prefix, blocked), nil
	}
	transport, dials := f.Transport(t, dial)
	transport.DisableKeepAlives = true
	var roundTripper http.RoundTripper = transport
	erring := &erringTransport{}
	permit := &permitTransport{base: transport, from: int32(tc.refuseFrom)}
	switch {
	case tc.roundTrip:
		roundTripper = erring
	case tc.refuseFrom != 0:
		roundTripper = permit
	}
	caller, err := listenerclient.NewCaller(t.Context(), listenerclient.Options{BaseURL: f.URL(), Bearer: bearer, Transport: roundTripper})
	if err != nil {
		t.Fatalf("NewCaller: %v", err)
	}
	key := tc.key
	if key == "" {
		key = ordinaryKey
	}
	switch tc.cancel {
	case cancelBefore:
		c.now()
	case cancelReached, cancelBodyReached, cancelInPause:
		go func() {
			select {
			case <-reached:
			case <-ctx.Done():
				return
			}
			switch tc.cancel {
			case cancelReached:
				c.now()
			case cancelBodyReached:
				c.after(settle)
			default:
				c.after(inPause)
			}
		}()
	}
	start := time.Now()
	result, err := caller.Send(ctx, listenerwire.SendRequest{TargetSession: target, MessageBody: listenerwire.MessageBody{Message: "m", IdempotencyKey: key}})
	elapsed := time.Since(start)
	if tc.cancel != noCancel && !c.fired.Load() {
		t.Fatalf("UNKNOWN: the call ended (%v) before the test cancelled it, so the cancel point was not reached", err)
	}
	var requests []listenerclienttest.Request
	for _, r := range f.Requests() {
		if r.Path == sendRoute {
			requests = append(requests, r)
		}
	}
	checkListener(t, tc.want, result, err, key, requests, len(f.Effects(sendRoute)), int(dials.Load()), elapsed, int(erring.trips.Load()+permit.trips.Load()))
	for _, r := range requests {
		if tr.tls && r.Proto != 2 {
			t.Errorf("a request reached the TLS listener over HTTP/%d; want HTTP/2", r.Proto)
		}
		if got := idempotencyKey(t, r.Body); got != key {
			t.Errorf("a request carried key %q; want %q", got, key)
		}
	}
}

func idempotencyKey(t *testing.T, body []byte) string {
	t.Helper()
	var sent listenerwire.SendRequest
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatalf("request body %q: %v", body, err)
	}
	return sent.IdempotencyKey
}

func checkListener(t *testing.T, want outcome, result listenerclient.Result[listenerwire.SendResponse], err error, key string, requests []listenerclienttest.Request, effects, dials int, elapsed time.Duration, trips int) {
	t.Helper()
	switch {
	case want.silent:
		t.Logf("SILENT row: the call gave %v", err)
	case want.done:
		if err != nil {
			t.Errorf("call = %v; want it done", err)
		}
	default:
		var e *listenerclient.Error
		if !errors.As(err, &e) {
			t.Fatalf("call = %v (%T); want a *listenerclient.Error", err, err)
		}
		if want.applied != "" && e.Applied != want.applied {
			t.Errorf("applied %q (code %s, status %d, detail %q); want %q", e.Applied, e.Code, e.Status, e.Detail, want.applied)
		}
		if want.code != "" && e.Code != want.code {
			t.Errorf("code %q; want %q", e.Code, want.code)
		}
		if want.notCode != "" && e.Code == want.notCode {
			t.Errorf("code %q came from the body; want a code of the client's", e.Code)
		}
		if want.status != anyValue && e.Status != want.status {
			t.Errorf("status %d (code %s, applied %s); want %d", e.Status, e.Code, e.Applied, want.status)
		}
		if want.key && e.IdempotencyKey != key {
			t.Errorf("the problem names key %q; want %q", e.IdempotencyKey, key)
		}
		for _, part := range want.detail {
			if !strings.Contains(e.Detail, part) {
				t.Errorf("detail %q; want it to hold %q", e.Detail, part)
			}
		}
		if strings.Contains(e.Error(), bearer) {
			t.Errorf("the problem %q holds the bearer", e.Error())
		}
	}
	if want.raw != "" && string(result.Raw) != want.raw {
		t.Errorf("raw answer %q; want %q", result.Raw, want.raw)
	}
	if want.requests != anyValue && len(requests) != want.requests {
		t.Errorf("%d requests reached the listener; want %d", len(requests), want.requests)
	}
	if want.effects != anyValue && effects != want.effects {
		t.Errorf("%d messages stored; want %d", effects, want.effects)
	}
	if want.dials != anyValue && dials != want.dials {
		t.Errorf("%d connections tried; want %d", dials, want.dials)
	}
	if want.minElapsed != 0 && elapsed < want.minElapsed {
		t.Errorf("the call took %v; want at least %v (the pause between attempts)", elapsed, want.minElapsed)
	}
	if want.trips != 0 && trips != want.trips {
		t.Errorf("%d round trips; want %d", trips, want.trips)
	}
}

type socketCase struct {
	id       string
	session  []agentsockettest.Answer
	route    string
	answers  []agentsockettest.Answer
	refuse   func(int) bool
	noSocket bool
	bound    time.Duration
	cancel   cancelAt
	want     socketOutcome
}

type socketOutcome struct {
	done           bool
	applied        string
	code           string
	notCode        string
	status         int
	posts          int
	effects        int
	dials          int
	invalidSession bool
}

func sfail(applied string, status, posts int) socketOutcome {
	return socketOutcome{applied: applied, status: status, posts: posts, effects: anyValue, dials: anyValue}
}

func sdone(posts int) socketOutcome {
	return socketOutcome{done: true, status: anyValue, posts: posts, effects: posts, dials: anyValue}
}

func (o socketOutcome) with(change func(*socketOutcome)) socketOutcome {
	change(&o)
	return o
}

func sessionA() agentsockettest.Answer { return agentsockettest.Session(agentsessiontest.SessionA, "") }

func localCall(ctx context.Context, c *agentsocket.Client, route string) error {
	var err error
	switch route {
	case "/unsubscribe":
		_, err = c.Unsubscribe(ctx, nil)
	case "/role":
		_, err = c.Role(ctx, "infra-lead")
	default:
		_, err = c.Subscribe(ctx, []string{"notifications.team.infra.all"})
	}
	return err
}

func runSocket(t *testing.T, tc socketCase) {
	t.Helper()
	route := tc.route
	if route == "" {
		route = "/subscribe"
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &canceller{cancel: cancel}
	reached := make(chan struct{}, 8)
	var path string
	var f *agentsockettest.Server
	if tc.noSocket {
		path = agentsockettest.RefusedPath(t)
	} else {
		f = agentsockettest.New(t)
		path = f.Path
		sessions := tc.session
		if sessions == nil {
			sessions = []agentsockettest.Answer{sessionA()}
		}
		answers := slices.Clone(tc.answers)
		if tc.cancel != noCancel {
			for i := range sessions {
				sessions[i].Reached = reached
			}
			for i := range answers {
				answers[i].Reached = reached
			}
		}
		f.Script(http.MethodGet, "/session", sessions...)
		f.Script(http.MethodPost, route, answers...)
		if tc.refuse != nil {
			f.RefuseDials(tc.refuse)
		}
	}
	bound := tc.bound
	if bound == 0 {
		bound = 2 * time.Second
	}
	switch tc.cancel {
	case cancelBefore:
		c.now()
	case cancelReached, cancelBodyReached:
		go func() {
			select {
			case <-reached:
			case <-ctx.Done():
				return
			}
			if tc.cancel == cancelReached {
				c.now()
			} else {
				c.after(settle)
			}
		}()
	}
	err := localCall(ctx, agentsocket.New(agentsocket.Options{Path: path, Timeout: bound}), route)
	if tc.cancel != noCancel && !c.fired.Load() {
		t.Fatalf("UNKNOWN: the call ended (%v) before the test cancelled it, so the cancel point was not reached", err)
	}
	checkSocket(t, tc.want, err)
	if f == nil {
		return
	}
	posts := 0
	for _, r := range f.Requests() {
		if r.Method == http.MethodPost {
			posts++
		}
	}
	if tc.want.posts != anyValue && posts != tc.want.posts {
		t.Errorf("%d POST requests reached the socket; want %d", posts, tc.want.posts)
	}
	if tc.want.effects != anyValue && len(f.Effects()) != tc.want.effects {
		t.Errorf("%d writes applied; want %d", len(f.Effects()), tc.want.effects)
	}
	if tc.want.dials != anyValue && f.Dials() != tc.want.dials {
		t.Errorf("%d connections; want %d", f.Dials(), tc.want.dials)
	}
}

func checkSocket(t *testing.T, want socketOutcome, err error) {
	t.Helper()
	if want.done {
		if err != nil {
			t.Errorf("call = %v; want it done", err)
		}
		return
	}
	if want.invalidSession {
		var e *agentsocket.Error
		if !errors.Is(err, agentsession.ErrInvalidSocketSession) || errors.As(err, &e) {
			t.Errorf("call = %v (%T); want an error that wraps agentsession.ErrInvalidSocketSession and is no *agentsocket.Error", err, err)
		}
		return
	}
	var e *agentsocket.Error
	if !errors.As(err, &e) {
		t.Fatalf("call = %v (%T); want an *agentsocket.Error", err, err)
	}
	if want.applied != "" && e.Applied != want.applied {
		t.Errorf("applied %q (code %s, status %d, detail %q); want %q", e.Applied, e.Code, e.Status, e.Detail, want.applied)
	}
	if want.code != "" && e.Code != want.code {
		t.Errorf("code %q (detail %q); want %q", e.Code, e.Detail, want.code)
	}
	if want.notCode != "" && e.Code == want.notCode {
		t.Errorf("code %q came from the body; want a code of the client's", e.Code)
	}
	if want.status != anyValue && e.Status != want.status {
		t.Errorf("status %d (code %s); want %d", e.Status, e.Code, want.status)
	}
}
