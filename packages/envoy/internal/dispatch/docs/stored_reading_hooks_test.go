//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closedDocument struct {
	service    *Service
	logs       *storetest.LockedLog
	id         string
	forgets    bool
	justOpened bool
	opened     func(startsFromAReading bool)
	beforeLock func()
}

type storedReadingRow struct {
	through, generation int64
	reading             pmdoc.ReadingRecord
}

var closedDocumentWriter = model.Actor{Kind: "user", ID: "alice"}

type closedAnswer struct {
	outcome, text, version string
	excused                int
}

func newClosedService(t *testing.T) (*Service, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	return newPreloadServiceOn(t, database, NewPgVersioned(database), logger), logs
}

func newClosedDocument(t *testing.T, markdown string) closedDocument {
	t.Helper()
	service, logs := newClosedService(t)
	document := closedDocument{service: service, logs: logs, id: createDocument(t, service.store, "# First")}
	document.seed(t, markdown)
	return document
}

func (d closedDocument) seed(t *testing.T, markdown string) {
	t.Helper()
	if err := d.upload(t, func(ctx context.Context) (Stored, error) {
		return d.service.SeedText(ctx, d.id, markdown, closedDocumentWriter)
	}); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
}

func (d closedDocument) uploadOver(t *testing.T, markdown string) {
	t.Helper()
	if err := d.upload(t, func(ctx context.Context) (Stored, error) {
		guard, err := replacementPrecondition(ctx, d.service, d.id)
		if err != nil {
			return Stored{}, err
		}
		return d.service.ReplaceText(ctx, d.id, markdown, closedDocumentWriter, guard)
	}); err != nil {
		t.Fatalf("upload the document's text: %v", err)
	}
}

func (d closedDocument) upload(t *testing.T, write func(context.Context) (Stored, error)) error {
	t.Helper()
	err := joinedWrite(d.service, func(ctx context.Context) error {
		stored, err := write(ctx)
		if err != nil {
			return err
		}
		_, err = ledgerFrom(ctx).QueueVersion(ctx, d.id, stored, []model.Actor{closedDocumentWriter}, nil)
		return err
	})
	closeDocumentRoom(t, d.service, d.id)
	return err
}

func (d closedDocument) edit(t *testing.T, ops ...model.EditOp) (EditOutcome, error) {
	t.Helper()
	if d.service.srv.GetDoc(d.id) != nil {
		t.Fatal("a room holds the document, so its edit takes no stored reading")
	}
	if d.forgets {
		d.exec(t, `delete from document_version_totals where artifact_id = $1`)
	}
	if d.justOpened {
		defer closeDocumentRoom(t, d.service, d.id)
		if starts := d.open(t); d.opened != nil {
			d.opened(starts)
		}
	}
	loaded, err := loadEdit(context.Background(), d.service, d.id)
	if err != nil {
		t.Fatalf("read the document before the lock: %v", err)
	}
	if d.beforeLock != nil {
		d.beforeLock()
	}
	outcome, _, err := applyLoadedEdit(d.service, loaded, d.id, ops, nil, func() {})
	return outcome, err
}

func (d closedDocument) open(t *testing.T) (startsFromAReading bool) {
	t.Helper()
	if err := d.service.warmLiveDocument(t.Context(), d.id); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	live := d.service.srv.GetDoc(d.id)
	live.View(func(*crdt.ApplyView) {
		startsFromAReading = d.service.renderingOf(live).withSettledReading().layout.Reading().Known()
	})
	return startsFromAReading
}

func (d closedDocument) replace(t *testing.T, find, with string) {
	t.Helper()
	if outcome, err := d.edit(t, model.EditOp{Op: "replace", Find: find, With: with}); err != nil || !outcome.Changed {
		t.Fatalf("the edit of %q answered %+v, %v", find, outcome, err)
	}
}

func (d closedDocument) answer(t *testing.T, ops ...model.EditOp) (answer closedAnswer, changed bool) {
	t.Helper()
	excused := d.excused()
	outcome, err := d.edit(t, ops...)
	return d.answered(t, excused, outcome, err), err == nil && outcome.Changed
}

func (d closedDocument) excused() int {
	return strings.Count(d.logs.Lines(excusedBlockMessage), excusedBlockMessage)
}

func (d closedDocument) answered(t *testing.T, excused int, outcome EditOutcome, err error) closedAnswer {
	t.Helper()
	return closedAnswer{
		outcome: strings.ReplaceAll(fmt.Sprintf("applied %d, changed %t, unchanged %v, token %s, asks %+v, written %q, unguarded %+v: %v", outcome.Applied,
			outcome.Changed, outcome.Unchanged, outcome.Token, outcome.AddedAskBlocks, outcome.Written, outcome.UnguardedBlocks, err), d.id, "the document"),
		text: d.text(t), version: latestVersionMarkdown(t, d.service, d.id),
		excused: d.excused() - excused,
	}
}

func (d closedDocument) browserChanges(t *testing.T, change func(*pmdoc.Node)) {
	t.Helper()
	tree := persistedProofTree(t, d.service.store, d.id)
	change(tree)
	if err := AppendStoredChangeForTest(context.Background(), d.service.store, d.id, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		return pmdoc.Update(txn, fragment, tree)
	}); err != nil {
		t.Fatalf("store a browser's change: %v", err)
	}
}

func (d closedDocument) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := d.service.store.Pool.Exec(context.Background(), statement, append([]any{d.id}, args...)...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (d closedDocument) text(t *testing.T) string {
	t.Helper()
	text, err := documentMarkdown(persistedProofTree(t, d.service.store, d.id))
	if err != nil {
		t.Fatalf("render the stored document: %v", err)
	}
	return text
}

func (d closedDocument) reading(t *testing.T) (stored storedReadingRow, held bool) {
	t.Helper()
	err := d.service.store.Pool.QueryRow(context.Background(), `
		select doc_update_version, history_generation, text_sha256, schema_digest, renderer_version, elements, nodes, cells
		from document_version_totals
		where artifact_id = $1 and doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
	`, d.id).Scan(&stored.through, &stored.generation, &stored.reading.TextSHA256, &stored.reading.SchemaDigest, &stored.reading.RendererVersion,
		&stored.reading.Elements, &stored.reading.Nodes, &stored.reading.Cells)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedReadingRow{}, false
	}
	if err != nil {
		t.Fatalf("read the document's stored reading: %v", err)
	}
	return stored, true
}

