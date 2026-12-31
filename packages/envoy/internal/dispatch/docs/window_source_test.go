package docs

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func namedBlocks(t *testing.T, markdown string, ids ...string) (string, []pmdoc.BlockOffset) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	rendered, blocks, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		t.Fatal(err)
	}
	if len(blocks) != len(ids) {
		t.Fatalf("%q holds %d blocks, and the case names %d", markdown, len(blocks), len(ids))
	}
	for index := range blocks {
		blocks[index].ID = ids[index]
	}
	return rendered, blocks
}

type blockNames struct {
	markdown string
	ids      []string
}

// TestWindowTextChoosesTheTextAndTheBlocksOfADocumentsWindows gives each source that a document can
// have to the one choice that the window pass and the membership repair share.
func TestWindowTextChoosesTheTextAndTheBlocksOfADocumentsWindows(t *testing.T) {
	t.Parallel()
	const first, both = "First paragraph.\n", "First paragraph.\n\nSecond paragraph.\n"
	const typed = both + "\nThird paragraph, typed later.\n"
	const unparsable = ":::callout{#b7 kind=\"note\" title=\"T\"}\n## Inside\n"
	const dashes, stars = "- alpha\n- beta\n", "* alpha\n* beta\n"
	const older, latest = 1, 2
	undecodable := errors.Join(ErrDocumentUnloadable, errors.New("the history does not decode"))
	for _, test := range []struct {
		name            string
		live            *blockNames
		unreadable      error
		settling, newer bool
		renderer        int
		stored          string
		version         int
		rows            blockNames
		text            string
		want            map[string]string
		refused         lastingRefusal
		fails           error
	}{
		{name: "the latest version, with another block ID in its index",
			live: &blockNames{both, []string{"a", "typed-again"}}, stored: both, version: latest, rows: blockNames{both, []string{"a", "b"}},
			text: both, want: map[string]string{"a": "First paragraph.", "typed-again": "Second paragraph."}},
		{name: "the latest version, declared by a newer build that writes the same text",
			live: &blockNames{first, []string{"a"}}, newer: true, stored: first, version: latest,
			text: first, want: map[string]string{"a": "First paragraph."}},
		{name: "the latest version as an earlier renderer wrote it, with another block ID in its index",
			live: &blockNames{looseList, []string{"list", "one", "two", "three"}}, renderer: pmdoc.RendererVersion - 1, stored: respelledLooseList, version: latest,
			rows: blockNames{looseList, []string{"list", "one", "two", "another"}},
			text: looseList, want: map[string]string{"list": strings.TrimSpace(looseList), "one": "first", "two": "second", "three": "third"}},
		{name: "the latest version as an earlier renderer wrote it, before its settlement", settling: true,
			live: &blockNames{looseList, []string{"list", "one", "two", "three"}}, renderer: pmdoc.RendererVersion - 1, stored: respelledLooseList, version: latest,
			rows: blockNames{looseList, []string{"list", "one", "two", "another"}},
			text: looseList, want: map[string]string{"list": strings.TrimSpace(looseList), "one": "first", "two": "second", "three": "third"}},
		{name: "a text ahead of the latest version", live: &blockNames{typed, []string{"a", "b", "c"}}, settling: true,
			stored: both, version: latest, rows: blockNames{both, []string{"a", "b"}},
			text: both, want: map[string]string{"a": "First paragraph.", "b": "Second paragraph."}},
		{name: "a text that is no version, with no settlement pending", live: &blockNames{typed, []string{"a", "b", "c"}},
			stored: both, version: older, rows: blockNames{first, []string{"a"}},
			text: both, want: map[string]string{"a": "First paragraph.", "b": "Second paragraph."}},
		{name: "a stored text in a spelling that this renderer does not write", live: &blockNames{dashes, []string{"list", "one", "two"}},
			renderer: pmdoc.RendererVersion, stored: stars, version: latest, rows: blockNames{dashes, []string{"list", "one", "two"}},
			text: dashes, want: map[string]string{"list": strings.TrimSpace(dashes), "one": "alpha", "two": "beta"}},
		{name: "no live state", stored: both, version: latest, rows: blockNames{both, []string{"a", "b"}},
			text: both, want: map[string]string{"a": "First paragraph.", "b": "Second paragraph."}},
		{name: "no live state, and an index of an earlier version", stored: both, version: older, rows: blockNames{first, []string{"a"}},
			text: both, want: map[string]string{"a": "First paragraph."}, refused: refusedUnnamed},
		{name: "a text ahead of the latest version that lost a block, and an index of an earlier version",
			live: &blockNames{first, []string{"a"}}, settling: true, stored: both, version: older, rows: blockNames{first, []string{"a"}},
			text: both, want: map[string]string{"a": "First paragraph."}, refused: refusedUnnamed},
		{name: "no live state, and a current index without blocks", stored: unparsable, version: latest, text: unparsable},
		{name: "a live document that does not decode, and a current index without blocks", unreadable: undecodable,
			stored: both, version: latest, text: both},
		{name: "a live document that does not decode", unreadable: undecodable, stored: both, version: latest,
			rows: blockNames{both, []string{"a", "b"}}, text: both, refused: refusedLoad},
		{name: "a current index with a block that the text does not hold", stored: both, version: latest,
			rows: blockNames{"First paragraph.\n\nAnother paragraph.\n", []string{"a", "b"}},
			text: both, want: map[string]string{"a": "First paragraph."}, refused: refusedIndex},
		{name: "no live state, and a current index without one of the blocks", stored: both, version: latest, rows: blockNames{first, []string{"a"}},
			text: both, want: map[string]string{"a": "First paragraph."}, refused: refusedUnnamed},
		{name: "a stored text that does not parse", live: &blockNames{first, []string{"a"}}, stored: unparsable, version: latest,
			rows: blockNames{first, []string{"a"}}, text: unparsable, refused: refusedParse},
		{name: "a stored text of a newer build", unreadable: undecodable, newer: true, stored: both, version: latest, fails: ErrDocNewerContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := windowSource{readErr: test.unreadable, settling: test.settling, stored: test.stored, number: latest, known: true, indexed: &test.version}
			if test.newer {
				source.declared = pmdoc.SchemaVersion() + 1
			}
			if test.renderer != 0 {
				source.renderer = &test.renderer
			}
			if test.live != nil {
				source.live, source.liveBlocks = namedBlocks(t, test.live.markdown, test.live.ids...)
				source.readable = true
				source.judged = judgeLive(source.live, source.stored, source.renderer, source.declared, source.settling)
			}
			if test.rows.markdown != "" {
				text, blocks := namedBlocks(t, test.rows.markdown, test.rows.ids...)
				for _, block := range blocks {
					source.rows = append(source.rows, indexedBlock{id: block.ID, typ: block.Type, sum: refs.BlockTextSum(text[block.From:block.To])})
				}
			}
			markdown, blocks, err := source.windowText()
			var refused lastingRefusal
			if errors.As(err, &refused); refused != test.refused || refused == "" && !errors.Is(err, test.fails) {
				t.Fatalf("the choice answered %v, want the reason %q or the error %v", err, test.refused, test.fails)
			}
			var named map[string]string
			for _, block := range blocks {
				if named == nil {
					named = map[string]string{}
				}
				named[block.ID] = markdown[block.From:block.To]
			}
			if markdown != test.text || !reflect.DeepEqual(named, test.want) {
				t.Errorf("the choice is %q with the paragraphs %v, want %q with %v", markdown, named, test.text, test.want)
			}
		})
	}
}

