//go:build testhooks

package issuelists_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	speedCorpusProjects      = 18
	speedCorpusIssues        = 2500
	speedCorpusPriorities    = 20
	speedCorpusSpread        = 16
	speedCorpusRelations     = 400
	speedCorpusEvents        = 2 * speedCorpusIssues
	speedCorpusChain         = refs.IssueDepthCap + 1
	speedCorpusFanout        = 4
	speedCorpusPage          = 250
	speedCorpusMoreRelations = speedCorpusRelations
)

var speedCorpusStatuses = []string{"triage", "icebox", "backlog", "todo", "in_progress", "testing", "needs_review", "retro"}

type speedCorpusShape struct {
	handler       http.Handler
	server        *api.ServerForTest
	heaviest      string
	chain         []string
	priorities    []string
	database      *store.Store
	trace         *testserver.SpeedTrace
	moreRelations [][]any
}

func seedSpeedCorpus(t *testing.T) speedCorpusShape {
	t.Helper()
	database := storetest.Open(t)
	apitest.HoldSpeedCorpusStill(t, database)
	at := time.Now().UTC().Add(-time.Hour)

	projectKeys := make([]string, speedCorpusProjects)
	projectCounts := make([]int, speedCorpusProjects)
	projectTrees := make([][]string, speedCorpusProjects)
	for index := range projectKeys {
		projectKeys[index] = fmt.Sprintf("SPD%02d", index+1)
	}

	issues := make([][]any, 0, speedCorpusIssues)
	events := make([][]any, 0, speedCorpusEvents)
	keys := make([]string, 0, speedCorpusIssues)
	statuses := make([]string, 0, speedCorpusIssues)
	parented := make(map[string]bool, speedCorpusIssues)
	chain := make([]string, 0, speedCorpusChain)
	for index := range speedCorpusIssues {
		project := 0
		if index >= speedCorpusChain {
			project = index % speedCorpusProjects
		}
		projectCounts[project]++
		key := apitest.SeededIssueKey(projectKeys[project], projectCounts[project])
		var parent *string
		switch {
		case index > 0 && index < speedCorpusChain:
			above := keys[index-1]
			parent = &above
		case index >= speedCorpusChain:
			if ordinal := len(projectTrees[project]); ordinal > 0 {
				above := projectTrees[project][(ordinal-1)/speedCorpusFanout]
				parent = &above
			}
			projectTrees[project] = append(projectTrees[project], key)
		}
		status := "triage"
		if index >= speedCorpusPage {
			status = speedCorpusStatuses[index%len(speedCorpusStatuses)]
		}
		written := at.Add(time.Duration(index) * time.Second)
		issues = append(issues, apitest.SeededIssueRow{
			Key: key, Project: projectKeys[project], Number: projectCounts[project],
			Title: fmt.Sprintf("Corpus work %04d", index), Status: status, Parent: parent,
			Rank: apitest.SeededRank(index), At: written, LastSeq: 2,
		}.Values())
		events = append(events,
			apitest.SeededEvent(key, 1, "issue.created", `{"seeded":true}`, written),
			apitest.SeededEvent(key, 2, "comment.created", `{"seeded":true}`, written.Add(time.Second)))
		keys = append(keys, key)
		statuses = append(statuses, status)
		if parent != nil {
			parented[*parent] = true
		}
		if index < speedCorpusChain {
			chain = append(chain, key)
		}
	}

	priorities := make([][]any, 0, speedCorpusPriorities)
	priorityIDs := make([]string, 0, speedCorpusPriorities)
	for index := range speedCorpusPriorities {
		id := fmt.Sprintf("goal-%02d", index)
		priorityIDs = append(priorityIDs, id)
		priorities = append(priorities, apitest.SeededPriorityNode(t, id, fmt.Sprintf("Goal %02d", index),
			"What this goal is for.", "alice", fmt.Sprintf("s%02d", index), at))
	}

	heaviest := chain[0]
	tuples := make([][]any, 0, speedCorpusRelations)
	for _, id := range priorityIDs {
		tuples = append(tuples, apitest.SeededAdvancesTuple(heaviest, id, at))
	}
	stride := (speedCorpusIssues - speedCorpusChain) / (speedCorpusRelations - len(tuples))
	for spread := 0; len(tuples) < speedCorpusRelations; spread++ {
		tuples = append(tuples, apitest.SeededAdvancesTuple(
			keys[speedCorpusChain+spread*stride], priorityIDs[spread%speedCorpusSpread], at))
	}

	holding := make(map[string]bool, speedCorpusRelations)
	for _, tuple := range tuples {
		holding[tuple[1].(string)] = true
	}
	leaves := []string{}
	for index, key := range keys {
		if index >= speedCorpusPage && statuses[index] == "triage" && !parented[key] && !holding[key] {
			leaves = append(leaves, key)
		}
	}
	if len(leaves)*speedCorpusPriorities < speedCorpusMoreRelations {
		t.Fatalf("the corpus has %d leaf issues in triage without a relation, too few for %d relations more over %d priorities",
			len(leaves), speedCorpusMoreRelations, speedCorpusPriorities)
	}
	more := make([][]any, 0, speedCorpusMoreRelations)
	for index := range speedCorpusMoreRelations {
		leaf, pass := index%len(leaves), index/len(leaves)
		more = append(more, apitest.SeededAdvancesTuple(leaves[leaf], priorityIDs[(leaf+pass)%speedCorpusPriorities], at))
	}

	projects := make([][]any, 0, speedCorpusProjects)
	for index, key := range projectKeys {
		projects = append(projects, apitest.SeededProject(key, projectCounts[index], at))
	}
	// The per-row triggers of priority_members and issue_resolved stand down while the COPY runs, as
	// writeListCorpus's do: row by row they recompute each issue's chain once for every issue and
	// tuple, most of the COPY's time. An AFTER trigger on a COPY runs once the rows are all in, so
	// one recompute of each table over every issue afterwards writes what the triggers would have.
	ctx := context.Background()
	setTriggers := func(action string) {
		for _, statement := range []string{
			`alter table issues ` + action + ` trigger issues_priority_members_insert`,
			`alter table issues ` + action + ` trigger issues_issue_resolved_insert`,
			`alter table graph_tuples ` + action + ` trigger graph_priority_members`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	setTriggers("disable")
	apitest.CopySeededRows(t, database, "projects", apitest.SeededProjectColumns, projects)
	apitest.CopySeededRows(t, database, "issues", apitest.SeededIssueColumns, issues)
	apitest.CopySeededEvents(t, database, events)
	apitest.CopySeededRows(t, database, "graph_nodes", apitest.SeededNodeColumns, priorities)
	apitest.CopySeededRows(t, database, "graph_tuples", apitest.SeededTupleColumns, tuples)
	setTriggers("enable")
	recomputePriorityProjections(t, database)
	if err := testdb.ExecSetupMaintenance(context.Background(), database.Pool, "ANALYZE projects, issues, events, graph_nodes, graph_tuples"); err != nil {
		t.Fatalf("analyze the speed corpus: %v", err)
	}
	assertSpeedCorpus(t, database)
	apitest.SeedPeople(t, database, apitest.TestServerPeople...)
	apitest.SettleSpeedCorpus(t, database)

	trace := &testserver.SpeedTrace{}
	handler, _, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Tracer: trace, Identity: apitest.HeaderIdentity(database)})
	return speedCorpusShape{
		handler: handler, server: srv, heaviest: heaviest, chain: chain, priorities: priorityIDs,
		database: database, trace: trace, moreRelations: more,
	}
}

