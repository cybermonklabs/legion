package mergebotgithub_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func landClient(t *testing.T, handle http.HandlerFunc, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	return landClientForApp(t, "merge-bot-tests", handle, options...)
}

// landClientForApp is landClient with the App's slug under test, as /app answers it.
func landClientForApp(t *testing.T, slug string, handle http.HandlerFunc, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = fmt.Fprintf(w, `{"id":42,"slug":%q}`, slug)
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"write","checks":"write","contents":"write","pull_requests":"write","metadata":"read"}}`)
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case "/app/installations/7/access_tokens":
			var body struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			token := "read-token"
			if len(body.RepositoryIDs) > 0 {
				if !reflect.DeepEqual(body.RepositoryIDs, []int64{11}) {
					t.Errorf("repository-scoped grant = %+v", body)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				switch {
				case len(body.Permissions) == 2 && body.Permissions["contents"] == "write" && body.Permissions["pull_requests"] == "write":
					token = "queue-write-token"
				case len(body.Permissions) == 1 && body.Permissions["actions"] == "write":
					token = "actions-write-token"
				case len(body.Permissions) == 1 && body.Permissions["checks"] == "write":
					token = "checks-write-token"
				default:
					t.Errorf("unexpected scoped permission grant: %+v", body.Permissions)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour), "permissions": body.Permissions, "repositories": []map[string]any{{"id": 11, "full_name": "acme/widgets"}}})
		default:
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/") &&
				(strings.HasSuffix(r.URL.Path, "/dispatches") || strings.HasSuffix(r.URL.Path, "/cancel")) &&
				r.Header.Get("Authorization") != "Bearer actions-write-token" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			handle(w, r)
		}
	}})
	_, pem := githubapptest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.land", PEM: pem}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLandWritesDispatchesWithTheScopedTokenAndIntent(t *testing.T) {
	var got map[string]any
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/dispatches" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer actions-write-token" {
			t.Errorf("dispatch %s %s auth=%s", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := mergebotgithub.NewLandWrites(client, nil).StartCI(t.Context(), repo, "refs/heads/gh-readonly-queue/main/pr-7-parent", "base", "intent"); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"ref": "refs/heads/gh-readonly-queue/main/pr-7-parent", "inputs": map[string]any{"migration-base": "base", "merge-bot-intent": "intent"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("body=%v want=%v", got, want)
	}
}
func TestStagingDispatchUsesScopedTokenAndListsExactHead(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			if r.Header.Get("Authorization") != "Bearer actions-write-token" {
				t.Errorf("wrong dispatch authorization")
			}
			_, _ = fmt.Fprint(w, `{"workflow_run_id":701}`)
		case r.URL.Path == "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			if r.URL.Query().Get("event") != "workflow_dispatch" || r.URL.Query().Get("head_sha") != head {
				t.Errorf("unexpected query: %s", r.URL)
			}
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"head_branch":"automation/merge-bot/x/1","event":"workflow_dispatch","status":"completed","conclusion":"success","run_attempt":1}]}`, head)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	var candidate any = mergebotgithub.NewLandWrites(client, nil)
	dispatch, ok := candidate.(interface {
		Start(context.Context, string, string, string, string) (int64, error)
		Runs(context.Context, string, string) ([]mergebot.StagingRun, error)
	})
	if !ok {
		t.Fatal("staging dispatch adapter is missing")
	}
	run, err := dispatch.Start(t.Context(), repo, "automation/merge-bot/x/1", "base", "019404f0-0000-7000-8000-000000000001")
	if err != nil || run != 701 {
		t.Fatalf("dispatch run=%d err=%v", run, err)
	}
	runs, err := dispatch.Runs(t.Context(), repo, head)
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func TestIntentRunsBindsTheRunNameAndExactCommit(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" || r.URL.Query().Get("event") != "workflow_dispatch" || r.URL.Query().Get("head_sha") != head {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":3,"workflow_runs":[{"id":701,"head_sha":%q,"display_title":"merge-bot check intent","event":"workflow_dispatch","status":"completed","run_attempt":1},{"id":702,"head_sha":%q,"display_title":"merge-bot check another","event":"workflow_dispatch","status":"completed","run_attempt":1},{"id":703,"head_sha":%q,"display_title":"merge-bot check intent","event":"workflow_dispatch","status":"completed","run_attempt":1}]}`, head, head, other)
	})
	runs, err := mergebotgithub.New(client).IntentRuns(t.Context(), repo, head, "intent")
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func TestIntentRunsKeepsTheOriginalAttemptAfterARerun(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"display_title":"merge-bot check intent","event":"workflow_dispatch","status":"in_progress","run_attempt":2}]}`, head)
		case "/repos/acme/widgets/actions/runs/701/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":701,"head_sha":%q,"status":"completed","conclusion":"failure","run_attempt":1}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	runs, err := mergebotgithub.New(client).IntentRuns(t.Context(), repo, head, "intent")
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Attempt != 1 || runs[0].Conclusion != "failure" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func TestLandReadsTheTreeAndFiltersTheCheckExternalID(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/git/commits/" + head:
			_, _ = fmt.Fprintf(w, `{"sha":%q,"tree":{"sha":%q}}`, head, other)
		case "/repos/acme/widgets/commits/" + head + "/check-runs":
			_, _ = fmt.Fprintf(w, `{"total_count":2,"check_runs":[{"id":501,"head_sha":%q,"name":"merge-bot","external_id":"intent","status":"in_progress","app":{"id":42}},{"id":502,"head_sha":%q,"name":"merge-bot","external_id":"another","status":"completed","conclusion":"failure","app":{"id":42}}]}`, head, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	reads := mergebotgithub.New(client)
	if tree, err := reads.CommitTree(t.Context(), repo, head); err != nil || tree != other {
		t.Fatalf("tree=%s err=%v", tree, err)
	}
	if ids, err := reads.CheckRunsByExternalID(t.Context(), repo, head, "intent"); err != nil || !reflect.DeepEqual(ids, []int64{501}) {
		t.Fatalf("ids=%v err=%v", ids, err)
	}
	if runs, err := reads.TreeCheckRuns(t.Context(), repo, head, "merge-bot", "intent"); err != nil || len(runs) != 1 || runs[0].Status != "in_progress" {
		t.Fatalf("matching runs=%+v err=%v", runs, err)
	}
}

func TestLandWritesCancelsTheExtraIntentRunWithActionsWrite(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/runs/800/cancel" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer actions-write-token" || r.ContentLength != 0 {
			t.Errorf("cancel %s %s length=%d", r.Method, r.URL, r.ContentLength)
		}
		w.WriteHeader(http.StatusAccepted)
	})
	if err := mergebotgithub.NewLandWrites(client, nil).CancelCI(t.Context(), repo, 800); err != nil {
		t.Fatal(err)
	}
}

