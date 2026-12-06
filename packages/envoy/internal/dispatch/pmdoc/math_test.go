package pmdoc

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func mathFixtures(t *testing.T) []fixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/math-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []fixture
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for index := range rows {
		rows[index].YjsUpdateV1, err = base64.StdEncoding.DecodeString(rows[index].YjsUpdateV1B64)
		if err != nil {
			t.Fatal(err)
		}
	}
	return rows
}

func TestMathSharedFixtures(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, fx := range mathFixtures(t) {
		t.Run(fx.Name, func(t *testing.T) {
			want, err := FromJSON(fx.PMJSON)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ParseForWrite(fx.Markdown, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(want) {
				actual, _ := got.JSON()
				t.Fatalf("Go math parse differs from browser\ngot: %s\nwant: %s", actual, fx.PMJSON)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(got) {
				t.Fatalf("math read-back = %+v, %v", back, err)
			}
			for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
				if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(want) {
					t.Fatalf("display mode %v changed shared math fixture", mode)
				}
			}
		})
	}
}

func TestMathNodesAreReadAtNAndCreatedAtNPlusOne(t *testing.T) {
	const n = 15
	for _, row := range []struct{ name, markdown string }{
		{"math_inline", "Before $e^{i\\pi}+\\{a_b*c\\}$ after. Literal \\$z\\$.\n"},
		{"math_block", "$$\n\\sum_{i=1}^{n} a_i\n$$\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			element := Element{Kind: NodeElement, Name: row.name}
			if versions, ok := element.Versions(); !ok || versions != elementVersions(n, n+1) {
				t.Fatalf("%s = %+v, %t; want read %d/create %d", row.name, versions, ok, n, n+1)
			}
			restoreNext, err := UseManifestForTest(manifestAsOf(t, n+1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreNext()
			stored, _, err := ParseWritten(row.markdown, nil)
			if err != nil || !holdsMath(stored) {
				t.Fatalf("N+1 creation = %+v, %v", stored, err)
			}
			restoreNext()
			if err := stored.Validate(); err != nil {
				t.Fatal(err)
			}
			rendered, err := Render(stored)
			if err != nil || rendered != row.markdown {
				t.Fatalf("N rendering = %q, %v; want %q", rendered, err, row.markdown)
			}
			plain, _, err := ParseWritten(row.markdown, nil)
			if err != nil || holdsMath(plain) {
				t.Fatalf("N creates math: %+v, %v", plain, err)
			}
			updated, _, err := ParseWritten("Adjacent edit.\n\n"+row.markdown, stored)
			if err != nil || !holdsMath(updated) {
				t.Fatalf("N replacement lost stored math: %+v, %v", updated, err)
			}
			if row.name == "math_inline" {
				inline, err := ParseInlineHolding("$\\alpha+\\{x_1*y\\}$", NewWriteBudget(), stored)
				if err != nil || len(inline) != 1 || inline[0].Type != row.name || mathSource(inline[0]) != "\\alpha+\\{x_1*y\\}" {
					t.Fatalf("held inline source = %+v, %v", inline, err)
				}
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("N read-back lost math: %+v, %v", back, err)
			}
			restoreOld, err := UseManifestForTest(manifestAsOf(t, n-1))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreOld()
			if err := stored.Validate(); !errors.Is(err, ErrUnknownElement) {
				t.Fatalf("N-1 reads math: %v", err)
			}
		})
	}
}

func TestMathDefaultGrammarMatchesTheBaseFixtures(t *testing.T) {
	for _, fx := range loadFixtures(t) {
		if !strings.HasPrefix(fx.Name, "math-") {
			continue
		}
		got, _, err := ParseWritten(fx.Markdown, nil)
		if err != nil || holdsMath(got) {
			t.Fatalf("default %s = %+v, %v", fx.Name, got, err)
		}
		want, err := FromJSON(fx.PMJSON)
		if err != nil || !got.Equal(want) {
			t.Fatalf("default %s changed its base tree: %v", fx.Name, err)
		}
		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion, DisplayBody} {
			if shown := ReadForDisplay(fx.Markdown, mode); !shown.Equal(want) {
				t.Fatalf("default %s display %v changed", fx.Name, mode)
			}
		}
	}
}

func TestMathSourceSurvivesAdjacentEditsAndStorage(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	want, err := Parse(fixtureNamed(t, "math-forms").Markdown)
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(17))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	restore()
	want.Children[0].Children[0].Text += " Adjacent edit."
	want.Children[1].Children[1].Children[0].Text += "+z_2"
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
	if err != nil {
		t.Fatal(err)
	}
	stored, err := Read(fragment)
	if err != nil || !stored.Equal(want) {
		t.Fatalf("storage changed math source: %v", err)
	}
	back, err := ReadBack(stored)
	if err != nil || !back.Equal(want) {
		t.Fatalf("N stored read-back changed source: %v", err)
	}
}

