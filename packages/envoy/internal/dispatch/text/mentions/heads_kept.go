package mentions

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// keptHeadsBytes bounds the heads keptHead keeps: 16 MiB. A window is at most
// longestWholeReferenceRunes runes past a cut of a few hundred, so an entry is a few kilobytes at
// most, and the bound holds the cuts of tens of thousands of texts: every first line of every
// Inbox a server answers, read again on each read of that Inbox.
const keptHeadsBytes = 16 << 20

// keptHeadEntryBytes is what one kept head costs beyond the bytes of its strings: the map's slot,
// the list's element, the entry and the key's string headers, rounded up.
const keptHeadEntryBytes = 256

// keptHeads is the head of each window HeadRefs has cut, by everything the cut reads. A head is a
// pure function of its key, so an entry never goes stale and leaves only to make room for another.
var keptHeads = bytelru.New[headKey, string](keptHeadsBytes)

// headKey is everything headOf's cut of a window reads: what reads its code and links (Marks.Name, and
// "" for the server's Go code), whether the window is a piece of a text, the window, whether the text runs past it,
// where the cut by length falls, where a head's text starts, the ellipsis after it, and the
// origins whose dashboard URLs it reads as references, spelled out (text.Origins.Key).
type headKey struct {
	reader   string
	piece    bool
	window   headWindow
	ellipsis string
	origins  string
}

// keptHead is headOf's cut, kept by everything the cut reads, so a text cut again is not read
// again: an Inbox read cuts the subject and the reply of each of its hundreds of rows on every
// read (refs.FirstLine), and a cut reads its window's references many times over as it walks back
// (headEnd), which is most of the time such a read takes. A kept head counts its window as read
// once (afterHeadRead): finding it hashes the window's bytes, as headOf's first read of them does.
func keptHead(window headWindow, ellipsis string, origins text.Origins) string {
	key := headKey{window: window, ellipsis: ellipsis, origins: origins.Key()}
	if head, kept := keptHeads.Get(key); kept {
		afterHeadRead(len(window.text))
		return head
	}
	head := headOf(goMarks{}, window.text, window.truncated, window.cut, window.floor, ellipsis, origins)
	keepHead(key, head)
	return head
}

func keepHead(key headKey, head string) {
	// The window and the head are cut from the text the caller read, which may be far longer than
	// either: each is copied, so the entry keeps no part of that text alive.
	key.window.text, head = strings.Clone(key.window.text), strings.Clone(head)
	keptHeads.PutSize(key, head, int64(len(key.reader)+len(key.window.text)+len(head)+len(key.ellipsis)+len(key.origins)+keptHeadEntryBytes))
}
