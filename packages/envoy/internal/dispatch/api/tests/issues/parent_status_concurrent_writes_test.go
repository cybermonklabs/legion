//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const raceIterations = 40

func ruleRaceServerOptions(database *store.Store) testserver.TestServerOptions {
	return testserver.TestServerOptions{
		Store: database, DocumentClock: clocktest.Held(),
		IssuesTestOptions: apitest.IssuesTestOptions{ParentStatusRuleProjects: []string{apitest.RuleProject}},
		DocsTestOptions:   apitest.DocsTestOptions{LeavesOwedSettlements: true},
	}
}

func ruleRaceRoot(i int) string {
	return apitest.SeededIssueKey(apitest.RuleProject, i+1)
}

func ruleRaceUnlistedChild(i int) string {
	return apitest.SeededIssueKey(ruleUnlistedProject, i+1)
}

func ruleRaceOpenChild(i int) string {
	return apitest.SeededIssueKey(apitest.RuleProject, raceIterations+i+1)
}

func openRuleRaceRig(t *testing.T, children string) testserver.RuleRig {
	t.Helper()
	roots := storetest.Filled{
		Key: "Rule One concurrent writes, open roots",
		Fill: func(_ context.Context, database *store.Store) error {
			handler, deps, _, stop := testserver.NewStoppableTestServer(t, ruleRaceServerOptions(database))
			defer stop()
			apitest.CreateTestProject(t, handler, apitest.RuleProject, ruleUnlistedProject)
			rig := testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
			for i := range raceIterations {
				if got := rig.File(t, fmt.Sprintf("Race root %d", i), "in_progress", ""); got != ruleRaceRoot(i) {
					t.Fatalf("filed %s, want %s", got, ruleRaceRoot(i))
				}
			}
			return nil
		},
	}
	fixture := roots
	if children != "" {
		fixture = storetest.Filled{
			Key:  roots.Key + ", " + children,
			From: &roots,
			Fill: func(_ context.Context, database *store.Store) error {
				handler, deps, _, stop := testserver.NewStoppableTestServer(t, ruleRaceServerOptions(database))
				defer stop()
				rig := testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
				for i := range raceIterations {
					project, status, want := apitest.RuleProject, "todo", ruleRaceOpenChild(i)
					if children == "closed unlisted children" {
						project, status, want = ruleUnlistedProject, "done", ruleRaceUnlistedChild(i)
					}
					if got := rig.FileIn(t, project, fmt.Sprintf("Race child %d", i), status, ruleRaceRoot(i)); got != want {
						t.Fatalf("filed %s, want %s", got, want)
					}
				}
				return nil
			},
		}
	}
	database := storetest.OpenFilled(t, fixture)
	handler, _, deps, _ := testserver.NewRegisteredTestServer(t, ruleRaceServerOptions(database))
	return testserver.RuleRig{Handler: handler, Database: database, Deps: deps}
}

