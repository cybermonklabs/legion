package refs

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var blockTables = []string{"document_blocks", "comment_blocks", "message_blocks", "ask_blocks"}

const targetsScans = 4

var hiddenNodeJoin = regexp.MustCompile(`\bhidden_node(_\d+)?\.`)

func TestTheInStatementReadsAnIssueOfManyBlocksOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireBlocksReadWhereLinksEnd(t, blockyShape)
}

func TestTheInStatementReadsAHeavilyLinkedIssueOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireBlocksReadWhereLinksEnd(t, linkedShape)
}

func TestTheInStatementReadsASparseIssueOnlyWhereItsLinksEndAt(t *testing.T) {
	t.Parallel()
	requireBlocksReadWhereLinksEnd(t, sparseShape)
}

func requireBlocksReadWhereLinksEnd(t *testing.T, shape referencesShape) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	seedReferencesShape(t, database.Pool, "SHAPE-1", 1, shape)
	links := linksIntoOwnContent(t, database.Pool, "SHAPE-1")
	own := ownNodesThatAreNoBlock(t, database.Pool, "SHAPE-1")
	t.Logf("%d rows of the link tables end at SHAPE-1 or its own content, which holds %d nodes that are no block", links, own)
	args := closureArgs("SHAPE-1", model.Actor{Kind: "user", ID: "bob"})
	head := explaintest.Statement{SQL: ClosureTag + linksInQuery(), Args: args}
	control := explaintest.Statement{SQL: ClosureTag + refstest.MainC38ec898Closure(t).In, Args: args}
	check := func(tb testing.TB, mode string, nodes []explaintest.Node) {
		tb.Helper()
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
			tb.Errorf("under %s the in statement reads the issue's own content otherwise than its links need:\n%s", mode, strings.Join(faults, "\n"))
		} else {
			t.Logf("under %s the in statement read %.0f rows of the tables of blocks for %d links, and scanned targets %.0f times", mode, blockRows, links, targetLoops)
		}
	}
	for _, mode := range explaintest.PlanCacheModes {
		check(t, mode, explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, head, mode, "json")))
		plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
		explaintest.RequireControlFails(t, "main c38ec898's in statement under "+mode, "the control",
			"a read of the own content the links need from a read of all of it", plan,
			func(tb testing.TB) { check(tb, mode, explaintest.Nodes(t, plan)) })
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
