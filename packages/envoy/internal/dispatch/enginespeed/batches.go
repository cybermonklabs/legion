package main

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func batchDocument(plan bool, size int) string {
	w := &writer{random: rand.New(rand.NewPCG(10564, 20)), plan: plan}
	var blocks []string
	for length := 0; length < size; {
		next := w.paragraph(2000 + w.random.IntN(13000))
		if len(blocks)%8 == 0 {
			next = "## " + w.words(4)
		}
		blocks = append(blocks, next)
		length += len(next) + 2
	}
	return strings.Join(blocks, "\n\n") + "\n"
}

func measureBatches(one, four *mdengine.Engine, plan bool, changes, around, count int) {
	s := newSubject(batchDocument(plan, around))
	random := rand.New(rand.NewPCG(10564, uint64(changes)))
	var long []int
	for index := range s.tops {
		if s.tree.Children[index].Type == "paragraph" {
			long = append(long, index)
		}
	}
	name := fmt.Sprintf("%s, %d changes", map[bool]string{false: "prose", true: "plan"}[plan], changes)
	fmt.Printf("DOCUMENT %s: bytes=%d blocks=%d paragraphs=%d\n", name, len(s.rendered.Markdown), len(s.tops), len(long))
	w := &writer{random: random}
	samples, differ, whole := map[string][]sample{}, map[string]int{}, map[string]int{}
	const warm = 5
	arms := []string{"engine, one instance", "go 1", "engine, four instances", "engine, pieces", "go 2"}
	for turn := range count + warm {
		picked := random.Perm(len(long))[:min(changes, len(long))]
		slices.Sort(picked)
		var batch []change
		for _, at := range picked {
			phrases := phrasesOf(s.text(long[at]))
			phrase := strings.TrimRight(phrases[random.IntN(len(phrases))], ".")
			batch = append(batch, change{block: long[at], find: phrase, with: phrase[:10] + w.word() + "s"})
		}
		texts := map[string]string{}
		trees := map[string][]*pmdoc.Node{}
		for index := range arms {
			arm := arms[(index+turn)%len(arms)]
			runtime.GC()
			took := timed(func(c *clock) {
				switch arm {
				case "engine, one instance":
					texts[arm], trees[arm], _ = s.blockEdits(one, 1, true, batch, c)
				case "engine, four instances":
					texts[arm], trees[arm], _ = s.blockEdits(four, 4, true, batch, c)
				case "engine, pieces":
					var pieces int
					texts[arm], trees[arm], pieces = s.blockEdits(one, 1, false, batch, c)
					whole["changes with no piece"] += len(batch) - pieces
				default:
					var next *pmdoc.Node
					texts[arm], next = s.goEdits(batch, c)
					for _, ch := range batch {
						trees[arm] = append(trees[arm], next.Children[ch.block])
					}
				}
			})
			if turn >= warm {
				samples[arm] = append(samples[arm], took)
			}
		}
		for _, arm := range arms {
			if texts[arm] != texts["go 1"] {
				differ[arm+": text"]++
			}
			for index, block := range trees[arm] {
				if !block.Equal(trees["go 1"][index]) {
					differ[arm+": tree"]++
				}
			}
		}
	}
	for _, arm := range arms {
		report(name, arm, samples[arm])
	}
	fmt.Printf("ANSWERS %s: of %d edits, other than the Go copy: %v; %v\n", name, count+warm, differ, whole)
}
