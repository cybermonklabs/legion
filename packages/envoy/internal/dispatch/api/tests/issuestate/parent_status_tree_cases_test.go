//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type treeRow struct {
	key, status, parent string
}

var treeToday = []treeRow{
	{"ACME-1", "done", ""},
	{"ACME-2", "todo", "ACME-1"},
	{"ACME-3", "backlog", ""},
	{"ACME-4", "in_progress", "ACME-3"},
	{"OTHR-5", "done", ""},
	{"OTHR-6", "todo", "OTHR-5"},
	{"ACME-8", "done", ""},
	{"OTHR-9", "done", "ACME-8"},
	{"ACME-10", "todo", "OTHR-9"},
	{"ACME-11", "done", "ACME-12"},
	{"ACME-12", "done", ""},
	{"ACME-13", "done", ""},
	{"OTHR-14", "done", "ACME-13"},
	{"ACME-15", "done", "OTHR-14"},
	{"OTHR-20", "todo", ""},
	{"OTHR-21", "todo", "OTHR-20"},
}

var treeGood = treeWith(treeToday, map[string]string{"ACME-1": "in_progress", "ACME-8": "in_progress"})

func treeWith(rows []treeRow, moved map[string]string) []treeRow {
	out := slices.Clone(rows)
	for index, row := range out {
		if status, ok := moved[row.key]; ok {
			out[index].status = status
		}
	}
	return out
}

func treeRig(t *testing.T, rows []treeRow) testserver.RuleRig {
	t.Helper()
	rig := newListedRuleRig(t)
	batch := &pgx.Batch{}
	for inserted := map[string]bool{}; len(inserted) < len(rows); {
		progressed := false
		for _, row := range rows {
			if inserted[row.key] || (row.parent != "" && !inserted[row.parent]) {
				continue
			}
			project, digits, _ := strings.Cut(row.key, "-")
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("the case's key %s has no number: %v", row.key, err)
			}
			var parent *string
			if row.parent != "" {
				parent = new(row.parent)
			}
			batch.Queue(`
				insert into issues (key, project_key, number, title, status, parent_key, created_by, rank, closed_at)
				values ($1, $2, $3, $4, $5::text, $6, '{"kind":"user","id":"alice"}', $7, case when $5::text = 'done' then now() end)
			`, row.key, project, number, "Issue "+row.key, row.status, parent, fmt.Sprintf("U%06d", number))
			inserted[row.key], progressed = true, true
		}
		if !progressed {
			t.Fatalf("the case names a parent it does not hold")
		}
	}
	batch.Queue(`update projects set next_number = 30 where key in ($1, $2)`, apitest.RuleProject, ruleUnlistedProject)
	if err := rig.Database.Pool.SendBatch(context.Background(), batch).Close(); err != nil {
		t.Fatalf("load the case: %v", err)
	}
	apitest.DrainSearchItems(t, context.Background(), rig.Database)
	return rig
}

func requireTree(t *testing.T, rig testserver.RuleRig, want []treeRow) {
	t.Helper()
	for _, row := range want {
		rig.RequireIssue(t, row.key, row.status, row.parent)
	}
}

func treeRowKeys(rows []treeRow) []string {
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.key)
	}
	return keys
}

func TestTheTreeModelsRepairCases(t *testing.T) {
	t.Parallel()
	t.Run("today, listing project 1, repairs to good", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeToday)
		requireRepairAtBoot(t, rig, apitest.RuleProject)
		requireTree(t, rig, treeGood)
	})
	t.Run("good, repaired again, changes nothing", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeGood)
		before := apitest.DatabaseFingerprint(t, rig.Database)
		requireRepairAtBoot(t, rig, apitest.RuleProject)
		apitest.AssertUnchanged(t, "a repair of good", before, apitest.DatabaseFingerprint(t, rig.Database))
	})
	t.Run("today, listing both projects, also reopens 5 and 9", func(t *testing.T) {
		t.Parallel()
		rig := treeRig(t, treeToday)
		requireRepairAtBoot(t, rig, apitest.RuleProject, ruleUnlistedProject)
		requireTree(t, rig, treeWith(treeGood, map[string]string{"OTHR-5": "in_progress", "OTHR-9": "in_progress"}))
	})
}

func requireRepairAtBoot(t *testing.T, rig testserver.RuleRig, projects ...string) {
	t.Helper()
	if err := repairAtBoot(t.Context(), rig.Deps, projects); err != nil {
		t.Fatalf("the repair of %v at a start: %v", projects, err)
	}
}

