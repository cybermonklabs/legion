package docs

import (
	"container/list"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// versionReadsHeld is how many documents' reads a versionReads holds. A read of a document near
// 1 MiB holds that markdown and its tree, so the cache stays a few documents deep: the documents
// being written now, whose next write reads the version this one indexed.
const versionReadsHeld = 8

// versionReads holds, for each of the documents whose block index this process planned most
// recently, the whole read of the version it planned (refs.BlockIndexing.VersionRead), so the
// next indexing of that document compares its blocks with that version without parsing it again
// (refs.VersionBlocks.Earlier). refs uses a read only for the exact bytes it read
// (pmdoc.VersionRead.ForMarkdown), so an entry of a version whose transaction rolled back, or
// that another process's write replaced, is never wrong, only unused. Its zero value holds
// nothing, and its methods are safe to call from concurrent requests.
type versionReads struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

type versionReadEntry struct {
	artifactID string
	version    int
	read       *pmdoc.VersionRead
}

// get is the read c holds of version of document artifactID, nil where it holds another version
// of it or none.
func (c *versionReads) get(artifactID string, version int) *pmdoc.VersionRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[artifactID]
	if !found {
		return nil
	}
	entry := element.Value.(*versionReadEntry)
	if entry.version != version {
		return nil
	}
	c.order.MoveToFront(element)
	return entry.read
}

// put holds read as the read of version of document artifactID, in place of any it held of that
// document, and drops the least recently used document once c holds more than versionReadsHeld.
// A nil read holds nothing.
func (c *versionReads) put(artifactID string, version int, read *pmdoc.VersionRead) {
	if read == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element, versionReadsHeld+1)
	}
	if element, found := c.entries[artifactID]; found {
		element.Value = &versionReadEntry{artifactID: artifactID, version: version, read: read}
		c.order.MoveToFront(element)
		return
	}
	c.entries[artifactID] = c.order.PushFront(&versionReadEntry{artifactID: artifactID, version: version, read: read})
	if c.order.Len() > versionReadsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionReadEntry)
		delete(c.entries, oldest.artifactID)
	}
}
