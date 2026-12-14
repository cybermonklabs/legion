package docs

import (
	"container/list"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// versionReadsHeld is how many documents a versionReads holds a read of. A read of a document near
// 1 MiB holds that markdown and its tree, a second copy of the document beside its room, so a read
// is held only from the edit that made it to the next block indexing of its document, and only
// for the documents edited now.
const versionReadsHeld = 4

// versionReads holds, for each of the documents edited most recently in this process, the read an
// edit's judgement made of the text the edit's settlement stores (pmdoc.StoredVerdict.Read). The
// next block indexing of the document takes it (planBlockIndex), whatever version it indexes, and
// the plan uses it only for the exact bytes it read (refs.VersionBlocks.Read), so a read of a text
// no version stored is never wrong, only unused. A read is never changed once made, so the request
// that takes it can read it while another request runs. The zero value holds nothing, and the
// methods are safe to call from concurrent requests.
type versionReads struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

type versionReadEntry struct {
	artifactID string
	read       *pmdoc.VersionRead
}

// take removes and answers the read c holds of document artifactID, nil where it holds none.
func (c *versionReads) take(artifactID string) *pmdoc.VersionRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[artifactID]
	if !found {
		return nil
	}
	delete(c.entries, artifactID)
	return c.order.Remove(element).(*versionReadEntry).read
}

// put holds read as the read of document artifactID, in place of the one c held, and drops the
// least recently put document once c holds more than versionReadsHeld. A nil read holds nothing.
func (c *versionReads) put(artifactID string, read *pmdoc.VersionRead) {
	if read == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element, versionReadsHeld+1)
	}
	if element, found := c.entries[artifactID]; found {
		element.Value.(*versionReadEntry).read = read
		c.order.MoveToFront(element)
		return
	}
	c.entries[artifactID] = c.order.PushFront(&versionReadEntry{artifactID: artifactID, read: read})
	if c.order.Len() > versionReadsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionReadEntry)
		delete(c.entries, oldest.artifactID)
	}
}
