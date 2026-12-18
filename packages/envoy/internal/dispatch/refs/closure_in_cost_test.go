package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// blockTables is every table that holds the blocks of a document or of an item.
var blockTables = []string{"document_blocks", "comment_blocks", "message_blocks", "ask_blocks"}

// targetsScans is the most scans of the in statement's targets a plan may hold: the read of the
// issue's own non-block nodes for keys, and the anti-join that leaves them out of the answer.
const targetsScans = 4

// The in statement of the references read (linksInQuery) reads the issue's own content in
// proportion to the links into it, and not to the blocks that content holds. Over two shapes of
// issue (seedReferencesShape) - one whose blocks far outnumber the links into its content
// (blockyShape), and one of the shape of the issue with the 2nd most 503s on production
// (linkedShape) - under each plan-cache mode, its plan holds to two counts:
//
//   - The rows it reads of the four tables of blocks, the rows every scan of them answered and its
//     filter removed over every loop, are at most twice the rows of the five link tables that end
//     at the issue or its own content (linksIntoOwnContent): a link read at a block of an item
//     reads that block, and a link read by a range reads the block it ends at (ownBlock), and
//     nothing reads an own block no link needs.
//   - Each scan of targets reads at most the issue's own nodes that are no block
//     (ownNodesThatAreNoBlock) at each loop, and the scans of targets run at most targetsScans
//     loops in all: a plan that scans the own nodes again for each range read, as a hashed
//     semi-join of each range's links against targets does, fails it.
//
// Each statement is the one Closure sends for the reader bob, explained as the planner plans it
// with no setting of its own (explaintest.ExplainBuffered).
//
// Negative control: main 2847aebb's in statement (refstest.Main2847aebbClosure), whose targets
// hold every current block of the issue's documents and items, fails the check under each mode.
func TestTheInStatementReadsTheIssuesBlocksOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	for _, shape := range []referencesShape{blockyShape, linkedShape} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
			links := linksIntoOwnContent(t, database.Pool, "SHAPE-1")
			own := ownNodesThatAreNoBlock(t, database.Pool, "SHAPE-1")
			t.Logf("%d rows of the link tables end at SHAPE-1 or its own content, which holds %d nodes that are no block", links, own)
			args := closureArgs("SHAPE-1", model.Actor{Kind: "user", ID: "bob"})
			head := explaintest.Statement{SQL: ClosureTag + linksInQuery(), Args: args}
			control := explaintest.Statement{SQL: ClosureTag + refstest.Main2847aebbClosure(t).In, Args: args}
			check := func(tb testing.TB, mode string, nodes []explaintest.Node) {
				tb.Helper()
				blockRows, targetLoops := 0.0, 0.0
				var scans, faults []string
				for _, node := range nodes {
					if slices.Contains(blockTables, node.Relation) {
						rows := (node.Rows + node.RowsRemovedByFilter) * node.Loops
						blockRows += rows
						scans = append(scans, fmt.Sprintf("  %s, %.0f loops, %.0f rows", node.String(), node.Loops, rows))
					}
					if node.Type == "CTE Scan" && node.CTE == "targets" {
						targetLoops += node.Loops
						if read := node.Rows + node.RowsRemovedByFilter; read > float64(own) {
							faults = append(faults, fmt.Sprintf("  %s (alias %s) reads %.0f rows at each of %.0f loops, more than the %d own nodes that are no block",
								node.String(), node.Alias, read, node.Loops, own))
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
				if len(faults) > 0 {
					tb.Errorf("under %s the in statement reads the issue's own content otherwise than its links need:\n%s", mode, strings.Join(faults, "\n"))
				} else {
					t.Logf("under %s the in statement read %.0f rows of the tables of blocks for %d links, and scanned targets %.0f times", mode, blockRows, links, targetLoops)
				}
			}
			for _, mode := range explaintest.PlanCacheModes {
				check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, head, mode, "json")))
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
				explaintest.RequireControlFails(t, "main 2847aebb's in statement under "+mode, "the control",
					"a read of the own content the links need from a read of all of it", plan,
					func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
			}
		})
	}
}

// ownNodesThatAreNoBlock is how many nodes of the issue key's own content are no block: the issue,
// and its documents, comments, messages and asks.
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
