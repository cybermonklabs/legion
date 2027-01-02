package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	linksIntoOwnBlocks = 160
	linksOutOfTheIssue = 180
)

func TestTheLinkStatementsJoinsKeepTheRowsTheyRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	type step = struct{ what, statement string }
	steps := []step{
		{"create the project", `insert into projects (key, name, default_assignee) values ('JOIN', 'JOIN', 'alice')`},
		{"create the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'JOIN-' || n, 'JOIN', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' from generate_series(1, 101) n`},
		{"create 60 documents of JOIN-1 and one of each other issue", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5('join-' || n)::uuid, 'JOIN-' || greatest(n - 59, 1), 'JOIN', 'd' || n, 'Document ' || n, 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 160) n`},
		{"write their blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select a.id, 'b1', a.ref_key || '#b1', 'paragraph', 'sha', 'Block', 1, now() from artifacts a where a.project_key = 'JOIN'`},
	}
	link := func(kind, prefix string) step {
		return step{"link to 40 of JOIN-1's " + kind + "s", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'b1', a.ref_key || '#b1', '` + kind + `', ` + prefix + ` || '#b1', 'mentions', 1
			from generate_series(1, 40) n join artifacts a on a.id = md5('join-' || n + 60)::uuid`}
	}
	steps = append(steps, link(BlockNodeKind, `'JOIN-1/d' || n`))
	fences := map[string]string{BlockNodeKind: "a.id = d.artifact_id offset 0)"}
	for _, item := range itemKinds {
		tables, err := item.tables()
		if err != nil {
			t.Fatal(err)
		}
		words, changed, value := "body", "changed_revision", "1"
		switch item {
		case ItemAsk:
			words = "question"
		case ItemMessage:
			changed, value = "made_at", "now()"
		}
		steps = append(steps,
			step{"create 60 " + tables.items + " of JOIN-1 and one of each other issue", `
				insert into ` + tables.items + ` (id, issue_key, author, ` + words + `)
				select md5('join-' || n)::uuid, 'JOIN-' || greatest(n - 59, 1), '{"kind":"user","id":"alice"}', 'Item ' || n from generate_series(1, 160) n`},
			step{"write their blocks", `
				insert into ` + tables.blocks + ` (` + tables.item + `, block_id, node_id, position, type, text_sha256, excerpt, ` + changed + `, changed_at)
				select x.id, 'b1', '` + string(item) + `/' || x.id || '#b1', 0, 'paragraph', 'sha', 'Block', ` + value + `, now() from ` + tables.items + ` x`},
			link(item.BlockKind(), `'`+string(item)+`/' || md5('join-' || n)::uuid`))
		fences[item.BlockKind()] = "x.id = b." + tables.item + " offset 0)"
	}
	steps = append(steps,
		step{"link from each comment of JOIN-1", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', x.id, 'issue', 'JOIN-2', 'mentions' from comments x where x.issue_key = 'JOIN-1'`},
		step{"link from 5,000 comments elsewhere", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', md5('elsewhere-' || n)::uuid::text, 'issue', 'JOIN-2', 'mentions' from generate_series(1, 5000) n`},
		step{"link from a block of each document", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select a.id, 'b1', a.ref_key || '#b1', 'issue', 'JOIN-3', 'mentions', 1 from artifacts a where a.project_key = 'JOIN'`},
		step{"link from a block of each ask", `
			insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id, kind)
			select b.ask_id, b.block_id, b.node_id, 'issue', 'JOIN-3', 'mentions' from ask_blocks b`})
	seedInOneTransaction(t, ctx, database.Pool, "links into an issue of many documents and items", steps)
	refstest.CopyTextLinks(t, ctx, database.Pool)
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}

	removed := func(sql, mode string) (float64, string) {
		statement := explaintest.Statement{SQL: sql, Args: closureArgs("JOIN-1", model.Actor{})}
		rows := 0.0
		var joins []string
		for _, node := range explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")) {
			if of := node.RowsRemovedByJoinFilter * node.Loops; of > 0 {
				rows += of
				joins = append(joins, fmt.Sprintf("  %s (join type %s) removes %.0f rows by %s", node.String(), node.JoinType, of, node.JoinFilter))
			}
		}
		return rows, strings.Join(joins, "\n")
	}
	blockLinksRead := func(sql, mode string) float64 {
		statement := explaintest.Statement{SQL: sql, Args: closureArgs("JOIN-1", model.Actor{})}
		nodes := explaintest.Nodes(t, explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json"))
		total := 0.0
		for _, node := range nodes {
			if node.CTE != "block_links" {
				continue
			}
			rows := node.Rows * node.Loops
			if node.Parent >= 0 && nodes[node.Parent].Type == "Materialize" {
				rows = max(rows, nodes[node.Parent].Rows*nodes[node.Parent].Loops)
			}
			total += rows
		}
		return total
	}
	for _, mode := range explaintest.PlanCacheModes {
		rows, joins := removed(linksInQuery(), mode)
		if rows > linksIntoOwnBlocks {
			t.Errorf("under %s, the in statement's joins remove %.0f rows for the %d links into JOIN-1's blocks, more than one a link:\n%s", mode, rows, linksIntoOwnBlocks, joins)
		}
		rows, joins = removed(linksOutQuery(), mode)
		if rows > linksOutOfTheIssue {
			t.Errorf("under %s, the out statement's joins remove %.0f rows for the %d links out of JOIN-1, more than one a link:\n%s", mode, rows, linksOutOfTheIssue, joins)
		}
		if rows := blockLinksRead(linksOutQuery(), mode); rows == 0 || rows > 2*linksOutOfTheIssue {
			t.Errorf("under %s, the out statement reads %.0f rows of the block links for the %d links out of JOIN-1, want each read once to hash it and once to list it", mode, rows, linksOutOfTheIssue)
		}
	}
	const hashed = "from block_links h"
	if !strings.Contains(linksOutQuery(), hashed) {
		t.Fatalf("the out statement holds no %q", hashed)
	}
	if rows := blockLinksRead(strings.Replace(linksOutQuery(), hashed, hashed+" where r.kind is not null", 1), "force_generic_plan"); rows <= 2*linksOutOfTheIssue {
		t.Errorf("control: without the hash the out statement reads %.0f rows of the block links, so the count cannot tell the hash lost", rows)
	}
	for kind, fence := range fences {
		if !strings.Contains(linksInQuery(), fence) {
			t.Fatalf("the in statement's test of a %s holds no %q", kind, fence)
		}
		unfenced := strings.ReplaceAll(linksInQuery(), fence, strings.Replace(fence, " offset 0", "", 1))
		rows, joins := removed(unfenced, "force_generic_plan")
		if rows <= linksIntoOwnBlocks {
			t.Errorf("control: without the fence that reads a %s's owner by its key the joins remove %.0f rows under force_generic_plan, so the count cannot tell that fence lost", kind, rows)
		}
		t.Logf("control: without the fence that reads a %s's owner by its key, under force_generic_plan:\n%s", kind, joins)
	}
}
