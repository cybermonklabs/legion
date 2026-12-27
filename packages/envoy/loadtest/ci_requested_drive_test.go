package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCIRequestedAStalledCallsWriteDoesNotHoldTheSameConnection(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name        string
		other, cond bool
	}{
		{"its own 200 row", false, false},
		{"its own 304 row", false, true},
		{"another call's row before a 200", true, false},
		{"another call's row before a 304", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, "github-requests.jsonl")
			sha, first := crHeadSHA(42), crHeadSHA(43)
			match := `"status":200`
			if row.cond {
				match = `"status":304`
			}
			if row.other {
				match = first
			}
			calls, entered, release := crStalledWriter(t, path, match)
			history, err := crCreateJSONL(filepath.Join(dir, "github-heads.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = history.close() })
			fake := newCrFake(&key.PublicKey, 0, calls, history)
			now := time.Now().UTC()
			fake.register(crNewHead(crKindSettled, 42, sha, crShape{Runs: 1, Suites: 1, Statuses: 1}, now))
			fake.register(crNewHead(crKindSettled, 43, first, crShape{Runs: 1, Suites: 1, Statuses: 1}, now))
			fake.tokens["ghs_fixture"] = crToken{expires: now.Add(time.Hour), perms: map[string]string{"checks": "read", "statuses": "read"}}
			server, err := startCrGitHub(fake, "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = calls.close() })
			closeServer := sync.OnceValue(server.close)
			t.Cleanup(func() { _ = closeServer() })
			t.Cleanup(release)
			conn, err := net.Dial("tcp", server.ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			reader := bufio.NewReader(conn)
			get := func(sha, etag string) (int, string, error) {
				if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
					return 0, "", err
				}
				request, err := http.NewRequest(http.MethodGet, fake.baseURL+"/repos/"+crOwner+"/"+crRepo+"/commits/"+sha+"/status?per_page=100", nil)
				if err != nil {
					return 0, "", err
				}
				request.Header.Set("Authorization", "token ghs_fixture")
				if etag != "" {
					request.Header.Set("If-None-Match", etag)
				}
				if err := request.Write(conn); err != nil {
					return 0, "", err
				}
				response, err := http.ReadResponse(reader, request)
				if err != nil {
					return 0, "", err
				}
				_, err = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				return response.StatusCode, response.Header.Get("ETag"), err
			}
			etag := ""
			if row.cond {
				status, found, err := get(sha, "")
				if err != nil || status != http.StatusOK || found == "" {
					t.Fatalf("the initial read answered %d, ETag %q: %v", status, found, err)
				}
				etag = found
			}
			if row.other {
				request := httptest.NewRequest(http.MethodGet, "/repos/"+crOwner+"/"+crRepo+"/commits/"+first+"/status?per_page=100", nil)
				request.Header.Set("Authorization", "token ghs_fixture")
				go fake.ServeHTTP(httptest.NewRecorder(), request)
				select {
				case <-entered:
				case <-time.After(time.Second):
					t.Fatal("the other call never reached the blocked writer")
				}
			}
			before := time.Now().UTC()
			want := http.StatusOK
			if row.cond {
				want = http.StatusNotModified
			}
			for i := range 2 {
				status, found, err := get(sha, etag)
				if err != nil || status != want || found == "" {
					t.Fatalf("response %d on the same connection answered %d, ETag %q: %v", i+1, status, found, err)
				}
				if i == 0 && !row.other {
					select {
					case <-entered:
					case <-time.After(time.Second):
						t.Fatal("the first call never reached the blocked writer")
					}
				}
			}
			answered := time.Now().UTC()
			state := calls.reached(answered)
			if !state.writing || state.stamp.IsZero() || state.stamp.After(answered) {
				t.Fatalf("the seal lost a pending call before both responses ended: %+v", state)
			}
			release()
			if err := closeServer(); err != nil {
				t.Fatal(err)
			}
			if err := calls.close(); err != nil {
				t.Fatal(err)
			}
			var observed int
			for _, call := range crRowsIn[crGitHubRequest](t, path) {
				if call.SHA != sha || call.T.Before(before) {
					continue
				}
				observed++
				if call.Status != want || call.Done.After(answered) || call.DelayMs != float64(call.Done.Sub(call.T))/float64(time.Millisecond) {
					t.Errorf("the completed HTTP exchange has incorrect timing or status: %+v", call)
				}
			}
			if observed != 2 {
				t.Fatalf("the calls writer kept %d same-connection exchanges, want two", observed)
			}
		})
	}
}

