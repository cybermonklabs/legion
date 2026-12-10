package refs

import (
	"container/list"
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// versionTextsHeld is the most stored versions a VersionTexts holds the block texts of. A server
// process holds one VersionTexts, which every request shares (server_questions_state.go). An
// entry keeps its version's whole rendering alive, about the size of its markdown, since each of
// its texts is a slice of that one rendering (versionTextsOf). A version is read here only while
// its document's block index is owed, so few versions are asked for at once. 32 entries of the
// 848 kB document whose pmdoc.ParseRendering took 224 ms (pmdoc.QuestionBlocks) hold about 27 MB.
// When another version would exceed the bound, the least recently read entry leaves.
const versionTextsHeld = 32

// versionKey names one stored version: the artifacts row of its document and its number.
type versionKey struct {
	artifactID string
	version    int
}

// versionEntry is one version a VersionTexts holds: its key, so an eviction drops the map's entry
// from the list's own element, and what it holds of the version's stored markdown (heldVersion).
// The markdown itself is not held.
type versionEntry struct {
	key  versionKey
	held heldVersion
}

// heldVersion is what a VersionTexts holds of one version (versionTextsOf): the text of each
// block of its stored markdown by block id, and math, whether those texts are written in the math
// grammar: the grammar of the rendering they are cut from (versionBlockOffsets), which is the
// grammar of the version's renderer stamp wherever this build's render of the version's tree
// writes that grammar, and the base grammar where the tree holds no formula and this build creates
// none.
type heldVersion struct {
	texts map[string]string
	math  bool
}

// VersionTexts holds the block texts of the stored versions that the references reads of a block
// of a document whose block index is owed read (BlockText), by (artifact_id, version): at most
// versionTextsHeld of them, the least recently read leaving first. Dispatch writes a version's
// markdown once, with its artifact_versions row, and deletes that row only with its whole document
// (artifact removal), whose uuid no later document takes, so an entry never goes stale. Its zero
// value holds nothing. Every method is safe to call from concurrent requests. A server holds one
// for its process, every request shares it, and each test's server holds its own.
type VersionTexts struct {
	mu sync.Mutex
	// entries finds each held version's element of order, which lists the held versions most
	// recently read first.
	entries map[versionKey]*list.Element
	order   list.List
	// parsing parses each version once however many reads miss it at the same moment.
	parsing singleflight.Group
	parses  atomic.Uint64
}

// BlockText is the text of block blockID in version of document artifactID, as the block index's
// renderer cuts that version's stored markdown (versionTextsOf), math whether that text is
// written in the math grammar (heldVersion), and held false where the version holds no such block
// or its markdown does not read back. A version held answers from memory, and nothing is read or
// parsed. Any other version's markdown and renderer stamp are read from artifact_versions in one
// statement and parsed once (parse), and the version is held from then on: the first read of each
// version in a process pays that parse.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, math, held bool, err error) {
	key := versionKey{artifactID: artifactID, version: version}
	stored, found := c.get(key)
	if !found {
		var markdown string
		var stamp *int
		if err := q.QueryRow(ctx, `select markdown, renderer_version from artifact_versions where artifact_id = $1::uuid and number = $2`,
			artifactID, version).Scan(&markdown, &stamp); err != nil {
			return "", false, false, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
		}
		stored = c.parse(key, markdown, stamp)
	}
	if text, held = stored.texts[blockID]; !held {
		return "", false, false, nil
	}
	return text, stored.math, true, nil
}

// Parses is how many versions c has parsed (parse): one for each version a read found unheld,
// which a test reads to tell a read that parsed from one the cache answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// parse is what c holds of key's stored markdown, read by its renderer stamp stamp
// (versionTextsOf), held from then on. Reads that miss one version at the same moment share one
// parse, and a read whose miss came before another read's parse of the version ended finds the
// version held and parses nothing. Each read has read the markdown on its own context, so no
// read's end fails another's parse.
func (c *VersionTexts) parse(key versionKey, markdown string, stamp *int) heldVersion {
	parsed, _, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version), func() (any, error) {
		if held, found := c.get(key); found {
			return held, nil
		}
		held := versionTextsOf(markdown, stamp)
		c.parses.Add(1)
		c.put(key, held)
		return held, nil
	})
	return parsed.(heldVersion)
}

// get is what c holds of key, which it marks the most recently read, and found false where it
// holds nothing of it.
func (c *VersionTexts) get(key versionKey) (heldVersion, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return heldVersion{}, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).held, true
}

// put holds held as key's, the most recently read, and drops the least recently read version
// once c holds more than versionTextsHeld. key must not be held: parse, the one caller, reads get
// inside that version's singleflight call first. A second put of a held key would overwrite
// entries[key] and leave the old element in order, and evicting that element later would delete
// the live entry's slot.
func (c *VersionTexts) put(key versionKey, held heldVersion) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, held: held})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

// versionTextsOf is the text of each block of a version's stored markdown by its block id, as the
// renderer cuts it for the block index (versionBlockOffsets, which reads the markdown by its
// renderer stamp stamp, nil for none), the first block of each id, and the grammar of the
// rendering those texts are cut from (heldVersion): the texts a pass indexing that version from
// its stored markdown records. Each text is a slice of the one rendering. A version that does not
// read back holds no block.
func versionTextsOf(markdown string, stamp *int) heldVersion {
	rendered, offsets, math, read := versionBlockOffsets(markdown, stamp)
	if !read {
		return heldVersion{}
	}
	texts := make(map[string]string, len(offsets))
	for _, offset := range offsets {
		if _, seen := texts[offset.ID]; !seen {
			texts[offset.ID] = rendered[offset.From:offset.To]
		}
	}
	return heldVersion{texts: texts, math: math}
}
