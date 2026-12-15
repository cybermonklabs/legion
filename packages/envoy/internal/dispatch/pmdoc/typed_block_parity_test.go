package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
)

// typedBlockParityFixture is testdata/typed-block-parity.json, which the browser editor's strict,
// read-only and live readers are held to as well (packages/proof-editor/tests/typed-block-parity.test.ts).
// Each row names its shape and depth in case and gives a markdown. Where refusal is null the
// readers read the markdown, and go is the sha256 of the tree Go read at the base this table was
// measured at, without block ids (diffJSON); otherwise both readers refuse it, each with a message
// that holds refusal and, where line is set, names that line. An R1 row, a typed block's opening
// that spaces or a tab end, names in sameAs its control row, the same opening with nothing after
// it, whose answer it gets in the browser editor's readers; refusal and line are that answer. Go
// reads such an opening as no opening (ParseTypedDirectiveOpen), so its own answer to an R1 row is
// goRefusal where it refuses the row, with no line named, and go where it reads it. An R2 row is a
// footnote definition inside typed blocks or outside them. An R3 row, a typed block left unclosed
// directly in the document, is refused with Go's reason. A mixed row is an R1 opening of a typed
// block holding an R2 definition, and names its control in sameAs too. The strict, readOnly and
// live digests are the browser editor's.
type typedBlockParityFixture struct {
	Rows []struct {
		Case      string  `json:"case"`
		Markdown  string  `json:"markdown"`
		SameAs    string  `json:"sameAs"`
		Refusal   *string `json:"refusal"`
		Line      int     `json:"line"`
		GoRefusal *string `json:"goRefusal"`
		Go        string  `json:"go"`
	} `json:"rows"`
}

// Go reads a typed block's opening line that two spaces or a tab end as no opening, at every depth
// from the top level to past the nesting bound, where the browser editor's readers read it as the
// same line with nothing after it: as the document's first line, as the first line of the innermost
// typed block's body, as a paragraph line after paragraph text, and as a line continuing a
// paragraph four columns in, Go refuses the row as a malformed directive (unsupportedDirectiveReason).
// Four columns into a quote, such a line continuing the quote's paragraph is the paragraph's text,
// since the spaces or tab that end it keep it from matching an opening (paragraphDirectiveReason).
// A mixed row, such an opening of a typed block holding a definition Go refuses, is refused for the
// opening. Go refuses a footnote definition inside typed blocks that holds a block other than a
// paragraph, or that a list item stands around, inside or outside the typed blocks, with its reason
// (typedDefinitionRefusal), the list item's where both hold, and the nesting bound's where that
// refuses first. Go refuses a typed block left unclosed directly in the document, whatever it
// holds, with its reason (typedDirectiveRefusal), unless a refusal earlier in the document comes
// first; a typed block left unclosed inside a list item or a quote reads as at the base. Every
// control, the bare openings, the closed typed blocks, the definitions that hold paragraphs alone
// and every definition outside all typed blocks, reads as at the base. Go writes each tree it
// reads as markdown it reads back as that tree.
func TestTypedBlockParity(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/typed-block-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture typedBlockParityFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Rows) == 0 {
		t.Fatal("testdata/typed-block-parity.json holds no row")
	}
	for _, row := range fixture.Rows {
		doc, err := ParseForWrite(row.Markdown, nil)
		refusal, line := row.Refusal, row.Line
		if row.SameAs != "" {
			refusal, line = row.GoRefusal, 0
		}
		if refusal != nil {
			want := *refusal
			switch {
			case err == nil:
				t.Errorf("%s: ParseForWrite takes it, want a refusal holding %q%s", row.Case, want, parityLine(line))
			case !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) || refusedLine(err) != line:
				t.Errorf("%s: ParseForWrite refuses it with %q, want %q%s", row.Case, err, want, parityLine(line))
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: ParseForWrite = %v, want it read", row.Case, err)
			continue
		}
		if got := treeDigest(t, doc); got != row.Go {
			tree, _ := diffJSON(doc)
			t.Errorf("%s: ParseForWrite reads %s, digest %s, want the tree of digest %s", row.Case, tree, got, row.Go)
		}
		written, err := Render(doc)
		if err != nil {
			t.Errorf("%s: Render = %v", row.Case, err)
			continue
		}
		if back, err := Parse(written); err != nil || !back.Equal(doc) {
			t.Errorf("%s: Go reads its rendering %q back otherwise (%v)", row.Case, written, err)
		}
	}
}

// treeDigest is the sha256 of doc's JSON without block ids (diffJSON), in hexadecimal.
func treeDigest(t *testing.T, doc *Node) string {
	t.Helper()
	raw, err := diffJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// parityLine is how a failure names the line a refusal must name, if any.
func parityLine(n int) string {
	if n == 0 {
		return ""
	}
	return " naming line " + strconv.Itoa(n)
}
