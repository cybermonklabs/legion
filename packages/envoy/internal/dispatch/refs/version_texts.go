package refs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const versionTextsHeld = 32

type versionKey struct {
	artifactID string
	version    int
	schema     pmdoc.Schema
}

type versionEntry struct {
	key   versionKey
	texts map[string]string
}

type VersionTexts struct {
	mu      sync.Mutex
	entries map[versionKey]*list.Element
	order   list.List
	parsing singleflight.Group
	parses  atomic.Uint64
}

func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	var stored *versions.Stored
	for range 2 {
		key := versionKey{artifactID: artifactID, version: version, schema: pmdoc.ServedSchema()}
		texts, found := c.get(key)
		if !found {
			if stored == nil {
				read, err := versions.Text(ctx, q, artifactID, version)
				if err != nil {
					return "", false, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
				}
				stored = &read
			}
			texts, found = c.parse(key, *stored)
		}
		if found {
			text, held = texts[blockID]
			return text, held, nil
		}
	}
	return "", false, fmt.Errorf("read the blocks of version %d of %s: the block schema changed twice during the read; read them again", version, artifactID)
}

func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

func (c *VersionTexts) parse(key versionKey, stored versions.Stored) (texts map[string]string, kept bool) {
	parsed, err, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version)+"/"+strconv.FormatUint(key.schema.Serial(), 10), func() (any, error) {
		if texts, found := c.get(key); found {
			return texts, nil
		}
		texts := versionTextsOf(stored)
		c.parses.Add(1)
		if pmdoc.ServedSchema() != key.schema {
			return nil, errVersionTextsSchemaMoved
		}
		c.put(key, texts)
		return texts, nil
	})
	if err != nil {
		return nil, false
	}
	return parsed.(map[string]string), true
}

var errVersionTextsSchemaMoved = errors.New("the block schema changed while the version's blocks were read")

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
