package main

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func TestWhatStandsForANeighbourEndsAnOpenBlockAsTheNeighbourDoes(t *testing.T) {
	engine := newEngine(mdengine.Config{Instances: 1, Clock: true})
	defer engine.Close()
	r := engineReader{engine}
	w := &writer{random: rand.New(rand.NewPCG(10564, 5))}
	opens := []string{
		"```go\nseven\n```", "- and\n  ```go\n  seven\n  ```", "- ```\n  seven\n  ```", "1. one\n   ```\n   seven\n   ```", "- a\n  - b\n    ```\n    seven\n    ```",
		"> ```\n> seven\n> ```", "> - a\n>   ```\n>   seven\n>   ```", "$$\nx\n$$", "- $$\n  x\n  $$", "<div>\none\n</div>", "- <!-- one\n  -->", "- one\n\n      seven\n  ```\n  a\n  ```",
	}
	for range 40 {
		opens = append(opens, w.block(0))
	}
	beside := []string{
		"rain", "> rain", "> - rain\n> - road", "> ```\n> rain\n> ```", "# rain", "| a |\n| --- |\n| b |", "```\nrain\n```", ":::requirement{#a}\nrain\n:::", ":::requirement{#a}\n- rain\n:::", "---",
		"- rain\n- road", "* rain", "1. rain\n2. road", "- [ ] rain", "<div>rain</div>", "<!-- rain -->", "[^one]: rain", "**rain**", "$$\nx\n$$",
	}
	inBlock := func(text string) string { return ":::requirement{#b}\n" + text + "\n:::" }
	compared := 0
	blanks := newSubjectOf(r, "- and\n  ```go\n  seven\n\n  - patient\n  ```\n\n> rain\n")
	opened := "- and\n  ```go\n  seven\n\n  - patient\n\n\n> rain\n"
	if difference := sameUpload(blanks.uploadWhole(r, opened, newClock()), blanks.uploadParts(r, opened, standsFrom, "", newClock())); difference != "" {
		t.Errorf("an open code block before a quotation: %s", difference)
	}
	for _, block := range opens {
		for _, other := range beside {
			for _, around := range []func(string) string{strings.Clone, inBlock} {
				if around("") != "" && strings.Contains(block+other, ":::") {
					continue
				}
				for _, blank := range []string{"\n\n", "\n\n\n\n"} {
					s := newSubjectOf(r, around(block+"\n\n"+other)+"\n")
					if s == nil {
						continue
					}
					last := strings.LastIndexByte(block, '\n')
					next := strings.Replace(s.rendered.Markdown, block+"\n\n"+other, block[:max(last, 1)]+blank+other, 1)
					if next == s.rendered.Markdown {
						continue
					}
					compared++
					whole, parts := s.uploadWhole(r, next, newClock()), s.uploadParts(r, next, standsFrom, "", newClock())
					if difference := sameUpload(whole, parts); difference != "" && difference != otherSpelling {
						t.Errorf("%q becomes %q: %s", s.rendered.Markdown, next, difference)
					}
				}
			}
		}
	}
	if compared < 1000 {
		t.Errorf("only %d uploads", compared)
	}
}
