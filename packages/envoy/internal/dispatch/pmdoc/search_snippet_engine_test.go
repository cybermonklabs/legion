package pmdoc

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// mustSearchSnippet is SearchSnippet, failing t where the Markdown engine reads no syntax tree of
// the source.
func mustSearchSnippet(t testing.TB, headline, source, start, stop string, mode DisplayMode) string {
	t.Helper()
	snippet, err := SearchSnippet(headline, source, start, stop, mode)
	if err != nil {
		t.Fatalf("SearchSnippet(%.80q, %.80q): %v", headline, source, err)
	}
	return snippet
}

// A hit whose source the Markdown engine reads no syntax tree of answers the engine's error from
// SearchSnippet, rather than a cut that reads the source as holding no code.
func TestASearchSnippetAnswersTheEngineErrorOfItsSourcesCode(t *testing.T) {
	// Not parallel: text.UseEngineForTest changes the engine every reader of the process reads by.
	want := mdengine.ErrClosed
	engine, err := mdengine.New(mdengine.Config{})
	if err != nil {
		want = err
	} else {
		engine.Close()
		t.Cleanup(text.UseEngineForTest(engine))
	}
	words := strings.Repeat("word ", SearchSnippetWords)
	source := words + "zqai " + words
	headline := snippetStart + "zqai" + snippetStop
	if _, err := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest); !errors.Is(err, want) {
		t.Errorf("SearchSnippet() error = %v, want %v", err, want)
	}
}
