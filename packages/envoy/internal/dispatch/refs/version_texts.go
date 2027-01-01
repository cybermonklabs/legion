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

// versionBlocks is the text of each block of a stored version, or why this build cannot read them.
type versionBlocks struct {
	texts      map[string]string
	unreadable error
}

type versionEntry struct {
	key    versionKey
	blocks versionBlocks
}

// An UnreadableVersionError says that this build cannot read a stored version, so that nobody can say which
// blocks the version holds.
type UnreadableVersionError struct {
	ArtifactID string
	Version    int
	Cause      error
}

func (e *UnreadableVersionError) Error() string {
	return fmt.Sprintf("version %d of document %s cannot be read: %v", e.Version, e.ArtifactID, e.Cause)
}

func (e *UnreadableVersionError) Unwrap() error { return e.Cause }

type VersionTexts struct {
	mu         sync.Mutex
	entries    map[versionKey]*list.Element
	order      list.List
	parsing    singleflight.Group
	parses     atomic.Uint64
	generation atomic.Uint64
}

// BlockText is the text of a block of a stored version. held false says that the version was read and does not
// hold the block. A version that nobody can read is an UnreadableVersionError.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	generation := c.generation.Load()
	var stored *versions.Stored
	blocks, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (versionBlocks, error) {
		key := versionKey{artifactID: artifactID, version: version, schema: schema, generation: generation}
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
		if stored == nil {
			read, err := readableVersion(ctx, q, artifactID, version)
			if err != nil {
				return versionBlocks{}, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
			}
			stored = &read
		}
		return c.parse(key, *stored), nil
	})
	if err != nil {
		return "", false, fmt.Errorf("read the blocks of version %d of %s: %w", version, artifactID, err)
	}
	if blocks.unreadable != nil {
		return "", false, &UnreadableVersionError{ArtifactID: artifactID, Version: version, Cause: blocks.unreadable}
	}
	text, held = blocks.texts[blockID]
	return text, held, nil
}

func readableVersion(ctx context.Context, q store.Queryer, artifactID string, version int) (versions.Stored, error) {
	stored, err := versions.Text(ctx, q, artifactID, version)
	if err == nil && stored.File {
		var lost bool
		if lost, err = versions.Lost(ctx, q, artifactID, version); err == nil && lost {
			err = versions.ErrLostVersion
		}
	}
	if errors.Is(err, versions.ErrCorruptVersion) || errors.Is(err, versions.ErrLostVersion) {
		return versions.Stored{}, &UnreadableVersionError{ArtifactID: artifactID, Version: version, Cause: err}
	}
	return stored, err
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

func (c *VersionTexts) parse(key versionKey, stored versions.Stored) versionBlocks {
	flight := key.artifactID + "@" + strconv.Itoa(key.version) + "/" + strconv.FormatUint(key.schema.Serial(), 10) + "/" + strconv.FormatUint(key.generation, 10)
	parsed, _, _ := c.parsing.Do(flight, func() (any, error) {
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
	return parsed.(versionBlocks)
}

func (c *VersionTexts) get(key versionKey) (versionBlocks, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return versionBlocks{}, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).blocks, true
}

func (c *VersionTexts) put(key versionKey, blocks versionBlocks) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if key.generation != c.generation.Load() {
		return
	}
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, blocks: blocks})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

func versionBlocksOf(stored versions.Stored) versionBlocks {
	rendered, offsets, err := versionBlockOffsets(stored)
	if err != nil {
		return versionBlocks{unreadable: err}
	}
	texts := make(map[string]string, len(offsets))
	for _, offset := range offsets {
		if _, seen := texts[offset.ID]; !seen {
			texts[offset.ID] = rendered[offset.From:offset.To]
		}
	}
	return versionBlocks{texts: texts}
}
