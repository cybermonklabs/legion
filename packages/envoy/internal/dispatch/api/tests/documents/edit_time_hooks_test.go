//go:build !race && testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func stateWithDeletedText(t *testing.T, state []byte) []byte {
	t.Helper()
	doc := decodedState(t, state)
	text, typed := textsOf(doc.GetXmlFragment("prosemirror"))[0], docs.MaxUpdateItems()+1
	doc.Transact(func(transaction *crdt.Transaction) { text.Insert(transaction, 0, strings.Repeat("a", typed), nil) })
	doc.Transact(func(transaction *crdt.Transaction) { text.Delete(transaction, 0, typed) })
	grown := crdt.EncodeStateAsUpdateV1(doc, nil)
	read := decodedState(t, grown)
	var clocks uint64
	for _, length := range read.StateVector() {
		clocks += length
	}
	if structs := read.StructCount(); clocks <= uint64(docs.MaxUpdateItems()) || 10*structs > docs.MaxUpdateItems() {
		t.Fatalf("the history holds %d characters in %d items, want more characters than %d in far fewer items", clocks, structs, docs.MaxUpdateItems())
	}
	return grown
}

//nolint:paralleltest // it counts the decodes and renders of the whole process, which a test beside it would add to.
func TestAnEditDecodesAndRendersBeforeItsLock(t *testing.T) {
	const rows, edits = 40, 5
	rig := newEditRig(t, storetest.Open(t))
	changesCell := func(_ editedDocument, number int) editRequest {
		return editRequest{ops: replaces(rowText(number), fmt.Sprintf("done %03d", number))}
	}
	behindAnother := func(t *testing.T, document editedDocument, request editRequest) timedEdit {
		t.Helper()
		edit, _ := rig.editBehindAnother(t, document, request)
		return edit
	}
	for _, test := range []struct {
		name string
		edit func(document editedDocument, number int) editRequest
		send func(t *testing.T, document editedDocument, request editRequest) timedEdit
	}{
		{"a changed cell", changesCell, rig.edit},
		{"a changed cell after a wait for the lock", changesCell, behindAnother},
		{"an added row", func(_ editedDocument, number int) editRequest {
			return editRequest{ops: []model.EditOp{{Op: "insert", After: rowText(number), Markdown: rowLine(rows + number)}}}
		}, rig.edit},
		{"a conditional delete of a row", func(document editedDocument, _ int) editRequest {
			table := rig.blockWith(t, document, rowText(rows))
			op := model.EditOp{Op: "delete_row", Block: table, Index: json.RawMessage(strconv.Itoa(1))}
			return editRequest{ops: []model.EditOp{op}, guard: rig.guardInTable(t, document, op, table)}
		}, rig.edit},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := rig.upload(t, strings.ReplaceAll(test.name, " ", "-")+".md", rowsDocument(rows))
			rig.index(t)
			rig.replaceStored(t, document, stateWithDeletedText(t, rig.stored(t, document)))
			for number := 1; number <= edits; number++ {
				request := test.edit(document, number)
				stored := rig.storedBytes(t, document)
				edit := test.send(t, document, request)
				if number != 1 && number != edits {
					continue
				}
				if decoded := edit.allBytes(workDecode); decoded > stored {
					t.Errorf("edit %d decoded %d bytes, want its history of %d bytes at most once", number, decoded, stored)
				}
				for _, work := range []string{workDecode, workRender} {
					if before, under := edit.bytes(work, beforeTheLock), edit.bytes(work, underTheLock); before == 0 || under != 0 {
						t.Errorf("edit %d: the %s of whole documents takes %d bytes before the lock and %d under it, want some and none", number, work, before, under)
					}
				}
			}
		})
	}
}

