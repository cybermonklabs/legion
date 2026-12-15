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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

// mathCorpusBlocks is the blocks of the pmdoc corpus entry name, split at its blank lines.
func mathCorpusBlocks(t *testing.T, name string) []string {
	t.Helper()
	raw, err := os.ReadFile("../pmdoc/testdata/corpus/" + name + ".md")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n\n")
}

// mathReadingBlocks is the walk's four blocks: the inline line, the two display formulas and the
// fence.
func mathReadingBlocks(t *testing.T) []string {
	t.Helper()
	blocks := mathCorpusBlocks(t, "math-reading-walk")
	if len(blocks) != 4 {
		t.Fatalf("math reading corpus has %d blocks, want four", len(blocks))
	}
	return blocks
}

func TestMathReadingHeadsKeepOnlyWholeBlockFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	blocks := mathReadingBlocks(t)
	whole := strings.Join(blocks, "\n\n") + "\n"
	line := blocks[0]
	inlineSource := line[strings.IndexByte(line, '$')+1 : strings.LastIndexByte(line, '$')]
	for _, head := range []struct {
		row   string
		bound int
		line  bool
		cut   func(string) string
	}{
		{"inbox-thread-title", firstLineRunes, true, func(body string) string { line, _ := FirstLine(body, text.Origins{}); return line }},
		{"my-reply-subject", firstLineRunes, true, func(body string) string { line, _ := FirstLine(body, text.Origins{}); return line }},
		{"person-node-title", 240, true, func(body string) string { line, _ := FirstLineWithin(body, text.Origins{}, 240); return line }},
		{"item-match-first-line", firstLineRunes, true, func(body string) string { return firstLineOfPiece(body, text.Origins{}) }},
		{"referenced-by-excerpt", excerptRunes, false, func(body string) string { return itemExcerpt(body, text.Origins{}) }},
		{"referenced-by-excerpt", BlockExcerptRunes, false, func(body string) string { return BlockExcerpt(body, text.Origins{}) }},
		{"referenced-by-excerpt", BlockExcerptRunes, false, func(body string) string { return findingExcerpt(body, text.Origins{}) }},
	} {
		for _, form := range []struct{ name, markdown, typ string }{
			{"display", blocks[1], "paragraph"},
			{"equation", blocks[2], "paragraph"},
			{"fence", blocks[3], "code_block"},
		} {
			lines := strings.Split(form.markdown, "\n")
			source := lines[1]
			for _, complete := range []bool{false, true} {
				if head.line && complete {
					continue
				}
				body := form.markdown
				if !head.line {
					keep := len(lines[0]) + 1 + len(source)/2
					body = strings.Repeat("z", head.bound-keep-2) + "\n\n" + form.markdown
				}
				if complete {
					body = form.markdown + "\n\n" + strings.Repeat("z", head.bound)
				}
				t.Run(fmt.Sprintf("%s: %d-rune %s cut keeps whole=%t", head.row, head.bound, form.name, complete), func(t *testing.T) {
					cut := head.cut(body)
					base := pmdoc.DisplayRenderingGrammar(false).ReadForDisplay(cut, pmdoc.DisplayBody)
					created := pmdoc.DisplayGrammarNow().Cut().ReadForDisplay(cut, pmdoc.DisplayBody)
					if form.name == "fence" && !complete {
						pmdoc.Walk(base, func(node *pmdoc.Node) bool {
							if code, ok := node.Attrs.Core.(pmdoc.CodeBlockAttrs); ok && code.Language.Or("") == "math" {
								node.Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Null[string]()}
							}
							return true
						})
					}
					var formulas []string
					pmdoc.Walk(created, func(node *pmdoc.Node) bool {
						if node.Type == "math_block" || node.Type == "math_inline" {
							formulas = append(formulas, pmdoc.MathSource(node))
						}
						return true
					})
					if complete {
						if !slices.Equal(formulas, []string{source}) || base.Children[0].Type != form.typ {
							t.Fatalf("whole cut %q has formulas %q and ordinary first block %s", cut, formulas, base.Children[0].Type)
						}
					} else if !created.Equal(base) || len(formulas) != 0 || base.Children[len(base.Children)-1].Type != form.typ {
						got, _ := created.JSON()
						want, _ := base.JSON()
						t.Fatalf("open cut %q = %s, want ordinary %s without formulas", cut, got, want)
					}
				})
			}
		}
		t.Run(head.row+": an intact inline formula survives its line cut", func(t *testing.T) {
			cut := head.cut(whole)
			tree := pmdoc.DisplayGrammarNow().Cut().ReadForDisplay(cut, pmdoc.DisplayBody)
			var inline int
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type == "math_inline" && pmdoc.MathSource(node) == inlineSource {
					inline++
				}
				return true
			})
			if inline != 1 {
				t.Fatalf("cut %q holds %d intact inline formulas, want one", cut, inline)
			}
		})
	}
}

