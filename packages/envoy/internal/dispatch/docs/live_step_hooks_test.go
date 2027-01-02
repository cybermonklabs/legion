//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type standingDocument struct {
	seq     uint64
	state   []byte
	structs int
	parked  crdt.PendingStats
}

func standsNow(step *liveStep) (now standingDocument, still bool) {
	step.live.View(func(view *crdt.ApplyView) {
		now.seq, now.state = step.rendering.seq, view.EncodeStateAsUpdateV1()
	})
	now.structs, now.parked = step.live.StructCount(), step.live.PendingStats()
	return now, step.rendering.position(step.live) == now.seq
}

func checkStep(step *liveStep) (ended func()) {
	test := buildingTest()
	before, stood := standsNow(step)
	return func() {
		after, stands := standsNow(step)
		if stood && stands && before.seq == after.seq && !reflect.DeepEqual(before, after) {
			addKeptTreeProblem(fmt.Sprintf("%s: an edit left another document than it began with: %d bytes and %d items, and %d and %d before it",
				test, len(after.state), after.structs, len(before.state), before.structs))
		}
	}
}

func leavesOpenDocumentsUnchecked(service *Service) {
	service.checkKeptTree = nil
	service.commitHooks.aroundStep.Store(nil)
}

func (rig *openPageRig) requireOneDocument() {
	rig.t.Helper()
	waitForLandedAppends(rig.t, rig.service, rig.id)
	rig.page.sync()
	stored := documentOfStoredRows(rig.t, rig.service.store, rig.id)
	for _, held := range []struct {
		where string
		doc   *crdt.Doc
	}{{"the open document", rig.page.room()}, {"the page that had it open", rig.page.doc}} {
		if problem := copyDifference(held.doc, stored); problem != "" {
			rig.t.Errorf("%s and the stored document: %s", held.where, problem)
		}
	}
}

func stepsByClient(service *Service) map[crdt.ClientID]int {
	steps := map[crdt.ClientID]int{}
	hook := func(_ string, txn *crdt.Transaction) func() {
		before := txn.StateVector()
		return func() {
			for client, clock := range txn.StateVector() {
				if before[client] != clock {
					steps[client]++
				}
			}
		}
	}
	service.commitHooks.inStep.Store(&hook)
	return steps
}

// TestEachTryOfAnEditWritesAsAClientOfItsOwn ends the COMMIT of an edit in two ways, makes the same edit again, and
// then others, one of which finds the document changed under it. No two tries may have a client id in common, since a
// page or a server that holds the items of one would take those of the other for them. In the end the store, the open
// document, the page that had it open and a page that opens it hold one document.
func TestEachTryOfAnEditWritesAsAClientOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		wrap   func(pgx.Tx) pgx.Tx
		stored bool
	}{
		{name: "the COMMIT is refused", wrap: func(tx pgx.Tx) pgx.Tx { return refusedCommitTx{Tx: tx} }},
		{name: "the COMMIT lands and its answer is lost", wrap: func(tx pgx.Tx) pgx.Tx { return lostCommitAnswerTx{Tx: tx} }, stored: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			tries := stepsByClient(rig.service)
			tried := func(write *liveWrite) { tries[write.clientID]++ }

			loaded, err := loadEdit(context.Background(), rig.service, rig.id)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := rig.service.store.Pool.Begin(loaded)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			joined, ledger := rig.service.Join(loaded, row.wrap(tx))
			defer ledger.Discard()
			if _, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{replaced("Opening line.", "Opening line, once.")}, preloadedAgent, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.service.SnapshotVersion(joined, rig.id, preloadedAgent); err != nil {
				t.Fatal(err)
			}
			if err := ledger.Commit(loaded); err == nil {
				t.Fatal("the COMMIT of the first try answers no error")
			}
			ledger.Discard()
			if err := rig.service.warmLiveDocument(context.Background(), rig.id); err != nil {
				t.Fatalf("open the document again: %v", err)
			}

			if !row.stored {
				if err := rig.edit(context.Background(), nil, []model.EditOp{replaced("Opening line.", "Opening line, once.")}); err != nil {
					t.Fatalf("the same edit again: %v", err)
				}
			}
			typed := false
			rig.service.afterForkRead = onEach(rig.id, func() {
				if !typed {
					typed = true
					pageSwaps("Closing", "", "x")(rig.page)
				}
			})
			if err := rig.edit(context.Background(), func() { tried(rig.service.room(rig.id).liveWriter) },
				[]model.EditOp{replaced("red fox", "blue fox")}, []model.EditOp{replaced("old bridge", "new bridge")}); err != nil {
				t.Fatalf("two edits of one transaction beside a page that types: %v", err)
			}
			rig.service.afterForkRead = nil
			want := strings.NewReplacer("Opening line.", "Opening line, once.", "red fox", "blue fox", "old bridge", "new bridge", "Closing", "xClosing").Replace(foxText)

			if least := 4 - map[bool]int{true: 1}[row.stored]; len(tries) < least {
				t.Errorf("the tries wrote as %d clients, want at least %d", len(tries), least)
			}
			for client, times := range tries {
				if times != 1 {
					t.Errorf("%d tries wrote as the client %d, want one", times, client)
				}
			}
			rig.requireText(want)
			rig.requireOneDocument()
		})
	}
}

