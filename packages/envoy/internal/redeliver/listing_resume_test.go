package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *harness) failSpread(failed ...int) []githubtest.Delivery {
	now := h.clock.Now()
	gap := 3 * time.Minute / 1000
	h.closeRecord("guid-closed-filler")
	var deliveries []githubtest.Delivery
	for slot := range 1000 {
		at := now.Add(-3*time.Minute + time.Duration(slot)*gap)
		if slices.Contains(failed, slot) {
			deliveries = append(deliveries, h.deliverAt(fmt.Sprintf("guid-failed-%d", slot), "check_run", http.StatusServiceUnavailable, at))
			continue
		}
		h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, at)
	}
	slices.Reverse(deliveries)
	return deliveries
}

func (h *harness) dueFromTheIndexAlone() githubtest.Delivery {
	h.t.Helper()
	retry := h.deliverAt("guid-retry", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	h.webhook.Refuse(retry.ID, http.StatusUnprocessableEntity)
	h.toTheLongestBackoff()
	h.webhook.Refuse(retry.ID, 0)
	h.clock.Advance(time.Hour)
	return retry
}

func requestsOf(requests []int64, id int64) int {
	n := 0
	for _, requested := range requests {
		if requested == id {
			n++
		}
	}
	return n
}

func TestADueRetryKeepsItsShareOfTheAppsBudget(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	retry := h.dueFromTheIndexAlone()
	now := h.clock.Now()
	h.failClosedEvenly(28*235, "guid-closed-filler", now.Add(-4*time.Minute), now.Add(-time.Second))
	h.webhook.SetRateBudget(50)
	before := requestsOf(h.requests(), retry.ID)
	runningSweep(h.sweeper())
	if got := requestsOf(h.requests(), retry.ID) - before; got != 1 {
		t.Fatalf("the sweep that listed down to the budget's floor sent %d requests for the due retry, want 1:\n%s", got, h.logs)
	}
}

func TestADueRetryIsRequestedWhenALaterListingPageFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	retry := h.dueFromTheIndexAlone()
	now := h.clock.Now()
	h.failClosedEvenly(300, "guid-closed-filler", now.Add(-4*time.Minute), now.Add(-time.Second))
	h.webhook.FailListingAfter(1, http.StatusServiceUnavailable)
	before := requestsOf(h.requests(), retry.ID)
	report, err := h.sweeper().Sweep(context.Background())
	if err == nil || report.Complete {
		t.Fatalf("the sweep whose second listing page failed returned %v and complete %t, want an error and an incomplete sweep", err, report.Complete)
	}
	if got := requestsOf(h.requests(), retry.ID) - before; got != 1 {
		t.Fatalf("the sweep whose second listing page failed sent %d requests for the due retry, want 1", got)
	}
}

func TestAnExpiredDeliveryIsDecidedAfterTheLiveOnes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	old := h.deliverAt("guid-old", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	h.webhook.Refuse(old.ID, http.StatusUnprocessableEntity)
	h.sweep()
	h.clock.Advance(72 * time.Hour)
	h.deliverAt("guid-live", "pull_request", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	sweeper := h.sweeper()
	sweeper.MaxRequests = 1
	report := runSweep(t, sweeper)
	position := map[string]int{}
	for i, decision := range report.Decisions {
		position[decision.GUID] = i
	}
	live, liveOK := position["guid-live"]
	expired, expiredOK := position["guid-old"]
	if !liveOK || !expiredOK || live > expired || outcome(report, "guid-old") != redeliver.Expired {
		t.Fatalf("decisions %+v: want guid-live decided before guid-old, which expired", report.Decisions)
	}
}

func ids(deliveries []githubtest.Delivery) []int64 {
	var ids []int64
	for _, delivery := range deliveries {
		ids = append(ids, delivery.ID)
	}
	return ids
}

func (h *harness) due(guid, event string, status, asked int, age time.Duration) githubtest.Delivery {
	h.t.Helper()
	now := h.clock.Now().UTC()
	failed := h.deliverAt(guid, event, status, now.Add(-age))
	entry := redeliver.PendingKey(now.Add(-time.Minute), guid)
	stored := map[string]any{
		"attempts": asked, "refusals": 0, "first_delivered_at": failed.DeliveredAt, "delivery": failed, "pending": entry,
	}
	if asked > 0 {
		stored["last_attempt_at"], stored["next_attempt_at"] = now.Add(-2*time.Hour), now.Add(-time.Minute)
	}
	value, err := json.Marshal(stored)
	if err != nil {
		h.t.Fatalf("encode the record of %s: %v", guid, err)
	}
	if _, err := h.state.Create("guid."+guid, value); err != nil {
		h.t.Fatalf("write the record of %s: %v", guid, err)
	}
	if _, err := h.state.Put(entry, nil); err != nil {
		h.t.Fatalf("write the index entry of %s: %v", guid, err)
	}
	return failed
}

func (h *harness) sweptUpToNow() {
	h.t.Helper()
	at := h.clock.Now().UTC().Format(time.RFC3339)
	for key, value := range map[string]string{"cursor": fmt.Sprintf(`{"at":%q,"indexed":true}`, at), "index": fmt.Sprintf(`{"at":%q}`, at)} {
		if _, err := h.state.Put(key, []byte(value)); err != nil {
			h.t.Fatalf("write the %s an earlier sweep left: %v", key, err)
		}
	}
}

func TestADeliveryNeverAskedForIsRequestedBeforeFourHundredRepeats(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, event   string
		status, never int
	}{
		{"repeats last answered 422", "check_run", http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
		{"repeats last answered 503", "pull_request", http.StatusServiceUnavailable, http.StatusServiceUnavailable},
		{"every delivery last answered 422", "workflow_job", http.StatusUnprocessableEntity, http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweptUpToNow()
			for i := range 400 {
				h.due(fmt.Sprintf("guid-repeat-%03d", i), "pull_request", tc.status, 3, 10*time.Hour+time.Duration(i)*time.Second)
			}
			never := h.due("guid-never", tc.event, tc.never, 0, time.Hour)
			report := h.sweep()
			got := h.requests()
			if len(got) != 300 || got[0] != never.ID {
				t.Fatalf("the sweep sent %d requests, the one never asked for at place %d of them; want 300 with it first", len(got), slices.Index(got, never.ID))
			}
			if report.Listed != 0 || report.IndexEntries != 401 || !report.Capped {
				t.Fatalf("the sweep listed %d failures, read %d index entries and was capped %t; want none, 401 and true: the records alone say what was asked for", report.Listed, report.IndexEntries, report.Capped)
			}
		})
	}
}

