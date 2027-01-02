//go:build testhooks

package docs

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

func (d closedDocument) storeWholeReading(t *testing.T) {
	t.Helper()
	whole, known := d.wholeReading(t)
	if !known {
		t.Fatal("the document's text reads back otherwise, so it has no reading to store")
	}
	d.exec(t, `
		update document_version_totals set doc_update_version = $2, history_generation = $3, text_sha256 = $4, schema_digest = $5,
			renderer_version = $6, elements = $7, nodes = $8, cells = $9
		where artifact_id = $1
	`, whole.through, whole.generation, whole.reading.TextSHA256, whole.reading.SchemaDigest, whole.reading.RendererVersion,
		whole.reading.Elements, whole.reading.Nodes, whole.reading.Cells)
}

func (d closedDocument) moveReadingToTheHead(t *testing.T) {
	t.Helper()
	d.exec(t, `
		update document_version_totals set doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
		where artifact_id = $1
	`)
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest, pmdoc.CountPartReadsForTest).
func TestTheFirstEditOfAnOpenedDocumentReadsBackNoMoreThanThatOfAClosedOne(t *testing.T) {
	const rows, changed = 560, 47
	var table, plan, footnotes strings.Builder
	key := func(at int) string { return fmt.Sprintf("key-%04d", at) }
	row := func(at int, says string) string {
		return fmt.Sprintf("| %s | %s %s | `code` |", key(at), says, strings.Repeat("It goes on. ", 150))
	}
	table.WriteString("Before.\n\n| Key | What it says | Why |\n| --- | --- | --- |\n")
	for at := range rows {
		fmt.Fprintln(&table, row(at, "A row says **this**."))
	}
	plan.WriteString("Before.\n\n:::plan_task{#big}\n")
	footnotes.WriteString("It happens.[^note]\n\n")
	for at := range rows {
		fmt.Fprintf(&plan, "%s says **what** it says. %s\n\n", key(at), strings.Repeat("It goes on. ", 20))
		fmt.Fprintf(&footnotes, "%s says what it says, and why.[^why] %s\n\n", key(at), strings.Repeat("It goes on. ", 20))
	}
	plan.WriteString(":::\n\nAfter.\n")
	footnotes.WriteString("[^note]: Each line is a note.\n\n[^why]: Each line has a reason.\n")
	replaced := func(*pmdoc.Node) []model.EditOp {
		return []model.EditOp{{Op: "replace", Find: key(rows/2) + " says", With: "A passage says"}}
	}
	for _, test := range []struct {
		name, markdown string
		ops            func(tree *pmdoc.Node) []model.EditOp
	}{
		{"one cell of a large table", table.String(), func(*pmdoc.Node) []model.EditOp {
			return []model.EditOp{{Op: "replace", Find: key(rows / 2), With: "another key"}}
		}},
		{"96 operations on a large table", table.String(), func(tree *pmdoc.Node) []model.EditOp {
			ops := []model.EditOp{{Op: "insert", After: key(rows - 1), Markdown: row(rows, "A new row says this.") + "\n" + row(rows+1, "So does this.")}}
			for change := changed; change > 0; change-- {
				at := change * rows / (changed + 1)
				ops = append(ops, model.EditOp{Op: "insert", After: key(at), Markdown: row(at, "A changed row says this.")},
					model.EditOp{Op: "delete_row", Block: tree.Children[1].ID(), Index: json.RawMessage(strconv.Itoa(at + 1))})
			}
			return append(ops, model.EditOp{Op: "insert", After: "Before.", Markdown: "Between."})
		}},
		{"a child of a large plan task", plan.String(), replaced},
		{"a new child of a large plan task", plan.String(), func(*pmdoc.Node) []model.EditOp {
			return []model.EditOp{{Op: "insert", After: key(rows/2) + " says", Markdown: "A passage says."}}
		}},
		{"a paragraph with a footnote", footnotes.String(), replaced},
	} {
		t.Run(test.name, func(t *testing.T) {
			readBackBy := func(justOpened bool) (whole, all int64) {
				document := newClosedDocument(t, test.markdown)
				document.justOpened = justOpened
				document.requireWholeReading(t, "after the upload")
				ops := test.ops(persistedProofTree(t, document.service.store, document.id))
				var wholes, parts atomic.Int64
				defer pmdoc.CountReadBacksForTest(func(bytes int) { wholes.Add(int64(bytes)) })()
				defer pmdoc.CountPartReadsForTest(func(bytes int) { parts.Add(int64(bytes)) })()
				if outcome, err := document.edit(t, ops...); err != nil || !outcome.Changed || outcome.Applied != len(ops) {
					t.Fatalf("the edit of %d operations answered %+v, %v", len(ops), outcome, err)
				}
				return wholes.Load(), wholes.Load() + parts.Load()
			}
			_, closed := readBackBy(false)
			whole, opened := readBackBy(true)
			t.Logf("in a document of %d bytes, the edit reads %d back where the document is closed and %d where it was just opened", len(test.markdown), closed, opened)
			if whole != 0 || opened > closed || closed*2 > int64(len(test.markdown)) {
				t.Errorf("the edit reads %d bytes back where the document was just opened, %d of them of whole texts, and %d where it is closed; want no more, no whole text, and less than half of its %d bytes",
					opened, whole, closed, len(test.markdown))
			}
		})
	}
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestADocumentOpensWithTheReadingOfItsOwnStateAlone(t *testing.T) {
	const address = "https://a.example/x"
	schema, tighter := installedSchema(t), pmdoctest.CalloutContentSchema(t, pmdoc.BlockContentParagraphs)
	pmdoctest.UseBlockSchema(t, schema)
	install := func(t *testing.T) {
		t.Helper()
		if err := pmdoc.Install(tighter); err != nil {
			t.Error(err)
		}
	}
	for _, test := range []struct {
		name   string
		change func(t *testing.T, document closedDocument)
		starts bool
	}{
		{name: "nothing", change: func(*testing.T, closedDocument) {}, starts: true},
		{name: "a browser's change that leaves the text as it was and reads back otherwise", change: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
		}},
		{name: "an update that waits for another", change: func(t *testing.T, document closedDocument) {
			if _, err := NewPgVersioned(document.service.store).AppendUpdate(t.Context(), document.id, parkedUpdate(305)); err != nil {
				t.Fatalf("store an update that waits for another: %v", err)
			}
			document.moveReadingToTheHead(t)
		}},
		{name: "an edit that the server holds back", change: func(t *testing.T, document closedDocument) {
			persist := NewPgVersioned(document.service.store)
			loaded, err := persist.LoadRoom(t.Context(), document.id)
			if err != nil {
				t.Fatal(err)
			}
			page := copyPageDocument(t, loaded.Update, 72)
			text := xmlTextWithPrefix(t, page.GetXmlFragment(fragmentName), "Kept.")
			page.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Lost. ", nil) })
			lost := page.StateVector()
			page.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Still. ", nil) })
			if _, _, err := persist.AppendGuardedUpdate(t.Context(), document.id, BrowserUpdate{Update: crdt.EncodeStateAsUpdateV1(page, lost)}); err != nil {
				t.Fatalf("store an edit that the server holds back: %v", err)
			}
			document.moveReadingToTheHead(t)
		}},
		{name: "a history that holds the same text and replaces the first", change: func(t *testing.T, document closedDocument) {
			if err := RebuildStoredHistoryForTest(t.Context(), document.service.store, document.id, document.text(t)); err != nil {
				t.Fatal(err)
			}
			document.storeWholeReading(t)
			document.exec(t, `update document_version_totals set history_generation = history_generation - 1 where artifact_id = $1`)
		}},
		{name: "an install", change: func(t *testing.T, _ closedDocument) { install(t) }},
		{name: "an install while the room renders the document", change: func(t *testing.T, document closedDocument) {
			once := sync.OnceFunc(func() { install(t) })
			document.service.admissionRendered = func(string) { once() }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := pmdoc.Install(schema); err != nil {
				t.Fatal(err)
			}
			document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(20))
			document.requireWholeReading(t, "after the upload")
			test.change(t, document)
			if starts := document.open(t); starts != test.starts {
				t.Errorf("the opened document starts from a reading: %t, want %t", starts, test.starts)
			}
			closeDocumentRoom(t, document.service, document.id)
		})
	}
}

