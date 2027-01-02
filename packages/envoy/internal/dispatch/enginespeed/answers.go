package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type asked struct {
	kind    string
	request []byte
	want    any
}

func plain(text []byte) any {
	var value any
	check(json.Unmarshal(text, &value))
	var bare func(value any) any
	bare = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			delete(value, "steps")
			delete(value, "stack")
			delete(value, "blockId")
			for name, inner := range value {
				value[name] = bare(inner)
				if inside, ok := inner.(map[string]any); ok && name == "attrs" && len(inside) == 0 {
					delete(value, name)
				}
			}
		case []any:
			for index, inner := range value {
				value[index] = bare(inner)
			}
		}
		return value
	}
	return bare(value)
}

// compareAnswers puts the same requests to the engine in this process and to the same file under
// Bun, and holds what a fixture's text reads as against the fixture.
func compareAnswers(engine *mdengine.Engine, testdata, script, file string, edits int) {
	var fixtures []struct {
		Markdown string          `json:"markdown"`
		JSON     json.RawMessage `json:"pm_json"`
	}
	var splices struct {
		Cases []struct {
			Markdown string `json:"markdown"`
		} `json:"cases"`
	}
	for name, into := range map[string]any{"fixtures.json": &fixtures, "splices.json": &splices} {
		text, err := os.ReadFile(testdata + "/" + name)
		check(err)
		check(json.Unmarshal(text, into))
	}
	var all []asked
	texts := func(kind, markdown string, want any) {
		all = append(all, asked{"read " + kind, encodeRequest(request{Op: "read", Markdown: markdown}), want})
		all = append(all, asked{"write " + kind, encodeRequest(request{Op: "upload", Parts: []part{{Markdown: markdown, Whole: true}}}), nil})
	}
	for _, one := range fixtures {
		texts("a text of fixtures.json", one.Markdown, plain(one.JSON))
	}
	for _, one := range splices.Cases {
		texts("a text of splices.json", one.Markdown, nil)
	}
	w := &writer{random: rand.New(rand.NewPCG(10564, 90)), plan: true}
	for made := 0; made < edits; {
		text := w.richBlock()
		got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Footnotes: []string{"note"}}}})
		if err != nil || len(got.Parts[0].Content) != 1 || !got.Parts[0].Same {
			continue
		}
		block := blocksOf(got.Parts[0].Content)[0]
		start, size := w.textblockIn(block)
		if size == 0 {
			continue
		}
		from := start + w.random.IntN(size+1)
		change := changedBlock{Block: blockJSON(block), Markdown: got.Parts[0].Markdown, Changes: []oneChange{{from, min(from+w.random.IntN(24), start+size), w.words(1 + w.random.IntN(3))}}, Footnotes: []string{"note"}}
		all = append(all, asked{"a generated edit", encodeRequest(request{Op: "edit blocks", Blocks: []changedBlock{change}}), nil})
		made++
	}
	schema, err := os.CreateTemp("", "schema-*.json")
	check(err)
	defer os.Remove(schema.Name())
	check(os.WriteFile(schema.Name(), pmdoc.SchemaJSON(), 0o600))
	var requests bytes.Buffer
	for _, one := range all {
		requests.Write(one.request)
		requests.WriteByte('\n')
	}
	bun := exec.Command("bun", script, file, schema.Name())
	bun.Stdin, bun.Stderr = &requests, os.Stderr
	out, err := bun.Output()
	check(err)
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(lines) != len(all) {
		panic(fmt.Sprintf("Bun gives %d answers to %d requests", len(lines), len(all)))
	}
	type tally struct{ compared, refused, differ, unlikeFixture int }
	tallies := map[string]*tally{}
	for index, one := range all {
		t := tallies[one.kind]
		if t == nil {
			t = &tally{}
			tallies[one.kind] = t
		}
		own, err := engine.Call(context.Background(), one.request)
		check(err)
		here, there := plain([]byte(own)), plain([]byte(lines[index]))
		t.compared++
		if _, refused := here.(map[string]any)["error"]; refused {
			t.refused++
		}
		if !reflect.DeepEqual(here, there) {
			t.differ++
			fmt.Printf("DIFFERS %s\n--- asked\n%s\n--- in this process\n%s\n--- under Bun\n%s\n", one.kind, one.request, own, lines[index])
		}
		if one.want != nil && !reflect.DeepEqual(here.(map[string]any)["doc"], one.want) {
			t.unlikeFixture++
			fmt.Printf("UNLIKE THE FIXTURE\n--- asked\n%s\n--- in this process\n%s\n", one.request, own)
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(tallies)) {
		t := tallies[kind]
		fmt.Printf("SAME %s: compared %d, differ %d, refused both ways %d, other than the fixture's blocks %d\n", kind, t.compared, t.differ, t.refused, t.unlikeFixture)
	}
}
