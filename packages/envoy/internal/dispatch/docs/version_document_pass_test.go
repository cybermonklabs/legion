//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const typedPage = "The first paragraph cites dispatch://CORE-2.\n\n- One item\n- Another item cites dispatch://CORE-3.\n\n" +
	"> :::requirement{#answers}\n> The server answers.\n> :::\n"

// typedIn rewords the paragraph, the item of the list or the requirement of the quote in typedPage, by turns.
func typedIn(t *testing.T, turn int, words string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	places := []struct {
		position int
		text     string
	}{
		{0, "The first paragraph cites dispatch://CORE-%d, %s."},
		{2, "Another item cites dispatch://CORE-%d, %s."},
		{3, "The server answers as dispatch://CORE-%d asks, %s."},
	}
	place := places[turn%len(places)]
	return reworded(t, place.position, fmt.Sprintf(place.text, 2+turn%6, words))
}

func (d *batchedDocument) requireOwed(t *testing.T, what string) {
	t.Helper()
	if version := blockIndexAt(t, d.database, d.id); version != nil && *version == d.newest().number {
		t.Fatalf("%s: version %d is indexed already, so nothing here is tested", what, *version)
	}
}

func (d *batchedDocument) oweIndex(t *testing.T) {
	t.Helper()
	if _, err := d.database.Pool.Exec(context.Background(), `update document_block_versions set version = null where artifact_id = $1`, d.id); err != nil {
		t.Fatalf("mark the index as owed: %v", err)
	}
}

func (d *batchedDocument) requireAhead(t *testing.T, what string) {
	t.Helper()
	if contentRowsPastLatestVersion(t, d.database, d.id) == 0 {
		t.Fatalf("%s: no stored edit after version %d changed the text, so nothing here is tested", what, d.newest().number)
	}
}

// indexedWhileTyped indexes the newest version from its page, and then again, from the index as it was before, with
// one tick after typing has put the page ahead of that version.
func (d *batchedDocument) indexedWhileTyped(t *testing.T, what string, typing func()) {
	t.Helper()
	d.requireOwed(t, what)
	keepRows(t, d.database, d.id, "before", indexRows)
	if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
		t.Fatalf("%s: the pass from the page answered indexed=%t (%v)", what, indexed, err)
	}
	keepRows(t, d.database, d.id, "page", indexRows)
	restoreRows(t, d.database, d.id, "before", indexRows)
	typing()
	reconcileBlockIndex(t, d.passing, "")
	d.requireAhead(t, what)
	d.requireIndexed(t, what)
	keepRows(t, d.database, d.id, "edits", indexRows)
	if found := compareIndexes(t, d.database, "edits", "page", true); found != indexEqual {
		t.Errorf("%s: the index from the stored edits is not that from the page: %s", what, found)
	}
}

func TestAPassEndsWhileAPersonTypesWithoutAPause(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "typed", typedPage)
	for turn := range 3 {
		what := fmt.Sprintf("turn %d", turn)
		if !d.edit(t, typedIn(t, turn, "as settled")) {
			t.Fatalf("%s: the settlement wrote no version", what)
		}
		d.indexedWhileTyped(t, what, func() {
			for later := range 3 {
				d.typed(t, typedIn(t, turn+later, fmt.Sprintf("typed on %d", later)))
			}
		})
		d.oweIndex(t)
		d.typed(t, typedIn(t, turn, "and typed once more"))
		reconcileBlockIndex(t, service, "")
		d.requireIndexed(t, what+", owed again")
	}
}

func TestAPassEndsWhileAPersonTypesOnAfterEachPause(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "paused", typedPage)
	for turn := range 4 {
		what := fmt.Sprintf("pause %d", turn)
		d.typed(t, typedIn(t, turn, "typed before the pause"))
		if !d.settled(t) {
			t.Fatalf("%s: the settlement wrote no version", what)
		}
		d.indexedWhileTyped(t, what, func() { d.typed(t, typedIn(t, turn+1, "typed after the pause")) })
	}
}

