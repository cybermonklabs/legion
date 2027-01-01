package redeliver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// callsDispatch answers a sweep's call reports as Dispatch's webhook redelivery service does,
// counting a batch it counted already as nothing, and fails the requests fail names by their number,
// counted from 1. took, where set, runs as it answers a request, standing for the time the answer
// takes.
type callsDispatch struct {
	mu        sync.Mutex
	fail      func(asked int) bool
	took      func(asked int)
	asked     int
	oversized int
	failed    []string
	counted   map[string]bool
	calls     []bus.RedeliveryCall
	holds     int
}

func (d *callsDispatch) RequestDispatchRedelivery(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	if data, err := json.Marshal(request); err != nil || len(data) > bus.DispatchRedeliveryRequestBytes {
		d.oversized++
	}
	if d.fail != nil && d.fail(d.asked) {
		d.failed = append(d.failed, request.Batch)
		return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch did not answer")
	}
	if d.took != nil {
		d.took(d.asked)
	}
	if request.Operation != bus.RedeliveryCalls || request.Batch == "" || d.counted[request.Batch] {
		return bus.DispatchRedeliveryAnswer{OK: true}, nil
	}
	if d.counted == nil {
		d.counted = map[string]bool{}
	}
	d.counted[request.Batch] = true
	d.calls = append(d.calls, request.Calls...)
	d.holds += len(request.Holds)
	return bus.DispatchRedeliveryAnswer{OK: true}, nil
}

func (d *callsDispatch) counts() (asked, calls int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked, len(d.calls)
}

// sweepAnswer is GitHub's answer to a redelivery request the sweep's App client sent with the
// App's JWT to GitHub's API (githubapp.RequestAnswer.AppBearer).
func sweepAnswer() githubapp.RequestAnswer {
	return githubapp.RequestAnswer{
		Method: http.MethodPost, PathTemplate: "/app/hook/deliveries/{delivery_id}/attempts", Answer: http.StatusAccepted, Took: time.Millisecond,
		Rate: githubapp.RateHeaders{Resource: "core", Limit: 5000, Remaining: 4000, Used: 1000, Reset: 1_767_225_600,
			HasResource: true, HasLimit: true, HasRemaining: true, HasUsed: true, HasReset: true},
		AppBearer: true,
	}
}

