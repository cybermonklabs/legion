package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"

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
					texts[arm], trees[arm] = s.engineEdits(one, 1, batch, c)
				case "engine, four instances":
					texts[arm], trees[arm] = s.engineEdits(four, 4, batch, c)
				case "engine, pieces":
					var why []string
					texts[arm], trees[arm], why = s.pieceEdits(one, batch, c)
					for _, reason := range why {
						if reason != "" {
							whole[reason]++
						}
					}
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
	fmt.Printf("ANSWERS %s: of %d edits, other than the Go copy: %v; changes with no piece: %v\n", name, count+warm, differ, whole)
}

func (s *subject) engineEdits(engine *mdengine.Engine, shares int, batch []change, c *clock) (string, []*pmdoc.Node) {
	requests := make([]request, shares)
	sizes := make([]int, shares)
	places := make([][]int, shares)
	order := make([]int, len(batch))
	for index := range order {
		order[index] = index
	}
	slices.SortFunc(order, func(a, b int) int { return len(s.text(batch[b].block)) - len(s.text(batch[a].block)) })
	for _, index := range order {
		least := 0
		for share := range sizes {
			if sizes[share] < sizes[least] {
				least = share
			}
		}
		ch := batch[index]
		text := s.text(ch.block)
		sizes[least] += len(text)
		requests[least].Op = "edit"
		requests[least].Parts = append(requests[least].Parts, part{Markdown: text, Opens: ch.block == 0, Find: ch.find, With: ch.with})
		places[least] = append(places[least], index)
	}
	written := make([]string, len(batch))
	blocks := make([]*pmdoc.Node, len(batch))
	c.part("engine", func() {
		var calls sync.WaitGroup
		for share, r := range requests {
			if len(r.Parts) == 0 {
				continue
			}
			calls.Go(func() {
				text, err := engine.Call(context.Background(), encode(r))
				check(err)
				got, err := decodeAnswer(text)
				check(err)
				for index, part := range got.Parts {
					if !part.Same {
						panic("the engine's text does not read back as its block")
					}
					written[places[share][index]] = part.Markdown
					blocks[places[share][index]] = blocksOf(part.Content)[0]
				}
			})
		}
		calls.Wait()
	})
	var markdown string
	c.part("splice", func() {
		var out strings.Builder
		out.Grow(len(s.rendered.Markdown) + 1024)
		at := 0
		for index, ch := range batch {
			out.WriteString(s.rendered.Markdown[at:s.tops[ch.block].from])
			out.WriteString(written[index])
			at = s.tops[ch.block].to
		}
		out.WriteString(s.rendered.Markdown[at:])
		markdown = out.String()
	})
	return markdown, blocks
}