func (d closedDocument) wholeReading(t *testing.T) (whole storedReadingRow, known bool) {
	t.Helper()
	tree := persistedProofTree(t, d.service.store, d.id)
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render the stored document: %v", err)
	}
	verdict, err := pmdoc.RefuseMisreadStored(nil, "", tree, markdown, nil)
	if err != nil {
		t.Fatalf("read the whole text back: %v", err)
	}
	if err := d.service.store.Pool.QueryRow(context.Background(), `select max(version), `+historyGenerationSQL+` from doc_updates where artifact_id = $1`,
		d.id).Scan(&whole.through, &whole.generation); err != nil {
		t.Fatalf("read the end of the history: %v", err)
	}
	whole.reading, known = layout.WithReading(verdict.Reading).ReadingRecord(markdown)
	return whole, known
}

func (d closedDocument) requireWholeReading(t *testing.T, name string) {
	t.Helper()
	got, held := d.reading(t)
	want, known := d.wholeReading(t)
	if !held || !known || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the document has the stored reading %+v (%t), want the one of the whole text at the end of the history, %+v (%t)", name, got, held, want, known)
	}
}

func TestAnUploadOverAHeadingThatAPageNamedStoresTheReadingOfItsText(t *testing.T) {
	t.Parallel()
	document := newClosedDocument(t, "# Plan\n\nText.\n")
	document.browserChanges(t, func(tree *pmdoc.Node) { setHeadingID("a-heading")(tree) })

	document.uploadOver(t, "# Plan\n\nText, changed.\n")

	if heading, _ := persistedProofTree(t, document.service.store, document.id).Children[0].Attrs.Core.(pmdoc.HeadingAttrs); heading.ID != pmdoc.Some("a-heading") {
		t.Errorf("the heading holds %+v after the upload, want the id that the page gave it", heading)
	}
	document.requireWholeReading(t, "after the upload")
}

func unlinkAddress(t *testing.T, address string) func(tree *pmdoc.Node) {
	return func(tree *pmdoc.Node) {
		run := tree.Children[2].Children[0]
		if run.Text != address || len(run.Marks) != 1 || run.Marks[0].Type != "link" {
			t.Errorf("the third block holds %+v, want the linked address", run)
		}
		run.Marks = nil
	}
}

func countWholeReads(t *testing.T) *[]int {
	t.Helper()
	var mu sync.Mutex
	read := new([]int)
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) {
		mu.Lock()
		defer mu.Unlock()
		*read = append(*read, bytes)
	}))
	return read
}

