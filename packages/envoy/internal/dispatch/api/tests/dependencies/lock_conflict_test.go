//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// missesRounds makes the write learn a graph that is out of date in each of its three rounds.
// It holds the tree that the write waits for, commits a change that leads into the next tree, and
// lets go.
func missesRounds(t *testing.T, database *store.Store, trees []string, begin func() *writing, change func(from, to string)) *httptest.ResponseRecorder {
	t.Helper()
	holder := holdTree(t, database, trees[0])
	write := begin()
	for i, tree := range trees[1:] {
		write.waitsBehind(t, database, holder)
		change(trees[i], tree)
		released := holder
		if i < len(trees)-2 {
			holder = holdTree(t, database, tree)
		}
		released.release(t)
	}
	return write.answers(t)
}

func linking(t *testing.T, database *store.Store) func(from, to string) {
	return func(from, to string) {
		apitest.SeedExec(t, database, from+" waits on "+to, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, from, to)
	}
}

func moving(t *testing.T, database *store.Store) func(from, to string) {
	return func(from, to string) {
		apitest.SeedExec(t, database, from+" moves under "+to, `update issues set parent_key = $2 where key = $1`, from, to)
	}
}

func (roles dependencyRoles) rootsOf(trees ...string) []string {
	roles.t.Helper()
	roots := make([]string, len(trees))
	for i, tree := range trees {
		roots[i] = roles.key(tree + " root")
	}
	return roots
}

func wantConflict(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	apitest.WantStatus(t, "the write that missed each round", answer, http.StatusServiceUnavailable)
	apitest.WantCode(t, answer, "WRITE_CONFLICT")
	if after := answer.Header().Get("Retry-After"); after != "1" {
		t.Errorf("Retry-After is %q, want 1", after)
	}
}

func requireBlockers(t *testing.T, database *store.Store, issue string, want ...string) {
	t.Helper()
	var blockers []string
	if err := database.Pool.QueryRow(t.Context(), `select array(select target_key from issue_links where issue_key = $1 and kind = 'blocked_by' order by target_key)`,
		issue).Scan(&blockers); err != nil || !slices.Equal(blockers, want) {
		t.Errorf("%s waits on %v (%v), want %v", issue, blockers, err, want)
	}
}

func eventsOf(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireStatusOf(t *testing.T, roles dependencyRoles, role, want string) {
	t.Helper()
	var status string
	if err := roles.rig.Database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, roles.key(role)).Scan(&status); err != nil || status != want {
		t.Errorf("the %s is %s (%v), want %s", role, status, err, want)
	}
}

