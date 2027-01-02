package main

import (
	"encoding/json"
	"fmt"
	"html"
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var cutWord = regexp.MustCompile(`[A-Za-z0-9]+`)

// wordsOf are the words of a block that its Markdown must hold: those of its texts and of its HTML.
func wordsOf(block *pmdoc.Node) []string {
	words := cutWord.FindAllString(block.Text, -1)
	if own, ok := block.Attrs.Core.(pmdoc.HTMLAttrs); ok {
		words = append(words, cutWord.FindAllString(own.Value.Value(), -1)...)
	}
	for _, child := range block.Children {
		words = append(words, wordsOf(child)...)
	}
	return words
}

// wrongCut says what is wrong with the lines at which the engine cuts a written text into its blocks, or
// nothing.
func wrongCut(got writtenPart) string {
	blocks, lines := blocksOf(got.Content), strings.Split(got.Markdown, "\n")
	if len(got.Lines) != len(blocks) {
		return fmt.Sprintf("%d lines for %d blocks", len(got.Lines), len(blocks))
	}
	var texts []string
	for index, line := range got.Lines {
		end := len(lines)
		if index+1 < len(blocks) {
			end = got.Lines[index+1]
		}
		if line < 0 || line >= end || end > len(lines) {
			return fmt.Sprintf("block %d has the lines from %d to %d of %d", index, line, end, len(lines))
		}
		if index > 0 && lines[line-1] != "" {
			return fmt.Sprintf("no blank line stands before block %d", index)
		}
		text, words := strings.TrimRight(strings.Join(lines[line:end], "\n"), "\n"), wordsOf(blocks[index])
		if strings.HasPrefix(text, "\n") {
			return fmt.Sprintf("the text of block %d begins with a blank line", index)
		}
		if len(words) > 0 {
			reads := text + "\n" + html.UnescapeString(text)
			if !strings.Contains(reads, words[0]) || !strings.Contains(reads, words[len(words)-1]) {
				return fmt.Sprintf("the text of block %d, a %s, lacks its words", index, blocks[index].Type)
			}
		}
		texts = append(texts, text)
	}
	if joined := strings.ReplaceAll(strings.Join(texts, ""), "\n", ""); joined != strings.ReplaceAll(got.Markdown, "\n", "") {
		return "the texts of the blocks do not join to the whole"
	}
	return ""
}

// compareCuts holds the texts of the blocks against the Markdown they are cut from, and what the engine
// makes of a text with carriage returns against what it makes of the same text with line feeds.
func compareCuts(engine *mdengine.Engine, testdata string, count int, seed uint64, show int) {
	type kind struct {
		name  string
		texts []string
	}
	var fixtures []struct {
		Markdown string `json:"markdown"`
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
	tested, endings, generated := kind{name: "the texts of fixtures.json and splices.json"}, kind{name: fmt.Sprintf("the %d endings", len(lastBlocks))}, kind{name: "generated texts"}
	for _, one := range fixtures {
		tested.texts = append(tested.texts, one.Markdown)
	}
	for _, one := range splices.Cases {
		tested.texts = append(tested.texts, one.Markdown)
	}
	for _, last := range lastBlocks {
		endings.texts = append(endings.texts, last, last+"\n", "rain\n\n"+last+"\n", "rain\n\n"+last+"\n\nroad\n", ":::requirement{#a}\n"+last+"\n:::\n\nroad\n")
	}
	w := &writer{random: rand.New(rand.NewPCG(seed, 11))}
	for index := range count {
		var blocks []string
		for range 2 + w.random.IntN(9) {
			blocks = append(blocks, w.block(0))
		}
		text := strings.Join(blocks, "\n\n") + "\n"
		if index%2 == 0 {
			text = w.mutate(text)
		}
		generated.texts = append(generated.texts, text, w.withLastBlock(text, index%len(lastBlocks)))
	}
	forms := []struct {
		name string
		of   func(string) string
	}{
		{"as it stands", strings.Clone},
		{"with line feeds", lineending.ToLF},
		{"with carriage returns", func(text string) string { return strings.ReplaceAll(lineending.ToLF(text), "\n", "\r") }},
		{"with both", func(text string) string { return strings.ReplaceAll(lineending.ToLF(text), "\n", "\r\n") }},
	}
	for _, k := range []kind{tested, endings, generated} {
		for _, form := range forms {
			blocks, wrong, other, refused := 0, 0, 0, 0
			for _, text := range k.texts {
				given := form.of(text)
				read := func(text string) (writtenPart, error) {
					got, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Whole: true}}})
					if err != nil {
						return writtenPart{}, err
					}
					return got.Parts[0], nil
				}
				got, err := read(given)
				if err != nil {
					refused++
					continue
				}
				blocks += len(got.Content)
				if problem := wrongCut(got); problem != "" {
					wrong++
					if wrong <= show {
						fmt.Printf("DIFFERS the cut: %s\n--- given\n%q\n--- written\n%q\n--- lines\n%v\n", problem, given, got.Markdown, got.Lines)
					}
				}
				plainly, err := read(lineending.ToLF(text))
				if err != nil || withoutIDs(plainly.Markdown) != withoutIDs(got.Markdown) || !slices.Equal(plainly.Lines, got.Lines) || !sameBlocks(blocksOf(plainly.Content), blocksOf(got.Content)) {
					other++
					if other <= show {
						fmt.Printf("DIFFERS from the text with line feeds\n--- given\n%q\n--- written\n%q\n--- with line feeds\n%q\n", given, got.Markdown, plainly.Markdown)
					}
				}
			}
			fmt.Printf("CUTS %s, %s: texts %d, blocks %d, refused %d, cut wrongly %d, other than with line feeds %d\n", k.name, form.name, len(k.texts), blocks, refused, wrong, other)
		}
	}
}

func sameBlocks(a, b []*pmdoc.Node) bool {
	return slices.EqualFunc(a, b, func(a, b *pmdoc.Node) bool { return a.Equal(b) })
}
