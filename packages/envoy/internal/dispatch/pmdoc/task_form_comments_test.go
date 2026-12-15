package pmdoc

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A task-form comment is an inline HTML atom of value `<!-- -->` that is all a task's first
// paragraph holds: under a checked, an unchecked or an upper-case box, in a bullet or an ordered
// list, in a quote and nested in another item. The reading places each atom at its bytes in the text
// with line feeds alone, and says the paragraph is closed where a whole line, its line feed
// included, stands after it: a heading, a quote or a blank line. A paragraph that runs to the end of
// the text, one whose last line ends the text with its line feed, and one whose next line is cut
// short are not closed. An atom with words before or after it, or on the next line, a second atom,
// an atom in an item with no box, in a later paragraph of a task or in a plain paragraph is read
// and is no task's empty paragraph, and a comment of another value, or the comment alone on its
// line, which is a block of HTML and no inline atom, is not read at all. A byte order mark the text
// starts with is dropped, as the display read drops it, so a task on the first line after it is read
// and each place is in the text without the mark, and its Source past the mark; a second mark is
// text, which leaves the line a plain paragraph. Each CR LF before a comment is one line feed in its
// place, and two bytes before its Source, and each U+0000 three bytes in its place, the U+FFFD the
// read writes for it, and one before its Source.
func TestATaskFormCommentIsAllATasksFirstParagraphHolds(t *testing.T) {
	t.Parallel()
	form := func(start int, closed bool) []TaskFormPlace {
		return []TaskFormPlace{{Start: start, Stop: start + len(TaskFormComment), Source: start, Form: true, Closed: closed}}
	}
	atom := func(starts ...int) []TaskFormPlace {
		var places []TaskFormPlace
		for _, start := range starts {
			places = append(places, TaskFormPlace{Start: start, Stop: start + len(TaskFormComment), Source: start})
		}
		return places
	}
	for _, row := range []struct {
		name, markdown string
		want           []TaskFormPlace
	}{
		{"checked, before a heading", "- [x] <!-- -->\n  # KEEP\n", form(6, true)},
		{"unchecked, before a quote", "- [ ] <!-- -->\n  > KEEP\n", form(6, true)},
		{"upper-case box, before a blank line", "- [X] <!-- -->\n\n  KEEP\n", form(6, true)},
		{"in an ordered list", "1. [x] <!-- -->\n   # KEEP\n", form(7, true)},
		{"in a quote", "> - [x] <!-- -->\n>   # KEEP\n", form(8, true)},
		{"nested in an item", "- a\n  - [x] <!-- -->\n    # KEEP\n", form(12, true)},
		{"carriage returns", "- [x] <!-- -->\r\n  # KEEP\r\n", form(6, true)},
		{"carriage returns before the task", "Words.\r\n\r\n- [x] <!-- -->\r\n  # KEEP\r\n", []TaskFormPlace{{Start: 14, Stop: 22, Source: 16, Form: true, Closed: true}}},
		{"a U+0000 and carriage returns before the task", "a\x00\r\n\r\n- [x] <!-- -->\r\n  # KEEP\r\n", []TaskFormPlace{{Start: 12, Stop: 20, Source: 12, Form: true, Closed: true}}},
		{"a byte order mark before the task", "\ufeff- [x] <!-- -->\n  # KEEP\n", form(6, true)},
		{"a byte order mark before a later task", "\ufeffWords.\n\n- [x] <!-- -->\n  # KEEP\n", form(14, true)},
		{"a second byte order mark", "\ufeff\ufeff- [x] <!-- -->\n  # KEEP\n", atom(9)},
		{"the paragraph runs to the end", "- [x] <!-- -->", form(6, false)},
		{"a line feed and no line after it", "- [x] <!-- -->\n", form(6, false)},
		{"the line after is cut short", "- [x] <!-- -->\n  # KE", form(6, false)},
		{"words after it", "- [x] <!-- --> words\n  # KEEP\n", atom(6)},
		{"words before it", "- [x] words <!-- -->\n  # KEEP\n", atom(12)},
		{"words on the next line", "- [x] <!-- -->\nwords\n", atom(6)},
		{"a second comment", "- [x] <!-- --> <!-- -->\n", atom(6, 15)},
		{"an item with no box", "- a <!-- -->\n", atom(4)},
		{"a later paragraph of a task", "- [x] words\n\n  a <!-- -->\n", atom(17)},
		{"a plain paragraph", "a <!-- -->\n", atom(2)},
		{"a comment of another value", "- [x] <!-- c -->\n  # KEEP\n", nil},
		{"the comment alone on its line", "<!-- -->\n", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := slices.Clone(row.want)
			if strings.HasPrefix(row.markdown, "\ufeff") {
				for index := range want {
					want[index].Source += len("\ufeff")
				}
			}
			reading := DisplayGrammarNow().ReadTaskFormComments(row.markdown)
			if reading.Stopped || reading.Unread || !slices.Equal(reading.Comments, want) {
				t.Fatalf("ReadTaskFormComments(%q) = %+v, want the comments %+v of a complete parse", row.markdown, reading, want)
			}
		})
	}
}

