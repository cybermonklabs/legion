package docs

// The two readings of a document's stored state beside TreesAtVersions (docs/stored_states.go):
// the parse of the stored markdown of the version standing
// at a cursor, and the fold of the document's whole stored history at its newest stored update.
// The diagnostic of `envoy-dispatch agent-edit-share` reads each state it cannot flag through
// the first, and what the document holds today through the second.
//
// This is a head-only test: both functions are the head's, with no behaviour at the base to
// compare against, so the file compiles at the base and the test fails there naming the method
// it cannot find (section 3's rule, the round-93 decision). It reaches them through the
// exported methods the head puts on *Service, found by reflection (callServiceHookForTest,
// edit_cost_helpers_test.go), and names no head-only symbol.
//
// The contract this test holds the head to, beside the ones edit_cost_helpers_test.go lists:
//
//   - StoredMarkdownTreesForTest(artifactID string, cursors []int64) []byte: the states read
//     back from the stored version markdown at each of the cursors, in the order asked for, as
//     the JSON array storedStateCursor decodes:
//
//	[
//	  {"cursor": 3, "markdown": "# Spec\n", "from_markdown": true, "refused": ""},
//	  {"cursor": 9, "markdown": "", "from_markdown": false, "refused": ""}
//	]
//
//     cursor is the stored update asked for; markdown is the render of the tree the stored
//     markdown of the version standing there parsed to, and the empty string where no tree came
//     back; from_markdown says a version stood there, which every cursor whose markdown was read
//     comes back as, whatever the fold of the stored updates would have reached; refused is
//     pmdoc's refusal of that markdown, and the empty string where it refused nothing. A cursor
//     no version stands at comes back with no markdown and no refusal.
//
//   - CurrentStoredTreeForTest(artifactID string) []byte: the same array holding the one state
//     the document's stored history folds to at its newest stored update, which is the cursor it
//     comes back at (0 where the document holds no stored update). It reads no version's
//     markdown, so from_markdown is false, and refused carries the refusal of an update the fold
//     could not apply.

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedStateCursor is one state as the two hooks answer it: the tests' own type, so no file of
// this package names a type only the head has.
type storedStateCursor struct {
	Cursor       int64  `json:"cursor"`
	Markdown     string `json:"markdown"`
	FromMarkdown bool   `json:"from_markdown"`
	Refused      string `json:"refused"`
}

