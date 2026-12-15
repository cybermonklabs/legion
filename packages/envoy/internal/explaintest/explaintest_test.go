package explaintest

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"
)

// filteredJoinPlan is PostgreSQL 18.6's `EXPLAIN (ANALYZE, FORMAT JSON)` of a left join that
// prints both counts this package reads, captured with jit off in a scratch database on the
// server LEGION_TEST_PG_DSN names, which held only the two tables these statements made and was
// dropped after:
//
//	create table owners (id int primary key, name text not null)
//	create table pets (id int primary key, owner_id int not null references owners, legs int not null)
//	insert into owners select g, 'owner ' || g from generate_series(1, 8) g
//	insert into pets select g, g % 8 + 1, g % 5 from generate_series(1, 40) g
//	analyze
//
// by this command, FIXTURE_DSN being LEGION_TEST_PG_DSN with its database replaced by that
// scratch database:
//
//	psql "$FIXTURE_DSN" -AtqX -c "set enable_seqscan = off" -c "explain (analyze, format json) select o.name, p.id from owners o left join pets p on p.legs > o.id % 4 and p.id <= 30 where o.id >= 2 and o.name <> 'owner 3' and coalesce(p.id, 0) + o.id > 10"
//
// The join tests the pair condition as its Join Filter and the where clause's condition, which
// reads the side the join may leave null, as its Filter after the join; the scan of owners
// filters by name; the Materialize that runs once for each of the six owners, and the scan of
// pets under it, carry no filter and print neither count.
const filteredJoinPlan = `[
  {
    "Plan": {
      "Node Type": "Nested Loop",
      "Parallel Aware": false,
      "Async Capable": false,
      "Join Type": "Left",
      "Startup Cost": 0.27,
      "Total Cost": 29.76,
      "Plan Rows": 23,
      "Plan Width": 12,
      "Actual Startup Time": 0.241,
      "Actual Total Time": 0.330,
      "Actual Rows": 81.00,
      "Actual Loops": 1,
      "Disabled": false,
      "Inner Unique": false,
      "Join Filter": "(p.legs > (o.id % 4))",
      "Rows Removed by Join Filter": 84,
      "Filter": "((COALESCE(p.id, 0) + o.id) > 10)",
      "Rows Removed by Filter": 15,
      "Shared Hit Blocks": 4,
      "Shared Read Blocks": 0,
      "Shared Dirtied Blocks": 0,
      "Shared Written Blocks": 0,
      "Local Hit Blocks": 0,
      "Local Read Blocks": 0,
      "Local Dirtied Blocks": 0,
      "Local Written Blocks": 0,
      "Temp Read Blocks": 0,
      "Temp Written Blocks": 0,
      "Plans": [
        {
          "Node Type": "Index Scan",
          "Parent Relationship": "Outer",
          "Parallel Aware": false,
          "Async Capable": false,
          "Scan Direction": "Forward",
          "Index Name": "owners_pkey",
          "Relation Name": "owners",
          "Alias": "o",
          "Startup Cost": 0.13,
          "Total Cost": 12.29,
          "Plan Rows": 7,
          "Plan Width": 12,
          "Actual Startup Time": 0.026,
          "Actual Total Time": 0.032,
          "Actual Rows": 6.00,
          "Actual Loops": 1,
          "Disabled": false,
          "Index Cond": "(id >= 2)",
          "Rows Removed by Index Recheck": 0,
          "Filter": "(name <> 'owner 3'::text)",
          "Rows Removed by Filter": 1,
          "Index Searches": 1,
          "Shared Hit Blocks": 2,
          "Shared Read Blocks": 0,
          "Shared Dirtied Blocks": 0,
          "Shared Written Blocks": 0,
          "Local Hit Blocks": 0,
          "Local Read Blocks": 0,
          "Local Dirtied Blocks": 0,
          "Local Written Blocks": 0,
          "Temp Read Blocks": 0,
          "Temp Written Blocks": 0
        },
        {
          "Node Type": "Materialize",
          "Parent Relationship": "Inner",
          "Parallel Aware": false,
          "Async Capable": false,
          "Startup Cost": 0.14,
          "Total Cost": 12.82,
          "Plan Rows": 30,
          "Plan Width": 8,
          "Actual Startup Time": 0.033,
          "Actual Total Time": 0.041,
          "Actual Rows": 30.00,
          "Actual Loops": 6,
          "Disabled": false,
          "Storage": "Memory",
          "Maximum Storage": 17,
          "Shared Hit Blocks": 2,
          "Shared Read Blocks": 0,
          "Shared Dirtied Blocks": 0,
          "Shared Written Blocks": 0,
          "Local Hit Blocks": 0,
          "Local Read Blocks": 0,
          "Local Dirtied Blocks": 0,
          "Local Written Blocks": 0,
          "Temp Read Blocks": 0,
          "Temp Written Blocks": 0,
          "Plans": [
            {
              "Node Type": "Index Scan",
              "Parent Relationship": "Outer",
              "Parallel Aware": false,
              "Async Capable": false,
              "Scan Direction": "Forward",
              "Index Name": "pets_pkey",
              "Relation Name": "pets",
              "Alias": "p",
              "Startup Cost": 0.14,
              "Total Cost": 12.67,
              "Plan Rows": 30,
              "Plan Width": 8,
              "Actual Startup Time": 0.132,
              "Actual Total Time": 0.145,
              "Actual Rows": 30.00,
              "Actual Loops": 1,
              "Disabled": false,
              "Index Cond": "(id <= 30)",
              "Rows Removed by Index Recheck": 0,
              "Index Searches": 1,
              "Shared Hit Blocks": 2,
              "Shared Read Blocks": 0,
              "Shared Dirtied Blocks": 0,
              "Shared Written Blocks": 0,
              "Local Hit Blocks": 0,
              "Local Read Blocks": 0,
              "Local Dirtied Blocks": 0,
              "Local Written Blocks": 0,
              "Temp Read Blocks": 0,
              "Temp Written Blocks": 0
            }
          ]
        }
      ]
    },
    "Planning": {
      "Shared Hit Blocks": 186,
      "Shared Read Blocks": 0,
      "Shared Dirtied Blocks": 0,
      "Shared Written Blocks": 0,
      "Local Hit Blocks": 0,
      "Local Read Blocks": 0,
      "Local Dirtied Blocks": 0,
      "Local Written Blocks": 0,
      "Temp Read Blocks": 0,
      "Temp Written Blocks": 0
    },
    "Planning Time": 2.012,
    "Triggers": [
    ],
    "Execution Time": 0.464
  }
]`

