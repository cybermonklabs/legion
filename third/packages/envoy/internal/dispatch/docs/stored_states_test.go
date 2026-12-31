package docs

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type versionedState struct {
	cursor   int64
	markdown string
}

func versionedStates(t *testing.T, service *Service, artifactID string) []versionedState {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select doc_update_version, markdown from artifact_versions where artifact_id = $1 and number > 1 order by number
	`, artifactID)
	if err != nil {
		t.Fatalf("read the versions: %v", err)
	}
	defer rows.Close()
	var states []versionedState
	for rows.Next() {
		var state versionedState
		if err := rows.Scan(&state.cursor, &state.markdown); err != nil {
			t.Fatalf("scan a version: %v", err)
		}
		states = append(states, state)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions: %v", err)
	}
	return states
}

func requireStoredTree(t *testing.T, what string, state StoredTree, want versionedState, fromMarkdown bool) {
	t.Helper()
	if state.Cursor != want.cursor || state.Refused != "" || state.Tree == nil || state.FromMarkdown != fromMarkdown {
		t.Fatalf("%s: cursor=%d tree=%t from markdown=%t refused=%q, want a tree at %d, from markdown=%t",
			what, state.Cursor, state.Tree != nil, state.FromMarkdown, state.Refused, want.cursor, fromMarkdown)
	}
	markdown, err := documentMarkdown(state.Tree)
	if err != nil {
		t.Fatalf("%s: render the tree: %v", what, err)
	}
	if markdown != want.markdown {
		t.Errorf("%s renders\n%q\nwant\n%q", what, markdown, want.markdown)
	}
}

func TestTheStoredStatesOfADocumentAreItsVersionsTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Spec\n\nAlpha paragraph holds the words.\n")
	settleNow(service, artifactID)
	if err := joinedWrite(service, applyOps(service, artifactID, model.Actor{Kind: "user", ID: "alice"},
		model.EditOp{Op: "replace", Find: "holds the words", With: "now holds the words"})); err != nil {
		t.Fatalf("edit the document: %v", err)
	}
	settleNow(service, artifactID)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type:     "frontmatter",
			Children: []*pmdoc.Node{{Type: "text", Text: "---\nkey: value\n---"}},
		})
		pmdoc.EnsureBlockIDs(tree)
		return tree
	})
	settleNow(service, artifactID)
	versions := versionedStates(t, service, artifactID)
	if len(versions) != 3 {
		t.Fatalf("the document has the versions %+v after its first, want three", versions)
	}
	plain, last := versions[1], versions[2]
	cursors := []int64{last.cursor, versions[0].cursor, plain.cursor, last.cursor}

	folded, err := TreesAtVersions(ctx, service.store.Pool, artifactID, cursors)
	if err != nil || len(folded) != len(cursors) {
		t.Fatalf("read the states: %d of them, %v", len(folded), err)
	}
	for at, want := range []versionedState{last, versions[0], plain, last} {
		requireStoredTree(t, "a folded state", folded[at], want, false)
	}

	parsed, err := MarkdownTreesAtVersions(ctx, service.store.Pool, artifactID, []int64{plain.cursor, last.cursor, last.cursor + 1})
	if err != nil {
		t.Fatalf("read the states from the versions' markdown: %v", err)
	}
	requireStoredTree(t, "a parsed state", parsed[0], plain, true)
	if parsed[1].Tree == nil || parsed[1].Markdown != last.markdown || parsed[1].OtherRenderer {
		t.Fatalf("the parsed state of the last version is %+v, want its stored markdown and this renderer's stamp", parsed[1])
	}
	if markdown, err := documentMarkdown(parsed[1].Tree); err != nil || markdown == last.markdown {
		t.Errorf("the front matter that is not the first block parsed back to %q (%v), want another text than the tree's own", markdown, err)
	}
	if missing := parsed[2]; missing.Tree != nil || missing.FromMarkdown || missing.Refused != "" || missing.Markdown != "" {
		t.Errorf("a cursor with no version has the state %+v, want none", missing)
	}

	current, err := CurrentStoredTree(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	requireStoredTree(t, "the current state", current, last, false)

	if _, err := NewPgVersioned(service.store).Compact(ctx, artifactID, 1); err != nil {
		t.Fatalf("compact the document's history: %v", err)
	}
	respellLatestVersion(t, service.store, artifactID, "<!-- a comment the parse reads as block HTML\n", pmdoc.RendererVersion-1)
	compacted, err := TreesAtVersions(ctx, service.store.Pool, artifactID, []int64{plain.cursor, last.cursor})
	if err != nil {
		t.Fatalf("read the states after the compaction: %v", err)
	}
	requireStoredTree(t, "a state below the stored base", compacted[0], plain, true)
	requireStoredTree(t, "a state at the stored head", compacted[1], last, false)
	refused, err := MarkdownTreesAtVersions(ctx, service.store.Pool, artifactID, []int64{last.cursor})
	if err != nil {
		t.Fatalf("read the state of the refused markdown: %v", err)
	}
	if state := refused[0]; state.Tree != nil || state.Refused == "" || !state.FromMarkdown || !state.OtherRenderer || !strings.HasPrefix(state.Markdown, "<!--") {
		t.Errorf("markdown that no parse accepts has the state %+v, want its refusal, its text and another renderer's stamp", state)
	}

	unopened := createDocument(t, service.store, "# A document no room has opened\n")
	if state, err := CurrentStoredTree(ctx, service.store.Pool, unopened); err != nil || state != (StoredTree{}) {
		t.Errorf("a document with no stored update has the current state %+v (%v), want none", state, err)
	}
}

func TestAStoredStateLeavesOutAGuardedPartThatTheDocumentRefuses(t *testing.T) {
	t.Parallel()
	database, _, room, _ := storeGuardedHistory(t, true, true)
	state, err := CurrentStoredTree(context.Background(), database.Pool, room)
	if err != nil || state.Tree == nil || state.Refused != "" {
		t.Fatalf("the current state: tree=%t refused=%q error=%v, want the tree without the guarded part", state.Tree != nil, state.Refused, err)
	}
	markdown, err := documentMarkdown(state.Tree)
	if err != nil || !strings.Contains(markdown, "before") {
		t.Errorf("the current state renders %q (%v), want the part that landed", markdown, err)
	}
}