//nolint:paralleltest // it counts the decodes and renders of the whole process, which a test beside it would add to.
func TestAnEditTakesOnlyTheRowsWrittenSinceItsLoad(t *testing.T) {
	rig := newEditRig(t, storetest.Open(t))
	for _, test := range []struct {
		name   string
		writes []model.EditOp
		keep   int
		texts  []string
		gone   []string
	}{
		{
			name:   "one",
			writes: replaces("The second place.", "The second place, written since."),
			texts:  []string{"The second place, written since."},
		},
		{
			name: "three",
			writes: []model.EditOp{
				{Op: "replace", Find: "The second place.", With: "The second place, written since."},
				{Op: "insert", After: "The third place.", Markdown: "A place added since."},
				{Op: "delete", Find: "The fourth place."},
			},
			texts: []string{"The second place, written since.", "A place added since."},
			gone:  []string{"The fourth place."},
		},
		{name: "compaction", keep: 1, texts: []string{"The second place.", "The fifth place, written before."}},
		{
			name:   "one beside a compaction of older rows",
			writes: replaces("The second place.", "The second place, written since."),
			keep:   2,
			texts:  []string{"The second place, written since.", "The fifth place, written before."},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := rig.upload(t, "since-"+test.name+".md",
				"# Since\n\nThe first place.\n\nThe second place.\n\nThe third place.\n\nThe fourth place.\n\nThe fifth place.\n")
			rig.index(t)
			rig.writes(t, document, replaces("The fifth place.", "The fifth place, written before.")...)()
			loadedAt, err := rig.head(document)
			if err != nil {
				t.Fatal(err)
			}
			between := func() {
				for _, op := range test.writes {
					rig.writes(t, document, op)()
				}
				if test.keep == 0 {
					return
				}
				writtenAt, err := rig.head(document)
				if err != nil {
					t.Error(err)
				}
				deleted, err := docs.NewPgVersioned(rig.database).Compact(context.Background(), document.id, test.keep)
				if err != nil || deleted == 0 {
					t.Errorf("the compaction in between folded %d rows (%v), want some", deleted, err)
				}
				if head, err := rig.head(document); err != nil || head != writtenAt {
					t.Errorf("the compaction left the head at %d (%v), want %d", head, err, writtenAt)
				}
				if oldest := apitest.CountRows(t, rig.database, `select min(version) from doc_updates where artifact_id = $1`, document.id); oldest != loadedAt {
					t.Errorf("the compaction left %d as the oldest row, want %d, the last that the edit loaded", oldest, loadedAt)
				}
			}

			edit := rig.edit(t, document, editRequest{ops: replaces("The first place.", "The first place, changed."), between: between})

			storedAt, err := rig.head(document)
			if err != nil {
				t.Fatal(err)
			}
			since := int(apitest.CountRows(t, rig.database, `
				select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1 and version > $2 and version < $3
			`, document.id, loadedAt, storedAt))
			if decoded := edit.bytes(workDecode, underTheLock); decoded > since || since > 0 && decoded == 0 {
				t.Errorf("the edit decoded %d bytes under its lock, want no more than the %d bytes of the rows written since its load", decoded, since)
			}
			if rendered := edit.bytes(workRender, underTheLock); rendered != 0 {
				t.Errorf("the edit rendered whole documents of %d bytes under its lock, want none", rendered)
			}
			rig.requireTexts(t, document, append(test.texts, "The first place, changed."), test.gone)
		})
	}
}

func (r *editRig) requireTexts(t *testing.T, document editedDocument, texts, gone []string) {
	t.Helper()
	stored := pmdoc.TextContent(treeOf(t, decodedState(t, r.stored(t, document))))
	missing := func(text string) bool { return !strings.Contains(stored, text) }
	if slices.ContainsFunc(texts, missing) || !allOf(gone, missing) {
		t.Errorf("the stored document reads %q, want it with %q and without %q", stored, texts, gone)
	}
}

func allOf(texts []string, holds func(text string) bool) bool {
	return !slices.ContainsFunc(texts, func(text string) bool { return !holds(text) })
}

func replaces(find, with string) []model.EditOp {
	return []model.EditOp{{Op: "replace", Find: find, With: with}}
}

