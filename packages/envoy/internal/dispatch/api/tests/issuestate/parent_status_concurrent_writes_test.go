//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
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

// raceIssue is one issue of the tree that a case races over, and how it stands before each race.
type raceIssue struct{ title, project, parent, status string }

// fileRaceTree files tree once for all races of a case, since filing it takes longer than the race.
func fileRaceTree(t *testing.T, rig testserver.RuleRig, tree []raceIssue) map[string]string {
	t.Helper()
	keys := make(map[string]string, len(tree))
	for _, issue := range tree {
		keys[issue.title] = rig.FileIn(t, issue.project, issue.title, "in_progress", keys[issue.parent])
	}
	return keys
}

// restoreRaceTree puts tree back as it stands before a race, and closes what earlier races filed.
func restoreRaceTree(t *testing.T, rig testserver.RuleRig, tree []raceIssue, keys map[string]string) {
	t.Helper()
	stands := make(map[string]string, len(tree))
	for _, issue := range tree {
		stands[keys[issue.title]] = issue.status
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update issues set status = coalesce($1::jsonb ->> key, 'done'),
			closed_at = case when coalesce($1::jsonb ->> key, 'done') = 'done' then now() end`, stands); err != nil {
		t.Fatalf("put the tree back straight in the database: %v", err)
	}
}

func TestRuleOneHoldsUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	const listed, unlisted = apitest.RuleProject, ruleUnlistedProject
	create := func(i int, parent string) apitest.RuleWrite {
		return apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": listed, "title": fmt.Sprintf("X %d", i), "parent": parent, "force": true}}
	}
	become := func(key, status string) apitest.RuleWrite {
		return apitest.PatchOf(key, map[string]any{"status": status})
	}
	cases := []struct {
		name   string
		tree   []raceIssue
		writes func(t *testing.T, rig testserver.RuleRig, keys map[string]string, i int) []apitest.RuleWrite
	}{
		{
			"a1 close of P against a create under its closed unlisted child D",
			[]raceIssue{{"P", listed, "", "in_progress"}, {"D", unlisted, "P", "done"}},
			func(_ *testing.T, _ testserver.RuleRig, keys map[string]string, i int) []apitest.RuleWrite {
				return []apitest.RuleWrite{become(keys["P"], "done"), create(i, keys["D"])}
			},
		},
		{
			"a2 close of P against a move of an open issue under its closed unlisted child D",
			[]raceIssue{{"P", listed, "", "in_progress"}, {"D", unlisted, "P", "done"}},
			func(t *testing.T, rig testserver.RuleRig, keys map[string]string, i int) []apitest.RuleWrite {
				moved := rig.FileIn(t, listed, fmt.Sprintf("X %d", i), "todo", "")
				return []apitest.RuleWrite{become(keys["P"], "done"), apitest.PatchOf(moved, map[string]any{"parent": keys["D"]})}
			},
		},
		{
			"a3 close of P against a create directly under P",
			[]raceIssue{{"P", listed, "", "in_progress"}},
			func(_ *testing.T, _ testserver.RuleRig, keys map[string]string, i int) []apitest.RuleWrite {
				return []apitest.RuleWrite{become(keys["P"], "done"), create(i, keys["P"])}
			},
		},
		{
			"a4 close of P against a reopen of E below its closed unlisted child D",
			[]raceIssue{{"P", listed, "", "in_progress"}, {"D", unlisted, "P", "done"}, {"E", listed, "D", "done"}},
			func(_ *testing.T, _ testserver.RuleRig, keys map[string]string, _ int) []apitest.RuleWrite {
				return []apitest.RuleWrite{become(keys["P"], "done"), become(keys["E"], "todo")}
			},
		},
		{
			"b1 two reopens under one closed chain",
			[]raceIssue{{"G", listed, "", "done"}, {"P", listed, "G", "done"}, {"C1", listed, "P", "done"}, {"C2", listed, "P", "done"}},
			func(_ *testing.T, _ testserver.RuleRig, keys map[string]string, _ int) []apitest.RuleWrite {
				return []apitest.RuleWrite{become(keys["C1"], "todo"), become(keys["C2"], "todo")}
			},
		},
		{
			"b2 close of P against a reopen of its closed child C",
			[]raceIssue{{"P", listed, "", "in_progress"}, {"C", listed, "P", "done"}},
			func(_ *testing.T, _ testserver.RuleRig, keys map[string]string, _ int) []apitest.RuleWrite {
				return []apitest.RuleWrite{become(keys["P"], "done"), become(keys["C"], "todo")}
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newListedRuleRig(t)
			codes := &raceCodes{}
			keys := fileRaceTree(t, rig, c.tree)
			for i := range raceIterations {
				restoreRaceTree(t, rig, c.tree, keys)
				writes := c.writes(t, rig, keys, i)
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
