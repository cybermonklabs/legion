//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestBlockTextContentReadsTheItemCorporaAsTheItemDoes(t *testing.T) {
	t.Parallel()
	for _, corpus := range []struct {
		name  string
		texts []string
		want  corpusCounts
	}{
		{"openers by lines by fences", openerLineFenceTexts(),
			corpusCounts{texts: 1152, cut: 256, empty: 0}},
		{"tabs, containers and nested blocks", tabAndContainerTexts,
			corpusCounts{texts: 66, cut: 56, empty: 0}},
		{"random openers, markers and blank lines", randomItemTexts(7000),
			corpusCounts{texts: 7000, cut: 6947, empty: 636}},
	} {
		t.Run(corpus.name, func(t *testing.T) {
			counts := corpusCounts{texts: len(corpus.texts)}
			var failures []string
			for _, whole := range corpus.texts {
				if tree, err := pmdoc.ParseRendering(whole); err != nil || len(tree.Children) != 1 || !pmdoc.IsTypedBlock(tree.Children[0].Type) {
					continue
				}
				counts.cut++
				content := core.BlockTextContentForTest(whole, false, "")
				if whole == ":::callout{}\nPara.\n:::" {
					content = "Wrong paragraph."
				}
				held := pmdoc.DisplayJSONWithout(whole, pmdoc.DisplayLatest, nil)
				item := itemCorpusDisplayContent(t, held, true)
				if content == "" {
					counts.empty++
					if same, _ := sameNodes(item, decodedTree(t, blockHoldingNothing)); !same {
						failures = append(failures, fmt.Sprintf("\n%q\n\tcut to nothing\n\twant     %s", whole, held))
					}
					continue
				}
				got := pmdoc.DisplayJSONWithout(content, pmdoc.DisplayLatest, nil)
				read := itemCorpusDisplayContent(t, got, false)
				if same, byRuns := sameNodes(read, item); same && byRuns {
					counts.byRuns++
					continue
				} else if same {
					counts.exact++
					continue
				}
				if alignSpanEnds(read, item) {
					if same, _ := sameNodes(read, item); same {
						counts.spanEnds++
						continue
					}
				}
				if withoutBlankCodeEnd(item) {
					read := itemCorpusDisplayContent(t, got, false)
					if same, _ := sameNodes(read, item); same {
						counts.setAside++
						continue
					}
				}
				failures = append(failures, fmt.Sprintf("\n%q\n\tcut %q\n\treads as %s\n\twant     %s", whole, content, got, held))
			}
			t.Logf("%d texts, %d read as one typed block, %d of those holding only blank lines; %d compared exactly, "+
				"%d compared per node with a text compared run by run (a tab in a text of the item's tree), %d with "+
				"a code span differing at its ends (one space or line ending at each end, either way), %d set aside "+
				"(whitespace-only lines ending a code block that ends the content)",
				counts.texts, counts.cut, counts.empty, counts.exact, counts.byRuns, counts.spanEnds, counts.setAside)
			if counts.texts != corpus.want.texts || counts.cut != corpus.want.cut || counts.empty != corpus.want.empty {
				t.Errorf("the counts are %+v, want %+v", counts, corpus.want)
			}
			if len(failures) > 0 {
				t.Errorf("%d of %d texts read otherwise than the item's own parse reads its block; the first:%s",
					len(failures), counts.cut, strings.Join(failures[:min(len(failures), 5)], ""))
			}
		})
	}
}

func itemCorpusDisplayContent(t *testing.T, wire json.RawMessage, onlyBlock bool) any {
	t.Helper()
	document, _ := decodedTree(t, wire).(map[string]any)
	content, present := document["content"]
	if !present {
		t.Fatalf("display document has no content: %s", wire)
	}
	if !onlyBlock {
		return content
	}
	blocks, ok := content.([]any)
	if !ok || len(blocks) != 1 {
		t.Fatalf("display document %s does not hold one block", wire)
	}
	block, _ := blocks[0].(map[string]any)
	content, present = block["content"]
	if !present {
		t.Fatalf("display block has no content: %s", wire)
	}
	return content
}

