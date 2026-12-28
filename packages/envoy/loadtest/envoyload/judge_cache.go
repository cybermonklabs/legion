package envoyload

import (
	"encoding/json"
	"hash/maphash"
	"slices"
	"sync"
	"time"
)

type judgeCache struct {
	kept sync.Map
	full bool
}

type cacheKey struct {
	what string
	hash uint64
	size int
}

var cacheSeed = maphash.MakeSeed()

func cached[T any](c *judgeCache, what string, input []byte, work func() T) T {
	if c == nil {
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
	return slices.Concat(inputOf(p.PhaseMeasures, p.StoredMessages, p.UnfollowedStored, changes, settle), p.Registrations, p.Frames)
}