func recomputePriorityProjections(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		select priority_members_recompute(array(select key from issues), null, false),
		       issue_resolved_recompute(array(select key from issues), false)`); err != nil {
		t.Fatalf("recompute priority_members and issue_resolved over the corpus: %v", err)
	}
}

func assertSpeedCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, counted := range []struct {
		what  string
		table string
		query string
		want  int
	}{
		{"projects", "projects", `select count(*) from projects`, speedCorpusProjects},
		{"open issues", "issues", `select count(*) from issues where closed_at is null`, speedCorpusIssues},
		{"events", "events", `select count(*) from events`, speedCorpusEvents},
		{"priorities", "graph_nodes", `select count(*) from graph_nodes where kind = 'priority'`, speedCorpusPriorities},
		{"advances relations", "graph_tuples", `select count(*) from graph_tuples where from_kind = 'priority' or to_kind = 'priority'`, speedCorpusRelations},
	} {
		got := 0
		if err := database.Pool.QueryRow(context.Background(), counted.query).Scan(&got); err != nil {
			t.Fatalf("count the corpus's %s: %v", counted.what, err)
		}
		if got != counted.want {
			t.Fatalf("the corpus holds %d %s, want %d", got, counted.what, counted.want)
		}
		var estimated int64
		if err := database.Pool.QueryRow(context.Background(), `select reltuples::bigint from pg_class where oid = $1::regclass`, counted.table).Scan(&estimated); err != nil {
			t.Fatalf("read the corpus planner statistics for %s: %v", counted.what, err)
		}
		var stored int64
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from `+counted.table).Scan(&stored); err != nil {
			t.Fatalf("count the rows of %s: %v", counted.table, err)
		}
		if estimated != stored {
			t.Fatalf("the planner sees %d rows of %s, which holds the corpus's %s, want %d; analyze the seeded corpus before timing it", estimated, counted.table, counted.what, stored)
		}
	}
}