// The anchor of a comment moves with the second edit, so the reading also has to end where the
// history of an edit with anchors ends.
//
//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestTheNextEditOfAClosedDocumentReadsBackTheBlocksItChanges(t *testing.T) {
	document := newClosedDocument(t, "First.\n\n"+numberedLines(60)+"Middle words.\n\n"+numberedLines(60)+"Last.\n")
	insertAnchoredCommentWithID(t, document.service, document.id, uploadCommentID(0), "words")
	closeDocumentRoom(t, document.service, document.id)
	document.requireWholeReading(t, "after an upload and a comment's mark")
	read := countWholeReads(t)
	for _, step := range []struct {
		name string
		op   model.EditOp
		held bool
	}{
		{name: "the first edit", op: model.EditOp{Op: "replace", Find: "Middle words.", With: "Many middle words."}, held: true},
		{name: "one that moves a comment's anchor", op: model.EditOp{Op: "replace", Find: "Many middle words.", With: "So many more middle words."}, held: true},
		{name: "one of the first block", op: model.EditOp{Op: "replace", Find: "First.", With: "First, changed."}, held: true},
		{name: "one of the last block", op: model.EditOp{Op: "replace", Find: "Last.", With: "Last, changed."}, held: true},
		{name: "one that adds an ask",
			op: model.EditOp{Op: "insert", After: "Last, changed.", Markdown: ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich?\n\n- One: first\n- Two: second\n:::"}, held: true},
		{name: "the one after it", op: model.EditOp{Op: "replace", Find: "Last, changed.", With: "Last."}, held: true},
	} {
		*read = nil
		if outcome, err := document.edit(t, step.op); err != nil || !outcome.Changed {
			t.Fatalf("%s: the edit answered %+v, %v", step.name, outcome, err)
		}
		var want []int
		if !step.held {
			want = []int{len(document.text(t))}
		}
		if !slices.Equal(*read, want) {
			t.Errorf("%s: the edit read whole texts of %v bytes back, want %v", step.name, *read, want)
		}
		document.requireWholeReading(t, step.name)
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestADocumentWhoseHeadingHasItsIDFromAPageKeepsTheReadingOfItsEdits(t *testing.T) {
	document := newClosedDocument(t, "# The plan\n\nMiddle words.\n\n"+numberedLines(60))
	document.browserChanges(t, func(tree *pmdoc.Node) { setHeadingID("the-plan")(tree) })
	document.replace(t, "Middle words.", "Many middle words.")
	document.requireWholeReading(t, "after the first edit")
	read := countWholeReads(t)

	document.replace(t, "Many middle words.", "Middle words.")

	if len(*read) != 0 {
		t.Errorf("the second edit read whole texts of %v bytes back, want none", *read)
	}
	document.requireWholeReading(t, "after the second edit")
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestTheNextEditOfAClosedDocumentWithAFootnoteOrOfOneTableReadsBackWhatItChanges(t *testing.T) {
	var table strings.Builder
	table.WriteString("| Name | State |\n| --- | --- |\n")
	for row := range 60 {
		fmt.Fprintf(&table, "| Row %d | open |\n", row)
	}
	for _, test := range []struct{ name, markdown, find string }{
		{name: "a paragraph beside a footnote", markdown: "It happens.[^note]\n\n" + numberedLines(60) + "Plain words.\n\n[^note]: Each line is a note.\n", find: "Plain words."},
		{name: "the paragraph that holds the footnote", markdown: "It happens.[^note]\n\n" + numberedLines(60) + "[^note]: Each line is a note.\n", find: "It happens."},
		{name: "a row of the one table", markdown: table.String(), find: "Row 30"},
	} {
		document := newClosedDocument(t, test.markdown)
		document.requireWholeReading(t, test.name)
		read := countWholeReads(t)
		document.replace(t, test.find, "Other words")
		if len(*read) != 0 {
			t.Errorf("%s: the edit read whole texts of %v bytes back, want none", test.name, *read)
		}
		document.requireWholeReading(t, test.name)
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestTheVersionOfAPersonsTypingStoresItsReading(t *testing.T) {
	service, artifactID, peer := openDocument(t, "First.\n\n"+numberedLines(20)+"Last.\n")
	document := closedDocument{service: service, id: artifactID}
	onItsTimer := func() { settleCurrentGeneration(t, service, artifactID) }
	types := func(text string, settle func()) {
		t.Helper()
		peer.sync()
		peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[3].Children[0].Text = text
			return tree
		})
		settle()
		if version := latestVersionMarkdown(t, service, artifactID); !strings.Contains(version, text) {
			t.Fatalf("the version after the typing of %q holds %q", text, version)
		}
	}
	types("https://a.example/typed", onItsTimer)
	if stored, held := document.reading(t); held {
		t.Errorf("a text that reads back otherwise has the stored reading %+v, want none", stored)
	}
	types("A browser wrote this.", onItsTimer)
	document.requireWholeReading(t, "after the typing")
	read := countWholeReads(t)
	loaded, err := loadEdit(context.Background(), service, artifactID)
	if err != nil {
		t.Fatalf("read the open document before the lock: %v", err)
	}
	if outcome, _, err := applyLoadedEdit(service, loaded, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, changed."}}, nil, func() {}); err != nil || !outcome.Changed {
		t.Fatalf("the edit of the open document answered %+v, %v", outcome, err)
	}
	if len(*read) != 0 {
		t.Errorf("the edit of the open document read whole texts of %v bytes back, want none", *read)
	}
	types("A browser wrote this too.", func() {
		waitForSettlementOwed(t, service, artifactID)
		service.settleLastPeer(context.Background(), artifactID)
	})
	document.requireWholeReading(t, "after the last page closed")
	closeDocumentRoom(t, service, artifactID)
	*read = nil
	document.replace(t, "Last.", "Last, changed.")
	if len(*read) != 0 {
		t.Errorf("the edit of the closed document read whole texts of %v bytes back, want none", *read)
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestASettlementStoresTheReadingThatAWriteLeftOut(t *testing.T) {
	question := func(state string) string {
		return ":::ask{#q1 urgency=\"low\" multiple=\"false\"" + state + "}\nWhich?\n\n- One: first\n- Two: second\n:::\n"
	}
	versioned := func(t *testing.T, document closedDocument, write func(ctx context.Context) error) {
		t.Helper()
		if err := joinedWrite(document.service, func(ctx context.Context) error {
			if err := write(ctx); err != nil {
				return err
			}
			_, err := document.service.SnapshotVersion(ctx, document.id, closedDocumentWriter)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		name  string
		write func(t *testing.T, document closedDocument)
	}{
		{name: "a browser's word", write: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, func(tree *pmdoc.Node) { tree.Children[0].Children[0].Text = "A browser wrote this." })
		}},
		{name: "an accepted suggestion", write: func(t *testing.T, document closedDocument) {
			if _, err := joinedMarkQuote(document.service, document.id, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: closedDocumentWriter}, "Kept.", nil); err != nil {
				t.Fatal(err)
			}
			versioned(t, document, func(ctx context.Context) error {
				return document.service.AcceptSuggestion(ctx, document.id, "", "s1", "Kept, as suggested.", closedDocumentWriter)
			})
		}},
		{name: "a reworded question", write: func(t *testing.T, document closedDocument) {
			versioned(t, document, func(ctx context.Context) error {
				_, err := document.service.SetAskBlockText(ctx, document.id, "q1", AskBlockEdit{Question: new("Which one?")}, closedDocumentWriter, nil)
				return err
			})
		}},
		{name: "an upload that names mostly what the server keeps out of the text", write: func(t *testing.T, document closedDocument) {
			document.uploadOver(t, "Kept.\n\n"+question(" state=\"open\" answer=\""+strings.Repeat("An answer. ", 200)+"\"")+"\n"+numberedLines(20))
		}},
		{name: "a mark whose comment never came", write: func(t *testing.T, document closedDocument) {
			if _, err := joinedMarkQuote(document.service, document.id, MarkSpec{Kind: MarkComment, ID: uploadCommentID(0), By: closedDocumentWriter}, "Kept.", nil); err != nil {
				t.Fatal(err)
			}
			document.service.unrecordedMarkTTL = time.Nanosecond
			settleCurrentGeneration(t, document.service, document.id)
			testwait.Until(t, "the mark's time to end and the server to take it off", func() (string, bool) {
				marks := pmdoc.ListMarks(persistedProofTree(t, document.service.store, document.id))
				return fmt.Sprintf("the document has the marks %+v", marks), len(marks) == 0
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+question("")+"\n"+numberedLines(20))
			test.write(t, document)
			if stored, held := document.reading(t); held {
				t.Fatalf("the write stored the reading %+v of its text, so nothing is tested", stored)
			}
			waitForSettlementOwed(t, document.service, document.id)
			settleCurrentGeneration(t, document.service, document.id)
			closeDocumentRoom(t, document.service, document.id)
			document.requireWholeReading(t, "after the settlement")
			read := countWholeReads(t)
			document.replace(t, "Kept", "Still kept")
			if len(*read) != 0 {
				t.Errorf("the edit after the settlement read whole texts of %v bytes back, want none", *read)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestNobodyWaitsForTheReadingOfASettledVersion(t *testing.T) {
	typed := func(settle func(t *testing.T, document closedDocument) error) func(t *testing.T, forget func()) {
		return func(t *testing.T, forget func()) {
			document := typedDocument(t)
			forget()
			if err := settle(t, document); err != nil {
				t.Fatal(err)
			}
			if version := latestVersionMarkdown(t, document.service, document.id); !strings.Contains(version, "A browser wrote this.") {
				t.Errorf("the settled version holds %q", version)
			}
		}
	}
	for _, test := range []struct {
		name    string
		settles func(t *testing.T, forget func())
	}{
		{"a request that settles the document first", typed(func(_ *testing.T, document closedDocument) error {
			return document.service.SettleDocument(context.Background(), document.id)
		})},
		{"the close of its issue", typed(func(t *testing.T, document closedDocument) error {
			var issue string
			if err := document.service.store.Pool.QueryRow(context.Background(), `select issue_key from artifacts where id = $1`, document.id).Scan(&issue); err != nil {
				t.Fatal(err)
			}
			return document.service.SettleIssueDocuments(context.Background(), issue)
		})},
		{"a shutdown", typed(func(_ *testing.T, document closedDocument) error {
			return document.service.Shutdown(context.Background())
		})},
		{"a shutdown that begins while the settlement of a timer runs", typed(func(t *testing.T, document closedDocument) error {
			service, stopped := document.service, make(chan error, 1)
			shutDown := sync.OnceFunc(func() {
				go func() { stopped <- service.Shutdown(context.Background()) }()
				testwait.Receive(t, "the shutdown to begin", service.serving.Done())
			})
			service.afterSettleVersionWrite = func(string) error {
				shutDown()
				return nil
			}
			settleCurrentGeneration(t, service, document.id)
			return testwait.Receive(t, "the shutdown to end", stopped)
		})},
		{"the first edit of a page, which places the marks of the document first", func(t *testing.T, forget func()) {
			stored, url := serveStored(t, storeTwoPlaces(t, newOnePlaceService(t)))
			page := connectWithScope(t, url, stored.artifactID, "alice", "read-write", twoPlacesText)
			forget()
			editOnPage(t, page, changeWords(3, "Other.", "Other, by Alice."))
			waitForSettlementOwed(t, stored.service, stored.artifactID)
			stored.requireDrawn(t, "after the first edit", "A blue sky. | Intro. | A [blue] sky. | Other, by Alice. | Tail.")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			read := countWholeReads(t)
			test.settles(t, func() { *read = nil })
			if len(*read) != 0 {
				t.Errorf("the settlement read whole texts of %v bytes back, want none", *read)
			}
		})
	}
}

func typedDocument(t *testing.T) closedDocument {
	t.Helper()
	service, artifactID, peer := openDocument(t, "First.\n\n"+numberedLines(20)+"Last.\n")
	peer.sync()
	peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children[0].Text = "A browser wrote this."
		return tree
	})
	waitForSettlementOwed(t, service, artifactID)
	return closedDocument{service: service, id: artifactID}
}

//nolint:paralleltest // it shuts down inside a hook of the whole process (pmdoc.CountReadBacksForTest).
func TestAShutdownDoesNotWaitForTheStatementThatStoresAReading(t *testing.T) {
	document := typedDocument(t)
	service, stopped := document.service, make(chan error, 1)
	silent, err := storetest.SecondProcess(t, service.store).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction that keeps the database from answering: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(int) {
		if _, err := silent.Exec(context.Background(), `lock table document_version_totals in access exclusive mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
		go func() { stopped <- service.Shutdown(context.Background()) }()
	}))
	started := time.Now()
	settleCurrentGeneration(t, service, document.id)
	if waited := time.Since(started); waited > 15*time.Second {
		t.Errorf("the settlement waited %v for a database that does not answer, after the shutdown began", waited)
	}
	if err := silent.Rollback(context.Background()); err != nil {
		t.Fatalf("let the database answer again: %v", err)
	}
	if err := testwait.Receive(t, "the shutdown to end", stopped); err != nil {
		t.Fatal(err)
	}
}

//nolint:paralleltest // its slow reading comes from a hook of the whole process (pmdoc.CountReadBacksForTest).
func TestTheReadingOfASettledVersionIsOutsideTheTimeOfItsSettlement(t *testing.T) {
	l := newSettledDocument(t)
	document, live := closedDocument{service: l.service, id: l.document}, l.service.srv.GetDoc(l.document)
	tries, slow, reads := 0, false, 0
	l.service.afterSettleVersionWrite = func(string) error {
		if tries++; tries == 1 {
			l.fake.Advance(31 * time.Second)
		}
		return nil
	}
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(int) {
		if reads++; !slow {
			return
		}
		state := l.service.room(l.document)
		state.mu.Lock()
		saving := state.saving
		state.mu.Unlock()
		if saving != 0 {
			t.Errorf("%d saves of the document run during its reading, so a rebuild waits for it", saving)
		}
		l.fake.Advance(2 * time.Minute)
	}))
	l.edit(t, replaceRun("start", "start edited"))
	before, _ := document.reading(t)
	reads = 0
	l.fake.Advance(DefaultSettle)
	l.requireStopped(t, live, 1)
	if stored, _ := document.reading(t); tries != 1 || reads != 0 || !reflect.DeepEqual(stored, before) {
		t.Errorf("after %d tries the stopped settlement has read the text %d times and left the reading %+v, want one try, no read and %+v", tries, reads, stored, before)
	}
	slow = true
	l.fake.Advance(time.Minute)
	slow = false
	if row := l.row(t); tries != 2 || reads != 1 || row.owed {
		t.Errorf("after %d tries, %d reads of the text and a slow one among them, the row holds %+v, want two, one and nothing owed", tries, reads, row)
	}
	document.requireWholeReading(t, "after the slow reading")
}

func TestALateSettlementLeavesTheReadingOfANewerOne(t *testing.T) {
	t.Parallel()
	rendering := &roomRendering{seq: 5, rendering: &layoutRendering{layout: &pmdoc.Layout{}}}
	reading := pmdoc.ReadWhole(&pmdoc.Node{Type: "doc"}, "")
	for _, seq := range []uint64{3, 5, 4} {
		rendering.settle(settledReading{seq: seq, reading: reading})
	}
	if held := rendering.settled.Load(); held.seq != 5 {
		t.Errorf("the room holds the reading of its update %d, want that of update 5", held.seq)
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditThatAnotherWriteOvertakesReadsWhatTheOtherChanged(t *testing.T) {
	const address = "https://a.example/x"
	for _, test := range []struct {
		name  string
		other func(t *testing.T, document closedDocument)
		whole int
	}{
		{name: "an agent's edit", other: func(t *testing.T, document closedDocument) { document.replace(t, "Middle", "Centre") }},
		{name: "a browser's word", other: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, func(tree *pmdoc.Node) { tree.Children[0].Children[0].Text = "A browser wrote this." })
		}},
		{name: "a link that a browser takes off a bare address, which reads back otherwise", other: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
		}, whole: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(60))
			document.requireWholeReading(t, "after the upload")
			read := countWholeReads(t)
			overtaken := document
			overtaken.beforeLock = func() {
				test.other(t, document)
				*read = nil
			}

			overtaken.replace(t, "Kept", "Still kept")

			if len(*read) != test.whole {
				t.Errorf("the edit read whole texts of %v bytes back, want %d", *read, test.whole)
			}
			if test.whole == 0 {
				document.requireWholeReading(t, "after the edit")
			}
			if text := document.text(t); !strings.Contains(text, "Still kept.") || text != latestVersionMarkdown(t, document.service, document.id) {
				t.Errorf("the document holds\n%s\nand its version\n%s", text, latestVersionMarkdown(t, document.service, document.id))
			}
		})
	}
}

//nolint:paralleltest // it sets the one counter of read-backs of the process (pmdoc.CountReadBacksForTest).
func TestTheReadingOfASettledVersionLeavesANewerOne(t *testing.T) {
	for _, test := range []struct{ name, newer string }{
		{name: "of a later update", newer: `doc_update_version = doc_update_version + 1000`},
		{name: "of a later history", newer: `history_generation = history_generation + 1, doc_update_version = 1`},
	} {
		service, artifactID, peer := openDocument(t, "First.\n\n"+numberedLines(20)+"Last.\n")
		document := closedDocument{service: service, id: artifactID}
		document.exec(t, `insert into document_version_totals values ($1, 1, 0, 'sum', 'digest', 1, 1, 1, 1)`)
		peer.sync()
		peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[3].Children[0].Text = "A browser wrote this."
			return tree
		})
		reads := 0
		stop := pmdoc.CountReadBacksForTest(func(int) {
			reads++
			document.exec(t, `update document_version_totals set `+test.newer+` where artifact_id = $1`)
		})
		settleCurrentGeneration(t, service, artifactID)
		stop()
		if reads != 1 {
			t.Errorf("the settlement read the whole text %d times, want once, with a newer reading stored meanwhile", reads)
		}
		var digest string
		if err := service.store.Pool.QueryRow(context.Background(), `select schema_digest from document_version_totals where artifact_id = $1`, artifactID).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		if digest != "digest" {
			t.Errorf("the settlement replaced the reading %s by its own", test.name)
		}
	}
}

func bothWays(t *testing.T, drive func(t *testing.T, forgets bool) []closedAnswer) {
	t.Helper()
	held, forgotten := drive(t, false), drive(t, true)
	if len(held) != len(forgotten) {
		t.Fatalf("%d edits where they may start from a reading, and %d where they may not", len(held), len(forgotten))
	}
	for index, answer := range held {
		if answer != forgotten[index] {
			t.Fatalf("edit %d answers, where it may start from a reading,\n%+v\nwant what it answers where it may not,\n%+v", index, answer, forgotten[index])
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestAnEditAfterAnotherKindOfWriteReadsWhatTheWriteLeftUnread(t *testing.T) {
	requireEditsAfterOtherWritesReadWhatThoseLeftUnread(t, false)
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestTheFirstEditOfAnOpenedDocumentReadsWhatAnotherKindOfWriteLeftUnread(t *testing.T) {
	requireEditsAfterOtherWritesReadWhatThoseLeftUnread(t, true)
}

func requireEditsAfterOtherWritesReadWhatThoseLeftUnread(t *testing.T, justOpened bool) {
	t.Helper()
	const address = "https://a.example/x"
	for _, test := range []struct {
		name            string
		change          func(t *testing.T, document closedDocument)
		sameText, whole bool
		excused         int
	}{
		{name: "a browser's word", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, func(tree *pmdoc.Node) { tree.Children[1].Children[0].Text = "A browser wrote this." })
		}, whole: true},
		{name: "a link that a browser takes off a bare address, which leaves the text as it was and reads back otherwise", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
		}, sameText: true, whole: true, excused: 1},
		{name: "such a link, and a comment's mark after it", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
			insertAnchoredCommentWithID(t, document.service, document.id, uploadCommentID(0), "Kept.")
			closeDocumentRoom(t, document.service, document.id)
		}, sameText: true, whole: true, excused: 1},
		{name: "a comment's mark", change: func(t *testing.T, document closedDocument) {
			insertAnchoredCommentWithID(t, document.service, document.id, uploadCommentID(0), "Kept.")
			closeDocumentRoom(t, document.service, document.id)
		}, sameText: true},
		{name: "a comment's record beside the text", change: func(t *testing.T, document closedDocument) {
			if err := joinedProjectMark(document.service, document.id, uploadCommentID(0),
				MarkRecord{Kind: "comment", By: "user:alice", Text: "A comment"}, closedDocumentWriter); err != nil {
				t.Fatal(err)
			}
			closeDocumentRoom(t, document.service, document.id)
		}, sameText: true},
		{name: "a suggestion made and rejected", change: func(t *testing.T, document closedDocument) {
			if _, err := joinedMarkQuote(document.service, document.id, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: closedDocumentWriter}, "Kept.", nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedRejectSuggestion(document.service, document.id, "s1", closedDocumentWriter); err != nil {
				t.Fatal(err)
			}
			closeDocumentRoom(t, document.service, document.id)
		}, sameText: true},
		{name: "an earlier version's text, uploaded under a comment's mark", change: func(t *testing.T, document closedDocument) {
			earlier := document.text(t)
			insertAnchoredCommentWithID(t, document.service, document.id, uploadCommentID(0), "Kept.")
			closeDocumentRoom(t, document.service, document.id)
			document.replace(t, "Kept.", "Kept, by an edit.")
			document.uploadOver(t, earlier)
		}, sameText: true},
		{name: "an upload of the text that the document has", change: func(t *testing.T, document closedDocument) {
			document.uploadOver(t, document.text(t))
		}, sameText: true},
		{name: "such an upload after a browser took that link off, which leaves it off", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
			document.uploadOver(t, document.text(t))
		}, sameText: true, whole: true, excused: 1},
		{name: "an upload whose question names its state, which the server keeps out of the text", change: func(t *testing.T, document closedDocument) {
			document.uploadOver(t, document.text(t)+"\n:::ask{#q1 urgency=\"low\" multiple=\"false\" state=\"open\"}\nWhich?\n\n- One: first\n- Two: second\n:::\n")
			if strings.Contains(document.text(t), "state=") {
				t.Fatalf("the document keeps the state that the upload named: %s", document.text(t))
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
				installCounterIDs(t, "block")
				document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(20))
				document.forgets, document.justOpened = forgets, justOpened
				document.replace(t, "Middle.", "Middle, changed.")
				before := document.text(t)
				test.change(t, document)
				if same := document.text(t) == before; same != test.sameText {
					t.Fatalf("the change leaves the text as it was: %t, want %t", same, test.sameText)
				}
				read := countWholeReads(t)
				var answers []closedAnswer
				for index, op := range []model.EditOp{
					{Op: "replace", Find: "Middle, changed.", With: "Middle, changed again."},
					{Op: "replace", Find: "Middle, changed again.", With: "The end."},
				} {
					*read = nil
					answer, changed := document.answer(t, op)
					whole := forgets || index == 0 && test.whole || test.excused > 0
					if !changed || (len(*read) > 0) != whole {
						t.Errorf("edit %d, without its row %t, read whole texts of %v bytes back, want one read: %t; it answered %s", index, forgets, *read, whole, answer.outcome)
					}
					if answer.excused != test.excused {
						t.Errorf("edit %d, without its row %t, logged %d blocks that already read back otherwise, want %d", index, forgets, answer.excused, test.excused)
					}
					answers = append(answers, answer)
				}
				return answers
			})
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditAfterAnInstallReadsTheWholeTextUnderTheInstalledSchema(t *testing.T) {
	requireAnEditAfterAnInstallReadsTheWholeText(t, false)
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestTheFirstEditOfADocumentOpenedAfterAnInstallReadsTheWholeText(t *testing.T) {
	requireAnEditAfterAnInstallReadsTheWholeText(t, true)
}

func requireAnEditAfterAnInstallReadsTheWholeText(t *testing.T, justOpened bool) {
	t.Helper()
	schema, tighter := installedSchema(t), pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)
	pmdoctest.UseBlockSchema(t, schema)
	bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
		if err := pmdoc.Install(schema); err != nil {
			t.Fatal(err)
		}
		installCounterIDs(t, "block")
		document := newClosedDocument(t, "Middle.\n\n:::callout{#c1}\nA paragraph.\n:::\n\n"+numberedLines(20))
		document.forgets, document.justOpened = forgets, justOpened
		document.replace(t, "Middle.", "Middle, changed.")
		if err := pmdoc.Install(tighter); err != nil {
			t.Fatal(err)
		}
		read := countWholeReads(t)
		var answers []closedAnswer
		for _, step := range []struct {
			name    string
			op      model.EditOp
			whole   bool
			refused bool
		}{
			{name: "the first edit under the installed schema", op: model.EditOp{Op: "replace", Find: "Middle, changed.", With: "The end."}, whole: true},
			{name: "a list in the callout, which the installed schema does not hold", op: model.EditOp{Op: "insert", Into: "block:c1", Markdown: "- An item."}, refused: true},
			{name: "the edit after them", op: model.EditOp{Op: "replace", Find: "The end.", With: "The very end."}, whole: forgets},
		} {
			*read = nil
			answer, changed := document.answer(t, step.op)
			if changed == step.refused {
				t.Errorf("%s, without its row %t: answered %s, want it refused: %t", step.name, forgets, answer.outcome, step.refused)
			}
			if !step.refused && (len(*read) > 0) != step.whole {
				t.Errorf("%s, without its row %t: read whole texts of %v bytes back, want one read: %t", step.name, forgets, *read, step.whole)
			}
			answers = append(answers, answer)
		}
		return answers
	})
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAVersionMadeAgainUnderAnInstalledSchemaStoresNoReading(t *testing.T) {
	useCalloutKindUncreatable(t)
	document := newClosedDocument(t, calloutsDocument)
	edit := func(between func()) {
		t.Helper()
		loaded, err := loadEdit(context.Background(), document.service, document.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := joinedWriteContext(loaded, document.service, func(ctx context.Context) error {
			if _, err := document.service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "insert", After: "end", Markdown: "Added."}}, preloadedAgent, nil); err != nil {
				return err
			}
			between()
			_, err := document.service.SnapshotVersion(ctx, document.id, preloadedAgent)
			return err
		}); err != nil {
			t.Fatalf("the edit answered %v, want it taken", err)
		}
	}
	edit(func() { installRespellingSchema(t) })
	if version := latestVersionMarkdown(t, document.service, document.id); strings.Count(version, calloutKindDefault) != 2 {
		t.Fatalf("the version holds %q, want it made again in the installed schema's spelling", version)
	}
	if stored, held := document.reading(t); held {
		t.Errorf("the version made again stored the reading %+v, want none", stored)
	}
	edit(func() {})
	document.requireWholeReading(t, "the edit after it")
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAStoredReadingOfSomethingElseIsNotUsed(t *testing.T) {
	requireNoStoredReadingOfSomethingElse(t, false)
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestADocumentOpensWithNoStoredReadingOfSomethingElse(t *testing.T) {
	requireNoStoredReadingOfSomethingElse(t, true)
}

func requireNoStoredReadingOfSomethingElse(t *testing.T, justOpened bool) {
	t.Helper()
	document := newClosedDocument(t, "Round 0.\n\n"+numberedLines(20))
	document.justOpened = justOpened
	document.replace(t, "Round 0.", "Round 1.")
	read := countWholeReads(t)
	for index, test := range []struct {
		name, statement string
		whole           bool
	}{
		{name: "the row as the edit left it", statement: `select $1::uuid`},
		{name: "another renderer's", statement: `update document_version_totals set renderer_version = renderer_version + 1 where artifact_id = $1`, whole: true},
		{name: "another text's", statement: `update document_version_totals set text_sha256 = sha256('another text') where artifact_id = $1`, whole: true},
		{name: "another block schema's", statement: `update document_version_totals set schema_digest = schema_digest || '0' where artifact_id = $1`, whole: true},
		{name: "an earlier update's", statement: `update document_version_totals set doc_update_version = doc_update_version - 1 where artifact_id = $1`, whole: true},
		{name: "another history's", statement: `update document_version_totals set history_generation = history_generation + 1 where artifact_id = $1`, whole: true},
		{name: "no row", statement: `delete from document_version_totals where artifact_id = $1`, whole: true},
	} {
		document.exec(t, test.statement)
		*read = nil
		document.replace(t, fmt.Sprintf("Round %d.", index+1), fmt.Sprintf("Round %d.", index+2))
		if whole := len(*read) > 0; whole != test.whole {
			t.Errorf("%s: the edit read whole texts of %v bytes back, want one read: %t", test.name, *read, test.whole)
		}
		document.requireWholeReading(t, test.name)
	}
}

const digestOfAnother = `update document_version_totals set text_sha256 = sha256(convert_to($2, 'UTF8')), `

func TestANewestVersionIsReadWhereNothingElseTellsItsTextFromARendering(t *testing.T) {
	t.Parallel()
	document := newClosedDocument(t, "Round 0.\n\n"+numberedLines(20))
	document.replace(t, "Round 0.", "Round 1.")
	text := latestVersionMarkdown(t, document.service, document.id)
	changed := strings.Replace(text, "Round 1.", "Round 2.", 1)
	errUndone := errors.New("undone")
	for _, test := range []struct {
		name, statement, rendering string
		read                       bool
	}{
		{name: "its own text", rendering: text},
		{name: "another text of its length", rendering: changed},
		{name: "a longer text", rendering: changed + "More.\n"},
		{name: "a longer text, without a digest", rendering: changed + "More.\n", statement: `delete from document_version_totals where artifact_id = $1 and $2 <> ''`},
		{name: "its own text, without a digest", rendering: text, read: true, statement: `delete from document_version_totals where artifact_id = $1 and $2 <> ''`},
		{name: "no digest", rendering: changed, read: true, statement: `delete from document_version_totals where artifact_id = $1 and $2 <> ''`},
		{name: "the digest of an earlier update", rendering: changed, read: true, statement: digestOfAnother + `doc_update_version = doc_update_version - 1 where artifact_id = $1`},
		{name: "the digest of a later update", rendering: changed, read: true, statement: digestOfAnother + `doc_update_version = doc_update_version + 1 where artifact_id = $1`},
		{name: "the digest of another history", rendering: changed, read: true, statement: digestOfAnother + `history_generation = history_generation + 1 where artifact_id = $1`},
		{name: "the digest of another block schema", rendering: changed, read: true, statement: digestOfAnother + `schema_digest = schema_digest || '0' where artifact_id = $1`},
		{name: "the digest of another renderer", rendering: changed, read: true, statement: digestOfAnother + `renderer_version = renderer_version + 1 where artifact_id = $1`},
		{name: "a version of another renderer", rendering: changed + "More.\n", read: true, statement: `update artifact_versions set renderer_version = renderer_version - 1 where artifact_id = $1 and $2 <> ''`},
	} {
		if err := joinedWrite(document.service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if test.statement != "" {
				if done, err := tx.Exec(ctx, test.statement, document.id, test.rendering); err != nil || done.RowsAffected() == 0 {
					return fmt.Errorf("the statement changes %d rows: %w", done.RowsAffected(), err)
				}
			}
			whole, err := newestVersionRow(ctx, tx, document.id)
			if err != nil {
				return err
			}
			latest, err := latestVersionBeside(ctx, tx, document.id, test.rendering)
			if err != nil {
				return err
			}
			read := !latest.otherText && unsafe.StringData(latest.markdown) != unsafe.StringData(test.rendering)
			if read != test.read {
				t.Errorf("%s: the text of the newest version is read: %t, want %t", test.name, read, test.read)
			}
			if got, want := latest.holds(test.rendering), whole.holds(test.rendering); got != want {
				t.Errorf("%s: the newest version holds the rendering: %t, want %t", test.name, got, want)
			}
			if !reflect.DeepEqual(latest.Version, whole.Version) || latest.docUpdateVersion != whole.docUpdateVersion || latest.schemaVersion != whole.schemaVersion {
				t.Errorf("%s: the newest version is %+v, want %+v", test.name, latest, whole)
			}
			return errUndone
		}); !errors.Is(err, errUndone) {
			t.Fatalf("%s: %v", test.name, err)
		}
	}
}

func TestAnUneditedDocumentWritesNoVersionWhereItsNewestReadsAsItInAnotherSpelling(t *testing.T) {
	t.Parallel()
	document := newClosedDocument(t, "- one\n- two\n")
	document.exec(t, `update artifact_versions set markdown = markdown || E'\n\n' where artifact_id = $1`)
	var result VersionResult
	if err := joinedWrite(document.service, func(ctx context.Context) (err error) {
		result, err = document.service.SnapshotVersion(ctx, document.id, closedDocumentWriter)
		return err
	}); err != nil || result.Wrote {
		t.Fatalf("the snapshot of an unedited document answers %+v, %v, want the version that stands", result, err)
	}
}

func TestTheStoredReadingOfEachCorpusTextIsTheOneOfTheWholeTextInQuarter1(t *testing.T) {
	t.Parallel()
	requireStoredReadingsOfTheCorpusQuarter(t, 0)
}

func TestTheStoredReadingOfEachCorpusTextIsTheOneOfTheWholeTextInQuarter2(t *testing.T) {
	t.Parallel()
	requireStoredReadingsOfTheCorpusQuarter(t, 1)
}

func TestTheStoredReadingOfEachCorpusTextIsTheOneOfTheWholeTextInQuarter3(t *testing.T) {
	t.Parallel()
	requireStoredReadingsOfTheCorpusQuarter(t, 2)
}

func TestTheStoredReadingOfEachCorpusTextIsTheOneOfTheWholeTextInQuarter4(t *testing.T) {
	t.Parallel()
	requireStoredReadingsOfTheCorpusQuarter(t, 3)
}

// requireStoredReadingsOfTheCorpusQuarter takes every fourth of the corpus's parts from quarter on. Each quarter is a
// test of its own, because the time limit of a test counts all its subtests.
func requireStoredReadingsOfTheCorpusQuarter(t *testing.T, quarter int) {
	t.Helper()
	const quarters, parts = 4, 8
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	service, logs := newClosedService(t)
	for part := quarter; part < parts; part += quarters {
		t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
			t.Parallel()
			compared, left := 0, 0
			for index := part; index < len(paths); index += parts {
				name := filepath.Base(paths[index])
				markdown, err := os.ReadFile(paths[index])
				if err != nil {
					t.Fatal(err)
				}
				document := closedDocument{service: service, logs: logs, id: createIssueDocument(t, service.store, part+1, "# First")}
				if err := document.upload(t, func(ctx context.Context) (Stored, error) {
					return service.SeedText(ctx, document.id, string(markdown), closedDocumentWriter)
				}); err != nil {
					continue
				}
				compare := func(write string) {
					t.Helper()
					if latestVersionMarkdown(t, service, document.id) != document.text(t) {
						return
					}
					_, known := document.wholeReading(t)
					got, held := document.reading(t)
					switch {
					case held && !known:
						t.Errorf("%s, %s: the document has the stored reading %+v, want none", name, write, got)
					case known:
						document.requireWholeReading(t, name+", "+write)
						compared++
					}
				}
				if _, held := document.reading(t); held {
					compare("upload")
				} else if _, known := document.wholeReading(t); known {
					settleCurrentGeneration(t, service, document.id)
					closeDocumentRoom(t, service, document.id)
					compare("the settlement after an upload")
					left++
				}
				for _, op := range []model.EditOp{{Op: "insert", After: "end", Markdown: "Appended."}, {Op: "replace", Find: "Appended.", With: "Changed."}} {
					if _, err := document.edit(t, op); err != nil {
						break
					}
					compare(op.Op)
				}
			}
			if least := len(paths) / parts; compared < least {
				t.Errorf("compared the readings of %d writes, want at least %d", compared, least)
			}
			if left*10 > compared {
				t.Errorf("%d uploads left their reading to the settlement, too many of the %d writes compared", left, compared)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestEditsAnswerAlikeWithAndWithoutTheStoredReading(t *testing.T) {
	requireEditsAnswerAlikeWithoutTheStoredReading(t, false)
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestFirstEditsOfOpenedDocumentsAnswerAlikeWithAndWithoutTheStoredReading(t *testing.T) {
	requireEditsAnswerAlikeWithoutTheStoredReading(t, true)
}

func requireEditsAnswerAlikeWithoutTheStoredReading(t *testing.T, justOpened bool) {
	t.Helper()
	const seeds, edits = 16, 10
	read := countWholeReads(t)
	stored, spared := 0, 0
	bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
		service, logs := newClosedService(t)
		var answers []closedAnswer
		for seed := range uint64(seeds) {
			installCounterIDs(t, "block")
			g := &batchGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
			document := closedDocument{service: service, logs: logs, id: createIssueDocument(t, service.store, int(seed)+1, "# First"), forgets: forgets, justOpened: justOpened}
			document.seed(t, g.blocks(4+g.IntN(8)))
			for range edits {
				if g.IntN(6) == 0 {
					document.browserChanges(t, func(tree *pmdoc.Node) { browserTypesOrUnlinks(g, tree) })
				}
				tree := persistedProofTree(t, service.store, document.id)
				op := model.EditOp{Op: "replace", Find: g.quoteOf(tree), With: g.words()}
				if g.IntN(2) == 0 {
					op = g.operation(tree)
				}
				*read = nil
				answer, changed := document.answer(t, op)
				answers = append(answers, answer)
				switch {
				case changed && forgets && len(*read) == 0:
					t.Errorf("seed %d: %+v read no whole text although its row was gone", seed, op)
				case changed && !forgets && len(*read) == 0:
					spared++
					stored++
				case changed && !forgets:
					stored++
				}
			}
		}
		return answers
	})
	if spared < 4 {
		t.Errorf("%d of the %d edits that were stored read only their own blocks, too few to compare", spared, stored)
	}
}

func browserTypesOrUnlinks(g *batchGen, tree *pmdoc.Node) {
	var runs []*pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" {
			runs = append(runs, node)
		}
		return true
	})
	if len(runs) == 0 {
		return
	}
	run := runs[g.IntN(len(runs))]
	linked := slices.IndexFunc(runs, func(run *pmdoc.Node) bool {
		return slices.ContainsFunc(run.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "link" })
	})
	if linked < 0 || g.IntN(2) == 0 {
		run.Text += "x"
		return
	}
	runs[linked].Marks = slices.DeleteFunc(slices.Clone(runs[linked].Marks), func(mark pmdoc.Mark) bool { return mark.Type == "link" })
}
