package text

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDropFencesTakesOutTheBlocksItIsToldTo(t *testing.T) {
	type block struct{ info, body string }
	var given []block
	drawOnly := func(info, body string) bool {
		given = append(given, block{info, body})
		return info == "draw"
	}
	const answer = "DEMO's issues, grouped by status:\n\n```draw\n{\"kind\":\"chart\"}\n```\n\nThe query:\n\n  ~~~~ sql\nselect 1;\n~~~~\n"
	got := DropFences(answer, drawOnly)
	for _, retained := range []string{"DEMO's issues, grouped by status:\n\n", "\nThe query:\n\n  ~~~~ sql\nselect 1;\n~~~~\n"} {
		if strings.Count(got, retained) != 1 {
			t.Errorf("DropFences lost or repeated %q: %q", retained, got)
		}
	}
	if strings.Contains(got, "```") || strings.Contains(got, `{"kind":"chart"}`) {
		t.Errorf("DropFences retained the drawn block: %q", got)
	}
	if want := []block{{"draw", "{\"kind\":\"chart\"}\n"}, {"sql", "select 1;\n"}}; !reflect.DeepEqual(given, want) {
		t.Errorf("drop was given the blocks %q, want %q", given, want)
	}
	for _, row := range []struct{ answer, want string }{
		{"```draw\n{}\n```\nAfter.", "After."},
		{"~~~draw\n{}", ""},
		{"Here it is:\n```draw\n{}", "Here it is:\n<!-- -->\n"},
		{"> ```draw\n> {}\n> ```\nAfter.", "> <!-- -->\nAfter."},
		{"```draw\n{}\n```\n---\n> ~~~sql\n> select DEMO-3\n> ~~~", "\n---\n> ~~~sql\n> select DEMO-3\n> ~~~"},
		{"\ufeff```draw\n{}\n```\nAfter.", "\ufeffAfter."},
	} {
		if got := DropFences(row.answer, drawOnly); got != row.want {
			t.Errorf("DropFences(%q) = %q, want %q", row.answer, got, row.want)
		}
	}
	for _, answer := range []string{
		"Open work:\n\n1. By status:\n   ```draw\n   {\"kind\":\"chart\"}\n\nDEMO-4 is the oldest.\n\nAsk Ana first.",
		"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
		"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n- DEMO-4 is the oldest.",
		"> By status:\n> ```draw\n> {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
		"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n  ```\n  DEMO-4 is the oldest.",
		"By status:\n\n- ```draw\n  {\"kind\":\"chart\"}\n  ```\n- DEMO-4 is the oldest.",
		"By status:\n\n10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    DEMO-4 is the oldest.\n11. Ask Ana first.",
		"-   ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n    DEMO-4 is the oldest.\n\n    Ask Ana first.",
		"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n        make test\n\n    DEMO-4 is the oldest.",
		"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    ```draw\n    {\"kind\":\"metric\"}\n    ```\n    DEMO-4 is the oldest.",
		"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n  ```\n- DEMO-4 is the oldest.",
		"- 10. ```draw\n      {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
		"- > ```draw\n  > {\"kind\":\"chart\"}\n  > ```\n  > DEMO-4 is the oldest.",
		"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n> ```draw\n> {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
		"> ```sh\n> make test\n```draw\n{\"kind\":\"chart\"}\n```\n> DEMO-4 is the oldest.",
	} {
		got := DropFences(answer, drawOnly)
		if strings.Contains(got, "draw") || strings.Contains(got, `{"kind":`) {
			t.Errorf("DropFences retained a drawn block: %q", got)
		}
		ranges := CodeRanges(got)
		for _, prose := range []string{"DEMO-4 is the oldest.", "Ask Ana first."} {
			if !strings.Contains(answer, prose) {
				continue
			}
			if at := strings.Index(got, prose); at < 0 || strings.Count(got, prose) != 1 || InCode(ranges, at) {
				t.Errorf("DropFences lost, repeated or made code of %q: %q", prose, got)
			}
		}
		if strings.Contains(answer, "make test") {
			if at := strings.Index(got, "make test"); at < 0 || !InCode(ranges, at) {
				t.Errorf("DropFences lost the command's code meaning: %q", got)
			}
		}
	}
	const kept = "Run it:\n\n```sh\nmake test\n```\nand `draw` it."
	if got := DropFences(kept, drawOnly); got != kept {
		t.Errorf("DropFences(%q) = %q, want it as it came", kept, got)
	}
}