// The markdown read of a cursor is the parse of the stored markdown of the version standing
// there, and the current state is the fold of the stored history through its newest update,
// which this fixture's front-matter node makes differ from that parse. This is a head-only
// test: at the base it fails naming the methods the head holds and the base does not.
func TestTheStoredMarkdownAndTheCurrentFoldOfADocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	seedServiceText(t, service, artifactID, "# Spec\n\nAlpha paragraph holds the words the edits rewrite.\n")
	plain, plainMarkdown := storedTreesVersion(t, service, artifactID, nil)
	// A browser's change holding text the renderer writes as it stands: a front-matter node
	// that is not the document's first block, which no parse of the version's markdown reads
	// back as one (pmdoc.VerbatimTextCause). It is what makes the fold and the parse differ.
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type:     "frontmatter",
			Children: []*pmdoc.Node{{Type: "text", Text: "---\nkey: value\n---"}},
		})
		pmdoc.EnsureBlockIDs(tree)
		return tree
	})
	respelled, respelledMarkdown := storedTreesVersion(t, service, artifactID, nil)
	cursors := storedStateVersionCursors(t, service, artifactID)
	if cursors[plain] == cursors[respelled] {
		t.Fatalf("both versions record the stored update %d: the browser's change reached no stored update of its own", cursors[plain])
	}

	// Each cursor's markdown read is the parse of that version's own stored markdown, marked
	// from_markdown whatever the fold of the stored updates reaches there.
	read := storedMarkdownTrees(t, service, artifactID, []int64{cursors[plain], cursors[respelled]})
	if len(read) != 2 {
		t.Fatalf("the markdown read of two cursors answered %d states", len(read))
	}
	for at, stored := range []string{plainMarkdown, respelledMarkdown} {
		state := read[at]
		if state.Refused != "" {
			t.Errorf("the markdown read at cursor %d came back refused (%s), want the parse of that version's stored markdown", state.Cursor, state.Refused)
			continue
		}
		if !state.FromMarkdown {
			t.Errorf("the state read at cursor %d is not marked from_markdown, and its tree is that cursor's stored markdown parsed", state.Cursor)
		}
		if parsed := renderOfTheParse(t, stored); state.Markdown != parsed {
			t.Errorf("the markdown read at cursor %d renders\n%q\nwant the parse of that version's stored markdown\n%q", state.Cursor, state.Markdown, parsed)
		}
	}

	// The current state is the fold of the stored history at its newest update - the tree
	// TreesAtVersions folds at that cursor, which is the markdown the newest version stored -
	// and never a version's markdown: the front-matter node this document holds parses back as
	// a rule and the lines after it, so the two readings of that cursor differ.
	current := currentStoredTree(t, service, artifactID)
	if current.Refused != "" {
		t.Fatalf("the current state came back refused (%s), want the fold of the stored history", current.Refused)
	}
	if current.FromMarkdown {
		t.Error("the current state is marked from_markdown: it is folded from the stored updates, and no version's markdown is read for it")
	}
	if current.Cursor != cursors[respelled] {
		t.Errorf("the current state stands at update %d, want the newest stored update %d, which the newest version records", current.Cursor, cursors[respelled])
	}
	folded := storedTrees(t, service, artifactID, []int{respelled})
	if len(folded) != 1 {
		t.Fatalf("the fold of the newest version answered %d states", len(folded))
	}
	if current.Markdown != folded[0].Markdown {
		t.Errorf("the current state renders\n%q\nwant the tree folded through the newest update\n%q", current.Markdown, folded[0].Markdown)
	}
	if current.Markdown != respelledMarkdown {
		t.Errorf("the current state renders\n%q\nwant the markdown the newest version stored\n%q", current.Markdown, respelledMarkdown)
	}
	if current.Markdown == read[1].Markdown {
		t.Errorf("the current state renders what the parse of the newest version's markdown does (%q): this fixture's front-matter node, which is not the document's first block, makes the two readings differ", current.Markdown)
	}

	// A cursor no version stands at has no markdown to read back, and that is no refusal.
	above := cursors[respelled] + 1
	missing := storedMarkdownTrees(t, service, artifactID, []int64{above})
	if len(missing) != 1 {
		t.Fatalf("the markdown read at cursor %d answered %d states, want 1", above, len(missing))
	}
	missingState := missing[0]
	if missingState.Cursor != above {
		t.Errorf("the markdown read at cursor %d answered cursor %d, want %d", above, missingState.Cursor, above)
	}
	if missingState.Markdown != "" || missingState.Refused != "" || missingState.FromMarkdown {
		t.Errorf("the markdown read at cursor %d, which no version stands at, came back markdown=%q from_markdown=%t refused=%q, want no state at all",
			missingState.Cursor, missingState.Markdown, missingState.FromMarkdown, missingState.Refused)
	}

	// A document the store holds no update of folds to no current state, at the cursor 0.
	empty := createDocument(t, service.store, "# A document no room has opened\n")
	if state := currentStoredTree(t, service, empty); state.Cursor != 0 || state.Markdown != "" || state.Refused != "" {
		t.Errorf("the current state of a document with no stored update came back cursor=%d markdown=%q refused=%q, want no state at the cursor 0",
			state.Cursor, state.Markdown, state.Refused)
	}

	// Markdown pmdoc refuses to parse - an inline `<!--` that reads back as block HTML - comes
	// back carrying its refusal, with no tree.
	refusedService, refusedID := newTestService(t)
	refusedService.settle = stagedAhead
	seedServiceText(t, refusedService, refusedID, "Alpha paragraph.\n")
	storedTreesStoreMarkdown(t, refusedService, refusedID, "<!-- a comment the parse reads as block HTML\n")
	refusedCursors := storedStateVersionCursors(t, refusedService, refusedID)
	refusedRead := storedMarkdownTrees(t, refusedService, refusedID, []int64{refusedCursors[1]})
	if len(refusedRead) != 1 {
		t.Fatalf("the markdown read of refused cursor %d answered %d states, want 1", refusedCursors[1], len(refusedRead))
	}
	refusedState := refusedRead[0]
	if refusedState.Cursor != refusedCursors[1] {
		t.Errorf("the refused cursor read answered cursor %d, want %d", refusedState.Cursor, refusedCursors[1])
	}
	if refusedState.Refused == "" {
		t.Errorf("the cursor whose stored markdown pmdoc refuses came back as a tree rendering %q, want the refusal", refusedState.Markdown)
	}
	if refusedState.Markdown != "" {
		t.Errorf("the refused cursor came back with the markdown %q, want no tree", refusedState.Markdown)
	}
	if !refusedState.FromMarkdown {
		t.Error("the refused cursor is not marked from_markdown, and the refusal is of the markdown a version stored there")
	}
}

