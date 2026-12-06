package decisionread

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/testparallel"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

// TestEachBlockHistoryStatementReadsThroughItsKeys holds nodesRead's history reads to their
// primary key under both prepared-plan modes, before and after the contract migrations.
// It reads a kept and a deleted block of the seeded document, including each version's time,
// and requires the same nonempty histories in both phases. A text-only read is the control.
func TestEachBlockHistoryStatementReadsThroughItsKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	documents := refstest.SeedBlockHistory(t, database.Pool)
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	if t.Failed() {
		t.Fatal("the seeded history is not one the contract migrations can preserve")
	}
	document := documents[0]
	blocks := []string{refstest.SeededItem(3), refstest.SeededItem(8)}
	who := model.Actor{Kind: "user", ID: "alice"}
	var nodes []graphstore.Node
	var ids []string
	for _, block := range blocks {
		id := document.RefKey + "#" + block
		ids = append(ids, id)
		nodes = append(nodes, graphstore.Node{
			Kind: refs.BlockNodeKind, ID: id, Supertag: refs.DecisionSupertag,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "BHP",
			MadeAt: time.Now(), MadeBy: who, SourceEvent: graphstore.NoEvent,
		})
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the seeded block nodes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphstore.Write(ctx, tx, nodes, nil); err != nil {
		t.Fatalf("place the seeded block nodes: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded block nodes: %v", err)
	}
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	var before string
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		t.Run(phase.name, func(t *testing.T) {
			if phase.table == refstest.BlockSpansTable {
				refstest.ApplyContract(t, database.Pool)
			}
			statement, answer := seededNodeHistories(t, database, who, ids, blocks)
			if before != "" && answer != before {
				t.Errorf("nodesRead answers otherwise after the contract migrations:\n%s\nbefore:\n%s", answer, before)
			}
			before = answer
			for _, mode := range explaintest.PlanCacheModes {
				subject := fmt.Sprintf("nodesRead %s, under %s,", phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
				plan = explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
				explaintest.RequireControlFails(t, subject, "a read by text", "a keyed history read from a full scan", plan,
					func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
			}
		})
	}
}

// seededNodeHistories runs the production reader and records the very statement it sends.
func seededNodeHistories(t *testing.T, database *store.Store, who model.Actor, ids, blocks []string) (explaintest.Statement, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the seeded block nodes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	held, err := readNodes(ctx, recorded, who, []string{refs.BlockNodeKind, refs.BlockNodeKind}, ids)
	if err != nil {
		t.Fatalf("read the seeded block nodes: %v", err)
	}
	if len(held) != len(ids) {
		t.Fatalf("read %d seeded block nodes, want %d", len(held), len(ids))
	}
	var histories [][]storedText
	for index, block := range blocks {
		node := held[index]
		if node.blockID != block || len(node.texts) != 3 || node.texts[0].Version != refstest.SeededVersions {
			t.Fatalf("read block %q with texts %+v, want %s's three stored versions newest first", node.blockID, node.texts, block)
		}
		for at, text := range node.texts {
			if text.At == nil || at > 0 && text.Version >= node.texts[at-1].Version {
				t.Fatalf("block %s's history lacks a version time or is not newest first: %+v", block, node.texts)
			}
		}
		latest := node.texts[0].Text
		if index == 0 {
			want := "Item 3 of history-001, as version 6 écrit it."
			if latest == nil || *latest != want {
				t.Fatalf("the kept block's latest text is %v, want %q", latest, want)
			}
		} else if latest != nil || node.texts[1].Text == nil {
			t.Fatalf("the deleted block's history lost its deletion or earlier text: %+v", node.texts)
		}
		histories = append(histories, node.texts)
	}
	body, err := json.Marshal(histories)
	if err != nil {
		t.Fatalf("write the seeded block histories: %v", err)
	}
	return recorded.Holding(t, "document_indexed_versions"), string(body)
}