func TestASweepAsksForEveryEventBeforeCIResultsAndForExpiringCIResultsBeforeNewOnes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	const down, refused = http.StatusServiceUnavailable, http.StatusUnprocessableEntity
	last := []githubtest.Delivery{
		h.due("guid-422-job", "workflow_job", refused, 0, 70*time.Hour),
		h.due("guid-422-push", "push", refused, 0, 69*time.Hour),
		h.due("guid-422-check", "check_run", refused, 0, 5*time.Hour),
		h.due("guid-422-job-new", "workflow_job", refused, 0, 4*time.Hour),
		h.due("guid-422-pr-asked", "pull_request", refused, 5, 71*time.Hour),
	}
	before := []githubtest.Delivery{
		h.due("guid-push", "push", down, 0, 9*time.Hour),
		h.due("guid-review", "pull_request_review", down, 0, 8*time.Hour),
		h.due("guid-run", "workflow_run", down, 0, 7*time.Hour),
		h.due("guid-comment", "issue_comment", down, 0, 6*time.Hour),
		h.due("guid-pr-asked", "pull_request", down, 1, 60*time.Hour),
		h.due("guid-push-asked", "push", down, 9, 50*time.Hour),
		h.due("guid-suite-expiring", "check_suite", down, 0, 71*time.Hour),
		h.due("guid-job-expiring", "workflow_job", down, 0, 48*time.Hour+time.Minute),
	}
	after := []githubtest.Delivery{
		h.due("guid-check", "check_run", down, 0, 20*time.Hour),
		h.due("guid-job", "workflow_job", down, 0, 47*time.Hour),
		h.due("guid-check-asked", "check_run", down, 1, 65*time.Hour),
		h.due("guid-job-asked", "workflow_job", down, 1, 3*time.Hour),
	}
	gone := h.due("guid-gone", "push", down, 0, 73*time.Hour)
	listed := h.deliverAt("guid-check-new", "check_run", down, h.clock.Now().Add(-time.Minute))
	want := slices.Concat(ids(before), []int64{listed.ID}, ids(after), ids(last))

	runningSweep(h.sweeper())
	if got := h.requests(); !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: events before CI results and 422 last; in each group what was never asked for first; then the oldest first, but of the CI results with more than 24 hours left the newest first", got, want)
	}
	if requested(h.requests(), gone.ID) != 0 {
		t.Fatalf("the sweep asked for %d, which GitHub no longer keeps", gone.ID)
	}
	line := []string{
		" due_events=6 ", " due_ci_results=7 ", " due_answered_422=5 ",
		" expired_events=1 ", " expired_ci_results=0 ", " expired_answered_422=0 ", " capped=false",
	}
	if h.logs.count("webhook redelivery sweep", line...) != 1 {
		t.Fatalf("the pass line does not carry %v:\n%s", line, h.logs)
	}
}

func TestADeliveryAnswered422WaitsUpToTwelveHoursAndIsAskedForUntilItExpires(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusUnprocessableEntity })
	first := h.clock.Now()
	h.deliverAt("guid-refused", "check_run", http.StatusServiceUnavailable, first)
	counting := &countingBucket{KeyValue: h.state.WatchHandle()}
	sweep := func() redeliver.Outcome {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.Open = func(context.Context) (envoybustest.KeyValue, error) {
			return envoybustest.NewKeyValue(h.state.Legacy(), counting, h.state.Streams()), nil
		}
		return outcome(runSweep(t, sweeper), "guid-refused")
	}
	if got := sweep(); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}

	due, expires := first, first.Add(72*time.Hour)
	for i, wait := range []time.Duration{
		2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, 64 * time.Minute,
		128 * time.Minute, 256 * time.Minute, 512 * time.Minute, 12 * time.Hour, 12 * time.Hour, 12 * time.Hour,
		12 * time.Hour, 12 * time.Hour, 12 * time.Hour,
	} {
		due = due.Add(nineTenths(wait))
		if last := expires.Add(-redeliver.Interval); due.After(last) {
			due = last
		}
		h.clock.Set(due.Add(-time.Minute))
		if got := sweep(); got == redeliver.Redelivered {
			t.Fatalf("a minute before age %s, request %d was sent; want it a backoff of %s after the one before", due.Sub(first), i+2, wait)
		}
		scans, _ := counting.counts()
		h.clock.Set(due)
		if got := sweep(); got != redeliver.Redelivered {
			t.Fatalf("at age %s: outcome %q, want %q, request %d a backoff of %s after the one before", due.Sub(first), got, redeliver.Redelivered, i+2, wait)
		}
		if after, _ := counting.counts(); after != scans {
			t.Fatalf("at age %s the sweep read the whole bucket; want the index alone to bring the delivery back", due.Sub(first))
		}
	}
	h.clock.Set(expires)
	if got := sweep(); got != redeliver.Expired {
		t.Fatalf("72 hours after the first attempt: outcome %q, want %q", got, redeliver.Expired)
	}
}

func TestTheAnswerToARepeatDecidesHowLongTheNextOneWaits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		before, last int
		want         time.Duration
	}{
		{"503 after 422", http.StatusUnprocessableEntity, http.StatusServiceUnavailable, time.Hour},
		{"422 after 503", http.StatusServiceUnavailable, http.StatusUnprocessableEntity, 256 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweptUpToNow()
			asked := h.clock.Now()
			failed := h.due("guid-repeat", "check_run", tc.before, 7, 10*time.Hour)
			h.webhook.SetRedeliver(func(githubtest.Attempt) int { return tc.last })
			if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered {
				t.Fatalf("the due repeat: outcome %q, want %q", got, redeliver.Redelivered)
			}
			h.clock.Advance(redeliver.Interval)
			h.sweep()
			want := asked.Add(nineTenths(tc.want)).UTC()
			if got := h.record("", failed.GUID)["next_attempt_at"]; got != want.Format(time.RFC3339) {
				t.Fatalf("after 8 requests, the last answered %d, the next is due at %v, want %s, nine tenths of %s on", tc.last, got, want.Format(time.RFC3339), tc.want)
			}
			if entries := h.indexEntries(failed.GUID); entries != 1 {
				t.Fatalf("the delivery has %d index entries, want one: %v", entries, h.keys())
			}
		})
	}
}

func TestADeliveryWhoseClaimEndedUnansweredIsIndexedAtItsNextRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	now := h.clock.Now().UTC()
	failed := h.due("guid-claimed", "check_run", http.StatusServiceUnavailable, 8, 10*time.Hour)
	stored := h.record("", failed.GUID)
	stored["in_flight"], stored["claimed_at"] = true, now.Add(-2*time.Minute)
	value, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("encode the claimed record: %v", err)
	}
	if _, err := h.state.Put("guid."+failed.GUID, value); err != nil {
		t.Fatalf("write the claimed record: %v", err)
	}
	h.deliverAt(failed.GUID, failed.Event, http.StatusUnprocessableEntity, now.Add(-time.Minute))

	if got := outcome(h.sweep(), failed.GUID); got != redeliver.Waiting || len(h.requests()) != 0 {
		t.Fatalf("outcome %q after requests %v, want %q and none: 422 after 8 requests waits longer than the two hours since the last", got, h.requests(), redeliver.Waiting)
	}
	next := now.Add(-2 * time.Hour).Add(nineTenths(256 * time.Minute))
	if got, want := h.pendingOf(failed.GUID), redeliver.PendingKey(next, failed.GUID); got != want || h.indexEntries(failed.GUID) != 1 {
		t.Fatalf("the index holds %q and %d entries of the delivery, want %q alone, the minute its next request is due", got, h.indexEntries(failed.GUID), want)
	}
}

