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

const typedBlockParityOpening = "extra"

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
			case !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), want) || refusedLine(err) != row.Line:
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
		if row.SameAs != "" {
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
		got := answers[row.Case]
		control, ok := answers[row.SameAs]
		switch {
		case !ok:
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

func treeDigest(t *testing.T, doc *Node) string {
	t.Helper()
	raw, err := diffJSON(doc)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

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

func parityLine(n int) string {
	if n == 0 {
		return ""
	}
	return " naming line " + strconv.Itoa(n)
}

var refusalLine = regexp.MustCompile(`\bline (\d+)\b`)

func refusedLine(refusal error) int {
	match := refusalLine.FindStringSubmatch(refusal.Error())
	if match == nil {
		return 0
	}
	line, err := strconv.Atoi(match[1])
	if err != nil {
		return 0
	}
	return line
}
