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
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"actions":"write","checks":"write","contents":"write","pull_requests":"write","workflows":"write","metadata":"read"}}`)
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
				case len(body.Permissions) == 3 && body.Permissions["contents"] == "write" && body.Permissions["pull_requests"] == "write" && body.Permissions["workflows"] == "write":
					token = "queue-workflows-token"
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
	_, pem := githubapptest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.land", PEM: pem}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// writerClient is the client of another App, id and slug, that the bot writes through; the reads
// ask it only who it is.
func writerClient(t *testing.T, id int64, slug string) *githubapp.Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app" {
			githubtest.Unexpected(t, w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "slug": slug})
	}})
	_, pem := githubapptest.Key(t)
	c, err := githubapp.NewRepositoryWriter(&auth.AppConfig{ID: id, ClientID: "Iv1.writer", PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// EventRuns lists ci.yaml's runs of one event at the exact commit: a staging's push runs, with the
// branch each ran on, and never a run of another event or another commit.
func TestEventRunsListsTheEventsRunsAtTheExactCommit(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/actions/workflows/ci.yaml/runs" || r.URL.Query().Get("event") != mergebot.StagingRunEvent || r.URL.Query().Get("head_sha") != head {
			t.Errorf("read %s", r.URL)
		}
		_, _ = fmt.Fprintf(w, `{"total_count":3,"workflow_runs":[{"id":701,"head_sha":%q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","conclusion":"success","run_attempt":1},{"id":702,"head_sha":%q,"head_branch":"automation/merge-bot/x/1","event":"workflow_dispatch","status":"completed","run_attempt":1},{"id":703,"head_sha":%q,"head_branch":"automation/merge-bot/x/1","event":"push","status":"completed","run_attempt":1}]}`, head, head, other)
	})
	runs, err := mergebotgithub.New(client).EventRuns(t.Context(), repo, head, mergebot.StagingRunEvent)
	if err != nil || len(runs) != 1 || runs[0].ID != 701 || !runs[0].Completed || runs[0].Branch != "automation/merge-bot/x/1" || runs[0].Conclusion != "success" {
		t.Fatalf("runs=%+v err=%v", runs, err)
	}
}

func TestEventRunsKeepsTheOriginalAttemptAfterARerun(t *testing.T) {
	client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/actions/workflows/ci.yaml/runs":
			_, _ = fmt.Fprintf(w, `{"total_count":1,"workflow_runs":[{"id":701,"head_sha":%q,"event":"push","status":"in_progress","run_attempt":2}]}`, head)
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

// The tree-check reads keep only the check runs of the App the bot writes through: Dispatch's own
// App where it writes through that, and the App WrittenBy names otherwise, whose runs the reads
// still list through Dispatch's App.
func TestTreeCheckReadersOnlyAcceptTheirOwnGitHubApp(t *testing.T) {
	for _, tc := range []struct {
		name    string
		foreign bool
		writer  int64
		want    int64
	}{
		{name: "foreign_same_name_and_external_id_false", want: 501},
		{name: "foreign_same_name_and_external_id_true", foreign: true, want: 501},
		{name: "written_by_another_app", foreign: true, writer: 99, want: 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := landClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/acme/widgets/commits/"+head+"/check-runs" {
					t.Errorf("unexpected %s", r.URL)
					w.WriteHeader(404)
					return
				}
				runs := []map[string]any{{"id": 501, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": 42}}}
				if tc.foreign {
					runs = append(runs, map[string]any{"id": 502, "name": "merge-bot", "head_sha": head, "external_id": "intent", "app": map[string]any{"id": 99}},
						map[string]any{"id": 503, "name": "merge-bot", "head_sha": head, "external_id": "another", "app": map[string]any{"id": 42}},
						map[string]any{"id": 504, "name": "merge-bot", "head_sha": head, "external_id": "intent"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
			})
			reads := mergebotgithub.New(client)
			if tc.writer != 0 {
				reads = reads.WrittenBy(writerClient(t, tc.writer, "merge-bot-writer"))
			}
			runs, err := reads.TreeCheckRuns(t.Context(), repo, head, "merge-bot", "intent")
			if err != nil || len(runs) != 1 || runs[0].ID != tc.want {
				t.Fatalf("owned check runs=%+v error=%v; want only %d", runs, err, tc.want)
			}
			ids, err := reads.CheckRunsByExternalID(t.Context(), repo, head, "intent")
			if err != nil || !reflect.DeepEqual(ids, []int64{tc.want}) {
				t.Fatalf("owned check ids=%v error=%v; want [%d]", ids, err, tc.want)
			}
		})
	}
}
