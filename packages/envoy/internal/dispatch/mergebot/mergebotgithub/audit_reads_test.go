package mergebotgithub_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func auditReads(t *testing.T, handle func(http.ResponseWriter, *http.Request) bool) mergebotgithub.Reads {
	t.Helper()
	fallback := &fakeGitHub{t: t}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !handle(w, r) {
			fallback.serve(w, r)
		}
	}})
	_, pem := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.audit", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return mergebotgithub.New(client)
}

func TestMemberFilesAreReadBetweenTwoMatchingHeadReads(t *testing.T) {
	for _, moves := range []bool{false, true} {
		t.Run(map[bool]string{false: "stable control", true: "push during files read"}[moves], func(t *testing.T) {
			t.Parallel()
			headReads := 0
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				switch r.URL.Path {
				case "/repos/" + repo + "/pulls/7":
					headReads++
					h := head
					if moves && headReads > 1 {
						h = other
					}
					_, _ = w.Write([]byte(`{"changed_files":1,"head":{"sha":"` + h + `"}}`))
					return true
				case "/repos/" + repo + "/pulls/7/files":
					_, _ = w.Write([]byte(`[{"filename":"a/a.go","status":"modified"}]`))
					return true
				}
				return false
			})
			change, err := reads.Changes(t.Context(), repo, 7, head)
			if err != nil {
				t.Fatal(err)
			}
			if moves {
				if !change.Truncated {
					t.Fatalf("concurrent push used unpinned files: %+v (head reads=%d)", change, headReads)
				}
			} else if change.Truncated || len(change.Files) != 1 {
				t.Fatalf("stable head unread: %+v", change)
			}
		})
	}
}

func TestOnlyRequiredCIWorkflowRunsDecideTheGroup(t *testing.T) {
	t.Parallel()
	reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/repos/"+repo+"/actions/runs" || r.URL.Path == "/repos/"+repo+"/actions/workflows/ci.yaml/runs" {
			if r.URL.Query().Get("event") != "merge_group" || r.URL.Query().Get("head_sha") != group {
				t.Errorf("wrong run filters: %s", r.URL)
			}
			run := `{"id":21,"run_attempt":1,"head_sha":"` + group + `","status":"completed","conclusion":"success","updated_at":"2026-12-07T09:30:00Z"}`
			if !strings.Contains(r.URL.Path, "/workflows/ci.yaml/") {
				run += `,{"id":22,"run_attempt":1,"head_sha":"` + group + `","status":"completed","conclusion":"failure","updated_at":"2026-12-07T09:31:00Z"}`
			}
			total := 1
			if !strings.Contains(r.URL.Path, "/workflows/") {
				total = 2
			}
			if total == 1 {
				_, _ = w.Write([]byte(`{"total_count":1,"workflow_runs":[` + run + `]}`))
			} else {
				_, _ = w.Write([]byte(`{"total_count":2,"workflow_runs":[` + run + `]}`))
			}
			return true
		}
		return false
	})
	runs, err := reads.MergeGroupRuns(t.Context(), repo, group)
	if err != nil || len(runs) != 1 || runs[0].ID != 21 || runs[0].Conclusion != "success" || !runs[0].CompletedAt.Equal(time.Date(2026, 12, 7, 9, 30, 0, 0, time.UTC)) {
		t.Fatalf("unrelated workflow affected outcome runs: %+v, %v", runs, err)
	}
}
