package store

import (
	"reflect"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestForceStartOwnerSeedReportsStoredOutcomes(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	seed := func(owner string, want ForceStartSeedOutcome) {
		t.Helper()
		got, err := database.SeedForceStartOwner(ctx, owner)
		if err != nil || got != want {
			t.Fatalf("seed %q = %q, %v; want %q", owner, got, err, want)
		}
	}
	seed("", ForceStartSeedUnset)
	grants, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || len(grants) != 0 {
		t.Fatalf("unset boot seeded a fallback: %+v, %v", grants, err)
	}
	seed("owner-a@example.com", ForceStartSeedWritten)
	first, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || len(first) != 1 || first[0].Holder.Person != "owner-a@example.com" ||
		first[0].GrantedBy != "deployment-configuration" || first[0].GrantedAt.IsZero() {
		t.Fatalf("first owner's stored seed: %+v, %v", first, err)
	}
	seed("owner-a@example.com", ForceStartSeedPresent)
	repeated, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || !reflect.DeepEqual(repeated, first) {
		t.Fatalf("repeat boot overwrote the giver/time or added a grant: %+v, %v; first=%+v", repeated, err, first)
	}
	seed("owner-b@example.com", ForceStartSeedWritten)
	changed, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || len(changed) != 2 || !reflect.DeepEqual(changed[0], first[0]) ||
		changed[1].Holder.Person != "owner-b@example.com" || changed[1].GrantedBy != "deployment-configuration" {
		t.Fatalf("owner change removed or changed A, or failed to seed B: %+v, %v", changed, err)
	}
	seed("", ForceStartSeedUnset)
	unset, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || !reflect.DeepEqual(unset, changed) {
		t.Fatalf("unsetting configuration changed stored grants: %+v, %v", unset, err)
	}
}

func TestConcurrentForceStartOwnerSeedsReportOneInsertion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	type answer struct {
		outcome ForceStartSeedOutcome
		err     error
	}
	answers := make(chan answer, 2)
	var start sync.WaitGroup
	start.Add(1)
	for range 2 {
		go func() {
			start.Wait()
			outcome, err := database.SeedForceStartOwner(ctx, "owner@example.com")
			answers <- answer{outcome, err}
		}()
	}
	start.Done()
	counts := map[ForceStartSeedOutcome]int{}
	for range 2 {
		got := testwait.Receive(t, "a concurrent seed's stored outcome", answers)
		if got.err != nil {
			t.Fatal(got.err)
		}
		counts[got.outcome]++
	}
	if counts[ForceStartSeedWritten] != 1 || counts[ForceStartSeedPresent] != 1 {
		t.Fatalf("concurrent seed reports = %v, want one written and one already present", counts)
	}
	grants, _, err := database.ForceStartGrants(ctx, 4, 0)
	if err != nil || len(grants) != 1 {
		t.Fatalf("concurrent seeds stored %+v, %v; want one grant", grants, err)
	}
}
