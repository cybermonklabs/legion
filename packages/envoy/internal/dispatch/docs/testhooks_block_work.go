//go:build testhooks

package docs

import (
	"encoding/json"
	"flag"
	"maps"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"
)

var recordsBlockWork = sync.OnceValue(func() bool {
	if flag.Lookup("test.v") == nil {
		return false
	}
	bench := flag.Lookup("test.bench")
	return bench == nil || bench.Value.String() == ""
})

type blockWorkRecorder struct {
	mu               sync.Mutex
	read             map[string]int
	copied           map[string]int
	rendered         []blockWorkRenderRow
	readBackRendered map[string]int
	whole            []blockWorkWholeRow
	streamed         []blockWorkPassRow
	loaded           []blockWorkLoadRow
}

type blockWorkRenderRow struct {
	Block string `json:"block"`
	Tag   string `json:"tag,omitempty"`
}

type blockWorkWholeRow struct {
	Site  string `json:"site"`
	Cause string `json:"cause,omitempty"`
}

type blockWorkPassRow struct {
	Site string `json:"site"`
}

type blockWorkLoadRow struct {
	Tag string `json:"tag"`
}

type blockWorkJSON struct {
	Read             map[string]int       `json:"read"`
	Copied           map[string]int       `json:"copied"`
	Rendered         []blockWorkRenderRow `json:"rendered"`
	ReadBackRendered map[string]int       `json:"read_back_rendered"`
	Whole            []blockWorkWholeRow  `json:"whole"`
	Streamed         []blockWorkPassRow   `json:"streamed"`
	Loaded           []blockWorkLoadRow   `json:"loaded"`
}

func (r *blockWorkRecorder) readBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read == nil {
		r.read = map[string]int{}
	}
	r.read[id]++
}

func (r *blockWorkRecorder) copiedBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.copied == nil {
		r.copied = map[string]int{}
	}
	r.copied[id]++
}

func (r *blockWorkRecorder) renderedBlock(id, tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rendered = append(r.rendered, blockWorkRenderRow{Block: id, Tag: tag})
}

func (r *blockWorkRecorder) renderedReadBack(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readBackRendered == nil {
		r.readBackRendered = map[string]int{}
	}
	r.readBackRendered[id]++
}

func (r *blockWorkRecorder) wholeDocument(site, cause string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.whole = append(r.whole, blockWorkWholeRow{Site: site, Cause: cause})
}

func (r *blockWorkRecorder) streamedPass(site string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamed = append(r.streamed, blockWorkPassRow{Site: site})
}

func (r *blockWorkRecorder) loadedState(tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loaded = append(r.loaded, blockWorkLoadRow{Tag: tag})
}

func (r *blockWorkRecorder) encode() []byte {
	var answer blockWorkJSON
	if r != nil {
		r.mu.Lock()
		answer = blockWorkJSON{
			Read: maps.Clone(r.read), Copied: maps.Clone(r.copied), Rendered: slices.Clone(r.rendered),
			ReadBackRendered: maps.Clone(r.readBackRendered), Whole: slices.Clone(r.whole),
			Streamed: slices.Clone(r.streamed), Loaded: slices.Clone(r.loaded),
		}
		r.mu.Unlock()
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		panic("encode document block work: " + err.Error())
	}
	return encoded
}

var blockWorkServices sync.Map

type blockWorkState struct {
	work atomic.Pointer[blockWorkRecorder]
}

func (s *Service) blockWorkStateOf() *blockWorkState {
	key := weak.Make(s)
	if held, ok := blockWorkServices.Load(key); ok {
		return held.(*blockWorkState)
	}
	state := &blockWorkState{}
	if held, loaded := blockWorkServices.LoadOrStore(key, state); loaded {
		return held.(*blockWorkState)
	}
	runtime.AddCleanup(s, func(key weak.Pointer[Service]) { blockWorkServices.Delete(key) }, key)
	return state
}

func (s *Service) blockWork() *blockWorkRecorder {
	if s == nil || !recordsBlockWork() {
		return nil
	}
	return s.blockWorkStateOf().work.Load()
}

func (s *Service) startBlockWork() {
	if s != nil && recordsBlockWork() {
		s.blockWorkStateOf().work.Store(&blockWorkRecorder{})
	}
}

// BlockWorkForTest returns the primitive work recorded for this service's latest edit.
func (s *Service) BlockWorkForTest() []byte { return s.blockWork().encode() }

type shadowMeasureCounts struct {
	prefixFolded  atomic.Uint64
	rebuildFailed atomic.Uint64
	released      atomic.Uint64
}

func (c *shadowMeasureCounts) took(cause string) {
	switch cause {
	case shadowCausePrefixFolded:
		c.prefixFolded.Add(1)
	case shadowCauseRebuildFailed:
		c.rebuildFailed.Add(1)
	case shadowCauseReleased:
		c.released.Add(1)
	}
}

// ShadowMeasureCausesForTest returns counts of classes stored as their rooms observed them.
func (s *Service) ShadowMeasureCausesForTest() []byte {
	counts := map[string]uint64{}
	for cause, count := range map[string]uint64{
		shadowCausePrefixFolded:  s.shadowMeasures.prefixFolded.Load(),
		shadowCauseRebuildFailed: s.shadowMeasures.rebuildFailed.Load(),
		shadowCauseReleased:      s.shadowMeasures.released.Load(),
	} {
		if count != 0 {
			counts[cause] = count
		}
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		panic(err)
	}
	return encoded
}
