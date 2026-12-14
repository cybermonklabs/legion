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
)

// versionTextsHeld is the most parses of stored versions a VersionTexts holds. A server process
// holds one VersionTexts, which every request shares (server_questions_state.go). An entry of a
// version's block texts keeps its whole rendering alive, since each text is a slice of it, and the
// subtree of each typed block its parse read (textsOf); an entry of a version's whole read keeps
// its markdown and its read's blocks (wholeOf). A version is read here only while its document's
// block index is owed, so few versions are asked for at once, and the bound, not an entry's size,
// keeps the footprint fixed. When another parse would exceed the bound, the least recently read
// entry leaves.
const versionTextsHeld = 32

// versionKey names one parse of a stored version: the artifacts row of its document, its number,
// and whether it is the version's whole read (wholeOf) rather than its block texts (textsOf).
type versionKey struct {
	artifactID string
	version    int
	whole      bool
}

// versionParse is what one parse of a stored version gives a reader. Of its block texts (textsOf):
// the text of each block by block id, and the node of each typed block by its saved id. Of its
// whole read (wholeOf): the version as an indexing of the version after it reads it, nil where the
// parser refuses it.
type versionParse struct {
	texts map[string]string
	typed map[string]*pmdoc.Node
	whole *indexedSource
}

// versionEntry is one parse a VersionTexts holds: its key, so an eviction drops the map's entry
// from the list's own element, and the parse. The markdown itself is not held.
type versionEntry struct {
	key    versionKey
	parsed versionParse
}

// VersionTexts holds the parses of the stored versions that the references reads of a block of a
// document whose block index is owed read, by (artifact_id, version): the block texts of the owed
// version (BlockText), and the whole read of the version the index stands at where the read
// compares the two (readsSameAfter). It holds at most versionTextsHeld parses, the least recently
// read leaving first. Dispatch writes a version's markdown once, with its artifact_versions row,
// and deletes that row only with its whole document (artifact removal), whose uuid no later
// document takes, so an entry never goes stale. Its zero value holds nothing. Every method is safe
// to call from concurrent requests. A server holds one for its process, every request shares it,
// and each test's server holds its own.
type VersionTexts struct {
	mu sync.Mutex
	// entries finds each held parse's element of order, which lists the held parses most
	// recently read first.
	entries map[versionKey]*list.Element
	order   list.List
	// parsing parses each version once however many reads miss it at the same moment.
	parsing singleflight.Group
	parses  atomic.Uint64
}

// BlockText is the text of block blockID in version of document artifactID, as the block index's
// renderer cuts that version's stored markdown (textsOf), and held false where the version holds
// no such block or its markdown does not read back. A version held answers from memory, and
// nothing is read or parsed. Any other version's markdown is read from artifact_versions and
// parsed once (parse), and the version is held from then on: the first read of each version in a
// process pays that parse.
func (c *VersionTexts) BlockText(ctx context.Context, q store.Queryer, artifactID string, version int, blockID string) (text string, held bool, err error) {
	parsed, err := c.read(ctx, q, versionKey{artifactID: artifactID, version: version})
	if err != nil {
		return "", false, err
	}
	text, held = parsed.texts[blockID]
	return text, held, nil
}

// readsSameAfter reports whether block blockID of document artifactID reads at version as the row
// the block index holds of it reads at version-1, the version the index stands at, as the
// indexing of version compares them in place (movedReadings): the row, which stands at the top
// level and whose sum is sum, is placed by that sum among version-1's top-level blocks, where as
// many rows as claim that place must find as many blocks that read alike (placeEarlier), and the
// block there must read as the typed block of that saved id in version (pmdoc.VersionRead.ReadsAs).
// A row that cannot be placed, or a version that holds no such block or that the parser refuses,
// reads as nothing the same. Version's parse is the one BlockText reads, and version-1 is read
// whole once for the process, so a read parses at most those two versions and no other.
func (c *VersionTexts) readsSameAfter(ctx context.Context, q store.Queryer, artifactID string, version int, blockID, sum string) (bool, error) {
	owed, err := c.read(ctx, q, versionKey{artifactID: artifactID, version: version})
	if err != nil {
		return false, err
	}
	node := owed.typed[blockID]
	if node == nil {
		return false, nil
	}
	var claims int
	if err := q.QueryRow(ctx, `
		select count(*) from document_blocks
		where artifact_id = $1::uuid and coalesce(parent_block_id, '') = '' and text_sha256 = $2
	`, artifactID, sum).Scan(&claims); err != nil {
		return false, fmt.Errorf("read the top-level rows of %s with block %s's sum: %w", artifactID, blockID, err)
	}
	indexed, err := c.read(ctx, q, versionKey{artifactID: artifactID, version: version - 1, whole: true})
	if err != nil || indexed.whole == nil {
		return false, err
	}
	// childrenOf counts its visits on the source it is called on, so each read places the row on
	// its own copy of the held read, whose places wholeOf found before any read shared it.
	source := *indexed.whole
	at, ambiguous := placeEarlier(&source, map[string]storedBlock{blockID: {sum: sum}}, map[rowPlace]int{{sum: sum}: claims}, []string{blockID})
	return !ambiguous && at >= 0 && source.read.ReadsAs(at, node), nil
}

