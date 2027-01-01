package mergebot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/google/uuid"
)

func TestPendingHalfBlockedOnlyByCooldownIsNotConsumed(t *testing.T) {
	t.Parallel()
	for _, cooling := range []bool{false, true} {
		t.Run(map[bool]string{false: "control_no_cooldown", true: "temporary_cooldown"}[cooling], func(t *testing.T) {
			r := newStagingRig(t)
			split := seedStagingSplit(t, r, [][]int{{1, 2}, {3, 4}})
			if cooling {
				st := mergebot.Staging{Repo: stagingRepo, ID: uuid.Must(uuid.NewV7()), Group: r.group.ID, BaseSHA: r.group.BaseSHA, Members: r.group.Members[:2]}
				if ok, err := r.s.StartStaging(t.Context(), st, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
				if ok, err := r.s.EndStalledStaging(t.Context(), stagingRepo, st.ID, st.Progress(), "temporary worker outage", mergebot.ModeStage, nil); err != nil || !ok {
					t.Fatal(ok, err)
				}
			}
			r.step(t)
			var consumed []int
			if err := r.p.QueryRow(t.Context(), `select consumed_halves from merge_bot_stagings where id=$1`, split.ID).Scan(&consumed); err != nil {
				t.Fatal(err)
			}
			if cooling && slices.Contains(consumed, 1) {
				t.Fatalf("a temporary cooldown permanently consumed half [1 2]: %v", consumed)
			}
			if !cooling && !slices.Contains(consumed, 1) {
				t.Fatal("healthy control did not stage the first half")
			}
			if cooling {
				ageStagingEndings(t, r, 31*time.Minute)
				r.step(t)
			}
			found := false
			for _, st := range r.all(t) {
				if st.HalfOf == split.ID && len(st.Members) == 2 && st.Members[0].Number == 1 && st.Members[1].Number == 2 {
					found = true
				}
			}
			if !found {
				t.Fatal("the first half did not stage as a half after its cooldown")
			}
		})
	}
}
