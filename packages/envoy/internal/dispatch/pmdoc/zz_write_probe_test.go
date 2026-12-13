package pmdoc

// LINUX-3830's write probe at the engine switch: for each placement of a list after indented code,
// what Parse reads, what Render writes, whether that reads back as the same tree, and what
// ParseForWrite answers. It prints one JSON line per text to PROBE_OUT and asserts nothing.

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
	if len(n.Children) == 0 {
		return n.Type
	}
	parts := make([]string, len(n.Children))
	for i, c := range n.Children {
		parts[i] = probeShape(c)
	}
	return n.Type + "(" + strings.Join(parts, ",") + ")"
}

func probeErr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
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
	for _, row := range rows {
		out := map[string]any{"name": row[0]}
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
			}
		}
		_, werr := ParseForWrite(row[1], nil)
		out["parseForWrite"] = probeErr(werr)
		if err := enc.Encode(out); err != nil {
			t.Fatal(err)
		}
	}
}
