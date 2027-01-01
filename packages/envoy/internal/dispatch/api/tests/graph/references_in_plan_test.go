//go:build testhooks

package graph_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func checkReferencesInStatementLeavesTheIssuesOwnNodesOutByAHashedRead(t *testing.T, seed linkedIntoIssue) {
	t.Helper()
	ctx := context.Background()
	in := referencesInStatement(t, ctx, seed)
	nonBlock := ownNonBlockNodes(t, ctx, seed)
	t.Logf("the issue's own nodes that are no block: %d", nonBlock)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the in statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, in, mode, "text"))
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, in, mode, "json"))
		if faults := ownNodesReadFaults(nodes, nonBlock); len(faults) > 0 {
			t.Errorf("under %s the in statement does not leave the issue's own nodes out by one hashed read of the %d own nodes that are no block:\n%s",
				mode, nonBlock, strings.Join(faults, "\n"))
		}
	}
}

func ownNodesReadFaults(nodes []explaintest.Node, nonBlock int64) []string {
	var faults []string
	scans := 0
	for at, node := range nodes {
		for _, filter := range [...]struct{ label, text string }{{"Filter", node.Filter}, {"Join Filter", node.JoinFilter}} {
			if arrayOfOwnNodes.MatchString(filter.text) {
				faults = append(faults, "  "+node.String()+" tests each row against an array of the own nodes: "+filter.label+": "+filter.text)
			}
		}
		if node.CTE != "targets" || node.Alias != ownNodesAlias {
			continue
		}
		scans++
		if node.Loops > 1 {
			faults = append(faults, fmt.Sprintf("  %s (alias %s) runs %.0f times, not once", node.String(), node.Alias, node.Loops))
		}
		if node.Rows > float64(nonBlock) {
			faults = append(faults, fmt.Sprintf("  %s (alias %s) reads %.0f rows of targets, more than the %d own nodes that are no block",
				node.String(), node.Alias, node.Rows, nonBlock))
		}
		for above := node.Parent; above >= 0 && nodes[above].Subplan == node.Subplan; above = nodes[above].Parent {
			if nodes[above].JoinType != "" {
				faults = append(faults, fmt.Sprintf("  %s (join type %s) joins rows with %s (alias %s) at position %d",
					nodes[above].String(), nodes[above].JoinType, node.String(), node.Alias, at))
				break
			}
		}
	}
	if scans == 0 {
		faults = append(faults, "  no node scans targets under the alias "+ownNodesAlias)
	}
	return faults
}

func ownNonBlockNodes(t *testing.T, ctx context.Context, seed linkedIntoIssue) int64 {
	t.Helper()
	var count int64
	if err := seed.served.Pool.QueryRow(ctx, `
		select 1 + (select count(*) from artifacts a where a.issue_key = $1)
		         + (select count(*) from comments c where c.issue_key = $1)
		         + (select count(*) from messages m where m.issue_key = $1)
		         + (select count(*) from asks k where k.issue_key = $1)
	`, seed.key).Scan(&count); err != nil {
		t.Fatalf("count the own nodes of %s that are no block: %v", seed.key, err)
	}
	return count
}

func recordedReads(t *testing.T, ctx context.Context, seed linkedIntoIssue, read func(recorded *explaintest.RecordedTx, who model.Actor)) *explaintest.RecordedTx {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+seed.key+"/references", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	who, ok := api.ServerActingReaderForTest(seed.server, refused, testserver.WithAdmittedCaller(t, seed.server, request))
	if !ok {
		t.Fatalf("resolve the reader of the references request: status=%d body=%s", refused.Code, refused.Body.String())
	}
	who, err := api.ServerGraphReaderForTest(seed.server, request.Context(), who)
	if err != nil {
		t.Fatalf("resolve the viewer of the references request: %v", err)
	}
	tx, err := seed.served.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references read: %v", err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	recorded := &explaintest.RecordedTx{Tx: tx}
	read(recorded, who)
	return recorded
}

func recordedClosure(t *testing.T, ctx context.Context, seed linkedIntoIssue) *explaintest.RecordedTx {
	t.Helper()
	return recordedReads(t, ctx, seed, func(recorded *explaintest.RecordedTx, who model.Actor) {
		if _, err := refs.Closure(ctx, recorded, who, seed.key, text.Origins{}); err != nil {
			t.Fatalf("read the references of %s: %v", seed.key, err)
		}
	})
}

func referencesInStatement(t *testing.T, ctx context.Context, seed linkedIntoIssue) explaintest.Statement {
	t.Helper()
	return recordedClosure(t, ctx, seed).Holding(t, "targets (kind, id)")
}

func indexRead(node explaintest.Node) string {
	if node.IndexCond == "" {
		return node.String()
	}
	return node.String() + ", Index Cond `" + node.IndexCond + "`"
}

const ownNodesAlias = "own_node"

var arrayOfOwnNodes = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
