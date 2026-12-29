package text

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExtractMarksEachOccurrenceOnItsOwn(t *testing.T) {
	body := "Run `dispatch://role/reviewer` and ask dispatch://role/reviewer about it."
	located := ExtractAt(body, NewOrigins("https://dispatch.test"))
	if len(located) != 2 {
		t.Fatalf("read %#v, want both occurrences", located)
	}
	if !located[0].InCode || located[1].InCode {
		t.Errorf("read InCode=%t then %t, want true then false", located[0].InCode, located[1].InCode)
	}
}

func TestCodeRangesAreOrderedAndDisjoint(t *testing.T) {
	body := "`a` and `b`\n\n```\nfenced `x`\n```\n\n    indented `y`\n\nlast `z`"
	ranges := codeRanges(body)
	if len(ranges) != 5 {
		t.Fatalf("codeRanges(%q) = %#v, want five", body, ranges)
	}
	for index, candidate := range ranges {
		if candidate.Start >= candidate.End {
			t.Errorf("range %d is empty: %#v", index, candidate)
		}
		if index > 0 && ranges[index-1].End > candidate.Start {
			t.Errorf("range %d starts inside range %d: %#v", index, index-1, ranges)
		}
	}
	if got := body[ranges[2].Start:ranges[2].End]; got != "```\nfenced `x`\n```\n" {
		t.Errorf("the fenced range is %q", got)
	}
	if got := body[ranges[3].Start:ranges[3].End]; !strings.HasPrefix(got, "    indented") {
		t.Errorf("the indented range is %q", got)
	}
}

func TestCodeRangesTellABlockFromASpan(t *testing.T) {
	body := "`a` and `b`\n\n```\nfenced `x`\n```\n\n    indented `y`\n\nlast `z`"
	blocks, _, _, _ := codeBlocks(body)
	ranges := codeRanges(body)
	exported := CodeRanges(body)
	if len(exported) != len(ranges) || len(ranges) != 5 {
		t.Fatalf("CodeRanges(%q) = %#v, want the five codeRanges reads", body, exported)
	}
	for index, candidate := range ranges {
		block := slices.ContainsFunc(blocks, func(block CodeRange) bool {
			return block.Start == candidate.Start && block.End == candidate.End
		})
		if want := (CodeRange{Start: candidate.Start, End: candidate.End, Block: block}); exported[index] != want {
			t.Errorf("CodeRanges(%q)[%d] = %#v, want %#v", body, index, exported[index], want)
		}
	}
	if got := []bool{exported[0].Block, exported[1].Block, exported[2].Block, exported[3].Block, exported[4].Block}; !reflect.DeepEqual(got, []bool{false, false, true, true, false}) {
		t.Errorf("CodeRanges(%q) tells blocks %v, want the fenced and the indented block alone", body, got)
	}
}

func TestCodeRangesBesideLinksReadsPastTheTailsItsReaderAnswers(t *testing.T) {
	for _, c := range []struct {
		name, body    string
		beside, alone []string
		asked         int
	}{
		{"a backtick in an address", "[x](/a`b) `c` and `d`", []string{"`c`", "`d`"}, []string{"`b) `", "` and `"}, 1},
		{"a bracket in a span before it", "`[x](/a` b) `c`", []string{"`[x](/a`", "`c`"}, []string{"`[x](/a`", "`c`"}, 0},
		{"a byte order mark", "\ufeff[x](/a`b) `c`", []string{"`c`"}, []string{"`b) `"}, 1},
	} {
		asked := 0
		tail := func(opener, closer, end int) int {
			asked++
			if c.body[opener] != '[' || c.body[closer] != ']' || end != len(c.body) {
				t.Errorf("%s: the tail reader was asked about %d, %d and %d of %q", c.name, opener, closer, end, c.body)
			}
			if closer+1 < end && c.body[closer+1] == '(' {
				if at := strings.IndexByte(c.body[closer:end], ')'); at > 0 {
					return closer + at + 1
				}
			}
			return closer + 1
		}
		texts := func(ranges []CodeRange) []string {
			var out []string
			for _, code := range ranges {
				out = append(out, c.body[code.Start:code.End])
			}
			return out
		}
		if got := texts(CodeRangesBesideLinks(c.body, tail)); !reflect.DeepEqual(got, c.beside) || asked != c.asked {
			t.Errorf("%s: CodeRangesBesideLinks(%q) reads the code %q, asking the tail reader %d times; want %q, asking it %d", c.name, c.body, got, asked, c.beside, c.asked)
		}
		if got := texts(CodeRanges(c.body)); !reflect.DeepEqual(got, c.alone) {
			t.Errorf("%s: CodeRanges(%q) reads the code %q; want %q", c.name, c.body, got, c.alone)
		}
	}
}

func TestCodeRangesMatchTheSharedCodeTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/dispatch-code-ranges.json")
	if err != nil {
		t.Fatalf("read table: %v", err)
	}
	var rows []struct {
		Name string   `json:"name"`
		Body string   `json:"body"`
		Code []string `json:"code"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("parse table: %v", err)
	}
	if len(rows) == 0 {
		t.Fatal("the shared code range table is empty")
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			if got := codeTexts(row.Body); !reflect.DeepEqual(got, row.Code) {
				t.Errorf("codeRanges(%q) reads the code %q; want %q", row.Body, got, row.Code)
			}
		})
	}
}

func codeTexts(body string) []string {
	var texts []string
	for _, code := range codeRanges(body) {
		texts = append(texts, body[code.Start:code.End])
	}
	return texts
}

func TestCodeRangesReadWhatStaysOpenInLinearTime(t *testing.T) {
	const size = 1 << 20
	fill := func(unit string) string { return strings.Repeat(unit, size/len(unit)) }
	grow := func(size int, unit func(int) string) string {
		var b strings.Builder
		for index := 1; b.Len() < size; index++ {
			b.WriteString(unit(index))
		}
		return b.String()
	}
	inside := "\n" + fill(" ") + "x"
	for _, test := range []struct{ name, body string }{
		{"comments", fill("<!-- ") + "\n\n-->"},
		{"processing instructions", fill("<? ") + "\n\n?>"},
		{"CDATA sections", fill("<![CDATA[ ") + "\n\n]]>"},
		{"declarations", fill("<!a ") + "\n\nb>"},
		{"declarations on quoted lines", fill("> <!a\n") + "\nb>"},
		{"open tags", fill("<a b='") + "\n\n'>"},
		{"HTML blocks in list items", fill("- <div>\n")},
		{"footnotes above blank lines", fill("[^a]: ") + fill("\n")},
		{"footnotes above a line inside them all", fill("[^a]:") + inside},
		{"footnotes with a space in the label above a line inside them all", fill("[^a b]:") + inside},
		{"footnotes in quotes above a line inside them all", fill("> [^a]:") + inside},
		{"footnotes in list items above a line inside them all", fill("- [^a]:") + inside},
		{"footnotes above quoted lines", fill("[^a]:") + "\n" + fill(">\n")},
		{"footnote labels", fill("[^")},
		{"list markers", fill("- ") + inside},
		{"quote markers", fill(">") + "\n" + fill(">")},
		{"tables", fill("|a") + "\n" + fill("|-") + "\n" + fill("|`")},
		{"table rows", "|a|\n|-|\n" + fill("|-|\n")},
		{"front matter that nothing closes", "---\n" + fill("- a\n")},
		{"typed blocks", fill(":::note{#n}\n") + inside},
		{"classes on one block's opener", ":::note{" + fill(".x ") + "}\n"},
		{"named attributes on one block's opener", ":::note{" + grow(size, func(index int) string { return fmt.Sprintf(`a%d="b" `, index) }) + "}\n"},
		{"names written alone on one block's opener", ":::note{" + grow(size, func(index int) string { return fmt.Sprintf("a%d ", index) }) + "}\n"},
		{"one long id on a block's opener", ":::note{#" + fill("a") + "}\n"},
		{"backtick runs of growing width", grow(4*size, func(width int) string { return strings.Repeat("`", width) + " " })},
	} {
		t.Run(test.name, func(t *testing.T) {
			start := time.Now()
			codeRanges(test.body)
			if elapsed := time.Since(start); elapsed > 3*time.Second {
				t.Errorf("codeRanges() took %s on a %d-byte body; want one pass", elapsed, len(test.body))
			}
		})
	}
}