// Nodes reads each node's "Rows Removed by Filter" and "Rows Removed by Join Filter" as the plan
// prints them, and 0 for a node that prints neither: the join removed 84 pairs by its Join Filter
// and 15 joined rows by its Filter, the scan of owners one row by its name, and the Materialize and
// the scan of pets under it removed nothing, carrying no filter.
func TestNodesReadTheRowsEachFilterRemoved(t *testing.T) {
	type removed struct {
		node               string
		loops              float64
		filter, joinFilter float64
	}
	want := []removed{
		{node: "Nested Loop", loops: 1, filter: 15, joinFilter: 84},
		{node: "Index Scan on owners using owners_pkey", loops: 1, filter: 1},
		{node: "Materialize", loops: 6},
		{node: "Index Scan on pets using pets_pkey", loops: 1},
	}
	nodes := Nodes(t, OnePlan(t, []byte(filteredJoinPlan)))
	got := make([]removed, len(nodes))
	for index, node := range nodes {
		got[index] = removed{node: node.String(), loops: node.Loops, filter: node.RowsRemovedByFilter, joinFilter: node.RowsRemovedByJoinFilter}
	}
	if len(got) != len(want) {
		t.Fatalf("Nodes = %+v; want %+v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("node %d = %+v; want %+v", index, got[index], want[index])
		}
	}
}

// A check that fails a control's plan is the control failing, as it must, and RequireControlFails
// fails nothing; a check that passes it is one that cannot fail, and RequireControlFails fails
// that, naming the plan, the control and what the check cannot tell apart.
func TestRequireControlFailsFailsACheckThatCannotFail(t *testing.T) {
	plan := json.RawMessage(`{"Node Type": "Result"}`)
	failing := &controlFailures{TB: t}
	RequireControlFails(failing, "the read", "the control", "one read from another", plan, func(t testing.TB) {
		t.Errorf("the read reads events twice:\n%s", plan)
	})
	if lines := failing.firstLines(); len(lines) != 0 {
		t.Errorf("a check that fails the control fails %q, want nothing", lines)
	}
	passing := &controlFailures{TB: t}
	RequireControlFails(passing, "the read", "the control", "one read from another", plan, func(testing.TB) {})
	want := []string{"the read, the control, passes the check, so the check cannot tell one read from another:"}
	if lines := passing.firstLines(); !slices.Equal(lines, want) {
		t.Errorf("a check that passes the control fails %q, want %q", lines, want)
	}
}

