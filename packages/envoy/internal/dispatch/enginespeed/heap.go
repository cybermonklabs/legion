package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func fill(size int, next func(index int) string) string {
	var out strings.Builder
	for index := 0; out.Len() < size; index++ {
		out.WriteString(next(index))
	}
	return strings.TrimSpace(out.String())
}

// measureHeap says at which heap limit one instance reads, writes and reads back each kind of
// document of 1 MiB, how long it takes, and how large the request is that hands its largest block
// over.
func measureHeap() {
	const size = 1<<20 - 4096
	w := &writer{random: rand.New(rand.NewPCG(10564, 77)), plan: true}
	around := func(block string) string { text, _ := documentAround(block, size, w); return text }
	rows := func(cells string, count int) string { return strings.Repeat(cells+"\n", count) }
	documents := []struct{ name, text string }{
		{"plan, paragraphs of 1 KB", around(w.paragraph(1000))},
		{"plan, a paragraph of 640 KB", around(w.paragraph(640_000))},
		{"plan, one paragraph", w.paragraph(size)},
		{"bold words of one letter", fill(size, func(int) string { return "**a** b " })},
		{"links of one letter", fill(size, func(int) string { return "[a](b) c " })},
		{"code of one letter", fill(size, func(int) string { return "`a` b " })},
		{"a table of 1,000 rows", "| a | b | c |\n| --- | --- | --- |\n" + rows("| "+w.words(50)+" | "+w.words(50)+" | `"+w.words(50)+"` |", 1000)},
		{"a table of rows of one letter", "| a | b | c |\n| --- | --- | --- |\n" + rows("| a | b | c |", size/14)},
		{"items of one letter", fill(size, func(int) string { return "- a\n" })},
		{"paragraphs of one letter", fill(size, func(int) string { return "a\n\n" })},
		{"a code block", "```go\n" + fill(size-20, func(int) string { return w.words(8) + "\n" }) + "\n```"},
	}
	for _, d := range documents {
		for _, mib := range []uint64{64, 128, 256, 512} {
			engine := newEngine(mdengine.Config{Instances: 1, HeapLimit: mib << 20, RequestLimit: 1 << 30, CPULimit: 2 * time.Minute, Clock: true})
			began := time.Now()
			text, err := engine.Call(context.Background(), encodeRequest(request{Op: "upload", Parts: []part{{Markdown: d.text, Whole: true}}}))
			took := time.Since(began)
			if errors.Is(err, mdengine.ErrMemoryLimit) {
				fmt.Printf("HEAP %s: %d MiB is not enough, after %.1f s\n", d.name, mib, took.Seconds())
				engine.Close()
				continue
			}
			if err != nil {
				fmt.Printf("HEAP %s: %d MiB, after %.1f s: %v\n", d.name, mib, took.Seconds(), err)
				engine.Close()
				break
			}
			fmt.Printf("HEAP %s: %d MiB is enough: %.1f s, %d bytes of Markdown, %d bytes of answer\n", d.name, mib, took.Seconds(), len(d.text), len(text))
			got, err := decodeAnswer(text)
			check(err)
			largest := 0
			for _, block := range blocksOf(got.Parts[0].Content) {
				largest = max(largest, len(blockJSON(block)))
			}
			fmt.Printf("REQUEST %s: %d bytes for its largest block\n", d.name, largest+len(d.text))
			engine.Close()
			break
		}
	}
}
