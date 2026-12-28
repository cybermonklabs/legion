package api

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestFailedHeadDiscoveryKeepsTheExactRecordedDeliveryMerge(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "maintenance"
	for _, route := range []struct {
		name string
		read func(*testing.T, http.Handler, string) issueResults
	}{
		{"v1", readResults},
		{"v2", readChecksV2},
	} {
		for _, failDiscovery := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/discovery_failure_%t", route.name, failDiscovery), func(t *testing.T) {
				t.Parallel()
				var refused atomic.Int32
				handler, database, _ := resultsGitHubServed(t, map[string]bool{repo: true}, nil, "main",
					func(base, commit string) (int, string) {
						switch {
						case base == afterMergeH1 && commit == baseMergeCommit:
							return http.StatusForbidden, ""
						case base == branch && commit == afterMergeC1, base == afterMergeC1 && commit == baseMergeCommit:
							return http.StatusOK, "behind"
						default:
							return http.StatusOK, "diverged"
						}
					}, gitHubRoute{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
						if failDiscovery && r.PathValue("sha") == strayCommit {
							refused.Add(1)
							w.WriteHeader(http.StatusBadGateway)
							return
						}
						fmt.Fprint(w, "[]")
					}})
				issue := issueInRepository(t, handler, afterMergeProject, repo, "A stored delivery merge beside a failed head lookup").Key
				closeCheckDocument(t, handler, issue, ciCheckBlock("k5", `when="after_merge"`)+"\n"+ciCheckBlock("k7", `when="before_merge"`))
				writeKnownMergeOnBase(t, database, repo, 70, headCommit, issue, branch, baseMergeCommit)
				writeKnownBranchLanding(t, database, 71, branch, "main", afterMergeH1, afterMergeM)
				exact := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", baseMergeCommit)
				unplaced := recordAfterMerge(t, handler, issue, "k5", "tester", "pass", afterMergeC1)
				head := recordAfterMerge(t, handler, issue, "k7", "tester", "pass", strayCommit)

				before := refused.Load()
				read := route.read(t, handler, issue)
				if (refused.Load() > before) != failDiscovery {
					t.Fatalf("commit pull lookup refusals = %d, want failure %v", refused.Load()-before, failDiscovery)
				}
				if failDiscovery {
					for _, row := range []struct{ check, result string }{{"k5", unplaced}, {"k7", head}} {
						got := standsAt(t, read, row.check, row.result, "the result without a recorded merge basis", "unknown", false)
						if got.Reason != "read_failed" {
							t.Errorf("%s result stands %+v, want read_failed", row.check, got)
						}
					}
					if pass := checkOf(t, read, "k5").PassStands; pass.Answer != "unknown" || pass.Reason != "read_failed" {
						t.Fatalf("after-merge delivery answers %+v, want unknown/read_failed", pass)
					}
					closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusServiceUnavailable, closeCheckUnreadable, "k5 (unknown, read_failed)")
				} else {
					standsAt(t, read, "k5", unplaced, "the descendant on the only recorded branch", "other_commit", false)
					closeCheckRefusal(t, closeCheckPatch(t, handler, issue, "done"), http.StatusConflict, closeCheckNotPassing, "k5")
				}
				closeCheckStatus(t, database, issue, "triage", false)
				got := standsAt(t, read, "k5", exact, "the exact recorded delivery merge", "at_basis", false)
				if got.Basis == nil || got.Basis.Branch != branch || got.Basis.MergeCommit != baseMergeCommit {
					t.Errorf("the exact recorded merge has basis %+v, want %s at %s", got.Basis, branch, baseMergeCommit)
				}
				if route.name == "v1" && resultRead(t, read, "k5", exact).Currency != "current" {
					t.Error("v1 did not mark the exact recorded merge current")
				}
			})
		}
	}
}
