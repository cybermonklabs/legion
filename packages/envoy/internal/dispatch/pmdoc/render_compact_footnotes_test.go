package pmdoc

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCompactReadKeepsFootnoteLabelsRaw(t *testing.T) {
	for _, width := range []int{4, 5, 998, 999, 1000, 1001} {
		label := "r" + strings.Repeat("`", width)
		nodes := []*Node{
			{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}},
			{Type: "text", Text: " ", Marks: nil},
			{Type: "text", Text: "x````y", Marks: []Mark{{Type: "inlineCode"}}},
		}
		defined := definedFootnoteLabels(&Node{Type: "doc", Children: []*Node{
			{Type: "footnote_definition", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}},
		}})
		for _, writing := range oracleWritings(nodes, defined) {
			fences, located := oracleSpans(nodes, writing.spelling, writing.written)
			if !located {
				t.Fatalf("label width %d: generated fences not located", width)
			}
			compact, table := compactWriting(writing.written, fences)
			if !bytes.Contains(compact, []byte("[^"+escapeFootnoteLabel(label)+"]")) {
				t.Fatalf("label width %d: the compact writing changes the footnote label", width)
			}
			for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
				full, diverged, err := parseInlineWithDefinitions(string(writing.written), []string{label}, newInlineReader(rules))
				if err != nil {
					t.Fatalf("label width %d rules %d: %v", width, rules, err)
				}
				signature := inlineSignature(full)
				read := readCompact(compact, table, []string{label}, signature, compactInlineReader(rules))
				got, _ := json.Marshal(read.nodes)
				want, _ := json.Marshal(full)
				if read.err != nil || read.diverged != diverged || !matchesSignature(read.nodes, signature, read.lead) || !bytes.Equal(expandSentinels(got, read.lead), want) {
					t.Errorf("label width %d rules %d: compact reading differs (error %v, divergence %t/%t)", width, rules, read.err, read.diverged, diverged)
				}
			}
		}
	}
}