// Finding 4 of astra's review of fc6: a listing page GitHub redirects to another origin sends
// GitHub 1 request, the 307, with the App's JWT, and the other origin 1, with no Authorization, on
// main as here; main's counter counted the 307 under the App and the other origin's answer under
// no credential (main's githubapp/rest.go:192-205). So the sweep's report tells the two apart, and
// names no URL. Here the listener's App client reads the listing, which GitHub's stand-in answers
// with a 307 to another origin that answers 200 with no deliveries. Dispatch must be sent exactly
// 2 calls, in order: the 307 with neither OtherOrigin nor NoAppBearer, then the 200 with both; and
// the other origin must be asked once, with no Authorization. Fails with the control that names
// every trip's origin GitHub's API (controls/round6/request-report-no-other-origin.patch): the 200
// comes without OtherOrigin; with the one that reports every trip of a REST call as carrying the
// App's bearer (controls/round6/request-report-every-restcall-app-bearer.patch): the 200 comes
// without NoAppBearer; and with the one that leaves the origin and the bearer out of the report
// (controls/round6/calls-report-no-origin.patch): the 200 comes with neither.
func TestTheSweepReportsATripToAnotherOriginWithNoAppBearer(t *testing.T) {
	t.Parallel()
	var asked, carried atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.Header.Get("Authorization") != "" {
			carried.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(other.Close)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != redirectedFrom {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Location", other.URL+"/elsewhere?"+r.URL.RawQuery)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	t.Cleanup(github.Close)
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cross-origin", PEM: pemText}, github.URL)
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	dispatch := &callsDispatch{}
	calls := (&Sweeper{Dispatch: dispatch, Logger: slog.New(slog.DiscardHandler)}).newSweepCalls(t.Context())
	if _, err := client.DeliveryPage(githubapp.WithRequestReport(t.Context(), calls.observe), ""); err != nil {
		t.Fatalf("the listing: %v", err)
	}
	calls.finish()
	type trip struct {
		status                   int
		otherOrigin, noAppBearer bool
	}
	var got []trip
	dispatch.mu.Lock()
	for _, call := range dispatch.calls {
		got = append(got, trip{status: call.Status, otherOrigin: call.OtherOrigin, noAppBearer: call.NoAppBearer})
	}
	dispatch.mu.Unlock()
	want := []trip{{status: http.StatusTemporaryRedirect}, {status: http.StatusOK, otherOrigin: true, noAppBearer: true}}
	if !slices.Equal(got, want) {
		t.Errorf("Dispatch was sent the calls %+v, want %+v", got, want)
	}
	if asked.Load() != 1 || carried.Load() != 0 {
		t.Errorf("the other origin was asked %d times, %d of them with Authorization, want once with none", asked.Load(), carried.Load())
	}
}

// Main's Dispatch counted each call of the sweep it ran as GitHub answered it. The listener's
// sweep sends Dispatch each batch of calls as it fills, in requests of at most
// bus.DispatchRedeliveryRequestBytes, and keeps a request Dispatch did not answer, with those
// after it, for the next send, under its batch: so each call is counted once, a failed request
// drops none after it, and an unanswered call carries its outcome. Fails with the control that
// reports the calls only when the sweep ends (controls/counter-report-only-at-end.patch).
func TestTheSweepReportsEachBatchAsItFillsAndKeepsWhatDispatchMissed(t *testing.T) {
	t.Parallel()
	dispatch := &callsDispatch{fail: func(asked int) bool { return asked == 2 }}
	s := &Sweeper{Dispatch: dispatch, Logger: slog.New(slog.DiscardHandler)}
	calls := s.newSweepCalls(t.Context())
	now := time.Now()
	calls.hold(limitstate.Limit{StartedAt: now, Until: now.Add(time.Minute)}, 1)
	const sent = 200
	for i := range sent {
		answer := sweepAnswer()
		switch i {
		case 7:
			answer.Answer, answer.Rate, answer.Unanswered = 0, githubapp.RateHeaders{}, "timeout"
		case 8:
			answer.Answer, answer.Rate, answer.Unanswered = 0, githubapp.RateHeaders{}, "canceled"
		}
		calls.observe(answer)
	}
	asked, counted := dispatch.counts()
	if asked < 3 || counted == 0 || counted >= sent {
		t.Fatalf("before the sweep ended Dispatch was asked %d times and counted %d of the %d calls, want each full batch sent as it filled",
			asked, counted, sent)
	}
	calls.finish()
	dispatch.mu.Lock()
	defer dispatch.mu.Unlock()
	if len(dispatch.calls) != sent || dispatch.holds != 1 || dispatch.oversized != 0 {
		t.Fatalf("Dispatch counted %d calls and %d holds, %d requests past %d bytes, want the %d calls and the hold, no request too large",
			len(dispatch.calls), dispatch.holds, dispatch.oversized, bus.DispatchRedeliveryRequestBytes, sent)
	}
	if len(dispatch.failed) != 1 || !dispatch.counted[dispatch.failed[0]] {
		t.Errorf("the requests Dispatch failed, %q, were not all counted later under their batch", dispatch.failed)
	}
	outcomes := map[string]int{}
	for _, call := range dispatch.calls {
		if call.Status == 0 {
			outcomes[call.Unanswered]++
		}
	}
	if len(outcomes) != 2 || outcomes["timeout"] != 1 || outcomes["canceled"] != 1 {
		t.Errorf("the unanswered calls Dispatch counted have the outcomes %v, want one timeout and one canceled", outcomes)
	}
	if kept, holds := reportSize(s.reports.kept); kept != 0 || holds != 0 {
		t.Errorf("the sweeper keeps %d calls and %d holds after Dispatch counted all of them", kept, holds)
	}
}

// While Dispatch answers no report, the sweeper keeps at most maxUnreportedCalls calls and holds,
// the newest, and sends them with its next report once Dispatch answers.
func TestTheSweepKeepsABoundedReportForTheNextSend(t *testing.T) {
	t.Parallel()
	down := true
	dispatch := &callsDispatch{}
	dispatch.fail = func(int) bool { return down }
	s := &Sweeper{Dispatch: dispatch, Logger: slog.New(slog.DiscardHandler)}
	calls := s.newSweepCalls(t.Context())
	for range 3 * maxUnreportedCalls {
		calls.observe(sweepAnswer())
	}
	calls.finish()
	kept, _ := reportSize(s.reports.kept)
	if kept == 0 || kept > maxUnreportedCalls {
		t.Fatalf("with Dispatch down the sweeper keeps %d calls, want some and at most %d", kept, maxUnreportedCalls)
	}
	dispatch.mu.Lock()
	down = false
	dispatch.mu.Unlock()
	s.newSweepCalls(t.Context()).finish()
	if _, counted := dispatch.counts(); counted != kept {
		t.Errorf("the next sweep's report counted %d calls, want the %d kept", counted, kept)
	}
	if left, _ := reportSize(s.reports.kept); left != 0 {
		t.Errorf("the sweeper keeps %d calls after Dispatch counted them", left)
	}
}

// Dispatch counts a report request once across its processes by its batch's key in the redelivery
// bucket, which the bucket's TTL removes 72 hours after Dispatch writes it, so the sweeper keeps a
// request Dispatch did not answer for less than that: it drops one it first kept maxReportAge, 71
// hours, or more ago, with a WARN line that names the calls and holds Dispatch's counter misses,
// and sends the rest. Here Dispatch answers no request while a sweep reports 3 calls and a hold;
// the sweeper's clock then moves on, Dispatch answers again, and the next sweep reports 1 call.
// Kept 70 hours 59 minutes, Dispatch must count the 4 calls and the hold, with no such line; kept
// 71 hours 1 minute, only the new call, and the line must name 3 calls and 1 hold at WARN. Fails
// with the control that keeps a request however long ago it was kept
// (controls/round4/calls-keep-past-71-hours.patch).
func TestTheSweepDropsAReportItKeptFor71Hours(t *testing.T) {
	t.Parallel()
	const dropped = "webhook redelivery GitHub calls not counted in Dispatch's GitHub rate counter: Dispatch took none of their reports in the time the sweeper keeps them"
	for _, row := range []struct {
		name         string
		after        time.Duration
		calls, holds int
		drops        bool
	}{
		{name: "kept 70 hours 59 minutes", after: maxReportAge - time.Minute, calls: 4, holds: 1},
		{name: "kept 71 hours 1 minute", after: maxReportAge + time.Minute, calls: 1, holds: 0, drops: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			down := true
			dispatch := &callsDispatch{}
			dispatch.fail = func(int) bool { return down }
			clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
			var logs bytes.Buffer
			s := &Sweeper{Dispatch: dispatch, Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Clock: clock}
			calls := s.newSweepCalls(t.Context())
			now := clock.Now()
			calls.hold(limitstate.Limit{StartedAt: now, Until: now.Add(time.Minute)}, 1)
			for range 3 {
				calls.observe(sweepAnswer())
			}
			calls.finish()
			if kept, holds := reportSize(s.reports.kept); kept != 3 || holds != 1 {
				t.Fatalf("UNKNOWN: with Dispatch down the sweeper keeps %d calls and %d holds, want 3 and 1", kept, holds)
			}
			clock.Advance(row.after)
			dispatch.mu.Lock()
			down = false
			dispatch.mu.Unlock()
			next := s.newSweepCalls(t.Context())
			next.observe(sweepAnswer())
			next.finish()
			dispatch.mu.Lock()
			counted, holds := len(dispatch.calls), dispatch.holds
			dispatch.mu.Unlock()
			if counted != row.calls || holds != row.holds {
				t.Errorf("%s after the sweeper kept 3 calls and a hold, Dispatch counted %d calls and %d holds, want %d and %d",
					row.after, counted, holds, row.calls, row.holds)
			}
			line, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool { return line["msg"] == dropped })
			if found != row.drops || found && (line["level"] != "WARN" || line["calls"] != float64(3) || line["holds"] != float64(1)) {
				t.Errorf("the line %q is %v (found %t), want it found %t, at WARN with calls 3 and holds 1", dropped, line, found, row.drops)
			}
			if left, _ := reportSize(s.reports.kept); left != 0 {
				t.Errorf("the sweeper keeps %d calls after Dispatch answered", left)
			}
		})
	}
}

