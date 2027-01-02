//go:build twobuild

package main

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestZTRunningProcessesAndWindowStates(t *testing.T) {
	builds := zzOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 4)
	ctx := context.Background()
	db := builds.database.Pool
	gitHub := githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"zt-installation","expires_at":"2099-01-01T00:00:00Z"}`))
		case strings.HasSuffix(r.URL.Path, "/installation"):
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/graphql"):
			_, _ = w.Write([]byte(`{"data":{"repository":null}}`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})})
	env := map[string]string{
		"DISPATCH_MERGE_WINDOW_REPOS":      "acme/widgets",
		"DISPATCH_MERGE_WINDOW_WORKER_URL": githubtest.Server(t, githubtest.Spec{Handle: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })}),
		"DISPATCH_MERGE_BOT_MODES":         "acme/widgets=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES":   "acme/widgets=4",
	}
	maps.Copy(env, githubAppEnv(t, gitHub))
	with := builds.startPrevious(t, env)
	without := builds.startPrevious(t, nil)
	t.Logf("the older build is %s", builds.build.commit)
	cutoffs := ztCount(t, db, `select count(*) from server_process_mergeable_barriers where read_since is not null`)
	t.Logf("before the migration %d of the 2 older processes hold a cutoff", cutoffs)
	hasCutoff := strings.HasPrefix(builds.build.commit, "14607803") || strings.HasPrefix(builds.build.commit, "175e90fb") || strings.HasPrefix(builds.build.commit, "9e081569")
	if hasCutoff != (cutoffs == 1) {
		t.Fatalf("want 1 cutoff of v65.6.0, v90.0.0 or v91.0.0 and none of a build since v92.0.0, have %d", cutoffs)
	}

	page := lanePage(t)
	step := startLaneMigrate(t, builds.executable, builds.databaseURL(t), page, nil)
	requireLaneMigrate(t, builds.database, page, step)
	same := func(when string, processes, cutoffs int) {
		t.Helper()
		for _, table := range append([]string{"server_processes"}, ztTables...) {
			if n := ztCount(t, db, `select count(*) from `+table); n != processes {
				t.Errorf("%s %s holds %d rows, want %d", when, table, n, processes)
			}
		}
		if n := ztCount(t, db, `select count(*) from server_process_mergeable_barriers`); n != cutoffs {
			t.Errorf("%s server_process_mergeable_barriers holds %d rows, want %d", when, n, cutoffs)
		}
		t.Logf("%s: checked %d processes and %d cutoffs", when, processes, cutoffs)
	}
	same("right after the migration", 2, cutoffs)
	time.Sleep(12 * time.Second)
	same("after two heartbeats of the older processes", 2, cutoffs)

	project := uniqueProjectKey(t, "ZTWS")
	with.createProject(t, project, "Window states")
	states := func() int { return ztCount(t, db, `select count(*) from embedding_window_states`) }
	writes := func(p *dispatchProcess, name, word string) int {
		t.Helper()
		began := states()
		issue, document := p.createIssueIn(t, project, "An issue of "+word, "A first text of "+word+".")
		comment := zzID(t, p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]string{"body": "First paragraph " + word + ".\n\nSecond paragraph, with more words in it."}), http.StatusCreated))
		p.call(t, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", paragraphEdit(t, "A paragraph "+word), http.StatusOK)
		zzWindows(t, ctx, db, comment, name)
		time.Sleep(8 * time.Second)
		t.Logf("the writes of %s alone took embedding_window_states from %d to %d rows", name, began, states())
		return states() - began
	}
	if writes(with, "the older build", "walrusolder") == 0 {
		t.Log("the older build wrote no window state, so no row of the new build proves nothing")
	}
	stop(t, with, without)
	same("once both older processes stopped", 0, 0)
	current := builds.startCurrent(t, env)
	newest := func() string {
		var at string
		if err := db.QueryRow(ctx, `select coalesce(max(written_at)::text, 'none') from embedding_window_states`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	last := newest()
	if n := writes(current, "the new build", "walrusnewer"); n != 0 || newest() != last {
		t.Errorf("the new build changed embedding_window_states: %d rows more, newest %s where it was %s", n, newest(), last)
	}
	stop(t, current)
	zzMissing(t, map[string]*dispatchProcess{"the older build": with, "the older build with no bot": without, "the new build": current})
}
