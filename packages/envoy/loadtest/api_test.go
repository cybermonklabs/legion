package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

type apiTestTransport func(*http.Request) (*http.Response, error)

func (fn apiTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func refusedTestDial() *api {
	return &api{base: "http://dispatch.example", client: &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
		},
	}}}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestConnFailureOfClassifiesByWhetherTheRequestGotAConnection(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: &os.SyscallError{Syscall: "read", Err: syscall.ECONNRESET}}
	dialTimeout := &net.OpError{Op: "dial", Net: "tcp", Err: timeoutErr{}}
	clientTimeout := fmt.Errorf("Get \"http://x\": %w", context.DeadlineExceeded)
	readTimeout := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ETIMEDOUT)}
	wrappedReadTimeout := &url.Error{Op: "Get", URL: "http://x", Err: fmt.Errorf("readLoopPeekFailLocked: %w", readTimeout)}
	for _, c := range []struct {
		name            string
		err, connectErr error
		gotConn         bool
		want            string
	}{
		{"refused dial", refused, refused, false, connectRefused},
		{"dial timeout from ConnectDone", fmt.Errorf("wrapped: %w", errors.New("dial failed")), dialTimeout, false, connectTimeout},
		{"client timeout waiting for a connection", clientTimeout, nil, false, connectTimeout},
		{"reset before a connection", reset, nil, false, connReset},
		{"reset on the connection", reset, nil, true, connReset},
		{"EOF on the connection", io.EOF, nil, true, connReset},
		{"unexpected EOF on the connection", io.ErrUnexpectedEOF, nil, true, connReset},
		{"client timeout waiting for the response", clientTimeout, nil, true, responseTimeout},
		{"net timeout reading the response", timeoutErr{}, nil, true, responseTimeout},
		{"read timeout wrapped by the transport's read loop", wrappedReadTimeout, nil, true, responseTimeout},
	} {
		if got := connFailureOf(c.err, c.connectErr, c.gotConn); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestCallReadsTheRefusalCodeAndClassifiesConnectionFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/overloaded":
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"code":"OVERLOADED","message":"the server is at its admission limit"}`)
		case "/busy":
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"code":"DATABASE_BUSY"}`)
		case "/plain":
			http.Error(w, "nope", http.StatusInternalServerError)
		case "/reset":
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.(*net.TCPConn).SetLinger(0)
				_ = conn.Close()
			}
		default:
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "token", 4)
	ctx := t.Context()

	if res := a.call(ctx, "GET", "/overloaded", who{}, nil); res.status != 429 || res.code != "OVERLOADED" || res.connFailure != "" {
		t.Errorf("429: status %d code %q failure %q; want 429 OVERLOADED", res.status, res.code, res.connFailure)
	}
	if res := a.call(ctx, "GET", "/busy", who{}, nil); res.code != "DATABASE_BUSY" {
		t.Errorf("503: code %q, want DATABASE_BUSY", res.code)
	}
	if res := a.call(ctx, "GET", "/plain", who{}, nil); res.status != 500 || res.code != "" {
		t.Errorf("a 500 with a text body: status %d code %q, want 500 and no code", res.status, res.code)
	}
	if res := a.call(ctx, "GET", "/ok", who{}, nil); !res.ok() || res.code != "" || res.connFailure != "" {
		t.Errorf("200: %+v, want ok with no code or failure", res)
	}
	if res := a.call(ctx, "GET", "/reset", who{}, nil); res.err == nil || res.connFailure != connReset {
		t.Errorf("a reset connection: err %v failure %q, want %q", res.err, res.connFailure, connReset)
	}
	t.Run("timeout after receiving a connection", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
				httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
				<-r.Context().Done()
				return nil, r.Context().Err()
			})}}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			res := client.call(ctx, "GET", "/", who{}, nil)
			if !errors.Is(res.err, context.DeadlineExceeded) || res.connFailure != responseTimeout {
				t.Fatalf("deadline after getting a connection: err %v failure %q, want %q", res.err, res.connFailure, responseTimeout)
			}
		})
	})

	if res := refusedTestDial().call(ctx, "GET", "/", who{}, nil); res.connFailure != connectRefused {
		t.Errorf("a refused dial: err %v failure %q, want %q", res.err, res.connFailure, connectRefused)
	}
}

