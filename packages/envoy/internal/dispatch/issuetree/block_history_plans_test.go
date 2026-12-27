package issuetree

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheTreeReadsEachBlockTextThroughTheHistoryKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	documents := refstest.SeedBlockHistory(t, database.Pool)
	document := documents[0]
	refKey, kept := placeSeededTreeBlocks(t, database, document)
	source := NewStoreSource(database.Pool, "BHP-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	positions := []Position{{Kind: "artifact", ID: refKey}}
	statement := explaintest.Statement{SQL: readTreeSource, Args: append(source.arguments(positions), kept+1)}
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	var earlier, earlierWords string
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		if phase.table == refstest.BlockSpansTable {
			refstest.ApplyContract(t, database.Pool)
		}
		answer := seededTreeTexts(t, ctx, source, positions, kept)
		if earlier != "" && answer != earlier {
			t.Errorf("the tree answers otherwise %s than before them:\n%s\nwhere it answered\n%s", phase.name, answer, earlier)
		}
		earlier = answer
		wordsRead, words := seededPlanWords(t, database, refKey, documents[1])
		if earlierWords != "" && words != earlierWords {
			t.Errorf("the Plan's words read otherwise %s than before them:\n%s\nwhere they read\n%s", phase.name, words, earlierWords)
		}
		earlierWords = words
		for _, mode := range explaintest.PlanCacheModes {
			for _, read := range []struct {
				name      string
				statement explaintest.Statement
			}{{"readTreeSource", statement}, {"PlanWords", wordsRead}} {
				subject := fmt.Sprintf("%s %s, under %s,", read.name, phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, read.statement, mode, "json")
				refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
			}
			subject := fmt.Sprintf("a read of the block history by its text %s, under %s,", phase.name, mode)
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
			explaintest.RequireControlFails(t, subject, "the control", "a read through the key from a read of every document's texts", plan,
				func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
		}
	}
}

func placeSeededTreeBlocks(t *testing.T, database *store.Store, document refstest.SeededDocument) (string, int) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the seeded document in a tree: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BHP-1', 'BHP', 1, 'Read the seeded history', 'todo', '{"kind":"user","id":"alice"}', 'U')
	`); err != nil {
		t.Fatalf("create the seeded tree's issue: %v", err)
	}
	var refKey string
	if err := tx.QueryRow(ctx, `update artifacts set issue_key = 'BHP-1' where id = $1::uuid returning ref_key`, document.ID).Scan(&refKey); err != nil {
		t.Fatalf("move the seeded document into the tree's issue: %v", err)
	}
	kept := 0
	for n := 1; n <= refstest.SeededItems; n++ {
		if refstest.SeededDeleted(n) {
			continue
		}
		kept++
		block := refstest.SeededItem(n)
		if _, err := tx.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ($1::uuid, $2, $3, 'requirement', '', 'excerpt', 1, now(), $4)
		`, document.ID, block, refKey+"#"+block, n); err != nil {
			t.Fatalf("place the seeded block %s: %v", block, err)
		}
	}
	if _, err := tx.Exec(ctx, `analyze document_blocks`); err != nil {
		t.Fatalf("analyze the seeded tree's blocks: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded tree: %v", err)
	}
	return refKey, kept
}

func seededTreeTexts(t *testing.T, ctx context.Context, source *StoreSource, positions []Position, kept int) string {
	t.Helper()
	children, err := source.Children(ctx, positions, kept+1)
	if err != nil {
		t.Fatalf("read the seeded document's tree: %v", err)
	}
	var texts []string
	for _, row := range children[0].Rows {
		if !strings.Contains(row.Node.Text, "écrit") {
			t.Errorf("the tree names %s with %q, want the block's latest text", row.Node.ID, row.Node.Text)
		}
		texts = append(texts, row.Node.ID+": "+row.Node.Text)
	}
	if len(texts) != kept {
		t.Fatalf("the tree lists %d blocks of the seeded document, want the %d its last version keeps:\n%s", len(texts), kept, strings.Join(texts, "\n"))
	}
	return strings.Join(texts, "\n")
}

func seededPlanWords(t *testing.T, database *store.Store, refKey string, other refstest.SeededDocument) (explaintest.Statement, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the seeded blocks' words: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var deleted string
	if err := tx.QueryRow(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
		values ($1::uuid, $2, $3 || '#' || $2, 'requirement', '', 'the excerpt of a block with no text', 1, now(), 1)
		returning node_id
	`, other.ID, refstest.SeededItem(8), other.RefKey).Scan(&deleted); err != nil {
		t.Fatalf("place a block whose newest row has no text: %v", err)
	}
	nodes := []displaymodel.IssueTreeNode{{Kind: "block", ID: deleted}}
	for n := 1; n <= refstest.SeededItems; n++ {
		if !refstest.SeededDeleted(n) {
			nodes = append(nodes, displaymodel.IssueTreeNode{Kind: "block", ID: refKey + "#" + refstest.SeededItem(n)})
		}
	}
	recorded := &explaintest.RecordedTx{Tx: tx}
	source := NewStoreSource(recorded, "BHP-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
	if err := source.PlanWords(ctx, nodes); err != nil {
		t.Fatalf("read the seeded blocks' words: %v", err)
	}
	if want := "the excerpt of a block with no text"; nodes[0].Text != want {
		t.Errorf("a block whose newest row has no text reads %q, want its excerpt %q", nodes[0].Text, want)
	}
	words := make([]string, len(nodes))
	for index, node := range nodes {
		if index > 0 && !strings.Contains(node.Text, "écrit") {
			t.Errorf("the kept block %s reads %q, want its latest text", node.ID, node.Text)
		}
		words[index] = node.ID + ": " + node.Text
	}
	return recorded.Holding(t, "coalesce(t.text,d.excerpt)"), strings.Join(words, "\n")
}