type corpusCounts struct {
	texts, cut, empty, exact, byRuns, spanEnds, setAside int
}

var blockHoldingNothing = json.RawMessage(`[{"type":"paragraph"}]`)

func withoutBlankCodeEnd(item any) bool {
	nodes, _ := item.([]any)
	if len(nodes) == 0 {
		return false
	}
	last, _ := nodes[len(nodes)-1].(map[string]any)
	if last["type"] != "code_block" {
		return withoutBlankCodeEnd(last["content"])
	}
	texts, _ := last["content"].([]any)
	if len(texts) != 1 {
		return false
	}
	node, _ := texts[0].(map[string]any)
	text, _ := node["text"].(string)
	lines := strings.Split(text, "\n")
	kept := len(lines)
	for kept > 0 && strings.Trim(lines[kept-1], " \t") == "" {
		kept--
	}
	if kept == len(lines) {
		return false
	}
	if kept == 0 {
		delete(last, "content")
	} else {
		node["text"] = strings.Join(lines[:kept], "\n")
	}
	return true
}

func randomItemTexts(count int) []string {
	random := rand.New(rand.NewPCG(0x9e3779b97f4a7c15, 1))
	pick := func(from ...string) string { return from[random.IntN(len(from))] }
	texts := make([]string, 0, count)
	for range count {
		opener := strings.Repeat(" ", 1+random.IntN(3))
		var text strings.Builder
		text.WriteString(opener + ":::callout{}\n")
		for range 1 + random.IntN(5) {
			switch random.IntN(8) {
			case 0:
			case 1:
				for range 1 + random.IntN(3) {
					text.WriteString(pick(" ", "  ", "\t"))
				}
			default:
				if random.IntN(4) != 0 {
					text.WriteString(opener)
				}
				for range random.IntN(4) {
					text.WriteString(pick(" ", "  ", "\t"))
				}
				for range random.IntN(3) {
					text.WriteString(pick("-", "*", "+", "1.", "2)", ">"))
					text.WriteString(pick(" ", "  ", "\t", " \t", "\t\t"))
				}
				text.WriteString(pick("word", "***", "", "`"))
			}
			text.WriteByte('\n')
		}
		texts = append(texts, text.String()+opener+":::")
	}
	return texts
}

func openerLineFenceTexts() []string {
	var texts []string
	for _, opener := range []string{"", " ", "  ", "   ", "    ", "\t", " \t", "  \t"} {
		for _, line := range []string{"Para.", " Para.", "  Para.", "   Para.", "    Code.", "     Code.", "      Code.", "\tTab.", " \tTab.", "  \tTab.", "   \tTab.", "\t\tTwo tabs.", " \t\tCode.", "  \t\tCode.", "  \t\t\tCode3.", "   \t\t\tCode3."} {
			for _, fence := range []string{"", " ", "  ", "   ", "    ", "     ", "      ", "\t", " \t"} {
				texts = append(texts, opener+":::callout{}\n"+line+"\n"+fence+":::")
			}
		}
	}
	return texts
}

