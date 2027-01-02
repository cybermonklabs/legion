package excerpt

import "testing"

func balanced(t *testing.T, fragment, want string) {
	t.Helper()
	got, kept := balanceCutMarkdown(fragment)
	if got != want {
		t.Errorf("balanceCutMarkdown(%q) = %q, want %q", fragment, got, want)
	}
	written, read := 0, 0
	for _, piece := range kept {
		stop := piece.At + piece.To - piece.From
		if piece.From != written || piece.To > len(got) || piece.At < read || stop > len(fragment) ||
			got[piece.From:piece.To] != fragment[piece.At:stop] {
			t.Fatalf("balanceCutMarkdown(%q) = %q keeps the pieces %+v, which are not the bytes it kept", fragment, got, kept)
		}
		written, read = piece.To, stop
	}
	if written != len(got) {
		t.Errorf("balanceCutMarkdown(%q) = %q keeps the pieces %+v, which leave out its bytes from %d on", fragment, got, kept, written)
	}
}

func TestASnippetCutAfterABoldSpanOpenedLosesOnlyTheDelimiterTheCutLeftOpen(t *testing.T) {
	t.Parallel()
	balanced(t, "twenty anchor** after the mark twentyone", "twenty anchor after the mark twentyone")
	balanced(t,
		"stop the deploy before the cut and report back** eleven",
		"stop the deploy before the cut and report back eleven",
	)
	balanced(t, "check this thing* before you report back", "check this thing before you report back")
	balanced(t, "Please check *this thing before you report", "Please check this thing before you report")
}

func TestADelimiterCommonMarkReadsAsLiteralStays(t *testing.T) {
	t.Parallel()
	balanced(t, "Use ** for bold", "Use ** for bold")
	balanced(t, "press the ` key then", "press the ` key then")
	balanced(t, "2 * 3 is 6", "2 * 3 is 6")
	balanced(t, "snake_case and __init__", "snake_case and __init__")
}

func TestATildeRunPairsOnlyWithACloserItsOwnLength(t *testing.T) {
	t.Parallel()
	balanced(t, "keep ~~a~ here", "keep a here")
	balanced(t, "x ~~~a~~ y", "x ~~~a y")
	balanced(t, "a ~~struck~~ and ~one~ here", "a ~~struck~~ and ~one~ here")
	balanced(t, "report ~~struck text the cut", "report struck text the cut")
}

func TestDelimitersInsideACodeSpanAreNeverCounted(t *testing.T) {
	t.Parallel()
	balanced(t, "`code with ** inside` and **bold**", "`code with ** inside` and **bold**")
	balanced(t, "call `f(**kwargs)` with", "call `f(**kwargs)` with")
	balanced(t, "``a ` tick`` stays", "``a ` tick`` stays")
}

func TestASnippetCutInsideALinkKeepsTheLinksWords(t *testing.T) {
	t.Parallel()
	balanced(t, "read it and [link", "read it and link")
	balanced(t, "read [the docs](https://example.com/do", "read the docs")
	balanced(t, "docs](https://example.com/docs) and then", "docs and then")
}

func TestACutLinkMendThatWouldJoinTwoRunsOfBackticksIsNoMend(t *testing.T) {
	t.Parallel()
	balanced(t, "`x`](y)`z` w", "`x`](y)`z` w")
	balanced(t, "`a`[`b`](c", "`a`[`b`](c")
}

func TestACutLinkMendTakesNoBracketABackslashEscapes(t *testing.T) {
	t.Parallel()
	balanced(t, "alpha \\[ and beta", "alpha \\[ and beta")
	balanced(t, "alpha \\](https://x.io) and beta", "alpha \\](https://x.io) and beta")
	balanced(t, "alpha \\\\[ and beta", "alpha \\\\ and beta")
}

func TestABalancedFragmentIsLeftExactlyAsItIs(t *testing.T) {
	t.Parallel()
	whole := "**Bold** then `code` and [a link](https://example.com) and ~~old~~ __u__ *i* _j_"
	balanced(t, whole, whole)
	balanced(t, "", "")
}

func TestAFragmentCutInsideACodeSpanDropsTheOpenBacktick(t *testing.T) {
	t.Parallel()
	balanced(t, "Before the cut `dispatch-deploy.y", "Before the cut dispatch-deploy.y")
}

func TestALeftoverStaysWhereTakingItOutWouldJoinTwoRunsOfBackticks(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`*``y`` z", "see `x`*``y`` z")
	balanced(t, "see `x`*_``y`` z", "see `x`_``y`` z")
}

func TestALeftoverGoesWithTheRunOfBackticksTheCutOpened(t *testing.T) {
	t.Parallel()
	balanced(t, "see `x`**``y-z", "see `x`y-z")
	balanced(t, "see `x`*``y", "see `x`y")
	balanced(t, "`a`*`", "`a`")
	balanced(t, "see `x`*` y", "see `x` y")
}

func TestACutReadsABackslashBeforeABacktickAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	balanced(t, "\\`a **b` c", "\\`a b c")
	balanced(t, "\\`a **b` c d", "\\`a b` c d")
	balanced(t, "\\\\`a **b` c", "\\\\`a **b` c")
	balanced(t, "\\``a **b` c", "\\``a **b` c")
	balanced(t, "\\```a`` **b``` c", "\\```a`` b c")
	balanced(t, "`a\\` **b c", "`a\\` b c")
	balanced(t, "foo \\`bar", "foo \\`bar")
	balanced(t, "x \\``dispatch-deploy.y", "x \\`dispatch-deploy.y")
	balanced(t, "x ` tick then a\\`` end", "x ` tick then a\\`` end")
}

func TestACutReadsABackslashBeforeADelimiterAsCommonMarkDoes(t *testing.T) {
	t.Parallel()
	balanced(t, "a\\*`b` c", "a\\*`b` c")
	balanced(t, "x\\*\\`y` z", "x\\*\\`y z")
	balanced(t, "x\\*\\`y` z w", "x\\*\\`y` z w")
	balanced(t, "\\**a* b", "\\**a* b")
	balanced(t, "a\\_`b` c", "a\\_`b` c")
	balanced(t, "\\~~~a~~ b", "\\~~~a~~ b")
	balanced(t, "a\\\\*b c", "a\\\\b c")
}
