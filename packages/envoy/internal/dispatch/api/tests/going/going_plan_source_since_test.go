//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func sourceShows(row goingplan.Row, branch string) bool {
	var now map[string]any
	return json.Unmarshal(row.Before, &now) == nil && len(now) == 1 && now["branch"] == branch
}

// TestASourceChangeWaitsAgainWhenTheSourceMovedAfterItsPlanWasShown: the person's plan moves a
// project's spec or architecture source to another branch, or removes it. Its row shows the branch
// of the source as the project's list of sources holds it. The branch is changed outside the bar
// after the plan shows it: the approval of the plan as it was shown releases nothing to a worker,
// and the row shows the branch now and waits. Approved again, the row waits at its write once the
// branch moves again, and writes nothing. A move of a member that the write does not set changes
// nothing: the approval of the plan as it was shown writes the change.
func TestASourceChangeWaitsAgainWhenTheSourceMovedAfterItsPlanWasShown(t *testing.T) {
	t.Parallel()
	const repo = "legion/arch"
	for _, kind := range []string{"spec-sources", "architecture-sources"} {
		for method, body := range map[string]map[string]any{http.MethodPut: {"branch": "release"}, http.MethodDelete: nil} {
			for moved, member := range map[bool]string{true: "branch", false: "created_at"} {
				t.Run(kind+"_"+method+"_after_its_"+member+"_moved", func(t *testing.T) {
					t.Parallel()
					fake := apitest.TwoSourceFake()
					w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
						app := testserver.ArchitectureAppOptions(t, fake)
						options.App, options.GithubAPIBase = app.App, app.GithubAPIBase
					})
					project := apitest.CommandWitnessProject
					apitest.CreateTestProject(t, w.Alice, project)
					source := "/api/v2/projects/" + project + "/" + kind + "/" + repo
					name := func(branch string) {
						changedSinceWrite(t, w, "name the source's branch "+branch, http.MethodPut, source, map[string]any{"branch": branch}, http.StatusOK)
					}
					branch := func() string {
						var listed struct {
							Items []struct{ Repo, Branch string }
						}
						if err := json.Unmarshal(changedSinceWrite(t, w, "list the sources", http.MethodGet, "/api/v2/projects/"+project+"/"+kind, nil, http.StatusOK), &listed); err != nil {
							t.Fatal(err)
						}
						for _, item := range listed.Items {
							if item.Repo == repo {
								return item.Branch
							}
						}
						return ""
					}
					move := func(set string) {
						apitest.SeedExec(t, w.Db, "move the source's "+member+" outside the bar", `update `+strings.ReplaceAll(kind, "-", "_")+` set `+set+`
							where project_key = $1 and repo = $2`, project, repo)
					}
					name("main")
					path, client := w.Propose(t, "change the source "+repo, apitest.CommandCall(t, method, source, body))
					shown := w.ReadPlan(t, path)
					if len(shown.Rows) != 1 {
						t.Fatalf("the plan shows %+v, want one row", shown.Rows)
					}
					if !sourceShows(shown.Rows[0], "main") {
						t.Errorf("the row shows the source as %s, want its branch main alone, as the list of sources holds it", shown.Rows[0].Before)
					}
					tick := apitest.CommandTick{Row: 0, Tick: true}
					if !moved {
						move(`created_at = created_at - interval '1 day'`)
						apitest.RequireCommandStatus(t, "approve the plan as it was shown", w.Review(t, path, shown, tick), http.StatusOK)
						apitest.ApplyCommandRows(t, client, shown.Run, []int{0})
						if now, want := branch(), map[string]string{http.MethodPut: "release", http.MethodDelete: ""}[method]; now != want {
							t.Errorf("the source reads branch %q after the approved %s, want %q", now, method, want)
						}
						return
					}
					move(`branch = 'hotfix'`)
					if res := w.Review(t, path, shown, tick); res.Code != http.StatusOK && res.Code != http.StatusConflict {
						t.Fatalf("the approval of the plan as it was shown answered %d %s", res.Code, res.Body)
					}
					if claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "source-since-witness"}); err != nil || claim.Run != nil {
						t.Fatalf("the approval of a row whose source changed after the plan showed it released the row to a worker: %+v, %v", claim.Run, err)
					}
					fresh := w.ReadPlan(t, path)
					if fresh.Version == shown.Version || fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || !sourceShows(fresh.Rows[0], "hotfix") {
						t.Fatalf("after the source moved the plan is %s with rows %+v, want a new version whose row shows the branch now and waits", fresh.State, fresh.Rows)
					}
					if now := branch(); now != "hotfix" {
						t.Fatalf("the source reads branch %q after the approval of the plan as it was shown, want hotfix: the bar wrote it", now)
					}
					apitest.RequireCommandStatus(t, "approve the row as it shows the source now", w.Review(t, path, fresh, tick), http.StatusOK)
					run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
					name("main")
					row := run.Rows[0]
					_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
						Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
					apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
					if now := branch(); now != "main" {
						t.Errorf("the source reads branch %q after its row waited at the write, want main, as it was named outside the bar", now)
					}
					if waits := w.ReadPlan(t, path); waits.State != "waiting" || waits.Rows[0].State != "waiting" || !sourceShows(waits.Rows[0], "main") {
						t.Errorf("the plan is %s with its row %s showing %s, want it waiting again with the branch now", waits.State, waits.Rows[0].State, waits.Rows[0].Before)
					}
				})
			}
		}
	}
}

