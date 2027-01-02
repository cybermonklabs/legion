package mentions

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const keptHeadsBytes = 16 << 20

const keptHeadEntryBytes = 256

var keptHeads = bytelru.New[headKey, string](keptHeadsBytes)

type headKey struct {
	window     string
	truncated  bool
	cut, floor int
	ellipsis   string
	origins    string
}

// keptHead is headOf's cut, kept by everything the cut reads, so a text cut again is not read
// again: an Inbox read cuts the subject and the reply of each of its hundreds of rows on every
// read (refs.FirstLine), and a cut reads its window's references many times over as it walks back
// (headEnd), which is most of the time such a read takes. A kept head counts its window as read
// once (headBytes): finding it hashes the window's bytes, as headOf's first read of them does.
func keptHead(window string, truncated bool, cut, floor int, ellipsis string, origins text.Origins) string {
	key := headKey{window: window, truncated: truncated, cut: cut, floor: floor, ellipsis: ellipsis, origins: origins.Key()}
	if head, kept := keptHeads.Get(key); kept {
		headBytes.Add(uint64(len(window)))
		return head
	}
	head := headOf(window, truncated, cut, floor, ellipsis, origins)
	// The window and the head are cut from the text the caller read, which may be far longer than
	// either: each is copied, so the entry keeps no part of that text alive.
	key.window, head = strings.Clone(window), strings.Clone(head)
	keptHeads.PutSize(key, head, int64(len(key.window)+len(head)+len(key.ellipsis)+len(key.origins)+keptHeadEntryBytes))
	return head
}