func TestAPassEndsWhileAPersonTypesBesideAnAgent(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "beside-an-agent", typedPage)
	item := "One item"
	for turn := range 3 {
		what := fmt.Sprintf("the agent's edit %d", turn)
		d.typed(t, typedIn(t, turn, "typed before the agent's edit"))
		next := fmt.Sprintf("One item, edited %d", turn)
		d.oweIndex(t)
		agentEditVersion(t, service, d.id, storedOrderAgent, []model.EditOp{{Op: "replace", Find: item, With: next}})
		item = next
		if !d.look(t) {
			t.Fatalf("%s wrote no version", what)
		}
		d.indexedWhileTyped(t, what, func() { d.typed(t, typedIn(t, turn+1, "typed after the agent's edit")) })
	}
}

func TestAPassEndsWhileAPersonTypesTheFirstLetterBeforeItReadsThePage(t *testing.T) {
	t.Parallel()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "first-letter", typedPage)
	d.edit(t, typedIn(t, 0, "as settled"))
	passing, loads, _, _ := passingService(t, database)
	loads.document = d.id
	d.indexedWhileTyped(t, "with the first letter typed before the read of the page", func() {
		d.watch(passing)
		loads.before = func() {
			loads.before = nil
			d.typed(t, typedIn(t, 1, "typed before the read"))
		}
	})
	if loads.before != nil {
		t.Fatal("the pass did not read the page, so nothing here is tested")
	}
}