var tabAndContainerTexts = []string{
	"  :::callout{}\n  ```\n  \tcode\n  ```\n  :::",
	" :::callout{}\n ```\n \tcode\n ```\n :::",
	"   :::callout{}\n   ```\n   \tcode\n   ```\n   :::",
	"  :::callout{}\n  ```\n    \tcode\n  ```\n  :::",
	"  :::callout{}\n  ```\n\tcode\n  ```\n  :::",
	"  :::callout{}\n  -\tItem.\n\n    Second para.\n  :::",
	"  :::callout{}\n  -\tItem.\n\n      Second para.\n  :::",
	"  :::callout{}\n  -\tItem.\n\n     Second para.\n  :::",
	"  :::callout{}\n  - Item.\n\n    Second para.\n  :::",
	"  :::callout{}\n  1.\tItem.\n\n     Second para.\n  :::",
	"  :::callout{}\n  1.\tItem.\n\n    Second para.\n  :::",
	" :::callout{}\n -\tItem.\n\n   Second para.\n :::",
	" :::callout{}\n -\tItem.\n\n    Second para.\n :::",
	"   :::callout{}\n   -\tItem.\n\n     Second para.\n   :::",
	"  :::callout{}\n  -\t\tCodeInItem.\n  :::",
	"  :::callout{}\n  >\tQuote.\n  :::",
	"  :::callout{}\n  >\t\tQuoteCode.\n  :::",
	" :::callout{}\n >\t\tQuoteCode.\n :::",
	"  :::callout{}\n  > -\tItem.\n  :::",
	"  ::::callout{}\n  :::note{}\n  Inner.\n  :::\n  ::::",
	"  ::::callout{}\n    :::note{}\n    Inner.\n    :::\n  ::::",
	"  ::::callout{}\n  :::note{}\n  \tInnerTab.\n  :::\n  ::::",
	"  ::::callout{}\n   :::note{}\n   \tInnerTab.\n   :::\n  ::::",
	"  ::::callout{}\n  :::note{}\n      InnerCode.\n  :::\n  ::::",
	"  ::::callout{}\n      :::note{}\n  ::::",
	"  ::::callout{}\n     :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  Inner.\n  :::\n  ::::",
	"  ::::callout{}\n    :::callout{}\n    Inner.\n    :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  \tInnerTab.\n  :::\n  ::::",
	"  ::::callout{}\n   :::callout{}\n   \tInnerTab.\n   :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n      InnerCode.\n  :::\n  ::::",
	"  ::::callout{}\n  :::callout{}\n  ```\n  \tx\n  ```\n  :::\n  ::::",
	" ::::callout{}\n   :::callout{}\n   Inner.\n     :::\n ::::",
	"   ::::callout{}\n\t:::callout{}\n\tInner.\n\t:::\n   ::::",
	"  ::::callout{}\n  \t:::callout{}\n  \tInner.\n  \t:::\n  ::::",
	"  ::::callout{}\n      :::\n  ::::",
	"  :::callout{}\n     ::::\n  :::",
	"  :::callout{}\n\n  Para.\n\n  :::",
	"  :::callout{}\n  Para.\n   \n  Two.\n  :::",
	"  :::callout{}\n      a\n        \n      b\n  :::",
	"  :::callout{}\n      a\n  \t\t\n      b\n  :::",
	"  :::callout{}\n      a\n\t\n      b\n  :::",
	"  :::callout{}\n  ```\n  a\n     \n  b\n  ```\n  :::",
	"  :::callout{}\n  ```\n  a\n  \t\n  b\n  ```\n  :::",
	"  :::callout{}\r\n  CRLF.\r\n  :::",
	"  :::callout{}\r\n  Para.\r\n  :::\r",
	"  :::callout{}\n  - a\n  - b\n\n    more\n  :::",
	"  :::callout{}\n  - a\n    - b\n  :::",
	"  :::callout{}\n  - a\n\t- b\n  :::",
	"  :::callout{}\n  - a\n  \t- b\n  :::",
	"  :::callout{}\n    ```\n    x\n    ```\n  :::",
	"  :::callout{}\n   ```\n  x\n   ```\n  :::",
	"  :::callout{}\n  ~~~\n   x\n  ~~~\n  :::",
	"  :::callout{}\n  ```\n  :::\n  ```\n  :::",
	"  ::::callout{}\n  ```\n  :::\n  ```\n  ::::",
	"  ::::callout{}\n  ```\n     :::\n  ```\n  ::::",
	"  :::callout{}\n  a\tb\n  :::",
	"  :::callout{}\n      a\tb\n  :::",
	"  :::callout{}\n  | a\t| b |\n  |---|---|\n  :::",
	"  :::callout{}\n  Title\n  \t===\n  :::",
	"  :::callout{}\n  Title\n  ===\n  :::",
	"  :::callout{}\n  <div>\n  \tx\n  </div>\n  :::",
	"  :::callout{} \n  T.\n  :::",
	"  :::callout{title=\"x\"}\n  T.\n  :::",
	"   :::callout{}\n   > q\n lazy\n   :::",
	"  :::callout{}\n  para\n      lazy code?\n  :::",
}
