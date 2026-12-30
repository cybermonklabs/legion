//go:build testhooks

package graph_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	taskFormTask = "- [x] <!-- -->\n  # KEEP\n"
	taskFormHead = taskFormTask + "\n"
)

type taskFormFixture struct{ name, text string }

func taskFormCutFixtures() []taskFormFixture {
	blocks := []taskFormFixture{
		{"heading", "  # Heading CHARLIE\n"},
		{"quote", "  > quoted CHARLIE\n"},
		{"bullet list", "  - nested CHARLIE\n"},
		{"ordered list", "  1. nested CHARLIE\n"},
		{"code block", "  ```\n  code CHARLIE\n  ```\n"},
		{"callout", "  :::callout{#c1 kind=\"note\" title=\"T\"}\n  CHARLIE\n  :::\n"},
		{"footnote definition", "  [^1]: note CHARLIE\n"},
		{"rule", "  ***\n"},
		{"table", "  | a | b |\n  | --- | --- |\n  | CHARLIE | d |\n"},
	}
	var fixtures []taskFormFixture
	for _, box := range []string{"[x]", "[ ]"} {
		for _, block := range blocks {
			fixtures = append(fixtures, taskFormFixture{box + " before a " + block.name, "- " + box + " <!-- -->\n" + block.text})
		}
	}
	return append(fixtures,
		taskFormFixture{"words after the comment on its line", "- [x] <!-- --> words\n  # KEEP\n"},
		taskFormFixture{"words on the next line", "- [x] <!-- -->\nwords\n  # KEEP\n"},
		taskFormFixture{"a *** line with words", "- [x] <!-- -->\n*** words\n"},
		taskFormFixture{"a --- line with words", "- [x] <!-- -->\n--- words\n"},
		taskFormFixture{"a ___ line with words", "- [x] <!-- -->\n___ words\n"},
		taskFormFixture{"a definition of [x] after the task", taskFormHead + "[x]: /url\n"},
		taskFormFixture{"a definition of [ ] after the task", "- [ ] <!-- -->\n  # KEEP\n\n[ ]: /url\n"},
		taskFormFixture{"a table row wider than its header", taskFormHead + "  | H |\n  | - |\n  | a | EXTRA |\n"},
		taskFormFixture{"the weighed element limit", taskFormHead + strings.Repeat("# a\n", pmdoc.MaxDocumentElements/4+1)},
	)
}

const cutReach = 2 * refs.BlockExcerptRunes

func TestEachCutOfATaskFormLeavesOutOnlyWhatItsWholeTextLeavesOut(t *testing.T) {
	t.Parallel()
	for _, fixture := range taskFormCutFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			whole := pmdoc.ReadTaskFormComments(fixture.text)
			if whole.Stopped || whole.Unread {
				t.Fatalf("the whole text's reading is %+v, want that of a complete parse", whole)
			}
			form := map[int]bool{}
			var wanted []int
			for _, place := range whole.Comments {
				form[place.Start] = place.Form
				if place.Form {
					wanted = append(wanted, place.Start)
				}
			}
			decided := map[string]int{}
			for offset := 0; offset <= min(len(fixture.text), cutReach); offset++ {
				cut := fixture.text[:offset]
				drawing := graph.DrawExcerptCommentsForTest(cut, *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: fixture.text}))
				if len(graph.ExcerptDrawingMissesForTest(&drawing)) > 0 {
					t.Errorf("the cut at %d, %q, misses %v with its whole text at hand", offset, cut, graph.ExcerptDrawingMissesForTest(&drawing))
				}
				closed := map[int]bool{}
				for _, place := range pmdoc.ReadTaskFormComments(cut).Comments {
					closed[place.Start] = place.Closed
				}
				for _, start := range graph.ExcerptDrawingHiddenForTest(&drawing) {
					if !form[start] {
						t.Errorf("the cut at %d, %q, leaves out the comment at %d, which its whole text holds as no task's empty paragraph", offset, cut, start)
					}
					if closed[start] {
						decided["the cut"]++
					} else {
						decided["the whole text"]++
					}
				}
			}
			if len(fixture.text) <= cutReach {
				if got := graph.ExcerptDrawingHiddenOfForTest(graph.DrawExcerptCommentsForTest(fixture.text, *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: fixture.text}))); !slices.Equal(got, wanted) {
					t.Errorf("the whole text, cut nowhere, leaves out the comments at %v, want %v", got, wanted)
				}
			}
			t.Logf("cuts that leave a comment out: %d decided on the cut, %d on the whole text", decided["the cut"], decided["the whole text"])
		})
	}
}

