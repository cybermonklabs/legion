//go:build testhooks

package going_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func claimWithin(t *testing.T, client agentwire.Client, instance string) (agentwire.ClaimAnswer, error) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	return client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
}

func TestARunWhoseSignInCannotBeConfirmedWaitsAsideAndAnotherPersonsRunIsTakenAtOnce(t *testing.T) {
	t.Parallel()
	w, issuer := newRenewableCommandWitness(t)
	ctx := t.Context()
	worker, err := api.ServerListenPlannerAtItsDirectoryForTest(w.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { worker.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	alicesIssue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Alice's ferry work")
	bobsIssue := w.FileIssue(t, "Bob's ferry work")
	alices := w.ProposeAs(t, w.Alice, client, "rename "+alicesIssue, apitest.E4Rename(t, alicesIssue, "Alice's renamed work"))
	bobs := w.ProposeAs(t, w.Bob, client, "rename "+bobsIssue, apitest.E4Rename(t, bobsIssue, "Bob's renamed work"))
	w.ApproveAs(t, w.Alice, alices)
	w.ApproveAs(t, w.Bob, bobs)

	apitest.SeedExec(t, w.Db, "lapse alice's membership", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, apitest.CommandWitnessAlice)
	issuer.FailToken(http.StatusServiceUnavailable, "")
	claim, err := claimWithin(t, client, "the-worker")
	if err != nil || claim.Run == nil || apitest.CommandBarRuns+"/"+claim.Run.ID != bobs {
		t.Fatalf("the claim beside alice's unconfirmable run = %+v, %v; want bob's run %s", claim.Run, err, bobs)
	}
	refreshes := issuer.Refreshes()
	var state string
	var held bool
	var kills int
	if err := w.Db.Pool.QueryRow(ctx, `select state, lease_ends_at > now(), kills from going_runs where id = $1`,
		alices[len(apitest.CommandBarRuns)+1:]).Scan(&state, &held, &kills); err != nil || state != "queued" || !held || kills != 0 {
		t.Fatalf("alice's run is %q, held %t, killed %d times (%v); want queued, held and never killed", state, held, kills, err)
	}

	shortly, stop := context.WithTimeout(ctx, 2*time.Second)
	again, err := client.Claim(shortly, agentwire.ClaimRequest{Instance: "the-worker"})
	stop()
	var refusal *agentwire.Error
	if again.Run != nil || errors.As(err, &refusal) {
		t.Fatalf("a claim while alice's run is held = %+v, %v; want no run and no refusal", again.Run, err)
	}
	if got := issuer.Refreshes(); got != refreshes {
		t.Fatalf("a claim while alice's run is held asked the issuer %d more times", got-refreshes)
	}

	issuer.FailToken(0, "")
	apitest.SeedExec(t, w.Db, "let the hold pass", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, alices[len(apitest.CommandBarRuns)+1:])
	claim, err = claimWithin(t, client, "the-worker")
	if err != nil || claim.Run == nil || apitest.CommandBarRuns+"/"+claim.Run.ID != alices {
		t.Fatalf("the claim once the hold passed = %+v, %v; want alice's run %s", claim.Run, err, alices)
	}
}

func TestAnApprovedRunStartsItsWorkWithNoCrashOfItsPlanningCounted(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ctx := t.Context()
	worker, err := api.ServerListenPlannerAtItsDirectoryForTest(w.Server, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { worker.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.ProposeAs(t, w.Alice, client, "rename "+issue, apitest.E4Rename(t, issue, "Renamed ferry work"))
	id := path[len(apitest.CommandBarRuns)+1:]
	apitest.SeedExec(t, w.Db, "the planning stopped twice without an end", `update going_runs set kills = 2 where id = $1`, id)
	w.ApproveAs(t, w.Alice, path)

	claim, err := claimWithin(t, client, "first-worker")
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the claim of the approved run = %+v, %v", claim.Run, err)
	}
	apitest.SeedExec(t, w.Db, "the worker dies", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id)
	claim, err = claimWithin(t, client, "second-worker")
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the takeover after one death in the work = %+v, %v; want the run", claim.Run, err)
	}
	var state string
	var kills int
	if err := w.Db.Pool.QueryRow(ctx, `select state, kills from going_runs where id = $1`, id).Scan(&state, &kills); err != nil || state != "working" || kills != 1 {
		t.Fatalf("the run is %q with %d deaths counted (%v); want working with 1", state, kills, err)
	}
}