// TestAnEditThatRunsAgainWritesAsAnotherClient installs a block schema at the end of an edit's write, which runs again
// under it in the same transaction. The client of the first run wrote nothing that stands, and the second has its own.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAnEditThatRunsAgainWritesAsAnotherClient(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	rig := newOpenPageRig(t, foxText)
	steps, installs := stepsByClient(rig.service), 0
	rig.service.OnWriteSchemaCheckForTest(func() {
		if installs++; installs > 1 {
			return
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "note")); err != nil {
			t.Errorf("install a block schema while the edit runs: %v", err)
		}
	})
	testcleanup.Add(t, func() { rig.service.OnWriteSchemaCheckForTest(nil) })

	if err := rig.edit(context.Background(), nil, []model.EditOp{replaced("red fox", "blue fox")}); err != nil {
		t.Fatal(err)
	}

	if runs := slices.Sorted(maps.Values(steps)); !slices.Equal(runs, []int{1, 1}) {
		t.Errorf("the clients of the edit wrote %v times, want two that wrote once each", runs)
	}
	rig.requireText(strings.Replace(foxText, "red fox", "blue fox", 1))
	rig.requireOneDocument()
}

// TestAnEditThatEndsInTheMiddleOfItsWriteLeavesNothing ends the write of an edit by a panic, before its first change of
// the document, between two changes and after the last one. The edit answers an error, and neither the open document nor
// the store holds a part of it.
func TestAnEditThatEndsInTheMiddleOfItsWriteLeavesNothing(t *testing.T) {
	t.Parallel()
	ops := []model.EditOp{replaced("Opening line.", "Another opening."), replaced("red fox", "blue fox"), {Op: "insert", After: "end", Markdown: "- one\n- two\n"}}
	for _, at := range []string{"before the first change", "between two changes", "after the last change"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			pageTypesBefore("Closing", "line", "yes ")(rig.page)
			waitForLandedAppends(t, rig.service, rig.id)
			want := strings.Replace(foxText, "Closing line", "Closing yes line", 1)
			before := crdt.EncodeStateAsUpdateV1(rig.page.room(), nil)
			rows := len(storedUpdatesInOrder(t, rig.service.store, rig.id))
			last := 0
			hook := func(_ string, txn *crdt.Transaction) func() {
				changes := 0
				stop := pmdoc.BeforeChanges(txn, func(change int) {
					changes = change + 1
					if at == "before the first change" && change == 0 || at == "between two changes" && change == 2 {
						panic("the write ends here")
					}
				})
				return func() {
					stop()
					if last = changes; at == "after the last change" {
						panic("the write ends here")
					}
				}
			}
			rig.service.commitHooks.inStep.Store(&hook)
			err := rig.edit(context.Background(), nil, ops)
			rig.service.commitHooks.inStep.Store(nil)
			if err == nil || !strings.Contains(err.Error(), "document mutation panicked") {
				t.Fatalf("the edit ended with %v, want its panic", err)
			}
			if last < 1 {
				t.Fatalf("the write ended at its change %d, so nothing here is tested", last)
			}
			if after := crdt.EncodeStateAsUpdateV1(rig.page.room(), nil); !bytes.Equal(before, after) {
				t.Errorf("the open document encodes to %d bytes after the edit, and to %d before it", len(after), len(before))
			}
			if now := len(storedUpdatesInOrder(t, rig.service.store, rig.id)); now != rows {
				t.Errorf("the store holds %d rows after the edit, and %d before it", now, rows)
			}
			if failure := rig.service.roomFailure(rig.id); failure != nil {
				t.Errorf("the document that stands as before was given up: %v", failure)
			}
			rig.requireText(want)
			if err := rig.edit(context.Background(), nil, ops[:2]); err != nil {
				t.Fatalf("the next edit: %v", err)
			}
			rig.requireText(strings.NewReplacer("Opening line.", "Another opening.", "red fox", "blue fox").Replace(want))
			rig.requireOneDocument()
		})
	}
}

