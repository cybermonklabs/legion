package pmdoc

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const (
	pieceStart = "\uE000"
	pieceStop  = "\uE001"
)

// pieceTreeNode is a node of an encoded display tree, as a test reads it.
type pieceTreeNode struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Marks []struct {
		Type string `json:"type"`
	} `json:"marks"`
	Content []pieceTreeNode `json:"content"`
}

// pieceTreeReading is what a test reads of an encoded display tree: its text, the source of each
// formula, and the text each highlight mark covers.
type pieceTreeReading struct {
	text     string
	formulas []string
	marked   []string
	blocks   int
}

func readPieceTree(t *testing.T, tree json.RawMessage) pieceTreeReading {
	t.Helper()
	var root pieceTreeNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatalf("decode %s: %v", tree, err)
	}
	var reading pieceTreeReading
	reading.blocks = len(root.Content)
	var text strings.Builder
	var walk func(pieceTreeNode)
	walk = func(node pieceTreeNode) {
		if node.Type == "math_inline" {
			var source strings.Builder
			for _, child := range node.Content {
				source.WriteString(child.Text)
			}
			reading.formulas = append(reading.formulas, source.String())
		}
		text.WriteString(node.Text)
		for _, mark := range node.Marks {
			if mark.Type == DisplayHighlightMark {
				reading.marked = append(reading.marked, node.Text)
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	reading.text = text.String()
	return reading
}

// askPieces is the pieces of an ask's search text: its question, its options' labels and the
// answer's own words and chosen label, with the separators between them, and how each draws: the
// question and the labels as flat text, the answer in this build's input grammar, every separator
// as its characters.
func askPieces(question, answer string) ([]string, []SearchPieceRead) {
	flat := SearchPieceRead{Grammar: DisplayFlatTextGrammar()}
	literal := SearchPieceRead{Literal: true}
	return []string{question, " ", "", "Pay", "", " ", "Wait", "", " ", answer, " ", "", "Pay"},
		[]SearchPieceRead{flat, literal, literal, flat, literal, literal, flat, literal, literal,
			{Grammar: DisplayGrammarNow()}, literal, literal, flat}
}

// piecesSnippet is the composed snippet tree of the hit whose text is pieces, read as reads says,
// for the headline that marks word, and whether it was composed.
func piecesSnippet(t *testing.T, pieces []string, reads []SearchPieceRead, word string) (json.RawMessage, bool) {
	t.Helper()
	text := strings.Join(pieces, "")
	headline := strings.Replace(text, word, pieceStart+word+pieceStop, 1)
	cut := SearchSnippet(headline, text, pieceStart, pieceStop, DisplayLatest, DisplayGrammarNow())
	tree, _, composed, err := DisplaySearchPiecesJSON(cut, text, pieceStart, pieceStop, DisplayLatest, DisplayFlatTextGrammar(),
		SearchSource{Text: text, WindowStart: 1, Pieces: pieces}, reads)
	if err != nil {
		t.Fatalf("compose the snippet of %q: %v", text, err)
	}
	return tree, composed
}

// A block ask's snippet drawn from its pieces draws its flat question's `$n$` as its characters and
// the answer's `$x$` as a formula on a build that creates math, marking the word the search
// matched, whichever piece holds it.
func TestASearchSnippetDrawsEachPieceInItsOwnGrammar(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	pieces, reads := askPieces("Cost $n$ quarterly?", "Use $x$")
	for _, word := range []string{"quarterly", "Use", "Wait"} {
		tree, composed := piecesSnippet(t, pieces, reads, word)
		if !composed {
			t.Fatalf("the snippet marking %s was not composed", word)
		}
		reading := readPieceTree(t, tree)
		if reading.text != "Cost $n$ quarterly? Pay Wait Use x Pay" || !slices.Equal(reading.formulas, []string{"x"}) ||
			!slices.Equal(reading.marked, []string{word}) || reading.blocks != 1 {
			t.Fatalf("the snippet marking %s reads %+v: %s", word, reading, tree)
		}
	}
}

// A task-form comment the answer's own words hold is traced to its piece in a composed snippet as
// in a snippet read whole: one that is the sole content of a boolean task's first paragraph is
// eligible, among the html nodes of the composed tree.
func TestASearchSnippetOfPiecesTracesATaskFormOfItsAnswer(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	pieces, reads := askPieces("Cost $n$ quarterly?", "Use $x$\n\n- [ ] "+TaskFormComment+"\n- [ ] Ship "+TaskFormComment)
	text := strings.Join(pieces, "")
	// ts_headline writes each tag its parser reads as one space (SearchSnippet).
	headline := strings.ReplaceAll(strings.Replace(text, "Use", pieceStart+"Use"+pieceStop, 1), TaskFormComment, " ")
	cut := SearchSnippet(headline, text, pieceStart, pieceStop, DisplayLatest, DisplayGrammarNow())
	tree, eligible, composed, err := DisplaySearchPiecesJSON(cut, text, pieceStart, pieceStop, DisplayLatest, DisplayFlatTextGrammar(),
		SearchSource{Text: text, WindowStart: 1, Pieces: pieces}, reads)
	if err != nil || !composed {
		t.Fatalf("compose the snippet: composed %t, %v", composed, err)
	}
	if !slices.Equal(eligible, []int{0}) {
		t.Fatalf("the composed snippet's eligible task-form comments are %v, want the first alone: %s", eligible, tree)
	}
	if reading := readPieceTree(t, tree); !slices.Equal(reading.formulas, []string{"x"}) || !strings.HasPrefix(reading.text, "Cost $n$ quarterly? Pay Wait Use x") {
		t.Fatalf("the composed snippet reads %+v: %s", reading, tree)
	}
}

// Where the answer's words in the cut read alike in either grammar and no piece draws from a
// rendering, the one read of the cut draws every piece as its own read does, and the cut is not
// composed; an ordinary build, whose input grammar is the flat one, composes none.
func TestASearchSnippetOfPiecesThatReadAlikeIsNotComposed(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	pieces, reads := askPieces("Cost $n$ quarterly?", "Use $x$")
	if _, composed := piecesSnippet(t, pieces, reads, "quarterly"); composed {
		t.Fatalf("an ordinary build composed the snippet")
	}
	defer CreateStagedForTest()()
	pieces, reads = askPieces("Cost $n$ quarterly?", "Use it")
	if _, composed := piecesSnippet(t, pieces, reads, "quarterly"); composed {
		t.Fatalf("a snippet whose answer holds no dollar was composed")
	}
}

// A question that draws from its document's rendering draws the rendering's formula, its match
// marked on the rendering's text; a match inside the formula marks the whole formula.
func TestASearchSnippetDrawsANativePieceFromItsRendering(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	pieces, reads := askPieces("Price y today?", "")
	reads[0] = SearchPieceRead{Grammar: DisplayRenderingGrammar(true), Native: "Price $y$ today?"}
	tree, composed := piecesSnippet(t, pieces, reads, "today")
	if reading := readPieceTree(t, tree); !composed || reading.text != "Price y today? Pay Wait  Pay" ||
		!slices.Equal(reading.formulas, []string{"y"}) || !slices.Equal(reading.marked, []string{"today"}) {
		t.Fatalf("the native question's snippet reads %+v (composed %t): %s", reading, composed, tree)
	}
	tree, _ = piecesSnippet(t, pieces, reads, "y")
	if reading := readPieceTree(t, tree); !slices.Equal(reading.marked, []string{"y"}) || len(reading.formulas) != 1 {
		t.Fatalf("a match of the formula's text reads %+v: %s", reading, tree)
	}

	reads[0].Native = "Price $z$ today?"
	tree, composed = piecesSnippet(t, pieces, reads, "today")
	if composed || tree != nil {
		t.Fatalf("a rendering that is not the piece's text was drawn: %s", tree)
	}
}

// The pieces between two that are read alone are read together, as the one read of the cut reads
// them, on the line the piece before them leaves open: a label such as `1. First` or `# Wait` after
// a question drawn from its rendering reads on the question's line, as it does in the one read,
// and is no list and no heading.
func TestASearchSnippetReadsThePiecesAfterOneReadAloneOnItsLine(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	flat := SearchPieceRead{Grammar: DisplayFlatTextGrammar()}
	literal := SearchPieceRead{Literal: true}
	pieces := []string{"Price y today?", " ", "", "1. First", "", " ", "# Wait"}
	reads := []SearchPieceRead{{Grammar: DisplayRenderingGrammar(true), Native: "Price $y$ today?"}, literal, literal, flat, literal, literal, flat}
	tree, composed := piecesSnippet(t, pieces, reads, "today")
	if reading := readPieceTree(t, tree); !composed || reading.blocks != 1 || reading.text != "Price y today? 1. First # Wait" ||
		!slices.Equal(reading.formulas, []string{"y"}) {
		t.Fatalf("the snippet reads %+v (composed %t), want one paragraph: %s", reading, composed, tree)
	}
}

// A cut of a rendering that holds part of a formula draws that part as text.
func TestANativePieceCutThroughAFormulaDrawsItsPartAsText(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	native := readNativePiece(SearchPieceRead{Grammar: DisplayRenderingGrammar(true), Native: "Pay $x + y$ now"}, DisplayLatest, "Pay x + y now")
	if native == nil {
		t.Fatalf("the rendering's plain text is not the piece's")
	}
	lines := native.cut(6, 13, []sentinelInsert{{at: 10, text: pieceStart, opens: true}, {at: 13, text: pieceStop}})
	if len(lines) != 1 {
		t.Fatalf("the cut holds %d lines, want one", len(lines))
	}
	var text strings.Builder
	for _, node := range lines[0] {
		if node.Type != "text" {
			t.Fatalf("the cut holds a %s node, want text alone", node.Type)
		}
		text.WriteString(node.Text)
	}
	if got := text.String(); got != "+ y "+pieceStart+"now"+pieceStop {
		t.Fatalf("the cut reads %q", got)
	}
}

// A window that is not the source from its start, as when the pieces were read after the text
// changed, is refused.
func TestASearchSnippetOfPiecesRefusesAWindowItsSourceDoesNotHold(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer CreateStagedForTest()()
	pieces, reads := askPieces("Cost $n$ quarterly?", "Use $x$")
	text := strings.Join(pieces, "")
	headline := strings.Replace(text, "Use", pieceStart+"Use"+pieceStop, 1)
	cut := SearchSnippet(headline, text, pieceStart, pieceStop, DisplayLatest, DisplayGrammarNow())
	changed := slices.Clone(pieces)
	changed[9] = "Use $y$"
	if _, _, _, err := DisplaySearchPiecesJSON(cut, text, pieceStart, pieceStop, DisplayLatest, DisplayFlatTextGrammar(),
		SearchSource{Text: strings.Join(changed, ""), WindowStart: 1, Pieces: changed}, reads); err == nil {
		t.Fatalf("a window its source does not hold was composed")
	}
}
