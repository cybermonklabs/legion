//go:build unix

package sweep_test

//ci:reads packages/envoy/internal/intake/github/testdata/ratelimit-* TestTheSweepStateTable fakeGitHub.answer reads the captured rate-limit answers

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The fixtures the fake GitHub answers with (testdata/*.source.md documents the reference-derived
// App webhook fixtures; internal/intake/github/testdata/*.source.md documents the captured
// rate-limit answers).
const (
	// firstPage and lastPage are the two pages of GET /app/hook/deliveries, split by cursor;
	// lastCursor is the cursor of the last.
	firstPage  = "app-deliveries-1.json"
	lastPage   = "app-deliveries-2.json"
	lastCursor = "v1_12345677"
	// failedID and failedGUID are the one failed delivery of lastPage, delivered at failedAt.
	failedID   = "12345677"
	failedGUID = "10000000-0000-4000-8000-000000000001"
)

// failedAt is when the failed delivery of lastPage was delivered.
var failedAt = time.Date(2019, 6, 2, 0, 57, 16, 0, time.UTC)

// withinTheKeep is a moment every delivery of the two pages is within GitHub's 3-day keep of.
var withinTheKeep = time.Date(2019, 6, 4, 1, 0, 0, 0, time.UTC)

// fakeGitHub is the App webhook's deliveries as GitHub's REST API answers them, served from the
// test fixtures, with each request it received.
type fakeGitHub struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	calls  []string
	// list and attempt answer GET /app/hook/deliveries and POST /app/hook/deliveries/<id>/attempts
	// with the fixture answer at their file, by the count of calls of their kind so far.
	list    func(calls int) string
	attempt func(calls int) string
}

// newFakeGitHub is a fake GitHub whose deliveries list answers with the two fixture pages, and
// whose redelivery request answers with attempts-202.txt, unless a row sets list or attempt.
func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	fake := &fakeGitHub{t: t}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: fake.serve})
	return fake
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	lists, attempts := 0, 0
	for _, call := range f.calls {
		switch {
		case call == "GET /app/hook/deliveries":
			lists++
		case strings.HasSuffix(call, "/attempts"):
			attempts++
		}
	}
	list, attempt := f.list, f.attempt
	f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		if list != nil {
			if file := list(lists); file != "" {
				f.answer(w, filepath.Join("..", "github", "testdata", file))
				return
			}
		}
		if r.URL.Query().Get("cursor") == lastCursor {
			f.page(w, lastPage, "")
			return
		}
		next := f.server.URL + "/app/hook/deliveries?per_page=2&cursor=" + lastCursor
		f.page(w, firstPage, `<`+next+`>; rel="next"`)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/hook/deliveries/") && strings.HasSuffix(r.URL.Path, "/attempts"):
		file := "attempts-202.txt"
		if attempt != nil {
			file = attempt(attempts)
		}
		f.answer(w, filepath.Join("testdata", file))
	default:
		githubtest.Unexpected(f.t, w, r)
	}
}

// page answers with the fixture page file and the Link header link, where not empty.
func (f *fakeGitHub) page(w http.ResponseWriter, file, link string) {
	body, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		f.t.Errorf("read %s: %v", file, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if link != "" {
		w.Header().Set("Link", link)
	}
	_, _ = w.Write(body)
}

// answer answers with the HTTP answer fixture at path: its status, its headers and its body.
func (f *fakeGitHub) answer(w http.ResponseWriter, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		f.t.Errorf("read %s: %v", path, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	captured, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(raw)), nil)
	if err != nil {
		f.t.Errorf("read the captured answer %s: %v", path, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	defer captured.Body.Close()
	for name, values := range captured.Header {
		w.Header()[name] = values
	}
	w.WriteHeader(captured.StatusCode)
	_, _ = io.Copy(w, captured.Body)
}

// Calls is each request the fake received, as "<method> <path>", in order.
func (f *fakeGitHub) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// sweepRig is one row's sweep of hook: the stores of the declaration on a NATS account of its own
// (intaketest.NewRig), a fake GitHub reached through the stand-in transport for Cipher's proxy, a
// fake clock and the sweep's lines.
type sweepRig struct {
	hook    hooks.Hook
	base    *intaketest.Rig
	state   bus.KeyValue
	records bus.KeyValue
	clock   *clocktest.Fake
	logs    *logtest.Buffer
	// github is the fake GitHub of the fixture pages, proxy the stand-in every call of the
	// sweep goes through and apiBase the address it calls; a row that serves a delivery log of
	// its own sets the last two (serve).
	github  *fakeGitHub
	proxy   *standIn
	apiBase string
}

func newSweepRig(t *testing.T, hook hooks.Hook, at time.Time, options ...intaketest.Option) *sweepRig {
	t.Helper()
	base := intaketest.NewRig(t, options...)
	clock := clocktest.New(at)
	github := newFakeGitHub(t)
	return &sweepRig{
		hook: hook, base: base, state: openBucket(t, base, bus.IntakeStateBucket), records: openBucket(t, base, bus.WebhookRedeliveryBucket),
		clock: clock, logs: &logtest.Buffer{}, github: github, proxy: newStandIn(github.server.Client().Transport, clock), apiBase: github.server.URL,
	}
}

// openBucket is bucket, which the rig's stores hold, opened on the rig's connection.
func openBucket(t *testing.T, base *intaketest.Rig, bucket string) bus.KeyValue {
	t.Helper()
	kv, err := bus.OpenKeyValue(t.Context(), base.Conn, base.JS, bucket)
	require.NoError(t, err, "open %s", bucket)
	return kv
}

// serve has the rig's sweeps call log, through a stand-in of their own, in place of the fixture
// pages.
func (r *sweepRig) serve(log *hookLog) *standIn {
	r.proxy, r.apiBase = newStandIn(log.server.Client().Transport, r.clock), log.server.URL
	return r.proxy
}

// lease is holder's lease of the rig's hook's sweep.
func (r *sweepRig) lease(t *testing.T, holder string) *lease.Lease {
	t.Helper()
	held, err := lease.New(lease.Config{State: r.state.Legacy(), Name: sweep.LeaseName(r.hook), Holder: holder, Term: sweep.LeaseTerm, Clock: r.clock})
	require.NoError(t, err, "make %s's lease", holder)
	return held
}

// sweeper is holder's sweep of the rig's hook, on the rig's stores, through its stand-in, on its
// clock, writing envoy_webhook_redelivery through the processor's marked handle as the processor
// does.
func (r *sweepRig) sweeper(t *testing.T, holder string) *sweep.Sweeper {
	t.Helper()
	return r.sweeperThrough(t, holder, r.proxy, r.lease(t, holder))
}

// sweeperThrough is holder's sweep under held, calling GitHub through proxy.
func (r *sweepRig) sweeperThrough(t *testing.T, holder string, proxy http.RoundTripper, held *lease.Lease) *sweep.Sweeper {
	t.Helper()
	swept, err := sweep.New(sweep.Config{
		Hook:    r.hook,
		GitHub:  proxy,
		APIBase: r.apiBase,
		Lease:   held,
		State:   r.state,
		Records: r.records.MarkedBy(bus.IntakeProcessorMark),
		Clock:   r.clock,
		Logger:  slog.New(slog.NewJSONHandler(r.logs, nil)).With("holder", holder),
	})
	require.NoError(t, err, "start %s's sweep", holder)
	return swept
}

// pass is one pass of s, which must not fail.
func pass(t *testing.T, s *sweep.Sweeper) sweep.Report {
	t.Helper()
	report, err := s.Pass(t.Context())
	require.NoError(t, err, "a pass of the sweep")
	return report
}

// record is a delivery's record in envoy_webhook_redelivery, the members of the format Dispatch's
// sweep writes (internal/dispatch/redeliver, state.go) that the rows read.
type record struct {
	Attempts      int       `json:"attempts"`
	Refusals      int       `json:"refusals"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
	Expired       bool      `json:"expired"`
	Delivered     bool      `json:"delivered"`
}

// recordOf is guid's record, which must exist.
func (r *sweepRig) recordOf(t *testing.T, guid string) record {
	t.Helper()
	entry, err := r.records.Get("guid." + guid)
	require.NoError(t, err, "read the record of %s", guid)
	var read record
	require.NoError(t, json.Unmarshal(entry.Value(), &read), "decode the record of %s: %s", guid, entry.Value())
	return read
}

// asked is how many times the fake was asked to send the failed delivery again.
func (r *sweepRig) asked() int {
	n := 0
	for _, call := range r.github.Calls() {
		if call == "POST /app/hook/deliveries/"+failedID+"/attempts" {
			n++
		}
	}
	return n
}

// The App hook's sweep (R12), one row for each of its states: the lease free or held, a delivery
// failed, its redelivery asked, a refusal's backoff, a redelivery Cipher's proxy refuses, a rate
// limit, and a delivery given up at GitHub's 3-day keep. The rows run under each of intaketest's
// two example Apps, each the one App an installation configures. Each row is a sweep of that App's
// hook against a fake GitHub that serves the fixture pages of its deliveries, the fixture answers
// of a redelivery, and the captured answers of a rate limit, reached through the stand-in
// transport for Cipher's proxy (standIn), on the stores of the declaration on a NATS account of
// its own, on a fake clock.
func TestTheSweepStateTable(t *testing.T) {
	t.Parallel()
	for _, app := range proctest.ExampleApps() {
		t.Run(app.Hook.Owner, func(t *testing.T) {
			t.Parallel()
			sweepStateTable(t, app.Hook)
		})
	}
}

// sweepStateTable is TestTheSweepStateTable's rows, each a sweep of hook, an App's webhook.
func sweepStateTable(t *testing.T, hook hooks.Hook) {
	t.Run("no lease: the pass takes it and lists every page", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		report := pass(t, rig.sweeper(t, "processor-a"))
		require.True(t, report.Leased, "the pass took no lease where none was held")
		require.Equal(t, []string{"GET /app/hook/deliveries", "GET /app/hook/deliveries", "POST /app/hook/deliveries/" + failedID + "/attempts"}, rig.github.Calls(),
			"the pass reads both pages, by the Link header's cursor, and asks again for the failed delivery")
		other, err := rig.lease(t, "processor-b").Take(t.Context())
		require.NoError(t, err)
		require.False(t, other, "another process takes the lease the pass holds")
	})

	t.Run("lease held: the pass calls GitHub not at all", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		taken, err := rig.lease(t, "processor-b").Take(t.Context())
		require.NoError(t, err)
		require.True(t, taken, "the other process takes the free lease")
		report := pass(t, rig.sweeper(t, "processor-a"))
		require.False(t, report.Leased, "the pass took a lease another process holds")
		require.Empty(t, rig.github.Calls(), "a pass without the lease called GitHub")
	})

	t.Run("delivery failed: it is asked for again once", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		report := pass(t, rig.sweeper(t, "processor-a"))
		require.Equal(t, 1, report.Asked)
		require.Equal(t, 1, rig.asked(), "the failed delivery is asked for once; calls %q", rig.github.Calls())
		require.Equal(t, 1, rig.recordOf(t, failedGUID).Attempts, "the record counts the ask")
	})

	t.Run("redelivery asked: the next pass asks nothing more before the next attempt is due", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		swept := rig.sweeper(t, "processor-a")
		pass(t, swept)
		require.Equal(t, 1, rig.asked())
		rig.clock.Advance(time.Second)
		report := pass(t, swept)
		require.Zero(t, report.Asked, "a second pass asked again for a delivery whose redelivery it asked")
		require.Equal(t, 1, rig.asked(), "calls %q", rig.github.Calls())
	})

	t.Run("backoff: a refused redelivery is asked again only once its backoff ends", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		rig.github.attempt = func(calls int) string {
			if calls == 1 {
				return "attempts-404.txt"
			}
			return "attempts-202.txt"
		}
		swept := rig.sweeper(t, "processor-a")
		pass(t, swept)
		refused := rig.recordOf(t, failedGUID)
		require.Equal(t, 1, refused.Refusals, "the record counts GitHub's refusal")
		require.True(t, refused.NextAttemptAt.After(rig.clock.Now()), "the refused delivery's next attempt is not later than now: %s", refused.NextAttemptAt)
		rig.clock.Advance(time.Second)
		pass(t, swept)
		require.Equal(t, 1, rig.asked(), "a pass within the backoff asked again; calls %q", rig.github.Calls())
		rig.clock.Set(refused.NextAttemptAt.Add(time.Second))
		pass(t, swept)
		require.Equal(t, 2, rig.asked(), "a pass after the backoff did not ask again; calls %q", rig.github.Calls())
	})

	t.Run("redelivery refused by Cipher's proxy: the record keeps its next attempt, and a pass at that time asks again", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, withinTheKeep)
		refusing := true
		rig.proxy.refuseRedelivery = func(string) bool { return refusing }
		swept := rig.sweeper(t, "processor-a")
		report := pass(t, swept)
		require.Equal(t, 1, report.Refused, "the proxy's refusal is not counted a refused redelivery")
		require.Zero(t, rig.asked(), "the refused redelivery reached GitHub; calls %q", rig.github.Calls())
		refused := rig.recordOf(t, failedGUID)
		require.False(t, refused.Expired, "a delivery the proxy refused was given up")
		require.Equal(t, 1, refused.Refusals, "the record counts the proxy's refusal")
		require.True(t, refused.NextAttemptAt.After(rig.clock.Now()), "the refused delivery's next attempt is not later than now: %s", refused.NextAttemptAt)
		lines := intaketest.LinesOf(t, rig.logs, sweep.RefusedLine)
		require.Len(t, lines, 1, "one %q line:\n%s", sweep.RefusedLine, rig.logs.String())
		require.Equal(t, "ERROR", lines[0]["level"], "the refusal is not logged at ERROR: %v", lines[0])
		require.Equal(t, appTokenRefused, lines[0]["code"], "the refusal's line does not name the proxy's code: %v", lines[0])
		refusing = false
		rig.clock.Set(refused.NextAttemptAt.Add(-time.Second))
		pass(t, swept)
		require.Zero(t, rig.asked(), "a pass before the record's next attempt asked again; calls %q", rig.github.Calls())
		rig.clock.Set(refused.NextAttemptAt)
		pass(t, swept)
		require.Equal(t, 1, rig.asked(), "the pass at the record's next attempt did not ask again; calls %q", rig.github.Calls())
		require.Equal(t, 1, rig.recordOf(t, failedGUID).Attempts, "the record does not count the ask GitHub took")
	})

	for name, limit := range map[string]struct {
		file string
		wait time.Duration
	}{
		// A 429 carries Retry-After, which the sweep obeys.
		"rate-limited by a 429 and its Retry-After": {file: "ratelimit-429.txt", wait: 60 * time.Second},
		// A secondary limit with no Retry-After and requests left waits at least a minute
		// (GitHub's page "Rate limits for the REST API").
		"rate-limited by a secondary limit": {file: "ratelimit-403-secondary.txt", wait: time.Minute},
	} {
		t.Run(name+": no call before the wait ends, kept across a restart", func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, hook, withinTheKeep)
			rig.github.list = func(calls int) string {
				if calls == 1 {
					return limit.file
				}
				return ""
			}
			report := pass(t, rig.sweeper(t, "processor-a"))
			require.False(t, report.WaitUntil.Before(rig.clock.Now().Add(limit.wait)), "the sweep waits until %s, less than %s", report.WaitUntil, limit.wait)
			require.Equal(t, []string{"GET /app/hook/deliveries"}, rig.github.Calls())
			rig.clock.Advance(limit.wait / 2)
			// A process started again reads the wait from envoy_intake_state.
			pass(t, rig.sweeper(t, "processor-a"))
			require.Equal(t, []string{"GET /app/hook/deliveries"}, rig.github.Calls(), "a pass within the wait called GitHub")
			rig.clock.Set(report.WaitUntil.Add(time.Second))
			pass(t, rig.sweeper(t, "processor-a"))
			require.Greater(t, len(rig.github.Calls()), 1, "a pass after the wait did not call GitHub")
		})
	}

	t.Run("given up at 3 days: no ask, one line", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, hook, failedAt.Add(sweep.Keep+time.Minute))
		swept := rig.sweeper(t, "processor-a")
		report := pass(t, swept)
		require.Equal(t, 1, report.GaveUp)
		require.Zero(t, rig.asked(), "a delivery past GitHub's keep was asked for again")
		require.True(t, rig.recordOf(t, failedGUID).Expired, "the record of a delivery given up is not closed")
		lines := intaketest.LinesOf(t, rig.logs, sweep.GaveUpLine)
		require.Len(t, lines, 1, "one %q line:\n%s", sweep.GaveUpLine, rig.logs.String())
		require.Equal(t, hook.ID, lines[0]["hook"], "the line's hook is the webhook id: %v", lines[0])
		require.Equal(t, failedGUID, lines[0]["sender_id"], "the line's sender id: %v", lines[0])
		require.Equal(t, failedAt.Format(time.RFC3339), lines[0]["delivered_at"], "the line's delivery time: %v", lines[0])
		rig.clock.Advance(time.Minute)
		pass(t, swept)
		require.Len(t, intaketest.LinesOf(t, rig.logs, sweep.GaveUpLine), 1, "a second pass gave the delivery up again")
	})
}