func TestADeliveryAnswered422InItsLastTwoMinutesIsAskedForByThePassThatFindsIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweptUpToNow()
	failed := h.due("guid-late", "check_run", http.StatusServiceUnavailable, 7, 72*time.Hour-time.Minute)
	newest := h.deliverAt(failed.GUID, failed.Event, http.StatusUnprocessableEntity, h.clock.Now().Add(-time.Minute))
	sweeper, _ := h.sweeperOver(refusingCall{call: "Get", prefix: "guid." + failed.GUID}.running(h.state.Legacy(), func() { h.clock.Advance(time.Second) }))
	if got := outcome(runSweep(t, sweeper), failed.GUID); got != redeliver.Redelivered || !slices.Equal(h.requests(), []int64{newest.ID}) {
		t.Fatalf("outcome %q after requests %v, want %q and one request of %d: the next pass finds the delivery expired", got, h.requests(), redeliver.Redelivered, newest.ID)
	}
}

func TestARequestLeavesOnlyUnderAClaimThatStillRuns(t *testing.T) {
	t.Parallel()
	late := func(h *harness, guid string) *redeliver.Sweeper {
		var once sync.Once
		sweeper, _ := h.sweeperOver(refusingCall{call: "Update", prefix: "guid." + guid}.running(h.state.Legacy(), func() {
			once.Do(func() { h.clock.Advance(90 * time.Second) })
		}))
		return sweeper
	}

	t.Run("a second sweep leaves the delivery alone", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-late-claim", "push", http.StatusServiceUnavailable, 1, time.Hour)
		type answer struct {
			report redeliver.Report
			err    error
		}
		second := make(chan answer, 1)
		var asked atomic.Bool
		h.webhook.SetRedeliver(func(githubtest.Attempt) int {
			if asked.CompareAndSwap(false, true) {
				report, err := h.sweeper().SweepSince(t.Context(), 3*time.Hour, false)
				second <- answer{report, err}
			}
			return http.StatusOK
		})
		if got := outcome(runSweep(t, late(h, failed.GUID)), failed.GUID); got != redeliver.Redelivered {
			t.Fatalf("outcome %q, want %q", got, redeliver.Redelivered)
		}
		got := testwait.Receive(t, "the second sweep to end", second)
		if got.err != nil || outcome(got.report, failed.GUID) != redeliver.ClaimedElsewhere || !slices.Equal(h.requests(), []int64{failed.ID}) {
			t.Fatalf("the sweep that ran while GitHub answered decided %q (%v), after requests %v; want %q and one request of %d", outcome(got.report, failed.GUID), got.err, h.requests(), redeliver.ClaimedElsewhere, failed.ID)
		}
		if attempts := h.record("", failed.GUID)["attempts"]; attempts != json.Number("2") {
			t.Fatalf("the record counts %v requests, want 2", attempts)
		}
	})

	t.Run("a delivery that expires while its claim is written", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-expiring", "push", http.StatusServiceUnavailable, 1, 72*time.Hour-30*time.Second)
		if got := outcome(runSweep(t, late(h, failed.GUID)), failed.GUID); got != redeliver.Expired || len(h.requests()) != 0 {
			t.Fatalf("outcome %q after requests %v, want %q and none: GitHub no longer keeps the delivery", got, h.requests(), redeliver.Expired)
		}
		if stored := h.record("", failed.GUID); stored["expired"] != true || stored["in_flight"] != nil || h.indexEntries(failed.GUID) != 0 {
			t.Fatalf("the record is %v with %d index entries, want it expired, unclaimed and out of the index", stored, h.indexEntries(failed.GUID))
		}
	})

	t.Run("a sweep that is stopped just after its claim", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-just-claimed", "push", http.StatusServiceUnavailable, 1, time.Hour)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		sweeper, _ := h.sweeperOver(refusingCall{call: "Update", prefix: "guid." + failed.GUID}.running(h.state.Legacy(), stop))
		_, err := sweeper.Sweep(ctx)
		if !errors.Is(err, context.Canceled) || len(h.requests()) != 0 {
			t.Fatalf("the stopped sweep answered %v after requests %v; want %v and no request", err, h.requests(), context.Canceled)
		}
		if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered || !slices.Equal(h.requests(), []int64{failed.ID}) {
			t.Fatalf("the sweep that follows at once: outcome %q, requests %v; want %q and one request of %d", got, h.requests(), redeliver.Redelivered, failed.ID)
		}
	})

	t.Run("a sweep that is stopped while every claim it writes is late", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-stopped", "push", http.StatusServiceUnavailable, 1, time.Hour)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		claims := 0
		sweeper, _ := h.sweeperOver(refusingCall{call: "Update", prefix: "guid." + failed.GUID}.running(h.state.Legacy(), func() {
			if claims++; claims == 2 {
				stop()
			}
			if claims <= 5 {
				h.clock.Advance(90 * time.Second)
			}
		}))
		_, err := sweeper.Sweep(ctx)
		if !errors.Is(err, context.Canceled) || claims > 3 || len(h.requests()) != 0 {
			t.Fatalf("the stopped sweep answered %v after %d writes of the record and requests %v; want %v, no third claim and no request", err, claims, h.requests(), context.Canceled)
		}
		if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered || !slices.Equal(h.requests(), []int64{failed.ID}) {
			t.Fatalf("the next sweep: outcome %q, requests %v; want %q and one request of %d, since the stopped sweep gave its claim back", got, h.requests(), redeliver.Redelivered, failed.ID)
		}
	})
}

type roundTrips func(*http.Request) (*http.Response, error)

func (f roundTrips) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cutOffBody struct{ stop func() }

func (b cutOffBody) Read([]byte) (int, error) {
	b.stop()
	return 0, context.Canceled
}

func (cutOffBody) Close() error { return nil }

// stoppingGitHub stops its sweep as the sweep sends its request, so the request is open when the
// sweep's context ends.
type stoppingGitHub struct {
	redeliver.GitHub
	stop func()
}

func (g stoppingGitHub) Redeliver(ctx context.Context, id int64) error {
	g.stop()
	return g.GitHub.Redeliver(ctx, id)
}

