package workflowstore

import "testing"

func TestSelectAttestationJoinPrefersTheCoveringNeed(t *testing.T) {
	t.Parallel()
	seen := map[string]map[string]bool{
		"left":   {"left": true},
		"right":  {"left": true, "right": true},
		"joined": {"left": true, "right": true, "joined": true},
	}
	join, err := selectAttestationJoin([]string{"left", "right"}, []string{"joined"}, func(task string) (map[string]bool, error) {
		return seen[task], nil
	})
	if err != nil || join != "joined" {
		t.Fatalf("selected join %q, err=%v; want the covering dependency joined", join, err)
	}
}
