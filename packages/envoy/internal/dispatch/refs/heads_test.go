package refs

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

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
		lead := strings.Repeat("x", 231) + " "
		if got := EditedTargets(lead+"CORE-1234 a", lead+"CORE-1294 b", text.Origins{}, []text.Ref{core}); got != nil {
			t.Fatalf("EditedTargets = %#v, want none: the head an edge shows did not move", got)
		}
		if got := EditedTargets("A first.", "A second.", text.Origins{}, []text.Ref{core}); len(got) != 1 {
			t.Fatalf("EditedTargets = %#v, want the cited target: the head moved", got)
		}
	})
}

func TestAFirstLineIsAPieceUnlessItStartsItsText(t *testing.T) {
	t.Parallel()
	line := "\ufeffdispatch://CORE-1/artifact/" + strings.Repeat("a", 200)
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

func TestAnExcerptOfTheWindowIsTheExcerptOfTheWholeBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const window = itemExcerptWindow
	const linkTail = "](dispatch://CORE-1)"
	linkAtEdge := "[" + strings.Repeat("x", window-2-len(linkTail)) + linkTail
	spanAtEdge := "`" + strings.Repeat("x", window-3) + "`"
	const address = "dispatch://CORE-1/artifact/"
	for _, test := range []struct {
		name, body string
		minimal    bool
	}{
		{name: "240 runes", body: strings.Repeat("x", 240)},
		{name: "1264 runes", body: strings.Repeat("x", 1264)},
		{name: "1265 runes", body: strings.Repeat("x", 1265)},
		{name: "1266 runes", body: strings.Repeat("x", 1266)},
		{name: "10000 runes", body: strings.Repeat("x", 10000)},
		{name: "two bytes per rune", body: strings.Repeat("é", 1300)},
		{name: "three bytes per rune", body: strings.Repeat("界", 1300)},
		{name: "four bytes per rune", body: strings.Repeat("🌕", 1300)},
		{name: "reference crossing the cut", body: strings.Repeat("界", 233) + " CORE-12345678 continues"},
		{name: "link ending at the window edge", body: linkAtEdge + " and more", minimal: true},
		{name: "code span ending at the window edge", body: spanAtEdge + "` and more"},
		{name: "reference ending at rune 1264", body: address + strings.Repeat("x", window-1-len(address)) + " and more"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var bounded, shorter string
			if err := pool.QueryRow(ctx, `select `+ItemExcerptWindowSQL("$1::text")+`, left($1::text, $2)`, test.body, window-1).Scan(&bounded, &shorter); err != nil {
				t.Fatal(err)
			}
			want := mentions.HeadRefs(test.body, excerptRunes, "", text.Origins{})
			if got := ItemExcerpt(bounded, text.Origins{}); got != want {
				t.Errorf("excerpt of the database window = %q, excerpt of the whole body = %q", got, want)
			}
			if test.minimal && ItemExcerpt(shorter, text.Origins{}) == want {
				t.Error("this witness does not distinguish the whole body's excerpt from the excerpt of a 1,264-rune window")
			}
		})
	}
}
