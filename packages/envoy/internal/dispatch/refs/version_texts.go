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

// versionTextsHeld is the most stored versions a VersionTexts holds the block texts of. A server
// process holds one VersionTexts, which every request shares (server_questions_state.go). An
// entry keeps its version's whole rendering alive, about the size of its stored text, since
// each of its texts is a slice of that one rendering (versionTextsOf). A version is read here
// only while its document's block index is owed, so few versions are asked for at once. 32
// entries of the 848 kB document whose pmdoc.ParseRendering took 224 ms (pmdoc.QuestionBlocks)
// hold about 27 MB. When another version would exceed the bound, the least recently read entry
// leaves.
const versionTextsHeld = 32

// versionKey names what one entry of a VersionTexts holds: the stored version, by the artifacts
// row of its document and its number, and schema, the schema version of the block manifest
// installed when the version was read (pmdoc.SchemaVersion). What an entry holds follows that
// schema, a version held as holding no block included: the version's admission compares the
// schema version it declares with the installed one (versions.Stored.Tree, pmdoc.AdmitDeclared),
// and the parse that cuts its blocks reads the elements that manifest declares. The server can
// install its schema again while it runs (pmdoc/schemanodes/install.go), so an entry read under
// one schema version is not answered under another.
type versionKey struct {
	artifactID string
	version    int
	schema     int
}

// versionEntry is one version a VersionTexts holds: its key, so an eviction drops the map's entry
// from the list's own element, and the text of each block of its stored text by block id
// (versionTextsOf). The stored text itself is not held.
type versionEntry struct {
	key   versionKey
	texts map[string]string
}

// VersionTexts holds the block texts of the stored versions that the references reads of a block
// of a document whose block index is owed read (BlockText), by (artifact_id, version) and the
// schema version installed when each was read (versionKey): at most versionTextsHeld of them, the
// least recently read leaving first. Dispatch writes a version's text once, with its
// artifact_versions row, and deletes that row only with its whole document (artifact removal),
// whose uuid no later document takes, so the stored text an entry was read from does not change;
// what the entry holds of it depends on the installed schema version as well, which its key
// names. A version refused, by its declaration or by its parse, is held as holding no block, as
// any version read is held. Its zero value holds nothing. Every method is safe to call from
// concurrent requests. A server holds one for its process, every request shares it, and each
// test's server holds its own.
type VersionTexts struct {
	mu sync.Mutex
	// entries finds each held version's element of order, which lists the held versions most
	// recently read first.
	entries map[versionKey]*list.Element
	order   list.List
	// parsing parses each key's version once however many reads miss it at the same moment.
	parsing singleflight.Group
	parses  atomic.Uint64
}

// BlockText is the text of block blockID in version of document artifactID, as the block index's
// renderer cuts that version's stored text (versionTextsOf), and held false where the version
// holds no such block, is a file version, declares a schema version this build does not read, or
// does not read back. A version held under the schema version installed now (versionKey), which
// BlockText reads once, first, answers from memory, and nothing is read or parsed. Any other
// version is read through the accessor (versions.Text), admitted by the schema version it declares
// and parsed once (parse), and the version is held from then on under that schema version: the
// first read of each version in a process, and the first after each install of another schema
// version, pays that parse.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	key := versionKey{artifactID: artifactID, version: version, schema: pmdoc.SchemaVersion()}
	texts, found := c.get(key)
	if !found {
		stored, err := versions.Text(ctx, q, artifactID, version)
		if err != nil {
			return "", false, fmt.Errorf("read the markdown of version %d of %s: %w", version, artifactID, err)
		}
		texts = c.parse(key, stored)
	}
	text, held = texts[blockID]
	return text, held, nil
}

// Parses is how many versions c has parsed (parse): one for each version a read found unheld,
// which a test reads to tell a read that parsed from one the cache answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// parse is the texts of stored, key's stored version (versionTextsOf), held from then on under
// key. Reads that miss one key at the same moment share one parse, whose singleflight key names
// the schema version too, so no read takes a parse made under another schema version; a read
// whose miss came before another read's parse of the key ended finds it held and parses nothing.
// Each read has read the version on its own context, so no read's end fails another's parse.
func (c *VersionTexts) parse(key versionKey, stored versions.Stored) map[string]string {
	parsed, _, _ := c.parsing.Do(key.artifactID+"@"+strconv.Itoa(key.version)+"/"+strconv.Itoa(key.schema), func() (any, error) {
		if texts, found := c.get(key); found {
			return texts, nil
		}
		texts := versionTextsOf(stored)
		c.parses.Add(1)
		c.put(key, texts)
		return texts, nil
	})
	return parsed.(map[string]string)
}

// get is the texts c holds of key, which it marks the most recently read, and found false where
// it holds none.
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

// put holds texts as key's, the most recently read, and drops the least recently read version
// once c holds more than versionTextsHeld. key must not be held: parse, the one caller, reads get
// inside that version's singleflight call first. A second put of a held key would overwrite
// entries[key] and leave the old element in order, and evicting that element later would delete
// the live entry's slot.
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

// versionTextsOf is the text of each block of a version's stored text by its block id, as the
// renderer cuts it for the block index (versionBlockOffsets), the first block of each id: the
// texts a pass indexing that version from its stored text records. Each text is a slice of the
// one rendering. A file version, a version that declares a schema version this build does not
// read, and a version that does not read back hold no block.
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