func requireEditRefused(t *testing.T, what string, err error, code apicode.Code) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code.V1Name()) {
		t.Fatalf("%s: %v, want the refusal %s", what, err, code.V1Name())
	}
}

func newRebuildingEditRig(t *testing.T, customize ...func(*testserver.TestServerOptions)) (rig *editRig, rebuilds func(t *testing.T, document editedDocument, markdown string)) {
	t.Helper()
	database, tracer := storetest.Open(t), &editTracer{}
	customize = append(customize, func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.RoomQueryDeadline = true, clock.DeadlineAt(testwait.GiveUpAt(t))
	})
	var broken *apitest.InvalidLoadOnceStore
	rig = newEditRigOn(newEditServer(t, database, tracer, customize...), newEditServer(t, database, nil, append(slices.Clone(customize), func(options *testserver.TestServerOptions) {
		options.Persistence = func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		}
	})...), tracer)
	return rig, func(t *testing.T, document editedDocument, markdown string) {
		t.Helper()
		broken.FailNextLoad(document.id)
		rebuilt := apitest.DispatchRequest(t, rig.second.handler, http.MethodPost, "/api/v1/artifacts/"+document.id+"/rebuild", map[string]any{"markdown": markdown}, "alice")
		if rebuilt.Code != http.StatusOK {
			t.Fatalf("rebuild the document in between: status=%d body=%s", rebuilt.Code, rebuilt.Body.String())
		}
	}
}

func (r *editRig) editsAround(t *testing.T, document editedDocument, edit editRequest, meanwhile func()) error {
	t.Helper()
	return r.answerAround(t, document, edit, meanwhile).err
}

func (r *editRig) answerAround(t *testing.T, document editedDocument, edit editRequest, meanwhile func()) editAnswer {
	t.Helper()
	if err := r.documents.ArmLiveWritePause(document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("arm the pause before the lock: %v", err)
	}
	testcleanup.Add(t, func() { _, _ = r.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock) })
	answered := r.sends(t, document, edit)
	if err := r.documents.AwaitLiveWriteParked(testwait.Context(t), document.id, docs.PauseBeforeLock); err != nil {
		t.Fatalf("await the edit between its load and its lock: %v", err)
	}
	meanwhile()
	if released, err := r.documents.ReleaseLiveWritePause(document.id, docs.PauseBeforeLock); err != nil || !released {
		t.Fatalf("let the edit take its lock: released=%t, %v", released, err)
	}
	return testwait.Receive(t, "the answer to the edit", answered)
}

func TestAnEditOnAReplacedHistory(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, rebuilt string }{
		{"with the edit's place", "# Rebuilt\n\nThe first place.\n\nA line of the new history.\n"},
		{"without the edit's place", "# Rebuilt\n\nA line of the new history.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig, rebuilds := newRebuildingEditRig(t)
			document := rig.upload(t, "replaced.md", "# Replaced\n\nThe first place.\n\nA line of the old history.\n")
			var rebuilt []byte
			err := rig.editsAround(t, document, editRequest{ops: replaces("The first place.", "The first place, changed.")}, func() {
				rebuilds(t, document, test.rebuilt)
				rebuilt = rig.stored(t, document)
			})
			if strings.Contains(test.rebuilt, "The first place.") {
				if err != nil {
					t.Fatalf("the edit of a place that the new history holds: %v", err)
				}
				rig.requireTexts(t, document, []string{"The first place, changed.", "A line of the new history."}, []string{"A line of the old history."})
				return
			}
			requireEditRefused(t, "the edit of a place that the new history lacks", err, apicode.TargetNotFound)
			if !bytes.Equal(rig.stored(t, document), rebuilt) {
				t.Error("the refused edit changed the stored document")
			}
		})
	}
}

func typesInPage(t *testing.T, page *apitest.SyncedPeer, after, typed string) {
	t.Helper()
	page.Edit(t, func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, after, after+typed) {
			return fmt.Errorf("the page's document has no text %q", after)
		}
		return nil
	})
}

