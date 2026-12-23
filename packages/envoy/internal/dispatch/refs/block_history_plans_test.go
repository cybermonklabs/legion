package refs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The blocks of a seeded document (refstest.SeedBlockHistory) the readers below read: an item
// every version keeps, which versions 1, 3 and 6 write, and an item the last version deletes.
var seededKept, seededDeleted = refstest.SeededItem(3), refstest.SeededItem(8)

// seededReader is who the readers below that answer for a person read for.
var seededReader = model.Actor{Kind: "user", ID: "alice"}

// blockHistoryRead is one reader of this package that reads the block history: its name, and
// read, which calls it over the seeded history through q and answers what it read, written out.
// A reader that reads nothing there answers an error, since a plan of a read that reached no row
// and two equal empty answers would hold nothing.
type blockHistoryRead struct {
	name string
	read func(ctx context.Context, q store.Queryer) (string, error)
}

// blockHistoryReads are the readers of this package whose statements read document_block_history,
// each called over document, a seeded one (refstest.SeedBlockHistory) whose kept item and list
// the store places (placeSeededItem), and DeletedDocumentBlockNames over deleted, another seeded
// one whose delete is marked (markSeededDeleted), since it names blocks of deleted documents
// alone. A reader that answers for a person is called for one, so its statement carries the
// visibility predicate a request's does. loadBlockNodes is called for one block, which it binds as
// itself: for several it binds a pgx exec mode beside its arguments, which is no argument of the
// statement.
func blockHistoryReads(document, deleted refstest.SeededDocument) []blockHistoryRead {
	origins := text.NewOrigins("https://dispatch.example")
	node := func(block string) string { return document.RefKey + "#" + block }
	nothing := errors.New("the reader read nothing of the seeded history")
	return []blockHistoryRead{
		{"BlockTextAt", func(ctx context.Context, q store.Queryer) (string, error) {
			read, err := BlockTextAt(ctx, q, document.ID, seededDeleted, refstest.SeededVersions-1)
			if err != nil {
				return "", err
			}
			if read.Text == nil || read.RemovedVersion != refstest.SeededVersions {
				return "", fmt.Errorf("read %+v, want a text and the deletion at version %d", read, refstest.SeededVersions)
			}
			return fmt.Sprintf("%q, removed at %d, earliest %d", *read.Text, read.RemovedVersion, read.Earliest), nil
		}},
		{"CurrentBlockText", func(ctx context.Context, q store.Queryer) (string, error) {
			current, err := CurrentBlockText(ctx, q, document.ID, seededKept)
			if err == nil && current == "" {
				err = nothing
			}
			return current, err
		}},
		{"RecordedBlockTextAt", func(ctx context.Context, q store.Queryer) (string, error) {
			recorded, err := RecordedBlockTextAt(ctx, q, document.ID, seededKept, 3)
			if err == nil && recorded == "" {
				err = nothing
			}
			return recorded, err
		}},
		{"RemovedBlockNode (blockFirstVersion)", func(ctx context.Context, q store.Queryer) (string, error) {
			removed, err := RemovedBlockNode(ctx, q, model.GraphNode{ID: document.ID}, node(seededDeleted), seededDeleted, refstest.SeededVersions)
			if err != nil {
				return "", err
			}
			if removed.MadeAt == nil || removed.ParentVersion == nil {
				return "", fmt.Errorf("read %+v, want its maker and the last version that held it", removed)
			}
			return fmt.Sprintf("made by %v, last held at %d", removed.MadeBy, *removed.ParentVersion), nil
		}},
		{"loadBlockNodes (blockFirstVersion)", func(ctx context.Context, q store.Queryer) (string, error) {
			nodes := map[[2]string]resolvedNode{}
			if err := loadBlockNodes(ctx, q, seededReader, BlockNodeKind, false, []string{node(seededKept)}, nodes); err != nil {
				return "", err
			}
			loaded, held := nodes[[2]string{BlockNodeKind, node(seededKept)}]
			if !held || loaded.MadeAt == nil {
				return "", fmt.Errorf("loaded %+v, want the block with its maker", nodes)
			}
			return fmt.Sprintf("made by %v", loaded.MadeBy), nil
		}},
		{"recordedBlockTexts", func(ctx context.Context, q store.Queryer) (string, error) {
			recorded, err := recordedBlockTexts(ctx, q, document.ID,
				[]string{seededKept, seededKept, seededDeleted}, []int{1, 3, refstest.SeededVersions})
			if err == nil && len(recorded) != 2 {
				err = fmt.Errorf("read %d texts, want the kept item's at versions 1 and 3 and none of the deletion", len(recorded))
			}
			return written(recorded), err
		}},
		{"blockPrefixCandidates", func(ctx context.Context, q store.Queryer) (string, error) {
			found, err := blockPrefixCandidates(ctx, q, &seededReader, Scope{Document: document.RefKey, Version: refstest.SeededVersions}, "ITEM-00", model.Viewer{All: true}, origins)
			if err == nil && len(found) == 0 {
				err = nothing
			}
			return fmt.Sprintf("%+v", found), err
		}},
		{"blockShortIDCandidates", func(ctx context.Context, q store.Queryer) (string, error) {
			ids := []ShortID{
				{Kind: "block", Scope: Scope{Document: document.RefKey, Version: refstest.SeededVersions}, Prefix: "item-00"},
				{Kind: "block", Scope: Scope{Document: document.RefKey, Version: 2}, Prefix: refstest.SeededList},
			}
			found := map[ShortID][]Candidate{}
			err := blockShortIDCandidates(ctx, q, &seededReader, model.Viewer{All: true}, ids, true, origins, found)
			if err == nil && (len(found[ids[0]]) == 0 || len(found[ids[1]]) != 1) {
				err = fmt.Errorf("read %+v, want the items of the first id and the list of the second", found)
			}
			return fmt.Sprintf("%+v then %+v", found[ids[0]], found[ids[1]]), err
		}},
		{"BlockTexts", func(ctx context.Context, q store.Queryer) (string, error) {
			texts, _, err := BlockTexts(ctx, q, seededReader, []Target{
				{Kind: BlockNodeKind, ID: node(seededKept)}, {Kind: BlockNodeKind, ID: node(refstest.SeededList)},
			})
			if err == nil && len(texts) != 2 {
				err = fmt.Errorf("read %d texts, want the kept item's and the list's", len(texts))
			}
			return written(texts), err
		}},
		{"OutermostContainers", func(ctx context.Context, q store.Queryer) (string, error) {
			block := DocumentBlock{ArtifactID: document.ID, BlockID: seededKept}
			outermost, err := OutermostContainers(ctx, q, []DocumentBlock{block})
			if err != nil {
				return "", err
			}
			container, held := outermost.Of(block)
			if !held {
				return "", nothing
			}
			return container, nil
		}},
		{"OutermostContainerAt", func(ctx context.Context, q store.Queryer) (string, error) {
			container, held, stated, err := OutermostContainerAt(ctx, q, DocumentBlock{ArtifactID: document.ID, BlockID: seededKept}, 2)
			if err == nil && !(held && stated) {
				err = nothing
			}
			return container, err
		}},
		{"DeletedDocumentBlockNames", func(ctx context.Context, q store.Queryer) (string, error) {
			// Pinned at version 3, which writes the kept item, so the last record at or before
			// the pin is a text and the block is named.
			names, err := DeletedDocumentBlockNames(ctx, q, seededReader, []DocumentBlockAddress{
				{Document: deleted.RefKey, Block: seededKept, Pin: 3},
			})
			name, named := names[0]
			if err == nil && (len(names) != 1 || !named || name.DeletedAt == nil || name.DeletedBy == nil) {
				err = fmt.Errorf("named %+v, want the kept item of the deleted document with its mark", names)
			}
			if err != nil {
				return "", err
			}
			// The mark by value: the answer's pointers differ between two reads of one mark.
			return fmt.Sprintf("deleted at %s by %v", name.DeletedAt.UTC().Format(time.RFC3339Nano), *name.DeletedBy), nil
		}},
	}
}

