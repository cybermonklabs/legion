package doctext

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type goDisplay struct{}

// GoDisplay is the server's Go code.
func GoDisplay() DisplayCodec { return goDisplay{} }

func (goDisplay) Writer() int { return pmdoc.RendererVersion }

// Trees builds several texts at one time. A text that a new schema overtakes has no tree: its caller
// reads under pmdoc.UnderOneSchema, and so asks again.
func (goDisplay) Trees(_ context.Context, texts []DisplayText) ([]json.RawMessage, error) {
	schema := pmdoc.ServedSchema()
	trees := make([]json.RawMessage, len(texts))
	buildEach(len(texts), func(index int) {
		text := texts[index]
		trees[index] = pmdoc.DisplayJSONUnder(schema, pmdoc.TextSum(text.Markdown), text.Markdown, text.Mode)
	})
	return trees, nil
}

func buildEach(count int, build func(index int)) {
	workers := min(runtime.GOMAXPROCS(0), count)
	if workers < 2 {
		for index := range count {
			build(index)
		}
		return
	}
	var building sync.WaitGroup
	next := make(chan int)
	for range workers {
		building.Go(func() {
			for index := range next {
				build(index)
			}
		})
	}
	for index := range count {
		next <- index
	}
	close(next)
	building.Wait()
}
