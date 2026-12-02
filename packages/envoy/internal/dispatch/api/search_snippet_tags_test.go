package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A search hit's snippet keeps the text ts_headline's parser read as a tag, for a document hit as
// for a comment hit, inside a code span and outside one, with the match still marked. The parser
// reads `<img src=x>` and `<b>`/`</b>` as tags and everything from `<!--` to `-->` as one comment,
// the code spans' backticks and the words between them included, and ts_headline writes each tag
// as one space: for zqspec it answers "zqspec   stays here, with ` ` as code, and ` bold"
// (measured on PostgreSQL 18.7 with headlineOptions). Read alone, that headline lost every tag;
// the snippet is cut from the stored text, so it holds each one as the body wrote it, and the
// snippet tree reads the same text, the ones inside code spans as code. How the tree draws the tag
// outside code is the display's (an HTML node today), so the reading takes its markup either way.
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
			body := decodeBody[model.SearchResponse](t, treesRequest(t, handler, "/api/v1/search?q="+hit.word, true))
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

			// The reader sees the body whole, but for the code spans' backticks.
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

// snippetReading is what a reader of a snippet tree sees in it, which treeText does not read
// whole: text is every text node's text and every HTML node's markup (its attrs.value) in
// document order, and code is each code span's text.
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

// Every shape PostgreSQL's default text-search parser reads as a tag is set back into the
// snippet as its source wrote it, and every shape it reads as no tag is the source's text already.
// Each row's source is "zqai <shape> kept", whose headline the database cuts exactly as the
// search does; ts_debug says whether the parser read a tag in that source, and the row holds that
// premise, so a parser that reads a shape otherwise fails the row by name. A tag row's headline
// stands nowhere in its source (ts_headline wrote the tag as a space, or dropped it whole when it
// is longer than 2,047 bytes), and a row that is no tag's stands in it verbatim. The source is
// under SearchSnippetWords words, so the snippet is the whole source with the match marked.
func TestSearchSnippetKeepsEveryTagShapeTheParserReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, row := range []struct {
		name, shape string
		tag         bool
	}{
		{name: "an opening tag", shape: "<b>", tag: true},
		{name: "a closing tag", shape: "</b>", tag: true},
		{name: "a self-closing tag", shape: "<br/>", tag: true},
		{name: "a tag with an attribute", shape: "<img src=x>", tag: true},
		{name: "a tag with a URL and a quoted >", shape: `<a href="http://x.example/?a=b&c=d#e" title='x > y'>`, tag: true},
		{name: "a tag with an escaped quote", shape: `<a t="a\"b">`, tag: true},
		{name: "a comment", shape: "<!-- c -->", tag: true},
		{name: "a comment closed by --->", shape: "<!-- a --->", tag: true},
		{name: "an empty comment", shape: "<!---->", tag: true},
		{name: "a declaration", shape: "<!DOCTYPE html>", tag: true},
		{name: "a processing instruction", shape: `<?xml v="1"?>`, tag: true},
		{name: "a name starting with a colon", shape: "<:x>", tag: true},
		{name: "a name starting with an underscore", shape: "<_y>", tag: true},
		{name: "a name holding a dot, a dash and a colon", shape: "<x.y-z:w>", tag: true},
		{name: "a < that opens no tag before one", shape: "<<b>", tag: true},
		{name: "a comment of 2,047 bytes, written as a space", shape: "<!--" + strings.Repeat("x", 2040) + "-->", tag: true},
		{name: "a comment of 2,048 bytes, dropped whole", shape: "<!--" + strings.Repeat("x", 2041) + "-->", tag: true},
		{name: "a comment closed by its own opening", shape: "<!-->", tag: false},
		{name: "a comment closed by a dash of its opening", shape: "<!--->", tag: false},
		{name: "a closing tag named by a digit", shape: "</3>", tag: false},
		{name: "a name starting with a digit", shape: "<3b>", tag: false},
		{name: "an attribute holding an at sign", shape: "<b c=@>", tag: false},
		{name: "a lone <", shape: "a < b", tag: false},
		{name: "a tag the text ends inside", shape: "<b", tag: false},
		{name: "a comment the text never closes", shape: "<!--", tag: false},
		{name: "a quote the text never closes", shape: "<a t='x", tag: false},
		{name: "a slash before a space", shape: "<br/ >", tag: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			source := "zqai " + row.shape + " kept"
			var headline string
			var tag bool
			if err := database.Pool.QueryRow(ctx,
				`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3),
				        exists (select from ts_debug('english', search_text($1)) where alias = 'tag')`,
				source, "zqai", headlineOptions).Scan(&headline, &tag); err != nil {
				t.Fatalf("cut the headline of %q: %v", source, err)
			}
			if tag != row.tag {
				t.Fatalf("ts_debug reads a tag in %q: %v, want %v", source, tag, row.tag)
			}
			plain := strings.NewReplacer(markStart, "", markEnd, "").Replace(headline)
			if verbatim := strings.Contains(source, plain); verbatim == row.tag {
				t.Fatalf("the headline %q stands in %q verbatim: %v, want %v", headline, source, verbatim, !row.tag)
			}
			if got, want := pmdoc.SearchSnippet(headline, source, markStart, markEnd, pmdoc.DisplayLatest), markStart+"zqai"+markEnd+" "+row.shape+" kept"; got != want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, source, got, want)
			}
		})
	}
}

// A match inside a block of HTML is marked in a document hit's snippet tree as in its snippet.
// For zqai in the <details> body below ts_headline writes each tag as a space, and SearchSnippet
// sets the tags back, so the snippet is the whole body, which the display read draws as one html
// node; the tree marks the word only because the highlight walk cuts that node's value around it,
// the web drawing an html node as its text. The headline is the database's, cut as the search
// cuts it, and the row is a search row of a document hit (searchRowShape), so the scan reads it
// as a search answers it.
func TestSearchScanMarksAMatchInsideABlockOfHTMLTags(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const source = "<details>\n<summary>Notes</summary>\nThe <b>zqai</b> rig\n</details>"
	var headline string
	if err := database.Pool.QueryRow(ctx,
		`select ts_headline('english', search_text($1), websearch_to_tsquery('english', $2), $3)`,
		source, "zqai", headlineOptions).Scan(&headline); err != nil {
		t.Fatalf("cut the headline of %q: %v", source, err)
	}
	rows, err := database.Pool.Query(ctx, searchRowShape, headline, source)
	if err != nil {
		t.Fatalf("query the headline row: %v", err)
	}
	defer rows.Close()
	response, err := scanSearchRows(rows, "zqai", 20, 0, true)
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
	if strings.Contains(string(tree), markStart) || strings.Contains(string(tree), markEnd) {
		t.Errorf("a sentinel reached the snippet tree: %s", tree)
	}
}