// TestAnOpenDocumentThatAFailedEditChangedIsLoadedAgain holds the server's own look at a document after an edit that
// failed in its write. Where the document is not as before, the server drops it and logs its id, and none of its text.
func TestAnOpenDocumentThatAFailedEditChangedIsLoadedAgain(t *testing.T) {
	t.Parallel()
	const client = crdt.ClientID(7430)
	writes := func(live *crdt.Doc, fragment *crdt.YXmlFragment) {
		other := live.Clone(crdt.WithClientID(client))
		before := other.StateVector()
		text := xmlTextUnder(other.GetXmlFragment(fragmentName))
		other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "secret", nil) })
		if err := crdt.ApplyUpdateV1(live, crdt.EncodeStateAsUpdateV1(other, before), nil); err != nil {
			panic(err)
		}
	}
	for _, row := range []struct {
		name    string
		changes func(live *crdt.Doc, fragment *crdt.YXmlFragment)
		failed  bool
	}{
		{name: "the document is as before"},
		{name: "the document holds items of the edit", changes: writes, failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, foxText)
			logs, logger := testLogger(slog.LevelInfo)
			rig.service.logger = logger
			live := rig.page.room()
			rendering := rig.service.renderingOf(live)
			live.View(func(*crdt.ApplyView) { rendering.keptTree() })
			if row.changes != nil {
				row.changes(live, rendering.fragment)
			}
			step := &liveStep{live: live, rendering: rendering, seq: rendering.position(live), structs: live.StructCount()}

			rig.service.checkStepUndone(rig.id, step, client)

			told := loggedLines(logs.String(), `msg="dispatch: an open document is not as it was before an edit that failed; it is loaded again"`)
			if failed := rig.service.srv.GetDoc(rig.id) != live || rig.service.roomFailure(rig.id) != nil; failed != row.failed || (len(told) == 1) != row.failed {
				t.Errorf("the document was given up: %t, with %d lines, want %t and one line for it: %q", failed, len(told), row.failed, told)
			}
			for _, line := range told {
				if !strings.Contains(line, rig.id) || strings.Contains(line, "secret") || strings.Contains(line, "fox") {
					t.Errorf("the line does not name the document alone: %s", line)
				}
			}
		})
	}
}

func xmlTextUnder(fragment *crdt.YXmlFragment) *crdt.YXmlText { return textsUnder(fragment, false)[0] }

type copiedEdit struct {
	name   string
	text   string
	before func(rig *openPageRig)
	during func(rig *openPageRig, joined context.Context) error
	ops    []model.EditOp
	guard  func(rig *openPageRig) *model.EditPrecondition
	again  accesslog.EditCase
	copies int
	want   string
}