func TestMathDocumentAndCommentExcerptsKeepTheirOwnBounds(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	blocks := mathReadingBlocks(t)
	for _, block := range blocks[1:] {
		source := strings.Split(block, "\n")[1]
		doc, err := pmdoc.Parse(block)
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := pmdoc.Render(doc)
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range []struct {
			name     string
			bound    int
			document bool
		}{{"citing comment", excerptRunes, false}, {"document block backlink", BlockExcerptRunes, true}} {
			for _, complete := range []bool{false, true} {
				t.Run(fmt.Sprintf("referenced-by-excerpt: %s %d-rune whole=%t source=%s", host.name, host.bound, complete, source), func(t *testing.T) {
					keep := strings.Index(rendered, source) + len(source)/2
					body := strings.Repeat("z", host.bound-keep-2) + "\n\n" + rendered
					if complete {
						body = rendered + "\n\n" + strings.Repeat("z", host.bound)
					}
					node := resolvedNode{GraphNode: model.GraphNode{Kind: "comment"}, text: body}
					if host.document {
						node = resolvedNode{GraphNode: model.GraphNode{Kind: "block", BlockID: "b1"}, text: BlockExcerpt(body, text.Origins{}), textMath: true}
					}
					excerpt := excerptOf(node, text.Origins{})
					want := string([]rune(body)[:host.bound])
					if excerpt == nil || excerpt.Text != want || excerpt.TextMath != host.document || (excerpt.BlockID == "b1") != host.document {
						t.Fatalf("excerpt = %+v, want %d-rune document=%t cut %q", excerpt, host.bound, host.document, want)
					}
					grammar := pmdoc.DisplayGrammarNow()
					if host.document {
						grammar = pmdoc.DisplayRenderingGrammar(excerpt.TextMath)
					}
					tree := grammar.Cut().ReadForDisplay(excerpt.Text, pmdoc.DisplayLatest)
					base := pmdoc.DisplayRenderingGrammar(false).ReadForDisplay(excerpt.Text, pmdoc.DisplayLatest)
					var formulas []string
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						if node.Type == "math_block" || node.Type == "math_inline" {
							formulas = append(formulas, pmdoc.MathSource(node))
						}
						return true
					})
					if complete && !slices.Equal(formulas, []string{source}) || !complete && (!tree.Equal(base) || len(formulas) != 0) {
						got, _ := tree.JSON()
						t.Fatalf("excerpt draws %q: %s, whole=%t", formulas, got, complete)
					}
				})
			}
		}
	}
}

// mathFormulas is the source of each formula tree draws, in order.
func mathFormulas(tree *pmdoc.Node) []string {
	var formulas []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "math_inline" || node.Type == "math_block" {
			formulas = append(formulas, pmdoc.MathSource(node))
		}
		return true
	})
	return formulas
}

// TestMathReadingHeadsNeverDrawInsideAnInlineSource cuts, by each head heads.go cuts, the walk's
// line and each corpus dollar try that is one formula whose source holds other dollars, after each
// byte of its formula: each cut that leaves the formula open reads as the ordinary tree, so no head
// draws a formula from inside a source, and the cut after its closing dollar draws it whole on a
// build that creates math. A build that creates none reads every cut as the ordinary tree.
func TestMathReadingHeadsNeverDrawInsideAnInlineSource(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	lines := []string{mathReadingBlocks(t)[0]}
	func() {
		defer pmdoc.CreateStagedForTest()()
		for _, line := range mathCorpusBlocks(t, "math-dollar-tries") {
			formula := line[1 : len(line)-1]
			read := pmdoc.DisplayGrammarNow().ReadForDisplay(line, pmdoc.DisplayBody)
			if !strings.Contains(line, "\n") && strings.Contains(formula, "$") && slices.Equal(mathFormulas(read), []string{formula}) {
				lines = append(lines, line)
			}
		}
	}()
	if len(lines) == 1 {
		t.Fatal("the corpus holds no line that is one formula whose source holds dollars")
	}
	for _, creating := range []bool{false, true} {
		func() {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			for _, head := range []struct {
				row      string
				bound    int
				ellipsis string
				cut      func(string) string
			}{
				{"inbox-thread-title", firstLineRunes, "…", func(body string) string { line, _ := FirstLine(body, text.Origins{}); return line }},
				{"person-node-title", 240, "…", func(body string) string { line, _ := FirstLineWithin(body, text.Origins{}, 240); return line }},
				{"item-match-first-line", firstLineRunes, "…", func(body string) string { return firstLineOfPiece(body, text.Origins{}) }},
				{"referenced-by-excerpt", excerptRunes, "", func(body string) string { return itemExcerpt(body, text.Origins{}) }},
				{"referenced-by-excerpt", BlockExcerptRunes, "", func(body string) string { return BlockExcerpt(body, text.Origins{}) }},
				{"referenced-by-excerpt", BlockExcerptRunes, "", func(body string) string { return findingExcerpt(body, text.Origins{}) }},
			} {
				for index, line := range lines {
					t.Run(fmt.Sprintf("%s: %d-rune cut after each byte of corpus line %d creating=%t", head.row, head.bound, index, creating), func(t *testing.T) {
						open, close := strings.IndexByte(line, '$'), strings.LastIndexByte(line, '$')
						formula := line[open+1 : close]
						keep := head.bound - len([]rune(head.ellipsis))
						for end := open + 1; end <= close+1; end++ {
							before := strings.Repeat("z", keep-end-1) + " "
							cut := head.cut(before + line + strings.Repeat(" tail", head.bound))
							if want := before + line[:end] + head.ellipsis; cut != want {
								t.Fatalf("head = %q, want the byte cut %q", cut, want)
							}
							tree := pmdoc.DisplayGrammarNow().Cut().ReadForDisplay(cut, pmdoc.DisplayBody)
							formulas := mathFormulas(tree)
							if creating && end > close {
								if !slices.Equal(formulas, []string{formula}) {
									t.Fatalf("cut %q holds the formula whole and draws %q, want %q", cut, formulas, formula)
								}
								continue
							}
							if base := pmdoc.DisplayRenderingGrammar(false).ReadForDisplay(cut, pmdoc.DisplayBody); len(formulas) != 0 || !tree.Equal(base) {
								got, _ := tree.JSON()
								want, _ := base.JSON()
								t.Fatalf("cut %q draws %q: %s, want the ordinary tree %s", cut, formulas, got, want)
							}
						}
					})
				}
			}
		}()
	}
}