func TestEachRequestRecordsTheConnectionItRode(t *testing.T) {
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer served.Close()
	a := newAPI(served.URL, "token", 4)
	ctx := t.Context()

	first := a.call(ctx, "GET", "/ok", who{}, nil)
	if !first.conn.got || first.conn.reused {
		t.Fatalf("the first request's connection = %+v (%s), want one dialled for it", first.conn, first.conn)
	}
	second := a.call(ctx, "GET", "/ok", who{}, nil)
	if !second.conn.got || !second.conn.reused || !second.conn.wasIdle {
		t.Fatalf("the second request's connection = %+v (%s), want the first's, taken out of the idle pool", second.conn, second.conn)
	}
	const idle = 87 * time.Millisecond
	traced := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
		httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{Reused: true, WasIdle: true, IdleTime: idle})
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}}
	res := traced.call(ctx, "GET", "/", who{}, nil)
	if !res.ok() || res.conn.idleTime != idle {
		t.Fatalf("idle time from the connection trace = %v, want %v", res.conn.idleTime, idle)
	}
	if got := res.conn.String(); got != "a reused connection idle for 87ms" {
		t.Errorf("reused connection diagnostic = %q, want its 87ms idle time", got)
	}

	refused := refusedTestDial().call(ctx, "GET", "/", who{}, nil)
	if refused.conn.got || refused.connFailure != connectRefused {
		t.Fatalf("a refused dial recorded %+v and %q, want no connection and %q", refused.conn, refused.connFailure, connectRefused)
	}
	if got := refused.conn.String(); got != "no connection" {
		t.Errorf("refused dial diagnostic = %q, want no connection", got)
	}
}

func TestRefusalTallySplitsFailures(t *testing.T) {
	tally := newRefusalTally()
	tally.add(false, "", 200, "", 5)
	tally.add(false, "", 429, "OVERLOADED", 2)
	tally.add(false, "", 429, "OVERLOADED", 4)
	tally.add(false, "", 503, "DATABASE_BUSY", 900)
	tally.add(false, "", 503, "REQUEST_TIMEOUT", 3000)
	tally.add(false, "", 429, "EDIT_QUEUE_FULL", 1)
	tally.add(false, "", 404, "ISSUE_NOT_FOUND", 7)
	tally.add(false, "", 500, "", 8)
	tally.add(true, connectTimeout, 0, "", 5000)
	tally.add(true, responseTimeout, 0, "", 30000)
	tally.add(true, connReset, 200, "", 10)
	tally.add(true, "", 0, "", 0)
	s := tally.summary()
	for code, want := range map[string]int{"OVERLOADED": 2, "DATABASE_BUSY": 1, "REQUEST_TIMEOUT": 1, "EDIT_QUEUE_FULL": 1} {
		if s.Codes[code] != want {
			t.Errorf("%s: %d, want %d", code, s.Codes[code], want)
		}
	}
	if s.OtherNon2xx != 2 {
		t.Errorf("other failed answers %d, want 2 (404 and 500)", s.OtherNon2xx)
	}
	for class, want := range map[string]int{connectTimeout: 1, connectRefused: 0, connReset: 1, responseTimeout: 1} {
		if n, ok := s.ConnectionFailures[class]; !ok || n != want {
			t.Errorf("%s: %d (present %t), want %d", class, n, ok, want)
		}
	}
	if s.RefusalMs.N != 5 || s.RefusalMs.P50 != 4 || s.RefusalMs.P99 != 900 {
		t.Errorf("refusal ms %+v, want 5 values, p50 4, p99 900", s.RefusalMs)
	}
}