func TestMathMixedStoredNodesSurviveReadBackAndEdits(t *testing.T) {
	const n = 15
	restore, err := UseManifestForTest(manifestAsOf(t, n))
	if err != nil {
		t.Fatal(err)
	}
	defer restore()
	legacy, err := Parse("```math\nlegacy \\$5 + $$$\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Children[0].Type != "code_block" {
		t.Fatal("legacy math must remain code")
	}
	allow := CreateStagedForTest()
	native, err := Parse(fixtureNamed(t, "math-fences").Markdown)
	allow()
	if err != nil {
		t.Fatal(err)
	}
	mixed := &Node{Type: "doc", Children: append(legacy.Children, native.Children...)}
	for name, version := range map[string]int{"read": n, "create": n + 1} {
		t.Run(name, func(t *testing.T) {
			restore, err := UseManifestForTest(manifestAsOf(t, version))
			if err != nil {
				t.Fatal(err)
			}
			defer restore()
			doc := crdt.New(crdt.WithClientID(18))
			fragment := doc.GetXmlFragment("prosemirror")
			seed := CreateStagedForTest()
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, mixed) })
			seed()
			if err != nil {
				t.Fatal(err)
			}
			stored, err := Read(fragment)
			if err != nil {
				t.Fatal(err)
			}
			back, err := ReadBack(stored)
			if err != nil || !back.Equal(mixed) {
				t.Fatalf("mixed read-back changed node kinds or source: %v", err)
			}
			markdown, err := Render(stored)
			if err != nil {
				t.Fatal(err)
			}
			replaced, _, err := ParseWritten(markdown, stored)
			if err != nil || !replaced.Equal(stored) {
				t.Fatalf("held replacement changed mixed node kinds or source: %v", err)
			}
			stored.Children[1].Children[0].Text += " Adjacent edit."
			stored.Children[2].Children[0].Text += "+z_2"
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, stored) })
			if err != nil {
				t.Fatal(err)
			}
			back, err = Read(fragment)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("mixed source edit changed storage: %v", err)
			}
			if back.Children[0].Type != "code_block" || mathSource(back.Children[0]) != "legacy \\$5 + $$$" {
				t.Fatal("legacy code was converted or changed")
			}
			back, err = ReadBack(back)
			if err != nil || !back.Equal(stored) {
				t.Fatalf("edited mixed read-back changed source: %v", err)
			}
		})
	}
}

func TestMathHeldInlineSpellingReadBackKeepsGrammar(t *testing.T) {
	const source = `\alpha+\{x_1*y\}`
	for _, row := range []struct {
		name string
		text []*Node
	}{
		{"literal tilde text", []*Node{{Type: "text", Text: "~a~ "}}},
		{"strong beside prose", []*Node{
			{Type: "text", Text: "Which here?", Marks: []Mark{{Type: "strong", Attrs: Attrs{"marker": "*"}}}},
			{Type: "text", Text: "Careful. "},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			restoreNext, err := UseManifestForTest(manifestAsOf(t, 16))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreNext()
			formula := &Node{Type: "math_inline", Children: mathText(source)}
			want := &Node{Type: "doc", Children: []*Node{{
				Type: "paragraph", Children: append(row.text, formula),
			}}}
			EnsureBlockIDs(want)
			doc := crdt.New(crdt.WithClientID(19))
			fragment := doc.GetXmlFragment("prosemirror")
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil {
				t.Fatal(err)
			}
			restoreNext()
			restoreN, err := UseManifestForTest(manifestAsOf(t, 15))
			if err != nil {
				t.Fatal(err)
			}
			defer restoreN()
			assertReads := func() {
				t.Helper()
				stored, err := Read(fragment)
				if err != nil || !stored.Equal(want) {
					t.Fatalf("N storage changed the source or tree: %v", err)
				}
				markdown, err := Render(stored)
				if err != nil {
					t.Fatal(err)
				}
				replaced, _, err := ParseWritten(markdown, stored)
				if err != nil || !replaced.Equal(want) {
					gotJSON, _ := json.Marshal(replaced)
					wantJSON, _ := json.Marshal(want)
					t.Fatalf("N rendering %q changed the source or tree: %v\n got: %s\nwant: %s", markdown, err, gotJSON, wantJSON)
				}
				back, err := ReadBack(stored)
				if err != nil || !back.Equal(want) || mathSource(back.Children[0].Children[len(row.text)]) != source {
					t.Fatalf("N read-back changed the source or tree after %q: %v", markdown, err)
				}
			}
			assertReads()
			row.text[len(row.text)-1].Text += "Adjacent edit. "
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil {
				t.Fatal(err)
			}
			assertReads()
		})
	}
}