func TestASweepThatIsStoppedLeavesItsDeliveryToTheNextOne(t *testing.T) {
	t.Parallel()

	t.Run("while its request is open", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-cut-off", "push", http.StatusServiceUnavailable, 1, time.Hour)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		sweeper := h.sweeper()
		sweeper.GitHub = stoppingGitHub{h.client, stop}
		if _, err := sweeper.Sweep(ctx); !errors.Is(err, context.Canceled) || len(h.requests()) != 0 {
			t.Fatalf("the stopped sweep answered %v after requests %v; want %v and no request that arrived", err, h.requests(), context.Canceled)
		}
		if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered {
			t.Fatalf("the sweep that follows at once: outcome %q, want %q, since GitHub refused nothing", got, redeliver.Redelivered)
		}
	})

	t.Run("but not once GitHub's refusal of it has arrived", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		failed := h.due("guid-refused", "push", http.StatusServiceUnavailable, 1, time.Hour)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		answering := roundTrips(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost {
				return http.DefaultTransport.RoundTrip(r)
			}
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: cutOffBody{stop}, Request: r}, nil
		})
		client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, h.webhook.URL(),
			githubapp.WithHTTPClient(&http.Client{Transport: answering}))
		if err != nil {
			t.Fatalf("App client: %v", err)
		}
		sweeper := h.sweeper()
		sweeper.GitHub = client
		_, _ = sweeper.Sweep(ctx)
		if ctx.Err() == nil {
			t.Fatal("the sweep read no refusal, so nothing stopped it")
		}
		if h.sweep(); len(h.requests()) != 0 {
			t.Fatalf("the sweep that follows at once asked for %v, want nothing: GitHub refused the request, and the delivery waits its back-off", h.requests())
		}
		h.clock.Advance(backoffs[1])
		if got := outcome(h.sweep(), failed.GUID); got != redeliver.Redelivered {
			t.Fatalf("the sweep after the back-off: outcome %q, want %q", got, redeliver.Redelivered)
		}
	})

	t.Run("and that cannot write its claim back claims no other", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.sweptUpToNow()
		for _, guid := range []string{"guid-claimed", "guid-behind-it"} {
			h.due(guid, "push", http.StatusServiceUnavailable, 1, time.Hour)
		}
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		writes := 0
		sweeper, _ := h.sweeperOver(refusingCall{KeyValue: h.state.Legacy(), call: "Update", prefix: "guid.", when: func() bool {
			writes++
			stop()
			return writes > 1
		}})
		if _, err := sweeper.Sweep(ctx); !errors.Is(err, context.Canceled) || writes != 2 {
			t.Fatalf("the stopped sweep answered %v after %d writes of a record; want %v after its claim and the claim's undoing", err, writes, context.Canceled)
		}
	})
}

func TestThePassLineCountsTheOpenDeliveriesLastAnswered422(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(attempt githubtest.Attempt) int {
		if attempt.GUID == "guid-down" {
			return http.StatusServiceUnavailable
		}
		return http.StatusUnprocessableEntity
	})
	for _, guid := range []string{"guid-down", "guid-refused-a", "guid-refused-b"} {
		h.fail(guid, http.StatusServiceUnavailable, time.Minute)
	}
	h.sweep()
	h.clock.Advance(time.Minute)
	h.sweep()
	h.clock.Advance(redeliver.Lookback)
	counted := h.clock.Now().UTC().Format(time.RFC3339)
	sweeper := h.sweeper()
	for range 2 {
		runningSweep(sweeper)
		h.clock.Advance(time.Minute)
	}
	if got := h.logs.count("webhook redelivery sweep", " open_answered_422=2 ", " open_answered_422_at="+counted); got != 2 {
		t.Fatalf("%d pass lines carry the two open deliveries last answered 422, counted at %s; want 2:\n%s", got, counted, h.logs)
	}
}

func TestASweepRedeliversExpiringPullRequestsAndWorkflowRunsBeforeTheBulkBacklog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	h.deliverAt("guid-expired", "pull_request", http.StatusServiceUnavailable, now.Add(-72*time.Hour-time.Second))
	workflow := h.deliverAt("guid-workflow", "workflow_run", http.StatusServiceUnavailable, now.Add(-72*time.Hour+time.Minute))
	pullRequest := h.deliverAt("guid-pr", "pull_request", http.StatusServiceUnavailable, now.Add(-71*time.Hour))
	newerPR := h.deliverAt("guid-newer-pr", "pull_request", http.StatusServiceUnavailable, now.Add(-2*time.Hour))
	for i := range 900 {
		h.deliverAt(fmt.Sprintf("guid-bulk-%03d", i), "workflow_job", http.StatusServiceUnavailable, now.Add(-time.Hour+time.Duration(i)*time.Second))
	}
	newest := h.deliverAt("guid-newest-bulk", "check_run", http.StatusServiceUnavailable, now.Add(-time.Minute))
	h.clock.Set(now.Add(-30 * time.Second))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	if err := h.client.Redeliver(t.Context(), workflow.ID); err != nil {
		t.Fatalf("record a newer failed attempt of the same workflow delivery: %v", err)
	}
	log := h.webhook.Log()
	workflowRetry := log[len(log)-1]
	h.webhook.SetRedeliver(nil)
	h.clock.Set(now)

	report := h.sweep()
	got := h.requests()[1:]
	want := []int64{workflowRetry.ID, pullRequest.ID, newerPR.ID, newest.ID}
	if len(got) != 300 || report.Count(redeliver.Redelivered) != 300 || !slices.Equal(got[:min(len(got), len(want))], want) {
		t.Fatalf("first sweep listed %d pages and sent %d requests (%d accepted) starting %v; want 300 accepted requests starting %v (oldest priority deliveries first, then other events)",
			report.ListingRequests, len(got), report.Count(redeliver.Redelivered), got[:min(len(got), len(want))], want)
	}
	if report.ListingRequests < 10 {
		t.Fatalf("first sweep listed %d pages, want at least 10 to reach the older failures", report.ListingRequests)
	}
}

func TestAPriorityDeliveryBeyondTheDiscoveryCapIsRedeliveredOnTheThirdSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	workflow := h.deliverAt("guid-old-workflow", "workflow_run", http.StatusServiceUnavailable, now.Add(-72*time.Hour+5*time.Minute))
	pullRequest := h.deliverAt("guid-old-pr", "pull_request", http.StatusServiceUnavailable, now.Add(-72*time.Hour+7*time.Minute))
	for i := range 200 {
		h.deliverAt(fmt.Sprintf("guid-bulk-%03d", i), "check_suite", http.StatusServiceUnavailable, now.Add(-time.Hour+time.Duration(i)*time.Second))
	}

	for sweep := range 3 {
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 1
		before := len(h.requests())
		report := runSweep(t, s)
		got := h.requests()[before:]
		if sweep < 2 && (report.Complete || len(got) != 1 || got[0] == workflow.ID) {
			t.Fatalf("sweep %d: complete %t, requests %v; want one bulk request and an unfinished listing", sweep+1, report.Complete, got)
		}
		if sweep == 2 && !slices.Equal(got, []int64{workflow.ID}) {
			t.Fatalf("third sweep requested %v, want workflow %d before expiry", got, workflow.ID)
		}
		h.clock.Advance(redeliver.Interval)
	}
	h.deliverAt("guid-fresh-bulk", "check_suite", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Second))
	s := h.sweeper()
	s.MaxRequests = 1
	before := len(h.requests())
	if report := runSweep(t, s); outcome(report, pullRequest.GUID) != redeliver.Redelivered {
		t.Fatalf("fourth sweep requested %v, want queued pull request %d before expiry", h.requests()[before:], pullRequest.ID)
	}
}

