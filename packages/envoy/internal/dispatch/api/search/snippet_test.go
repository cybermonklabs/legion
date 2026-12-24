package search_test

import (
	searchroutes "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchtest"
	"strings"
	"testing"
)

func TestMarkSnippetEscapesMarkupBeforeInjectingSearchMarks(t *testing.T) {
	t.Parallel()
	snippet := searchroutes.MarkSnippet("<script>alert(1)</script> "+searchtest.MarkStart+"astrolabe"+searchtest.MarkEnd+" <mark>x</mark>", searchtest.MarkStart, searchtest.MarkEnd)
	if !strings.Contains(snippet, "&lt;script&gt;") || !strings.Contains(snippet, "&lt;mark&gt;x&lt;/mark&gt;") {
		t.Fatalf("snippet %q did not escape user markup", snippet)
	}
	if strings.Count(snippet, "<mark>") != 1 || !strings.Contains(snippet, "<mark>astrolabe</mark>") {
		t.Fatalf("snippet %q did not retain exactly one search mark", snippet)
	}
}
