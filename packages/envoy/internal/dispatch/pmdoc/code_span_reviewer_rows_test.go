package pmdoc

import (
	"strings"
	"testing"
)

// The reviewer's rows m1 to m6, each in the reviewer's three templates. At the top level, the
// line `---`, `***` or `===` under `x `a|b` changes the paragraph only until `-|-`, a delimiter row
// of as many cells as that line, is run onto it, so the final writing needs that one space and
// writes the first line ending as it is (m1 to m3, and m4 with CRLF). In a quote and a list item
// the lines after the first are lazy: `---`, `***` and `- - -` there are thematic breaks that end
// the container, so the first line ending stays a space, and a lazy line heads no table and
// underlines no heading, so the line ending before `-|-` stays, and m3 keeps both. m5 and m6 are
// controls: in every place their first line ending stays a space, since Go reads it otherwise
// written as it is.
func TestCodeSpanReviewerRestorationRows(t *testing.T) {
	t.Parallel()
	templates := []struct{ place, template string }{
		{"top", "x `probe`\n\nnext\n\n# h\n"},
		{"quote", "> x `probe`\n\nnext\n"},
		{"list", "- x `probe`\n\nnext\n"},
	}
	rows := []struct {
		name, value string
		// top and nested are the code Go writes at the top level and in a quote or a list item.
		top, nested string
		// control says that the first line ending stays a space in every place; otherwise the top
		// level writes it as it is.
		control bool
	}{
		{"m1", "a|b\n---\n-|-\nc", "a|b\n--- -|-\nc", "a|b ---\n-|-\nc", false},
		{"m2", "a|b\n***\n-|-\nc", "a|b\n*** -|-\nc", "a|b ***\n-|-\nc", false},
		{"m3", "a|b\n===\n-|-\nc", "a|b\n=== -|-\nc", "a|b\n===\n-|-\nc", false},
		{"m4", "a|b\r\n---\r\n-|-\r\nc", "a|b\r\n--- -|-\r\nc", "a|b ---\r\n-|-\r\nc", false},
		{"m5", "b\n---\n-|-\nc", "b ---\n-|-\nc", "b ---\n-|-\nc", true},
		{"m6", "a|b\n- - -\n-|-\nc", "a|b - - - -|-\nc", "a|b - - -\n-|-\nc", true},
	}
	for _, place := range templates {
		for _, row := range rows {
			t.Run(place.place+"/"+row.name, func(t *testing.T) {
				code := row.nested
				if place.place == "top" {
					code = row.top
				}
				markdown, err := Render(codeBudgetDocument(t, place.template, row.value))
				if err != nil {
					t.Fatal(err)
				}
				if want := strings.Replace(place.template, "probe", code, 1); markdown != want {
					t.Fatalf("Render() = %q, want %q", markdown, want)
				}
				back, err := Parse(markdown)
				if err != nil {
					t.Fatalf("Go refuses %q: %v", markdown, err)
				}
				if want := codeBudgetDocument(t, place.template, code); !back.Equal(want) {
					got, _ := back.JSON()
					expected, _ := want.JSON()
					t.Fatalf("Go reads %q as %s, want %s", markdown, got, expected)
				}
				first := strings.IndexAny(row.value, "\r\n")
				ending := row.value[first : first+1]
				if ending == "\r" {
					ending = "\r\n"
				}
				switch {
				case row.control:
					if !strings.HasPrefix(code, row.value[:first]+" ") {
						t.Fatalf("Go writes the code as %q, want its first line ending a space", code)
					}
					restored := row.value[:first] + ending + code[first+1:]
					again := strings.Replace(place.template, "probe", restored, 1)
					if back, err := Parse(again); err == nil && back.Equal(codeBudgetDocument(t, place.template, restored)) {
						t.Fatalf("control: Go reads %q with its first line ending as it is, so the space is not needed", again)
					}
				case place.place == "top":
					if !strings.HasPrefix(code, row.value[:first]+ending) {
						t.Fatalf("Go writes the code as %q, want its first line ending as it is", code)
					}
				}
			})
		}
	}
}