func TestAPassBesideAnAgentsEditsReadsNoStoredEdits(t *testing.T) {
	t.Parallel()
	database, _ := batchService(t)
	statements := &statementTracer{}
	deps := testServiceDeps(storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = statements }))
	deps.Settle = time.Hour
	service := newSeamService(t, deps)
	service.blockIndexBound = 1
	d := newBatchedDocument(t, database, service, "agent-alone", typedPage)
	if err := service.warmLiveDocument(context.Background(), d.id); err != nil {
		t.Fatalf("open the page: %v", err)
	}
	agentEditVersion(t, service, d.id, storedOrderAgent, []model.EditOp{{Op: "replace", Find: "One item", With: "One item, edited"}})
	waitForLandedAppends(t, service, d.id)
	d.look(t)
	d.requireOwed(t, "after the agent's edit")
	var pending bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from doc_settlements_pending where artifact_id = $1)`, d.id).Scan(&pending); err != nil || !pending {
		t.Fatalf("a settlement is pending after the agent's edit: %t (%v), want one", pending, err)
	}

	since := statements.mark()
	reconcileBlockIndex(t, service, "")
	d.requireIndexed(t, "beside the agent's edit")
	statements.mu.Lock()
	defer statements.mu.Unlock()
	asked := false
	for _, trip := range statements.trips[since:] {
		for _, statement := range trip.statements {
			switch {
			case strings.Contains(statement.sql, indexedVersionRead):
				asked = true
			case strings.Contains(statement.sql, newestVersionRead):
				t.Errorf("the pass reads the stored edits, though none after the version changed the text:\n%s", statement.sql)
			}
		}
	}
	if !asked {
		t.Fatal("the trace holds no question whether the text changed, so nothing here is tested")
	}
}

func TestAPassWaitsWhereTheStoredEditsDoNotGiveTheVersion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		lose func(t *testing.T, d *batchedDocument)
	}{
		{"folded past the end", func(t *testing.T, d *batchedDocument) {
			t.Helper()
			if folded, err := NewPgVersioned(d.database).Compact(context.Background(), d.id, 1); err != nil || folded == 0 {
				t.Fatalf("fold the edits past the end: %d folded (%v)", folded, err)
			}
		}},
		{"a version of another text", func(t *testing.T, d *batchedDocument) {
			t.Helper()
			respellLatestVersion(t, d.database, d.id, "Another text.\n", pmdoc.RendererVersion)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := batchService(t)
			d := newBatchedDocument(t, database, service, "waits", typedPage)
			if indexed, err := d.run(context.Background(), time.Minute); err != nil || !indexed {
				t.Fatalf("index version %d: %t (%v)", d.newest().number, indexed, err)
			}
			d.edit(t, typedIn(t, 0, "as settled"))
			d.typed(t, typedIn(t, 1, "typed on"))
			d.typed(t, typedIn(t, 2, "typed on"))
			test.lose(t, d)
			passing, _, _, logs := passingService(t, database)
			d.watch(passing)
			keepRows(t, database, d.id, "before", indexRows)
			reconcileBlockIndex(t, passing, "")
			d.requireOwed(t, "after the tick")
			keepRows(t, database, d.id, "after", indexRows)
			if found := compareIndexes(t, database, "after", "before", true); found != indexEqual || d.batches != 1 {
				t.Errorf("a pass that waits wrote %d batches: %s", d.batches-1, found)
			}
			if line := linesHolding(logs.String(), "waits for the first pause"); !strings.Contains(line, d.id) || !strings.Contains(line, "owed_since") {
				t.Errorf("the log does not name the document and the time since when its index is owed: %s", logs.String())
			}

			if !d.settled(t) {
				t.Fatal("the pause wrote no version")
			}
			reconcileBlockIndex(t, passing, "")
			d.requireIndexed(t, "after the pause")
		})
	}
}

func TestAnIndexOwedAfterAnUndoneEditIsMadeFromThePage(t *testing.T) {
	t.Parallel()
	undone := func(t *testing.T, d *batchedDocument) {
		t.Helper()
		d.typed(t, reworded(t, 1, "One item, typed"))
		d.typed(t, reworded(t, 1, "One item"))
		if d.settled(t) {
			t.Fatal("the undone edit left a new version, so nothing here is tested")
		}
		if folded, err := NewPgVersioned(d.database).Compact(context.Background(), d.id, 1); err != nil || folded == 0 {
			t.Fatalf("fold the edits past the end: %d folded (%v)", folded, err)
		}
	}
	for _, test := range []struct {
		name   string
		change func(t *testing.T, d *batchedDocument)
		closed bool
	}{
		{name: "with the page open", change: undone},
		{name: "with the page closed", change: undone, closed: true},
		{name: "after a rebuild that wrote no version", change: func(t *testing.T, d *batchedDocument) {
			t.Helper()
			if err := d.writer.Evict(context.Background(), d.id); err != nil {
				t.Fatalf("close the page: %v", err)
			}
			corruptStoredHistory(t, d.database, d.id)
			if err := joinedWrite(d.writer, func(ctx context.Context) error {
				_, _, err := d.writer.RebuildDocument(ctx, d.id, nil, storedOrderBob, nil)
				return err
			}); err != nil {
				t.Fatalf("rebuild the document: %v", err)
			}
			if after := savedVersion(t, d.database, d.id); after != d.newest().number {
				t.Fatalf("the rebuild wrote version %d, so nothing here is tested", after)
			}
		}, closed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := batchService(t)
			d := newBatchedDocument(t, database, service, "undone", typedPage)
			d.edit(t, typedIn(t, 0, "as settled"))
			test.change(t, d)
			d.requireAhead(t, "after the edits")
			requireNoVersionDocument(t, service, d.id, "with the end of the version gone")
			d.oweIndex(t)
			settle(t, database, d.id)
			if test.closed {
				passing, _, _, _ := passingService(t, database)
				d.watch(passing)
			}
			reconcileBlockIndex(t, d.passing, "")
			d.requireIndexed(t, "after one tick")
		})
	}
}

const latePassage = "A late paragraph"

// commentOnLateParagraph types a paragraph that has no id yet, and takes the version that a comment on it stores.
func (d *batchedDocument) commentOnLateParagraph(t *testing.T) {
	t.Helper()
	added := appended(t, latePassage+" cites dispatch://CORE-4.\n")
	d.typed(t, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = added(tree)
		removeBlockIDs(tree.Children[len(tree.Children)-1])
		return tree
	})
	mark := MarkSpec{Kind: MarkComment, ID: "comment-late", By: storedOrderBob}
	if err := joinedWrite(d.writer, func(ctx context.Context) error {
		if _, err := d.writer.MarkQuote(ctx, d.id, mark, latePassage, nil); err != nil {
			return err
		}
		_, err := d.writer.SnapshotVersion(ctx, d.id, storedOrderBob)
		return err
	}); err != nil {
		t.Fatalf("comment on the late paragraph: %v", err)
	}
	waitForLandedAppends(t, d.writer, d.id)
	if !d.look(t) {
		t.Fatal("the comment stored no version")
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, d.writer, d.id)); repairs != 1 {
		t.Fatalf("%d blocks of the page have no id, want the late paragraph alone", repairs)
	}
}

func (d *batchedDocument) settledIDs(t *testing.T) {
	t.Helper()
	if d.settled(t) {
		t.Fatal("the settlement that gave the paragraph its id wrote a version, so nothing here is tested")
	}
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, d.writer, d.id)); repairs != 0 {
		t.Fatalf("the settlement left %d blocks with no id", repairs)
	}
}

func (d *batchedDocument) requireLateParagraph(t *testing.T, what string, want bool) {
	t.Helper()
	var held bool
	if err := d.database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from document_blocks where artifact_id = $1 and excerpt like $2 || '%')
	`, d.id, latePassage).Scan(&held); err != nil {
		t.Fatalf("read the row of the late paragraph: %v", err)
	}
	if held != want {
		t.Fatalf("%s: the index holds the late paragraph: %t, want %t", what, held, want)
	}
}