func TestAFullListingHeadDoesNotStarveAnOlderWorkflowRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	old := h.deliverAt("guid-old-workflow", "workflow_run", http.StatusServiceUnavailable, now.Add(-70*time.Hour))
	for i := range 300 {
		h.deliverAt(fmt.Sprintf("guid-backlog-%04d", i), "check_suite", http.StatusServiceUnavailable, now.Add(-69*time.Hour+time.Duration(i)*time.Second))
	}
	for sweep := range 60 {
		at := h.clock.Now()
		for i := range 150 {
			h.deliverAt(fmt.Sprintf("guid-fresh-%03d-%03d", sweep, i), "check_suite", http.StatusServiceUnavailable, at.Add(-time.Minute+time.Duration(i)*100*time.Millisecond))
		}
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 5
		runSweep(t, s)
		if slices.Contains(h.requests(), old.ID) {
			t.Logf("sweep %d asked for the workflow_run at age %s, before GitHub's 72 hours", sweep+1, h.clock.Now().Sub(now)+70*time.Hour)
			return
		}
		h.clock.Advance(redeliver.Interval)
	}
	t.Fatalf("after 60 sweeps (%s) the 70-hour-old workflow_run was never asked for", h.clock.Now().Sub(now))
}

func TestTheOlderListingStretchKeepsItsPlaceBetweenTurns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	for i := range 400 {
		failed := h.deliverAt(fmt.Sprintf("guid-backlog-%03d", i), "check_suite", http.StatusServiceUnavailable, start.Add(-time.Hour+time.Duration(i)*time.Second))
		h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
	}
	type stretch struct {
		Next  string    `json:"next"`
		Bound time.Time `json:"bound"`
	}
	readOwed := func() []stretch {
		t.Helper()
		entry, err := h.state.Get("listing")
		if err != nil {
			t.Fatal(err)
		}
		var progress struct {
			Owed []stretch `json:"owed"`
		}
		if err := json.Unmarshal(entry.Value(), &progress); err != nil {
			t.Fatal(err)
		}
		return progress.Owed
	}
	sweep := func() []string {
		t.Helper()
		s := h.sweeper()
		s.MaxDecisions = 100
		s.MaxRequests = 5
		before := h.webhook.Listings()
		runSweep(t, s)
		return h.webhook.ListingCursors()[before:]
	}
	addHead := func(batch int) {
		t.Helper()
		h.clock.Advance(redeliver.Interval)
		for i := range 150 {
			failed := h.deliverAt(fmt.Sprintf("guid-head-%d-%03d", batch, i), "check_suite", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute+time.Duration(i)*100*time.Millisecond))
			h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
		}
	}
	sweep()
	owed := readOwed()
	if len(owed) != 1 || owed[0].Next == "" {
		t.Fatalf("the first sweep left %+v, want one unfinished stretch with a page link", owed)
	}
	older := owed[0]
	addHead(1)
	if got := sweep(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the first sweep with saved work read cursors %q, want only the head", got)
	}
	owed = readOwed()
	if len(owed) != 2 || owed[1] != older {
		t.Errorf("the head left %+v, want the older stretch kept at %+v", owed, older)
	}

	link, err := url.Parse(older.Next)
	if err != nil || link.Query().Get("cursor") == "" {
		t.Fatalf("parse the older stretch's page link %q: %v", older.Next, err)
	}
	addHead(2)
	if got, want := sweep(), []string{link.Query().Get("cursor")}; !slices.Equal(got, want) {
		t.Fatalf("the next sweep read cursors %q, want only the older stretch at %q", got, want)
	}
	owed = readOwed()
	if len(owed) != 2 || owed[1].Next == older.Next || !owed[1].Bound.Equal(older.Bound) {
		t.Fatalf("reading the older stretch left %+v, want its next page at the same bound %s", owed, older.Bound)
	}
	older = owed[1]

	addHead(3)
	if got := sweep(); !slices.Equal(got, []string{""}) {
		t.Fatalf("the next sweep read cursors %q, want only the head", got)
	}
	owed = readOwed()
	if len(owed) < 2 || owed[len(owed)-1] != older {
		t.Fatalf("the head left %+v, want the older stretch kept at %+v", owed, older)
	}
}

// A listing keeps at most two stretches owed, as main's did, and a resumed sweep takes up those two
// pages alone. Main's sweep saved the stretch its head left unfinished together with the newer
// stretch it had taken up, as one stretch from the head's page down to the older of their bounds,
// and the oldest stretch as the second (saveProgress); its resume read Owed[0] and the last of
// Owed, so it asked GitHub for no page at a cursor saved between them. Here each sweep is cut short
// by its decisions, as in TestTheOlderListingStretchKeepsItsPlaceBetweenTurns: the second sweep
// leaves its head's pages and the first sweep's stretch owed, the third moves that oldest stretch,
// and the fourth cuts its own head short with both still owed. It must leave two stretches, its
// head's page bounded where the second sweep's head stretch was and the oldest as the third sweep
// left it; a sweep with no cap then asks GitHub for each of those two saved pages once. Fails if
// the listing keeps a third stretch between them, whose page a resume asks GitHub for where main
// asked for none.
func TestAResumedListingTakesUpOnlyTheFirstAndLastStretchesAsMainDid(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	for i := range 400 {
		failed := h.deliverAt(fmt.Sprintf("guid-backlog-%03d", i), "check_suite", http.StatusServiceUnavailable, start.Add(-time.Hour+time.Duration(i)*time.Second))
		h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
	}
	type stretch struct {
		Next  string    `json:"next"`
		Bound time.Time `json:"bound"`
	}
	readOwed := func() []stretch {
		t.Helper()
		entry, err := h.state.Get("listing")
		if err != nil {
			t.Fatal(err)
		}
		var progress struct {
			Owed []stretch `json:"owed"`
		}
		if err := json.Unmarshal(entry.Value(), &progress); err != nil {
			t.Fatal(err)
		}
		return progress.Owed
	}
	sweep := func(capped bool) []string {
		t.Helper()
		s := h.sweeper()
		if capped {
			s.MaxDecisions = 100
			s.MaxRequests = 5
		}
		before := h.webhook.Listings()
		runSweep(t, s)
		return h.webhook.ListingCursors()[before:]
	}
	addHead := func(batch int) {
		t.Helper()
		h.clock.Advance(redeliver.Interval)
		for i := range 150 {
			failed := h.deliverAt(fmt.Sprintf("guid-head-%d-%03d", batch, i), "check_suite", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute+time.Duration(i)*100*time.Millisecond))
			h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
		}
	}
	sweep(true)
	addHead(1)
	sweep(true)
	addHead(2)
	sweep(true)
	before := readOwed()
	if len(before) != 2 {
		t.Fatalf("UNKNOWN: the third sweep left %+v, want the second sweep's head stretch and the oldest stretch", before)
	}
	addHead(3)
	sweep(true)
	owed := readOwed()
	if len(owed) != 2 {
		t.Fatalf("the sweep that cut its head short with two stretches owed left %d stretches %+v, want two, as main kept: its head's page down to %s, and the oldest %+v",
			len(owed), owed, before[0].Bound.Format(time.RFC3339Nano), before[1])
	}
	if owed[1] != before[1] || owed[0].Next == before[0].Next || !owed[0].Bound.Equal(before[0].Bound) {
		t.Fatalf("the sweep left %+v, want its head's page down to the second sweep's head bound %s, then the oldest stretch %+v, as main merged them",
			owed, before[0].Bound.Format(time.RFC3339Nano), before[1])
	}
	saved := map[string]int{cursorOf(t, owed[0].Next): 0, cursorOf(t, owed[1].Next): 0}
	h.clock.Advance(redeliver.Interval)
	got := sweep(false)
	for _, cursor := range got {
		if _, ok := saved[cursor]; ok {
			saved[cursor]++
		}
	}
	for cursor, asked := range saved {
		if asked != 1 {
			t.Errorf("the resumed sweep asked GitHub for the saved page at cursor %q %d times, want once (it read cursors %q)", cursor, asked, got)
		}
	}
}