// TestAnEditThatCopiesTheOpenDocumentNamesItsCase holds each case in which an edit of an open document still copies it,
// and that the edit's request line names the case. An edit of none of them copies nothing.
func TestAnEditThatCopiesTheOpenDocumentNamesItsCase(t *testing.T) {
	t.Parallel()
	fox := []model.EditOp{replaced("red fox", "blue fox")}
	blue := strings.Replace(foxText, "red fox", "blue fox", 1)
	for _, row := range []copiedEdit{
		{name: "no case", text: foxText, ops: fox, want: blue},
		{
			name: "the open document holds an update that waits", text: foxText, ops: fox, again: accesslog.EditWaitingUpdate, copies: 1, want: blue,
			before: func(rig *openPageRig) {
				other := crdt.New()
				array := other.GetArray("gap")
				other.Transact(func(txn *crdt.Transaction) { array.Insert(txn, 0, []any{1}) })
				missing := other.StateVector()
				other.Transact(func(txn *crdt.Transaction) { array.Insert(txn, 1, []any{2}) })
				if err := crdt.ApplyUpdateV1(rig.page.room(), crdt.EncodeStateAsUpdateV1(other, missing), nil); err != nil {
					rig.t.Fatal(err)
				}
			},
		},
		{
			name: "a block has no id of its own", text: foxText, ops: fox, again: accesslog.EditBlocksWithoutID, copies: 1, want: blue,
			before: func(rig *openPageRig) {
				rig.page.send(func(txn *crdt.Transaction) {
					rig.page.fragment.Children()[2].(*crdt.YXmlElement).DeleteAttribute(txn, pmdoc.BlockIDAttr)
				})
			},
		},
		{
			name: "an operation removes a row under a token", text: "| Key | Value |\n| --- | --- |\n| one | two |\n| three | four |\n",
			again: accesslog.EditTableRemoval, copies: 1, want: "| Key | Value |\n| --- | --- |\n| three | four |\n",
			guard: func(rig *openPageRig) *model.EditPrecondition {
				table := liveTree(rig.t, rig.service, rig.id).Children[0]
				token, err := nodeToken(table)
				if err != nil {
					rig.t.Fatal(err)
				}
				return &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: table.ID(), Token: token}}}
			},
		},
		{
			name: "the transaction had written the document before", text: foxText, ops: fox, again: accesslog.EditLaterWrite, copies: 1,
			want: strings.Replace(blue, "Opening", "First", 1),
			during: func(rig *openPageRig, joined context.Context) error {
				_, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{replaced("Opening", "First")}, preloadedAgent, nil)
				return err
			},
		},
		{
			name: "the transaction had read the document before", text: foxText, ops: fox, again: accesslog.EditNoOpenTree, copies: 1, want: blue,
			during: func(rig *openPageRig, joined context.Context) error {
				if _, err := rig.service.joinLiveWrite(joined, ledgerFrom(joined), rig.id); err != nil {
					return err
				}
				_, err := rig.service.joinRead(joined, rig.id)
				return err
			},
		},
		{
			name: "a page types before each write", text: foxText, ops: fox, again: accesslog.EditMovedDocument, copies: 1,
			want: strings.Replace(blue, "Closing", "xxxClosing", 1),
			before: func(rig *openPageRig) {
				typed := 0
				rig.service.afterForkRead = onEach(rig.id, func() {
					if typed++; typed <= stepTries {
						at := strings.Repeat("x", typed-1) + "Closing"
						pageTypesBefore(at, at, "x")(rig.page)
					}
				})
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOpenPageRig(t, row.text)
			if row.before != nil {
				row.before(rig)
			}
			waitForLandedAppends(t, rig.service, rig.id)
			var guard *model.EditPrecondition
			if row.guard != nil {
				guard = row.guard(rig)
				row.ops = []model.EditOp{{Op: "delete_row", Block: guard.Blocks[0].ID, Index: []byte("1")}}
			}
			copies := 0
			line := editRequestLine(t, clocktest.New(time.Now()), func(ctx context.Context) error {
				loaded, err := loadEdit(ctx, rig.service, rig.id)
				if err != nil {
					return err
				}
				return joinedWriteContext(loaded, rig.service, func(joined context.Context) error {
					rig.service.OnForkPointPositionForTest(func(string) { copies++ })
					defer rig.service.OnForkPointPositionForTest(nil)
					if row.during != nil {
						if err := row.during(rig, joined); err != nil {
							return err
						}
					}
					if _, err := rig.service.ApplyOps(joined, rig.id, row.ops, preloadedAgent, guard); err != nil {
						return err
					}
					_, err := rig.service.SnapshotVersion(joined, rig.id, preloadedAgent)
					return err
				})
			})
			rig.service.afterForkRead = nil
			again := ""
			if row.again != "" {
				again = "edit_again_under_lock=" + string(row.again)
			}
			named := slices.DeleteFunc(strings.Fields(line), func(field string) bool { return !strings.HasPrefix(field, "edit_again_under_lock=") })
			if got := strings.Join(named, " "); got != again || copies != row.copies {
				t.Errorf("the request line says %q and the edit copied the open document %d times, want %q and %d", got, copies, again, row.copies)
			}
			rig.page.sync()
			if stored := storedMarkdown(t, rig.service.store, rig.id); stored != row.want {
				t.Errorf("the store holds\n%s\nwant\n%s", stored, row.want)
			}
		})
	}
}

