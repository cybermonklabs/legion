package docupload_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/docupload"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestOnlyGoTakes(t *testing.T) {
	encoded, err := os.ReadFile("scratch_engine/onlygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var examples []struct{ Kind, Stored, Next string }
	if err := json.Unmarshal(encoded, &examples); err != nil {
		t.Fatal(err)
	}
	editor := bunOf(t)
	counts := map[string]int{}
	for index, example := range examples {
		stores := func(codec doctext.Codec) (string, *pmdoc.Node) {
			stored, ok := respelled(t, codec, "First.\n\n"+example.Stored+"\n\nLast.\n")
			if !ok {
				return "no stored text", nil
			}
			got, err := docupload.Read(t.Context(), codec, stored, "First.\n\n"+example.Next+"\n\nLast.\n", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Whole != nil && got.Whole.Written != nil && !got.Whole.Written.Same {
				return "REFUSED " + fmt.Sprint(got.Whole.Written.Refused) + "\n" + got.Whole.Written.Markdown, nil
			}
			document, err := made(t, codec, stored, got)
			if err != nil {
				return "REFUSED " + err.Error(), nil
			}
			pmdoc.Walk(document.Tree, func(node *pmdoc.Node) bool {
				node.SetID("")
				return true
			})
			return document.Markdown, document.Tree
		}
		want, wantTree := stores(doctext.Go())
		got, tree := stores(editor)
		refuses := func(answer string) bool { return strings.HasPrefix(answer, "REFUSED") }
		switch {
		case refuses(want) && refuses(got):
			counts["both refuse: "+example.Kind]++
		case want == got && wantTree != nil && wantTree.Equal(tree):
			counts["the same: "+example.Kind]++
		default:
			if counts["different: "+example.Kind]++; counts["different: "+example.Kind] < 5 {
				t.Errorf("%d, %s, uploaded\n%s\nGo stores\n%s\nthe editor's code\n%s", index, example.Kind, example.Next, want, got)
			}
		}
	}
	for kind, count := range counts {
		t.Logf("%d %s", count, kind)
	}
}

func TestValuesLeftOpenBeforeANeighbour(t *testing.T) {
	var codec doctext.Codec = doctext.Go()
	if *engine {
		codec = bunOf(t)
	}
	lines := func(first, rest string) func(string) string {
		return func(value string) string { return first + strings.ReplaceAll(value, "\n", "\n"+rest) }
	}
	seats := map[string]func(string) string{
		"item": lines("- ", "  "), "numbered item": lines("1. ", "   "), "quotation": lines("> ", "> "),
		"definition": lines("[^two]: ", "    "), "item of an item": lines("- a\n  - ", "    "), "line": lines("", ""),
		"typed block": func(value string) string {
			return ":::callout{#c1 kind=\"note\" title=\"T\"}\n" + value + "\n:::"
		},
	}
	values := []string{
		"```\none", "~~~\none", "<!-- one", "<pre>\none", "<script>\none", "<style>\none", "<textarea>\none", "<?one", "<!ONE", "<![CDATA[one",
		"```\none\n```", "```\none\n\n```", "<!-- one -->", "<div>\none", "```\none\n\n", "<pre>\none\n\n", "$$\none", "| a |\n| --- |\n| b", ":::callout{#c2 kind=\"note\" title=\"T\"}\none",
	}
	neighbours := []string{
		"Last.", "* z\n* y", "2) z", "> z", "[^one]: z", "```\ncode\n```", "| a |\n| --- |\n| b |", "***", "## Z", ":::callout{#c3 kind=\"note\" title=\"T\"}\nz\n:::", "<div>z</div>",
	}
	counts := map[string]int{}
	for seat, in := range seats {
		for _, neighbour := range neighbours {
			text := "First[^one][^two].\n\n" + in("words") + "\n\n" + neighbour + "\n\nText.\n"
			if !strings.HasPrefix(neighbour, "[^one]") {
				text += "\n[^one]: note\n"
			}
			if seat != "definition" {
				text += "\n[^two]: note\n"
			}
			stored, ok := storedOf(text)
			if ok && *engine {
				stored, ok = respelled(t, codec, stored.Markdown)
			}
			if !ok || !strings.Contains(stored.Markdown, in("words")) {
				counts["no stored text"]++
				continue
			}
			for _, value := range values {
				kind, problem := compared(t, codec, stored, strings.Replace(stored.Markdown, in("words"), in(value), 1))
				if counts[kind]++; problem != "" {
					if counts["different"]++; counts["different"] <= 12 {
						t.Errorf("%q in a %s before %q: %s", value, seat, neighbour, problem)
					}
				}
			}
		}
	}
	t.Logf("%v", counts)
}
