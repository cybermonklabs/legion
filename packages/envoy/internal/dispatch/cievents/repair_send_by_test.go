package cievents

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

// fd1 High 2 (astra's review of 06:17): a repair's installation lookup is shared and runs on
// context.WithoutCancel, so the pass's deadline does not end it. The App holds admit its App call
// with no slot; at held, inside the permit, the view of the listener's hold is still current, so
// the permit takes a place. Then the view lapses, and the check before the send
// (AppAdmission.Confirm) waits for the slot of a call ahead until after the pass's deadline. On the
// base that wait ran on the detached lookup's context: the GET went out after the deadline, in
// the next hour of the credential, where main had sent it in the pass. Here the wait ends at the
// deadline (githubapp.WithRESTSendBy, installationReads.asking): GitHub gets no request at or
// after the deadline, and the pass keeps no place for the request it did not send (untaken).
// Fails with controls/confirm/fd1-h2-repair-deadline.patch, which lets the wait run on the
// detached context again: GitHub gets the lookup after the deadline.
func TestARepairLookupWhoseAppSlotWaitOutlastsThePassSendsNothingAfterItAndKeepsNoPlace(t *testing.T) {
	t.Parallel()
	const span = time.Second
	var deadline time.Time
	var lapsedWaits atomic.Int64
	lapsed := func(ctx context.Context) (*githubapp.AppAdmission, error) {
		lapsedWaits.Add(1)
		select {
		case <-time.After(time.Until(deadline) + span):
			return &githubapp.AppAdmission{}, nil
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", githubapp.ErrAppCallNotAdmitted, context.Cause(ctx))
		}
	}
	var currentAtHeld atomic.Int64
	current := func(context.Context) (*githubapp.AppAdmission, error) {
		currentAtHeld.Add(1)
		return &githubapp.AppAdmission{Confirm: lapsed}, nil
	}
	holds := githubapp.AppHolds(func(context.Context) (githubapp.AppAdmission, error) {
		return githubapp.AppAdmission{Confirm: current}, nil
	})
	var mu sync.Mutex
	var lookups []time.Time
	rig := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/installation" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		lookups = append(lookups, time.Now())
		mu.Unlock()
		fmt.Fprint(w, `{"id":7,"account":{"login":"acme"}}`)
	}, githubapp.WithLimits(&budgetHolds{}), githubapp.WithAppHolds(holds))
	began := time.Now()
	deadline = began.Add(span)
	r := &installationReads{account: "acme", allowance: CIRepairReadsPerPass, deadline: deadline, pace: time.Millisecond,
		pass: newRepairPass(began, span), seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*span)
	defer cancel()
	_, err := rig.client.RepositoryInstallation(r.asking(ctx), "acme", "web")
	if currentAtHeld.Load() == 0 || lapsedWaits.Load() == 0 {
		t.Fatalf("UNKNOWN: the App holds were confirmed %d times at held and %d times before the send, want both; err = %v",
			currentAtHeld.Load(), lapsedWaits.Load(), err)
	}
	mu.Lock()
	sent := append([]time.Time(nil), lookups...)
	mu.Unlock()
	late := 0
	for _, at := range sent {
		if !at.Before(deadline) {
			late++
		}
	}
	if late != 0 {
		t.Fatalf("GitHub got %d of %d installation lookups at or after the pass's deadline (err = %v), want 0: "+
			"the wait for the App holds' slot after the permit outlasted the pass", late, len(sent), err)
	}
	if places := r.taken().sent; places != len(sent) {
		t.Fatalf("the pass holds %d places for %d requests GitHub got, want one place for each request sent", places, len(sent))
	}
}