func keyed(request *http.Request, key string) *http.Request {
	request.Header.Set("Idempotency-Key", key)
	return request
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAWriteThatMissesEachRoundRunsWhenSentAgain(t *testing.T) {
	rig := newDependencyRig(t)

	t.Run("a link", func(t *testing.T) {
		roles := planting("issue", "first", "second", "third", "fourth")(t, rig, "MISSES")
		roots := roles.rootsOf("first", "second", "third", "fourth")
		key := uuid.NewString()
		link := func() *http.Request {
			return keyed(patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("first")}})(roles), key)
		}
		before := eventsOf(t, rig.Database, roles.key("issue"))
		wantConflict(t, missesRounds(t, rig.Database, roots,
			func() *writing { return start(t, rig.Handler, link(), nil) },
			linking(t, rig.Database)))
		if now := eventsOf(t, rig.Database, roles.key("issue")); now != before {
			t.Errorf("the refused write left %d events, want %d", now, before)
		}
		for range 2 {
			apitest.WantStatus(t, "the same request again", rig.Serve(link()), http.StatusOK)
			if now := eventsOf(t, rig.Database, roles.key("issue")); now != before+1 {
				t.Errorf("the issue has %d events after the same request, want %d", now, before+1)
			}
		}
	})

	t.Run("the parent of a close that closed a child", func(t *testing.T) {
		roles := planting("issue", "second", "third", "fourth").then(func(roles dependencyRoles) { roles.plant("child", "issue") })(t, rig, "STEPS")
		roots := roles.rootsOf("issue", "second", "third", "fourth")
		stepped, resume := make(chan struct{}), make(chan struct{})
		(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = func(_ context.Context, step int) {
			if step == 0 {
				close(stepped)
				<-resume
			}
		}
		key := uuid.NewString()
		request := func() *http.Request {
			return keyed(requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "include_children": true}
			})(roles), key)
		}
		write := start(t, rig.Handler, request(), nil)
		<-stepped
		(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil
		answer := missesRounds(t, rig.Database, roots,
			func() *writing { close(resume); return write },
			moving(t, rig.Database))
		wantConflict(t, answer)
		if !strings.Contains(answer.Body.String(), roles.key("child")) {
			t.Errorf("the answer does not name %s, which the change closed: %s", roles.key("child"), answer.Body)
		}
		requireStatusOf(t, roles, "child", "done")
		requireStatusOf(t, roles, "issue", "todo")
		closed := eventsOf(t, rig.Database, roles.key("child"))
		apitest.WantStatus(t, "the same request again", rig.Serve(request()), http.StatusOK)
		requireStatusOf(t, roles, "issue", "done")
		if now := eventsOf(t, rig.Database, roles.key("child")); now != closed {
			t.Errorf("the repeat wrote %d events on the child, want none", now-closed)
		}
	})
}

//nolint:paralleltest // it installs the process's default log.
func TestANeedForAnIssueCreatedAfterTheRoundsIsAConflict(t *testing.T) {
	logged := apitest.CaptureLog(t)
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: parkingTracer{}})
	issue, later := testserver.CreateTestIssue(t, handler, "LATER", "An issue"), "LATER-90"
	request := repeated(t, apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_add": []string{later}}, "alice"))
	write := start(t, handler, request(), holdsItsTrees())
	write.arrives(t)
	apitest.SeedExec(t, database, "the issue that the write needs", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ($1, 'LATER', 90, 'Later', 'todo', '{"kind":"user","id":"alice"}', 'Y90')`, later)
	wantConflict(t, write.answers(t))
	requireBlockers(t, database, issue)
	wantConflictLogged(t, logged, "PATCH /api/v2/issues/{key}", "it reads an issue created after it took its locks", "rounds=1", "trees=["+later+"]")
	again := httptest.NewRecorder()
	handler.ServeHTTP(again, request())
	apitest.WantStatus(t, "the same request again", again, http.StatusOK)
	requireBlockers(t, database, issue, later)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestTheBootRepairReopensOnceTheTreeIsFree(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "second", "third", "fourth").then(func(roles dependencyRoles) {
		roles.set("issue root", `status = 'done', closed_at = now()`)
	})(t, rig, "REPAIRS")
	answer := missesRounds(t, rig.Database, roles.rootsOf("issue", "second", "third", "fourth"),
		func() *writing {
			return start(t, rig.Handler, roles.asPerson(http.MethodPost, bootRepairPath+roles.project, nil), nil)
		},
		moving(t, rig.Database))
	apitest.WantStatus(t, "the repair", answer, http.StatusNoContent)
	requireStatusOf(t, roles, "issue root", "in_progress")
}

func (roles dependencyRoles) waitsOnTooManyTrees(role string) {
	roles.t.Helper()
	roles.plantMany(101, "")
	apitest.SeedExec(roles.t, roles.rig.Database, "the "+role+" waits on 1,024 trees", `
		insert into issue_links (issue_key, kind, target_key)
		select $2, 'blocked_by', key from issues where project_key = $1 and number between 101 and 1124`, roles.project, roles.key(role))
}

// plantMany plants 1,024 issues under parent, or with none, numbered from first.
func (roles dependencyRoles) plantMany(first int, parent string) {
	roles.t.Helper()
	apitest.SeedExec(roles.t, roles.rig.Database, "1,024 issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank, parent_key)
		select $1 || '-' || n, $1, n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', 'Y' || n, nullif($3, '')
		from generate_series($2::int, $2::int + 1023) n`, roles.project, first, parent)
}

