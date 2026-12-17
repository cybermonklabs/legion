package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func landClient(t *testing.T, handle http.HandlerFunc, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	return landClientForApp(t, "merge-bot-tests", handle, options...)
}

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
			handle(w, r)
		}
	}})
	_, pem := githubtest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.land", PEM: pem}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// EventRuns lists ci.yaml's runs of one event at the exact commit that the bot's App started: a
// staging's push runs, with the branch each ran on, and never a run of another event, another
// commit or another actor, such as a person's push of the same commit to the same branch.
func TestEventRunsListsTheEventsRunsAtTheExactCommit(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" || r.URL.Query().Get("event") != mergebot.StagingRunEvent || r.URL.Query().Get("head_sha") != head {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":4,"workflow_runs":[`+
			`{"id":701,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":702,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"workflow_dispatch","status":"completed","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":703,"head_sha":%[2]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","run_attempt":1,"actor":{"login":"merge-bot-tests[bot]"}},`+
			`{"id":704,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"octocat"}}]}`, head, other)
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Branch != "automation/merge-bot/x/1" || runs[0].Conclusion != "success" {
		t.Fatalf("runs=%+v err=%v; want run 701 alone, the App's push run", runs, err)
	}
}

// The bot's commits are pushed with a token of the App WithWriterApp names, so the push runs are
// that App's: where it is not the reads' own App, a run of the writer App is kept, and a run of
// the reads' own App or of any other account is not.
func TestEventRunsKeepsTheWriterAppsRunsWhereItIsNotTheReadsApp(t *testing.T) {
	main := landClientForApp(t, "legion-envoy", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":3,"workflow_runs":[`+
			`{"id":701,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"legion-envoy[bot]"}},`+
			`{"id":702,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"legion-implementer[bot]"}},`+
			`{"id":703,"head_sha":%[1]q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1,"actor":{"login":"octocat"}}]}`, head)
	})
	runs, err := mergebotgithub.New(main).WithWriterApp(5341240, "legion-implementer").EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
	if err != nil || len(runs) != 1 || runs[0].ID != 702 {
		t.Fatalf("runs=%+v err=%v; want run 702 alone, the writer App's", runs, err)
	}
}

func TestEventRunsKeepsTheOriginalAttemptAfterARerun(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"event":"push","status":"in_progress","run_attempt":2,"actor":{"login":"merge-bot-tests[bot]"}}]}`, head)
		case "/repos/acme/widgets/actions/runs/701/attempts/1":
			_, _ = fmt.Fprintf(w, `{"id":701,"head_sha":%q,"status":"completed","conclusion":"failure","run_attempt":1}`, head)
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(404)
		}
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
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

// The merge-bot check runs are posted by the App WithWriterApp names, else by the reads' own App:
// only that App's runs of the name and external id are the bot's, and a run of the same name and
// external id by any other App, the reads' own included, is not.
func TestTreeCheckReadersOnlyAcceptTheirOwnGitHubApp(t *testing.T) {
	for _, writer := range []bool{false, true} {
		for _, foreign := range []bool{false, true} {
			t.Run(fmt.Sprintf("writer_app_%t/foreign_same_name_and_external_id_%t", writer, foreign), func(t *testing.T) {
				owner, other := int64(42), int64(99)
				if writer {
					owner, other = 5341240, 42
				}
				client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/repos/acme/widgets/commits/"+head+"/check-runs" {
						t.Errorf("unexpected %s", r.URL)
						w.WriteHeader(404)
						return
					}
					runs := []map[string]any{{"id": 501, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": owner}}}
					if foreign {
						runs = append(runs, map[string]any{"id": 502, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": other}},
							map[string]any{"id": 503, "name": "merge-bot", "head_sha": head, "external_id": "another", "app": map[string]any{"id": owner}},
							map[string]any{"id": 504, "name": "merge-bot", "head_sha": head, "external_id": "intent"})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
				})
				reads := mergebotgithub.New(client)
				if writer {
					reads = reads.WithWriterApp(5341240, "legion-implementer")
				}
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
}