func requireClosedRaceChain(t *testing.T, rig testserver.RuleRig, keys, parents []string) {
	t.Helper()
	var closed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from unnest($1::text[], $2::text[]) as fixture(key, parent)
		join issues i using (key)
		where i.parent_key is not distinct from nullif(fixture.parent, '')
		  and i.status = 'done' and i.closed_at is not null
		  and exists (
		    select from events e
		    where e.issue_key = i.key and e.type = 'issue.closed'
		      and e.actor->>'kind' = 'user' and e.actor->>'id' = 'alice'
		      and e.payload->'closed_by_person' = 'true'::jsonb
		      and (e.payload->>'closed_at')::timestamptz = i.closed_at
		  )
	`, keys, parents).Scan(&closed); err != nil {
		t.Fatalf("read closed race setup %v: %v", keys, err)
	}
	if closed != len(keys) {
		t.Fatalf("%d of %d issues in %v have the expected parent and a recorded close by a person", closed, len(keys), keys)
	}
}

func ruleOneBreaches(t *testing.T, rig testserver.RuleRig) []string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(), `
		with recursive up as (
			select o.key as open_key, o.parent_key as key, 1 as depth
			from issues o where o.status <> 'done' and o.parent_key is not null
			union all
			select up.open_key, i.parent_key, up.depth + 1
			from up join issues i on i.key = up.key
			where i.parent_key is not null and up.depth < 40
		)
		select distinct i.key || ' over ' || up.open_key
		from up join issues i on i.key = up.key
		where i.status = 'done' and i.project_key = $1
		order by 1
	`, apitest.RuleProject)
	if err != nil {
		t.Fatalf("read the breaches of rule 1: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan a breach: %v", err)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the breaches of rule 1: %v", err)
	}
	return out
}

func raceWrites(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			fn()
		}()
	}
	close(start)
	wg.Wait()
}

func raceSend(t *testing.T, rig testserver.RuleRig, write apitest.RuleWrite, codes *raceCodes) {
	response := apitest.DispatchRequest(t, rig.Handler, write.Method, write.Path, write.Body, "alice")
	key := fmt.Sprintf("%s %s -> %d", write.Method, write.Path, response.Code)
	if response.Code >= 500 {
		t.Errorf("%s %v: status=%d body=%.300s", write.Method, write.Path, response.Code, response.Body.String())
	}
	codes.Add(key)
}

type raceCodes struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *raceCodes) Add(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = map[string]int{}
	}
	c.counts[key]++
}

func TestRuleOneHoldsUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, children string
		build          func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite
	}{
		{"a1 close of P against a create under its closed unlisted child D", "closed unlisted children", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p, d := ruleRaceRoot(i), ruleRaceUnlistedChild(i)
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": fmt.Sprintf("X %d", i), "parent": d, "force": true}},
			}
		}},
		{"a2 close of P against a move of an open issue under its closed unlisted child D", "closed unlisted children", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p, d := ruleRaceRoot(i), ruleRaceUnlistedChild(i)
			x := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("X %d", i), "todo", "")
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				apitest.PatchOf(x, map[string]any{"parent": d}),
			}
		}},
		{"a3 close of P against a create directly under P", "", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := ruleRaceRoot(i)
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": fmt.Sprintf("X %d", i), "parent": p, "force": true}},
			}
		}},
		{"a4 close of P against a reopen of E below its closed unlisted child D", "", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := ruleRaceRoot(i)
			d := rig.FileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "in_progress", p)
			e := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("E %d", i), "done", d)
			apitest.SetIssueStatus(t, rig.Handler, d, "done")
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				apitest.PatchOf(e, map[string]any{"status": "todo"}),
			}
		}},
		{"b1 two reopens under one closed chain", "", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			g := ruleRaceRoot(i)
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", g)
			c1 := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("C1 %d", i), "triage", p)
			c2 := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("C2 %d", i), "triage", p)
			apitest.RequireTaken(t, "close the fixture's four issues in one cascade", rig.Send(t, apitest.RuleWrite{
				Method: http.MethodPatch, Path: "/api/v2/issues/" + g,
				Body: map[string]any{"status": "done", "include_children": true},
			}), http.StatusOK)
			requireClosedRaceChain(t, rig, []string{g, p, c1, c2}, []string{"", g, p, p})
			return []apitest.RuleWrite{
				apitest.PatchOf(c1, map[string]any{"status": "todo"}),
				apitest.PatchOf(c2, map[string]any{"status": "todo"}),
			}
		}},
		{"b2 close of P against a reopen of its closed child C", "", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := ruleRaceRoot(i)
			c := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("C %d", i), "done", p)
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				apitest.PatchOf(c, map[string]any{"status": "todo"}),
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := openRuleRaceRig(t, c.children)
			codes := &raceCodes{}
			for i := range raceIterations {
				writes := c.build(t, rig, i)
				fns := make([]func(), 0, len(writes))
				for _, w := range writes {
					fns = append(fns, func() { raceSend(t, rig, w, codes) })
				}
				raceWrites(fns...)
				if breaches := ruleOneBreaches(t, rig); len(breaches) > 0 {
					t.Errorf("iteration %d: rule 1 broken after the race: %v", i, breaches)
				}
			}
			for k, n := range codes.counts {
				t.Logf("answers: %s x%d", k, n)
			}
		})
	}

	for _, write := range []string{"close X", "move X out", "move X to in_progress"} {
		t.Run("c1 the repair against "+write, func(t *testing.T) {
			t.Parallel()
			rig := openRuleRaceRig(t, "open listed children")
			for i := range raceIterations {
				p, x := ruleRaceRoot(i), ruleRaceOpenChild(i)
				if _, err := rig.Database.Pool.Exec(context.Background(),
					`update issues set status = 'done', closed_at = now() where key = $1`, p); err != nil {
					t.Fatalf("close %s straight in the database: %v", p, err)
				}
				var w apitest.RuleWrite
				switch write {
				case "close X":
					w = apitest.PatchOf(x, map[string]any{"status": "done"})
				case "move X out":
					w = apitest.PatchOf(x, map[string]any{"parent": nil})
				default:
					w = apitest.PatchOf(x, map[string]any{"status": "in_progress"})
				}
				var repairErr error
				codes := &raceCodes{}
				raceWrites(
					func() { repairErr = repairAtBoot(context.Background(), rig.Deps, []string{apitest.RuleProject}) },
					func() { raceSend(t, rig, w, codes) },
				)
				if repairErr != nil {
					t.Errorf("iteration %d: the repair answered %v, want no error", i, repairErr)
				}
				if breaches := ruleOneBreaches(t, rig); len(breaches) > 0 {
					t.Errorf("iteration %d: rule 1 broken after the race: %v", i, breaches)
				}
			}
		})
	}
}