func TestAPassFromTheStoredEditsKeepsABlockThatGotItsIdLater(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) *batchedDocument {
		t.Helper()
		database, service := batchService(t)
		d := newBatchedDocument(t, database, service, "late", typedPage)
		d.commentOnLateParagraph(t)
		return d
	}

	t.Run("the id comes before the next text", func(t *testing.T) {
		t.Parallel()
		d := start(t)
		d.settledIDs(t)
		d.oweIndex(t)
		reconcileBlockIndex(t, d.writer, "")
		d.requireIndexed(t, "from the page")
		d.requireLateParagraph(t, "from the page", true)
		d.oweIndex(t)
		d.typed(t, typedIn(t, 0, "typed on"))
		reconcileBlockIndex(t, d.writer, "")
		d.requireAhead(t, "from the stored edits")
		d.requireIndexed(t, "from the stored edits")
		d.requireLateParagraph(t, "from the stored edits", true)
	})

	t.Run("an edit and its undo come before the id", func(t *testing.T) {
		t.Parallel()
		d := start(t)
		reconcileBlockIndex(t, d.writer, "")
		d.requireIndexed(t, "with no id for the late paragraph")
		d.requireLateParagraph(t, "with no id for it", false)
		d.typed(t, reworded(t, 1, "One item, typed"))
		d.typed(t, reworded(t, 1, "One item"))
		d.settledIDs(t)
		d.oweIndex(t)
		reconcileBlockIndex(t, d.writer, "")
		d.requireIndexed(t, "from the page")
		d.requireLateParagraph(t, "from the page", true)
		d.oweIndex(t)
		d.typed(t, typedIn(t, 0, "typed on"))
		passing, _, _, logs := passingService(t, d.database)
		reconcileBlockIndex(t, passing, "")
		d.requireOwed(t, "with no id at the end")
		d.requireLateParagraph(t, "with no id at the end", true)
		if line := linesHolding(logs.String(), "waits for the first pause"); !strings.Contains(line, d.id) {
			t.Errorf("the log does not name the document that waits: %s", logs.String())
		}
	})

	t.Run("the next text comes before the id", func(t *testing.T) {
		t.Parallel()
		d := start(t)
		if _, err := d.database.Pool.Exec(context.Background(),
			`delete from document_indexed_versions where artifact_id = $1 and version = $2`, d.id, d.newest().number); err != nil {
			t.Fatalf("drop the record of the version's index: %v", err)
		}
		d.oweIndex(t)
		d.typed(t, typedIn(t, 0, "typed on"))
		reconcileBlockIndex(t, d.writer, "")
		d.requireAhead(t, "from the stored edits")
		d.requireIndexed(t, "from the stored edits")
		d.requireLateParagraph(t, "from the stored edits", false)
	})
}