// written is a map's entries in key order, each written out, so two reads of one answer compare
// equal.
func written[K comparable, V any](entries map[K]V) string {
	lines := make([]string, 0, len(entries))
	for key, value := range entries {
		lines = append(lines, fmt.Sprintf("%+v: %q", key, fmt.Sprint(value)))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// holdSeeded is HoldTexts as refstest.Hold takes it, as blocktexttest.Hold is for a test outside
// this package.
func holdSeeded(ids []string, texts []*string) ([]string, []int, []int) {
	spans := HoldTexts(ids, texts)
	heldIn, starts, lengths := make([]string, len(spans)), make([]int, len(spans)), make([]int, len(spans))
	for index, span := range spans {
		heldIn[index], starts[index], lengths[index] = span.HeldIn, span.Start, span.Length
	}
	return heldIn, starts, lengths
}

// seedCurrentBlocks writes the index's current rows of each seeded document, document_blocks, as
// the block index leaves them after the history's last version: the list, and under it each item
// that version kept. They name no node, which placeSeededItem gives the one document it places.
// The test writes them itself, in its own file, since a seed outside a test file that made rows of
// a projected table with no store write beside them would be such a writer (api's
// TestNoProjectionRowIsWrittenWithoutTheStore, docs' TestTheIndexPassesAreStoreWritersAndNoRepairExists).
func seedCurrentBlocks(t *testing.T, database *store.Store, documents []refstest.SeededDocument) {
	t.Helper()
	ctx := context.Background()
	ids, refKeys := make([]string, len(documents)), make([]string, len(documents))
	for index, document := range documents {
		ids[index], refKeys[index] = document.ID, document.RefKey
	}
	var kept []string
	for n := 1; n <= refstest.SeededItems; n++ {
		if !refstest.SeededDeleted(n) {
			kept = append(kept, refstest.SeededItem(n))
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, parent_block_id)
		select d.id::uuid, $3, d.ref_key || '#' || $3, 'bullet_list', 'sha', 'excerpt', $4, now(), null
		from unnest($1::text[], $2::text[]) as d (id, ref_key)
		union all
		select d.id::uuid, i.id, d.ref_key || '#' || i.id, 'paragraph', 'sha', 'excerpt', 1, now(), $3
		from unnest($1::text[], $2::text[]) as d (id, ref_key) cross join unnest($5::text[]) as i (id)
	`, ids, refKeys, refstest.SeededList, refstest.SeededVersions, kept); err != nil {
		t.Fatalf("seed the index's current rows of the seeded documents: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze document_blocks`); err != nil {
		t.Fatalf("analyze the seeded documents' current rows: %v", err)
	}
}

// placeSeededItem states in the store where document's kept item stands, as the block index
// states it of a block it places (planBlockParents): the nodes of the item and of the list, the
// item's part_of the list and the list's part_of the document, dated at the document's first
// version, and the two rows' node columns. The seed writes none of it, since only the store's
// writers write the store, and OutermostContainers and OutermostContainerAt read a block's
// container from it.
func placeSeededItem(t *testing.T, database *store.Store, document refstest.SeededDocument) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the seeded item: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var at time.Time
	if err := tx.QueryRow(ctx, `select created_at from artifact_versions where artifact_id = $1 and number = 1`, document.ID).Scan(&at); err != nil {
		t.Fatalf("read the time of the seeded document's first version: %v", err)
	}
	item, list := document.RefKey+"#"+seededKept, document.RefKey+"#"+refstest.SeededList
	node := func(id string) graphstore.Node {
		return graphstore.Node{
			Kind: BlockNodeKind, ID: id, Supertag: BlockSupertag, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, MadeAt: at, MadeBy: seededReader, SourceEvent: graphstore.NoEvent,
		}
	}
	partOf := func(id, toKind, toID string) graphstore.Tuple {
		return graphstore.Tuple{
			FromKind: BlockNodeKind, FromID: id, Kind: graphstore.TuplePartOf, ToKind: toKind, ToID: toID,
			At: at, Who: seededReader, SourceEvent: graphstore.NoEvent, Asserted: true,
		}
	}
	if err := graphstore.Write(ctx, tx, []graphstore.Node{node(item), node(list)},
		[]graphstore.Tuple{partOf(item, BlockNodeKind, list), partOf(list, "artifact", document.RefKey)}); err != nil {
		t.Fatalf("state where the seeded item stands: %v", err)
	}
	if tag, err := tx.Exec(ctx, `
		update document_blocks set node_kind = $2, node_address = node_id
		where artifact_id = $1 and block_id = any($3)
	`, document.ID, BlockNodeKind, []string{seededKept, refstest.SeededList}); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("name the nodes of the seeded item and its list: %d rows, %v", tag.RowsAffected(), err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit where the seeded item stands: %v", err)
	}
}

// markSeededDeleted marks document deleted, as DELETE /api/v1/artifacts/{id} marks a document
// (artifact_deletions), so DeletedDocumentBlockNames names its blocks.
func markSeededDeleted(t *testing.T, database *store.Store, document refstest.SeededDocument) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, document.ID); err != nil {
		t.Fatalf("mark the seeded document %s deleted: %v", document.RefKey, err)
	}
}