// storedMarkdownTrees is MarkdownTreesAtVersions over cursors, reached through the head's
// exported StoredMarkdownTreesForTest method.
func storedMarkdownTrees(t *testing.T, service *Service, artifactID string, cursors []int64) []storedStateCursor {
	t.Helper()
	return storedStatesThroughHook(t, service, "StoredMarkdownTreesForTest",
		reflect.TypeOf(func(string, []int64) []byte { return nil }), artifactID, cursors)
}

// currentStoredTree is CurrentStoredTree of the document, reached through the head's exported
// CurrentStoredTreeForTest method.
func currentStoredTree(t *testing.T, service *Service, artifactID string) storedStateCursor {
	t.Helper()
	states := storedStatesThroughHook(t, service, "CurrentStoredTreeForTest",
		reflect.TypeOf(func(string) []byte { return nil }), artifactID)
	if len(states) != 1 {
		t.Fatalf("CurrentStoredTreeForTest answered %d states, want the document's one current state", len(states))
	}
	return states[0]
}

// storedStatesThroughHook calls the head's hook name, whose type is want, and decodes the states
// it answers. At the base no such method exists, and the test says so: this test runs at the
// head alone.
func storedStatesThroughHook(t *testing.T, service *Service, name string, want reflect.Type, args ...any) []storedStateCursor {
	t.Helper()
	method, held := serviceMethodForTest(service, name)
	if !held {
		t.Fatalf("this tree's document service holds no %s method: the readings of a document's stored state beside TreesAtVersions are the head's, and this test runs there", name)
	}
	if method.Type() != want {
		t.Fatalf("%s is %v; this test's contract is %v", name, method.Type(), want)
	}
	values, _ := callServiceHookForTest(t, service, name, args...)
	if len(values) != 1 {
		t.Fatalf("%s answered %d values, want the JSON of the states alone", name, len(values))
	}
	encoded, ok := values[0].Interface().([]byte)
	if !ok {
		t.Fatalf("%s answered %v, want the JSON of the states as []byte", name, values[0].Type())
	}
	var states []storedStateCursor
	if err := json.Unmarshal(encoded, &states); err != nil {
		t.Fatalf("decode the states %s: %v", encoded, err)
	}
	return states
}

// storedStateVersionCursors is the stored update each version of the document records
// (artifact_versions.doc_update_version), by the version's own number.
func storedStateVersionCursors(t *testing.T, service *Service, artifactID string) map[int]int64 {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select number, doc_update_version from artifact_versions where artifact_id = $1 order by number
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	defer rows.Close()
	cursors := map[int]int64{}
	for rows.Next() {
		var number int
		var cursor int64
		if err := rows.Scan(&number, &cursor); err != nil {
			t.Fatalf("scan a document version: %v", err)
		}
		cursors[number] = cursor
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's versions: %v", err)
	}
	return cursors
}

// renderOfTheParse is the render of the tree pmdoc parses markdown back to, which is what a
// state read back from a version's stored markdown holds.
func renderOfTheParse(t *testing.T, markdown string) string {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse the stored markdown %q: %v", markdown, err)
	}
	rendered, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the parse of the stored markdown %q: %v", markdown, err)
	}
	return rendered
}
