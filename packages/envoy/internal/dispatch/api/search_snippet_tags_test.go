package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchtest"
)

func TestSearchSnippetsKeepTagTextInACommentAndADocument(t *testing.T) {
	t.Parallel()
	const (
		spec        = "The zqspec <img src=x> stays here, with `<!--` and `-->` as code, and `<b>bold</b>` too."
		commentBody = "Then zqnote <img src=x> went in, and `<!--` with `-->` in code, plus `<b>bold</b>` here."
	)
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TAGS", "Snippet text", spec)
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID

	for _, hit := range []struct{ name, word, kind, id, body string }{
		{"the document", "zqspec", "document", issue.PrimaryArtifactID, spec},
		{"the comment", "zqnote", "comment", commentID, commentBody},
	} {
		t.Run(hit.name, func(t *testing.T) {
			body := decodeBody[displaymodel.SearchResponse](t, treesRequest(t, handler, "/api/v1/search?q="+hit.word, true))
			result := searchResultOf(body, hit.kind, hit.id)
			if result == nil {
				t.Fatalf("results = %#v, want kind=%q id=%q", body.Results, hit.kind, hit.id)
			}
			for _, want := range []string{
				"<mark>" + hit.word + "</mark>", "&lt;img src=x&gt;", "`&lt;!--`", "`--&gt;`", "`&lt;b&gt;bold&lt;/b&gt;`",
			} {
				if !strings.Contains(result.Snippet, want) {
					t.Errorf("snippet %q does not hold %q", result.Snippet, want)
				}
			}

			tree := json.RawMessage(result.SnippetTree)
			reading := readSnippetTree(t, tree)
			if want := strings.ReplaceAll(hit.body, "`", ""); reading.text != want {
				t.Errorf("snippet tree reads as %q, want %q: %s", reading.text, want, tree)
			}
			if want := []string{"<!--", "-->", "<b>bold</b>"}; !slices.Equal(reading.code, want) {
				t.Errorf("snippet tree reads the code spans %q, want %q: %s", reading.code, want, tree)
			}
			if highlighted := highlightedText(t, tree); !slices.Equal(highlighted, []string{hit.word}) {
				t.Errorf("snippet tree highlights %q, want %q: %s", highlighted, hit.word, tree)
			}
		})
	}
}

type snippetReading struct {
	text string
	code []string
}