func TestPriorityRetryBackoffLeavesTimeBeforeGitHubExpiresTheDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		event   string
		retryAt time.Duration
		dueAt   time.Duration
	}{
		{"workflow_run", 71*time.Hour + 40*time.Minute, 71*time.Hour + 58*time.Minute},
		{"pull_request", 71*time.Hour + 59*time.Minute, 71*time.Hour + 59*time.Minute},
		{"check_suite", 71*time.Hour + 40*time.Minute, 72*time.Hour + 34*time.Minute},
	} {
		t.Run(tc.event, func(t *testing.T) {
			h := newHarness(t)
			first := h.clock.Now().Add(-time.Minute)
			delivery := h.deliverAt("guid-retry", tc.event, http.StatusServiceUnavailable, first)
			h.webhook.Refuse(delivery.ID, http.StatusUnprocessableEntity)
			h.toTheLongestBackoff()
			h.clock.Set(first.Add(tc.retryAt))
			if got := outcome(h.sweep(), delivery.GUID); got != redeliver.RequestRefused {
				t.Fatalf("retry at age %s: %q, want a refused request", tc.retryAt, got)
			}
			want := first.Add(tc.dueAt)
			if got := h.record("", delivery.GUID)["next_attempt_at"]; got != want.Format(time.RFC3339) {
				t.Fatalf("retry at age %s wrote next_attempt_at %v, want %s (age %s)", tc.retryAt, got, want.Format(time.RFC3339), tc.dueAt)
			}
			if tc.dueAt < 72*time.Hour {
				h.webhook.Refuse(delivery.ID, 0)
				h.clock.Set(want)
				report := h.sweep()
				if got := outcome(report, delivery.GUID); got != redeliver.Redelivered || report.Listed != 0 {
					t.Fatalf("sweep at age %s listed %d failures and decided %q, want the due index to bring back the successful retry", tc.dueAt, report.Listed, got)
				}
			}
		})
	}
}

