package main

import (
	"context"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// warmUp makes uploads and edits of a generated document, in turns in every instance, because V8
// compiles a function well only after it has run many times.
func warmUp(engine *mdengine.Engine, instances, calls int) {
	check(engine.Warm(context.Background()))
	if calls == 0 {
		return
	}
	began := time.Now()
	defer func() {
		tell("WARM", field{"instances", instances}, field{"calls", calls}, field{"ms", ms(time.Since(began))})
	}()
	w := &writer{random: rand.New(rand.NewPCG(10564, 50)), plan: true}
	markdown, _ := documentAround(w.paragraph(1000), 30<<10, w)
	s := newSubject(markdown)
	kinds := &writer{random: rand.New(rand.NewPCG(10564, 51))}
	for range calls {
		for range instances {
			smallUpload(engine, w, s)
		}
		rich := kinds.richBlock()
		for range instances {
			_, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: rich, Footnotes: []string{"note"}}}})
			check(err)
		}
		block := w.random.IntN(len(s.tops))
		for range instances {
			smallEdit(engine, w, s, block)
		}
	}
}

func smallUpload(engine *mdengine.Engine, w *writer, s *subject) sample {
	block := w.random.IntN(len(s.tops))
	next, _ := w.rewritten(s.text(block))
	return timed(func(c *clock) {
		check(s.uploadParts(engineReader{engine}, s.withText(block, next), largeNeighbour, "", c).err)
	})
}

func smallEdit(engine *mdengine.Engine, w *writer, s *subject, block int) sample {
	start, size := w.textblockIn(s.tree.Children[block])
	at := start + w.random.IntN(size+1)
	return timed(func(c *clock) {
		_, err := changeBlock(engine, "edit blocks", s.tree.Children[block], s.text(block), changedBlock{Changes: []oneChange{{at, at, w.words(2)}}}, c)
		check(err)
	})
}

// measureFirstCalls shows how the first calls of one new instance get faster.
func measureFirstCalls(heap uint64, count int) {
	for _, kind := range []string{"upload", "edit"} {
		engine := newEngine(mdengine.Config{Instances: 1, HeapLimit: heap, Clock: true})
		w := &writer{random: rand.New(rand.NewPCG(10564, 52)), plan: true}
		markdown, _ := documentAround(w.paragraph(1000), 30<<10, w)
		s := newSubject(markdown)
		check(engine.Warm(context.Background()))
		began := time.Now()
		var walls []time.Duration
		for range count {
			runtime.GC()
			if kind == "upload" {
				walls = append(walls, smallUpload(engine, w, s).wall)
			} else {
				walls = append(walls, smallEdit(engine, w, s, w.random.IntN(len(s.tops))).wall)
			}
		}
		took := time.Since(began)
		for from, to := 0, 1; from < len(walls); from, to = to, to*2 {
			some := slices.Clone(walls[from:min(to, len(walls))])
			slices.Sort(some)
			fmt.Printf("CALLS %s %d to %d: p50 %.2f, max %.2f ms\n", kind, from+1, from+len(some), ms(percentile(some, 50)), ms(percentile(some, 100)))
		}
		fmt.Printf("CALLS %s: %d calls in %.1f s\n", kind, count, took.Seconds())
		engine.Close()
	}
}