func TestTreeCheckReadersOnlyAcceptTheirOwnGitHubApp(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprintf("foreign_same_name_and_external_id_%t", foreign), func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets/commits/"+head+"/check-runs" {
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(404)
					return
				}
				runs := []map[string]any{{"id": 501, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": 42}}}
				if foreign {
					runs = append(runs, map[string]any{"id": 502, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": 99}},
						map[string]any{"id": 503, "name": "merge-bot", "head_sha": head, "external_id": "another", "app": map[string]any{"id": 42}},
						map[string]any{"id": 504, "name": "merge-bot", "head_sha": head, "external_id": "intent"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
			})
			reads := mergebotgithub.New(client)
			runs, err := reads.TreeCheckRuns(t.Context(), repo, head, "merge-bot", "intent")
			if err != nil || len(runs) != 1 || runs[0].ID != 501 {
				t.Fatalf("owned check runs=%+v error=%v; want only 501", runs, err)
			}
			ids, err := reads.CheckRunsByExternalID(t.Context(), repo, head, "intent")
			if err != nil || !reflect.DeepEqual(ids, []int64{501}) {
				t.Fatalf("owned check ids=%v error=%v; want [501]", ids, err)
			}
		})
	}
}

func TestActionsWriteFixtureRefusesChecksOnlyTokens(t *testing.T) {
	for _, action := range []string{"dispatch", "cancel"} {
		t.Run(action, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("a Checks-only token reached the Actions handler: %s", r.URL.Path)
				w.WriteHeader(http.StatusNoContent)
			})
			token, _, err := client.RepositoryChecksToken(t.Context(), "acme", "widgets")
			if err != nil {
				t.Fatal(err)
			}
			if action == "dispatch" {
				err = client.DispatchWorkflow(t.Context(), token, "acme", "widgets", "main", "base", "intent")
			} else {
				err = client.CancelWorkflowRun(t.Context(), token, "acme", "widgets", 800)
			}
			if err == nil || !strings.Contains(err.Error(), "403") {
				t.Fatalf("Checks-only %s answered %v, want HTTP 403", action, err)
			}
		})
	}
}
