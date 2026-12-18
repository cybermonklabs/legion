package pmdoc

import (
	"strings"
	"testing"
)

// TestEachWorkCounterCountsWhatItsOperationReaches runs serially so no other test writes to
// the process counters between the two reads for each operation.
func TestEachWorkCounterCountsWhatItsOperationReaches(t *testing.T) {
	document := func(children ...*Node) *Node {
		return &Node{Type: "doc", Children: children}
	}
	parse := func(markdown string, read func() uint64) func(*testing.T) uint64 {
		return func(t *testing.T) uint64 {
			before := read()
			if _, err := ParseRendering(markdown); err != nil {
				t.Fatal(err)
			}
			return read() - before
		}
	}
	update := func(initial, want *Node) func(*testing.T) uint64 {
		return func(t *testing.T) uint64 {
			doc, frag := writeTree(t, initial)
			before := UpdateWork()
			writeUpdate(t, doc, frag, want)
			return UpdateWork() - before
		}
	}
	scanComments := func(value string) func(*testing.T) uint64 {
		return func(*testing.T) uint64 {
			before := ScanWork()
			withoutHTMLComments(value)
			return ScanWork() - before
		}
	}

	a, b, c, d, e := paragraph("one"), paragraph("two"), paragraph("three"), paragraph("four"), paragraph("five")
	heading := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}}, Children: b.Children}
	heading2 := &Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(2.0)}}, Children: d.Children}
	longA, longB, longC := paragraph(strings.Repeat("a", 32)), paragraph(strings.Repeat("b", 32)), paragraph(strings.Repeat("c", 32))
	edited := paragraph(strings.Repeat("b", 16) + "x" + strings.Repeat("b", 15))

	for _, row := range []struct {
		name    string
		run     func(*testing.T) uint64
		want    uint64
		atLeast bool
	}{
		{
			// The declaration walk must reach all 64 bytes after its opener to give up.
			name: "P1 unclosed declaration", run: parse("p <!a"+strings.Repeat("x", 64), ParseWork), want: 64, atLeast: true,
		},
		{
			name: "P2 no tab", run: parse(strings.Repeat("x", 200), ScanWork), want: 200,
		},
		{
			name: "P2 first tab", run: parse(strings.Repeat("x", 10)+"\t"+strings.Repeat("x", 189), ScanWork), want: 11,
		},
		{
			// readSource reads all 4 bytes for tabs. The delimiter scan reads the 3 tildes
			// before tildeParser refuses the run. It refuses the remaining starts without scanning.
			name: "P3 refused tilde run", run: parse("a~~~", ScanWork), want: 4 + 3,
		},
		{
			// The initial check and the first opener search each reach the end of `ab<!--`.
			// The closer search reaches through `xyz--`; the next opener search reads all of `tail`.
			name: "D1 closed HTML comment", run: scanComments("ab<!--xyz-->tail"), want: 6 + 6 + 5 + 4,
		},
		{
			// Both opener searches reach the end of `ab<!--`; the closer search reads all of `xyz`.
			name: "D1 unclosed HTML comment", run: scanComments("ab<!--xyz"), want: 6 + 6 + 3,
		},
		{
			// With no opener, only the initial check reads the value.
			name: "D1 no HTML comment", run: scanComments("no comment"), want: 10,
		},
		{
			// The closing-bracket search must read all 31 bytes after the first opener.
			name: "R1 unclosed brackets", want: 31, atLeast: true,
			run: func(t *testing.T) uint64 {
				doc := document(paragraph(strings.Repeat("[a", 16)))
				before := RenderWork()
				if _, err := Render(doc); err != nil {
					t.Fatal(err)
				}
				return RenderWork() - before
			},
		},
		{
			// The live list has 2 children. The two equal paragraphs list 1 text each.
			// The inserts build 3 paragraphs and 3 texts. ygo's search for index 2 is not counted.
			name: "U1 append", run: update(document(a, b), document(a, b, c, d, e)), want: 2 + (1 + 1) + (3 + 3),
		},
		{
			// The live list has 3 children. The kept ends list 1 text each. Deleting the middle
			// run deletes 1 child. The inserts build 1 heading and 1 text. ygo's searches for
			// index 1 are not counted.
			name: "U2 replace", run: update(document(a, b, c), document(a, heading, c)), want: 3 + (1 + 1) + 1 + (1 + 1),
		},
		{
			// The live lists have 1 paragraph and 1 text. Neither end of the outer equality
			// check matches, listing the one text twice. Both ends are still paragraphs,
			// so the two equality factors list 1 text each. Emptying the text deletes 32 units.
			name: "U3 empty text", run: update(document(longA), document(paragraph(""))), want: (1 + 1) + (1 + 1) + (1 + 1) + 32,
		},
		{
			// The live list has 5 children. The kept prefix lists 1 text per paragraph.
			// Deleting the tail deletes 3 children; ygo's search for index 2 is not counted.
			name: "U4 delete tail", run: update(document(a, b, c, d, e), document(a, b)), want: 5 + (1 + 1) + 3,
		},
		{
			// The live lists have 3 paragraphs and 1 text. Each outer end lists 1 text from
			// its kept paragraph and 1 from the mismatching middle. Both ends of the remaining
			// run are paragraphs, so the two equality factors list 1 text each. The text delete
			// and insert each remove or insert 1 unit; ygo's searches for index 16 are not counted.
			name: "U5 edit text", run: update(document(longA, longB, longC), document(longA, edited, longC)),
			want: (3 + 1) + (1 + 1 + 1 + 1) + (1 + 1) + 1 + 1,
		},
		{
			// Every other block changes type, as in TestUpdateIsLinearInTheBlockCount's replacing
			// every other block, which counts 3 items a block. The live list has 4 children. The
			// kept paragraph at the right end lists its 1 text, and so does the kept paragraph
			// between the two runs. Each heading is a run of its own: it is deleted, and a
			// paragraph and its text are inserted in its place.
			name: "U6 replace every other block", run: update(document(heading, a, heading2, b), document(c, a, d, b)),
			want: 4 + 1 + 1 + (1 + 1 + 1) + (1 + 1 + 1),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := row.run(t)
			if row.atLeast {
				if got < row.want {
					t.Errorf("work = %d, want at least %d", got, row.want)
				}
			} else if got != row.want {
				t.Errorf("work = %d, want %d", got, row.want)
			}
		})
	}
}
