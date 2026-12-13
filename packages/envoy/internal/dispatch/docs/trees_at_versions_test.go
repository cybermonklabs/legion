package docs

// The trees a document's versions fold to: each version of a seeded history folds to a tree whose render
// is that version's stored markdown; after a compaction, each version below the compaction's
// base comes back from the parse of its stored markdown; and a version whose stored markdown
// pmdoc refuses to parse comes back refused, with no tree.
//
// This is a head-only test: TreesAtVersions is a function of the head alone, with no behaviour at
// the base to compare against, so the file compiles at the base and the test fails there naming
// the method it cannot find (section 3's rule, the round-93 decision). It reaches the function
// through the exported method the head puts on *Service, found by reflection
// (callServiceHookForTest, edit_cost_helpers_test.go), and names no head-only symbol.
//
// The contract this test holds the head to, beside the ones edit_cost_helpers_test.go lists:
//
//   - StoredTreesForTest(artifactID string, versions []int) []byte: TreesAtVersions over the
//     document's versions, named by their own numbers and in the order asked for, as the JSON
//     array storedTreeCursor decodes:
//
//	[
//	  {"version": 1, "markdown": "# Spec\n", "from_markdown": false, "refused": ""},
//	  {"version": 2, "markdown": "", "from_markdown": true, "refused": "block HTML is not accepted by Proof"}
//	]
//
//     version is the version asked for, which stands at the cursor it records; markdown is the
//     render of the tree that cursor folded to, and the empty string where it folded to none;
//     from_markdown says the tree is the parse of that version's stored markdown rather than a
//     fold of the stored history, which is what a version below a compaction's base comes back
//     as, and what a version that records no cursor at all comes back as; refused is the text of
//     pmdoc's refusal of that markdown, and the empty string where it refused nothing. A refused
//     cursor carries no tree, so its markdown is empty and its refusal is not.

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedTreeCursor is one version's cursor as StoredTreesForTest answers it: the tests' own type,
// so no file of this package names a type only the head has.
type storedTreeCursor struct {
	Version      int    `json:"version"`
	Markdown     string `json:"markdown"`
	FromMarkdown bool   `json:"from_markdown"`
	Refused      string `json:"refused"`
}

// Each version of a document folds to a tree whose render is that version's stored markdown, and
// a version the compaction left below its base comes back as the parse of that markdown. This is
// a head-only test: at the base it fails naming the method the head holds and the base does not.
func TestTreesAtVersionsRenderEachVersionsMarkdown(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	// A history of agent and browser edits, one version each, and a document holding a
	// front-matter node that is not first among them: the versions a fold must come back from.
	// Each write answers the number of the version it wrote, which is what the folds are asked
	// for: the document already holds the version its creation wrote (newTestService), whose
	// markdown no write of this test replaces.
	seedServiceText(t, service, artifactID, "# Spec\n\nAlpha paragraph holds the words the edits rewrite.\n")
	var versions []int
	var stored []string
	write := func(ops []model.EditOp) {
		t.Helper()
		number, markdown := storedTreesVersion(t, service, artifactID, ops)
		versions, stored = append(versions, number), append(stored, markdown)
	}
	write(nil)
	write([]model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}})
	storedTreesBrowserEdit(t, service, artifactID, "Bravo paragraph the browser wrote stands under it.\n")
	write(nil)
	write([]model.EditOp{{Op: "insert", After: "end", Markdown: "Charlie paragraph the agent wrote closes it.\n"}})

	cursors := storedTrees(t, service, artifactID, versions)
	if len(cursors) != len(stored) {
		t.Fatalf("the folds answered %d cursors, want one per version of the %d the test wrote", len(cursors), len(stored))
	}
	for at, cursor := range cursors {
		if cursor.Version != versions[at] {
			t.Errorf("cursor %d stands at version %d, want version %d", at+1, cursor.Version, versions[at])
		}
		if cursor.Refused != "" {
			t.Errorf("version %d came back refused (%s), want the tree its stored markdown renders", cursor.Version, cursor.Refused)
			continue
		}
		if cursor.FromMarkdown {
			t.Errorf("version %d came back from markdown, want it folded from the stored history: nothing has compacted it", cursor.Version)
		}
		if cursor.Markdown != stored[at] {
			t.Errorf("version %d folds to a tree rendering\n%q\nwant its stored markdown\n%q", cursor.Version, cursor.Markdown, stored[at])
		}
	}

	// After a compaction keeping one update, every version below the compaction's base comes back
	// from the parse of its own stored markdown.
	if _, err := NewPgVersioned(service.store).Compact(context.Background(), artifactID, 1); err != nil {
		t.Fatalf("compact the document's history: %v", err)
	}
	compacted := storedTrees(t, service, artifactID, versions)
	if len(compacted) != len(stored) {
		t.Fatalf("after the compaction the folds answered %d cursors, want %d", len(compacted), len(stored))
	}
	fromMarkdown := 0
	for at, cursor := range compacted {
		if cursor.Refused != "" {
			t.Errorf("version %d came back refused after the compaction (%s), want its stored markdown's tree", cursor.Version, cursor.Refused)
			continue
		}
		if cursor.Markdown != stored[at] {
			t.Errorf("after the compaction version %d renders\n%q\nwant its stored markdown\n%q", cursor.Version, cursor.Markdown, stored[at])
		}
		if cursor.FromMarkdown {
			fromMarkdown++
		}
	}
	if fromMarkdown == 0 {
		t.Error("the compaction left no version below its base: every cursor folded from the stored history, so nothing here read a version back from its markdown")
	}

	// A version whose stored markdown pmdoc refuses to parse - an inline `<!--` that renders as
	// block HTML - comes back refused, with no tree.
	refused, refusedID := newTestService(t)
	refused.settle = stagedAhead
	seedServiceText(t, refused, refusedID, "Alpha paragraph.\n")
	storedTreesStoreMarkdown(t, refused, refusedID, "<!-- a comment the parse reads as block HTML\n")
	refusedCursors := storedTrees(t, refused, refusedID, []int{1})
	if len(refusedCursors) != 1 {
		t.Fatalf("the fold of the refused version answered %d cursors, want 1", len(refusedCursors))
	}
	refusedCursor := refusedCursors[0]
	if refusedCursor.Version != 1 {
		t.Errorf("the refused version fold answered version %d, want 1", refusedCursor.Version)
	}
	if refusedCursor.Refused == "" {
		t.Errorf("the version whose markdown pmdoc refuses came back as a tree rendering %q, want the refusal", refusedCursor.Markdown)
	}
	if refusedCursor.Markdown != "" {
		t.Errorf("the refused version came back with the markdown %q, want no tree", refusedCursor.Markdown)
	}
}