// TestASourceRowReadsItsRepositoryAsItsRouteSpellsIt: the person's plan changes or removes a
// project's source through a path that spells its repository in other letters and with .git, a
// path its route reads as the source the project holds. The row shows the branch of that source,
// and waits again when the branch moves outside the bar after the plan shows it. A repository of a
// near name is no source the project holds: its row shows none.
func TestASourceRowReadsItsRepositoryAsItsRouteSpellsIt(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"spec-sources", "architecture-sources"} {
		for method, body := range map[string]map[string]any{http.MethodPut: {"branch": "release"}, http.MethodDelete: nil} {
			for spelled, held := range map[string]bool{"Legion/Arch.git": true, "legion/arch-old": false, "legion/arc": false} {
				t.Run(kind+"_"+method+"_"+strings.ReplaceAll(spelled, "/", "_"), func(t *testing.T) {
					t.Parallel()
					w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
						app := testserver.ArchitectureAppOptions(t, apitest.TwoSourceFake())
						options.App, options.GithubAPIBase = app.App, app.GithubAPIBase
					})
					project := apitest.CommandWitnessProject
					apitest.CreateTestProject(t, w.Alice, project)
					sources := "/api/v2/projects/" + project + "/" + kind + "/"
					changedSinceWrite(t, w, "name the source legion/arch on main", http.MethodPut, sources+"legion/arch", map[string]any{"branch": "main"}, http.StatusOK)
					path, client := w.Propose(t, "change the source "+spelled, apitest.CommandCall(t, method, sources+spelled, body))
					shown := w.ReadPlan(t, path)
					if len(shown.Rows) != 1 {
						t.Fatalf("the plan shows %+v, want one row", shown.Rows)
					}
					if !held {
						if before := strings.TrimSpace(string(shown.Rows[0].Before)); before != "" && before != "null" {
							t.Errorf("the row of %s shows the source as %s, want none: the project holds no source from it", spelled, before)
						}
						return
					}
					if !sourceShows(shown.Rows[0], "main") {
						t.Errorf("the row of %s shows the source as %s, want the branch main of legion/arch, the source its route reads", spelled, shown.Rows[0].Before)
					}
					apitest.SeedExec(t, w.Db, "move the source's branch outside the bar", `update `+strings.ReplaceAll(kind, "-", "_")+` set branch = 'hotfix'
						where project_key = $1 and repo = 'legion/arch'`, project)
					if res := w.Review(t, path, shown, apitest.CommandTick{Row: 0, Tick: true}); res.Code != http.StatusOK && res.Code != http.StatusConflict {
						t.Fatalf("the approval of the plan as it was shown answered %d %s", res.Code, res.Body)
					}
					if claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "source-spelled-witness"}); err != nil || claim.Run != nil {
						t.Fatalf("the approval of a row of %s whose source changed after the plan showed it released the row to a worker: %+v, %v", spelled, claim.Run, err)
					}
					if fresh := w.ReadPlan(t, path); fresh.Version == shown.Version || fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || !sourceShows(fresh.Rows[0], "hotfix") {
						t.Fatalf("after the source moved the plan is %s with rows %+v, want a new version whose row shows the branch now and waits", fresh.State, fresh.Rows)
					}
				})
			}
		}
	}
}
