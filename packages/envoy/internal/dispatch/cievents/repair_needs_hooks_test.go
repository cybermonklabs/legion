//go:build testhooks

package cievents

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Nothing is lost, and a pass may send 40 requests of an installation: its lookup, its token, one an
// object and a listing's pages, never-read needs first, in due order. A read that does not fit leaves its
// place to the next one. The lookup, the token, a short suite's listing of 3 pages, never read and due
// first, and 33 of 99 unresolved runs never read take 38. Another listing of 3 pages is next and does not
// fit in the 2 that are left, so it waits, and the two runs due after it take them. The other runs wait,
// with 3 unresolved runs read before, due earlier than any of them. Mutants: a listing counted as one
// request, with 2 requests left, is started and cut (fails); needs read before put first (fails).
func TestTheBudgetSpendsOnePerPageAndPutsNewNeedsFirst(t *testing.T) {
	t.Parallel()
	const room = 40
	rig := newNeedsRig(t)
	sha := headSHA(80)
	rig.openHead(testRepo, 80, sha)
	rig.doneRun(8000, 880, sha, otherApp, mins(0))
	rig.doneSuite(880, sha, 250, 1, mins(0))
	rig.doneRun(8001, 882, sha, otherApp, mins(41))
	rig.doneSuite(882, sha, 250, 1, mins(41).Add(30*time.Second))
	failed := func(id int64, unsettled int) runRow {
		return runRow{ID: id, HeadSHA: sha, runState: runState{AppID: otherApp, CheckSuiteID: 881, Status: "completed", Conclusion: "failure"},
			FirstDeliveryAt: new(mins(0)), LastDeliveryAt: new(mins(0)), Unresolved: true, UnresolvedAt: new(mins(unsettled))}
	}
	var want []string
	for page := 1; page <= 3; page++ {
		runs := make([]string, min(100, 250-(page-1)*100))
		for i := range runs {
			runs[i] = runJSON(int64(8000+(page-1)*100+i), 880, otherApp, sha, "completed", "success", mins(0))
		}
		key := fmt.Sprintf("GET /repos/%s/check-suites/880/check-runs?filter=latest&page=%d&per_page=100", testRepo, page)
		rig.set(key, needAnswer{status: 200, body: listingJSON(runs...), next: (page + 1) % 4})
		want = append(want, key)
	}
	for i := 1; i <= 99; i++ {
		rig.run(failed(int64(9100+i), 10+i))
		if i <= 35 {
			want = append(want, runRead(int64(9100+i)))
		}
	}
	for i := 1; i <= 3; i++ {
		run := failed(int64(9200+i), 0)
		run.ReadAt, run.ReadStatus = new(mins(1)), new(int32(200))
		rig.run(run)
	}
	rig.step.ReadsPerPass = room
	got := rig.passAt(mins(300), time.Minute)
	if !slices.Equal(got, want) {
		t.Errorf("the pass read\n%s\nwant the listing's 3 pages and the first 35 runs, and not the listing of 3 pages that comes when 2 requests are left:\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sent := 0
	for _, r := range rig.github.Requests() {
		if r.Path != "/rate_limit" {
			sent++
		}
	}
	if sent != room {
		t.Errorf("the pass sent %d requests, want the lookup, the token, 3 pages and 35 runs", sent)
	}
}
