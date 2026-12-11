package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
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
// it, whose answer it gets in each reader. The strict, readOnly and live digests are the browser
// editor's.
type typedBlockParityFixture struct {
	Rows []struct {
		Case     string  `json:"case"`
		Markdown string  `json:"markdown"`
		SameAs   string  `json:"sameAs"`
		Refusal  *string `json:"refusal"`
		Line     int     `json:"line"`
		Go       string  `json:"go"`
	} `json:"rows"`
}

// typedBlockParityOpening is the id of the typed block each R1 row opens.
const typedBlockParityOpening = "extra"

// A typed block's opening line that two spaces or a tab end reads, at every depth from the top
// level to past the nesting bound, as Go reads the same line with nothing after it: as the
// document's first line, as the first line of the innermost typed block's body, and as a paragraph
// line after paragraph text. Within the bound it opens the typed block with its id and attributes;
// inside 32 typed blocks Go refuses it at the nesting bound, as it refuses the bare line. Go
// refuses a footnote definition inside typed blocks that holds a block other than a paragraph, or
// that a list item stands around, inside or outside the typed blocks, with its reason
// (typedDefinitionRefusal), the list item's where both hold, and the nesting bound's where that
// refuses first. Every control, the bare openings, the definitions that hold paragraphs alone and
// every definition outside all typed blocks, reads as at the base. Go writes each tree it reads as
// markdown it reads back as that tree.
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
	type answer struct {
		doc *Node
		err error
	}
	answers := make(map[string]answer, len(fixture.Rows))
	for _, row := range fixture.Rows {
		doc, err := ParseForWrite(row.Markdown, nil)
		answers[row.Case] = answer{doc, err}
		if row.Refusal != nil {
			want := *row.Refusal
			switch {
			case err == nil:
				t.Errorf("%s: ParseForWrite takes it, want a refusal holding %q%s", row.Case, want, parityLine(row.Line))
			case !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) || !namesLine(err.Error(), row.Line):
				t.Errorf("%s: ParseForWrite refuses it with %q, want %q%s", row.Case, err, want, parityLine(row.Line))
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
		if strings.HasPrefix(row.Case, "R1") {
			assertParityOpening(t, row.Case, doc)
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
	for _, row := range fixture.Rows {
		if row.SameAs == "" {
			continue
		}
		got, control := answers[row.Case], answers[row.SameAs]
		switch {
		case control.doc == nil && control.err == nil:
			t.Errorf("%s: no row %q to read as", row.Case, row.SameAs)
		case got.err != nil || control.err != nil:
			if got.err == nil || control.err == nil || got.err.Error() != control.err.Error() {
				t.Errorf("%s: ParseForWrite answers %v, and %v for %q", row.Case, got.err, control.err, row.SameAs)
			}
		case !got.doc.Equal(control.doc):
			t.Errorf("%s: ParseForWrite reads it otherwise than %q", row.Case, row.SameAs)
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

// assertParityOpening checks that doc holds the typed block an R1 row opens, a callout with its id
// and both attributes.
func assertParityOpening(t *testing.T, name string, doc *Node) {
	t.Helper()
	var opened *Node
	if path, _, ok := findBlock(doc, typedBlockParityOpening); ok {
		opened = nodeAtPath(doc, path)
	}
	switch {
	case opened == nil:
		t.Errorf("%s: Go reads no block %q", name, typedBlockParityOpening)
	case opened.Type != "callout" || opened.Attrs.Block["kind"] != "note" || opened.Attrs.Block["title"] != "T":
		t.Errorf("%s: Go reads the block %q as a %s with %v, want a callout of kind note titled T", name, typedBlockParityOpening, opened.Type, opened.Attrs.Block)
	}
}

// namesLine reports whether message names line n, or n is 0, which names none.
func namesLine(message string, n int) bool {
	return n == 0 || regexp.MustCompile(`\bline `+strconv.Itoa(n)+`\b`).MatchString(message)
}

// parityLine is how a failure names the line a refusal must name, if any.
func parityLine(n int) string {
	if n == 0 {
		return ""
	}
	return " naming line " + strconv.Itoa(n)
}
