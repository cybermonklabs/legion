package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestTaskCutoverResultPullRequestIsIndependentOfLaunchPlacement(t *testing.T) {
	const (
		repo = "acme/widgets"
		pull = 70
	)
	for _, tc := range []struct {
		name       string
		pullHead   string
		attributed bool
		named      bool
		delivered  bool
	}{
		{name: "exact attributed output", pullHead: taskWorkflowHead, attributed: true, named: true, delivered: true},
		{name: "different head", pullHead: strings.Repeat("e", 40), attributed: true, named: true},
		{name: "linked pull request without attribution", pullHead: taskWorkflowHead, named: true},
		{name: "report without a pull request", pullHead: taskWorkflowHead, attributed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			if _, err := rig.database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())
				on conflict (repo) do update set default_branch = excluded.default_branch
			`, repo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			rig.setPlan(t, map[string]any{"id": "source", "role": "implementer"},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			team := uuid.NewString()
			attempt := rig.take(t, "source", team)
			worker := rig.worker(t, "session-0123456789abcdef")
			binding := rig.confirm(t, attempt, team, worker)
			url := "https://github.com/acme/widgets/pull/70"
			if !tc.attributed {
				wantStatus(t, "link a pull request without claiming its work", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
					map[string]any{"external_links": []map[string]string{{"url": url}}}), http.StatusOK)
			}
			read := func(state string) {
				t.Helper()
				now := time.Now().UTC()
				head := delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: tc.pullHead, HeadRef: "legion/work", BaseRef: "main",
					PullRepositoryID: 31, PullRequestID: pull,
					State: state, AttributionComplete: true, AttributionSource: "none", URL: url,
					EventAt: &now, CheckedAt: &now,
				}
				if tc.attributed {
					head.IssueKey, head.AttributionSource = &rig.issue.Key, "title"
				}
				if state == "merged" {
					head.MergeCommitSHA, head.MergedAt = strings.Repeat("c", 40), &now
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
					t.Fatalf("record the stored pull request in state %s: %v", state, err)
				}
			}
			read("open")
			body := map[string]any{
				"launch": 1, "binding_id": binding, "summary": "Finished the source task",
				"commit": taskWorkflowHead, "body": "{}",
			}
			if tc.named {
				body["pull_request"] = map[string]any{"repository": repo, "number": pull}
			}
			response := rig.call(t, http.MethodPut, "/runs/"+attempt+"/report", worker, body)
			if tc.delivered || !tc.named {
				wantStatus(t, "record an exact authored result", response, http.StatusOK)
			} else if response.Code != http.StatusOK && response.Code != http.StatusConflict {
				t.Fatalf("report with unusable pull request evidence = %d %s", response.Code, response.Body.String())
			}
			assertDelivery := func(want bool) {
				t.Helper()
				type attemptEvidence struct {
					ID        string `json:"id"`
					Delivered bool   `json:"delivered"`
					Launches  []struct {
						Placement struct {
							Pull int `json:"pull_request"`
						} `json:"placement"`
					} `json:"launches"`
				}
				read := decodeBody[struct {
					Attempts []attemptEvidence `json:"attempts"`
				}](t, wantStatus(t, "read task delivery evidence", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
				for _, got := range read.Attempts {
					if got.ID != attempt {
						continue
					}
					if got.Delivered != want || len(got.Launches) != 1 || got.Launches[0].Placement.Pull != 0 {
						t.Fatalf("attempt %s has %+v, want delivered=%t and the original launch still unbound to a pull request", attempt, got, want)
					}
					return
				}
				t.Fatalf("attempt %s absent from its issue workflow", attempt)
			}
			assertDelivery(false)
			read("merged")
			assertDelivery(tc.delivered)
		})
	}
}
