package search_test

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"strings"
	"testing"
)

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
		{name: "a comment of 2,047 bytes", shape: "<!--" + strings.Repeat("x", 2040) + "-->", tag: true},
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
				source, "zqai", searchtest.HeadlineOptionsFor(searchtest.MarkStart, searchtest.MarkEnd)).Scan(&headline, &tag); err != nil {
				t.Fatalf("cut the headline of %q: %v", source, err)
			}
			if tag != row.tag {
				t.Fatalf("ts_debug reads a tag in %q: %v, want %v", source, tag, row.tag)
			}
			plain := strings.NewReplacer(searchtest.MarkStart, "", searchtest.MarkEnd, "").Replace(headline)
			if verbatim := strings.Contains(source, plain); verbatim == row.tag {
				t.Fatalf("the headline %q stands in %q verbatim: %v, want %v", headline, source, verbatim, !row.tag)
			}
			if got, want := pmdoc.SearchSnippet(headline, source, searchtest.MarkStart, searchtest.MarkEnd, pmdoc.DisplayLatest).Markdown, searchtest.MarkStart+"zqai"+searchtest.MarkEnd+" "+row.shape+" kept"; got != want {
				t.Errorf("SearchSnippet(%q, %q) = %q, want %q", headline, source, got, want)
			}
		})
	}
}
