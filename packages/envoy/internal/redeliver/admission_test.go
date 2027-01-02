package redeliver_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/testnats"
)

func dispatchForRedelivery(t *testing.T, handle func(bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error)) *bus.Client {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url}, bus.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	stop, err := bus.ServeDispatchRedelivery(t.Context(), client, func(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		return handle(request)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return client
}

func TestFailedListingAdmissionStopsAnIndexedRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	seedListingControlCursor(t, h, now.Add(-time.Minute))
	failed := h.fail("guid-due-after-refusal", http.StatusServiceUnavailable, 5*time.Minute)
	seedListingControlRecord(t, h, failed, now.Add(-time.Second), map[string]any{
		"refusals": 1, "seen": failed.ID, "next_attempt_at": now.Add(-time.Second), "last_attempt_at": now.Add(-5 * time.Minute),
	})
	s := h.sweeper()
	var admits int
	s.Dispatch = dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation == bus.RedeliveryAdmit {
			admits++
			if admits == 1 {
				return bus.DispatchRedeliveryAnswer{}, errors.New("admission unavailable")
			}
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	report, err := s.Sweep(t.Context())
	if err == nil || report.Complete || report.Due != nil || h.webhook.Listings() != 0 || len(h.requests()) != 0 {
		t.Fatalf("failed listing admission returned complete=%t due=%+v error=%v and sent %d GETs and POSTs %v, want an incomplete error before evaluating due retries", report.Complete, report.Due, err, h.webhook.Listings(), h.requests())
	}
	if _, err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.requireAskedFor("the sweep after admission resumes", failed)
}

func TestDispatchHoldUsesTheListenersClock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-held-by-dispatch", http.StatusServiceUnavailable, time.Minute)
	start := h.clock.Now()
	const wait = 3 * time.Minute
	s := h.sweeper()
	s.Dispatch = dispatchForRedelivery(t, func(bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		return bus.DispatchRedeliveryAnswer{Held: true, Wait: wait, Until: start.Add(-time.Hour)}, nil
	})
	report, err := s.Sweep(t.Context())
	if err != nil || !report.RateLimitedUntil.Equal(start.Add(wait)) || h.webhook.Listings() != 0 || len(h.requests()) != 0 {
		t.Fatalf("Dispatch hold returned %v and sent %d GETs and POSTs %v, want the listener's start plus %s and no requests (err %v)", report.RateLimitedUntil, h.webhook.Listings(), h.requests(), wait, err)
	}
	h.clock.Advance(time.Minute)
	report, err = s.Sweep(t.Context())
	if err != nil || !report.RateLimitedUntil.Equal(start.Add(wait)) || h.webhook.Listings() != 0 {
		t.Fatalf("a pass inside the held duration returned deadline %v, %d GETs and error %v, want the original deadline and no requests", report.RateLimitedUntil, h.webhook.Listings(), err)
	}
}

