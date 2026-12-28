package refs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var blockTables = []string{"document_blocks", "comment_blocks", "message_blocks", "ask_blocks"}

const targetsScans = 4

var hiddenNodeJoin = regexp.MustCompile(`\bhidden_node(_\d+)?\.`)

// The in statement of the references read (linksInQuery) reads the issue's own content in
// proportion to the links into it, and not to the blocks that content holds. Over three shapes of
// issue (seedReferencesShape) - one whose blocks far outnumber the links into its content
// (blockyShape), one of the shape of the issue with the 2nd most 503s on production (linkedShape),
// and a sparse issue (sparseShape), the shape nearly every read of production reads - under each
// plan-cache mode, its plan holds to three counts:
//
//   - The rows it reads of the four tables of blocks, the rows every scan of them answered and its
//     filter removed over every loop, are at most twice the rows of the five link tables that end
//     at the issue or its own content (linksIntoOwnContent): a link read at a block of an item
//     reads that block, and a link read by a range reads the block it ends at (ownBlock), and
//     nothing reads an own block no link needs.
//   - Each scan of targets reads at most the issue's own nodes that are no block
//     (ownNodesThatAreNoBlock) at each loop, the scans of targets run at most targetsScans loops
//     in all, and no join reads a scan of targets: the statement reads targets to group its keys
//     and to leave the issue's own nodes out of the answer by a hashed NOT IN. A plan that scans
//     the own nodes again for each range read, as a hashed semi-join of each range's links against
//     targets does, fails it, and so does a join of the answer's rows with targets, which an
//     estimate can make test each row against every own node of its kind. On a seeded issue of
//     linkedShape (cmd/dispatch-seed at --scale 0.01), the generic plan of the anti-join over
//     targets the statement held before merged on the kind alone and filtered 20,050,770 pairs,
//     4.6 s of the statement's 6.0 s.
//   - The rows every join's Join Filter removed, over every loop, are at most twice those links:
//     a join keyed on part of what it tests reads each row against every row of the other side
//     that shares that part. The joins of unhiddenKind's test are left out of the count: each
//     reads graph_nodes_hidden, the store's rows of nodes that may be refused, which that test
//     reads whole for a kind by design (its comment says why).
//
// Each statement is the one Closure sends for the reader bob, explained as the planner plans it
// with no setting of its own (explaintest.ExplainBuffered). The route's read runs them under the
// generic plan (api's closureSettings), which explaintest.PlanCacheModes holds beside the plan
// made for the values, so each test reads the plan the route runs on its shape: this one
// blockyShape, and the two below it linkedShape and sparseShape.
//
// seedReferencesShape writes with each row trigger that runs after the row on a table it writes
// off (afterRowTriggerSteps), and turns each back to the mode it held before its commit. Those
// triggers fill the queues, the search's tables, the comment lists' storage (api's
// commentListStorageSQL), issue_resolved and the other tables a write derives, none of which the
// references read or its loaders read. They take about 0.4 ms for each comment written, 0.5 ms for
// each message, 0.9 ms for each ask and 1.5 ms for each issue, and those deferred to the commit
// about 1.5 ms more for each comment, ask and message, 4 ms for each document and 1 ms for each
// issue, which would put the shapes past the case time cap
// (docs/testing/running-tests-with-bazel.md).
func TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireInStatementReadsOnlyWhereLinksEnd(t, blockyShape)
}

// TestTheInStatementReadsTheBlocksOfAnIssueOfThe2ndMost503sOnlyWhereItsLinksEndAt is
// TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt's check on the shape of the issue
// with the 2nd most 503s on production.
func TestTheInStatementReadsTheBlocksOfAnIssueOfThe2ndMost503sOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireInStatementReadsOnlyWhereLinksEnd(t, linkedShape)
}

// TestTheInStatementReadsTheBlocksOfASparseIssueOnlyWhereItsLinksEndAt is
// TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt's check on a sparse issue.
func TestTheInStatementReadsTheBlocksOfASparseIssueOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireInStatementReadsOnlyWhereLinksEnd(t, sparseShape)
}

