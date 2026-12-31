//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const raceIterations = 40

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
		name  string
		build func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite
	}{
		{"a1 close of P against a create under its closed unlisted child D", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.FileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "done", p)
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": fmt.Sprintf("X %d", i), "parent": d, "force": true}},
			}
		}},
		{"a2 close of P against a move of an open issue under its closed unlisted child D", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.FileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "done", p)
			x := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("X %d", i), "todo", "")
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				apitest.PatchOf(x, map[string]any{"parent": d}),
			}
		}},
		{"a3 close of P against a create directly under P", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": fmt.Sprintf("X %d", i), "parent": p, "force": true}},
			}
		}},
		{"a4 close of P against a reopen of E below its closed unlisted child D", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
			d := rig.FileIn(t, ruleUnlistedProject, fmt.Sprintf("D %d", i), "in_progress", p)
			e := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("E %d", i), "done", d)
			apitest.SetIssueStatus(t, rig.Handler, d, "done")
			return []apitest.RuleWrite{
				apitest.PatchOf(p, map[string]any{"status": "done"}),
				apitest.PatchOf(e, map[string]any{"status": "todo"}),
			}
		}},
		{"b1 two reopens under one closed chain", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			g := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("G %d", i), "in_progress", "")
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", g)
			c1 := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("C1 %d", i), "done", p)
			c2 := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("C2 %d", i), "done", p)
			apitest.SetIssueStatus(t, rig.Handler, p, "done")
			apitest.SetIssueStatus(t, rig.Handler, g, "done")
			return []apitest.RuleWrite{
				apitest.PatchOf(c1, map[string]any{"status": "todo"}),
				apitest.PatchOf(c2, map[string]any{"status": "todo"}),
			}
		}},
		{"b2 close of P against a reopen of its closed child C", func(t *testing.T, rig testserver.RuleRig, i int) []apitest.RuleWrite {
			p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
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
			var rig testserver.RuleRig
			var profiler *ruleProfile
			if c.name == "b1 two reopens under one closed chain" {
				rig, profiler = newProfiledRuleRig(t)
			} else {
				rig = newListedRuleRig(t)
			}
			codes := &raceCodes{}
			for i := range raceIterations {
				handler := rig.Handler
				if profiler != nil && i == ruleProfileRound {
					rig.Handler = profiler.observe(t, handler)
				}
				writes := c.build(t, rig, i)
				rig.Handler = handler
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
			rig := newListedRuleRig(t)
			for i := range raceIterations {
				p := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("P %d", i), "in_progress", "")
				x := rig.FileIn(t, apitest.RuleProject, fmt.Sprintf("X %d", i), "todo", p)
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
