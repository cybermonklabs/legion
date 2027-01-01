//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const (
	markedTask  = "\ufeff" + apitest.TaskFormTask
	markedLater = "\ufeffWords.\n\n" + apitest.TaskFormTask
)

func requireExcerptDrawing(t *testing.T, name string, excerpt graphkit.GraphExcerptReadForTest, text string, piece bool, hidden []int, blocks int) {
	t.Helper()
	if excerpt.Text != text {
		t.Fatalf("%s: the excerpt is %q, want the stored cut %q byte for byte", name, excerpt.Text, text)
	}
	read := text
	if piece {
		read = pmdoc.PieceMarkdown(text)
	}
	want := apitest.SameShape(t, pmdoc.DisplayJSONWithout(read, pmdoc.DisplayLatest, hidden))
	if got := apitest.SameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
		t.Fatalf("%s: the excerpt's tree is\n\t%s\nwant\n\t%s", name, got, want)
	}
	var tree apitest.SnippetNode
	if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
		t.Fatalf("%s: decode the excerpt's tree: %v", name, err)
	}
	task, html := apitest.DrawnTask(tree)
	switch {
	case len(hidden) == 0 && !html:
		t.Fatalf("%s: the excerpt's tree %s holds no html node, want the comment drawn as the cut alone draws it", name, excerpt.TextTree)
	case len(hidden) == 0:
	case html || task == nil || len(task.Content) != 1+blocks || task.Content[0].Type != "paragraph" || len(task.Content[0].Content) != 0:
		t.Fatalf("%s: the excerpt's tree %s, want a task with its box, an empty first paragraph and %d blocks after it, and no html node", name, excerpt.TextTree, blocks)
	}
}

func TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: true, GraphExcerptLogs: slog.New(records)})
	apitest.CreateReferenceAPIProject(t, handler, "CUTS")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "CUTS")
	weighed := apitest.TaskFormHead + strings.Repeat("# a\n", pmdoc.MaxDocumentElements/4+1)
	text := func(text string) *string { return &text }
	rows := []struct {
		name, excerpt string
		text          *string
		gone, onCut   bool
		hidden        []int
		blocks        int
		misses        map[string][]int64
	}{
		{name: "an unchecked task before a quote, on its cut", excerpt: "- [ ] <!-- -->\n  > KEEP\n", text: text("- [ ] <!-- -->\n  > KEEP\n"), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "a piece's byte order mark before the task, on its cut", excerpt: markedTask, text: text(markedTask), onCut: true},
		{name: "a later task after a piece's byte order mark, on its cut", excerpt: markedLater, text: text(markedLater), onCut: true, hidden: []int{len("\n\ufeffWords.\n\n- [x] ")}, blocks: 1},
		{name: "a table row wider than its header, on its cut", excerpt: apitest.TaskFormTask, text: text(apitest.TaskFormHead + "  | H |\n  | - |\n  | a | EXTRA |\n"), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "the weighed element limit, on its cut", excerpt: apitest.TaskFormTask, text: text(weighed), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "on its proven whole text", excerpt: "- [x] <!-- -->", text: text(apitest.TaskFormTask), hidden: []int{6}},
		{name: "the weighed element limit, on its proven whole text", excerpt: "- [x] <!-- -->", text: text(weighed), hidden: []int{6}},
		{name: "words after the comment in its whole text", excerpt: "- [x] <!-- -->", text: text("- [x] <!-- --> words\n  # KEEP\n")},
		{name: "a gone source", excerpt: "- [x] <!-- -->", gone: true, misses: map[string][]int64{graph.GraphExcerptMissGoneForTest: {1}}},
		{name: "a text that no longer holds its two tasks", excerpt: "- [x] <!-- -->\n- [ ] <!-- -->", misses: map[string][]int64{graph.GraphExcerptMissNoProofForTest: {2}}},
		{name: "a whole text the guard stopped", excerpt: "- [x] <!-- -->", text: text(apitest.TaskFormHead + strings.Repeat("a\n", 70_000)), misses: map[string][]int64{graph.GraphExcerptMissGuardForTest: {1}}},
	}
	var markdown strings.Builder
	for index := range rows {
		fmt.Fprintf(&markdown, "Row %d.\n\n", index+1)
	}
	document := testserver.CreateProjectDocument(t, handler, "CUTS", "Cuts", markdown.String())
	blocks := apitest.DecodeBody[[]apitest.BlockWithReferences](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
	if len(blocks) != len(rows) {
		t.Fatalf("the document's blocks are %+v, want one for each of the %d rows", blocks, len(rows))
	}
	var every, onCut []string
	for index, row := range rows {
		body := map[string]any{"block_id": blocks[index].ID, "excerpt": row.excerpt}
		if row.text != nil {
			body["text"] = *row.text
		}
		if row.gone {
			body["text_gone"] = true
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/block-cut", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the block cut of %s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
		cited := "dispatch://CUTS/artifact/" + document.Slug + "#b-" + blocks[index].ID
		every = append(every, cited)
		if row.onCut {
			onCut = append(onCut, cited)
		}
	}
	padding := strings.Repeat("a", 240-len("\n\n- [x] <!-- -->"))
	asks := []struct {
		name, excerpt string
		ask           model.Ask
		hidden        []int
		blocks        int
	}{
		{"an ask's head before a heading", padding + "\n\n- [x] <!-- -->", apitest.CreateReferenceAPIAsk(t, handler, issue.Key, padding+"\n\n"+apitest.TaskFormTask), []int{len(padding + "\n\n- [x] ")}, 0},
		{"an ask's head before words", padding + "\n\n- [x] <!-- -->", apitest.CreateReferenceAPIAsk(t, handler, issue.Key, padding+"\n\n- [x] <!-- --> words\n"), nil, 0},
		{"an ask's byte order mark before the task", markedTask, apitest.CreateReferenceAPIAsk(t, handler, issue.Key, markedTask), []int{len("- [x] ")}, 1},
		{"a later task after an ask's byte order mark", markedLater, apitest.CreateReferenceAPIAsk(t, handler, issue.Key, markedLater), []int{len("Words.\n\n- [x] ")}, 1},
	}
	for _, ask := range asks {
		cited := "dispatch://" + issue.Key + "/ask/" + ask.ask.ID
		every, onCut = append(every, cited), append(onCut, cited)
	}

	read := func(t *testing.T, comment model.Comment) (map[string]graphkit.GraphExcerptReadForTest, []slog.Record) {
		t.Helper()
		logged := len(records.Records())
		target := "/api/v1/references?" + url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}}.Encode()
		var answer struct {
			Edges []struct {
				Node    model.GraphNode                   `json:"node"`
				Excerpt *graphkit.GraphExcerptReadForTest `json:"excerpt"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(apitest.TreesRequest(t, handler, target, true).Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode GET %s: %v", target, err)
		}
		excerpts := map[string]graphkit.GraphExcerptReadForTest{}
		for _, edge := range answer.Edges {
			if edge.Excerpt != nil {
				excerpts[edge.Node.ID] = *edge.Excerpt
			}
		}
		return excerpts, records.Records()[logged:]
	}
	requireAsks := func(t *testing.T, excerpts map[string]graphkit.GraphExcerptReadForTest, logged []slog.Record) {
		t.Helper()
		for _, ask := range asks {
			excerpt, found := excerpts[ask.ask.ID]
			if !found {
				t.Fatalf("%s: the read lists no excerpt of the ask: %+v", ask.name, excerpts)
			}
			requireExcerptDrawing(t, ask.name, excerpt, ask.excerpt, false, ask.hidden, ask.blocks)
			if events := excerptEventsOf(logged, ask.ask.ID); events.excerpts != 1 || len(events.misses) != 0 {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and no miss", ask.name, events)
			}
		}
	}

	t.Run("every excerpt", func(t *testing.T) {
		excerpts, logged := read(t, apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(every, " and ")))
		requireAsks(t, excerpts, logged)
		for index, row := range rows {
			node := document.RefKey + "#" + blocks[index].ID
			excerpt, found := excerpts[node]
			if !found {
				t.Fatalf("%s: the read lists no excerpt of %s: %+v", row.name, node, excerpts)
			}
			requireExcerptDrawing(t, row.name, excerpt, row.excerpt, true, row.hidden, row.blocks)
			events := excerptEventsOf(logged, node)
			t.Logf("observed: %s logged %d excerpt events and the misses %v", row.name, events.excerpts, events.misses)
			if events.excerpts != 1 || len(events.misses) != len(row.misses) {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and the misses %v", row.name, events, row.misses)
			}
			for cause, comments := range row.misses {
				if !slices.Equal(events.misses[cause], comments) {
					t.Fatalf("%s: the read logged the misses %v, want %v", row.name, events.misses, row.misses)
				}
			}
		}
	})
	t.Run("excerpts decided on their cuts and asks' heads", func(t *testing.T) {
		excerpts, logged := read(t, apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(onCut, " and ")))
		requireAsks(t, excerpts, logged)
		for index, row := range rows {
			if !row.onCut {
				continue
			}
			node := document.RefKey + "#" + blocks[index].ID
			requireExcerptDrawing(t, row.name, excerpts[node], row.excerpt, true, row.hidden, row.blocks)
			if events := excerptEventsOf(logged, node); events.excerpts != 1 || len(events.misses) != 0 {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and no miss", row.name, events)
			}
		}
	})
}