func TestACommentRunningToTheCutsEndIsDecidedOnlyOnAProvenWholeText(t *testing.T) {
	t.Parallel()
	const cut = "- [x] <!-- -->"
	words := "- [x] <!-- --> words\n  # KEEP\n"
	stopped := taskFormHead + strings.Repeat("a\n", 70_000)
	for _, row := range []struct {
		name   string
		whole  graph.ExcerptWholeForTest
		hidden []int
		cause  string
	}{
		{"an item's head", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: taskFormTask}), []int{6}, ""},
		{"a block's text with its sum", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: taskFormTask, Sum: refs.BlockTextSum(taskFormTask)}), []int{6}, ""},
		{"a block's text with words after the comment", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: words, Sum: refs.BlockTextSum(words)}), nil, ""},
		{"a block's text without its sum", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: taskFormTask, Sum: refs.BlockTextSum(words)}), nil, graph.GraphExcerptMissNoProofForTest},
		{"a text that does not hold the cut", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: "Other words.\n"}), nil, graph.GraphExcerptMissNoProofForTest},
		{"a cut that carries no proof", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Cause: graph.GraphExcerptMissNoProofForTest}), nil, graph.GraphExcerptMissNoProofForTest},
		{"a source with no text", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Cause: graph.GraphExcerptMissGoneForTest}), nil, graph.GraphExcerptMissGoneForTest},
		{"a whole text the guard stopped", *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: stopped}), nil, graph.GraphExcerptMissGuardForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			drawing := graph.DrawExcerptCommentsForTest(cut, row.whole)
			if !slices.Equal(graph.ExcerptDrawingHiddenForTest(&drawing), row.hidden) {
				t.Errorf("the cut leaves out the comments at %v, want %v", graph.ExcerptDrawingHiddenForTest(&drawing), row.hidden)
			}
			want := map[string]int{}
			if row.cause != "" {
				want[row.cause] = 1
			}
			if len(graph.ExcerptDrawingMissesForTest(&drawing)) != len(want) || graph.ExcerptDrawingMissesForTest(&drawing)[row.cause] != want[row.cause] {
				t.Errorf("the cut misses %v, want %v", graph.ExcerptDrawingMissesForTest(&drawing), want)
			}
		})
	}
	t.Run("the guard's text cut where its heading closes the task", func(t *testing.T) {
		t.Parallel()
		drawing := graph.DrawExcerptCommentsForTest(taskFormTask, *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Text: stopped}))
		if !slices.Equal(graph.ExcerptDrawingHiddenForTest(&drawing), []int{6}) || len(graph.ExcerptDrawingMissesForTest(&drawing)) != 0 {
			t.Errorf("the cut leaves out %v and misses %v, want the comment at 6 left out on the cut", graph.ExcerptDrawingHiddenForTest(&drawing), graph.ExcerptDrawingMissesForTest(&drawing))
		}
	})
}

func TestAnExcerptLogsOneEventAndOneMissEventForEachCause(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	edge := model.GraphEdge{
		Node:    model.GraphNode{Kind: "block", ID: "example-document#b1"},
		Excerpt: &model.GraphExcerpt{BlockID: "b1", Text: "- [x] <!-- -->\n- [ ] <!-- -->"},
	}
	drawing := graph.DrawExcerptCommentsForTest(edge.Excerpt.Text, *graph.NewExcerptWholeForTest(graph.ExcerptWholeFieldsForTest{Cause: graph.GraphExcerptMissNoProofForTest}))
	if graph.ExcerptDrawingCommentsForTest(&drawing) != 2 || len(graph.ExcerptDrawingHiddenForTest(&drawing)) != 0 || graph.ExcerptDrawingMissesForTest(&drawing)[graph.GraphExcerptMissNoProofForTest] != 2 {
		t.Fatalf("the cut's drawing is %+v, want two comments, both missing for no proven whole text", drawing)
	}
	graph.LogExcerptCommentsForTest(slog.New(records), edge, drawing)
	events := excerptEventsOf(records.Records(), edge.Node.ID)
	if events.excerpts != 1 || len(events.misses) != 1 || !slices.Equal(events.misses[graph.GraphExcerptMissNoProofForTest], []int64{2}) {
		t.Fatalf("the excerpt logged %+v, want one excerpt event and one miss event of %q naming two comments", events, graph.GraphExcerptMissNoProofForTest)
	}
}

func TestOnlyACutWithTheCommentOnItsLastLineAsksForAWholeText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		cut  string
		want bool
	}{
		{"- [x] <!-- -->", true},
		{"- [x] <!-- -->\n", true},
		{"- [x] <!-- -->\n  # KE", true},
		{"- [x] <!-- -->\r\n  # KE", true},
		{"- [x] <!-- -->\n- [ ] <!-- -->", true},
		{taskFormTask + "- [ ] <!-- -->", true},
		{taskFormTask, false},
		{"- [x] <!-- -->\n\n", false},
		{"- [x] <!-- -->\r\n  # KEEP\r\n", false},
		{taskFormTask + "- [ ] <!-- -->\n  > K\n", false},
		{"- [x] <!-- c -->", false},
		{"words", false},
	} {
		if got := graph.CommentEndsTheCutForTest(row.cut); got != row.want {
			t.Errorf("commentEndsTheCut(%q) = %v, want %v", row.cut, got, row.want)
		}
	}
}

type excerptEvents struct {
	excerpts int
	misses   map[string][]int64
}

