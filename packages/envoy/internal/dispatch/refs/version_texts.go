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
	schema     int
	revision   string
	source     string
}

type versionEntry struct {
	key    versionKey
	blocks versionBlocks
}

type versionBlocks struct {
	texts    map[string]string
	repeated map[string]struct{}
	aligned  bool
}

type VersionTexts struct {
	mu         sync.Mutex
	entries    map[versionKey]*list.Element
	order      list.List
	parsing    singleflight.Group
	parses     atomic.Uint64
	facts      map[versionKey]*list.Element
	factsOrder list.List
	factCount  int
	listings   map[string]map[versionKey]struct{}
}

func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	blocks, err := c.blocksAt(ctx, q, artifactID, version)
	text, held = blocks.texts[blockID]
	return text, held, err
}

func (c *VersionTexts) blocksAt(ctx context.Context, q store.Queryer, artifactID string, version int) (versionBlocks, error) {
	key, err := textVersionKey(ctx, q, artifactID, version)
	if err != nil {
		return versionBlocks{}, err
	}
	if key.source != "" {
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
	}
	_, blocks, err := c.loadBlocks(ctx, q, key)
	return blocks, err
}

func textVersionKey(ctx context.Context, q store.Queryer, artifactID string, version int) (versionKey, error) {
	key := versionKey{artifactID: artifactID, version: version, schema: pmdoc.SchemaVersion()}
	err := q.QueryRow(ctx, `select `+versions.TextSourceOf("v")+`
		from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2`, artifactID, version).Scan(&key.source)
	if err != nil {
		return versionKey{}, fmt.Errorf("read the source of version %d of %s: %w", version, artifactID, err)
	}
	return key, nil
}

func (c *VersionTexts) loadBlocks(ctx context.Context, q store.Queryer, key versionKey) (versionKey, versionBlocks, error) {
	stored, source, err := versions.TextWithSource(ctx, q, key.artifactID, key.version)
	if err != nil {
		return versionKey{}, versionBlocks{}, fmt.Errorf("read the markdown of version %d of %s: %w", key.version, key.artifactID, err)
	}
	key, blocks := c.readBlocks(key, source, stored)
	return key, blocks, nil
}

func (c *VersionTexts) readBlocks(key versionKey, source string, stored versions.Stored) (versionKey, versionBlocks) {
	key.source = source
	if key.source == "" {
		// A compacted version depends on a delta chain. Reuse its parse only after
		// reading the chain and independently identifying the bytes it returned.
		key.source = "text/" + BlockTextSum(stored.Text) + "/" + strconv.Itoa(stored.SchemaVersion) + "/" + strconv.FormatBool(stored.File)
	}
	return key, c.parse(key, stored)
}

func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

func (c *VersionTexts) parse(key versionKey, stored versions.Stored) versionBlocks {
	parsed, _, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version)+"/"+strconv.Itoa(key.schema)+"/"+key.source, func() (any, error) {
		if blocks, found := c.get(key); found {
			return blocks, nil
		}
		blocks := versionTextsOf(stored)
		c.parses.Add(1)
		c.put(key, blocks)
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
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, blocks: blocks})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

func versionTextsOf(stored versions.Stored) versionBlocks {
	rendered, offsets, read := versionBlockOffsets(stored)
	if !read {
		return versionBlocks{}
	}
	blocks := versionBlocks{texts: make(map[string]string, len(offsets))}
	typed := false
	for _, offset := range offsets {
		if _, seen := blocks.texts[offset.ID]; !seen {
			blocks.texts[offset.ID] = rendered[offset.From:offset.To]
		}
		typed = typed || pmdoc.IsTypedBlock(offset.Type)
	}
	if !typed {
		blocks.aligned = true
		return blocks
	}

	whole, err := pmdoc.ReadVersion(stored.Text)
	if err != nil || whole == nil || len(whole.Blocks) != len(offsets) {
		return blocks
	}
	for index, block := range whole.Blocks {
		if block.Type != offsets[index].Type {
			return blocks
		}
	}
	blocks.aligned = true
	blocks.repeated = repeatedTypedIDs(whole, offsets)
	return blocks
}

func repeatedTypedIDs(whole *pmdoc.VersionRead, offsets []pmdoc.BlockOffset) map[string]struct{} {
	first := make(map[string]string)
	var repeated map[string]struct{}
	for index := range whole.Blocks {
		id := whole.TypedID(index)
		if id == "" {
			continue
		}
		written := offsets[index].ID
		if other, seen := first[id]; seen {
			if repeated == nil {
				repeated = make(map[string]struct{})
			}
			repeated[other] = struct{}{}
			repeated[written] = struct{}{}
		} else {
			first[id] = written
		}
	}
	return repeated
}
