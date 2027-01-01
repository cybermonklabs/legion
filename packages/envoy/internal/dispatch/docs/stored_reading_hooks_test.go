//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type closedDocument struct {
	service *Service
	logs    *storetest.LockedLog
	id      string
	forgets bool
}

type storedReadingRow struct {
	through int64
	reading pmdoc.StoredReading
}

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
	seedServiceText(t, d.service, d.id, markdown)
	closeDocumentRoom(t, d.service, d.id)
}

func (d closedDocument) edit(t *testing.T, ops ...model.EditOp) (EditOutcome, error) {
	t.Helper()
	if d.service.srv.GetDoc(d.id) != nil {
		t.Fatal("a room holds the document, so its edit takes no stored reading")
	}
	if d.forgets {
		d.exec(t, `delete from document_version_totals where artifact_id = $1`)
	}
	loaded, err := loadEdit(context.Background(), d.service, d.id)
	if err != nil {
		t.Fatalf("read the document before the lock: %v", err)
	}
	outcome, _, err := applyLoadedEdit(d.service, loaded, d.id, ops, nil, func() {})
	return outcome, err
}

func (d closedDocument) replace(t *testing.T, find, with string) {
	t.Helper()
	if outcome, err := d.edit(t, model.EditOp{Op: "replace", Find: find, With: with}); err != nil || !outcome.Changed {
		t.Fatalf("the edit of %q answered %+v, %v", find, outcome, err)
	}
}