func TestTheNextSweeperForwardsAnOwedAppHoldBeforeAdmission(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-held-at-github", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	var mu sync.Mutex
	var operations []bus.RedeliveryOperation
	dispatch := dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		mu.Lock()
		defer mu.Unlock()
		operations = append(operations, request.Operation)
		if slices.Equal(operations, []bus.RedeliveryOperation{bus.RedeliveryAdmit, bus.RedeliveryHold}) {
			return bus.DispatchRedeliveryAnswer{}, errors.New("hold storage unavailable")
		}
		if request.Operation == bus.RedeliveryAdmit && len(operations) > 1 {
			return bus.DispatchRedeliveryAnswer{Held: true, Wait: time.Minute, Until: h.clock.Now().Add(time.Minute)}, nil
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	first := h.sweeper()
	first.Dispatch = dispatch
	if report, err := first.Sweep(t.Context()); err != nil || report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 1 {
		t.Fatalf("first pass returned %+v, %v after %d GETs, want one rate-limited GET", report, err, h.webhook.Listings())
	}
	h.clock.Advance(time.Minute)
	next := h.sweeper()
	next.Dispatch = dispatch
	if _, err := next.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []bus.RedeliveryOperation{bus.RedeliveryAdmit, bus.RedeliveryHold, bus.RedeliveryHold, bus.RedeliveryAdmit}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(operations, want) || h.webhook.Listings() != 1 || len(h.requests()) != 0 {
		t.Fatalf("Dispatch operations %v, GETs %d, POSTs %v, want %v and only the first GET", operations, h.webhook.Listings(), h.requests(), want)
	}
}

func TestAStrikeForwardsTheAppHoldAfterItsLocalDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	s := h.sweeper()
	s.ReportHold = func(limitstate.Limit, int) {
		<-time.After(4 * time.Second)
	}
	forwarded := make(chan bus.DispatchRedeliveryRequest, 1)
	s.Dispatch = dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation == bus.RedeliveryHold {
			forwarded <- request
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	if report, err := s.Sweep(t.Context()); err != nil || report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 1 {
		t.Fatalf("strike returned %+v, %v after %d GETs, want one rate-limited GET", report, err, h.webhook.Listings())
	}
	if until := h.hold().Until; !until.Equal(h.clock.Now().Add(time.Minute)) {
		t.Fatalf("local bucket hold was until %v, want one minute", until)
	}
	select {
	case request := <-forwarded:
		// The forward carries the wait the sweep's client read, a minute, no longer than GitHub's
		// wait as GitHub's clock reads it, its stated end less its Date plus
		// redeliver.StatedEndMargin, with no margin of its own, and no end of GitHub's for Dispatch
		// to read on its own clock.
		if request.Primary || !request.Until.Equal(h.clock.Now().Add(time.Minute)) || request.Wait != time.Minute ||
			!request.Stated.IsZero() {
			t.Fatalf("forwarded %+v, want a one-minute secondary App hold with the wait the sweep read, and no stated end", request)
		}
	default:
		t.Fatal("the local deadline prevented the App hold from reaching Dispatch")
	}
}

// Main's Dispatch met the sweep's refusal and recorded GitHub's wait at once, on no clock of another
// host's. Here a listener process meets GitHub's 60 s limit and stores it in the bucket while
// Dispatch's hold service is down, and the next listener process, whose wall clock is 10 minutes
// ahead of the first one's (another host after a restart), forwards it. The forward must carry the
// wait the first process read, 60 s, with no age: no clock of the next process read the limit
// earlier, so it takes none (the late limit of a cold carry, redeliver.CarriedAppHold.Wait), not
// the time since the limit's start read on the new process's wall clock. Fails with the control
// that measures from the start on the wall clock (controls/fb17/fb15-8-wall-clock-forward.patch),
// whose forward carries a wait that ran out 9 minutes ago.
func TestTheNextListenerForwardsAnOwedAppLimitForItsWaitWhateverItsWallClock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})
	var down sync.Mutex
	refusing := true
	forwarded := make(chan bus.DispatchRedeliveryRequest, 4)
	dispatch := dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation != bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, nil
		}
		down.Lock()
		defer down.Unlock()
		if refusing {
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		forwarded <- request
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	first := h.sweeper()
	first.Dispatch = dispatch
	if report, err := first.Sweep(t.Context()); err != nil || report.RateLimitedUntil.IsZero() || h.webhook.Listings() != 1 {
		t.Fatalf("UNKNOWN: the first pass returned %+v, %v after %d GETs, want one rate-limited GET", report, err, h.webhook.Listings())
	}
	h.webhook.Limit(http.MethodGet, 0, nil)
	down.Lock()
	refusing = false
	down.Unlock()
	next := h.sweeper()
	next.Dispatch = dispatch
	next.Clock = clocktest.New(h.clock.Now().Add(10 * time.Minute))
	if _, err := next.Sweep(t.Context()); err != nil {
		t.Logf("the next pass: %v", err)
	}
	const wait = time.Minute
	select {
	case request := <-forwarded:
		if !request.Stated.IsZero() || request.Wait > wait || request.Wait < wait-5*time.Second {
			t.Fatalf("the next listener forwarded %+v, want the wait of %s the first process read, and no stated end", request, wait)
		}
	default:
		t.Fatal("UNKNOWN: the next listener forwarded no App limit")
	}
}

func TestSweepRecordsListingAndRedeliveryFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		want   []string
		kind   githubreads.Kind
	}{
		{"listing refusal", http.StatusUnprocessableEntity, []string{"list webhook deliveries since", "status 422"}, githubreads.Refused},
		{"malformed successful listing", http.StatusOK, []string{"decode webhook deliveries"}, ""},
		{"redelivery refusal", 0, []string{"/attempts", "status 422"}, githubreads.Refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			failed := h.fail("guid-request-fails", http.StatusServiceUnavailable, time.Minute)
			if row.status != 0 {
				h.webhook.FailListingAfter(0, row.status)
			} else {
				h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
			}
			ctx, attempt := githubreads.Begin(t.Context(), githubreads.WebhookRedelivery)
			_, _ = h.sweeper().Sweep(ctx)
			sent, failedRead, cause := attempt.Outcome()
			if !sent || !failedRead {
				t.Fatalf("read outcome sent=%t failed=%t cause=%q, want a sent, failed read with %q", sent, failedRead, cause, row.want)
			}
			for _, text := range row.want {
				if !strings.Contains(cause, text) {
					t.Fatalf("the cause %q does not name %q", cause, text)
				}
			}
			if row.kind != "" && attempt.Failure().Kind != row.kind {
				t.Errorf("the failure %q is of the kind %q, want %q", cause, attempt.Failure().Kind, row.kind)
			}
		})
	}
}

// attemptReports keeps each attempt at reading GitHub that a sweep reports to Dispatch
// (bus.RedeliveryAttempt).
type attemptReports struct {
	mu       sync.Mutex
	requests []bus.DispatchRedeliveryRequest
}

func (r *attemptReports) take() []bus.DispatchRedeliveryRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.requests
	r.requests = nil
	return taken
}