// storedTrees is TreesAtVersions over the document's versions, reached through the head's
// exported StoredTreesForTest method. At the base no such method exists, and the test says so:
// this test runs at the head alone.
func storedTrees(t *testing.T, service *Service, artifactID string, versions []int) []storedTreeCursor {
	t.Helper()
	method, held := serviceMethodForTest(service, "StoredTreesForTest")
	if !held {
		t.Fatalf("this tree's document service holds no StoredTreesForTest method: TreesAtVersions is the head's, and this test runs there")
	}
	if want := reflect.TypeOf(func(string, []int) []byte { return nil }); method.Type() != want {
		t.Fatalf("StoredTreesForTest is %v; this test's contract is %v", method.Type(), want)
	}
	values, _ := callServiceHookForTest(t, service, "StoredTreesForTest", artifactID, versions)
	if len(values) != 1 {
		t.Fatalf("StoredTreesForTest answered %d values, want the JSON of the cursors alone", len(values))
	}
	encoded, ok := values[0].Interface().([]byte)
	if !ok {
		t.Fatalf("StoredTreesForTest answered %v, want the JSON of the cursors as []byte", values[0].Type())
	}
	var cursors []storedTreeCursor
	if err := json.Unmarshal(encoded, &cursors); err != nil {
		t.Fatalf("decode the cursors %s: %v", encoded, err)
	}
	return cursors
}

// storedTreesVersion writes one version of the document - the operations', or a version of what
// the document holds now where there are none - and answers that version's number and the
// markdown it stored.
func storedTreesVersion(t *testing.T, service *Service, artifactID string, ops []model.EditOp) (int, string) {
	t.Helper()
	if len(ops) > 0 {
		if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
			t.Fatalf("the edit %v: %v", ops, err)
		}
	} else if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, artifactID, editCostActor)
		return err
	}); err != nil {
		t.Fatalf("write a version of the document: %v", err)
	}
	number := latestVersionNumber(t, service, artifactID)
	if number == 0 {
		t.Fatal("the document has no version after the write that should have written one")
	}
	return number, versionMarkdown(t, service.store, artifactID, number)
}

// storedTreesBrowserEdit appends one paragraph to the document's live tree, as a browser's
// keystrokes leave it, so the history the folds read holds a browser's update beside the agents'.
func storedTreesBrowserEdit(t *testing.T, service *Service, artifactID, paragraph string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		added, err := parseInput(paragraph)
		if err != nil {
			t.Fatalf("parse the browser's paragraph: %v", err)
		}
		tree.Children = append(tree.Children, added.Children...)
		return tree
	})
}

// storedTreesStoreMarkdown stores markdown as the document's version 1, as a version an older
// build wrote stands: the row alone, which a fold of it reads back through the parse.
func storedTreesStoreMarkdown(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
		on conflict (artifact_id, number) do update set markdown = excluded.markdown,
			document_token = null, renderer_version = null
	`, artifactID, markdown); err != nil {
		t.Fatalf("store the refused markdown as version 1: %v", err)
	}
}
