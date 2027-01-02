package refs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestTheHeadsAReaderDrawsCutNoReferenceInHalf(t *testing.T) {
	t.Parallel()
	core := text.Ref{Kind: "issue", IssueKey: "CORE-1", ID: "CORE-1"}
	t.Run("a first line", func(t *testing.T) {
		lead := strings.Repeat("x", 151)
		got := FirstLineCut("\n  "+lead+" CORE-1234 decides it.\nMore.", FirstLineRunes).Head(text.Origins{})
		if want := lead + "…"; got != want {
			t.Fatalf("FirstLine = %q, want %q", got, want)
		}
	})
	t.Run("a document mention's block excerpt", func(t *testing.T) {
		block := "CORE-1 " + strings.Repeat("y", 464)
		markdown := block + " CORE-1234 follows."
		excerpts := MentionExcerpts(markdown, []pmdoc.BlockOffset{{ID: "p1", From: 0, To: len(markdown)}},
			[]text.Located{{Ref: core, Offset: 0}}, text.Origins{})
		if got := excerpts[Target{Kind: "issue", ID: "CORE-1"}]; got != (model.GraphExcerpt{BlockID: "p1", Text: block}) {
			t.Fatalf("the excerpt = %#v, want the block's %d runes before the key", got, len(block))
		}
	})
	t.Run("an edit that moves no head an edge shows", func(t *testing.T) {
		lead := strings.Repeat("x", 231) + " "
		if got := EditedTargets(t.Context(), nil, lead+"CORE-1234 a", lead+"CORE-1294 b", text.Origins{}, []text.Ref{core}); got != nil {
			t.Fatalf("EditedTargets = %#v, want none: the head an edge shows did not move", got)
		}
		if got := EditedTargets(t.Context(), nil, "A first.", "A second.", text.Origins{}, []text.Ref{core}); len(got) != 1 {
			t.Fatalf("EditedTargets = %#v, want the cited target: the head moved", got)
		}
	})
}

func TestAFirstLineIsAPieceUnlessItStartsItsText(t *testing.T) {
	t.Parallel()
	line := "\ufeffdispatch://CORE-1/artifact/" + strings.Repeat("a", 200)
	whole := string([]rune(line)[:FirstLineRunes-1]) + "…"
	block := shownCandidate(t, blockCandidate("p1", line, documentParent{}))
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
			cut := FirstLineCut(test.body, FirstLineRunes)
			if got := cut.Head(text.Origins{}); got != test.want || cut.Piece != test.piece {
				t.Errorf("the first line of %q is %q (a piece: %v), want %q (a piece: %v)", test.body, got, cut.Piece, test.want, test.piece)
			}
			candidate, err := itemCandidate("comment", "c1", nil, "", "", test.body, postMarks{})
			if err != nil {
				t.Fatalf("itemCandidate: %v", err)
			}
			candidate = shownCandidate(t, candidate)
			if candidate.FirstLine != test.want || candidate.FirstLinePiece != test.piece {
				t.Errorf("the comment candidate of %q has the first line %q (a piece: %v), want %q (a piece: %v)",
					test.body, candidate.FirstLine, candidate.FirstLinePiece, test.want, test.piece)
			}
			if !test.piece {
				afterBlank := FirstLineCut("\n"+test.body, FirstLineRunes).Head(text.Origins{})
				if candidate.FirstLine == afterBlank {
					t.Errorf("the line %q is cut to %q both at its body's first byte and after a blank line, want the two rules to differ", line, candidate.FirstLine)
				}
			}
		})
	}
}

func shownCandidate(t *testing.T, candidate Candidate) Candidate {
	t.Helper()
	ambiguous := &ErrPrefixAmbiguous{Candidates: []Candidate{candidate}}
	ambiguous.CutFirstLines(t.Context(), nil, text.Origins{})
	return ambiguous.Candidates[0]
}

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
			cut := FirstLineCut(test.body, FirstLineRunes)
			if got := cut.Head(text.Origins{}); got != test.want || cut.Piece != test.piece {
				t.Errorf("the first line of %q is %q (a piece: %v), want %q (a piece: %v)", test.body, got, cut.Piece, test.want, test.piece)
			}
			candidate, err := itemCandidate("comment", "c1", nil, "", "", test.body, postMarks{})
			if err != nil {
				t.Fatalf("itemCandidate: %v", err)
			}
			candidate = shownCandidate(t, candidate)
			if candidate.FirstLine != test.want || candidate.FirstLinePiece != test.piece {
				t.Errorf("the comment candidate of %q has the first line %q (a piece: %v), want %q (a piece: %v)",
					test.body, candidate.FirstLine, candidate.FirstLinePiece, test.want, test.piece)
			}
		})
	}
}