func TestAnOlderFirstSweepRequestsTheNewestAttemptOfADelivery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	old := h.deliverAt("guid-repeat", "workflow_run", http.StatusServiceUnavailable, now.Add(-time.Hour))
	h.failClosedEvenly(100, "guid-closed-filler", now.Add(-50*time.Minute), now.Add(-40*time.Minute))
	page, err := h.client.DeliveryPage(t.Context(), "")
	if err != nil || page.Next == "" {
		t.Fatalf("read a link to the older attempts: %q (%v)", page.Next, err)
	}
	progress, err := json.Marshal(map[string]any{
		"at": now.Add(-time.Minute), "older_first": true,
		"owed": []map[string]any{{"next": page.Next, "bound": now.Add(-2 * time.Hour)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.state.Put("listing", progress); err != nil {
		t.Fatal(err)
	}
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	if err := h.client.Redeliver(t.Context(), old.ID); err != nil {
		t.Fatalf("record a newer failed attempt: %v", err)
	}
	log := h.webhook.Log()
	newest := log[len(log)-1]
	h.webhook.SetRedeliver(nil)
	before := h.webhook.Listings()
	h.sweep()
	if got := h.webhook.ListingCursors()[before:]; len(got) < 2 || got[0] == "" || got[1] != "" {
		t.Errorf("the sweep read cursors %q, want the older stretch before the head", got)
	}
	if got, want := h.requests(), []int64{old.ID, newest.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v: the sweep should only request the newest failed attempt", got, want)
	}
}

func TestADueRepeatUsesTheBudgetAfterEveryFailureNeverAskedFor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.MaxRequests = 50
		report, err := sweeper.Sweep(t.Context())
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return report
	}
	due := h.deliverAt("guid-due", "check_run", http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	h.webhook.Refuse(due.ID, http.StatusUnprocessableEntity)
	sweep()
	h.webhook.Refuse(due.ID, 0)
	start := h.clock.Now()
	var burst []int64
	h.closeRecord("guid-closed-filler")
	for i := range 600 {
		at := start.Add(30*time.Second + time.Duration(i)*100*time.Millisecond)
		if i%3 == 0 {
			burst = append(burst, h.deliverAt(fmt.Sprintf("guid-burst-%03d", i), "check_run", http.StatusServiceUnavailable, at).ID)
			continue
		}
		h.deliverAt("guid-closed-filler", "check_run", http.StatusServiceUnavailable, at)
	}
	h.clock.Advance(3 * redeliver.Interval)
	if report := sweep(); report.Complete {
		t.Fatal("the sweep over the burst finished it; the test needs a backlog")
	}

	h.clock.Advance(redeliver.Interval)
	fresh := h.deliverAt("guid-new", "check_run", http.StatusServiceUnavailable, h.clock.Now().Add(-30*time.Second))
	before := len(h.requests())
	for range 9 {
		sweep()
		h.clock.Advance(redeliver.Interval)
	}
	requests := h.requests()
	if first, last := requests[before], requests[len(requests)-1]; first != fresh.ID || last != due.ID {
		t.Fatalf("the sweeps after the one the burst stopped asked for %d first and %d last, want %d, the newest failure, first and %d, the due repeat, last", first, last, fresh.ID, due.ID)
	}
	for _, id := range burst {
		if n := requested(requests, id); n != 1 {
			t.Fatalf("the burst's delivery %d was asked for %d times, want once: GitHub delivered it at the first", id, n)
		}
	}
}

type diesListing struct {
	redeliver.GitHub
	at    int
	calls *int
	link  *string
}

func (d diesListing) DeliveryPage(ctx context.Context, link string) (githubapp.DeliveryPage, error) {
	*d.calls++
	if *d.calls == d.at {
		*d.link = link
		runtime.Goexit()
	}
	return d.GitHub.DeliveryPage(ctx, link)
}

func TestASweepThatDiesPartWayKeepsTheFailuresItDiscovered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep()
	h.clock.Advance(redeliver.Interval)
	failed := h.failSpread(950, 350)

	dying := h.sweeper()
	calls, link := 0, ""
	dying.GitHub = diesListing{GitHub: h.client, at: 4, calls: &calls, link: &link}
	returned := make(chan bool, 1)
	go func() {
		finished := false
		defer func() { returned <- finished }()
		_, _ = dying.Sweep(context.Background())
		finished = true
	}()
	if testwait.Receive(t, "the dying sweep's goroutine to end", returned) {
		t.Fatal("the dying sweep returned: it never asked for its fourth page")
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Query().Get("cursor") == "" {
		t.Fatalf("the dying sweep's fourth request named the page %q, want a page link with a cursor (%v)", link, err)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the dying sweep sent %v before discovery finished, want no requests", got)
	}
	if pending := h.pendingOf(failed[0].GUID); pending == "" {
		t.Fatal("the failed delivery from the first page has no pending entry after the sweep died")
	}

	h.clock.Advance(30 * time.Second)
	before := len(h.webhook.ListingCursors())
	if report := h.sweep(); !report.Complete || !report.Resumed {
		t.Fatalf("the sweep after the dead one: complete %t, resumed %t, want both", report.Complete, report.Resumed)
	}
	if cursors := h.webhook.ListingCursors()[before:]; slices.Index(cursors, parsed.Query().Get("cursor")) < 1 {
		t.Fatalf("the sweep after the dead one carried the cursors %q, want %q, the page the dead sweep was asking for, read after the newest attempts", cursors, parsed.Query().Get("cursor"))
	}
	if got, want := h.requests(), ids(failed); !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v: each failure once", got, want)
	}
}

func TestAListingThatCannotBeTakenUpIsReadAgainBackToTheCursor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		link     func(h *harness) string
		failWith int
	}{
		{"a page GitHub refuses", func(h *harness) string { return h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_gone" }, 0},
		{"a page at another API origin", func(*harness) string {
			return "https://api.github.invalid/app/hook/deliveries?per_page=100&cursor=v1_1"
		}, 0},
		{"a page GitHub fails", func(h *harness) string { return h.webhook.URL() + "/app/hook/deliveries?per_page=100&cursor=v1_1" }, http.StatusBadGateway},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.sweep()
			h.clock.Advance(redeliver.Interval)
			now := h.clock.Now()
			progress, err := json.Marshal(map[string]any{"at": now.Add(-time.Minute), "owed": []map[string]any{{"next": row.link(h), "bound": now.Add(-4 * time.Minute)}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.state.Put("listing", progress); err != nil {
				t.Fatalf("write the listing's progress: %v", err)
			}
			owed := h.deliverAt("guid-owed", "check_run", http.StatusServiceUnavailable, now.Add(-210*time.Second))
			if row.failWith != 0 {
				h.webhook.FailListingAfter(1, row.failWith)
			}

			report := h.sweep()
			if got, want := h.requests(), []int64{owed.ID}; !slices.Equal(got, want) {
				t.Fatalf("the sweep requested %v, want %v: the failure the unreadable listing still owed", got, want)
			}
			if !report.Complete {
				t.Fatalf("the sweep is not complete: %+v", report)
			}
			if got := h.logs.count("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead"); got != 1 {
				t.Fatalf("the sweep said %d times that it gave up the listing, want once:\n%s", got, h.logs)
			}
			if slices.Contains(h.keys(), "listing") {
				t.Fatal("the sweep that ended its listing left the progress in the bucket")
			}
		})
	}
}

func TestASweepStopsAtItsDecisionCapAtTheEndOfAPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	var failed []int64
	for i := range 250 {
		failed = append(failed, h.deliverAt(fmt.Sprintf("guid-failed-%03d", i), "check_run", http.StatusServiceUnavailable, now.Add(-time.Hour+time.Duration(i)*time.Second)).ID)
	}
	slices.Reverse(failed)

	complete := false
	for sweep := 0; sweep < 10 && !complete; sweep++ {
		sweeper := h.sweeper()
		sweeper.MaxDecisions = 100
		before := len(h.requests())
		report, err := sweeper.Sweep(t.Context())
		if err != nil {
			t.Fatalf("sweep %d: %v", sweep+1, err)
		}
		if len(report.Decisions) > 200 {
			t.Fatalf("sweep %d decided %d deliveries, want at most the cap and the page that reached it", sweep+1, len(report.Decisions))
		}
		if sweep == 0 && (report.Complete || len(h.requests())-before != 100) {
			t.Fatalf("the first sweep: complete %t after %d requests, want it to stop after the first page's 100", report.Complete, len(h.requests())-before)
		}
		complete = report.Complete
		h.clock.Advance(redeliver.Interval)
	}
	if !complete {
		t.Fatal("no sweep in ten finished the listing")
	}
	if got := h.requests(); !slices.Equal(got, failed) {
		t.Fatalf("redelivery requests %d, want each of the %d failed deliveries once, newest first", len(got), len(failed))
	}
}

type generatedListing struct {
	newest      time.Time
	gap         time.Duration
	n           int
	pages       int
	sampleEvery int
	peak        uint64
}

func (g *generatedListing) DeliveryPage(_ context.Context, link string) (githubapp.DeliveryPage, error) {
	start := 0
	if link != "" {
		start, _ = strconv.Atoi(link)
	}
	if g.pages++; g.pages%g.sampleEvery == 0 {
		g.sample()
	}
	end := min(start+100, g.n)
	page := githubapp.DeliveryPage{Attempts: make([]githubapp.Delivery, 0, end-start)}
	for i := start; i < end; i++ {
		page.Attempts = append(page.Attempts, githubapp.Delivery{
			ID: int64(g.n - i), GUID: fmt.Sprintf("guid-%07d", i), DeliveredAt: g.newest.Add(-time.Duration(i) * g.gap),
			Status: "OK", StatusCode: http.StatusOK, Event: "workflow_job", Action: "completed", RepositoryID: 7,
		})
	}
	if end < g.n {
		page.Next = strconv.Itoa(end)
	}
	return page, nil
}

func (g *generatedListing) sample() {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	g.peak = max(g.peak, stats.HeapAlloc)
}

func (*generatedListing) Redeliver(context.Context, int64) error { return nil }

//nolint:paralleltest // it reads the process's heap, which another test's allocations would raise.
func TestASweepHoldsOnePageOfAttemptsHoweverManyItLists(t *testing.T) {
	state := openState(t)
	now := time.Now().UTC().Truncate(time.Second)
	listing := &generatedListing{newest: now, gap: time.Second / 28, n: 1_000_000, sampleEvery: 500}
	sweeper := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open:            func(context.Context) (envoybustest.KeyValue, error) { return state, nil },
		MaxListingPages: 10_000,
	}
	listing.sample()
	start := listing.peak
	listing.peak = 0
	report, err := sweeper.Sweep(t.Context())
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	listing.sample()
	growth := int64(listing.peak) - int64(start)
	t.Logf("listed %d attempts in %d requests; heap in use grew by at most %.1f MiB", report.DeliveriesInWindow, report.ListingRequests, float64(growth)/(1<<20))
	if report.ListingRequests != 10_000 || report.DeliveriesInWindow != 1_000_000 || !report.Complete {
		t.Fatalf("the sweep listed %d attempts in %d requests, complete %t; want all 1,000,000 in 10,000", report.DeliveriesInWindow, report.ListingRequests, report.Complete)
	}
	if growth > 16<<20 {
		t.Fatalf("the heap in use grew by %d bytes while the sweep listed a million attempts, want under 16 MiB", growth)
	}
}