func TestDropFencesPreservesProseAndCode(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, answer string
		prose, code  []string
		infos, kept  []string
		rules        int
	}{
		{
			name:   "an indented block does not join the one before a removed quote",
			answer: "    ```draw\n   > ```sql\n    > - ```draw\n> ~~~draw\n\n    10. ```sql\n   10. ```sql\n      - > {}\n    -   wix",
			prose:  []string{"wix"},
			code:   []string{"    ```draw", "   > ```sql", "    > - ```draw", "    10. ```sql"},
			infos:  []string{"sql", "draw"},
			kept:   []string{"sql"},
		},
		{
			name:   "a nested item moves up after two removed blocks",
			answer: "- ```draw\n  {\"kind\":\"chart\"}\n  ```\n    - ```draw\n      {\"kind\":\"chart\"}\n    Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			infos:  []string{"draw", "draw"},
		},
		{
			name:   "an ordered list after a closed quote can start at ten",
			answer: "Intro\n> ~~~draw\n> {}\n> ~~~\n10. Item\n\n    Keep this sentence.",
			prose:  []string{"Intro", "Item", "Keep this sentence."},
			infos:  []string{"draw"},
		},
		{
			name:   "an ordered list after a closed block can start at two",
			answer: "Intro\n```draw\n{}\n```\n2. Item\n\n   Keep this sentence.",
			prose:  []string{"Intro", "Item", "Keep this sentence."},
			infos:  []string{"draw"},
		},
		{
			name:   "a removed sibling does not extend an unclosed SQL fence",
			answer: "- ```sql\n  SELECT kept;\n-   ```draw\n  Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			code:   []string{"SELECT kept;"},
			infos:  []string{"sql", "draw"},
			kept:   []string{"sql"},
		},
		{
			name:   "a command after a removed list head stays code",
			answer: "10. ```draw\n    {}\n    ```\n\n        make test\n\n    Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			code:   []string{"make test"},
			infos:  []string{"draw"},
		},
		{
			name:   "a wide list head keeps the command and later paragraph",
			answer: "-   ```draw\n    {}\n    ```\n\n        make test\n\n    Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			code:   []string{"make test"},
			infos:  []string{"draw"},
		},
		{
			name:   "a nondrawn fence at a removed list head stays fenced",
			answer: "- ```draw\n  {}\n  ```\n  ~~~sql\n  SELECT kept;\n  ~~~\n  Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			code:   []string{"SELECT kept;"},
			infos:  []string{"draw", "sql"},
			kept:   []string{"sql"},
		},
		{
			name:   "a byte order mark before nested markers keeps later prose",
			answer: "\ufeff- > ```draw\n  > {}\n  > ```\n  > Keep this sentence.",
			prose:  []string{"Keep this sentence."},
			infos:  []string{"draw"},
		},
		{
			name:   "thematic breaks do not hide a drawn block or later prose",
			answer: "---\nSummary: three issues.\n\n```draw\n{}\n```\n\n---\n\nKeep this sentence.",
			prose:  []string{"Summary: three issues.", "Keep this sentence."},
			infos:  []string{"draw"},
			rules:  2,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var infos []string
			got := DropFences(c.answer, func(info, _ string) bool {
				infos = append(infos, info)
				return info == "draw"
			})
			if !slices.Equal(infos, c.infos) {
				t.Errorf("visited fences %q, want %q", infos, c.infos)
			}
			var kept []string
			DropFences(got, func(info, _ string) bool {
				kept = append(kept, info)
				return false
			})
			if !slices.Equal(kept, c.kept) {
				t.Errorf("remaining fences %q, want %q: %q", kept, c.kept, got)
			}
			ranges := CodeRanges(got)
			for _, group := range []struct {
				words []string
				code  bool
			}{{c.prose, false}, {c.code, true}} {
				for _, words := range group.words {
					at := strings.Index(got, words)
					if at < 0 {
						t.Errorf("lost %q from %q: %q", words, c.answer, got)
					} else if code := InCode(ranges, at); code != group.code {
						t.Errorf("%q is code: %t, want %t, after removing fences: %q", words, code, group.code, got)
					}
				}
			}
			if strings.HasPrefix(c.answer, ByteOrderMark) && !strings.HasPrefix(got, ByteOrderMark) {
				t.Errorf("lost the byte order mark: %q", got)
			}
			if c.rules > 0 && (strings.Count(got, "---") != c.rules || frontMatterOf(got) != 0) {
				t.Errorf("want %d thematic breaks and no front matter: %q", c.rules, got)
			}
		})
	}
}

func TestDropFencesPassesOnlyContainerFreeBodies(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, answer, body string
	}{
		{"unquoted greater-than text", "```json\n> {\"kind\":\"chart\"}\n```\n", "> {\"kind\":\"chart\"}\n"},
		{"a quote", "> ```json\n> {\"kind\":\"chart\"}\n> ```\n", "{\"kind\":\"chart\"}\n"},
		{"a quote in a list in a quote", "> 10. > ```json\n>     > {\"kind\":\"chart\"}\n>     > ```\n", "{\"kind\":\"chart\"}\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			calls := 0
			got := DropFences(c.answer, func(info, body string) bool {
				calls++
				if info != "json" || body != c.body {
					t.Errorf("predicate received %q, %q, want %q, %q", info, body, "json", c.body)
				}
				return false
			})
			if got != c.answer || calls != 1 {
				t.Errorf("DropFences = %q with %d calls, want the original answer and one call", got, calls)
			}
		})
	}
}

