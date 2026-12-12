package api

//ci:reads packages/dispatch/web/src/features/doc/__fixtures__/text-reads.json TestWebTextReadFixture compares the served reads with the web fixture it reads through runtime.Caller (../../../../dispatch/web/src/features/doc/__fixtures__)

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/testcheckout"
)

var writeWebTextReadFixture = flag.Bool("write", false, "write the web fixture from the current HTTP responses")

// Keep only the served fields the web tests draw or place by. In particular, the text and block
// tokens hash the original IDs and mark attributes, so they are not stable across captures.
type webTextRead struct {
	Tree    *sourceTextNode     `json:"markdown_tree"`
	Blocks  []webTextReadBlock  `json:"blocks"`
	Anchors []webTextReadAnchor `json:"anchors"`
}

type webTextReadBlock struct {
	ID         string                `json:"id"`
	Type       string                `json:"type"`
	From       int                   `json:"from"`
	To         int                   `json:"to"`
	References model.BlockReferences `json:"references"`
	Table      *model.BlockTable     `json:"table,omitempty"`
}

type webTextReadAnchor struct {
	BlockID string           `json:"block_id"`
	MarkID  string           `json:"mark_id"`
	Path    *webTextReadPath `json:"block_path,omitempty"`
}

type webTextReadPath struct {
	ID   string                 `json:"id"`
	Type string                 `json:"type"`
	Path []model.BlockPathEntry `json:"path"`
}

type webTextReadMarkSeed struct {
	quote, replacement, action string
	occurrence                 int
	kind                       docs.MarkKind
	browserInsert              bool
	absent                     bool
}