// A sweep's listing is bounded by its cursor, but the first listing after a gap is as long as the
// gap: a sweep that has not run for hours, a new deployment, a bucket whose cursor is gone. One
// sweep reads at most Sweeper.MaxListingPages pages of it, so the burst GitHub sees is bounded
// however long the gap was, and the rest is left to the next sweep: the progress is kept, and the
// head's newest attempts are still read first. Here a 1,000-attempt listing is read by a sweep
// capped at three pages, and the sweep after it, under the production cap, finishes. Without the
// cap the first sweep would send all ten requests, and after a six-hour gap in production it would
// send about 16,200.
func TestASweepStopsAtItsListingPageCapAndTheNextFinishes(t *testing.T) {
	t.Parallel()
	state := openState(t)
	now := time.Now().UTC().Truncate(time.Second)
	listing := &generatedListing{newest: now, gap: time.Second, n: 1_000, sampleEvery: 1_000_000}
	capped := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open:            func(context.Context) (envoybustest.KeyValue, error) { return state, nil },
		MaxListingPages: 3,
	}
	report, err := capped.Sweep(t.Context())
	if err != nil {
		t.Fatalf("the capped sweep: %v", err)
	}
	if report.ListingRequests != 3 || report.Complete {
		t.Fatalf("the capped sweep sent %d listing requests, complete %t; want 3 and an unfinished listing",
			report.ListingRequests, report.Complete)
	}
	if _, err := state.Get("listing"); err != nil {
		t.Fatalf("the capped sweep left no listing progress for the next: %v", err)
	}

	next := &redeliver.Sweeper{
		GitHub: listing, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now),
		Open: func(context.Context) (envoybustest.KeyValue, error) { return state, nil },
	}
	rest, err := next.Sweep(t.Context())
	if err != nil {
		t.Fatalf("the sweep after it: %v", err)
	}
	if !rest.Complete {
		t.Fatalf("the sweep after the capped one left its listing unfinished: %+v", rest)
	}
}

func TestAMixedListingReadsAnAvailableAnswerWithinEventWait(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusOK })
	old := h.fail("guid-previous-request", http.StatusServiceUnavailable, time.Minute)
	sweeper := h.sweeper()
	sweeper.EventWait = 2 * time.Minute
	if report := runSweep(t, sweeper); outcome(report, old.GUID) != redeliver.Redelivered {
		t.Fatalf("initial pass: %+v, want one accepted request for %s", report, old.GUID)
	}
	h.clock.Advance(time.Minute)
	before := h.webhook.Listings()
	if report := runSweep(t, sweeper); h.webhook.Listings()-before != 1 || outcome(report, old.GUID) != redeliver.Delivered {
		t.Fatalf("inside the event wait: %+v after %d GETs, want one mixed page and a settled answer", report, h.webhook.Listings()-before)
	}
	h.clock.Advance(time.Minute)
	fresh := h.fail("guid-new-failure", http.StatusServiceUnavailable, time.Second)
	before = h.webhook.Listings()
	report := runSweep(t, sweeper)
	if got := h.webhook.Listings() - before; got != 1 || !report.Complete || outcome(report, fresh.GUID) != redeliver.Redelivered {
		t.Fatalf("the next pass used %d GitHub GETs and returned %+v; want one GET to recover %s", got, report, fresh.GUID)
	}
	h.requireDelivered("the next pass", old.GUID)
	if got, want := h.requests(), []int64{old.ID, fresh.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

func TestMixedRedeliveryHeadKeepsItsContinuation(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusOK })
	failed := h.fail("guid-older-ok", http.StatusServiceUnavailable, time.Minute)
	requested := h.clock.Now()
	sweeper := h.sweeper()
	sweeper.EventWait = 2 * redeliver.Interval
	runSweep(t, sweeper)
	h.clock.Advance(sweeper.EventWait)
	h.deliverEvenly(110, "workflow_job", requested.Add(time.Second), h.clock.Now())
	sweeper.MaxListingPages = 1

	before := h.webhook.Listings()
	if report := runSweep(t, sweeper); report.Complete || h.webhook.Listings()-before != 1 {
		t.Fatalf("capped mixed pass returned %+v after %d GETs, want one GET and unfinished work", report, h.webhook.Listings()-before)
	}
	progress, held := h.readListing()
	if !held || len(progress.Owed) != 1 || progress.Owed[0].Next == "" {
		t.Fatalf("capped mixed pass left progress %+v, want one stored continuation", progress)
	}
	next, err := url.Parse(progress.Owed[0].Next)
	if err != nil || next.Query().Get("status") != "" || next.Query().Get("cursor") == "" {
		t.Fatalf("saved continuation %q (%v), want the mixed cursor", progress.Owed[0].Next, err)
	}
	h.clock.Advance(redeliver.Interval)
	sweeper.MaxListingPages = 10
	before = h.webhook.Listings()
	report := runSweep(t, sweeper)
	got := h.webhook.ListingCursors()[before:]
	if !report.Complete || !slices.Equal(got, []string{"", next.Query().Get("cursor")}) {
		t.Fatalf("resumed mixed pass returned %+v and read cursors %v, want the new head and the saved cursor once", report, got)
	}
	h.requireDelivered("the resumed mixed pass", failed.GUID)
	h.requireAskedFor("three passes", failed)
}