// Both ways a cut's comment is decided read the complete parse of a text, not its display read's
// fallbacks. A text whose complete parse the weighed element limit refuses, and one whose list holds
// a table row wider than its header, are each shown by the display read with the list as literal
// text, and each is read here as goldmark parsed it: its comment is a task's empty first paragraph,
// closed by the heading under it. A text whose parse the element guard stopped part-way is Stopped,
// and its reading holds no comment, though the comment stands in the part the guard let through.
func TestATaskFormReadingReadsTheCompleteParseAndNoneTheGuardStopped(t *testing.T) {
	t.Parallel()
	head := "- [x] <!-- -->\n  # KEEP\n\n"
	for _, row := range []struct{ name, markdown string }{
		{"the weighed element limit", head + strings.Repeat("# a\n", MaxDocumentElements/4+1)},
		{"a table row wider than its header", head + "  | H |\n  | - |\n  | a | EXTRA |\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shown := ReadForDisplay(row.markdown, DisplayLatest)
			if first := shown.Children[0]; first.Type != "paragraph" || len(first.Children) == 0 || first.Children[0].Text != "- [x] <!-- -->" {
				encoded, _ := json.Marshal(shown.toDisplayJSON())
				t.Fatalf("the display read shows %s, want the list as literal text, first `- [x] <!-- -->`", shorten(encoded))
			}
			want := []TaskFormPlace{{Start: 6, Stop: 14, Source: 6, Form: true, Closed: true}}
			if reading := DisplayGrammarNow().ReadTaskFormComments(row.markdown); reading.Stopped || reading.Unread || !slices.Equal(reading.Comments, want) {
				t.Fatalf("ReadTaskFormComments = %+v, want %+v of the complete parse", reading, want)
			}
		})
	}
	t.Run("the element guard", func(t *testing.T) {
		t.Parallel()
		if reading := DisplayGrammarNow().ReadTaskFormComments(head + strings.Repeat("a\n", 70_000)); !reading.Stopped || len(reading.Comments) != 0 {
			t.Fatalf("ReadTaskFormComments = %+v, want a Stopped reading holding no comment", reading)
		}
	})
}

// A link reference definition of the box after a task leaves the box a task's: Go's display read
// keeps the task's checked state and the empty comment that is all its first paragraph holds, holds
// no link, and the reading takes that comment as the form's. Each row logs Go's reading, which the
// drawing record sets beside the browser parser's reading of the same text.
func TestADefinitionOfTheBoxAfterATaskReadsAsNoLink(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		markdown string
		checked  bool
	}{
		{"- [x] <!-- -->\n  # KEEP\n\n[x]: /url\n", true},
		{"- [ ] <!-- -->\n  # KEEP\n\n[ ]: /url\n", false},
	} {
		t.Run(row.markdown[:5], func(t *testing.T) {
			t.Parallel()
			shown := ReadForDisplay(row.markdown, DisplayLatest)
			links := 0
			walk(shown, func(node *Node, _ []int, _, _ int) bool {
				if node.Type == "link" {
					links++
				}
				for _, mark := range node.Marks {
					if mark.Type == "link" {
						links++
					}
				}
				return true
			})
			if len(shown.Children) == 0 || len(shown.Children[0].Children) == 0 {
				t.Fatalf("the display read holds no list item: %s", BlockNames(shown.Children))
			}
			item := shown.Children[0].Children[0]
			checked, task := attrsOf[ListItemAttrs](item.Attrs.Core).Checked.Get()
			var first []string
			if len(item.Children) > 0 {
				for _, child := range item.Children[0].Children {
					first = append(first, child.Type+" "+attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value()+child.Text)
				}
			}
			reading := DisplayGrammarNow().ReadTaskFormComments(row.markdown)
			t.Logf("observed: Go reads %q as a task %t, checked %t, first paragraph %q, %d links, form comments %+v", row.markdown, task, checked, first, links, reading.Comments)
			if !task || checked != row.checked || !slices.Equal(first, []string{"html " + TaskFormComment}) || links != 0 {
				t.Errorf("the display read is a task %t, checked %t, first paragraph %q, %d links; want a task checked %t, its first paragraph the empty comment alone, no link", task, checked, first, links, row.checked)
			}
			if len(reading.Comments) != 1 || !reading.Comments[0].Form {
				t.Errorf("ReadTaskFormComments = %+v, want the one comment as the form's", reading.Comments)
			}
		})
	}
}