func TestMathFailedInlineLookaheadGrowsLinearly(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	const full = 30_000
	body := strings.Repeat("$a ", full/3) + "\n\nValid $x_1$.\n"
	doc, err := Parse(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Children) != 2 || TextContent(doc.Children[0]) != strings.TrimSpace(strings.Repeat("$a ", full/3)) ||
		mathSource(doc.Children[1].Children[1]) != "x_1" {
		t.Fatal("failed inline lookahead changed text or hid the next formula")
	}
	timeGrowsLinearly(t, linearRow{
		name: "failed inline math lookahead", full: full,
		input: func(size int) func() (string, error) {
			markdown := strings.Repeat("$a ", size/3) + "\n\nValid $x_1$.\n"
			return func() (string, error) { return parsed(Parse(markdown)) }
		},
	})
}

func TestMathMarksSurviveBothCRDTWriters(t *testing.T) {
	for _, fx := range mathFixtures(t) {
		if fx.Name != "math-marks" {
			continue
		}
		want, err := FromJSON(fx.PMJSON)
		if err != nil {
			t.Fatal(err)
		}
		doc := crdt.New(crdt.WithClientID(17))
		if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
			t.Fatal(err)
		}
		fragment := doc.GetXmlFragment("prosemirror")
		for step := range 3 {
			if step > 0 {
				Walk(want, func(node *Node) bool {
					if node.Type == "math_inline" {
						node.Marks = nil
						if step == 1 {
							node.Marks = []Mark{{Type: "link", Attrs: Attrs{"href": "https://example.com/changed", "title": nil}}}
						}
					}
					return true
				})
				doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := Read(fragment)
			if err != nil || !got.Equal(want) {
				t.Fatalf("step %d: stored math marks differ: %v", step, err)
			}
			back, err := ReadBack(got)
			if err != nil || !back.Equal(want) {
				t.Fatalf("step %d: marked math does not read back: %v", step, err)
			}
			if decoded := decodeWithYProsemirror(t, crdt.EncodeStateAsUpdateV1(doc, nil)); !decoded.Equal(want) {
				t.Fatalf("step %d: browser lost updated or removed math marks", step)
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, want) })
			if err != nil || !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(doc, nil)) {
				t.Fatalf("step %d: unchanged math rewrote storage: %v", step, err)
			}
		}
		return
	}
	t.Fatal("shared marked math fixture missing")
}

func TestMathMarksKeepRequiredLinkSpellingAndRejectCode(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	for _, markdown := range []string{
		"Link [$x$](https://example.com/a) end.\n",
		"Link [see $x$ now](https://example.com/a) end.\n",
		"**strong $y$**\n",
		"*emphasis $z$*\n",
		"~~strike $w$~~\n",
	} {
		doc, err := ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		rendered, err := Render(doc)
		if err != nil || rendered != markdown {
			t.Fatalf("marked math %q rendered %q: %v", markdown, rendered, err)
		}
	}
	node := &Node{Type: "math_inline", Marks: []Mark{{Type: "inlineCode"}}, Children: mathText("x")}
	if err := node.Validate(); !errors.Is(err, ErrSchema) {
		t.Fatalf("inline code around math is not refused: %v", err)
	}
}

// A formula's closing `$` followed by a digit does not close it, so a text that starts with a
// digit right after a formula, no mark syntax between, writes that digit as a reference. Nothing
// else does: a document holding no math, with no test setting, keeps the bytes a build that reads
// no math writes, where a `$` right before such a text gives the digit no reference of its own.
func TestMathDigitRightAfterAFormulaIsWrittenAsAReference(t *testing.T) {
	strong := []Mark{{Type: "strong", Attrs: Attrs{"marker": "*"}}}
	address := []Mark{{Type: "link", Attrs: Attrs{"href": "https://example.com/a$", "title": nil}}}
	text := func(value string, marks []Mark) *Node { return &Node{Type: "text", Text: value, Marks: marks} }
	formula := func(marks []Mark) *Node { return &Node{Type: "math_inline", Marks: marks, Children: mathText("x")} }
	paragraph := func(children ...*Node) *Node {
		doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}
		EnsureBlockIDs(doc)
		return doc
	}
	type row struct {
		name string
		tree *Node
		want string
	}
	writes := func(t *testing.T, rows []row) {
		t.Helper()
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				if rendered, err := Render(row.tree); err != nil || rendered != row.want {
					t.Fatalf("Render = %q, %v; want %q", rendered, err, row.want)
				}
				if back, err := ReadBack(row.tree); err != nil || !back.Equal(row.tree) {
					got, _ := back.JSON()
					t.Fatalf("%q reads back as %s, %v", row.want, got, err)
				}
			})
		}
	}
	t.Run("no test setting", func(t *testing.T) {
		writes(t, []row{
			// The reference here is the flanking rules': `**` after a `$` closes before no digit.
			{"a strong dollar before a digit", paragraph(text("a$", strong), text("1 b", nil)), "**a$**&#49; b\n"},
			{"an address ending in a dollar before a digit", paragraph(text("https://example.com/a$", address), text("1 b", nil)), "<https://example.com/a$>1 b\n"},
		})
	})
	restore := CreateStagedForTest()
	defer restore()
	t.Run("a build that creates math", func(t *testing.T) {
		writes(t, []row{
			{"a digit right after a formula", paragraph(formula(nil), text("1 b", nil)), "$x$&#49; b\n"},
			{"a digit right after a formula in the same mark", paragraph(formula(strong), text("1", strong)), "**$x$&#49;**\n"},
			{"a digit after a mark that opens after a formula", paragraph(formula(nil), text("1", strong)), "$x$**1**\n"},
		})
	})
}