// TestEachBlockHistoryStatementReadsThroughItsKeys holds each statement of this package that reads
// document_block_history to its plan, before the contract migrations and after them: the
// statement the reader itself sends, with the arguments it bound (explaintest.RecordedTx), under
// each plan a prepared statement is held to (explaintest.PlanCacheModes) and the planner's own
// settings, over a history of refstest.SeededDocuments documents, analyzed, which is large enough
// that a read of one document through the key is the cheaper plan and a read of every document's
// rows is not. Before the contract migrations the view reads document_block_texts alone, so each
// plan reads that table through document_block_texts_pkey and no row of document_block_spans;
// after them (refstest.ApplyContract) it reads document_block_spans, a held row's holder
// included, through document_block_spans_pkey (refstest.RequireReadThroughItsKey).
//
// The seeded history is a copied one: its spans hold every key the old table does, with the same
// text and in each version's stored form, which is what lets the contract migrations commit. So
// each reader answers the same in both phases, and the test holds it to that.
//
// The control is a read of the history by its text, which no key serves: the check must fail on
// its plan in both phases, or it could not tell a read through the key from a read of the whole
// history.
func TestEachBlockHistoryStatementReadsThroughItsKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	documents := refstest.SeedBlockHistory(t, database.Pool)
	refstest.RequireSpansConsistent(t, database.Pool, holdSeeded)
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	if t.Failed() {
		t.Fatalf("the seeded history is not one this release's copy leaves, so the contract migrations and the plans after them would say nothing")
	}
	seedCurrentBlocks(t, database, documents)
	placeSeededItem(t, database, documents[0])
	markSeededDeleted(t, database, documents[1])
	reads := blockHistoryReads(documents[0], documents[1])
	keys := explaintest.NewIndexKeys(database.Pool)
	control := explaintest.Statement{SQL: `select count(*) from document_block_history where text like '%écrit%'`}
	answers := map[string]string{}
	for _, phase := range []struct{ name, table string }{
		{"before the contract migrations", refstest.BlockTextsTable},
		{"after the contract migrations", refstest.BlockSpansTable},
	} {
		if phase.table == refstest.BlockSpansTable {
			refstest.ApplyContract(t, database.Pool)
		}
		for _, read := range reads {
			statement, answer := recordedBlockHistoryRead(t, database, read)
			if earlier, answered := answers[read.name]; answered && earlier != answer {
				t.Errorf("%s answers otherwise %s than before them:\n%s\nwhere it answered\n%s", read.name, phase.name, answer, earlier)
			}
			answers[read.name] = answer
			for _, mode := range explaintest.PlanCacheModes {
				subject := fmt.Sprintf("%s %s, under %s,", read.name, phase.name, mode)
				plan := explaintest.ExplainBuffered(t, ctx, database.Pool, statement, mode, "json")
				refstest.RequireReadThroughItsKey(t, keys, plan, phase.table, subject)
			}
		}
		for _, mode := range explaintest.PlanCacheModes {
			subject := fmt.Sprintf("a read of the block history by its text %s, under %s,", phase.name, mode)
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, control, mode, "json")
			explaintest.RequireControlFails(t, subject, "the control", "a read through the key from a read of every document's texts", plan,
				func(tb testing.TB) { refstest.RequireReadThroughItsKey(tb, keys, plan, phase.table, subject) })
		}
	}
}

// recordedBlockHistoryRead runs read in a transaction of its own, which it rolls back, and
// answers the one statement it sent that reads document_block_history, with its arguments, and
// what the reader answered.
func recordedBlockHistoryRead(t *testing.T, database *store.Store, read blockHistoryRead) (explaintest.Statement, string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s: %v", read.name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	recorded := &explaintest.RecordedTx{Tx: tx}
	answer, err := read.read(ctx, recorded)
	if err != nil {
		t.Fatalf("%s over the seeded history: %v", read.name, err)
	}
	return recorded.Holding(t, "document_block_history"), answer
}
