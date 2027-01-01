//go:build testhooks

package issuelists_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

var joinTypes = []string{"Nested Loop", "Hash Join", "Merge Join"}

// If this test fails because it is brittle, delete it.
func TestABlockResolvesItsIssuesAlone(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	const limit = 5
	keys := fixture.keys[:limit]
	most := limit
	if err := api.ServerDepsForTest(fixture.server).Store.Pool.InSnapshot(t.Context(), func(tx pgx.Tx) error {
		run, batch := issues.NewIssueRunForTest(t.Context(), keys), &pgx.Batch{}
		issues.IssueRunQueueForTest(&run, batch)
		err := tx.SendBatch(t.Context(), batch).Close()
		for _, part := range issues.IssueRunPartsForTest(&run) {
			for _, facts := range part {
				most = max(most, len(issues.IssueFactRowsRowsForTest(&facts)))
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read a run of %d issues: %v", limit, err)
	}
	for _, read := range []struct {
		name, statement string
		arguments       []any
		joins, rows     int
	}{
		{"a run", issues.IssueFactsQueryForTest, []any{keys}, 6, most},
		{"a block", issues.IssueRowsQueryForTest, []any{keys, false}, 1, limit},
	} {
		plan, text := apitest.AnalyzePlan(t, fixture.database, read.statement, read.arguments...)
		joins := 0
		for _, node := range plan.EveryNode() {
			if node.NodeType == "Recursive Union" {
				t.Errorf("%s walks its issues' parents, whose values issue_resolved holds:\n%s", read.name, text)
			}
			if !slices.Contains(joinTypes, node.NodeType) || node.Loops == 0 {
				continue
			}
			joins++
			if node.Loops != 1 || node.Rows > float64(read.rows) {
				t.Errorf("%s of %d issues joins at %s with %.0f rows over %.0f loops, want at most %d rows over one loop:\n%s",
					read.name, limit, node.Name(), node.Rows, node.Loops, read.rows, text)
			}
		}
		if joins < read.joins {
			t.Errorf("%s reads its values through %d joins, want at least %d:\n%s", read.name, joins, read.joins, text)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsEachResolvedTableOnce(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan, text := apitest.AnalyzePlan(t, fixture.database, issues.IssueFactsQueryForTest, fixture.keys)
	for _, relation := range []string{"issue_resolved", "issue_links", "issue_components", "projects"} {
		read := 0
		for _, node := range plan.EveryNode() {
			if node.RelationName != relation {
				continue
			}
			read++
			if node.Loops != 1 {
				t.Errorf("a run reads %s at %s over %.0f loops, want one:\n%s", relation, node.Name(), node.Loops, text)
			}
		}
		if read != 1 {
			t.Errorf("a run reads %s at %d places of its plan, want one:\n%s", relation, read, text)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsOpenAsksThroughTheirIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan := apitest.PlanWithoutSeqScans(t, fixture.database, issues.IssueFactsQueryForTest, fixture.keys)
	if explaintest.SeqScansRelation(t, plan, "asks") {
		t.Fatalf("a run scans asks sequentially; want a search of asks_open:\n%s", plan)
	}
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan, "asks_open", "a run", explaintest.CondOptional)
}

// If this test fails because it is brittle, delete it.
func TestABlockReadsCancelledClosesThroughTheirIndex(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	plan := apitest.PlanWithoutSeqScans(t, fixture.database, issues.IssueFactsQueryForTest, fixture.keys)
	explaintest.NewIndexKeys(fixture.database.Pool).RequireIndexKeyed(t, plan, "events_cancelled_close", "a run", explaintest.CondOptional)
}

// If this test fails because it is brittle, delete it.
func TestTheListingReadsTheMoveOnlyWhenAskedAndOnlyForParkedRows(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	parked := []string{fixture.keys[4], fixture.keys[5]}
	for _, key := range parked {
		apitest.MoveTestIssue(t, fixture.handler, key, "backlog", "alice")
	}
	generic := newForcedPlan(t, fixture.database, "force_generic_plan")
	for _, block := range []struct {
		name    string
		moved   bool
		generic bool
		loops   float64
	}{
		{"a block that does not ask for the move", false, false, 0},
		{"a block that asks for the move", true, false, float64(len(parked))},
		{"a generic block that does not ask for the move", false, true, 0},
		{"a generic block that asks for the move", true, true, float64(len(parked))},
	} {
		var plan apitest.AnalyzedNode
		var text string
		arguments := []any{fixture.keys, block.moved}
		if block.generic {
			reading := generic.explainPlanted(t, apitest.SpeedStatement{Sql: issues.IssueRowsQueryForTest, Arguments: arguments})
			plan, text = reading.top, reading.plan
		} else {
			plan, text = apitest.AnalyzePlan(t, fixture.database, issues.IssueRowsQueryForTest, arguments...)
		}
		reads, loops := 0, 0.0
		for _, node := range plan.EveryNode() {
			if node.IsBacklogMoveRead() {
				reads++
				loops += node.Loops
			}
		}
		if reads == 0 && (block.moved || block.generic) {
			t.Fatalf("%s holds no backlog-move read of events in its plan, so the plan cannot say whether the gate holds:\n%s", block.name, text)
		}
		if loops != block.loops {
			t.Errorf("%s reads move events over %.0f loops, want %.0f:\n%s", block.name, loops, block.loops, text)
		}
	}
}

func TestAnAdvancesListingAtACutStepsIntoChildrenOncePerLevel(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	const project, priority = "ACWK", "asof-walk-levels"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "A walk read at a cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "Advanced by a tree"}, "alice")
	root := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Root", "advances": []string{priority}})
	walked := 1
	for child := range 3 {
		middle := apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Child %d", child), "parent": root.Key})
		walked++
		for leaf := range 20 {
			apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Leaf %d.%d", child, leaf), "parent": middle.Key})
			walked++
		}
	}
	for other := range 30 {
		apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Other %d", other)})
	}
	settle()
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	if _, err := database.Pool.Exec(context.Background(), "analyze"); err != nil {
		t.Fatalf("analyze the seeded tables: %v", err)
	}

	bound, err := asof.Bind(issues.ListingTextsAtCutForTest(&issues.ListingTextsV1ForTest), cut)
	if err != nil {
		t.Fatalf("bind the listing to the cut %s: %v", cut, err)
	}
	const levels = 3
	plan, text := apitest.AnalyzePlan(t, database, bound,
		project, []string{}, "", nil, []string{}, false, []int16{}, false, nil, nil, []string{}, false, true, false, false, "", "", cut.Time())
	walks := 0
	for _, node := range plan.EveryNode() {
		if node.SubplanName != "CTE advances_spread" {
			continue
		}
		walks++
		if node.NodeType != "Recursive Union" || len(node.Plans) != 2 {
			t.Fatalf("the listing at the cut plans advances_spread as %s with %d inputs, want a recursive union of two terms:\n%s",
				node.Name(), len(node.Plans), text)
		}
		if node.Rows < float64(walked) {
			t.Fatalf("the walk at the cut holds %.0f rows, want at least the %d issues under the root that advances %s:\n%s",
				node.Rows, walked, priority, text)
		}
		for _, step := range node.Plans[1].EveryNode() {
			if step.RelationName == "issues" && step.Loops > levels+1 {
				t.Errorf("the walk at the cut reads issues at %s over %.0f loops, want at most %d, one for each level of the walk and its last, empty one:\n%s",
					step.Name(), step.Loops, levels+1, text)
			}
		}
	}
	if walks != 1 {
		t.Fatalf("the listing at the cut plans %d walks of advances_spread, want one:\n%s", walks, text)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheProjectListRunsNoSubqueryPerProject(t *testing.T) {
	t.Parallel()
	fixture := newIssueListFixture(t)
	viewer := model.Viewer{Open: true, Sees: []string{"LIST", "OTHER"}}
	plan, text := apitest.AnalyzePlan(t, fixture.database, apiaccess.ProjectListQueryForTest, access.VisibilityArgument(viewer))
	for _, node := range plan.EveryNode() {
		if node.Relationship == "SubPlan" {
			t.Errorf("the project list runs %s as a subplan, want one grouped read for every project:\n%s", node.Name(), text)
		}
		if node.RelationName == "asks" && node.Loops != 1 {
			t.Errorf("the project list reads asks at %s over %.0f loops, want one:\n%s", node.Name(), node.Loops, text)
		}
	}
	if !strings.Contains(text, "asks") {
		t.Errorf("the project list's plan reads no asks at all:\n%s", text)
	}
}
