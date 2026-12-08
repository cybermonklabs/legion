package cijobs

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEveryRetainedCheckRunIsRead(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	var pages []string
	if err := json.Unmarshal(fixture(t, "many-check-suites.json"), &pages); err != nil {
		t.Fatal(err)
	}
	var runPages []string
	if err := json.Unmarshal(fixture(t, "check-runs-two-pages.json"), &runPages); err != nil {
		t.Fatal(err)
	}
	s := State{Version: 1, Installation: r.options.Installation, WindowStart: r.now.AddDate(0, 0, -7), WindowEnd: r.now, DiscoveryStart: r.now.AddDate(0, 0, -72), Phase: "B", PodID: r.engine.PodID, Repositories: []RepoState{{Repository: Repository{Name: "owner-a/repo-0001"}, Stage: "heads", Heads: []string{"sha-a"}}}}
	writeTestJSON(t, filepath.Join(r.dir, StateName(r.options.Installation)), s)
	r.reply = func(call string) Answer {
		if strings.Contains(call, "/check-suites?") {
			page := 1
			for n := 2; n <= 11; n++ {
				if strings.Contains(call, fmt.Sprint("page=", n, "&")) {
					page = n
				}
			}
			a, err := ParseHTTP([]byte(pages[page-1]))
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		if strings.Contains(call, "/check-suites/9000000000/check-runs?") {
			page := 0
			if strings.Contains(call, "page=2&") {
				page = 1
			}
			a, err := ParseHTTP([]byte(runPages[page]))
			if err != nil {
				t.Fatal(err)
			}
			return a
		}
		if strings.Contains(call, "/check-suites/9000000001/check-runs?") || strings.Contains(call, "/check-suites/9000000002/check-runs?") {
			return capturedAnswer(t, "superseded-check-runs.json")
		}
		return r.defaultReply(call)
	}
	s = r.finish()
	if countCalls(r.calls, "/check-suites/") != 1002 || countCalls(r.calls, "/commits/sha-a/check-runs?") != 0 || s.Repositories[0].Sample[0].Truncated || len(s.Repositories[0].Sample[0].CheckIDs) != 103 {
		t.Fatalf("suite reads=%d capped commit endpoint=%d sample=%+v", countCalls(r.calls, "/check-suites/"), countCalls(r.calls, "/commits/sha-a/check-runs?"), s.Repositories[0].Sample)
	}
	records := 0
	for _, part := range s.Parts {
		for _, a := range partAnswers(t, filepath.Join(r.dir, part.Name)) {
			if a.Purpose == "suite-check-runs" {
				var body struct {
					Runs []json.RawMessage `json:"check_runs"`
				}
				if err := json.Unmarshal(a.Body, &body); err != nil {
					t.Fatal(err)
				}
				records += len(body.Runs)
				if !strings.Contains(a.Call, "filter=all") {
					t.Fatal("suite run read used latest filter")
				}
			}
		}
	}
	if records != 105 {
		t.Fatalf("raw check records=%d want 105 including the cross-suite duplicate; 103 unique records", records)
	}
}
func TestRetainedBranchHistoryAddsOldHeadsAndCachesSharedRoots(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.reply = func(call string) Answer {
		switch {
		case strings.Contains(call, "/branches?"):
			return answerJSON([]any{map[string]any{"commit": map[string]string{"sha": "head-a"}}, map[string]any{"commit": map[string]string{"sha": "head-b"}}, map[string]any{"commit": map[string]string{"sha": "head-refused"}}})
		case strings.Contains(call, "/commits?") && strings.Contains(call, "sha=head-a"):
			if strings.Contains(call, "since=") {
				t.Fatal("retained history was date-filtered")
			}
			return answerJSON([]any{map[string]any{"sha": "head-a"}, map[string]any{"sha": "old-head"}, map[string]any{"sha": "head-b"}})
		case strings.Contains(call, "/commits?") && strings.Contains(call, "sha=head-refused"):
			return capturedAnswer(t, "integration-refused.http")
		case strings.Contains(call, "/commits?") && strings.Contains(call, "sha=head-b"):
			t.Error("read a root already covered by the first history")
			return answerJSON([]any{})
		case strings.Contains(call, "/pulls?"):
			return answerJSON([]any{map[string]any{"updated_at": r.now.Add(-time.Hour), "head": map[string]string{"sha": "head-a"}}})
		}
		return r.defaultReply(call)
	}
	s := r.finish()
	repo := s.Repositories[0]
	found := false
	for _, head := range repo.Heads {
		if head == "old-head" {
			found = true
		}
	}
	if !found || countCalls(r.calls, "sha=head-a") != 1 || countCalls(r.calls, "sha=head-b") != 0 {
		t.Fatalf("history frame %+v calls %v", repo.Heads, r.calls)
	}
	failed := false
	for _, f := range repo.Failures {
		if f.Purpose == "history" && f.Seq > 0 {
			failed = true
		}
	}
	if !failed {
		t.Fatal("failed retained root was silently lost")
	}
	raw, _ := json.Marshal(repo)
	if !strings.Contains(string(raw), "ref_list_at") || !strings.Contains(string(raw), "visited") {
		t.Fatalf("history evidence missing %s", raw)
	}
}
func TestTheCollectorFetchesApprovalHistoryWithoutDeploymentJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, deployments string
		approvals         bool
		joined, unjoined  float64
		field, reasonIn   string
	}{
		{"deployment 403", "refused", true, 0, 1, "run.run_started_at", "refused with HTTP 403"},
		{"absent deployment", "absent", true, 0, 1, "run.run_started_at", "no deployment status names a collected job"},
		{"empty approvals", "absent", false, 0, 0, "", ""},
		{"a matching deployment after the grant's repair", "joined", true, 1, 0, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newEngineRig(t)
			r.oneRun(1)
			base := r.reply
			r.reply = func(call string) Answer {
				switch {
				case strings.Contains(call, "/environments?"):
					if strings.Contains(call, "page=2") {
						return answerJSON(map[string]any{"environments": []any{}})
					}
					return capturedAnswer(t, "environments-reviewers.json")
				case strings.Contains(call, "/approvals?"):
					if !row.approvals {
						return capturedAnswer(t, "approvals-empty.json")
					}
					return capturedAnswer(t, "approvals.json")
				case strings.Contains(call, "/deployments?"):
					switch row.deployments {
					case "refused":
						return capturedAnswer(t, "deployments-refused.json")
					case "joined":
						return answerJSON([]any{map[string]any{"id": 5, "created_at": r.now.Add(-3 * time.Hour), "environment": "environment-e8b956ba"}})
					}
					return answerJSON([]any{})
				case strings.Contains(call, "/deployments/5/statuses?"):
					return answerJSON([]any{map[string]any{"state": "waiting", "log_url": "https://github.com/owner-a/repo-0001/actions/runs/1/job/11"}})
				case strings.Contains(call, "/runs/1/jobs?"):
					return answerJSON(map[string]any{"total_count": 1, "jobs": []any{map[string]any{"id": 11, "run_attempt": 1, "created_at": r.now.Add(-3 * time.Hour), "started_at": r.now.Add(-2 * time.Hour)}}})
				case strings.Contains(call, "/actions/runs?"):
					run := r.run(1, 1, r.now.Add(-time.Hour))
					run["created_at"] = r.now.AddDate(0, 0, -10)
					run["run_started_at"] = r.now.Add(-2 * time.Hour)
					return answerJSON(map[string]any{"total_count": 1, "workflow_runs": []any{run}})
				}
				return base(call)
			}
			s := r.finish()
			if len(s.Repositories[0].Runs) != 1 && row.approvals || countCalls(r.calls, "/approvals?") != 1 {
				t.Fatalf("approval route lost %+v %v", s.Repositories[0], r.calls)
			}
			if err := r.engine.Upload(t.Context(), UploadOptions{Dir: r.dir, Installation: r.options.Installation, Flush: true}); err != nil {
				t.Fatal(err)
			}
			summary, err := BuildInventory(SummaryOptions{Dir: r.dir, Key: make([]byte, 32), Command: []string{"ci-jobs", "summarize"}})
			if err != nil {
				t.Fatal(err)
			}
			repo := summary.Inventory.Repositories[0]
			waiting := repo.Axes["workflow_job.waiting"].Components
			if waiting[waitingJoined].Total != row.joined || waiting[waitingUnjoined].Total != row.unjoined || waiting[waitingUnjoined].CountMark != Model {
				t.Fatalf("waiting %+v", waiting)
			}
			if row.unjoined == 0 {
				return
			}
			m := repo.WaitingModels[0]
			if len(repo.WaitingModels) != 1 || m.Field != row.field || !m.At.Equal(r.options.WindowEnd.Add(-2*time.Hour)) || !m.InWindow || !strings.Contains(m.Reason, row.reasonIn) || m.CountMark != Model || m.TimingMark != Model || !strings.HasPrefix(m.Run, "run-") {
				t.Fatalf("the fallback time and cause are not recorded: %+v", repo.WaitingModels)
			}
		})
	}
}