func excerptEventsOf(records []slog.Record, node string) excerptEvents {
	events := excerptEvents{misses: map[string][]int64{}}
	for _, record := range records {
		attrs := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value
			return true
		})
		if held, ok := attrs["node"]; !ok || held.String() != node {
			continue
		}
		switch record.Message {
		case graph.GraphExcerptCommentEventForTest:
			events.excerpts++
		case graph.GraphExcerptMissEventForTest:
			cause := attrs["cause"].String()
			events.misses[cause] = append(events.misses[cause], attrs["comments"].Int64())
		}
	}
	return events
}

type drawnNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs"`
	Content []drawnNode    `json:"content"`
}

func drawnTask(node drawnNode) (*drawnNode, bool) {
	var task *drawnNode
	html := node.Type == "html"
	if _, boxed := node.Attrs["checked"].(bool); node.Type == "list_item" && boxed {
		task = &node
	}
	for _, child := range node.Content {
		held, holds := drawnTask(child)
		if task == nil {
			task = held
		}
		html = html || holds
	}
	return task, html
}

func TestBodyGraphExcerptsLogOncePerReadWithoutWholeTexts(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{GraphExcerptLogs: slog.New(records)})
	apitest.CreateReferenceAPIProject(t, handler, "BODY")
	issue := apitest.CreateReferenceAPIIssue(t, handler, "BODY")
	body := taskFormHead + "- [ ] <!-- -->\n  > STAY\n\n  `<!-- -->`"
	comment := apitest.CreateReferenceAPIComment(t, handler, issue.Key, body)
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	for _, source := range []struct{ kind, id string }{
		{"comment", comment.ID},
		{"message", message.ID},
	} {
		t.Run(source.kind, func(t *testing.T) {
			ref := "dispatch://" + issue.Key + "/" + source.kind + "/" + source.id
			citing := apitest.CreateReferenceAPIComment(t, handler, issue.Key, "See "+ref)
			for _, mode := range []struct {
				name, kind, node string
				query            url.Values
				piece            bool
			}{
				{"head", source.kind, source.id, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + citing.ID}, "kind": {"mentions"}}, false},
				{"block", "block", source.kind + "/" + source.id + "#b1", url.Values{"to": {ref}, "kind": {"part_of"}}, true},
			} {
				t.Run(mode.name, func(t *testing.T) {
					for read := 1; read <= 2; read++ {
						logged := len(records.Records())
						target := "/api/v1/references?" + mode.query.Encode()
						var answer struct {
							Edges []struct {
								Node    model.GraphNode               `json:"node"`
								Excerpt *core.GraphExcerptReadForTest `json:"excerpt"`
							} `json:"edges"`
						}
						response := apitest.TreesRequest(t, handler, target, true)
						if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
							t.Fatalf("decode GET %s: %v", target, err)
						}
						if len(answer.Edges) != 1 || answer.Edges[0].Node.ID != mode.node || answer.Edges[0].Node.Kind != mode.kind || answer.Edges[0].Excerpt == nil {
							t.Fatalf("read %d lists %+v, want one excerpt of %s %s", read, answer.Edges, mode.kind, mode.node)
						}
						excerpt := answer.Edges[0].Excerpt
						cut := body
						if excerpt.Text != cut {
							t.Fatalf("read %d: excerpt is %q, want %q byte for byte", read, excerpt.Text, cut)
						}
						markdown := cut
						if mode.piece {
							markdown = pmdoc.PieceMarkdown(markdown)
						}
						want := apitest.SameShape(t, pmdoc.DisplayJSON(markdown, pmdoc.DisplayBody))
						if got := apitest.SameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
							t.Fatalf("read %d: body tree is %s, want its unchanged drawing %s", read, got, want)
						}
						var tree drawnNode
						if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
							t.Fatal(err)
						}
						task, html := drawnTask(tree)
						if html || task == nil || task.Attrs["checked"] != true || len(task.Content) != 2 || task.Content[0].Type != "paragraph" || len(task.Content[0].Content) != 0 || task.Content[1].Type != "heading" {
							t.Fatalf("read %d: the body tree %s must keep the checked task and its heading, with an empty first paragraph and no HTML node", read, excerpt.TextTree)
						}
						events := records.Records()[logged:]
						counted := excerptEventsOf(events, mode.node)
						if counted.excerpts != 1 || len(counted.misses) != 0 {
							t.Fatalf("read %d logged %+v, want one excerpt event and no miss", read, counted)
						}
						for _, event := range events {
							attrs := map[string]slog.Value{}
							event.Attrs(func(attr slog.Attr) bool {
								attrs[attr.Key] = attr.Value
								return true
							})
							if attrs["node"].String() == mode.node && event.Message == graph.GraphExcerptCommentEventForTest {
								if attrs["node_kind"].String() != mode.kind || attrs["comments"].Int64() != 3 || attrs["hidden"].Int64() != 0 {
									t.Fatalf("read %d logged %v, want node_kind=%s comments=3 hidden=0", read, attrs, mode.kind)
								}
							}
						}
					}
				})
			}
		})
	}
}
