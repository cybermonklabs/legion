package docs

import (
	"container/list"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// versionReadsHeld is how many documents' reads a versionReads holds, and versionReadsPerDocument
// how many reads of one document. A read of a document near 1 MiB holds that markdown and its
// tree, so the cache stays a few documents deep: the documents being written now. A document
// keeps two reads: the version its block index last planned, which its next version is compared
// with, and the text an edit judged it would store, which that next version stores.
const (
	versionReadsHeld        = 8
	versionReadsPerDocument = 2
)

// versionReads holds, for each of the documents written most recently in this process, the
// newest whole reads its writes and block indexings made of texts it holds or is about to hold:
// the version a plan read (refs.BlockIndexing.VersionRead) and the text an edit's judgement read
// (pmdoc.StoredVerdict.Read). A later indexing of the document is handed them
// (refs.VersionBlocks.Reads) and uses one only for the exact bytes it read
// (pmdoc.VersionRead.ForMarkdown), so a read of a text no version stored, or of a version another
// process's write replaced, is never wrong, only unused. A read is never changed once made, so
// concurrent requests share it. The zero value holds nothing, and the methods are safe to call
// from concurrent requests.
type versionReads struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

type versionReadEntry struct {
	artifactID string
	// reads is newest first, each of other bytes.
	reads []*pmdoc.VersionRead
}

// held is the reads c holds of document artifactID, newest first, nil where it holds none.
func (c *versionReads) held(artifactID string) []*pmdoc.VersionRead {
	c.mu.Lock()
	defer c.mu.Unlock()
	element, found := c.entries[artifactID]
	if !found {
		return nil
	}
	c.order.MoveToFront(element)
	return append([]*pmdoc.VersionRead(nil), element.Value.(*versionReadEntry).reads...)
}

// put holds read as the newest read of document artifactID, in place of one of the same bytes,
// keeping versionReadsPerDocument of them, and drops the least recently used document once c holds
// more than versionReadsHeld. A nil read holds nothing.
func (c *versionReads) put(artifactID string, read *pmdoc.VersionRead) {
	if read == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]*list.Element, versionReadsHeld+1)
	}
	element, found := c.entries[artifactID]
	if !found {
		element = c.order.PushFront(&versionReadEntry{artifactID: artifactID})
		c.entries[artifactID] = element
	}
	c.order.MoveToFront(element)
	entry := element.Value.(*versionReadEntry)
	reads := make([]*pmdoc.VersionRead, 0, versionReadsPerDocument)
	reads = append(reads, read)
	for _, older := range entry.reads {
		if len(reads) == versionReadsPerDocument {
			break
		}
		if older.Markdown != read.Markdown {
			reads = append(reads, older)
		}
	}
	entry.reads = reads
	if c.order.Len() > versionReadsHeld {
		oldest := c.order.Remove(c.order.Back()).(*versionReadEntry)
		delete(c.entries, oldest.artifactID)
	}
}