func (d closedDocument) answer(t *testing.T, ops ...model.EditOp) (answer closedAnswer, changed bool) {
	t.Helper()
	excused := strings.Count(d.logs.Lines(excusedBlockMessage), excusedBlockMessage)
	outcome, err := d.edit(t, ops...)
	return closedAnswer{
		outcome: strings.ReplaceAll(fmt.Sprintf("applied %d, changed %t, unchanged %v, token %s, asks %+v, written %q, unguarded %+v: %v", outcome.Applied,
			outcome.Changed, outcome.Unchanged, outcome.Token, outcome.AddedAskBlocks, outcome.Written, outcome.UnguardedBlocks, err), d.id, "the document"),
		text: d.text(t), version: latestVersionMarkdown(t, d.service, d.id),
		excused: strings.Count(d.logs.Lines(excusedBlockMessage), excusedBlockMessage) - excused,
	}, err == nil && outcome.Changed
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
		select doc_update_version, text_sha256, schema_digest, reader_version, elements, nodes, cells
		from document_version_totals where artifact_id = $1
	`, d.id).Scan(&stored.through, &stored.reading.TextSHA256, &stored.reading.SchemaDigest, &stored.reading.ReaderVersion,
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
	if err := d.service.store.Pool.QueryRow(context.Background(), `select max(version) from doc_updates where artifact_id = $1`, d.id).Scan(&whole.through); err != nil {
		t.Fatalf("read the end of the history: %v", err)
	}
	whole.reading, known = layout.WithReading(verdict.Reading).StoredReading(markdown)
	return whole, known
}

func (d closedDocument) requireWholeReading(t *testing.T, name string) {
	t.Helper()
	got, held := d.reading(t)
	want, known := d.wholeReading(t)
	if !held || !known || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the edit stored the reading %+v (%t), want the one of the whole text at the end of the history, %+v (%t)", name, got, held, want, known)
	}
}

func countWholeReads(t *testing.T) *[]int {
	t.Helper()
	read := new([]int)
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { *read = append(*read, bytes) }))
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
	read := countWholeReads(t)
	for _, step := range []struct {
		name string
		op   model.EditOp
		held bool
	}{
		{name: "the first edit", op: model.EditOp{Op: "replace", Find: "Middle words.", With: "Many middle words."}},
		{name: "one that moves a comment's anchor", op: model.EditOp{Op: "replace", Find: "Many middle words.", With: "So many more middle words."}, held: true},
		{name: "one of the first block", op: model.EditOp{Op: "replace", Find: "First.", With: "First, changed."}, held: true},
		{name: "one of the last block", op: model.EditOp{Op: "replace", Find: "Last.", With: "Last, changed."}, held: true},
		{name: "one that adds an ask, whose operation reads the whole text",
			op: model.EditOp{Op: "insert", After: "Last, changed.", Markdown: ":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich?\n\n- One: first\n- Two: second\n:::"}},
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

func bothWays(t *testing.T, drive func(t *testing.T, forgets bool) []closedAnswer) {
	t.Helper()
	held, forgotten := drive(t, false), drive(t, true)
	if len(held) != len(forgotten) {
		t.Fatalf("%d edits with the stored reading and %d without it", len(held), len(forgotten))
	}
	for index, answer := range held {
		if answer != forgotten[index] {
			t.Fatalf("edit %d with the stored reading answers\n%+v\nwant what it answers without one,\n%+v", index, answer, forgotten[index])
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestAnEditAfterAChangeNoEditStoredReadsTheWholeText(t *testing.T) {
	const address = "https://a.example/x"
	for _, test := range []struct {
		name     string
		change   func(t *testing.T, document closedDocument)
		sameText bool
		excused  int
	}{
		{name: "a browser's word", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, func(tree *pmdoc.Node) { tree.Children[1].Children[0].Text = "A browser wrote this." })
		}},
		{name: "a link that a browser takes off a bare address, which leaves the text as it was and reads back otherwise", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, func(tree *pmdoc.Node) {
				run := tree.Children[2].Children[0]
				if run.Text != address || len(run.Marks) != 1 || run.Marks[0].Type != "link" {
					t.Errorf("the third block holds %+v, want the linked address", run)
				}
				run.Marks = nil
			})
		}, sameText: true, excused: 1},
		{name: "a comment's mark", change: func(t *testing.T, document closedDocument) {
			insertAnchoredCommentWithID(t, document.service, document.id, uploadCommentID(0), "Kept.")
			closeDocumentRoom(t, document.service, document.id)
		}, sameText: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
				installCounterIDs(t, "block")
				document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(20))
				document.forgets = forgets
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
					whole := forgets || index == 0 || test.excused > 0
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
	schema, tighter := installedSchema(t), pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)
	pmdoctest.UseBlockSchema(t, schema)
	bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
		if err := pmdoc.Install(schema); err != nil {
			t.Fatal(err)
		}
		installCounterIDs(t, "block")
		document := newClosedDocument(t, "Middle.\n\n:::callout{#c1}\nA paragraph.\n:::\n\n"+numberedLines(20))
		document.forgets = forgets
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
	document := newClosedDocument(t, "Round 0.\n\n"+numberedLines(20))
	document.replace(t, "Round 0.", "Round 1.")
	read := countWholeReads(t)
	for index, test := range []struct {
		name, statement string
		whole           bool
	}{
		{name: "the row as the edit left it", statement: `select $1::uuid`},
		{name: "another reader's", statement: `update document_version_totals set reader_version = reader_version + 1 where artifact_id = $1`, whole: true},
		{name: "another text's", statement: `update document_version_totals set text_sha256 = sha256('another text') where artifact_id = $1`, whole: true},
		{name: "another block schema's", statement: `update document_version_totals set schema_digest = schema_digest || '0' where artifact_id = $1`, whole: true},
		{name: "an earlier update's", statement: `update document_version_totals set doc_update_version = doc_update_version - 1 where artifact_id = $1`, whole: true},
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

// A server of the release before writes versions and leaves the row as it stands.
//
//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestTheRowBesideAnOlderServersVersionIsNotUsed(t *testing.T) {
	for _, test := range []struct {
		name   string
		atHead bool
	}{
		{name: "the row as the older server leaves it"},
		{name: "the row moved to the end of the history, so that the text's digest alone differs", atHead: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := newClosedDocument(t, "Middle.\n\n"+numberedLines(20))
			document.replace(t, "Middle.", "Middle, changed.")
			left, held := document.reading(t)
			if !held {
				t.Fatal("the edit stored no reading")
			}
			document.replace(t, "Middle, changed.", "Middle, by an older server.")
			later, _ := document.reading(t)
			if later.through <= left.through {
				t.Fatalf("the older server's version ends at update %d, want it past %d", later.through, left.through)
			}
			if test.atHead {
				left.through = later.through
			}
			document.exec(t, `update document_version_totals set doc_update_version = $2, text_sha256 = $3, elements = $4, nodes = $5, cells = $6 where artifact_id = $1`,
				left.through, left.reading.TextSHA256, left.reading.Elements, left.reading.Nodes, left.reading.Cells)
			if sum := sha256.Sum256([]byte(document.text(t))); bytes.Equal(left.reading.TextSHA256, sum[:]) {
				t.Fatal("the row names the text that the older server wrote, so this tests nothing")
			}
			read := countWholeReads(t)
			document.replace(t, "Middle, by an older server.", "The end.")
			if want := []int{len(document.text(t))}; !slices.Equal(*read, want) {
				t.Errorf("the edit after the older server's version read whole texts of %v bytes back, want %v", *read, want)
			}
			document.requireWholeReading(t, "the edit after the older server's version")
		})
	}
}

func TestAnEditThatIsNotStoredStoresNoReading(t *testing.T) {
	t.Parallel()
	document := newClosedDocument(t, "Middle.\n\n- [ ] Done\n")
	errTaken := errors.New("the write is taken back")
	for _, stands := range []bool{false, true} {
		before, held := document.reading(t)
		if held != stands {
			t.Fatalf("the document has a stored reading: %t, want %t", held, stands)
		}
		if _, err := document.edit(t, model.EditOp{Op: "replace", Find: "Done", With: ""}); !isEditRefusal(err) {
			t.Fatalf("the edit that empties a task answered %v, want it refused", err)
		}
		loaded, err := loadEdit(context.Background(), document.service, document.id)
		if err != nil {
			t.Fatal(err)
		}
		if err := joinedWriteContext(loaded, document.service, func(ctx context.Context) error {
			if _, err := document.service.ApplyOps(ctx, document.id, []model.EditOp{{Op: "insert", After: "end", Markdown: "Added."}}, preloadedAgent, nil); err != nil {
				return err
			}
			if version, err := document.service.SnapshotVersion(ctx, document.id, preloadedAgent); err != nil || !version.Wrote {
				return fmt.Errorf("the edit wrote a version: %t, %w", version.Wrote, err)
			}
			return errTaken
		}); !errors.Is(err, errTaken) {
			t.Fatalf("the edit taken back answered %v, want %v", err, errTaken)
		}
		if after, held := document.reading(t); held != stands || !reflect.DeepEqual(after, before) {
			t.Errorf("the edits that were not stored left the reading %+v (%t), want %+v (%t)", after, held, before, stands)
		}
		if !stands {
			document.replace(t, "Middle.", "Middle, changed.")
		}
	}
}

func TestTheStoredReadingOfEachCorpusTextIsTheOneOfTheWholeText(t *testing.T) {
	t.Parallel()
	const parts = 8
	paths, err := filepath.Glob("../pmdoc/testdata/corpus/*.md")
	if err != nil || len(paths) == 0 {
		t.Fatalf("corpus: %v (%d documents)", err, len(paths))
	}
	service, logs := newClosedService(t)
	for part := range parts {
		t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
			t.Parallel()
			compared := 0
			for index := part; index < len(paths); index += parts {
				name := filepath.Base(paths[index])
				markdown, err := os.ReadFile(paths[index])
				if err != nil {
					t.Fatal(err)
				}
				document := closedDocument{service: service, logs: logs, id: createIssueDocument(t, service.store, part+1, "# First")}
				if err := joinedWrite(service, func(ctx context.Context) error {
					_, err := service.SeedText(ctx, document.id, string(markdown), model.Actor{Kind: "user", ID: "seed"})
					return err
				}); err != nil {
					continue
				}
				closeDocumentRoom(t, service, document.id)
				for _, op := range []model.EditOp{{Op: "insert", After: "end", Markdown: "Appended."}, {Op: "replace", Find: "Appended.", With: "Changed."}} {
					if _, err := document.edit(t, op); err != nil {
						break
					}
					if latestVersionMarkdown(t, service, document.id) != document.text(t) {
						break
					}
					if _, known := document.wholeReading(t); !known {
						break
					}
					document.requireWholeReading(t, name+", "+op.Op)
					compared++
				}
			}
			if least := len(paths) / parts; compared < least {
				t.Errorf("compared the readings of %d edits, want at least %d", compared, least)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest) and sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestEditsAnswerAlikeWithAndWithoutTheStoredReading(t *testing.T) {
	const seeds, edits = 6, 10
	read := countWholeReads(t)
	stored, spared := 0, 0
	bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
		service, logs := newClosedService(t)
		var answers []closedAnswer
		for seed := range uint64(seeds) {
			installCounterIDs(t, "block")
			g := &batchGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
			document := closedDocument{service: service, logs: logs, id: createIssueDocument(t, service.store, int(seed)+1, "# First"), forgets: forgets}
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
	if spared < seeds {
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
