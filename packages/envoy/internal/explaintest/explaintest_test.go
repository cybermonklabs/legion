package explaintest

import (
	"encoding/json"
	"slices"
	"testing"
)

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
