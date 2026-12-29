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
	if got, want := DropFences(answer, drawOnly), "DEMO's issues, grouped by status:\n\n\nThe query:\n\n  ~~~~ sql\nselect 1;\n~~~~\n"; got != want {
		t.Errorf("DropFences(%q)\n= %q\nwant %q", answer, got, want)
	}
	if want := []block{{"draw", "{\"kind\":\"chart\"}\n"}, {"sql", "select 1;\n"}}; !reflect.DeepEqual(given, want) {
		t.Errorf("drop was given the blocks %q, want %q", given, want)
	}
	const unclosed = "Here it is:\n```draw\n{\"kind\":\"metric\"}"
	if got, want := DropFences(unclosed, drawOnly), "Here it is:\n"; got != want {
		t.Errorf("DropFences(%q) = %q, want %q", unclosed, got, want)
	}
	for _, c := range []struct{ name, answer, want string }{
		{
			"left open in a list item, a paragraph after the list",
			"Open work:\n\n1. By status:\n   ```draw\n   {\"kind\":\"chart\"}\n\nDEMO-4 is the oldest.\n\nAsk Ana first.",
			"Open work:\n\n1. By status:\n\nDEMO-4 is the oldest.\n\nAsk Ana first.",
		},
		{
			"left open in a list item, a line right under it",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
			"- By status:\n\nDEMO-4 is the oldest.",
		},
		{
			"left open in the first of two items",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n- DEMO-4 is the oldest.",
			"- By status:\n- DEMO-4 is the oldest.",
		},
		{
			"left open in a quote",
			"> By status:\n> ```draw\n> {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
			"> By status:\n>\nDEMO-4 is the oldest.",
		},
		{
			"closed in a list item",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n  ```\n  DEMO-4 is the oldest.",
			"- By status:\n\n  DEMO-4 is the oldest.",
		},
		{
			"the whole of a list item",
			"By status:\n\n- ```draw\n  {\"kind\":\"chart\"}\n  ```\n- DEMO-4 is the oldest.",
			"By status:\n\n- DEMO-4 is the oldest.",
		},
		{
			"at the head of a list item that goes on",
			"By status:\n\n10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    DEMO-4 is the oldest.\n11. Ask Ana first.",
			"By status:\n\n10. DEMO-4 is the oldest.\n11. Ask Ana first.",
		},
		{
			"at the head of a wide list item, a paragraph later",
			"-   ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n    DEMO-4 is the oldest.\n\n    Ask Ana first.",
			"-   DEMO-4 is the oldest.\n\n    Ask Ana first.",
		},
		{
			"at the head of a list item, a command after it",
			"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n        make test\n\n    DEMO-4 is the oldest.",
			"10.\n        make test\n\n    DEMO-4 is the oldest.",
		},
		{
			"two at the head of a list item that goes on",
			"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    ```draw\n    {\"kind\":\"metric\"}\n    ```\n    DEMO-4 is the oldest.",
			"10. DEMO-4 is the oldest.",
		},
		{
			"two that are the whole of a list item",
			"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n  ```\n- DEMO-4 is the oldest.",
			"- DEMO-4 is the oldest.",
		},
		{
			"left open in an item of an item that goes on",
			"- 10. ```draw\n      {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
			"- DEMO-4 is the oldest.",
		},
		{
			"at the head of a quote in a list item",
			"- > ```draw\n  > {\"kind\":\"chart\"}\n  > ```\n  > DEMO-4 is the oldest.",
			"- > DEMO-4 is the oldest.",
		},
		{
			"two at the head of a list item, the second left open, and one in a quote after it",
			"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n> ```draw\n> {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
			"  DEMO-4 is the oldest.",
		},
		{
			"between a quote whose command is left open and a quote",
			"> ```sh\n> make test\n```draw\n{\"kind\":\"chart\"}\n```\n> DEMO-4 is the oldest.",
			"> ```sh\n> make test\n\n> DEMO-4 is the oldest.",
		},
	} {
		if got := DropFences(c.answer, drawOnly); got != c.want {
			t.Errorf("%s: DropFences(%q)\n= %q\nwant %q", c.name, c.answer, got, c.want)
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
			if c.rules > 0 && (strings.Count(got, "---") != c.rules || FrontMatterEnd(got) != 0) {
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
	calls := 0
	got := DropFences(strings.Repeat("- > ~~~draw\n  ~~~draw\n", repeats), func(info, _ string) bool {
		calls++
		if info != "draw" {
			t.Errorf("predicate received info %q, want draw", info)
		}
		return true
	})
	if got != "" || calls != 2*repeats {
		t.Errorf("DropFences left %q after %d calls, want no text and %d calls", got, calls, 2*repeats)
	}
}
