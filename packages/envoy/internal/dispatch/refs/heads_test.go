package refs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestTheHeadsAReaderDrawsCutNoReferenceInHalf holds each head heads.go cuts, and each reader of
// one, to mentions.HeadRefs: a key the bound falls inside is left out whole rather than shown as
// `CORE-12`, a working link to another issue. The API's rows hold the subject, the candidate's
// first line and the excerpts an edge shows to the same rule end to end.
func TestTheHeadsAReaderDrawsCutNoReferenceInHalf(t *testing.T) {
	t.Parallel()
	core := text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}
	t.Run("a first line", func(t *testing.T) {
		lead := strings.Repeat("x", 151)
		got, _ := FirstLine("\n  "+lead+" CORE-1234 decides it.\nMore.", text.Origins{})
		if want := lead + "…"; got != want {
			t.Fatalf("FirstLine = %q, want %q", got, want)
		}
	})
	t.Run("a document mention's block excerpt", func(t *testing.T) {
		block := "CORE-1 " + strings.Repeat("y", 464)
		markdown := block + " CORE-1234 follows."
		excerpts := MentionExcerpts(markdown, []model.ArtifactBlock{{ID: "p1", From: 0, To: len(markdown)}},
			[]text.Located{{Ref: core, Offset: 0}}, text.Origins{})
		if got := excerpts[Target{Kind: "issue", ID: "CORE-1"}]; got != (model.GraphExcerpt{BlockID: "p1", Text: block}) {
			t.Fatalf("the excerpt = %#v, want the block's %d runes before the key", got, len(block))
		}
	})
	t.Run("an edit that moves no head an edge shows", func(t *testing.T) {
		// 232 runes, so the key after them crosses the cut at 240 in both texts: the head an edge
		// shows is the lead in both, though the first 240 runes of the two differ.
		lead := strings.Repeat("x", 231) + " "
		if got := EditedTargets(lead+"CORE-1234 a", lead+"CORE-1294 b", text.Origins{}, []text.Ref{core}); got != nil {
			t.Fatalf("EditedTargets = %#v, want none: the head an edge shows did not move", got)
		}
		if got := EditedTargets("A first.", "A second.", text.Origins{}, []text.Ref{core}); len(got) != 1 {
			t.Fatalf("EditedTargets = %#v, want the cited target: the head moved", got)
		}
	})
}

// A first line is cut as the whole text it starts only where it starts at its text's first byte,
// and as a piece of that text everywhere else, so a U+FEFF it starts with is a byte order mark
// there alone. As a piece, the line behind the mark holds the mark as its first character and an
// address the bound falls inside is left out whole, so the line is the mark and `…`: a document
// block's text is a piece of its document even where its first line starts the block, and an item
// body's line after a blank line is a piece of the body. A body that starts with the mark drops it
// before its references are read, so the head of the mark alone is a head of nothing and the cut by
// length stands in: the same line is cut otherwise at the body's first byte than after a blank
// line. Each candidate carries the rule its first line was cut by, which the read of its tree
// follows.
func TestAFirstLineIsAPieceUnlessItStartsItsText(t *testing.T) {
	t.Parallel()
	line := "\ufeffdispatch://CORE-1/artifact/" + strings.Repeat("a", 200)
	// whole is line cut by length to firstLineRunes, its ellipsis included.
	whole := string([]rune(line)[:firstLineRunes-1]) + "…"
	block := blockCandidate("p1", line, documentParent{}, text.Origins{})
	if block.FirstLine != "\ufeff…" || !block.FirstLinePiece {
		t.Errorf("the block candidate of %q has the first line %q (a piece: %v), want %q, a piece", line, block.FirstLine, block.FirstLinePiece, "\ufeff…")
	}
	for _, test := range []struct {
		name, body, want string
		piece            bool
	}{
		{"an item body whose first line follows a blank line", "\n" + line, "\ufeff…", true},
		{"an item body that starts with the mark", line, whole, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, piece := FirstLine(test.body, text.Origins{}); got != test.want || piece != test.piece {
				t.Errorf("FirstLine(%q) = %q, %v, want %q, %v", test.body, got, piece, test.want, test.piece)
			}
			candidate, err := itemCandidate("comment", "c1", nil, "", "", test.body, text.Origins{}, postMarks{})
			if err != nil {
				t.Fatalf("itemCandidate: %v", err)
			}
			if candidate.FirstLine != test.want || candidate.FirstLinePiece != test.piece {
				t.Errorf("the comment candidate of %q has the first line %q (a piece: %v), want %q (a piece: %v)",
					test.body, candidate.FirstLine, candidate.FirstLinePiece, test.want, test.piece)
			}
			if !test.piece {
				afterBlank, _ := FirstLine("\n"+test.body, text.Origins{})
				if candidate.FirstLine == afterBlank {
					t.Errorf("the line %q is cut to %q both at its body's first byte and after a blank line, want the two rules to differ", line, candidate.FirstLine)
				}
			}
		})
	}
}

// A first line is chosen after the one U+FEFF its whole text starts with is dropped, as the browser
// reads the text: a body of the mark, a blank line and "Ship it" shows "Ship it", a piece of the
// body, since it starts past the byte behind the mark. A second mark is no byte order mark but the
// first line's text, so a body of two marks starts its first line at that byte: the line keeps
// the dropped mark ahead of the second and is cut as the whole text it starts, whose tree read
// drops that one mark. Each candidate carries the rule its first line was cut by.
func TestAFirstLineIsChosenPastTheMarkItsTextStartsWith(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, body, want string
		piece            bool
	}{
		{"a body of the mark, a blank line and a line", "\ufeff\nShip it", "Ship it", true},
		{"a body of two marks, a blank line and a line", "\ufeff\ufeff\nShip it", "\ufeff\ufeff", false},
		{"a body of two marks and a word", "\ufeff\ufeffX", "\ufeff\ufeffX", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, piece := FirstLine(test.body, text.Origins{}); got != test.want || piece != test.piece {
				t.Errorf("FirstLine(%q) = %q, %v, want %q, %v", test.body, got, piece, test.want, test.piece)
			}
			candidate, err := itemCandidate("comment", "c1", nil, "", "", test.body, text.Origins{}, postMarks{})
			if err != nil {
				t.Fatalf("itemCandidate: %v", err)
			}
			if candidate.FirstLine != test.want || candidate.FirstLinePiece != test.piece {
				t.Errorf("the comment candidate of %q has the first line %q (a piece: %v), want %q (a piece: %v)",
					test.body, candidate.FirstLine, candidate.FirstLinePiece, test.want, test.piece)
			}
		})
	}
}