var issueKeyInText = regexp.MustCompile(`[A-Z][A-Z0-9]+-\d+`)

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAWriteOverTheTreeLimitIsRefused(t *testing.T) {
	rig := newDependencyRig(t)
	roles := planting("issue", "blocker", "parent").then(func(roles dependencyRoles) {
		roles.waitsOnTooManyTrees("blocker")
		roles.plantMany(2101, roles.key("parent"))
	})(t, rig, "LIMIT")
	const refusal = "the dependency graph reads more than 1,024 issue trees"
	for _, over := range []struct {
		name, code string
		request    *http.Request
	}{
		{"a link", "DEPENDENCY_CYCLE", patching("v1", "issue", map[string]any{"blocked_by": []string{roles.key("blocker")}})(roles)},
		{"a plan", "PLAN_INPUT", roles.planRequest("issue", 1, apitest.GraphTask("work", issueNeed(roles, "blocker")))},
		{"a state write", "CAP_EXCEEDED", putting("parent", map[string]any{"state": "done", "unlink_children": true})(roles)},
	} {
		t.Run(over.name, func(t *testing.T) {
			events := projectEvents(t, roles)
			answer := rig.Serve(over.request)
			apitest.WantCode(t, answer, over.code)
			if issueKeyInText.MatchString(answer.Body.String()) {
				t.Errorf("the refusal names an issue, which the page would call the one that waits on itself: %s", answer.Body)
			}
			if now := projectEvents(t, roles); now != events {
				t.Errorf("the refused write left %d events, want %d", now, events)
			}
			if !strings.Contains(answer.Body.String(), refusal) {
				t.Errorf("the refusal says %s, want %q", answer.Body, refusal)
			}
		})
	}
	requireSeries(t, rig, `envoy_dispatch_tree_lock_trees_bucket{le="1024"} 0`, `envoy_dispatch_tree_lock_trees_count 3`)
}

func requireSeries(t *testing.T, rig *dependencyRig, want ...string) {
	t.Helper()
	text := apitest.Scrape(t, api.ServerDepsForTest(rig.Served).Metrics)
	for _, line := range want {
		if !strings.Contains(text, "\n"+line+"\n") {
			name, _, _ := strings.Cut(line, "{")
			name, _, _ = strings.Cut(name, " ")
			t.Errorf("/metrics has no line %q; it has:", line)
			for has := range strings.Lines(text) {
				if strings.HasPrefix(has, name) {
					t.Log(strings.TrimSpace(has))
				}
			}
		}
	}
}

