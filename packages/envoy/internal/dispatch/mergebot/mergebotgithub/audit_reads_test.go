package mergebotgithub_test

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

func auditReads(t *testing.T, handle func(http.ResponseWriter, *http.Request) bool) mergebotgithub.Reads {
	t.Helper()
	fallback := &fakeGitHub{t: t}
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !handle(w, r) {
			fallback.serve(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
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
			var mu sync.Mutex
			var requests []string
			currentHead := head
			reads := auditReads(t, func(w http.ResponseWriter, r *http.Request) bool {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/repos/" + repo + "/pulls/7":
					requests = append(requests, "head")
					_, _ = w.Write([]byte(`{"changed_files":1,"head":{"sha":"` + currentHead + `"}}`))
					return true
				case "/repos/" + repo + "/pulls/7/files":
					requests = append(requests, "files")
					if moves {
						currentHead = other
					}
					_, _ = w.Write([]byte(`[{"filename":"a/a.go","status":"modified"}]`))
					return true
				}
				return false
			})
			change, err := reads.Changes(t.Context(), repo, 7, head)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			gotRequests := slices.Clone(requests)
			mu.Unlock()
			if !slices.Equal(gotRequests, []string{"head", "files", "head"}) {
				t.Errorf("member read order = %v, want [head files head]", gotRequests)
			}
			if moves {
				if !change.Truncated {
					t.Fatalf("concurrent push used unpinned files: %+v (requests=%v)", change, gotRequests)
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
