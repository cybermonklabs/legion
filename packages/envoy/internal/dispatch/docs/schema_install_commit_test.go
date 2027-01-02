//go:build testhooks

package docs

import (
	"bytes"
	"cmp"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type commitNotePaths struct{ whole, spliced uint64 }

func commitNotePathsOf(service *Service) commitNotePaths {
	return commitNotePaths{whole: service.renderPaths.noteRendered.Load(), spliced: service.renderPaths.noteIncremental.Load()}
}

func watchCommitNotes(t *testing.T, service *Service, id string) <-chan []byte {
	t.Helper()
	notes := make(chan []byte, 8)
	service.OnCommitNoteForTest(func(room string, note []byte) {
		if room == id {
			notes <- bytes.Clone(note)
		}
	})
	testcleanup.Add(t, func() { service.OnCommitNoteForTest(nil) })
	return notes
}

// After an install that respells the callouts, the first browser commit beside them renders the
// document whole under the installed schema, once, and the next one splices onto that rendering.
// The first leaves the document's text as it was and changes no content, as such a commit does
// with no install before it; the second changes it. A read after both answers the installed
// schema's whole rendering.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABrowserCommitThatKeepsTheTextAfterARuntimeSchemaInstallChangesNoContent(t *testing.T) {
	database := serveCalloutKindUncreatable(t)
	service, _ := newTestServiceInstance(t, database)
	holdRoomsResident(t, service)
	id := createDocument(t, database, "# First")
	seedServiceText(t, service, id, calloutsDocument)
	peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
	room := peer.room()
	tree, err := service.liveTree(room)
	if err != nil {
		t.Fatalf("read the room's tree before the install: %v", err)
	}
	before := wholeSchemaInstallReading(t, "before the install", tree)
	installCreatableCalloutKind(t, service, database)
	requireInstallRespellsCallouts(t, tree, before)

	notes := watchCommitNotes(t, service, id)
	commit := func(stage string, edit func(tx *crdt.Transaction, outside *crdt.YXmlText)) (commitNoteJSON, commitNotePaths) {
		t.Helper()
		paths := commitNotePathsOf(service)
		peer.sync()
		outside := peer.text("Outside paragraph")
		peer.send(func(tx *crdt.Transaction) { edit(tx, outside) })
		note, err := decodeCommitNote(testwait.Receive(t, "the note of "+stage, notes))
		if err != nil {
			t.Fatal(err)
		}
		if len(note.Touched) == 0 {
			t.Fatalf("%s touched no block, so it proves nothing: %+v", stage, note)
		}
		after := commitNotePathsOf(service)
		return note, commitNotePaths{whole: after.whole - paths.whole, spliced: after.spliced - paths.spliced}
	}

	note, paths := commit("the commit that keeps the text", func(tx *crdt.Transaction, outside *crdt.YXmlText) {
		outside.Insert(tx, 0, "x", nil)
		outside.Delete(tx, 0, 1)
	})
	if note.ContentChanged {
		t.Errorf("the browser's commit that keeps the text after the install changed content: %+v", note)
	}
	if paths != (commitNotePaths{whole: 1}) {
		t.Errorf("the first commit after the install rendered whole %d times and spliced %d times, want one whole render and no splice", paths.whole, paths.spliced)
	}

	note, paths = commit("the commit that changes the text", func(tx *crdt.Transaction, outside *crdt.YXmlText) {
		outside.Insert(tx, len("Outside paragraph"), ", edited by a browser", nil)
	})
	if !note.ContentChanged {
		t.Errorf("the browser's commit that changes the text after the install changed no content: %+v", note)
	}
	if paths != (commitNotePaths{spliced: 1}) {
		t.Errorf("the second commit after the install rendered whole %d times and spliced %d times, want one splice and no whole render", paths.whole, paths.spliced)
	}
	waitForLandedAppends(t, service, id)
	requireResidentInstallReading(t, service, id, "a read after the two commits", room)
}

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestABrowserCommitAfterAnInstallThatKeepsTheSpellingChangesContentOnlyWithTheMarkdown(t *testing.T) {
	const (
		written = "# Title\n\nAlpha paragraph.\n"
		stored  = "Title\n=====\n\nAlpha paragraph.\n"
	)
	insertEmptyText := func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
		fragment.InsertText(tx, 1, crdt.NewYXmlText())
	}
	insertEmptyParagraph := func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
		paragraph := crdt.NewYXmlElement("paragraph")
		fragment.InsertElement(tx, 1, paragraph)
		paragraph.SetAttribute(tx, pmdoc.BlockIDAttr, "empty")
	}
	for _, row := range []struct {
		name          string
		setup, commit func(tx *crdt.Transaction, fragment *crdt.YXmlFragment)
		touched       []string
		want          string
		writer        int
	}{
		{
			name:    "inserts a block with no Markdown of its own",
			commit:  insertEmptyText,
			touched: []string{"inserted"},
			want:    written,
		},
		{
			name:  "deletes a block with no Markdown of its own",
			setup: insertEmptyText,
			commit: func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
				fragment.Delete(tx, 1, 1)
			},
			touched: []string{"deleted"},
			want:    written,
		},
		{
			name: "replaces a paragraph with one that reads the same",
			commit: func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) {
				fragment.Delete(tx, 1, 1)
				insertParagraphIn(tx, fragment, 1, "alpha-again", "Alpha paragraph.")
			},
			touched: []string{"deleted", "inserted"},
			want:    written,
		},
		{
			name:    "inserts an empty paragraph",
			commit:  insertEmptyParagraph,
			touched: []string{"inserted"},
			want:    "# Title\n\n\n\nAlpha paragraph.\n",
		},
		{
			name:    "inserts an empty paragraph in a text that the editor wrote",
			commit:  insertEmptyParagraph,
			touched: []string{"inserted"},
			want:    "# Title\n\n\n\nAlpha paragraph.\n",
			writer:  doctext.EditorWriter,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, installedSchema(t))
			service, id := newResidentReadService(t, written)
			peer := newRoomPeer(t, service, id, 1, reuseAlice, nil)
			if row.setup != nil {
				peer.send(func(tx *crdt.Transaction) { row.setup(tx, peer.fragment) })
			}
			waitForLandedAppends(t, service, id)
			var cursor int64
			if err := service.store.Pool.QueryRow(t.Context(), `
				update artifact_versions set markdown = $2, renderer_version = $3,
					doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
				where artifact_id = $1 returning doc_update_version
			`, id, stored, cmp.Or(row.writer, pmdoc.RendererVersion)).Scan(&cursor); err != nil {
				t.Fatalf("store the version in the other spelling: %v", err)
			}
			before, _ := newestVersion(t, service, id)
			served := string(pmdoc.SchemaJSON())
			installNow(t, service, stagedTypeSchema(t, "decision"))
			if string(pmdoc.SchemaJSON()) == served {
				t.Fatal("the install left the served schema as it was, so the commit follows no install")
			}
			if spelled, err := documentMarkdown(liveTree(t, service, id)); err != nil || spelled != written {
				t.Fatalf("after the install the document renders as %q (%v), want the spelling before it, %q", spelled, err, written)
			}

			notes := watchCommitNotes(t, service, id)
			peer.send(func(tx *crdt.Transaction) { row.commit(tx, peer.fragment) })
			note, err := decodeCommitNote(testwait.Receive(t, "the note of the browser's commit", notes))
			if err != nil {
				t.Fatal(err)
			}
			var touched []string
			for _, block := range note.Touched {
				touched = append(touched, block.Kind)
			}
			if !slices.Equal(touched, row.touched) {
				t.Fatalf("the commit touched %v, want %v", touched, row.touched)
			}
			if markdown, err := documentMarkdown(liveTree(t, service, id)); err != nil || markdown != row.want {
				t.Fatalf("the commit leaves the document rendering as %q (%v), want %q", markdown, err, row.want)
			}
			changes := row.want != written
			if note.ContentChanged != changes {
				t.Errorf("the commit's note says content changed: %t, want %t", note.ContentChanged, changes)
			}

			waitForLandedAppends(t, service, id)
			var appended, changed int
			if err := service.store.Pool.QueryRow(t.Context(), `
				select count(*), count(*) filter (where content_changed) from doc_updates where artifact_id = $1 and version > $2
			`, id, cursor).Scan(&appended, &changed); err != nil {
				t.Fatalf("read the commit's stored update: %v", err)
			}
			if appended != 1 || (changed > 0) != changes {
				t.Errorf("the commit stored %d updates, %d of them a content change; want one update, a content change: %t", appended, changed, changes)
			}
			settleCurrentGeneration(t, service, id)
			wantNumber, wantMarkdown := before, stored
			if changes {
				wantNumber, wantMarkdown = before+1, row.want
			}
			if number, markdown := newestVersion(t, service, id); number != wantNumber || markdown != wantMarkdown {
				t.Errorf("after the commit's settlement the latest version is %d\n  %q\nwant %d\n  %q", number, markdown, wantNumber, wantMarkdown)
			}
		})
	}
}