// TestTwoEditsAtOnceShareTheKeptBlockIDs begins two edits at one document. The first one adds a block and is refused,
// and a page adds another. Each later edit must know the ids of its own document alone.
func TestTwoEditsAtOnceShareTheKeptBlockIDs(t *testing.T) {
	t.Parallel()
	rig := newOpenPageRig(t, foxText)
	load := func() *preloadedEdit {
		loaded, err := loadEdit(context.Background(), rig.service, rig.id)
		if err != nil {
			t.Fatal(err)
		}
		return loaded.Value(preloadedEditKey{}).(*preloadedEdit)
	}
	requireOwn := func(which string, edit *preloadedEdit) {
		t.Helper()
		valid, err := pmdoc.ValidateDocument(edit.read.tree.Node(), "test")
		if err != nil {
			t.Fatal(err)
		}
		held, want := edit.read.tree.HeldBlockIDs(), valid.DistinctBlockIDs()
		if held == nil || !slices.Equal(held.ListForTest(), want.ListForTest()) {
			t.Errorf("%s holds other block ids than its document", which)
		}
	}
	first, second := load(), load()
	if first.read.tree.HeldBlockIDs() == nil || first.read.tree.HeldBlockIDs() != rig.service.renderingOf(rig.page.room()).tree.ids && second.read.tree.HeldBlockIDs() != rig.service.renderingOf(rig.page.room()).tree.ids {
		t.Error("the document keeps no list of its block ids for the next edit")
	}
	stop := errors.New("the edit is refused")
	if err := joinedWrite(rig.service, func(joined context.Context) error {
		if _, err := rig.service.ApplyOps(joined, rig.id, []model.EditOp{{Op: "insert", After: "start", Markdown: "An added line."}}, preloadedAgent, nil); err != nil {
			return err
		}
		return stop
	}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	requireOwn("the second edit", second)
	pageAddsParagraph(1, "A line of the page.")(rig.page)
	third := load()
	requireOwn("the edit after the page's new block", third)
	requireOwn("the first edit", first)
	requireOwn("the second edit, after the third", second)
	if err := rig.edit(context.Background(), nil, []model.EditOp{{Op: "insert", After: "end", Markdown: "The last line."}}); err != nil {
		t.Fatal(err)
	}
	rig.requireText("Opening line.\n\nA line of the page.\n\n" + foxBlock + "\n\nClosing line.\n\nThe last line.\n")
	requireOwn("the edit after the added block", load())
}
