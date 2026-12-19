package refs

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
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

func TestAnExcerptOfTheWindowIsTheExcerptOfTheWholeBody(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	const window = itemExcerptWindowRunes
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
			if err := pool.QueryRow(ctx, `select left($1::text, $2), left($1::text, $2 - 1)`, test.body, window).Scan(&bounded, &shorter); err != nil {
				t.Fatal(err)
			}
			want := mentions.HeadRefs(test.body, excerptRunes, "", text.Origins{})
			if got := itemExcerpt(bounded, text.Origins{}); got != want {
				t.Errorf("excerpt of the database window = %q, excerpt of the whole body = %q", got, want)
			}
			if test.minimal && itemExcerpt(shorter, text.Origins{}) == want {
				t.Error("this witness does not distinguish the whole body's excerpt from the excerpt of a 1,264-rune window")
			}
		})
	}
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

// TestEveryHeadCutOfDispatchTextIsListed is the inventory of the cuts that never split a
// reference. A head of stored text a reader draws with its references is cut by heads.go
// (FirstLine, itemExcerpt, BlockExcerpt, findingExcerpt), which cut where no reference crosses the
// cut. Every other call of the plain cuts under internal/dispatch - text.HeadRunes, text.HeadWords and
// contracts.OneLineSummary - is listed here, by its file and function, with the reason no reader
// draws its head with references. A new call is refused until it is one or the other, so a head
// a reader draws is never cut by the plain rule unnoticed; a listed call that is gone is refused
// too, so the list stays the inventory it says it is. The read is of each file's syntax tree, so
// a cut named in a comment is not a call. Only a file whose bytes hold the name of one of the
// cuts - HeadRunes, HeadWords or OneLineSummary - is parsed: the walk matches a call by the name
// it selects, and a call of a cut spells that name in its file, so a file that holds none of the
// names holds no call the walk would find.
func TestEveryHeadCutOfDispatchTextIsListed(t *testing.T) {
	t.Parallel()
	exempt := map[string]string{
		"api/check_states_ci.go checkStatesCIAt":            "the check states settler's own words on a read of the listener's CI record it could not make, quoting the bus's error, cut as the results route cuts its own (ciUnreadDetailRunes); no reader draws them, since a check.state_changed event carries the read's CI case alone (checkStateAt)",
		"api/delivery_live_hub_freshness.go freshnessError": "the reconcile error a live hub's freshness frame carries, cut as migration 0156's delivery_freshness notification cuts it (left(new.last_error, 1000)) so a frame and a notification carry one text, which the page draws as its characters in plain strings (web/src/features/delivery/lib/freshness.ts, reconciledRow)",
		"api/messages.go messageReplyPreview":               "the parent's text a reply's event and delivery frame carry, which an agent reads as written",
		"api/priorities.go priorityChangedQuote":            "the stored title or description a 409 PRIORITY_CHANGED refusal quotes in its error message, which a caller reads as its characters, and which the page names by its code alone (web/src/features/writes/conflicts.ts)",
		"api/results.go cut":                                "a check's line in the pull request body, which GitHub draws, not Dispatch",
		"api/results_ci.go ciObserved":                      "a CI run's output, a check result's observed text drawn as the characters it is",
		"api/results_ci.go ciUnreadDetail":                  "the server's own words on a CI read it could not make, quoting GitHub's error",
		"api/status_change.go claimedSessionName":           "a session id a request's body named, which the comment Dispatch signs quotes as an inline code span, so every reader draws it as its characters and reads no reference in it",
		"docs/edits.go boundedReadBack":                     "a document edit's read-back, the edits route's written field: the markdown the writer just wrote, which the dispatch command prints back to that writer as its characters and no page draws",
		"embed/embed.go boundBatch":                         "the input of an embedding, which no person reads",
		"itemblocks/windows.go windowText":                  "the text of an embedding window, which no person reads",
		"mergewindow/checkrun.go unreadText":                "the read's failure reason in a merge-window check summary, which GitHub draws, not Dispatch",
		"outbox/publisher.go payloadSummary":                "an envelope's one-line summary, which an agent's notification carries",
	}
	plain := map[string]map[string]bool{
		"text":      {"HeadRunes": true, "HeadWords": true},
		"contracts": {"OneLineSummary": true},
	}
	// names is the name of every cut in plain, which a file must hold to be parsed.
	var names [][]byte
	for _, cuts := range plain {
		for name := range cuts {
			names = append(names, []byte(name))
		}
	}
	found := map[string]bool{}
	fileSet := token.NewFileSet()
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(names, func(name []byte) bool { return bytes.Contains(src, name) }) {
			return nil
		}
		parsed, err := parser.ParseFile(fileSet, path, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		file, err := filepath.Rel("..", path)
		if err != nil {
			return err
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := selector.X.(*ast.Ident); !ok || !plain[pkg.Name][selector.Sel.Name] {
					return true
				}
				site := filepath.ToSlash(file) + " " + function.Name.Name
				found[site] = true
				if _, listed := exempt[site]; !listed {
					t.Errorf("%s (%s) cuts Dispatch text with %s.%s: cut a head a reader draws with "+
						"refs.FirstLine, itemExcerpt or BlockExcerpt, or list it here with the reason no reader "+
						"draws it with its references",
						site, fileSet.Position(call.Pos()), selector.X.(*ast.Ident).Name, selector.Sel.Name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/dispatch: %v", err)
	}
	for site := range exempt {
		if !found[site] {
			t.Errorf("%s is listed but makes no plain cut any more: take it off the list", site)
		}
	}
}