//nolint:paralleltest // it sets pmdoc's block ID generator (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestALoadBesideAWriteTakesTheReadingOfWhatItLoads(t *testing.T) {
	const address = "https://a.example/x"
	for _, test := range []struct {
		name          string
		before, write func(t *testing.T, document closedDocument)
		starts        bool
		excused       int
	}{
		{name: "the write makes the text read back otherwise", before: func(*testing.T, closedDocument) {}, write: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
		}, starts: true, excused: 1},
		{name: "the write makes the text read back again", before: func(t *testing.T, document closedDocument) {
			document.browserChanges(t, unlinkAddress(t, address))
		}, write: func(t *testing.T, document closedDocument) {
			linked, err := parseInput(address)
			if err != nil {
				t.Fatal(err)
			}
			document.browserChanges(t, func(tree *pmdoc.Node) { tree.Children[2].Children[0].Marks = linked.Children[0].Children[0].Marks })
			document.storeWholeReading(t)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			bothWays(t, func(t *testing.T, forgets bool) []closedAnswer {
				installCounterIDs(t, "block")
				document := newClosedDocument(t, "Middle.\n\nKept.\n\n"+address+"\n\n"+numberedLines(20))
				text := document.text(t)
				test.before(t, document)
				document.forgets, document.justOpened = forgets, true
				document.opened = func(starts bool) {
					if want := test.starts && !forgets; starts != want {
						t.Errorf("without its row %t, the opened document starts from a reading: %t, want %t", forgets, starts, want)
					}
				}
				writes := sync.OnceFunc(func() {
					test.write(t, document)
					if written := document.text(t); written != text {
						t.Errorf("the write leaves the text %q, want it as it was, %q", written, text)
					}
				})
				document.service.persistence.pgVersioned().beforeFold = func(string) { writes() }
				answer, changed := document.answer(t, model.EditOp{Op: "replace", Find: "Middle.", With: "Middle, changed."})
				if !changed || answer.excused != test.excused {
					t.Errorf("without its row %t, the edit logged %d blocks that already read back otherwise, want %d; it answered %s", forgets, answer.excused, test.excused, answer.outcome)
				}
				return []closedAnswer{answer}
			})
		})
	}
}
