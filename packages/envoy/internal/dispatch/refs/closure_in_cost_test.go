package refs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// blockTables is every table that holds the blocks of a document or of an item.
var blockTables = []string{"document_blocks", "comment_blocks", "message_blocks", "ask_blocks"}

// The in statement of the references read (linksInQuery) reads the blocks of the issue's own
// content only where a link into that content needs one: the block a link read by a range ends at
// (ownBlock), and the block a link out of an item is held at (itemBlockCurrent). Over two shapes
// of issue (seedReferencesShape) - one whose blocks far outnumber the links into its content
// (blockyShape), and one of the shape of the issue with the 2nd most 503s on production
// (linkedShape) - under each plan-cache mode, the rows its plan reads of the four tables of blocks,
// the rows every scan of them answered and its filter removed over every loop, are at most the
// rows of the five link tables that end at the issue or its own content (linksIntoOwnContent). A
// read that holds every block of the issue's content, or that reads a block again for each link
// into another, reads more than that.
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
			t.Logf("%d rows of the link tables end at SHAPE-1 or its own content", links)
			args := closureArgs("SHAPE-1", model.Actor{Kind: "user", ID: "bob"})
			head := explaintest.Statement{SQL: ClosureTag + linksInQuery(), Args: args}
			control := explaintest.Statement{SQL: ClosureTag + refstest.Main2847aebbClosure(t).In, Args: args}
			check := func(tb testing.TB, mode string, nodes []explaintest.Node) {
				tb.Helper()
				read := 0.0
				var scans []string
				for _, node := range nodes {
					if !slices.Contains(blockTables, node.Relation) {
						continue
					}
					rows := (node.Rows + node.RowsRemovedByFilter) * node.Loops
					read += rows
					scans = append(scans, fmt.Sprintf("  %s, %.0f loops, %.0f rows", node.String(), node.Loops, rows))
				}
				if read > float64(links) {
					tb.Errorf("under %s the in statement read %.0f rows of the tables of blocks, more than the %d links into the issue and its own content:\n%s",
						mode, read, links, strings.Join(scans, "\n"))
				} else {
					t.Logf("under %s the in statement read %.0f rows of the tables of blocks for %d links into the issue and its own content", mode, read, links)
				}
			}
			for _, mode := range explaintest.PlanCacheModes {
				check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, head, mode, "json")))
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
				explaintest.RequireControlFails(t, "main 2847aebb's in statement under "+mode, "the control",
					"a read of the blocks the links end at from a read of every block of the issue", plan,
					func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
			}
		})
	}
}
