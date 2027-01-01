package refs

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

const versionTextsHeld = 32

type versionKey struct {
	artifactID string
	version    int
	schema     pmdoc.Schema
	generation uint64
}

type versionEntry struct {
	key   versionKey
	texts map[string]string
}

type VersionTexts struct {
	mu         sync.Mutex
	entries    map[versionKey]*list.Element
	order      list.List
	parsing    singleflight.Group
	parses     atomic.Uint64
	generation atomic.Uint64
}

func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	generation := c.generation.Load()
	var stored *versions.Stored
	texts, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (map[string]string, error) {
		key := versionKey{artifactID: artifactID, version: version, schema: schema, generation: generation}
		if texts, found := c.get(key); found {
			return texts, nil
		}
		if stored == nil {
			read, err := versions.Text(ctx, q, artifactID, version)
			if err != nil {
				return nil, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
			}
			stored = &read
		}
		return c.parse(key, *stored), nil
	})
	if err != nil {
		return "", false, fmt.Errorf("read the blocks of version %d of %s: %w", version, artifactID, err)
	}
	text, held = texts[blockID]
	return text, held, nil
}

func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// Clear forgets version text and prevents reads already in progress from putting it back.
func (c *VersionTexts) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation.Add(1)
	clear(c.entries)
	c.order.Init()
}

func (c *VersionTexts) parse(key versionKey, stored versions.Stored) map[string]string {
	flight := key.artifactID + "@" + strconv.Itoa(key.version) + "/" + strconv.FormatUint(key.schema.Serial(), 10) + "/" + strconv.FormatUint(key.generation, 10)
	parsed, _, _ := c.parsing.Do(flight, func() (any, error) {
		if texts, found := c.get(key); found {
			return texts, nil
		}
		texts := versionTextsOf(stored)
		c.parses.Add(1)
		if pmdoc.ServedSchema() == key.schema {
			c.put(key, texts)
		}
		return texts, nil
	})
	return parsed.(map[string]string)
}

func (c *VersionTexts) get(key versionKey) (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return nil, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).texts, true
}

func (c *VersionTexts) put(key versionKey, texts map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key.generation != c.generation.Load() {
		return
	}
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, texts: texts})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

func versionTextsOf(stored versions.Stored) map[string]string {
	rendered, offsets, read := versionBlockOffsets(stored)
	if !read {
		return nil
	}
	texts := make(map[string]string, len(offsets))
	for _, offset := range offsets {
		if _, seen := texts[offset.ID]; !seen {
			texts[offset.ID] = rendered[offset.From:offset.To]
		}
	}
	return texts
}