func (s *editServer) holdsTyping(t *testing.T, document editedDocument, page *apitest.SyncedPeer, after, typed string) {
	t.Helper()
	if err := s.documents.HoldRoomPersistence(document.id, time.Hour); err != nil {
		t.Fatalf("hold the page's typing back from the store: %v", err)
	}
	testcleanup.Add(t, func() { _ = s.documents.ReleaseRoomPersistenceHold(document.id) })
	typesInPage(t, page, after, " "+typed)
	s.awaitRoomText(t, document, typed)
}

func (s *editServer) storesTyping(t *testing.T, document editedDocument) {
	t.Helper()
	if err := s.documents.ReleaseRoomPersistenceHold(document.id); err != nil {
		t.Fatalf("let the store take the page's typing: %v", err)
	}
}

func (s *editServer) losesTyping(t *testing.T, document editedDocument) {
	t.Helper()
	failed := apitest.DispatchRequest(t, s.handler, http.MethodPut, "/api/v1/artifacts/_test/safe-delete",
		map[string]any{"fail_next_append": document.id}, "alice")
	if failed.Code != http.StatusNoContent {
		t.Fatalf("let the store of the page's typing fail: status=%d body=%s", failed.Code, failed.Body.String())
	}
	s.storesTyping(t, document)
	testwait.Until(t, "the failed room to close", func() (string, bool) {
		_, open := s.documents.ResidentRoomHead(document.id)
		return document.id, !open
	})
	if err := s.documents.IdleForTest(testwait.GiveUpContext(t)); err != nil {
		t.Fatalf("await the end of the failed room's close: %v", err)
	}
}

func (s *editServer) awaitRoomText(t *testing.T, document editedDocument, want string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the server's room to hold %q (the room's text)", want), func() (string, bool) {
		text, err := s.documents.Text(context.Background(), document.id)
		if err != nil {
			t.Fatalf("read the server's room: %v", err)
		}
		return text, strings.Contains(text, want)
	})
}

func TestAnEditKeepsWhatAPageTypedSinceItsLoad(t *testing.T) {
	t.Parallel()
	rig := newServerEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) { options.DocumentTestHooks = true })
	document := rig.upload(t, "typed.md", "# Typed\n\nThe first place.\n\nThe second place.\n")

	err := rig.editsAround(t, document, editRequest{ops: replaces("The first place.", "The changed place.")}, func() {
		page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
		testcleanup.Add(t, func() {
			if err := rig.documents.ReleaseRoomPersistenceHold(document.id); err != nil {
				t.Errorf("release the held room's persistence: %v", err)
			}
			if err := rig.documents.IdleForTest(testwait.GiveUpContext(t)); err != nil {
				t.Errorf("drain the held room before closing its page: %v", err)
			}
			page.CloseAndWait(t)
		})
		before := rig.stored(t, document)
		if err := rig.documents.HoldRoomPersistence(document.id, time.Hour); err != nil {
			t.Fatalf("hold what the server stores of its room: %v", err)
		}
		typesInPage(t, page, "The first place.", " Typed by the page.")
		rig.awaitRoomText(t, document, "Typed by the page.")
		if !bytes.Equal(rig.stored(t, document), before) {
			t.Fatal("the server stored the page's text, so the edit meets none that the store lacks")
		}
	})
	if err != nil {
		t.Fatalf("the edit of the place that the page typed after: %v", err)
	}
	rig.requireTexts(t, document, []string{"The changed place. Typed by the page."}, []string{"The first place."})
}

func TestAGuardSeesWhatAPageTypedSinceTheEditsCopy(t *testing.T) {
	t.Parallel()
	rig := newServerEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) { options.DocumentTestHooks = true })
	document := rig.upload(t, "guarded.md", "# Guarded\n\nThe first place.\n\nThe second place.\n")
	apitest.RunDocumentRoomSync(t, rig.database, rig.documents)
	page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
	testcleanup.Add(t, func() { page.CloseAndWait(t) })
	edit := editRequest{
		ops:   replaces("The first place.", "The changed place."),
		guard: rig.guard(t, document, editPlace{block: rig.blockWith(t, document, "The first place.")}),
	}

	err := rig.editsAround(t, document, edit, func() {
		typesInPage(t, page, "The first place.", " Typed by the page.")
		rig.awaitRoomText(t, document, "Typed by the page.")
	})

	requireEditRefused(t, "the guard read before the page typed", err, apicode.PreconditionFailed)
	rig.requireTexts(t, document, nil, []string{"The changed place."})
}