func requireInStatementReadsOnlyWhereLinksEnd(t *testing.T, shape referencesShape) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
	links := linksIntoOwnContent(t, database.Pool, "SHAPE-1")
	own := ownNodesThatAreNoBlock(t, database.Pool, "SHAPE-1")
	t.Logf("%d rows of the link tables end at SHAPE-1 or its own content, which holds %d nodes that are no block", links, own)
	args := closureArgs("SHAPE-1", model.Actor{Kind: "user", ID: "bob"})
	statement := explaintest.Statement{SQL: ClosureTag + linksInQuery(), Args: args}
	check := func(mode string, nodes []explaintest.Node) {
		blockRows, targetLoops, joinFiltered := 0.0, 0.0, 0.0
		var scans, faults, filtering []string
		for at, node := range nodes {
			if slices.Contains(blockTables, node.Relation) {
				rows := (node.Rows + node.RowsRemovedByFilter) * node.Loops
				blockRows += rows
				scans = append(scans, fmt.Sprintf("  %s, %.0f loops, %.0f rows", node.String(), node.Loops, rows))
			}
			if removed := node.RowsRemovedByJoinFilter * node.Loops; removed > 0 && !hiddenNodeJoin.MatchString(node.JoinFilter) {
				joinFiltered += removed
				filtering = append(filtering, fmt.Sprintf("    %s (join type %s), %.0f rows removed; hash %q, merge %q, filter %q",
					node.String(), node.JoinType, removed, node.HashCond, node.MergeCond, node.JoinFilter))
			}
			if node.Type == "CTE Scan" && node.CTE == "targets" {
				targetLoops += node.Loops
				if read := node.Rows + node.RowsRemovedByFilter; read > float64(own) {
					faults = append(faults, fmt.Sprintf("  %s (alias %s) reads %.0f rows at each of %.0f loops, more than the %d own nodes that are no block",
						node.String(), node.Alias, read, node.Loops, own))
				}
				for above := node.Parent; above >= 0 && nodes[above].Subplan == node.Subplan; above = nodes[above].Parent {
					if nodes[above].JoinType != "" {
						faults = append(faults, fmt.Sprintf("  %s (join type %s) joins rows with targets (alias %s), the issue's own nodes, at position %d",
							nodes[above].String(), nodes[above].JoinType, node.Alias, at))
						break
					}
				}
			}
		}
		if blockRows > 2*float64(links) {
			faults = append(faults, fmt.Sprintf("  it reads %.0f rows of the tables of blocks, more than twice the %d links into the issue and its own content:\n%s",
				blockRows, links, strings.Join(scans, "\n")))
		}
		if targetLoops > targetsScans {
			faults = append(faults, fmt.Sprintf("  it scans targets %.0f times, more than %d", targetLoops, targetsScans))
		}
		if joinFiltered > 2*float64(links) {
			faults = append(faults, fmt.Sprintf("  its joins' filters removed %.0f rows, more than twice the %d links into the issue and its own content:\n%s",
				joinFiltered, links, strings.Join(filtering, "\n")))
		}
		if len(faults) > 0 {
			t.Errorf("under %s the in statement reads the issue's own content otherwise than its links need:\n%s", mode, strings.Join(faults, "\n"))
		} else {
			t.Logf("under %s the in statement read %.0f rows of the tables of blocks for %d links, and scanned targets %.0f times", mode, blockRows, links, targetLoops)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		check(mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")))
	}
}

func ownNodesThatAreNoBlock(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `
		select 1 + (select count(*) from artifacts a where a.issue_key = $1)
		         + (select count(*) from comments c where c.issue_key = $1)
		         + (select count(*) from messages m where m.issue_key = $1)
		         + (select count(*) from asks k where k.issue_key = $1)
	`, key).Scan(&count); err != nil {
		t.Fatalf("count the own nodes of %s that are no block: %v", key, err)
	}
	return count
}
