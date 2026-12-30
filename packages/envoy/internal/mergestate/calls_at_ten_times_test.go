package mergestate

import (
	"encoding/json"
	"testing"
	"time"
)

const (
	openPulls    = 1707
	watchedPulls = 458
)

//nolint:paralleltest // runLoad sets the process's garbage collector (debug.SetGCPercent).
func TestMergeStateCallsAtTenTimes(t *testing.T) {
	const push, end = time.Minute, 15 * time.Minute
	queries := map[int]int{}
	for _, times := range []int{1, 10} {
		watched := []loadRepo{{owner: loadMain.owner, name: loadMain.repo, branches: []loadBranch{{loadMain.name, times * watchedPulls}}}}
		result := runLoad(t, loadRow{repos: watched, pushes: pushesTo(loadMain, 1, push), fake: loadMeasured, runs: push, quiet: end - push})
		checkOneNoticeEach(t, result)
		var asked int
		for _, request := range result.requests[loadMain.owner] {
			if request.start < push || request.start > end-2*time.Minute {
				t.Fatalf("the reader sent a query at %s, want every one between the push at %s and 2 minutes before the end at %s", request.start, push, end)
			}
			asked += len(request.pulls)
		}
		queries[times] = len(result.requests[loadMain.owner])
		if least := 2 * times * watchedPulls; asked < least {
			t.Errorf("one push asked for %d pull requests, want each of the %d watched ones at least twice, since GitHub answers UNKNOWN first", asked, times*watchedPulls)
		}
		line, err := json.Marshal(struct {
			Caller  string `json:"caller"`
			Unit    string `json:"unit"`
			Open    int    `json:"open"`
			REST    int    `json:"rest"`
			GraphQL int    `json:"graphql"`
		}{"merge_state", "event", times * openPulls, 0, queries[times]})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s", line)
	}
	if queries[10] <= queries[1] || queries[10] > 20*queries[1] {
		t.Errorf("one push made %d queries, and %d at ten times the pull requests", queries[1], queries[10])
	}
}