func TestTheTreeModelsWriteCases(t *testing.T) {
	t.Parallel()
	status := func(key, to string) apitest.RuleWrite { return apitest.PatchOf(key, map[string]any{"status": to}) }
	move := func(key, parent string) apitest.RuleWrite {
		return apitest.PatchOf(key, map[string]any{"parent": parent})
	}
	create := func(project, parent string) apitest.RuleWrite {
		return apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": project, "title": "Issue 30", "parent": parent, "force": true}}
	}
	for _, row := range []struct {
		name    string
		writes  []apitest.RuleWrite
		code    int
		refus   string
		holders []ruleHolder
		after   map[string]string
		parents map[string]string
	}{
		{name: "reopen 15: 13 moves to in_progress over the unlisted closed 14, which stays done",
			writes: []apitest.RuleWrite{status("ACME-15", "todo")}, after: map[string]string{"ACME-15": "todo", "ACME-13": "in_progress"}},
		{name: "reopen 15 to a hold: 13 still moves to in_progress",
			writes: []apitest.RuleWrite{status("ACME-15", "backlog")}, after: map[string]string{"ACME-15": "backlog", "ACME-13": "in_progress"}},
		{name: "reopen 11: 12 moves to in_progress",
			writes: []apitest.RuleWrite{status("ACME-11", "todo")}, after: map[string]string{"ACME-11": "todo", "ACME-12": "in_progress"}},
		{name: "reopen 13 directly: 13 takes todo and nothing else moves",
			writes: []apitest.RuleWrite{status("ACME-13", "todo")}, after: map[string]string{"ACME-13": "todo"}},
		{name: "close 8 is refused: 10 is open below it through the unlisted closed 9",
			writes: []apitest.RuleWrite{status("ACME-8", "done")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-10", "Issue ACME-10", "todo", "descendant", "ACME-10 (todo) is below ACME-8 and is not done"}}},
		{name: "close 20 is taken: 20 is unlisted, over its open child 21",
			writes: []apitest.RuleWrite{status("OTHR-20", "done")}, after: map[string]string{"OTHR-20": "done"}},
		{name: "create under 12 is refused",
			writes: []apitest.RuleWrite{create(apitest.RuleProject, "ACME-12")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-12", "Issue ACME-12", "done", "parent", "ACME-12 (done) is the parent of the new issue and is done"}}},
		{name: "create (p2) under 14 is refused: the listed closed 13 stands above the unlisted 14",
			writes: []apitest.RuleWrite{create(ruleUnlistedProject, "OTHR-14")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"OTHR-14", "Issue OTHR-14", "done", "parent", "OTHR-14 (done) is the parent of the new issue and is done"}}},
		{name: "create (p2) under 5 is taken: no listed closed issue stands at or above 5",
			writes: []apitest.RuleWrite{create(ruleUnlistedProject, "OTHR-5")}},
		{name: "move 2 under 12 is refused",
			writes: []apitest.RuleWrite{move("ACME-2", "ACME-12")}, code: http.StatusConflict, refus: "PARENT_STATUS_CONFLICT",
			holders: []ruleHolder{{"ACME-12", "Issue ACME-12", "done", "parent", "ACME-12 (done) is the parent of ACME-2 and is done"}}},
		{name: "move 5 under 12 is refused: Dispatch moves no closed issue",
			writes: []apitest.RuleWrite{move("OTHR-5", "ACME-12")}, code: http.StatusConflict, refus: "ISSUE_CLOSED"},
		{name: "move 1 under 2 is refused: a cycle",
			writes: []apitest.RuleWrite{move("ACME-1", "ACME-2")}, code: http.StatusConflict, refus: "ISSUE_CYCLE"},
		{name: "move 2 under 99 is refused: no such parent",
			writes: []apitest.RuleWrite{move("ACME-2", "ACME-99")}, code: http.StatusBadRequest, refus: "PARENT_INPUT"},
		{name: "move 2 under 3 is taken",
			writes: []apitest.RuleWrite{move("ACME-2", "ACME-3")}, parents: map[string]string{"ACME-2": "ACME-3"}},
		{name: "hold 1 is taken, and 2 keeps todo",
			writes: []apitest.RuleWrite{status("ACME-1", "backlog")}, after: map[string]string{"ACME-1": "backlog"}},
		{name: "4 to testing under the held 3 is taken",
			writes: []apitest.RuleWrite{status("ACME-4", "testing")}, after: map[string]string{"ACME-4": "testing"}},
		{name: "hold 1 then return it to in_progress leaves good",
			writes: []apitest.RuleWrite{status("ACME-1", "backlog"), status("ACME-1", "in_progress")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := treeRig(t, treeGood)
			want := treeWith(treeGood, row.after)
			for index := range want {
				if parent, ok := row.parents[want[index].key]; ok {
					want[index].parent = parent
				}
			}
			before := apitest.DatabaseFingerprint(t, rig.Database)
			var last apitest.RuleWrite
			for _, write := range row.writes {
				last = write
				response := rig.Send(t, write)
				if row.code == 0 {
					requireTakenByTheRule(t, write, response)
					continue
				}
				var refusal struct{ Code string }
				_ = json.Unmarshal(response.Body.Bytes(), &refusal)
				if response.Code != row.code || refusal.Code != row.refus {
					t.Fatalf("%s %v: status=%d body=%.400s, want %d %s", write, write.Body, response.Code, response.Body.String(), row.code, row.refus)
				}
				if row.holders != nil {
					requireRuleRefusal(t, write.String(), response, row.holders)
				}
			}
			if row.code != 0 {
				apitest.AssertUnchanged(t, last.String(), before, apitest.DatabaseFingerprint(t, rig.Database))
			}
			requireTree(t, rig, want)
		})
	}
}

func TestNoLinkNamesAMissingIssue(t *testing.T) {
	t.Parallel()
	rig := treeRig(t, treeGood)
	_, err := rig.Database.Pool.Exec(context.Background(), `update issues set parent_key = 'ACME-77' where key = 'ACME-2'`)
	if !store.ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("a link from ACME-2 to the missing ACME-77 written straight into the database answered %v, want a foreign-key violation (%s)", err, pgerrcode.ForeignKeyViolation)
	}
	created := rig.Send(t, apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues", Body: map[string]any{"project": apitest.RuleProject, "title": "A new root", "force": true}})
	if created.Code != http.StatusCreated {
		t.Fatalf("create a root: status=%d body=%s", created.Code, created.Body.String())
	}
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	if slices.Contains(treeRowKeys(treeGood), key) {
		t.Errorf("the create took the key %s, which an issue already holds", key)
	}
}