// Parses is how many parses c has made (parse): one for each version's block texts or whole read
// that a read found unheld, which a test reads to tell a read that parsed from one the cache
// answered.
func (c *VersionTexts) Parses() uint64 {
	return c.parses.Load()
}

// read is the parse key names, from memory where c holds it, else of the version's stored
// markdown, read from artifact_versions and parsed once (parse).
func (c *VersionTexts) read(ctx context.Context, q store.Queryer, key versionKey) (versionParse, error) {
	if parsed, found := c.get(key); found {
		return parsed, nil
	}
	var markdown string
	if err := q.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1::uuid and number = $2`,
		key.artifactID, key.version).Scan(&markdown); err != nil {
		return versionParse{}, fmt.Errorf("read the markdown of version %d of %s: %w", key.version, key.artifactID, err)
	}
	return c.parse(key, markdown), nil
}

// parse is key's parse of its stored markdown (textsOf or wholeOf), held from then on. Reads that
// miss one parse at the same moment share it, and a read whose miss came before another read's
// parse ended finds it held and parses nothing. Each read has read the markdown on its own
// context, so no read's end fails another's parse.
func (c *VersionTexts) parse(key versionKey, markdown string) versionParse {
	name := key.artifactID + "@" + strconv.Itoa(key.version)
	if key.whole {
		name += "/whole"
	}
	parsed, _, _ := c.parsing.Do(name, func() (any, error) {
		if parsed, found := c.get(key); found {
			return parsed, nil
		}
		var parsed versionParse
		if key.whole {
			parsed.whole = wholeOf(key.version, markdown)
		} else {
			parsed = textsOf(markdown)
		}
		c.parses.Add(1)
		c.put(key, parsed)
		return parsed, nil
	})
	return parsed.(versionParse)
}

// get is the parse c holds of key, which it marks the most recently read, and found false where
// it holds none.
func (c *VersionTexts) get(key versionKey) (versionParse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[key]
	if !found {
		return versionParse{}, false
	}
	c.order.MoveToFront(element)
	return element.Value.(*versionEntry).parsed, true
}

// put holds parsed as key's, the most recently read, and drops the least recently read parse once
// c holds more than versionTextsHeld. key must not be held: parse, the one caller, reads get inside
// that key's singleflight call first. A second put of a held key would overwrite entries[key] and
// leave the old element in order, and evicting that element later would delete the live entry's
// slot.
func (c *VersionTexts) put(key versionKey, parsed versionParse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[versionKey]*list.Element, versionTextsHeld+1)
	}
	c.entries[key] = c.order.PushFront(&versionEntry{key: key, parsed: parsed})
	if c.order.Len() > versionTextsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionEntry)
		delete(c.entries, oldest.key)
	}
}

// textsOf is a version's stored markdown read back and rendered as the renderer cuts it for the
// block index (versionBlockOffsets): the text of each block by its block id, the first block of
// each id, each a slice of the one rendering, and the node of each typed block by its saved id,
// the first holder of each, from the same read. A version that does not read back holds neither.
func textsOf(markdown string) versionParse {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return versionParse{}
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return versionParse{}
	}
	parsed := versionParse{texts: make(map[string]string, len(offsets)), typed: map[string]*pmdoc.Node{}}
	for _, offset := range offsets {
		if _, seen := parsed.texts[offset.ID]; !seen {
			parsed.texts[offset.ID] = rendered[offset.From:offset.To]
		}
	}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); pmdoc.IsTypedBlock(node.Type) && id != "" {
			if _, seen := parsed.typed[id]; !seen {
				parsed.typed[id] = node
			}
		}
		return true
	})
	return parsed
}

// wholeOf is version's stored markdown read whole, as the indexing of the version after it reads
// it (indexedSource.whole), with every block's sum and its place among its siblings found once, so
// readers share it unchanged; nil where the parser refuses the markdown.
func wholeOf(version int, markdown string) *indexedSource {
	source := &indexedSource{version: version, markdown: markdown}
	if source.whole() == nil {
		return nil
	}
	source.childrenOf(-1, "")
	return source
}
