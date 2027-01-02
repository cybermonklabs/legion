package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type row struct {
	Kind  string          `json:"kind"`
	Place string          `json:"place"`
	Items json.RawMessage `json:"items"`
	Live  string          `json:"live"`
	P     string          `json:"p"`
	Pr    string          `json:"pr"`
	Error string          `json:"error"`
}

var blocks = map[string]bool{"paragraph": true, "heading": true, "code_block": true}

func canonical(doc *pmdoc.Node) string {
	out := []any{}
	var walk func(n *pmdoc.Node)
	walk = func(n *pmdoc.Node) {
		for _, b := range n.Children {
			text := blocks[b.Type]
			if !text && len(b.Children) > 0 {
				text = b.Children[0].Type == "text"
			}
			if !text {
				out = append(out, b.Type)
				walk(b)
				continue
			}
			runs := [][2]string{}
			for _, c := range b.Children {
				marks := []string{}
				for _, m := range c.Marks {
					id := ""
					if j, ok := (&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{c}}}}).DisplayJSONBounded(1 << 20); ok {
						id = markID(j, m.Type)
					}
					marks = append(marks, m.Type+id)
				}
				sort.Strings(marks)
				words := c.Text
				if c.Type != "text" {
					words = "{" + c.Type + ":" + atom(c) + "}"
				}
				joined := strings.Join(marks, "+")
				if n := len(runs); n > 0 && runs[n-1][1] == joined {
					runs[n-1][0] += words
				} else {
					runs = append(runs, [2]string{words, joined})
				}
			}
			out = append(out, []any{b.Type, runs})
		}
	}
	walk(doc)
	j, _ := json.Marshal(out)
	return string(j)
}

func each(v any, f func(map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		f(v)
		for _, c := range v {
			each(c, f)
		}
	case []any:
		for _, c := range v {
			each(c, f)
		}
	}
}

func markID(j []byte, mark string) string {
	var v any
	_ = json.Unmarshal(j, &v)
	id := ""
	each(v, func(m map[string]any) {
		if m["type"] != mark {
			return
		}
		attrs, _ := m["attrs"].(map[string]any)
		key := "id"
		if mark == "link" {
			key = "href"
		}
		if s, ok := attrs[key].(string); ok {
			id = s
		}
	})
	return id
}

func atom(c *pmdoc.Node) string {
	j, ok := (&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{c}}}}).DisplayJSONBounded(1 << 20)
	if !ok {
		return ""
	}
	var v any
	_ = json.Unmarshal(j, &v)
	found := ""
	each(v, func(m map[string]any) {
		if m["type"] != c.Type {
			return
		}
		attrs, _ := m["attrs"].(map[string]any)
		for _, key := range []string{"value", "src"} {
			if s, ok := attrs[key].(string); ok && found == "" {
				found = s
			}
		}
	})
	return found
}

func same(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

func letters(canonical string) string {
	var blocks []any
	_ = json.Unmarshal([]byte(canonical), &blocks)
	var out strings.Builder
	for _, b := range blocks {
		pair, ok := b.([]any)
		if !ok {
			fmt.Fprintf(&out, "<%v>", b)
			continue
		}
		var words strings.Builder
		runs, _ := pair[1].([]any)
		for _, run := range runs {
			words.WriteString(run.([]any)[0].(string))
		}
		held := strings.Join(strings.Fields(strings.ReplaceAll(words.String(), "{hardbreak:}", "")), "")
		if held != "" || pair[0] != "paragraph" {
			fmt.Fprintf(&out, "<%v>%s", pair[0], held)
		}
	}
	return out.String()
}

func read(dir, side string) []row {
	names, _ := filepath.Glob(dir + "/" + side + "-*.jsonl")
	sort.Strings(names)
	rows := []row{}
	for _, name := range names {
		f, err := os.Open(name)
		if err != nil {
			panic(err)
		}
		dec := json.NewDecoder(bufio.NewReaderSize(f, 1<<20))
		for dec.More() {
			var r row
			if err := dec.Decode(&r); err != nil {
				panic(err)
			}
			rows = append(rows, r)
		}
		f.Close()
	}
	return rows
}

func state(r row) (string, string) {
	doc, _, _, err := pmdoc.ParseWritten(r.P, nil)
	if err != nil {
		return "refused", err.Error()
	}
	if r.Kind != "doc" {
		if r.Pr == r.Live {
			return "stored", ""
		}
		return "stored, page reads it otherwise", ""
	}
	got := canonical(doc)
	if same(got, r.Live) {
		return "stored undamaged", ""
	}
	if letters(got) == letters(r.Live) {
		return "stored with its words and blocks, other marks or spaces", got
	}
	return "stored damaged", got
}

func main() {
	base, head := read(os.Args[1], "base"), read(os.Args[1], "head")
	if len(base) != len(head) {
		panic("rows differ")
	}
	type result struct{ key, line string }
	results := make([]result, len(base))
	var wait sync.WaitGroup
	gate := make(chan struct{}, 8)
	for i := range base {
		wait.Add(1)
		gate <- struct{}{}
		go func() {
			defer wait.Done()
			defer func() { <-gate }()
			b, h := base[i], head[i]
			if b.Error != "" || h.Error != "" {
				results[i] = result{key: "not written"}
				return
			}
			bs, bw := state(b)
			hs, hw := state(h)
			key := b.Kind + ": main's page " + bs + " -> new page " + hs
			if b.Kind == "doc" && b.Pr == b.Live && bs != "stored undamaged" && bs != "refused" {
				key += " (main's text right in the editor)"
			}
			line, _ := json.Marshal(map[string]any{"place": b.Place, "items": b.Items, "live": b.Live, "main": b.P, "new": h.P, "mainwhy": bw, "newwhy": hw})
			results[i] = result{key, string(line)}
		}()
	}
	wait.Wait()
	counts, shown := map[string]int{}, map[string][]string{}
	for _, r := range results {
		counts[r.key]++
		shown[r.key] = append(shown[r.key], r.line)
	}
	keys := []string{}
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Printf("SERVER %7d  %s\n", counts[key], key)
	}
	for _, key := range keys {
		lines := shown[key]
		sort.Slice(lines, func(a, b int) bool { return len(lines[a]) < len(lines[b]) })
		fmt.Printf("\n## SERVER %s\n", key)
		for i, line := range lines {
			if i == 12 {
				break
			}
			fmt.Println(line[:min(len(line), 900)])
		}
	}
}