// A replacement of one paragraph that holds an inline formula is inline content, as one of text
// and marks is: over a range inside a textblock, at a point inside one and over a range across two,
// it continues the text where it lands, and writes no paragraph of its own.
func TestSpliceWritesAnInlineFormulaIntoTheTextblockItLandsIn(t *testing.T) {
	restore := CreateStagedForTest()
	defer restore()
	parse := func(markdown string) *Node {
		t.Helper()
		doc, err := Parse(markdown)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	quoted := func(doc *Node, quote string) Range {
		t.Helper()
		r, err := FindQuote(doc, quote, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	inside := parse("Before $a$ after.\n")
	across := parse("a b c\n\nd e f\n")
	for _, row := range []struct {
		name, with, want string
		doc              *Node
		at               Range
	}{
		{"over a range inside a textblock", "see $y$ now", "Before $a$ see $y$ now.\n", inside, quoted(inside, "after")},
		{"at a point inside a textblock", "$y$", "Before $a$ $y$after.\n", inside, Range{From: quoted(inside, "after").From, To: quoted(inside, "after").From}},
		{"over a range across two textblocks", "$y$", "a $y$ f\n", across, Range{From: quoted(across, "b c").From, To: quoted(across, "d e").To}},
	} {
		t.Run(row.name, func(t *testing.T) {
			out, err := splice(row.doc, row.at, parse(row.with))
			if err != nil {
				t.Fatal(err)
			}
			if markdown, err := Render(out); err != nil || markdown != row.want {
				t.Fatalf("Splice wrote %q, %v; want %q", markdown, err, row.want)
			}
		})
	}
}

func TestMathEmptyInlineCanonicalizesStorage(t *testing.T) {
	allow := CreateStagedForTest()
	tree, err := Parse("Before $x_1$ after.\n")
	if err != nil {
		allow()
		t.Fatal(err)
	}
	doc := crdt.New(crdt.WithClientID(37))
	fragment := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, tree) })
	allow()
	if err != nil {
		t.Fatal(err)
	}
	paragraph := fragment.Children()[0].(*crdt.YXmlElement)
	formula := paragraph.Children()[1].(*crdt.YXmlElement)
	doc.Transact(func(txn *crdt.Transaction) { formula.Delete(txn, 0, 1) })
	got, err := Read(fragment)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Children[0].Children) != 1 || TextContent(got) != "Before  after." {
		t.Fatalf("an erased browser formula was not dropped with its adjacent text joined: %+v", got)
	}
	back, err := ReadBack(got)
	if err != nil || !back.Equal(got) {
		t.Fatalf("erased browser formula does not read back: %v", err)
	}
	older, err := UseManifestForTest(manifestAsOf(t, 14))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Read(fragment)
	older()
	if !errors.Is(err, ErrUnknownElement) {
		t.Fatalf("a build that does not know math read an empty stored math node: %v", err)
	}
	tree.Children[0].Children[1].Children = nil
	rendered, err := Render(tree)
	if err != nil || rendered != "Before  after.\n" {
		t.Fatalf("a tree write gave an erased inline formula a spelling: %q, %v", rendered, err)
	}
	if err := RefuseMisreadWrite(got, tree); err != nil {
		t.Fatalf("erasing a formula is refused instead of writing its adjacent prose: %v", err)
	}
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, fragment, tree) })
	if err != nil {
		t.Fatal(err)
	}
	paragraph = fragment.Children()[0].(*crdt.YXmlElement)
	if len(paragraph.Children()) != 1 {
		t.Fatal("a tree write retained the erased formula instead of one rich-text run")
	}
}
