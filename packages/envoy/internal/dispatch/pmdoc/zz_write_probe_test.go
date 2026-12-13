package pmdoc

// LINUX-3830's write probe at the engine switch (not for merge): for each text, what Parse reads
// (each spread list or item marked [s]), what Render writes, whether that reads back as the same
// tree, and what each server write makes of it: a whole-document write (ParseWritten: refused, or
// the tree it stores and the rendering stored with it), a document-level insert into a document
// holding one paragraph (RefuseMisreadWrite), and the stored-text judgment of an unrelated edit
// (a paragraph appended) to a document holding the text's tree, once with the text itself as the
// stored text (as a build that writes that text stored it) and once with this build's rendering of
// the tree as the stored text (as this build's settlement of a live document stores it). It prints
// one JSON line per text to PROBE_OUT and asserts nothing.

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

func probeShape(n *Node) string {
	if n == nil {
		return "nil"
	}
	if n.Type == "text" {
		return strconv.Quote(n.Text)
	}
	name := n.Type
	if spread, held := listSpread(n).Get(); held && spread {
		name += "[s]"
	}
	if len(n.Children) == 0 {
		return name
	}
	parts := make([]string, len(n.Children))
	for i, c := range n.Children {
		parts[i] = probeShape(c)
	}
	return name + "(" + strings.Join(parts, ",") + ")"
}

func probeErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func probeAppended(before *Node, blocks ...*Node) *Node {
	children := make([]*Node, 0, len(before.Children)+len(blocks))
	for _, child := range before.Children {
		children = append(children, cloneNode(child))
	}
	after := &Node{Type: before.Type, Attrs: before.Attrs, Children: append(children, blocks...)}
	EnsureBlockIDs(after)
	return after
}

func probeStored(before *Node, previous string) map[string]any {
	after := probeAppended(before, &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "z"}}})
	markdown, err := Render(after)
	if err != nil {
		return map[string]any{"renderErr": err.Error()}
	}
	verdict, err := RefuseMisreadStored(before, previous, after, markdown)
	excused := make([]string, len(verdict.Excused))
	for i, e := range verdict.Excused {
		excused[i] = e.Kind
	}
	return map[string]any{"refusal": probeErr(verdict.Refusal), "excused": excused, "err": probeErr(err)}
}

func TestZZWriteProbe(t *testing.T) {
	raw, err := os.ReadFile("testdata/zz-write-probe-texts.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][2]string
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	g22, err := os.ReadFile("testdata/corpus/generated-indented-code-g22-g1471-round6.md")
	if err != nil {
		t.Fatal(err)
	}
	rows = append(rows, [2]string{"g22-corpus", string(g22)})
	path := os.Getenv("PROBE_OUT")
	if path == "" {
		path = "/dev/stdout"
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	oneParagraph, err := Parse("x\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		out := map[string]any{"name": row[0], "mode": os.Getenv("PMDOC_ZZ_ACCEPT")}
		tree, perr := Parse(row[1])
		out["parse"] = probeErr(perr)
		if perr == nil {
			out["shape"] = probeShape(tree)
			written, rerr := Render(tree)
			out["render"] = written
			out["renderErr"] = probeErr(rerr)
			if rerr == nil {
				back, berr := Parse(written)
				out["readBackErr"] = probeErr(berr)
				out["readsBack"] = berr == nil && back.Equal(tree)
				out["storedByThisBuild"] = probeStored(tree, written)
			}
			out["storedByWriter"] = probeStored(tree, row[1])
		}
		doc, read, werr := ParseWritten(row[1], nil)
		out["write"] = probeErr(werr)
		if werr == nil {
			out["writeStores"] = probeShape(doc)
			out["writeStoresText"] = read.Markdown
			out["writeTextReadsAs"] = probeShape(read.Tree)
			out["writeTreeMatchesText"] = read.Tree != nil && doc.Equal(read.Tree)
		}
		if fragment, ferr := ParseFragment(row[1], false, NewWriteBudget()); ferr != nil {
			out["insert"] = "fragment: " + ferr.Error()
		} else {
			out["insert"] = probeErr(RefuseMisreadWrite(oneParagraph, probeAppended(oneParagraph, fragment.Children...)))
		}
		if err := enc.Encode(out); err != nil {
			t.Fatal(err)
		}
	}
}
