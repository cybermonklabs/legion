package main

import (
	"math/rand/v2"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func TestALastLineBreakChangesNothingButTheSecondReading(t *testing.T) {
	engine := newEngine(mdengine.Config{Instances: 1, Clock: true})
	defer engine.Close()
	w := &writer{random: rand.New(rand.NewPCG(10564, 4))}
	texts := []string{"one road\n", "```\none road\n", "```\n", "<div>\none road\n", "- one road\n- \n", "| a |\n| --- |\n| b |\n", "    one road\n"}
	for range 600 {
		texts = append(texts, w.mutate(w.block(0)+"\n\n"+w.block(0)+"\n"))
	}
	twice := map[bool]int{}
	for _, text := range texts {
		given, err := ask(engine, request{Op: "upload", Parts: []part{{Markdown: text, Whole: true}}})
		if err != nil {
			continue
		}
		c := newClock()
		got, want := (engineReader{engine}).readAll([]string{text}, c)[0], partOfAnswer(given.Parts[0])
		if difference := sameUpload(uploaded{blocks: want.blocks, texts: want.texts, err: want.err}, uploaded{blocks: got.blocks, texts: got.texts, err: got.err}); difference != "" {
			t.Errorf("%q: %s", text, difference)
		}
		for is, took := range map[bool]float64{true: given.Steps["read back"], false: c.parts["(in engine) read back"].Seconds()} {
			if took > 0 {
				twice[is]++
			}
		}
	}
	if twice[false] >= twice[true] {
		t.Errorf("%d texts were read twice, and %d with their last line break", twice[false], twice[true])
	}
}
