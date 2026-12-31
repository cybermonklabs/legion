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

// If this test fails because it is brittle, delete it.
func TestTheReferencesInStatementLeavesTheIssuesOwnNodesOutByAHashedRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedIntoIssue(t, 40, 500)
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

// If this test fails because it is brittle, delete it.
func TestTheReferencesOutStatementLeavesHeldMentionsOutByAnAntiJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	seed := seedLinkedIntoIssue(t, 40, 500)
	if _, err := seed.served.Pool.Exec(ctx, `
		with own_docs as (
			select a.id, a.ref_key, row_number() over (order by a.id) as n
			from artifacts a where a.issue_key = $1
		),
		targets as (
			select a.ref_key, row_number() over (order by a.id) as n
			from artifacts a where a.issue_key is null order by a.id limit 20
		),
		own_blocks as (
			select distinct on (d.artifact_id) d.artifact_id, d.block_id, d.node_id
			from document_blocks d join own_docs o on o.id = d.artifact_id
			order by d.artifact_id, d.block_id
		),
		pairs as (
			select o.id as artifact_id, b.block_id, b.node_id, t.ref_key as to_id
			from own_docs o
			join own_blocks b on b.artifact_id = o.id
			cross join targets t
		),
		written_refs as (
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'artifact', artifact_id::text, 'artifact', to_id, 'mentions' from pairs
			on conflict do nothing
		)
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		select artifact_id, block_id, node_id, 'artifact', to_id, 'mentions', 1 from pairs
		on conflict do nothing
	`, seed.key); err != nil {
		t.Fatalf("seed held mentions on the own documents of %s: %v", seed.key, err)
	}
	if _, err := seed.served.Pool.Exec(ctx, `analyze refs, block_refs`); err != nil {
		t.Fatalf("analyze refs and block_refs: %v", err)
	}
	out := referencesOutStatement(t, ctx, seed)
	for _, mode := range explaintest.PlanCacheModes {
		t.Logf("the out statement's plan under %s:\n%s", mode, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, out, mode, "text"))
		var antiJoins int
		var subplanScans, targetIndexScans []string
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, seed.served.Pool, out, mode, "json"))
		for _, node := range nodes {
			conditions := node.HashCond + " " + node.MergeCond + " " + node.JoinFilter
			if node.JoinType == "Anti" &&
				heldFromKind.MatchString(conditions) && heldFromID.MatchString(conditions) &&
				heldToKind.MatchString(conditions) && heldToID.MatchString(conditions) {
				antiJoins++
			}
			if (node.Relation == "block_refs" || node.Relation == "ask_block_refs") && strings.HasPrefix(node.Subplan, "SubPlan ") {
				subplanScans = append(subplanScans, "  "+node.Subplan+": "+indexRead(node))
			}
			if node.Index == "block_refs_to_source" {
				targetIndexScans = append(targetIndexScans, "  "+node.Subplan+": "+indexRead(node))
			}
		}
		if antiJoins == 0 {
			t.Errorf("under %s the out statement's plan holds no anti-join node whose condition names h.from_kind, h.from_id, h.to_kind and h.to_id (block_links)", mode)
		}
		if len(subplanScans) > 0 {
			t.Errorf("under %s the out statement's plan scans block_refs or ask_block_refs inside a SubPlan:\n%s",
				mode, strings.Join(subplanScans, "\n"))
		}
		if len(targetIndexScans) > 0 {
			t.Errorf("under %s the out statement's plan scans block_refs_to_source:\n%s",
				mode, strings.Join(targetIndexScans, "\n"))
		}
	}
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

func referencesOutStatement(t *testing.T, ctx context.Context, seed linkedIntoIssue) explaintest.Statement {
	t.Helper()
	return recordedClosure(t, ctx, seed).Holding(t, "own (kind, id)")
}

func indexRead(node explaintest.Node) string {
	if node.IndexCond == "" {
		return node.String()
	}
	return node.String() + ", Index Cond `" + node.IndexCond + "`"
}

const ownNodesAlias = "own_node"

var (
	heldFromKind    = regexp.MustCompile(`\bh\.from_kind\b`)
	heldFromID      = regexp.MustCompile(`\bh\.from_id\b`)
	heldToKind      = regexp.MustCompile(`\bh\.to_kind\b`)
	heldToID        = regexp.MustCompile(`\bh\.to_id\b`)
	arrayOfOwnNodes = regexp.MustCompile(`ROW\(.*\) <> ALL \(\(InitPlan \d+\)\.col\d+\)`)
)
