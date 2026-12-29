package mergebotgithub_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

const mergeBotCheckRuns = `{"total_count":4,"check_runs":[` +
	`{"id":7,"name":"merge-bot","head_sha":%[1]q,"external_id":"merge-bot-merge-3","status":"completed","conclusion":"failure","app":{"id":42}},` +
	`{"id":8,"name":"merge-bot","head_sha":%[1]q,"external_id":"merge-bot-merge-2","status":"completed","conclusion":"failure","app":{"id":42}},` +
	`{"id":9,"name":"merge-bot","head_sha":%[1]q,"external_id":"merge-bot-merge-3","status":"completed","conclusion":"success","app":{"id":42}},` +
	`{"id":11,"name":"merge-bot","head_sha":%[1]q,"external_id":"merge-bot-merge-3","status":"completed","conclusion":"failure","app":{"id":99}}]}`

func mergeBotCheckClient(t *testing.T, app int64) *githubapp.Client {
	t.Helper()
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/installation":
			_, _ = fmt.Fprint(w, `{"id":7,"permissions":{"checks":"write","contents":"write","pull_requests":"write","metadata":"read"}}`)
		case "/repos/acme/widgets":
			_, _ = fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case "/app/installations/7/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "read-token", "expires_at": time.Now().Add(time.Hour),
				"repositories": []map[string]any{{"id": 11, "full_name": "acme/widgets"}}})
		case "/repos/acme/widgets/commits/" + head + "/check-runs":
			if r.URL.Query().Get("check_name") != "merge-bot" {
				t.Errorf("read %s", r.URL)
			}
			_, _ = fmt.Fprintf(w, mergeBotCheckRuns, head)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	_, pem := githubtest.Key(t)
	c, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.merge-bot-check", ID: app, PEM: pem}, base)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMergeBotCheckReadsTheLatestRunOfTheBotsApp(t *testing.T) {
	if got, err := mergebotgithub.New(mergeBotCheckClient(t, 42)).MergeBotCheck(t.Context(), repo, head); err != nil || got != "success" {
		t.Fatalf("App 42's merge-bot = %q, %v; want its latest run, success", got, err)
	}
	if got, err := mergebotgithub.New(mergeBotCheckClient(t, 5)).MergeBotCheck(t.Context(), repo, head); err != nil || got != "" {
		t.Fatalf("App 5's merge-bot = %q, %v; want none", got, err)
	}
	if got, err := mergebotgithub.New(mergeBotCheckClient(t, 0)).MergeBotCheck(t.Context(), repo, head); err == nil {
		t.Fatalf("a client with no App id read %q", got)
	}
}

func TestMergeBotCheckReadsTheWriterAppsRuns(t *testing.T) {
	for _, row := range []struct {
		name          string
		reads, poster int64
		want          string
	}{
		{"the writer App's success beside the reads' own App", 5, 42, "success"},
		{"the writer App's success beside a client with no App id", 0, 42, "success"},
		{"another App's success, the reads' own", 42, 99, "failure"},
		{"a writer App that posted nothing", 42, 5341240, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads := mergebotgithub.New(mergeBotCheckClient(t, row.reads)).WithWriterApp(row.poster, "legion-implementer")
			if got, err := reads.MergeBotCheck(t.Context(), repo, head); err != nil || got != row.want {
				t.Fatalf("merge-bot read by App %d with writer App %d = %q, %v; want %q", row.reads, row.poster, got, err, row.want)
			}
		})
	}
	t.Run("recovers_only_a_matching_failure", func(t *testing.T) {
		reads := mergebotgithub.New(mergeBotCheckClient(t, 99)).WithWriterApp(42, "legion-implementer")
		post := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, ExternalID: "merge-bot-merge-3", Conclusion: "failure"}
		if got, err := reads.CheckRunForPost(t.Context(), repo, post); err != nil || got != 7 {
			t.Fatalf("the writer's failure run = %d, %v; want run 7", got, err)
		}
		post.ExternalID = "merge-bot-merge-4"
		if got, err := reads.CheckRunForPost(t.Context(), repo, post); err != nil || got != 0 {
			t.Fatalf("run for an unseen attempt = %d, %v; want none", got, err)
		}
	})
}
