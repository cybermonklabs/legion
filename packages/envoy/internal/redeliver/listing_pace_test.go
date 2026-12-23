package redeliver_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// advancingClock is a fake clock whose Sleep moves it on by what it sleeps, so a sweep's pauses
// pass at once and show in the times the sweep reads.
type advancingClock struct{ *clocktest.Fake }

func (c advancingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

// timedListing is GitHub's listing that notes the fake clock's time at each request for a page.
type timedListing struct {
	redeliver.GitHub
	clock *clocktest.Fake
	at    []time.Time
}

func (g *timedListing) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	g.at = append(g.at, g.clock.Now())
	return g.GitHub.DeliveryPage(ctx, status, link)
}

// A sweep's page cap bounds how many listing requests it sends but not how fast, and GitHub's
// secondary limit is 900 points a minute for the endpoint, a point a request; two sweepers that
// overlap during a rollout could send 1,200 in a minute. So each listing request but the sweep's
// first waits ListingPace on the sweeper's clock. Here a sweep reads five pages of failed attempts
// of a closed delivery with a pace of 200 milliseconds, and each request comes at least 200
// milliseconds after the one before.
func TestASweepPacesItsListingRequests(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.failClosedEvenly(450, "guid-closed-filler", h.clock.Now().Add(-time.Minute), h.clock.Now())
	listing := &timedListing{GitHub: h.client, clock: h.clock}
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.Clock, sweeper.ListingPace = listing, advancingClock{h.clock}, 200*time.Millisecond
	if _, err := sweeper.Sweep(t.Context()); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if len(listing.at) != 5 {
		t.Fatalf("the sweep sent %d listing requests, want 5 for 450 failed attempts and the one it judged", len(listing.at))
	}
	for i := 1; i < len(listing.at); i++ {
		if gap := listing.at[i].Sub(listing.at[i-1]); gap < 200*time.Millisecond {
			t.Fatalf("listing request %d came %s after the one before, want at least 200ms", i+1, gap)
		}
	}
}
