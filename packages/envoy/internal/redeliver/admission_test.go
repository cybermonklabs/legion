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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/testnats"
)

func dispatchForRedelivery(t *testing.T, handle func(bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error)) *bus.Client {
	t.Helper()
	_, url := testnats.Start(t)
	client, err := bus.Connect([]string{url})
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
		if request.Primary || !request.Until.Equal(h.clock.Now().Add(time.Minute)) || request.Wait != time.Minute {
			t.Fatalf("forwarded %+v, want a one-minute secondary App hold with one minute left on the sweep's clock", request)
		}
	default:
		t.Fatal("the local deadline prevented the App hold from reaching Dispatch")
	}
}

func TestSweepRecordsListingAndRedeliveryFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		want   string
		kind   githubreads.Kind
	}{
		{"listing refusal", http.StatusUnprocessableEntity, "status 422", githubreads.Refused},
		{"malformed successful listing", http.StatusOK, "decode webhook deliveries", ""},
		{"redelivery refusal", 0, "status 422", githubreads.Refused},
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
			if !sent || !failedRead || !strings.Contains(cause, row.want) {
				t.Fatalf("read outcome sent=%t failed=%t cause=%q, want a sent, failed read with %q", sent, failedRead, cause, row.want)
			}
			if row.kind != "" && attempt.Failure().Kind != row.kind {
				t.Errorf("the failure %q is of the kind %q, want %q", cause, attempt.Failure().Kind, row.kind)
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
