package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

func TestAnUploadIntoATextThatTheEngineWritesOtherwiseReadsTheWholeBlock(t *testing.T) {
	engine := newEngine(mdengine.Config{Instances: 1})
	defer engine.Close()
	r := engineReader{engine}
	words := make([]string, 900)
	for at := range words {
		words[at] = fmt.Sprintf("word%d", at)
	}
	for tag, cut := range map[string]int{"<beta 1c d>": 0, `\<beta 1c d>`: 1} {
		text := strings.Join(words, " ") + " " + tag + " end"
		s := subjectFrom(r.read(text, newClock()).blocks, []string{text})
		next := strings.Replace(s.rendered.Markdown, "1c", "c", 1)
		got := s.uploadParts(r, next, largeNeighbour, "", newClock())
		if got.cut != cut {
			t.Errorf("%s: %d blocks were cut, want %d", tag, got.cut, cut)
		}
		if difference := sameUpload(s.uploadWhole(r, next, newClock()), got); difference != "" {
			t.Errorf("%s: %s", tag, difference)
		}
	}
}