// TestWebTextReadFixture compares by default, including in CI. Regenerate from packages/envoy:
//
//	go test ./internal/dispatch/api/ -run '^TestWebTextReadFixture$' -count=1 -args --write
func TestWebTextReadFixture(t *testing.T) {
	t.Parallel()
	handler, db, documents := sourceDocumentServer(t, nil)
	createReferenceAPIProject(t, handler, "CORE")
	target := createReferenceAPIIssue(t, handler, "CORE")
	// Each case's document is a `fixture.md` of an issue of its own, in one project made once: a
	// project made per case answers 409 PROJECT_EXISTS from the second case on.
	createReferenceAPIProject(t, handler, "TEST")
	const ask = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich release?\n\n- Ship: Start the rollout\n- Hold: Wait for review\n:::\n"
	comment := func(quote string) webTextReadMarkSeed {
		return webTextReadMarkSeed{quote: quote, kind: docs.MarkComment}
	}
	replace := func(quote, replacement string) webTextReadMarkSeed {
		return webTextReadMarkSeed{quote: quote, replacement: replacement, kind: docs.MarkSuggestion}
	}
	cases := []struct {
		name, markdown string
		marks          []webTextReadMarkSeed
	}{
		{"a", "The first bird and second bird watch inserted words and ask here.\n", []webTextReadMarkSeed{
			comment("first bird"), comment("second bird"),
			{quote: "inserted words", replacement: "inserted words", kind: docs.MarkSuggestion, browserInsert: true},
			{quote: "ask here", kind: docs.MarkAsk},
		}},
		{"b", "A red knot meets a red knot.\n", []webTextReadMarkSeed{{quote: "red knot", occurrence: 1, kind: docs.MarkComment}}},
		{"c", "# First table\n\n" + currentTable + "\n# Second table\n\n" + currentTable, []webTextReadMarkSeed{{quote: currentCell, occurrence: 1, kind: docs.MarkComment}}},
		{"d", "- An item in the list\n- Another item\n\n> The words in a quote\n", []webTextReadMarkSeed{comment("in the list"), comment("in a quote")}},
		{"e", ask + "\n- A list item\n\n  " + strings.ReplaceAll(strings.TrimSuffix(strings.Replace(ask, "#a1", "#a2", 1), "\n"), "\n", "\n  ") + "\n", nil},
		{"f", "Before the unreadable ask.\n\n" + ask + "\nAfter the unreadable ask.\n", []webTextReadMarkSeed{
			// The server serves the mark inside the ask on its words, though the ask's drawn nodes
			// pair with no live block: the thread goes under no block (row D6), not unmarked.
			comment("Before"), comment("After"), comment("Which release?"),
		}},
		{"g", "Resolve this, keep that, and accept obsolete.\n", []webTextReadMarkSeed{
			{quote: "Resolve this", action: "resolve", kind: docs.MarkComment}, comment("keep that"),
			{quote: "obsolete", replacement: "current", action: "accept", kind: docs.MarkSuggestion, absent: true},
		}},
		{"h", "---\ntitle: Shore\n---\n\nمرحبا 🐦 spotted near the shore.\n", []webTextReadMarkSeed{comment("near the shore")}},
		{"i", "Read [the design notes](dispatch://" + target.Key + ") before Monday.\n", []webTextReadMarkSeed{comment("design")}},
		{"j", "Bring salt to the shared table.\n", []webTextReadMarkSeed{
			replace("salt", "pepper"), replace("shared", "first choice"), replace("shared", "second choice"),
		}},
		{"k", "Tracked as " + target.Key + " since Monday.\n", []webTextReadMarkSeed{comment("RE")}},
		{"l", ":::callout{#c1 kind=\"note\" title=\"\"}\nKeep these words and review this phrase.\n:::\n", []webTextReadMarkSeed{
			{quote: "Keep these words", replacement: "Remove them", action: "reject", kind: docs.MarkSuggestion, absent: true}, comment("review this phrase"),
		}},
		{"m", "```mermaid\nA-->B\n```\n", []webTextReadMarkSeed{replace("B", "C")}},
		{"n", ask, []webTextReadMarkSeed{comment("Start the rollout")}},
	}
	captures := make(map[string]webTextRead, len(cases))
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// The cases' issues are near copies of one another on purpose, so each is made with
			// `force`: without it the second one is refused 409 POSSIBLE_DUPLICATE.
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "TEST", "title": "Web text fixture " + test.name, "spec": "Fixture context.\n", "force": true,
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
			}
			issue := decodeBody[model.Issue](t, created)
			artifact := createIssueDocument(t, handler, issue.Key, "fixture.md", test.markdown)
			anchored := make([]model.Anchor, 0, len(test.marks))
			markNames := make(map[string]string)
			wantMarks := make(map[string]drawnAnchor)
			for index, seed := range test.marks {
				name := fmt.Sprintf("mark-%d", index+1)
				if seed.kind == docs.MarkAsk {
					mark := currentAnchoredAsk(t, handler, issue.Key, artifact.ID, seed.quote)
					markNames[mark], wantMarks[mark] = name, drawnAnchor{kind: seed.kind, text: seed.quote}
					continue
				}
				anchor := map[string]any{"quote": seed.quote, "occurrence": seed.occurrence}
				var replacement *string
				if seed.kind == docs.MarkSuggestion {
					replacement = &seed.replacement
				}
				if seed.browserInsert {
					id := uuid.NewString()
					mark := currentBrowserMark(docs.MarkSuggestion, id, "insert")
					writeBrowserMark(t, db, documents, artifact.ID, docs.MarkSpec{
						Kind: docs.MarkSuggestion, ID: id, Attrs: &mark.Attrs,
					}, seed.quote)
					anchor = map[string]any{"mark_id": id}
				}
				created := currentComment(t, handler, issue.Key, artifact.ID, anchor, replacement)
				markNames[created.Anchor.MarkID] = name
				if !seed.absent {
					wantMarks[created.Anchor.MarkID] = drawnAnchor{kind: seed.kind, text: seed.quote}
				}
				if seed.action != "" {
					response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+created.ID+"/"+seed.action, nil, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("%s comment: status=%d body=%s", seed.action, response.Code, response.Body.String())
					}
				}
				anchored = append(anchored, *created.Anchor)
			}

			peer := connectBrowserPeer(t, documents, artifact.ID)
			wantIDs := sourceLiveIDs(t, peer)
			if test.name == "f" {
				peer.edit(t, func(doc *pmdoc.Node) error {
					ask := doc.Children[1]
					ask.Children = append(ask.Children, &pmdoc.Node{
						Type: "heading", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(uuid.NewString()), Core: pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0), ID: pmdoc.Some("hidden")}},
						Children: []*pmdoc.Node{{Type: "text", Text: "Hidden heading"}},
					})
					return nil
				})
				peer.barrier(t)
			}
			request := newDispatchRequest(t, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text?blocks=true", nil, "alice")
			request.Header.Set("Dispatch-Trees", "1")
			request.Header.Set("Dispatch-Asks", "1")
			// Anchor marks are opt-in even when the request asks for a display tree.
			request.Header.Set("Dispatch-Marks", "1")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("read fixture: status=%d body=%s", response.Code, response.Body.String())
			}
			served := decodeBody[struct {
				sourceTextAnswer
				Blocks []model.ArtifactBlock `json:"blocks"`
			}](t, response)
			if served.Tree == nil || len(served.Blocks) == 0 {
				t.Fatalf("text read omitted tree or blocks: %s", response.Body.String())
			}
			if test.name == "f" {
				ids := sourceNodeIDs(served.Tree)
				wantIDs = append([]string{wantIDs[0]}, append(make([]string, len(ids)-2), wantIDs[2])...)
			}
			requireSourceIDs(t, served.Tree, wantIDs)
			if got := currentAnchorMarks(served.Tree); !maps.Equal(got, wantMarks) {
				t.Errorf("served marks = %#v, want %#v", got, wantMarks)
			}
			captured := webTextRead{Tree: served.Tree, Blocks: make([]webTextReadBlock, 0, len(served.Blocks)), Anchors: make([]webTextReadAnchor, 0, len(anchored))}
			for _, block := range served.Blocks {
				captured.Blocks = append(captured.Blocks, webTextReadBlock{block.ID, block.Type, block.From, block.To, block.References, block.Table})
			}
			for _, anchor := range anchored {
				if anchor.BlockID == nil {
					t.Fatalf("mark %s has no anchored block: %+v", markNames[anchor.MarkID], anchor)
				}
				blockID := *anchor.BlockID
				read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"/blocks/"+url.PathEscape(blockID), nil, "alice")
				if read.Code != http.StatusOK {
					t.Fatalf("read mark %s's block path: status=%d body=%s", markNames[anchor.MarkID], read.Code, read.Body.String())
				}
				path := decodeBody[webTextReadPath](t, read)
				if path.ID != blockID || len(path.Path) == 0 {
					t.Fatalf("no path for anchor %s: %+v", blockID, path)
				}
				captured.Anchors = append(captured.Anchors, webTextReadAnchor{blockID, anchor.MarkID, &path})
			}
			normalizeWebTextRead(t, &captured, markNames)
			captures[test.name] = captured
		})
	}
	if t.Failed() {
		return
	}
	data, err := json.MarshalIndent(captures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	// The fixture sits in the web app beside the tests that read it. Under Bazel the source path
	// runtime.Caller names is the workspace's, which testcheckout.Runfile places in the runfiles
	// tree that api_test's data fills.
	_, source, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(testcheckout.Runfile(source)), "../../../../dispatch/web/src/features/doc/__fixtures__/text-reads.json")
	if *writeWebTextReadFixture {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
		return
	}
	committed, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(committed, data) {
		t.Fatalf("%s is missing or stale (%v); regenerate with -args --write", path, err)
	}
}