// reportingDispatch is a Dispatch that answers each admission with admit and keeps each attempt a
// sweep reports.
func reportingDispatch(t *testing.T, admit bus.DispatchRedeliveryAnswer) (*bus.Client, *attemptReports) {
	t.Helper()
	reports := &attemptReports{}
	client := dispatchForRedelivery(t, func(request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		switch request.Operation {
		case bus.RedeliveryAttempt:
			reports.mu.Lock()
			reports.requests = append(reports.requests, request)
			reports.mu.Unlock()
		case bus.RedeliveryAdmit:
			return admit, nil
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	return client, reports
}

// A sweep beside Dispatch reports each pass that asked GitHub something to Dispatch as one attempt
// of the webhook redelivery read, with the failure's kind and words, and reports nothing of a pass
// whose state did not open, which stopped before it asked GitHub or Dispatch anything.
func TestEachSweepReportsItsAttemptAtReadingGitHubToDispatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dispatch, reports := reportingDispatch(t, bus.DispatchRedeliveryAnswer{})
	s := h.sweeper()
	s.Dispatch = dispatch

	h.webhook.Limit(http.MethodGet, http.StatusServiceUnavailable, nil)
	s.SweepAndReport(t.Context())
	got := reports.take()
	if len(got) != 1 || !got[0].Failed || got[0].Kind != string(githubreads.NoAnswer) ||
		!strings.Contains(got[0].Cause, "/app/hook/deliveries") || !strings.Contains(got[0].Cause, "status 503") {
		t.Fatalf("the sweep GitHub answered 503 reported %+v, want one failed attempt of the kind %q whose cause is the listing's 503:\n%s", got, githubreads.NoAnswer, h.logs)
	}

	h.webhook.Limit(http.MethodGet, 0, nil)
	s.SweepAndReport(t.Context())
	if got := reports.take(); len(got) != 1 || got[0].Failed || got[0].Kind != "" || got[0].Cause != "" {
		t.Fatalf("the sweep GitHub answered reported %+v, want one succeeded attempt with no kind and no cause:\n%s", got, h.logs)
	}

	unconnected := h.sweeper()
	unconnected.Dispatch = dispatch
	unconnected.Open = func(context.Context) (envoybustest.KeyValue, error) {
		return envoybustest.KeyValue{}, errors.New("NATS is not connected")
	}
	unconnected.SweepAndReport(t.Context())
	if got := reports.take(); len(got) != 0 {
		t.Fatalf("a sweep that asked GitHub nothing reported %+v, want nothing", got)
	}
	if listings := h.webhook.Listings(); listings != 2 {
		t.Fatalf("GitHub served %d listings, want the two of the sweeps that opened their state", listings)
	}
}

// A sweep beside Dispatch reports a read it gave up on as a failed attempt of the failure's kind,
// with the failure's words, and a redelivery GitHub no longer has as an attempt that succeeded.
func TestASweepReportsAReadItGaveUpOnToDispatchAsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		arrange   func(h *harness)
		held      bool
		succeeded bool
		causeHas  []string
		kind      githubreads.Kind
	}{{
		name: "a listing GitHub refuses",
		arrange: func(h *harness) {
			h.webhook.Limit(http.MethodGet, http.StatusUnprocessableEntity, nil)
		},
		causeHas: []string{"list webhook deliveries since", "status 422"},
		kind:     githubreads.Refused,
	}, {
		name: "a redelivery request GitHub refuses",
		arrange: func(h *harness) {
			failed := h.fail("guid-refused", http.StatusServiceUnavailable, time.Minute)
			h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
		},
		causeHas: []string{"/attempts", "status 422"},
		kind:     githubreads.Refused,
	}, {
		name: "a sweep a hold of Dispatch's stops",
		arrange: func(h *harness) {
			h.fail("guid-held", http.StatusServiceUnavailable, time.Minute)
		},
		held:     true,
		causeHas: []string{"rate limit stopped the webhook redelivery sweep"},
		kind:     githubreads.RateLimited,
	}, {
		name: "a redelivery GitHub no longer has",
		arrange: func(h *harness) {
			failed := h.fail("guid-gone", http.StatusServiceUnavailable, time.Minute)
			h.webhook.Refuse(failed.ID, http.StatusNotFound)
		},
		succeeded: true,
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			row.arrange(h)
			var admit bus.DispatchRedeliveryAnswer
			if row.held {
				admit = bus.DispatchRedeliveryAnswer{Held: true, Wait: 3 * time.Minute, Until: h.clock.Now().Add(3 * time.Minute)}
			}
			dispatch, reports := reportingDispatch(t, admit)
			s := h.sweeper()
			s.Dispatch = dispatch

			s.SweepAndReport(t.Context())

			got := reports.take()
			if len(got) != 1 {
				t.Fatalf("the sweep reported %+v, want one attempt:\n%s", got, h.logs)
			}
			if row.succeeded {
				if got[0].Failed || got[0].Kind != "" || got[0].Cause != "" {
					t.Fatalf("the sweep reported %+v, want succeeded with no kind and no cause:\n%s", got[0], h.logs)
				}
				return
			}
			if !got[0].Failed {
				t.Fatalf("the sweep reported succeeded, want failed:\n%s", h.logs)
			}
			if got[0].Kind != string(row.kind) {
				t.Errorf("the failure %q is reported as %q, want %q", got[0].Cause, got[0].Kind, row.kind)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].Cause, text) {
					t.Fatalf("the reported cause %q does not name %q", got[0].Cause, text)
				}
			}
		})
	}
}

func TestListingCheckpointStopsAtTheOrdinaryTimeBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now()
	seedListingControlCursor(t, h, now)
	putListingControlState(t, h, "listing", map[string]any{"at": now, "judged": 1})
	for i := range 101 {
		h.fail(fmt.Sprintf("guid-past-bound-%03d", i), http.StatusServiceUnavailable, 3*time.Minute)
	}
	h.webhook.SetRateBudget(1000)
	report, cursors, posts := sweepListingControl(t, h, h.sweeper(), 0)
	if !report.Complete || len(cursors) != 1 || len(posts) != 0 {
		t.Fatalf("listing past the ordinary bound returned complete=%t after %d GETs and %d POSTs, want main's one GET and no POSTs", report.Complete, len(cursors), len(posts))
	}
}
