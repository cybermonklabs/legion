package specgraph

import (
	"crypto/sha256"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
)

var fileReads = fileReadCache{bound: fileReadsBound}

const fileReadsBound = 32 * notes.MaxFileSize

const fileReadEntryCharge, fileReadProblemCharge = 512, 192

type fileReadCache struct {
	mu    sync.Mutex
	bound int
	bytes int
	reads map[fileKey]fileRead
}

type fileKey struct {
	name string
	sum  [sha256.Size]byte
}

type fileRead struct {
	documents []Document
	problems  []Problem
	uncounted string
}

func (c *fileReadCache) read(name string, data []byte) ([]Document, []Problem, string) {
	key := fileKey{name: name, sum: sha256.Sum256(data)}
	c.mu.Lock()
	kept, found := c.reads[key]
	c.mu.Unlock()
	if found {
		return kept.documents, kept.problems, kept.uncounted
	}
	documents, problems, uncounted := readFile(name, data)
	c.keep(key, fileReadCharge(name, data, problems), fileRead{documents: documents, problems: problems, uncounted: uncounted})
	return documents, problems, uncounted
}

func fileReadCharge(name string, data []byte, problems []Problem) int {
	return fileReadEntryCharge + len(name) + len(data) + fileReadProblemCharge*len(problems)
}

func (c *fileReadCache) keep(key fileKey, size int, read fileRead) {
	if size > c.bound {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, found := c.reads[key]; found {
		return
	}
	if c.reads == nil || c.bytes+size > c.bound {
		c.reads, c.bytes = map[fileKey]fileRead{}, 0
	}
	c.reads[key] = read
	c.bytes += size
}
