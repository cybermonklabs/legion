package envoyload

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"slices"
	"sync"
	"time"
)

type judgeCache struct {
	kept *sync.Map
	full bool
	// What was read of an object whose stored bytes differ is not what the cache holds of it.
	without []byte
}

func newJudgeCache() *judgeCache { return &judgeCache{kept: &sync.Map{}} }

func (c *judgeCache) withoutObject(name string) *judgeCache {
	return &judgeCache{kept: c.kept, full: true, without: inputOf(name)}
}

type cacheKey struct {
	what string
	hash uint64
	size int
}

var cacheSeed = maphash.MakeSeed()

func cached[T any](c *judgeCache, what string, input []byte, work func() T) T {
	if c == nil || len(c.without) > 0 && bytes.Contains(input, c.without[1:len(c.without)-1]) {
		return work()
	}
	key := cacheKey{what, maphash.Bytes(cacheSeed, input), len(input)}
	if kept, found := c.kept.Load(key); found {
		return kept.(T)
	}
	made := work()
	if !c.full {
		c.kept.Store(key, made)
	}
	return made
}

type rowsRead[T any] struct {
	rows []T
	err  error
}

func readRows[T any](c *judgeCache, what string, raw json.RawMessage) rowsRead[T] {
	return cached(c, what, raw, func() (read rowsRead[T]) {
		read.err = json.Unmarshal(raw, &read.rows)
		return read
	})
}

func inputOf(values ...any) []byte {
	data, err := json.Marshal(values)
	if err != nil {
		return nil
	}
	return data
}

func (in *JudgeInput) partInput(parts ...*ObservationParts) []byte {
	cited := map[string]ObjectRef{}
	for _, ref := range in.Record.EventParts {
		cited[ref.Object] = ref
	}
	var refs []ObjectRef
	for _, part := range parts {
		if part != nil {
			for _, object := range part.Parts {
				refs = append(refs, cited[object])
			}
		}
	}
	return inputOf(parts, refs)
}

func (p jvPhase) countInput(changes *RecipientChanges, settle time.Duration) []byte {
	return slices.Concat(inputOf(p.PhaseMeasures, p.UnfollowedStored, changes, settle), p.StoredRows, p.Registrations, p.Frames)
}