func TestTheWindowsCoverABlockOnceItsIDIsStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		store func(*testing.T, *Service, string)
	}{
		{"by the document's settlement", settleCurrentGeneration},
		{"by the close of its issue", func(t *testing.T, service *Service, _ string) {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error { return service.PrepareIssueClose(ctx, "CORE-1", nil) }); err != nil {
				t.Fatal(err)
			}
		}},
		{"by the backfill of block IDs", func(t *testing.T, service *Service, document string) {
			t.Helper()
			if report := service.backfillBlockIDs(t.Context(), document); report.Err != nil || report.Stamped != 1 {
				t.Fatalf("the backfill reports %+v, want one block ID stored", report)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			holdRoomsResident(t, service)
			document := writeIndexedDocument(t, database, service, "retyped", "First paragraph.\n\nLast paragraph.\n")
			settle(t, database, document)
			passWindows(t, service, document, "before the edit")

			retypeLastParagraph(t, service, document, func(*pmdoc.Node) string { return "" })
			oweWindows(t, database, document, "the edited document")
			passWindows(t, service, document, "with a block that has no ID")
			if covered := coveredBlocks(t, database, document); len(covered) != 1 {
				t.Fatalf("with a block that has no ID the windows cover %q, want the first paragraph alone", covered)
			}

			test.store(t, service, document)
			if !owesWindows(t, database, document) {
				t.Error("the write that stored the block ID left the document's windows unowed")
			}
			passWindows(t, service, document, "after the ID was stored")
			requireEveryBlockCovered(t, service, document, 2)
		})
	}
}

func oweWindows(t *testing.T, database *store.Store, document, name string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())
		where artifact_id = $1 returning true
	`, document).Scan(new(bool)); err != nil {
		t.Fatalf("mark %s owed its windows: %v", name, err)
	}
}

func owesWindows(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	owed, err := refs.DocumentsOwedWindows(t.Context(), database.Pool, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(owed, document)
}

func passWindows(t *testing.T, service *Service, document, when string) {
	t.Helper()
	if windowed, err := service.windowDocument(t.Context(), document); err != nil || !windowed {
		t.Fatalf("%s the pass answered %t, %v, want the windows written", when, windowed, err)
	}
	if owesWindows(t, service.store, document) {
		t.Errorf("%s the pass left the document owed", when)
	}
}

func coveredBlocks(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	return slices.Concat(slices.Collect(maps.Values(windowsOf(t, database, refs.DocumentWindowKind, document)))...)
}

func requireEveryBlockCovered(t *testing.T, service *Service, document string, want int) {
	t.Helper()
	_, blocks, err := service.TextWithBlocks(t.Context(), document)
	if err != nil || len(blocks) != want {
		t.Fatalf("the live document has the blocks %v (%v), want %d", blocks, err, want)
	}
	covered := coveredBlocks(t, service.store, document)
	for _, block := range blocks {
		if !slices.Contains(covered, block.ID) {
			t.Errorf("the windows cover %q, and not the live block %q", covered, block.ID)
		}
	}
}

func retypeLastParagraph(t *testing.T, service *Service, document string, id func(first *pmdoc.Node) string) {
	t.Helper()
	peer := newRoomPeer(t, service, document, 1, reuseAlice, nil)
	tree, err := treeOf(peer.doc)
	if err != nil {
		t.Fatal(err)
	}
	typed, err := pmdoc.Parse("Last paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	typed.Children[0].SetID(id(tree.Children[0]))
	tree.Children = append(tree.Children[:len(tree.Children)-1], typed.Children...)
	var updateErr error
	peer.send(func(txn *crdt.Transaction) { updateErr = pmdoc.Update(txn, peer.fragment, tree) })
	if updateErr != nil {
		t.Fatal(updateErr)
	}
	waitForLandedAppends(t, service, document)
}
