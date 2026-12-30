//go:build testhooks

package pmdoc

import (
	"bytes"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
)

type renderActivity struct {
	whole, blocks, parses int
}

var renderActivityScopes atomic.Int64
var renderActivityCounts sync.Map

// RenderActivityForTest counts only the rendering and parsing performed by run's goroutine.
func RenderActivityForTest(run func()) (wholeRenders, blockRenders, parses int) {
	count := &renderActivity{}
	id := renderActivityGoroutine()
	previous, held := renderActivityCounts.Load(id)
	renderActivityCounts.Store(id, count)
	renderActivityScopes.Add(1)
	defer func() {
		renderActivityScopes.Add(-1)
		if held {
			renderActivityCounts.Store(id, previous)
		} else {
			renderActivityCounts.Delete(id)
		}
	}()
	run()
	return count.whole, count.blocks, count.parses
}

func observeWholeRender() {
	if count := currentRenderActivity(); count != nil {
		count.whole++
	}
}

func observeBlockRender() {
	if count := currentRenderActivity(); count != nil {
		count.blocks++
	}
}

func observeParse() {
	if count := currentRenderActivity(); count != nil {
		count.parses++
	}
}

func currentRenderActivity() *renderActivity {
	if renderActivityScopes.Load() == 0 {
		return nil
	}
	count, held := renderActivityCounts.Load(renderActivityGoroutine())
	if !held {
		return nil
	}
	return count.(*renderActivity)
}

func renderActivityGoroutine() uint64 {
	var buffer [64]byte
	fields := bytes.Fields(buffer[:runtime.Stack(buffer[:], false)])
	if len(fields) < 2 {
		panic("the runtime stack has no goroutine identity")
	}
	id, err := strconv.ParseUint(string(fields[1]), 10, 64)
	if err != nil {
		panic(err)
	}
	return id
}