func readSnippetTree(t *testing.T, tree json.RawMessage) snippetReading {
	t.Helper()
	var root snippetNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode the snippet tree %s: %v", tree, err)
	}
	var reading snippetReading
	var text strings.Builder
	var walk func(snippetNode)
	walk = func(node snippetNode) {
		switch node.Type {
		case "html":
			value, _ := node.Attrs["value"].(string)
			text.WriteString(value)
		case "text":
			text.WriteString(node.Text)
			if slices.ContainsFunc(node.Marks, func(mark snippetMark) bool { return mark.Type == "inlineCode" }) {
				reading.code = append(reading.code, node.Text)
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	reading.text = text.String()
	return reading
}



func TestSearchScanMarksAMatchInsideABlockOfHTMLTags(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const source = "<details>\n<summary>Notes</summary>\nThe <b>zqai</b> rig\n</details>"
	var headline string
	if err := database.Pool.QueryRow(ctx,
		`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
		source, "zqai", searchtest.HeadlineOptionsFor(searchtest.MarkStart, searchtest.MarkEnd)).Scan(&headline); err != nil {
		t.Fatalf("cut the headline of %q: %v", source, err)
	}
	rows, err := database.Pool.Query(ctx, searchtest.RowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := searchroutes.ScanRows(rows, "zqai", 20, 0, true)
	if err != nil {
		t.Fatalf("scan the headline row: %v", err)
	}
	if len(response.Results) != 1 {
		t.Fatalf("scanned %d results, want the one row: %+v", len(response.Results), response.Results)
	}
	result := response.Results[0]
	if !strings.Contains(result.Snippet, "<mark>zqai</mark>") {
		t.Errorf("the headline %q became the snippet %q, which does not mark zqai", headline, result.Snippet)
	}
	tree := json.RawMessage(result.SnippetTree)
	if highlighted, want := highlightedText(t, tree), []string{"zqai"}; !slices.Equal(highlighted, want) {
		t.Errorf("the headline %q became a snippet tree that highlights %q, want %q: %s", headline, highlighted, want, tree)
	}
	if strings.Contains(string(tree), searchtest.MarkStart) || strings.Contains(string(tree), searchtest.MarkEnd) {
		t.Errorf("a sentinel reached the snippet tree: %s", tree)
	}
}

func TestSearchSnippetsKeepTagsBesideStoredSentinels(t *testing.T) {
	t.Parallel()
	tail := strings.Repeat(" word", 25)
	spec := "Keep note \uE000 beside <b>x</b> zqspec here" + tail
	commentU0 := "Keep note \uE000 beside <b>x</b> zqnote here" + tail
	commentU1 := "Keep note \uE001 beside <b>x</b> zqstop here" + tail

	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SENT", "Stored sentinel text", spec)
	postComment := func(body string) string {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": body}, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", resp.Code, resp.Body.String())
		}
		return decodeBody[model.Comment](t, resp).ID
	}
	commentU0ID := postComment(commentU0)
	commentU1ID := postComment(commentU1)

	for _, hit := range []struct {
		name, word, kind, id, stored string
	}{
		{"document holding U+E000", "zqspec", "document", issue.PrimaryArtifactID, "\uE000"},
		{"comment holding U+E000", "zqnote", "comment", commentU0ID, "\uE000"},
		{"comment holding U+E001", "zqstop", "comment", commentU1ID, "\uE001"},
	} {
		t.Run(hit.name, func(t *testing.T) {
			body := decodeBody[displaymodel.SearchResponse](t, treesRequest(t, handler, "/api/v1/search?q="+hit.word, true))
			result := searchResultOf(body, hit.kind, hit.id)
			if result == nil {
				t.Fatalf("results = %#v, want kind=%q id=%q", body.Results, hit.kind, hit.id)
			}
			for _, want := range []string{"&lt;b&gt;x&lt;/b&gt;", "<mark>" + hit.word + "</mark>", hit.stored} {
				if !strings.Contains(result.Snippet, want) {
					t.Errorf("snippet %q does not hold %q", result.Snippet, want)
				}
			}
			if got := strings.Count(result.Snippet, "<mark>"); got != 1 {
				t.Errorf("snippet %q holds %d <mark> tags, want 1", result.Snippet, got)
			}
			if got := strings.Count(result.Snippet, "</mark>"); got != 1 {
				t.Errorf("snippet %q holds %d </mark> tags, want 1", result.Snippet, got)
			}
			tree := json.RawMessage(result.SnippetTree)
			reading := readSnippetTree(t, tree)
			if !strings.Contains(reading.text, "<b>x</b>") || !strings.Contains(reading.text, hit.stored) {
				t.Errorf("snippet tree text %q lost the tag or stored %q: %s", reading.text, hit.stored, tree)
			}
			if highlighted := highlightedText(t, tree); !slices.Equal(highlighted, []string{hit.word}) {
				t.Errorf("snippet tree highlights %q, want [%q]: %s", highlighted, hit.word, tree)
			}
		})
	}
}

func TestASearchHitIsReadWithTheLastFreeSentinelPairAndAloneWhereNoneIsFree(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	every := "\uE000\uE003\uE004\uE007\uE008\uE00B\uE00C\uE00F"
	for _, row := range []struct {
		name, project, body, word string
		keepsTag                  bool
		marks                     int
	}{
		{"the eighth pair free", "LAST", "Keep \uE000\uE003\uE004\uE007\uE008\uE00B\uE00C beside <b>x</b> zqlast here", "zqlast", true, 1},
		{"no pair free", "FULL", "Keep " + every + " beside <b>x</b> zqfull here", "zqfull", false, 2},
		{"no pair free, outside the headline", "AWAY", "Keep " + every + " note." + strings.Repeat(" w", 40) +
			" beside <b>x</b> zqaway here" + strings.Repeat(" w", 30), "zqaway", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createInteractionIssue(t, handler, row.project, "Sentinel pairs held", row.body)
			resp := decodeBody[displaymodel.SearchResponse](t, treesRequest(t, handler, "/api/v1/search?q="+row.word, true))
			result := searchResultOf(resp, "document", issue.PrimaryArtifactID)
			if result == nil {
				t.Fatalf("results = %#v, want document %q", resp.Results, issue.PrimaryArtifactID)
			}
			if !strings.Contains(result.Snippet, "<mark>"+row.word+"</mark>") {
				t.Errorf("snippet %q does not mark %s", result.Snippet, row.word)
			}
			if got := strings.Contains(result.Snippet, "&lt;b&gt;x&lt;/b&gt;"); got != row.keepsTag {
				t.Errorf("snippet %q keeps the tag: %v, want %v", result.Snippet, got, row.keepsTag)
			}
			if got := strings.Count(result.Snippet, "<mark>"); got != row.marks {
				t.Errorf("snippet %q holds %d <mark> tags, want %d", result.Snippet, got, row.marks)
			}
		})
	}
}