func TestDropFencesVisitsOriginalFencesOnce(t *testing.T) {
	t.Parallel()
	const repeats = 128
	answer := strings.Repeat("- > ~~~draw\n  ~~~draw\n", repeats)
	calls := 0
	got := DropFences(answer, func(info, _ string) bool {
		calls++
		if info != "draw" {
			t.Errorf("predicate received info %q, want draw", info)
		}
		return true
	})
	if strings.Contains(got, "draw") || strings.Contains(got, "~~~") || calls != 2*repeats {
		t.Errorf("DropFences left %q after %d calls, want no drawn fences and %d calls", got, calls, 2*repeats)
	}
	if bound := len(answer) + 8*calls + 1; len(got) > bound {
		t.Errorf("DropFences emitted %d bytes, bound %d", len(got), bound)
	}
}

func TestDropFencesPreservesOriginalSourceBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer string
		retained     []string
		code         []string
		prose        []string
	}{
		{
			name:     "literal indented quote marker",
			answer:   "- ~~~draw\n  ~~~\n      >\n      x\n",
			retained: []string{"      >\n      x\n"},
			code:     []string{"      >\n", "      x\n"},
		},
		{
			name:     "implicit quote close before SQL",
			answer:   "-   > ~~~draw\n    > {}\n      ~~~sql\n    SELECT 1;\n    ~~~\n    Keep\n",
			retained: []string{"      ~~~sql\n    SELECT 1;\n    ~~~\n    Keep\n"},
			code:     []string{"SELECT 1;"},
			prose:    []string{"Keep"},
		},
		{
			name:     "nested ordered list after paragraph",
			answer:   "Intro\n- ~~~draw\n  ~~~\n  10. Item\n\n      Keep\n",
			retained: []string{"Intro\n", "  10. Item\n\n      Keep\n"},
			prose:    []string{"Intro", "Item", "Keep"},
		},
		{
			name:     "residual tab after list markers",
			answer:   "123. >\t~~~draw\n     > {}\n     > ~~~\n     > Keep\n",
			retained: []string{"     > Keep\n"},
			prose:    []string{"Keep"},
		},
		{
			name:     "unused tab after new quote marker",
			answer:   "> \t~~~draw\n> {}\n> ~~~\n> Keep\n",
			retained: []string{"> Keep\n"},
			prose:    []string{"Keep"},
		},
		{
			name:     "unused tab after matched list",
			answer:   "- Before\n  \t~~~draw\n  {}\n  ~~~\n  Keep\n",
			retained: []string{"- Before\n", "  Keep\n"},
			prose:    []string{"Before", "Keep"},
		},
		{
			name:     "partly consumed tab in matched list",
			answer:   "- Before\n\t~~~draw\n  {}\n  ~~~\n  Keep\n",
			retained: []string{"- Before\n", "  Keep\n"},
			prose:    []string{"Before", "Keep"},
		},
		{
			name:     "CRLF and final unterminated prose",
			answer:   "> ~~~draw\r\n> {}\r\n> ~~~\r\n> Kept \tbytes",
			retained: []string{"> Kept \tbytes"},
			prose:    []string{"Kept"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			got := DropFences(row.answer, func(info, _ string) bool {
				calls++
				return info == "draw"
			})
			wantCalls := 1
			if row.name == "implicit quote close before SQL" {
				wantCalls++
			}
			if calls != wantCalls {
				t.Errorf("predicate calls = %d, want %d", calls, wantCalls)
			}
			if strings.Contains(got, "~~~draw") || strings.Contains(got, "{}") {
				t.Errorf("drawn source reappeared: %q", got)
			}
			previous := -1
			for _, retained := range row.retained {
				at := strings.Index(got, retained)
				if at < 0 || strings.Count(got, retained) != 1 || at <= previous {
					t.Errorf("retained bytes changed, repeated or reordered: %q in %q", retained, got)
				}
				previous = at
			}
			ranges := CodeRanges(got)
			for _, group := range []struct {
				words []string
				code  bool
			}{{row.code, true}, {row.prose, false}} {
				for _, words := range group.words {
					if at := strings.Index(got, words); at < 0 || InCode(ranges, at) != group.code {
						t.Errorf("%q must remain code=%t: %q", words, group.code, got)
					}
				}
			}
			if len(got) > len(row.answer)+8*calls+1 {
				t.Errorf("output exceeds the bounded cut: %d input, %d output, %d fences", len(row.answer), len(got), calls)
			}
		})
	}
}

func frontMatterOf(markdown string) int {
	unmarked, _ := WithoutLeadingMark(markdown)
	past, _ := FrontMatterEnd(unmarked)
	return past
}

func TestDropFencesDoesNotExposeFrontMatter(t *testing.T) {
	t.Parallel()
	for _, mark := range []string{"", ByteOrderMark} {
		answer := mark + "~~~draw\n{}\n~~~\n---\nKept\n---\n"
		got := DropFences(answer, func(info, _ string) bool { return info == "draw" })
		if want := mark + "\n---\nKept\n---\n"; got != want {
			t.Errorf("DropFences = %q, want %q", got, want)
		}
		if frontMatterOf(got) != 0 || InCode(CodeRanges(got), strings.Index(got, "Kept")) {
			t.Errorf("retained prose became front matter or code: %q", got)
		}
	}
}
