package graphcensus

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const censusNodeSideBlocks = 300

type planJoin struct {
	NodeType string     `json:"Node Type"`
	JoinType string     `json:"Join Type"`
	Plans    []planJoin `json:"Plans"`
}

func (n planJoin) antiJoins(found []string) []string {
	if strings.Contains(n.JoinType, "Anti") {
		found = append(found, strings.TrimSuffix(n.NodeType, " Join")+" "+n.JoinType+" Join")
	}
	for _, child := range n.Plans {
		found = child.antiJoins(found)
	}
	return found
}

func TestTheCensusNodeSideReadsItsRowsOnceWhateverTheStatistics(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	document := seedPreStoreDocument(t, database)
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		select $1::uuid, 'b' || n, $2 || '#b' || n, 'paragraph', '', 'Block b' || n || '.', 1, now()
		from generate_series(1, $3::int) n
	`, document.artifactID, document.refKey, censusNodeSideBlocks); err != nil {
		t.Fatalf("write the %d blocks of the document: %v", censusNodeSideBlocks, err)
	}
	tables := []string{"graph_nodes", "graph_tuples", "document_blocks", "block_refs", "artifacts"}
	for _, table := range tables {
		if _, err := database.Pool.Exec(ctx, `alter table `+table+` set (autovacuum_enabled = false)`); err != nil {
			t.Fatalf("turn autovacuum off on %s: %v", table, err)
		}
	}
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, `analyze `+strings.Join(tables, ", ")); err != nil {
		t.Fatalf("analyze the tables the census reads before any block has a node: %v", err)
	}
	if _, err := Backfill(ctx, database, io.Discard); err != nil {
		t.Fatalf("backfill: %v", err)
	}

	var named, nodes int
	var nullFraction float64
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from document_blocks where node_kind = $1),
		       (select count(*) from graph_nodes where kind = $1),
		       coalesce((select null_frac from pg_stats
		        where schemaname = current_schema() and tablename = 'document_blocks' and attname = 'node_kind'), -1)
	`, refs.BlockNodeKind).Scan(&named, &nodes, &nullFraction); err != nil {
		t.Fatalf("read the state the census plan is read in: %v", err)
	}
	if named != censusNodeSideBlocks || nodes != censusNodeSideBlocks || nullFraction != 1 {
		t.Fatalf("after the backfill %d rows name a block node, %d block nodes exist and the statistics of document_blocks.node_kind hold a null fraction of %v; want %d, %d and 1, so this test would read the plans under other statistics than the ones it holds the statement to",
			named, nodes, nullFraction, censusNodeSideBlocks, censusNodeSideBlocks)
	}

	var held projection
	for _, candidate := range projections {
		if candidate.name == "block" {
			held = candidate
		}
	}
	if held.name == "" {
		t.Fatalf("the census holds no block kind")
	}
	statement := explaintest.Statement{SQL: `select count(*) from (` + nodeDifferences(held) + `) nodes_found`}
	for _, mode := range explaintest.PlanCacheModes {
		plan := explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "json")
		var root planJoin
		if err := json.Unmarshal(plan, &root); err != nil {
			t.Fatalf("decode the plan under %s: %v", mode, err)
		}
		faults := root.antiJoins(nil)
		var reads []string
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "document_blocks" {
				continue
			}
			reads = append(reads, fmt.Sprintf("%s ran %.0f times", node, node.Loops))
			if node.Loops != 1 {
				faults = append(faults, fmt.Sprintf("%s ran %.0f times, want once", node, node.Loops))
			}
		}
		if len(reads) != 1 {
			faults = append(faults, fmt.Sprintf("the plan scans document_blocks %d times, want once:\n  %s", len(reads), strings.Join(reads, "\n  ")))
		}
		if len(faults) > 0 {
			t.Errorf("the census's block node side under %s reads its rows more than once:\n  %s\nplan:\n%s",
				mode, strings.Join(faults, "\n  "), explaintest.ExplainAfter(t, ctx, database.Pool, nil, statement, mode, "text"))
			continue
		}
		t.Logf("the census's block node side under %s holds no anti join and reads document_blocks as follows:\n  %s", mode, strings.Join(reads, "\n  "))
	}
}