func TestUploadWhoseSpecReadIsRefusedIsARefusalOfTheWrite(t *testing.T) {
	answers := map[string]struct {
		status int
		body   string
	}{
		"busy":       {http.StatusServiceUnavailable, `{"code":"DATABASE_BUSY","error":"busy"}`},
		"overloaded": {http.StatusTooManyRequests, `{"code":"OVERLOADED","error":"overloaded"}`},
		"no-token":   {http.StatusOK, `{"markdown":"no token here"}`},
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			posts.Add(1)
			w.WriteHeader(http.StatusCreated)
			return
		}
		a, ok := answers[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/artifacts/"), "/text")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(a.status)
		_, _ = io.WriteString(w, a.body)
	}))
	defer srv.Close()
	sf := seedFile{Issues: []seedIssue{{Key: "LGB-1", ArtifactID: "busy"}, {Key: "LGB-2", ArtifactID: "overloaded"}, {Key: "LGB-3", ArtifactID: "no-token"}}}
	wr := newWriter(newAPI(srv.URL, "token", 4), sf, nil, 1, log.New(io.Discard, "", 0))
	var writes []writeRec
	for i := range sf.Issues {
		rec := wr.do(context.Background(), eventPlan{marker: int64(i + 1), kind: kindUpload, issue: i})
		rec.InWindow = true
		writes = append(writes, rec)
	}
	if n := posts.Load(); n != 0 {
		t.Fatalf("%d uploads were posted; none should be, since no spec read gave the revision token", n)
	}
	for i, want := range []struct {
		status int
		code   string
	}{{503, "DATABASE_BUSY"}, {429, "OVERLOADED"}} {
		if w := writes[i]; w.Status != want.status || w.Code != want.code || w.TransportErr != "" || w.ConnFailure != "" || w.Arrival == 0 || w.Response < w.Arrival {
			t.Errorf("upload %s whose spec read answered %d: %+v; want status %d, code %s, no transport error, and the read's times", w.Issue, want.status, w, want.status, want.code)
		}
	}
	if w := writes[2]; w.TransportErr == "" || w.ConnFailure != "" {
		t.Errorf("upload whose spec read had no revision token: %+v; want a transport error with no connection failure", w)
	}

	e, _ := (deliveryJoin{writes: writes, durationS: 1}).join()
	if e.WriteErrors.Non2xx != 2 || e.WriteErrors.Transport != 1 {
		t.Errorf("write errors non-2xx %d, transport %d; want 2 and 1", e.WriteErrors.Non2xx, e.WriteErrors.Transport)
	}
	if e.Refusals.Codes["DATABASE_BUSY"] != 1 || e.Refusals.Codes["OVERLOADED"] != 1 || e.Refusals.RefusalMs.N != 2 {
		t.Errorf("refusals %+v; want one DATABASE_BUSY, one OVERLOADED and two refusal latencies", e.Refusals)
	}
}

func TestCallRetryAsksAgainAfterAnOutage(t *testing.T) {
	for _, tc := range []struct {
		first    int
		want     int
		attempts int
	}{
		{http.StatusRequestTimeout, http.StatusCreated, 2},
		{http.StatusTooManyRequests, http.StatusCreated, 2},
		{http.StatusBadGateway, http.StatusCreated, 2},
		{http.StatusBadRequest, http.StatusBadRequest, 1},
	} {
		t.Run(fmt.Sprint(tc.first), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				attempts := 0
				client := &api{base: "http://dispatch.example", client: &http.Client{Transport: apiTestTransport(func(*http.Request) (*http.Response, error) {
					attempts++
					status := http.StatusCreated
					if attempts == 1 {
						status = tc.first
					}
					return &http.Response{StatusCode: status, Body: http.NoBody}, nil
				})}}
				res := client.callRetry(t.Context(), "POST", "/api/v1/issues", who{}, map[string]any{})
				if res.status != tc.want || attempts != tc.attempts {
					t.Fatalf("callRetry after a %d = %d in %d attempts, want %d in %d", tc.first, res.status, attempts, tc.want, tc.attempts)
				}
			})
		})
	}
}

func TestRouteRequestsKeepWindowCostAndTreeHeaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line, path, person, agent string
	}{
		{"1 browser person GET /api/v1/references?to={key_ref} trees", "/api/v1/references?to=dispatch%3A%2F%2FLGA-1", "seed-reader", "loadgen/1 measured 7 loadgen-route-cost/references-to"},
		{"1 cli agent GET /api/v1/references?from={key_ref}", "/api/v1/references?from=dispatch%3A%2F%2FLGA-1", "", "loadgen/1 measured 7 loadgen-route-cost/references-from"},
		{"1 browser person GET /api/v1/issues/{key} trees", "/api/v1/issues/LGA-1", "seed-reader", "loadgen/1 measured 7 dispatch-loadgen-trees"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			mix, err := parseRouteMix("test", tc.line)
			if err != nil {
				t.Fatal(err)
			}
			rt := mix.Routes[0]
			client := &api{base: "http://dispatch.example", token: "synthetic-token", client: &http.Client{Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != tc.path || r.UserAgent() != tc.agent || r.Header.Get("X-Dispatch-User") != tc.person {
					t.Errorf("request %s %s: headers %v", r.Method, r.URL, r.Header)
				}
				wantTrees, wantAuth := "", "Bearer synthetic-token"
				if rt.Trees {
					wantTrees = "1"
				}
				if tc.person != "" {
					wantAuth = ""
				}
				if r.Header.Get("Dispatch-Trees") != wantTrees || r.Header.Get("Authorization") != wantAuth || r.Header.Get("If-None-Match") != "" {
					t.Errorf("request headers %v, want trees %q, authorization %q and no validator", r.Header, wantTrees, wantAuth)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}}
			if res := rt.call(t.Context(), client, tc.path, who{person: tc.person}, "loadgen/1 measured 7"); !res.ok() {
				t.Fatalf("route request: %+v", res)
			}
		})
	}
}
