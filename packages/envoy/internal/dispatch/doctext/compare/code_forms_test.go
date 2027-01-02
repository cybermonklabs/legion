package compare_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestTheEditorChangesTheAnswerAboutCodeInEachNamedForm(t *testing.T) {
	t.Parallel()
	editor := editorcode.New(editorUnder(t, doctexttest.StartPeer(t)), pmdoc.ServedSchema)
	documents := compare.Documents{Pmdoc: doctext.Go(), Editor: editor, Projects: map[string]bool{"CORE": true}}
	for _, row := range []struct {
		form, markdown, word       string
		codeToday, codeInTheEditor bool
	}{
		{"an indented line under a table", "| a |\n| --- |\n| 1 |\n    CORE-1\n", "CORE-1", false, true},
		{"an indented line under a line of = below a link definition", "[a]: /u\n===\n    CORE-1\n", "CORE-1", true, false},
		{"a line under a ::: line that opens no typed block", ":::note\n    CORE-1\n:::\n", "CORE-1", false, true},
		{"a line beside a lone carriage return", "a\r\r    CORE-1\n", "CORE-1", false, true},
		{"an issue of an existing project in a code span in front matter", "---\na: `CORE-1`\n---\n\nb\n", "CORE-1", true, false},
		{"words like a reference in a code span in front matter", "---\na: `NONE-1`\n---\n\nb\n", "NONE-1", true, false},
		{"a code span in front matter", "---\na: `word`\n---\n\nb\n", "word", true, false},
		{"a backtick in an address, a footnote's label or a link definition", "https://a.example/`b and CORE-1` c\n", "CORE-1", true, false},
		{"a backtick in a table or in the paragraph above it", "| a ` b | CORE-1 ` c |\n| --- | --- |\n", "CORE-1", true, false},
		{"", "a `CORE-1` b\n", "CORE-1", true, true},
		{"", "a\n\n    CORE-1\n", "CORE-1", true, true},
		{"", "| a |\n| --- |\n| CORE-1 |\n", "CORE-1", false, false},
	} {
		at := strings.Index(row.markdown, row.word)
		for _, asked := range []struct {
			name  string
			codec doctext.Codec
			want  bool
		}{{"today's code", documents.Pmdoc, row.codeToday}, {"the editor's code", documents.Editor, row.codeInTheEditor}} {
			places, err := asked.codec.Places(t.Context(), []doctext.Piece{{Markdown: row.markdown, Source: doctext.Stored, Place: doctext.Whole}})
			if err != nil {
				t.Fatal(err)
			}
			if got := text.InCode(places[0].Code, at); got != asked.want {
				t.Errorf("%s: in %q %s has %s in code: %v, want %v", row.form, row.markdown, asked.name, row.word, got, asked.want)
			}
		}
		found, err := documents.Compare(t.Context(), row.markdown)
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		if row.form != "" {
			want = []string{row.form}
		}
		if !slices.Equal(found.CodeForms, want) {
			t.Errorf("%q: the comparison names the forms %q, want %q", row.markdown, found.CodeForms, want)
		}
	}
}
