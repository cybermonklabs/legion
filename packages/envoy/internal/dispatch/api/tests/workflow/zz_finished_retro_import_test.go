//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestZZFinishedRetroImport(t *testing.T) {
	dir := os.Getenv("ZZ_DIR")
	for _, name := range []string{"no-retro", "finished-retro", "open-retro", "no-retro+ids", "finished-retro+ids", "open-retro+ids",
		"no-retro+signed", "no-retro+ids+signed", "no-retro+first", "no-retro+ids+first", "no-retro+later", "two-pulls", "two-pulls+ids", "no-pull"} {
		t.Run(name, func(t *testing.T) {
			source, how, _ := strings.Cut(name, "+")
			ids, signed, first, later := strings.HasPrefix(how, "ids"), strings.HasSuffix(how, "signed"), strings.HasSuffix(how, "first"), how == "later"
			addIDs := func(body map[string]any) {
				for _, a := range body["attempts"].([]any) {
					launches, _ := a.(map[string]any)["launches"].([]any)
					for _, l := range launches {
						if place, _ := l.(map[string]any)["placement"].(map[string]any); place != nil && place["pull_request"] != nil {
							place["repository_id"], place["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, int(place["pull_request"].(float64)))
						}
					}
				}
			}
			settled := testserver.NewTaskSettlementFixture(t)
			rig := settled.TaskWorkflowRig
			issue := rig.Issue.Key
			raw, err := os.ReadFile(filepath.Join(dir, source+".import.json"))
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(strings.ReplaceAll(string(raw), "LEGION-209", issue)), &body); err != nil {
				t.Fatal(err)
			}
			if ids {
				addIDs(body)
			}
			apitest.SeedExec(t, rig.Database, "the protected default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))
			rig.Worker(t, "ses-impl")
			merger := rig.Worker(t, "ses-merger")
			view := func(step string) string {
				t.Helper()
				answer := rig.Call(t, http.MethodGet, "/workflow", rig.Daemon, nil)
				if answer.Code != http.StatusOK {
					t.Fatalf("%s: read the workflow: %d %s", step, answer.Code, answer.Body.String())
				}
				got := answer.Body.String()
				if err := os.WriteFile(filepath.Join(dir, name+"."+step+".view.json"), []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
				return got
			}
			put := func(step string) {
				t.Helper()
				answer := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, body)
				t.Logf("ZZ %s %s: %d %.300s", name, step, answer.Code, answer.Body.String())
				if answer.Code != http.StatusOK {
					t.Fatalf("%s was refused", step)
				}
			}
			rows := func() [3]int64 {
				return [3]int64{
					apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_attempts where issue_key = $1`, issue),
					apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_reports where issue_key = $1`, issue),
					apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_slots where issue_key = $1`, issue),
				}
			}
			mergeCommit := apitest.MergeCommit
			var observe func(repo string, number int, repositoryID, pullID int64, at time.Time, action, body string, changeHead ...func(map[string]any))
			if signed {
				observe, mergeCommit = startSignedPullIntake(t, rig), apitest.TaskWorkflowHead
			}
			merge := func() {
				if signed {
					repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
					at := time.Now().UTC().Truncate(time.Second)
					observe(apitest.SettlementRepo, apitest.SettlementPull, repositoryID, pullID, at.Add(time.Second), "edited", "Dispatch: "+issue)
					observe(apitest.SettlementRepo, apitest.SettlementPull, repositoryID, pullID, at.Add(2*time.Second), "closed", "Dispatch: "+issue)
					var stored string
					if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull).Scan(&stored); err != nil {
						t.Fatal(err)
					}
					t.Logf("ZZ %s what the signed events left: %.900s", name, stored)
					return
				}
				mergeTaskPull(t, settled, apitest.SettlementPull, apitest.TaskWorkflowHead, apitest.MergeCommit)
			}
			if source == "two-pulls" {
				mergeTaskPull(t, settled, 69, "fedcba9876543210fedcba9876543210fedcba98", strings.Repeat("7", 40))
			}
			if first {
				merge()
			}
			put("import at the first boot")
			seen, held := view("1-imported"), rows()
			put("the same import at a second boot")
			second := view("2-again")
			put("the same import at a third boot")
			if later {
				var withIDs map[string]any
				again, err := json.Marshal(body)
				if err != nil || json.Unmarshal(again, &withIDs) != nil {
					t.Fatal(err)
				}
				addIDs(withIDs)
				answer := rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, withIDs)
				t.Logf("ZZ %s THE IMPORT AGAIN, NOW WITH THE IDS: %d %.400s", name, answer.Code, answer.Body.String())
			}
			third := view("3-third")
			t.Logf("ZZ %s: attempts, reports and slots after the first import %v, after the third %v; the three views are equal: %t %t",
				name, held, rows(), seen == second, second == third)
			if source != "no-pull" && !first {
				merge()
			}
			view("4-merged")
			var binding, attempt string
			for _, a := range body["attempts"].([]any) {
				row := a.(map[string]any)
				if row["report"] != nil {
					continue
				}
				launches, _ := row["launches"].([]any)
				for _, l := range launches {
					if launch := l.(map[string]any); launch["session"] == "ses-merger" {
						binding, attempt = launch["binding_id"].(string), row["id"].(string)
					}
				}
			}
			if binding != "" {
				answer := rig.Serve(rig.ReportRequest(t, attempt, merger, report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
					Summary: "Merged the pull request.", Commit: apitest.TaskWorkflowHead,
					PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull, MergeCommit: mergeCommit}}}, uuid.NewString()))
				t.Logf("ZZ %s the merger's report: %d %.400s", name, answer.Code, answer.Body.String())
				if answer.Code != http.StatusOK {
					t.Errorf("the merger's report was refused, so this case says nothing of the daemon's close rule")
				}
			}
			view("5-merger-reported")
			put("the same import at a boot after the merge")
			view("6-again-after-merge")
			settled.Team, _ = body["team_run"].(string)
			for _, slot := range settled.Workflow(t).Tasks {
				if !strings.HasPrefix(slot.Key, "generated/retro/") {
					continue
				}
				second := testserver.TakeGeneratedRolesTask(t, settled, slot)
				worker := rig.Worker(t, "ses-second-retro")
				settled.ReportFor(t, second, settled.ConfirmAt(t, second, worker, apitest.TaskWorkflowHead), worker, report.Facts{Summary: "Looked back at the change."})
				t.Logf("ZZ %s the retro that Dispatch asked for is done: %s", name, slot.Key)
			}
			view("7-second-retro-passed")
			slots, err := rig.Database.Pool.Query(t.Context(), `select to_jsonb(s)::text from workflow_task_slots s where issue_key = $1 order by 1`, issue)
			if err != nil {
				t.Fatal(err)
			}
			for slots.Next() {
				var slot string
				if err := slots.Scan(&slot); err != nil {
					t.Fatal(err)
				}
				t.Logf("ZZ %s slot %.420s", name, slot)
			}
			slots.Close()
			var revision int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, issue).Scan(&revision); err != nil {
				t.Fatal(err)
			}
			closed := rig.Call(t, http.MethodPost, "/close", rig.Daemon, map[string]any{"request_id": uuid.NewString(), "expected_revision": revision})
			t.Logf("ZZ %s DISPATCH'S OWN CLOSE: %d %.900s", name, closed.Code, closed.Body.String())
		})
	}
}