// shorten is an encoded tree cut to its first 300 bytes, for a failure to show.
func shorten(encoded []byte) string {
	if len(encoded) > 300 {
		return string(encoded[:300]) + "…"
	}
	return string(encoded)
}

// A tree drawn without a task-form comment is the display tree of the same text with that one html
// node taken out and nothing else changed: the list item keeps its box and its checked state, its
// paragraph stays, empty, and its blocks follow it, in the latest and the version mode, in a text
// the display read takes block by block because a later table is wider than its header, and in a
// text read with a stand-in footnote definition after it. A Start that names no atom, and no Start
// at all, draw the display tree itself.
func TestATreeWithoutATaskFormCommentIsTheDisplayTreeLessThatNode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown string
		mode           DisplayMode
	}{
		{"checked, before a heading", "- [x] <!-- -->\n  # KEEP\n", DisplayLatest},
		{"unchecked, before a quote, in a version", "- [ ] <!-- -->\n  > KEEP\n", DisplayVersion},
		{"read block by block", "- [x] <!-- -->\n  # KEEP\n\n| H |\n| - |\n| a | EXTRA |\n", DisplayLatest},
		{"with a stand-in definition after it", WithStandInDefinitions("- [x] <!-- -->\n  # KEEP [^n]\n", []string{"n"}, false), DisplayLatest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reading := DisplayGrammarNow().ReadTaskFormComments(row.markdown)
			if len(reading.Comments) != 1 || !reading.Comments[0].Form {
				t.Fatalf("ReadTaskFormComments = %+v, want one task-form comment", reading)
			}
			want := ReadForDisplay(row.markdown, row.mode)
			if !takeTaskFormAtom(want) {
				encoded, _ := json.Marshal(want.toDisplayJSON())
				t.Fatalf("the display tree %s holds no task whose first paragraph is the comment alone", shorten(encoded))
			}
			wanted, err := json.Marshal(want.toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			if got := DisplayJSONWithout(row.markdown, row.mode, []int{reading.Comments[0].Start}); !bytes.Equal(got, wanted) {
				t.Fatalf("DisplayJSONWithout is\n\t%s\nwant the display tree less the comment's node\n\t%s", got, wanted)
			}
			for _, hidden := range [][]int{nil, {reading.Comments[0].Start + 1}} {
				if got, whole := DisplayJSONWithout(row.markdown, row.mode, hidden), DisplayJSON(row.markdown, row.mode); !bytes.Equal(got, whole) {
					t.Fatalf("DisplayJSONWithout(%v) is\n\t%s\nwant the display tree\n\t%s", hidden, got, whole)
				}
			}
		})
	}
}

// takeTaskFormAtom takes the html node out of the first list item of doc whose box is read and
// whose first paragraph holds that node alone, of value TaskFormComment, and says whether it found
// one.
func takeTaskFormAtom(doc *Node) bool {
	if _, boxed := attrsOf[ListItemAttrs](doc.Attrs.Core).Checked.Get(); doc.Type == "list_item" && boxed && len(doc.Children) > 0 {
		paragraph := doc.Children[0]
		if paragraph.Type == "paragraph" && len(paragraph.Children) == 1 && paragraph.Children[0].Type == "html" &&
			attrsOf[HTMLAttrs](paragraph.Children[0].Attrs.Core).Value.Value() == TaskFormComment {
			paragraph.Children = nil
			return true
		}
	}
	for _, child := range doc.Children {
		if takeTaskFormAtom(child) {
			return true
		}
	}
	return false
}
