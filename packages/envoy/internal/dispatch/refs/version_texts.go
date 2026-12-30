package refs

import (
	"container/list"
	"context"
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
	key    versionKey
	blocks map[string]VersionBlock
}

// VersionBlock is one block of a version, in the text of the whole version.
type VersionBlock struct {
	markdown string
	at       pmdoc.BlockOffset
}

func (b VersionBlock) Text() string { return b.markdown[b.at.From:b.at.To] }

type VersionTexts struct {
	mu      sync.Mutex
	entries map[versionKey]*list.Element
	order   list.List
	parsing singleflight.Group
	parses  atomic.Uint64
}

func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	block, held, err := c.Block(ctx, q, artifactID, version, blockID)
	return block.Text(), held, err
}

func (c *VersionTexts) Block(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (block VersionBlock, held bool, err error) {
	var stored *versions.Stored
	blocks, _, err := pmdoc.UnderOneSchema(func(schema pmdoc.Schema) (map[string]VersionBlock, error) {
		key := versionKey{artifactID: artifactID, version: version, schema: schema}
		if blocks, found := c.get(key); found {
			return blocks, nil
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
		return VersionBlock{}, false, fmt.Errorf("read the blocks of version %d of %s: %w", version, artifactID, err)
	}
	block, held = blocks[blockID]
	return block, held, nil
}

func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

func (c *VersionTexts) parse(key versionKey, stored versions.Stored) map[string]VersionBlock {
	parsed, _, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version)+"/"+strconv.FormatUint(key.schema.Serial(), 10), func() (any, error) {
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
		blocks := versionBlocksOf(stored)
		c.parses.Add(1)
		if pmdoc.ServedSchema() == key.schema {
			c.put(key, blocks)
		}
		return blocks, nil
	})
	return parsed.(map[string]VersionBlock)
}

func (c *VersionTexts) get(key versionKey) (map[string]VersionBlock, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return nil, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).blocks, true
}

func (c *VersionTexts) put(key versionKey, blocks map[string]VersionBlock) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, blocks: blocks})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

func versionBlocksOf(stored versions.Stored) map[string]VersionBlock {
	rendered, offsets, read := versionBlockOffsets(stored)
	if !read {
		return nil
	}
	blocks := make(map[string]VersionBlock, len(offsets))
	for _, offset := range offsets {
		if _, seen := blocks[offset.ID]; !seen {
			blocks[offset.ID] = VersionBlock{markdown: rendered, at: offset}
		}
	}
	return blocks
}