//nolint:paralleltest // it installs the process's lock timers and its default log.
func TestMetricsNameTheTreeLocksAndTheRepeatedRounds(t *testing.T) {
	logged := apitest.CaptureLog(t)
	rig := newDependencyRig(t)
	roles := planting("issue", "first", "second", "third", "fourth", "blocker", "once", "twice", "far").then(func(roles dependencyRoles) {
		roles.waits("issue", "blocker")
		roles.waitsOnTooManyTrees("far")
	})(t, rig, "SERIES")
	needs := func(role string) func() *writing {
		return func() *writing {
			return start(t, rig.Handler, patching("v2", "issue", map[string]any{"needs_add": []string{roles.key(role)}})(roles), nil)
		}
	}
	advisorystore.Instrument(api.ServerDepsForTest(rig.Served).Metrics)

	const held = 300 * time.Millisecond
	holder := holdTree(t, rig.Database, roles.key("issue root"))
	since := time.Now()
	lasts := func(what string) {
		testwait.Eventually(t, what+" to last as long as the series must show", func() bool { return time.Since(since) >= 2*held })
	}
	waiting := start(t, rig.Handler, patching("v2", "issue", map[string]any{"repo": "acme/widgets"})(roles), holdsItsTrees())
	waiting.waitsBehind(t, rig.Database, holder)
	lasts("the wait")
	holder.release(t)
	waiting.arrives(t)
	since = time.Now()
	lasts("the hold")
	apitest.WantStatus(t, "the write that waited", waiting.answers(t), http.StatusOK)
	roles.selects("issue", apitest.GraphTask("work"))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 0`, `envoy_dispatch_tree_lock_conflicts_total 0`,
		`envoy_dispatch_advisory_lock_wait_seconds_count{lock="dependency-tree"} 3`, `envoy_dispatch_advisory_lock_hold_seconds_count{lock="dependency-tree"} 3`,
		`envoy_dispatch_advisory_lock_wait_seconds_count{lock="deployment-issue-dependencies"} 1`, `envoy_dispatch_advisory_lock_hold_seconds_count{lock="deployment-issue-dependencies"} 1`,
		`envoy_dispatch_tree_lock_trees_count 2`)
	for _, name := range []string{"wait", "hold"} {
		series := "envoy_dispatch_advisory_lock_" + name + "_seconds"
		var took float64
		for line := range strings.Lines(string(api.ServerDepsForTest(rig.Served).Metrics.Text(series))) {
			_, _ = fmt.Sscanf(line, series+`_sum{lock="dependency-tree"} %g`, &took)
		}
		if took < held.Seconds() {
			t.Errorf("%s sums to %g s for the trees, want at least the %v that one write waited for a tree and then held it", series, took, held)
		}
	}

	apitest.WantStatus(t, "the write that missed one round",
		missesRounds(t, rig.Database, roles.rootsOf("once", "twice"), needs("once"), linking(t, rig.Database)), http.StatusOK)
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 1`, `envoy_dispatch_tree_lock_conflicts_total 0`, `envoy_dispatch_tree_lock_trees_count 3`)

	wantConflict(t, missesRounds(t, rig.Database, roles.rootsOf("first", "second", "third", "fourth"), needs("first"), linking(t, rig.Database)))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 3`, `envoy_dispatch_tree_lock_conflicts_total 1`, `envoy_dispatch_tree_lock_trees_count 4`)
	wantConflictLogged(t, logged, "PATCH /api/v2/issues/{key}", "its issue trees changed in each round", "rounds=3", "trees=["+roles.key("fourth root")+"]")

	wantConflict(t, movesEachProjectSet(t, rig, roles.project, roles.makesWait("blocker"),
		func() *writing {
			return start(t, rig.Handler, patching("v2", "issue", map[string]any{"priority": 1})(roles), nil)
		}))
	requireSeries(t, rig, `envoy_dispatch_tree_lock_rounds_repeated_total 3`, `envoy_dispatch_tree_lock_conflicts_total 2`, `envoy_dispatch_tree_lock_trees_count 5`)
	wantConflictLogged(t, logged, "PATCH /api/v2/issues/{key}", "the projects whose delivery order it moves changed at each attempt", "attempts=2")

	apitest.WantCode(t, needs("far")().answers(t), "ISSUE_CYCLE")
	requireSeries(t, rig, `envoy_dispatch_tree_lock_conflicts_total 2`, `envoy_dispatch_tree_lock_trees_bucket{le="1024"} 5`, `envoy_dispatch_tree_lock_trees_count 6`)

	if strings.Contains(apitest.Scrape(t, api.ServerDepsForTest(rig.Served).Metrics), roles.project+"-") {
		t.Error("/metrics names an issue")
	}
}

func wantConflictLogged(t *testing.T, logged *apitest.LogBuffer, route, cause string, attributes ...string) {
	t.Helper()
	var lines []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "WRITE_CONFLICT") && strings.Contains(line, `cause="`+cause+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the log has %d lines of the cause %q, want 1:\n%s", len(lines), cause, strings.Join(lines, ""))
	}
	for _, want := range append(attributes, route) {
		if !strings.Contains(lines[0], want) {
			t.Errorf("the log line lacks %q: %s", want, lines[0])
		}
	}
}