// The sweeper reads its clock as each kept request is about to go out, so no request goes out past
// maxReportAge however long Dispatch took to answer the requests before it. Here Dispatch answers
// no request while a sweep reports a hold and 3 calls, two requests the sweeper keeps; the
// sweeper's clock then moves on to a second short of maxReportAge, Dispatch answers again, and the
// next sweep reports 1 call, with Dispatch's answer to the first request it sends, the hold's,
// taking 2 seconds. Dispatch must count the hold and the new call, not the 3 calls, whose request
// was maxReportAge and a second old when it would have gone out, and the drop's line must name 3
// calls and 0 holds at WARN. Fails with the control that reads the clock once a send
// (controls/round4/calls-age-read-once-per-send.patch): the 3 calls go out past maxReportAge and
// are counted.
func TestAKeptReportThatComesOfAgeDuringASendIsDropped(t *testing.T) {
	t.Parallel()
	const dropped = "webhook redelivery GitHub calls not counted in Dispatch's GitHub rate counter: Dispatch took none of their reports in the time the sweeper keeps them"
	down := true
	clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	start := clock.Now()
	dispatch := &callsDispatch{}
	dispatch.fail = func(int) bool { return down }
	dispatch.took = func(asked int) {
		if asked == 2 {
			clock.Advance(2 * time.Second)
		}
	}
	var logs bytes.Buffer
	s := &Sweeper{Dispatch: dispatch, Logger: slog.New(slog.NewJSONHandler(&logs, nil)), Clock: clock}
	calls := s.newSweepCalls(t.Context())
	calls.hold(limitstate.Limit{StartedAt: start, Until: start.Add(time.Minute)}, 1)
	for range 3 {
		calls.observe(sweepAnswer())
	}
	calls.finish()
	if kept := s.reports.kept; len(kept) != 2 || len(kept[0].request.Holds) != 1 || len(kept[1].request.Calls) != 3 {
		t.Fatalf("UNKNOWN: with Dispatch down the sweeper keeps %+v, want 2 requests, the hold's, then the 3 calls'", kept)
	}
	clock.Advance(maxReportAge - time.Second)
	dispatch.mu.Lock()
	down = false
	dispatch.mu.Unlock()
	next := s.newSweepCalls(t.Context())
	next.observe(sweepAnswer())
	next.finish()
	if at := clock.Now().Sub(start); at != maxReportAge+time.Second {
		t.Fatalf("UNKNOWN: the sweeper's clock reads %v after the send, want %v: Dispatch's answer to the hold's request took no time", at, maxReportAge+time.Second)
	}
	dispatch.mu.Lock()
	counted, holds := len(dispatch.calls), dispatch.holds
	dispatch.mu.Unlock()
	if counted != 1 || holds != 1 {
		t.Errorf("Dispatch counted %d calls and %d holds, want 1 and 1, the new call and the hold: the 3 calls' request was %v old when it would have gone out",
			counted, holds, maxReportAge+time.Second)
	}
	line, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool { return line["msg"] == dropped })
	if !found || line["level"] != "WARN" || line["calls"] != float64(3) || line["holds"] != float64(0) {
		t.Errorf("the line %q is %v (found %t), want it at WARN with calls 3 and holds 0", dropped, line, found)
	}
	if left, _ := reportSize(s.reports.kept); left != 0 {
		t.Errorf("the sweeper keeps %d calls after Dispatch answered", left)
	}
}