func walkWebTextRead(node *sourceTextNode, visit func(*sourceTextNode)) {
	visit(node)
	for i := range node.Content {
		walkWebTextRead(&node.Content[i], visit)
	}
}

func normalizeWebTextRead(t *testing.T, read *webTextRead, markNames map[string]string) {
	t.Helper()
	ids := make(map[string]string)
	stableID := func(id string) string {
		if _, err := uuid.Parse(id); err != nil {
			return id // A typed block's written ID (or no ID).
		}
		name, ok := ids[id]
		if !ok {
			name = fmt.Sprintf("block-%d", len(ids)+1)
			ids[id] = name
		}
		return name
	}
	times := make(map[string]time.Time)
	walkWebTextRead(read.Tree, func(node *sourceTextNode) {
		for _, mark := range node.Marks {
			if stamp, ok := mark.Attrs["createdAt"].(string); ok {
				at, err := time.Parse(time.RFC3339Nano, stamp)
				if err != nil {
					t.Fatal(err)
				}
				times[stamp] = at
			}
		}
	})
	stamps := make([]time.Time, 0, len(times))
	for _, at := range times {
		stamps = append(stamps, at)
	}
	slices.SortFunc(stamps, time.Time.Compare)
	stamps = slices.CompactFunc(stamps, time.Time.Equal)
	start := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	walkWebTextRead(read.Tree, func(node *sourceTextNode) {
		if id, ok := node.Attrs[pmdoc.BlockIDAttr].(string); ok {
			node.Attrs[pmdoc.BlockIDAttr] = stableID(id)
		}
		for _, mark := range node.Marks {
			if id, ok := mark.Attrs["id"].(string); ok {
				if name, found := markNames[id]; found {
					mark.Attrs["id"] = name
				}
			}
			if at, ok := mark.Attrs["createdAt"].(string); ok {
				index, _ := slices.BinarySearchFunc(stamps, times[at], time.Time.Compare)
				mark.Attrs["createdAt"] = start.Add(time.Duration(index) * time.Second).Format(time.RFC3339)
			}
		}
		// Leave formatting marks where the server puts them; order equal mark types by stable ID.
		slices.SortStableFunc(node.Marks, func(a, b sourceTextMark) int {
			if a.Type != b.Type {
				return strings.Compare(a.Type, b.Type)
			}
			ai, _ := a.Attrs["id"].(string)
			bi, _ := b.Attrs["id"].(string)
			return strings.Compare(ai, bi)
		})
	})
	for i := range read.Blocks {
		block := &read.Blocks[i]
		block.ID = stableID(block.ID)
		if block.Table == nil {
			continue
		}
		for i := range block.Table.Rows {
			row := &block.Table.Rows[i]
			row.ID = stableID(row.ID)
			for i := range row.Cells {
				row.Cells[i].ID = stableID(row.Cells[i].ID)
			}
		}
	}
	for i := range read.Anchors {
		anchor := &read.Anchors[i]
		anchor.BlockID = stableID(anchor.BlockID)
		anchor.MarkID = markNames[anchor.MarkID]
		anchor.Path.ID = stableID(anchor.Path.ID)
		for i := range anchor.Path.Path {
			anchor.Path.Path[i].ID = stableID(anchor.Path.Path[i].ID)
		}
	}
}