func TestCIRequestedAWithheldHeadsCompletionWaitHoldsNoWebhookSlot(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(listener.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logs := map[string]*crJSONL{}
	for _, name := range []string{"requests", "history", "arrivals", "webhooks"} {
		if logs[name], err = crCreateJSONL(filepath.Join(dir, name+".jsonl")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logs[name].close() })
	}
	fake := newCrFake(&key.PublicKey, 0, logs["requests"], logs["history"])
	in := crInputs{CheckRuns: 1, CheckSuites: 1, WithheldCompleteAfter: 5 * time.Second}
	start := time.Now().Add(50 * time.Millisecond)
	var plan []crPlannedHead
	for k := range 3 {
		plan = append(plan, crPlannedHead{at: start.Add(time.Duration(k) * 100 * time.Millisecond), kind: crKindPrepared, number: 900 + k})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := crDrive(ctx, fake, listener.URL, "secret", in, plan, 1, time.Second, logs["arrivals"], logs["webhooks"]); err != nil {
		t.Fatalf("one webhook slot, three withheld heads 100 ms apart, each completing 5 s after its webhook: %v", err)
	}
	if got := logs["arrivals"].count(); got != 3 {
		t.Fatalf("the driver recorded %d arrivals, want 3", got)
	}
}

type crDriveRig struct {
	fake     *crFake
	listener string
	dir      string
	stalled  <-chan struct{}
	requests *crJSONL
	history  *crJSONL
	arrivals *crJSONL
	webhooks *crJSONL
}

func newCrDriveRig(t *testing.T, stalledFile, stalledRow string, stall time.Duration, why string) *crDriveRig {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(listener.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	r := &crDriveRig{listener: listener.URL, dir: t.TempDir()}
	stalled := make(chan struct{})
	r.stalled = stalled
	for _, w := range []struct {
		file string
		into **crJSONL
	}{{"requests.jsonl", &r.requests}, {"history.jsonl", &r.history}, {"arrivals.jsonl", &r.arrivals}, {crFileWebhooks, &r.webhooks}} {
		path := filepath.Join(r.dir, w.file)
		release := func() {}
		if w.file == stalledFile {
			var entered <-chan struct{}
			*w.into, entered, release = crStalledWriter(t, path, stalledRow)
			go func() {
				<-entered
				close(stalled)
				defer release()
				testwait.Span(t, stall, why)
			}()
		} else if *w.into, err = crCreateJSONL(path); err != nil {
			t.Fatal(err)
		}
		out := *w.into
		t.Cleanup(func() { _ = out.close() })
		t.Cleanup(release)
	}
	r.fake = newCrFake(&key.PublicKey, 0, r.requests, r.history)
	return r
}

func (r *crDriveRig) requireStalled(t *testing.T) {
	t.Helper()
	select {
	case <-r.stalled:
	default:
		t.Fatal("the planted stall never began, so the run tests nothing")
	}
}

func TestCIRequestedAStalledWebhookWriteDoesNotDelayAWithheldCompletion(t *testing.T) {
	t.Parallel()
	const ahead, withheld = 900, crColdPreparationBase
	for _, row := range []struct {
		name    string
		stalled int
		after   time.Duration
		stall   time.Duration
	}{
		{"its own webhook row stalls in its flush past the completion's delay and the judge's tolerance", withheld, 100 * time.Millisecond, crMaxArrivalLateness + 2*time.Second},
		{"its own webhook row stalls in its flush for less than the completion's delay", withheld, 3 * time.Second, time.Second},
		{"another head's webhook row stalls ahead of it past the completion's delay and the judge's tolerance", ahead, 100 * time.Millisecond, crMaxArrivalLateness + 2*time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCrDriveRig(t, crFileWebhooks, crHeadSHA(row.stalled), row.stall,
				"the real HTTP answer starts a wall-clock completion delay; the flush must last the specified span on either side of that delay and the judge's tolerance, so releasing on completion would change the timing being tested and synctest cannot advance the HTTP exchange")
			in := crInputs{CheckRuns: 1, CheckSuites: 1, WithheldCompleteAfter: row.after}
			start := time.Now().Add(50 * time.Millisecond)
			plan := []crPlannedHead{{at: start, kind: crKindSettled, number: ahead}, {at: start.Add(100 * time.Millisecond), kind: crKindPrepared, number: withheld}}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := crDrive(ctx, r.fake, r.listener, "secret", in, plan, 2, crMaxArrivalLateness, r.arrivals, r.webhooks); err != nil {
				t.Fatal(err)
			}
			r.requireStalled(t)
			r.requireOnTimeCompletion(t, withheld, in.WithheldCompleteAfter, row.stall)
		})
	}
}

func (r *crDriveRig) requireOnTimeCompletion(t *testing.T, head int, after, stall time.Duration) {
	t.Helper()
	sha := crHeadSHA(head)
	var answered, completed time.Time
	for _, w := range crRowsIn[crWebhookLine](t, filepath.Join(r.dir, crFileWebhooks)) {
		if w.SHA == sha && w.Done.After(answered) {
			answered = w.Done
		}
	}
	for _, h := range crRowsIn[crHeadEvent](t, filepath.Join(r.dir, "history.jsonl")) {
		if h.SHA == sha && h.Event == "completed" {
			completed = h.T
		}
	}
	if answered.IsZero() || completed.IsZero() {
		t.Fatalf("the withheld head's last webhook was answered at %s and GitHub finished its run at %s; want both recorded", answered, completed)
	}
	late := completed.Sub(answered) - after
	if late < 0 || late >= stall/2 {
		t.Errorf("GitHub finished the run %s after its last webhook was answered, %s past its delay %s; the %s write stall must not move it", completed.Sub(answered), late, after, stall)
	}
	e := crValidEvidence("fixed")
	for i := range e.history {
		if h := &e.history[i]; h.SHA == sha && h.Event == "completed" {
			h.T = h.T.Add(late)
		}
	}
	crRequireVerdict(t, e.judge(t), "FIXED_PASS")
}

func TestCIRequestedAStalledHistoryWriteDoesNotDelayAWithheldCompletion(t *testing.T) {
	t.Parallel()
	const withheld, later = crColdPreparationBase, 901
	const stall = crMaxArrivalLateness + 2*time.Second
	r := newCrDriveRig(t, "history.jsonl", crHeadSHA(later), stall,
		"the real driver must complete the earlier head while a later registration flush stays blocked past the judge's wall-clock tolerance; releasing on completion would not preserve that boundary and synctest cannot advance the HTTP exchange")
	in := crInputs{CheckRuns: 1, CheckSuites: 1, WithheldCompleteAfter: 3 * time.Second}
	start := time.Now().Add(50 * time.Millisecond)
	plan := []crPlannedHead{{at: start, kind: crKindPrepared, number: withheld}, {at: start.Add(time.Second), kind: crKindSettled, number: later}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := crDrive(ctx, r.fake, r.listener, "secret", in, plan, 2, time.Minute, r.arrivals, r.webhooks); err != nil {
		t.Fatal(err)
	}
	r.requireStalled(t)
	r.requireOnTimeCompletion(t, withheld, in.WithheldCompleteAfter, stall)
}

func TestCIRequestedARegistrationStallMakesTheArrivalLateAtItsFirstWebhook(t *testing.T) {
	t.Parallel()
	const head, maxLate = crColdPreparationBase + 8, 250 * time.Millisecond
	r := newCrDriveRig(t, "history.jsonl", crHeadSHA(head), time.Second,
		"the driver's first-webhook lateness check reads the real clock only after registration returns; no later action can establish that its 250 ms bound passed while registration was blocked, and synctest cannot advance the HTTP exchange")
	in := crInputs{CheckRuns: 1, CheckSuites: 1, WithheldCompleteAfter: 100 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := crDrive(ctx, r.fake, r.listener, "secret", in, []crPlannedHead{{at: time.Now().Add(50 * time.Millisecond), kind: crKindPrepared, number: head}}, 1, maxLate, r.arrivals, r.webhooks)
	r.requireStalled(t)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("head %d: arrival's first webhook started", head)) {
		t.Errorf("crDrive returned %v; the head's registration stalled 1 s, so its first webhook starts past -max-arrival-lateness %s", err, maxLate)
	}
	if n := r.webhooks.count(); n != 0 {
		t.Errorf("the driver sent %d webhooks of a head whose first webhook was already late", n)
	}
}

func TestCIRequestedTheFakesPagingRefusalNamesItsHead(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	requests, err := crCreateJSONL(filepath.Join(dir, "github-requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := crCreateJSONL(filepath.Join(dir, "github-heads.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fake := newCrFake(&key.PublicKey, 0, requests, history)
	const n = 42
	sha, now := crHeadSHA(n), time.Now().UTC()
	fake.register(crNewHead(crKindSettled, n, sha, crShape{Runs: 1, Suites: 1}, now))
	fake.tokens["ghs_fixture"] = crToken{expires: now.Add(time.Hour), perms: map[string]string{"checks": "read"}}
	req := httptest.NewRequest(http.MethodGet, "/repos/"+crOwner+"/"+crRepo+"/commits/"+sha+"/check-runs?page=0", nil)
	req.Header.Set("Authorization", "token ghs_fixture")
	fake.ServeHTTP(httptest.NewRecorder(), req)
	ctx, cancel := context.WithTimeout(context.Background(), crCatchUpBound)
	defer cancel()
	if err := fake.waitRequests(ctx); err != nil {
		t.Fatal(err)
	}
	for _, f := range []*crJSONL{requests, history} {
		if err := f.close(); err != nil {
			t.Fatal(err)
		}
	}
	calls := crRowsIn[crGitHubRequest](t, filepath.Join(dir, "github-requests.jsonl"))
	if len(calls) != 1 || calls[0].Status != http.StatusUnprocessableEntity || calls[0].SHA != sha {
		t.Fatalf("the fake logged %+v; want one 422 that names head %s", calls, sha)
	}
	if why := crFaults(nil, nil, time.Time{}, nil, calls, now.Add(time.Hour), nil).exclusions(crKeyVerify, crFixtureKey(n), time.Time{}); len(why) == 0 {
		t.Errorf("the paging 422 of head %s excludes none of its requests from the census", sha)
	}
}

func TestCIRequestedCohortSizesNearTheIntLimitAreRefusedNotWrapped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		empty, failing int
		refused        bool
	}{
		{"v28's cohorts", 32, 32, false},
		{"an empty cohort at the int limit", math.MaxInt, 1, true},
		{"a failing cohort at the int limit", 1, math.MaxInt, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var in crInputs
			fs := flag.NewFlagSet("ci-requested", flag.ContinueOnError)
			in.register(fs)
			if err := fs.Parse(nil); err != nil {
				t.Fatal(err)
			}
			in.EmptySeededHeads, in.FailingSeededHeads = row.empty, row.failing
			if err := in.check(); (err != nil) != row.refused {
				t.Errorf("check() with %d empty and %d failing seeded heads of %d unread = %v; refused %t", row.empty, row.failing, in.UnreadHeads, err, row.refused)
			}
		})
	}
	in := crInputs{UnreadHeads: 10, StampedHeads: 5, PreparedHeads: 1, EmptySeededHeads: 1, FailingSeededHeads: math.MaxInt}
	if got := in.seededKind(5); got != crKindFailing {
		t.Errorf("seeded row 5 with 1 empty and %d failing seeded heads is %s, want %s", in.FailingSeededHeads, got, crKindFailing)
	}
}

func TestCIRequestedATinyPushedRateArrivesOnceInItsWorkload(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rate   float64
		length time.Duration
		want   time.Duration
	}{
		{"v28's verify rate", 3780, 2 * time.Hour, 952_380_952 * time.Nanosecond},
		{"a rate whose interval is past time.Duration's range", 1e-7, 30 * time.Minute, 30 * time.Minute},
		{"a rate whose interval is longer than the workload", 1, 30 * time.Minute, 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := crArrivalInterval(row.rate, row.length); got != row.want {
				t.Errorf("crArrivalInterval(%v an hour, %s workload) = %s, want %s", row.rate, row.length, got, row.want)
			}
		})
	}
}