func TestAnEditsRemovalIsJudgedAgainstWhatAPageTypedSinceItsLoad(t *testing.T) {
	t.Parallel()
	const typed = "Typed by the page"
	titles := func(t *testing.T, page *apitest.SyncedPeer, block string) {
		t.Helper()
		callout, err := pmdoc.Parse(fmt.Sprintf(":::callout{#%s kind=\"note\" title=%q}\nThe first place.\n:::\n", block, typed))
		if err != nil {
			t.Fatalf("parse the page's callout: %v", err)
		}
		pmdoc.EnsureBlockIDs(callout)
		page.Edit(t, func(tree *pmdoc.Node) error {
			at := slices.IndexFunc(tree.Children, func(child *pmdoc.Node) bool { return child.ID() == block })
			if at < 0 {
				return fmt.Errorf("the page's document has no block %q", block)
			}
			tree.Children = slices.Replace(tree.Children, at, at+1, callout.Children...)
			return nil
		})
		page.Barrier(t)
	}
	for _, test := range []struct {
		name  string
		opens func(t *testing.T, rig *editRig, document editedDocument) (types func(t *testing.T, block string))
	}{
		{
			name: "the document open",
			opens: func(t *testing.T, rig *editRig, document editedDocument) func(*testing.T, string) {
				page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
				testcleanup.Add(t, func() { page.CloseAndWait(t) })
				return func(t *testing.T, block string) { titles(t, page, block) }
			},
		},
		{
			name: "the document closed",
			opens: func(_ *testing.T, rig *editRig, document editedDocument) func(*testing.T, string) {
				return func(t *testing.T, block string) {
					page := apitest.ConnectBrowserPeer(t, rig.second.documents, document.id)
					titles(t, page, block)
					page.CloseAndWait(t)
					if err := rig.second.documents.Evict(context.Background(), document.id); err != nil {
						t.Fatalf("close the page's room on the other server: %v", err)
					}
				}
			},
		},
	} {
		for _, types := range []bool{false, true} {
			name := test.name + ", nothing typed"
			if types {
				name = test.name + ", a title typed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newServerEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) { options.DocumentTestHooks = true })
				document := rig.upload(t, "removal.md", "# Removal\n\nThe first place.\n\nThe second place.\n")
				block := rig.blockWith(t, document, "The first place.")
				typesTitle := test.opens(t, rig, document)
				retype := editRequest{ops: []model.EditOp{{
					Op: "retype", Block: block, Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"warning"`)},
				}}}

				err := rig.editsAround(t, document, retype, func() {
					if types {
						typesTitle(t, block)
					}
				})

				text, readErr := rig.documents.Text(context.Background(), document.id)
				if readErr != nil {
					t.Fatalf("read the document after the edit: %v", readErr)
				}
				if !types {
					if err != nil || !strings.Contains(text, `kind="warning"`) {
						t.Fatalf("the edit of a paragraph that has no attributes: %v, and the document reads %q, want it retyped", err, text)
					}
					return
				}
				if want := fmt.Sprintf("answered %d %s:", apicode.PreconditionRequired.Status(), apicode.PreconditionRequired.Name()); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the edit that removes the page's title without a token: %v, want it %s", err, want)
				}
				if !strings.Contains(text, typed) || strings.Contains(text, `kind="warning"`) {
					t.Errorf("the document reads %q after the refusal, want the page's callout with its title %q", text, typed)
				}
			})
		}
	}
}

type editedVersion struct {
	markdown string
	authors  []string
}

func (s *editServer) versions(t *testing.T, document editedDocument) []editedVersion {
	t.Helper()
	rows, err := s.database.Pool.Query(context.Background(), `select markdown, authors from artifact_versions where artifact_id = $1 order by number`, document.id)
	if err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	defer rows.Close()
	var versions []editedVersion
	for rows.Next() {
		var version editedVersion
		var raw []byte
		var authors []model.Actor
		if err := rows.Scan(&version.markdown, &raw); err != nil {
			t.Fatalf("read a version: %v", err)
		}
		if err := json.Unmarshal(raw, &authors); err != nil {
			t.Fatalf("decode a version's authors: %v", err)
		}
		for _, author := range authors {
			version.authors = append(version.authors, author.Kind)
		}
		slices.Sort(version.authors)
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	return versions
}

func TestAnEditTakesWhatLandsBeforeItsLockWithoutACopy(t *testing.T) {
	t.Parallel()
	const changed, typed, written = "The first place, changed.", "Typed by the page.", "The third place, written on the other server."
	const agent, person = "session", "user"
	type between struct {
		rig      *editRig
		document editedDocument
		page     *apitest.SyncedPeer
		signals  *docstest.SignalWire
		rebuilds func(t *testing.T, document editedDocument, markdown string)
	}
	closes := func(t *testing.T, b between) {
		t.Helper()
		b.page.CloseAndWait(t)
		if err := b.rig.documents.Evict(context.Background(), b.document.id); err != nil {
			t.Fatalf("close the page's room: %v", err)
		}
	}
	rebuilds := func(t *testing.T, b between) {
		t.Helper()
		closes(t, b)
		b.rebuilds(t, b.document, "# Rebuilt\n\nThe first place.\n\n"+written+"\n")
	}
	for _, test := range []struct {
		name      string
		meanwhile func(t *testing.T, b between)
		closed    bool
		authors   map[string][]string
	}{
		{
			name:      "nothing typed",
			meanwhile: func(*testing.T, between) {},
			authors:   map[string][]string{changed: {agent}},
		},
		{
			name: "typing",
			meanwhile: func(t *testing.T, b between) {
				typesInPage(t, b.page, "The second place.", " "+typed)
				b.rig.awaitRoomText(t, b.document, typed)
			},
			authors: map[string][]string{changed: {agent, person}, typed: {agent, person}},
		},
		{
			name: "a write of the other server",
			meanwhile: func(t *testing.T, b between) {
				apitest.RunDocumentRoomSync(t, b.rig.database, b.rig.documents)
				apitest.RunDocumentRoomSync(t, b.rig.database, b.rig.second.documents)
				b.signals.AwaitReceiver(t, b.rig.documents.ProcessID())
				response := apitest.DispatchRequest(t, b.rig.second.handler, http.MethodPost, "/api/v1/artifacts/"+b.document.id+"/edits",
					map[string]any{"ops": replaces("The third place.", written)}, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("the write of the other server: status=%d body=%s", response.Code, response.Body.String())
				}
				b.rig.awaitRoomText(t, b.document, written)
			},
			authors: map[string][]string{changed: {agent}, written: {person}},
		},
		{
			name:      "the page closed",
			meanwhile: closes,
			authors:   map[string][]string{changed: {agent}},
		},
		{
			name: "the page closed and opened again",
			meanwhile: func(t *testing.T, b between) {
				closes(t, b)
				again := apitest.ConnectBrowserPeer(t, b.rig.documents, b.document.id)
				testcleanup.Add(t, func() { again.CloseAndWait(t) })
				typesInPage(t, again, "The second place.", " "+typed)
				b.rig.awaitRoomText(t, b.document, typed)
			},
			authors: map[string][]string{changed: {agent, person}, typed: {agent, person}},
		},
		{
			name: "a page opened the closed document", closed: true,
			meanwhile: func(t *testing.T, b between) {
				page := apitest.ConnectBrowserPeer(t, b.rig.documents, b.document.id)
				testcleanup.Add(t, func() { page.CloseAndWait(t) })
				typesInPage(t, page, "The second place.", " "+typed)
				b.rig.awaitRoomText(t, b.document, typed)
			},
			authors: map[string][]string{changed: {agent, person}, typed: {agent, person}},
		},
		{
			name:      "a rebuild",
			meanwhile: rebuilds,
			authors:   map[string][]string{changed: {agent}, written: {person}},
		},
		{
			name: "a rebuild, and the page opened again",
			meanwhile: func(t *testing.T, b between) {
				rebuilds(t, b)
				again := apitest.ConnectBrowserPeer(t, b.rig.documents, b.document.id)
				testcleanup.Add(t, func() { again.CloseAndWait(t) })
			},
			authors: map[string][]string{changed: {agent}, written: {person}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			signals := docstest.NewSignalWire()
			signals.Transport = roombus.None()
			rig, rebuilds := newRebuildingEditRig(t, func(options *testserver.TestServerOptions) { options.Rooms = signals })
			document := rig.upload(t, "open.md", "# Open\n\nThe first place.\n\nThe second place.\n\nThe third place.\n")
			var page *apitest.BrowserPeer
			if !test.closed {
				page = apitest.ConnectBrowserPeer(t, rig.documents, document.id)
				testcleanup.Add(t, func() { page.CloseAndWait(t) })
			}
			var copies, difference atomic.Int64
			testcleanup.Add(t, func() { rig.documents.OnForkPointPositionForTest(nil) })
			rig.documents.OnDifferenceTakenForTest(func(_ string, bytes int) { difference.Add(int64(bytes)) })

			err := rig.editsAround(t, document, editRequest{ops: replaces("The first place.", changed)}, func() {
				test.meanwhile(t, between{rig: rig, document: document, page: page, signals: signals, rebuilds: rebuilds})
				rig.documents.OnForkPointPositionForTest(func(room string) {
					if trace := rig.tracer.current.Load(); room == document.id && trace != nil && trace.holdsTheLock() {
						copies.Add(1)
					}
				})
			})
			if err != nil {
				t.Fatalf("the edit of the open document: %v", err)
			}
			if made := copies.Load(); made != 0 {
				t.Errorf("the edit copied the open document %d times under its lock, want none", made)
			}
			if asked, whole := difference.Load(), int64(len(rig.stored(t, document))); asked > 0 != test.closed || 2*asked > whole {
				t.Errorf("the edit took %d bytes of a stored document of %d as what its loaded one lacked; want some: %t, and less than half", asked, whole, test.closed)
			}
			var texts []string
			versions := rig.versions(t, document)
			for text, authors := range test.authors {
				texts = append(texts, text)
				first := slices.IndexFunc(versions, func(version editedVersion) bool { return strings.Contains(version.markdown, text) })
				if first < 0 || !slices.Equal(versions[first].authors, authors) {
					t.Errorf("the first version with %q is number %d of %+v, want it by %q", text, first+1, versions, authors)
				}
				if last := versions[len(versions)-1].markdown; !strings.Contains(last, text) {
					t.Errorf("the edit's version reads %q, want it with %q", last, text)
				}
			}
			rig.requireTexts(t, document, texts, []string{"The first place."})
		})
	}
}

//nolint:paralleltest // it counts the decodes and renders of the whole process, which a test beside it would add to.
func TestAnEditKeepsItsCopyOfARoomThatCloses(t *testing.T) {
	const changed, typed = "The first place, changed.", "Typed by the page."
	rig := newEditRig(t, storetest.Open(t), func(options *testserver.TestServerOptions) {
		options.DocumentTestHooks, options.TestHooks = true, true
	})
	closes := func(t *testing.T, document editedDocument, page *apitest.SyncedPeer) {
		t.Helper()
		page.CloseAndWait(t)
		if err := rig.documents.Evict(context.Background(), document.id); err != nil {
			t.Fatalf("close the page's room: %v", err)
		}
	}
	for _, test := range []struct {
		name      string
		types     bool
		meanwhile func(t *testing.T, document editedDocument, page *apitest.SyncedPeer)
		keeps     bool
		texts     []string
		gone      []string
	}{
		{name: "all of it stored at the copy", meanwhile: closes, keeps: true},
		{
			name:  "typing that was stored after the copy",
			types: true,
			meanwhile: func(t *testing.T, document editedDocument, page *apitest.SyncedPeer) {
				rig.storesTyping(t, document)
				closes(t, document, page)
			},
			keeps: true,
			texts: []string{typed},
		},
		{
			name:  "typing that was never stored",
			types: true,
			meanwhile: func(t *testing.T, document editedDocument, _ *apitest.SyncedPeer) {
				rig.losesTyping(t, document)
			},
			gone: []string{typed},
		},
		{
			name: "writes since the copy that were folded into the history",
			meanwhile: func(t *testing.T, document editedDocument, page *apitest.SyncedPeer) {
				closes(t, document, page)
				rig.writes(t, document, replaces("The third place.", "The third place, written since.")...)()
				rig.writes(t, document, replaces("The fourth place.", "The fourth place, written since.")...)()
				if folded, err := docs.NewPgVersioned(rig.database).Compact(context.Background(), document.id, 1); err != nil || folded == 0 {
					t.Fatalf("fold the history: %d rows, %v", folded, err)
				}
			},
			texts: []string{"The third place, written since.", "The fourth place, written since."},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := rig.upload(t, strings.ReplaceAll(test.name, " ", "-")+".md",
				"# Closed\n\nThe first place.\n\nThe second place.\n\nThe third place.\n\nThe fourth place.\n")
			rig.index(t)
			page := apitest.ConnectBrowserPeer(t, rig.documents, document.id)
			testcleanup.Add(t, func() { page.CloseAndWait(t) })
			copiedAt, err := rig.head(document)
			if err != nil {
				t.Fatal(err)
			}
			if test.types {
				rig.holdsTyping(t, document, page, "The second place.", typed)
			}

			answer := rig.answerAround(t, document, editRequest{ops: replaces("The first place.", changed)}, func() {
				test.meanwhile(t, document, page)
			})

			if answer.err != nil {
				t.Fatalf("the edit of the document whose room closed: %v", answer.err)
			}
			storedAt, err := rig.head(document)
			if err != nil {
				t.Fatal(err)
			}
			since := int(apitest.CountRows(t, rig.database, `
				select coalesce(sum(octet_length(update)), 0) from doc_updates where artifact_id = $1 and version > $2 and version < $3
			`, document.id, copiedAt, storedAt))
			decoded, rendered := answer.edit.bytes(workDecode, underTheLock), answer.edit.bytes(workRender, underTheLock)
			if test.keeps && (decoded > since || rendered != 0) {
				t.Errorf("the edit decoded %d bytes and rendered whole documents of %d under its lock, want at most the %d bytes of the rows written since its copy, and none",
					decoded, rendered, since)
			}
			if !test.keeps && rendered == 0 {
				t.Error("the edit rendered no whole document under its lock, want it to load the stored document in place of its copy")
			}
			rig.requireTexts(t, document, append(test.texts, changed), append(test.gone, "The first place."))
		})
	}
}

func TestAnEditAsksASilentOwnerOnce(t *testing.T) {
	t.Parallel()
	owner := newSilentOwner()
	rig := newServerEditRig(t, storetest.Open(t), owner.joins)
	document := rig.upload(t, "owned.md", "# Owned\n\nThe first place.\n\nThe second place.\n")
	owner.owns(t, rig.database, document)
	asked := owner.asked.Load()

	if _, err := rig.try(t, document, editRequest{ops: replaces("The first place.", "The changed place.")}); err != nil {
		t.Fatalf("the edit of a document whose owner answers nothing: %v", err)
	}
	if times := owner.asked.Load() - asked; times != 1 {
		t.Errorf("the edit asked the silent owner %d times, want once", times)
	}
	rig.requireTexts(t, document, []string{"The changed place."}, []string{"The first place."})
}
