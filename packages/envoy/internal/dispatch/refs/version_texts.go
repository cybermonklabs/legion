package refs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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
	mu        sync.Mutex
	entries   map[versionKey]*list.Element
	order     list.List
	parsing   singleflight.Group
	testHooks versionTextsTestHooks
}

// BlockText is the text of a block of a stored version, as the version stores it; codec says where it
// stands. held false says that the version was read and does not hold the block. A version that nobody can
// read is an UnreadableVersionError. Where codec gives no answer the error is that of codec.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, version int, blockID string) (text string, held bool, err error) {
	c = c.testHooks.aroundRead(c)
	var stored *versions.Stored
	blocks, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) (versionBlocks, error) {
		key := versionKey{artifactID: artifactID, version: version, schema: schema}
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
		return c.parse(ctx, codec, key, *stored)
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

func (k versionKey) call() string {
	return fmt.Sprintf("%s@%d/%d", k.artifactID, k.version, k.schema.Serial())
}

func (c *VersionTexts) parse(ctx context.Context, codec doctext.Codec, key versionKey, stored versions.Stored) (versionBlocks, error) {
	shared := context.WithoutCancel(ctx)
	parsed, err, _ := c.parsing.Do(key.call(), func() (any, error) {
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
		blocks, err := versionBlocksOf(shared, codec, stored)
		if err != nil {
			return versionBlocks{}, err
		}
		c.testHooks.afterParse()
		if pmdoc.ServedSchema() == key.schema {
			c.put(key, blocks)
		}
		return blocks, nil
	})
	return parsed.(versionBlocks), err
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
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, blocks: blocks})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

func versionBlocksOf(ctx context.Context, codec doctext.Codec, stored versions.Stored) (versionBlocks, error) {
	if stored.File {
		return versionBlocks{}, nil
	}
	tree, reading, err := stored.ReadWith(ctx, codec)
	if failed := doctext.Unanswered(ctx, err); failed != nil {
		return versionBlocks{}, failed
	}
	var offsets []pmdoc.BlockOffset
	if err == nil {
		offsets, err = pmdoc.StoredOffsets(tree, reading.Source)
	}
	if err != nil {
		return versionBlocks{unreadable: err}, nil
	}
	texts := make(map[string]string, len(offsets))
	for _, offset := range offsets {
		if _, seen := texts[offset.ID]; !seen {
			texts[offset.ID] = stored.Text[offset.From:offset.To]
		}
	}
	return versionBlocks{texts: texts}, nil
}
