package pmdoc

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/yuin/goldmark/parser"
)

func TestCompactLabelsKeepTheNativeLengthBound(t *testing.T) {
	five := strings.Repeat("`", 5)
	for _, fill := range []int{985, 986, 987} {
		written := []byte("[" + strings.Repeat("x", fill) + five + "z" + five + "[[a](/u)]]")
		open := 1 + fill
		compact, table := compactWriting(written, []oracleFence{{open, open + 6, 5}})
		for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
			native := nativeParse(t, rules, written)
			rebuilt := parseWithLinkSources(t, compactRunReader(rules), parser.NewContext(), compact, table, map[string]int{})
			if difference := sameTree(native, rebuilt, table, written, compact); difference != "" {
				t.Errorf("fill %d rules %d: %s", fill, rules, difference)
			}
			nodes, diverged, err := parseInlineWithDefinitions(string(written), nil, newInlineReader(rules))
			if err != nil {
				t.Fatal(err)
			}
			signature := inlineSignature(nodes)
			read := readCompact(compact, table, nil, signature, compactInlineReader(rules))
			got, _ := json.Marshal(read.nodes)
			want, _ := json.Marshal(nodes)
			if read.err != nil || read.diverged != diverged || !matchesSignature(read.nodes, signature, read.lead) || !bytes.Equal(expandSentinels(got, read.lead), want) {
				t.Errorf("fill %d rules %d: converted compact read differs (error %v, divergence %t/%t)", fill, rules, read.err, read.diverged, diverged)
			}
		}
	}
}