// nestedSubplansPlan is testdata/nested_subplans.json, PostgreSQL 18.6's `EXPLAIN (ANALYZE,
// BUFFERS, FORMAT JSON)` of a statement whose init plans nest in one another and in a CTE, and
// whose correlated subquery holds another below a scan of its own: SubPlan 4 under SubPlan 5's CTE
// Scan, five levels below the root. It was captured on a scratch database of a PostgreSQL 18.6
// server holding filteredJoinPlan's two tables and rows, made as that plan says, by:
//
//	psql "$FIXTURE_DSN" -AtqX -c "set enable_seqscan = off" -c "explain (analyze, buffers, format json) with recent as materialized (select id, owner_id from pets where id > (select min(id) from pets)) select o.name, (select count(*) from recent r where r.owner_id = o.id and r.id > (select max(q.legs) from pets q where q.id = r.id)) as counted from owners o where o.id <= (select max(id) - 1 from owners) order by o.name"
const nestedSubplansPlan = "testdata/nested_subplans.json"

// apartNode is a plan node whose children are left as JSON, each decoded apart one level down
// (nodesApart). Its Plans hides planNode's, so the embedded planNode keeps none.
type apartNode struct {
	planNode
	Plans []json.RawMessage `json:"Plans"`
}

// nodesApart is the walk planNodes makes, decoding each node apart with its children as JSON: the
// reference TestPlanNodesAnswersWhatDecodingEachNodeApartAnswers holds planNodes to.
func nodesApart(t *testing.T, planJSON json.RawMessage, subplan string, parent int, nodes []planNode) []planNode {
	t.Helper()
	var node apartNode
	if err := json.Unmarshal(planJSON, &node); err != nil {
		t.Fatalf("decode plan node: %v", err)
	}
	if node.ParentRelationship == "SubPlan" {
		subplan = node.SubplanName
		if subplan == "" {
			subplan = node.NodeType
		}
	}
	node.subplan = subplan
	node.parent = parent
	position := len(nodes)
	nodes = append(nodes, node.planNode)
	for _, child := range node.Plans {
		nodes = nodesApart(t, child, subplan, position, nodes)
	}
	return nodes
}

// describeNode is every field of node a failure compares, the index condition as written rather
// than its address.
func describeNode(node planNode) string {
	// fields drops Node's String method, which names the node alone.
	type fields Node
	return fmt.Sprintf("%+v (parent relationship %q, function %q, command %q)", fields(node.asNode()), node.ParentRelationship, node.FunctionName, node.Command)
}

// planNodes decodes a plan whole and answers the nodes, every field of each, its subplan and its
// parent among them, that decoding each node apart answers (nodesApart), on nestedSubplansPlan.
func TestPlanNodesAnswersWhatDecodingEachNodeApartAnswers(t *testing.T) {
	raw, err := os.ReadFile(nestedSubplansPlan)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	plan := OnePlan(t, raw)
	want := nodesApart(t, plan, "", -1, nil)
	deepest := 0
	for at := range want {
		depth := 0
		for above := want[at].parent; above >= 0; above = want[above].parent {
			depth++
		}
		deepest = max(deepest, depth)
	}
	if !slices.ContainsFunc(want, func(node planNode) bool { return node.subplan == "SubPlan 4" }) ||
		!slices.ContainsFunc(want, func(node planNode) bool { return node.subplan == "SubPlan 5" }) || deepest < 5 {
		t.Fatalf("decoded apart, the fixture holds %d nodes, %d levels deep at most; want nodes under SubPlan 4 and SubPlan 5, five levels deep",
			len(want), deepest)
	}
	got := planNodes(t, plan)
	if len(got) != len(want) {
		t.Fatalf("planNodes answers %d nodes; decoded apart, the plan holds %d", len(got), len(want))
	}
	for index := range want {
		if !reflect.DeepEqual(got[index], want[index]) {
			t.Errorf("node %d = %s;\ndecoded apart it is %s", index, describeNode(got[index]), describeNode(want[index]))
		}
	}
}
