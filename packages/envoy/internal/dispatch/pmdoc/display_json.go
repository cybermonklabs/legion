package pmdoc

import (
	"crypto/sha256"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

// DisplayCacheBytes is the minimum memory bound for display trees and the bound when the
// process's memory limit is unknown. Each tree is charged what keeping it costs the
// heap - its whole array, its key and the cache's entry for it (displayCacheEntrySize) - so a full
// cache holds about its bound and no more. The markdown the trees were read from is not counted.
// The bound itself is a share of the process's memory (displayCacheBound): the trees of the
// comment list of one large issue run to megabytes, and a tree the cache has dropped is read
// again from the database on the list's next build.
const DisplayCacheBytes = 64 << 20

var displayCacheBound = sync.OnceValue(func() int64 {
	return memorybudget.Share(memorybudget.Limit(), DisplayCacheBytes, memorybudget.Ceiling)
})

// DisplayTreeLongestKept is the longest tree array that fits with its key and entry in the cache
// in force.
func DisplayTreeLongestKept() int {
	return int(displayCacheBound()) - int(unsafe.Sizeof(displayCacheKey{})) - displayCacheEntryBytes
}

func TextSum(text string) [32]byte { return sha256.Sum256([]byte(text)) }

// DisplayJSON is the ProseMirror tree markdown is shown as (ReadForDisplay), encoded as the JSON
// a response carries beside the stored text, or nil for text with nothing in it. The read never
// refuses, so neither does this; an encoding that fails - which only an attribute no JSON holds
// could cause - is logged and answered with nil, since a reader shown no tree falls back to the
// markdown beside it.
//
// The answer is shared, never copied: a caller marshals it into a response and must not write to
// it.
func DisplayJSON(markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	return DisplayJSONOf(TextSum(markdown), markdown, mode)
}

// DisplayJSONOf is DisplayJSON for a caller that already holds the text's sum: a read that
// hashed each of its texts once to ask the table for their stored trees (api's display tree
// reader) reads the misses through this, so the text is never hashed a second time.
//
// The sum must be TextSum of markdown. It is the key this reading is both looked up and kept
// under, so a sum of another text would answer that text's tree.
func DisplayJSONOf(sum [32]byte, markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	key := displayCacheKey{sum: sum, mode: mode}
	if tree, held := displayCache().Get(key); held {
		return tree
	}
	displayTreeBuilds.Add(1)
	tree := encodeDisplayTree(markdown, mode)
	if tree == nil {
		return nil
	}
	keepDisplayTree(key, tree)
	return tree
}

// DisplayTreeToStore is the tree DisplayJSON answers, for a caller that is storing it rather
// than serving it (texttrees). It answers the cache's bytes where the cache holds that reading
// already, and reads the markdown where it does not; it never puts what it read into the cache.
//
// Reading the cache and filling it are not the same thing. A write is no reader - the cache
// holds the trees readers were served, and filling it with the tree of every text written would
// make one writer's long document the eviction of the bodies a hundred readers are re-reading,
// which is what TestARoomFedOnlyByAgentWritesKeepsMemoryWithinTheBound measures - but taking a
// tree the cache already holds evicts nothing and holds nothing new.
//
// It counts no build either (DisplayTreeBuilds), on a hit or on a miss, since no response was
// read to make it.
func DisplayTreeToStore(markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	if tree, held := displayCache().Get(displayCacheKey{sum: TextSum(markdown), mode: mode}); held {
		return tree
	}
	return encodeDisplayTree(markdown, mode)
}

func encodeDisplayTree(markdown string, mode DisplayMode) json.RawMessage {
	tree, err := json.Marshal(ReadForDisplay(markdown, mode).toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil
	}
	return tree
}

// HeldDisplayTree is the display tree this process already holds of the text whose SHA-256 is
// sum, read in mode, and whether it holds one at all. It is the key DisplayJSONOf looks that
// reading up under (displayCacheKey), which is the key the stored trees are keyed by too, so a
// caller holding the sum asks without the text and without hashing it again.
//
// A caller asks this to leave a text out of a read it would otherwise make - the query of the
// stored trees a request's display tree reader runs - so the answer is about this process alone
// and says nothing about the table. It marks the entry used, as the shaping that follows does.
func HeldDisplayTree(sum [32]byte, mode DisplayMode) (json.RawMessage, bool) {
	return displayCache().Get(displayCacheKey{sum: sum, mode: mode})
}

// PutStoredDisplayTree puts a tree this process did not read - the text_trees row of the text
// whose sum is sum, read in mode and read back by a reader that is about to answer it
// (texttrees) - into the display cache, so the DisplayJSON that follows answers these bytes and
// reads no markdown.
//
// The cache is the first of two levels: the trees this process has already served stand in front
// of the table, so a hot list - an issue's comments re-read on every event of it - costs neither
// a query nor a read, and only a text no reader of this process has seen yet costs the query.
//
// It counts no build (DisplayTreeBuilds): whichever process stored the row did the reading, and
// this one copied the bytes. That is what lets a test assert that a comment list read after a
// restart built nothing.
//
// The caller passes the sum it read the row under (TextSum), the same key it asked the table
// with, so a read of a list hashes each of its texts once rather than once a level. An empty
// text has no tree and no row, so no caller holds a sum to put for one, and a row holding no
// bytes is no tree either and is ignored: nothing a caller passes can shadow a reading with
// nothing.
//
// The tree is kept as it is handed over and charged its array's capacity (displayCacheEntrySize),
// so the caller hands over an array of its own grown by append, as texttrees.Table.ReadKeys does.
func PutStoredDisplayTree(sum [32]byte, mode DisplayMode, tree json.RawMessage) {
	if len(tree) == 0 {
		return
	}
	keepDisplayTree(displayCacheKey{sum: sum, mode: mode}, tree)
}

var displayTreeBuilds atomic.Uint64

// DisplayTreeBuilds is how many display trees of a stored text this process has read since it
// started: one for every DisplayJSON the cache could not answer, which is every call that reads
// the markdown. A caller served a tree from elsewhere - a stored tree, once there is a table of
// them - calls DisplayJSON at all only on a miss, so a test that reads a comment list after a
// restart holds this number where it stood, which is the proof that the trees the response
// carried were stored rather than read.
//
// A read whose encoding then fails counts all the same: the number is the reading work a
// response cost, and that work was done whether or not a tree came out of it.
//
// A snippet is no build (DisplaySnippetJSON). Its tree is cut fresh for one query, stored by
// nobody and keyed by no version, so counting it would move a number whose only question is
// whether a stored text had to be read again.
func DisplayTreeBuilds() uint64 { return displayTreeBuilds.Load() }

// DisplayHighlightMark is the mark DisplaySnippetJSON puts over what a search matched. It is a
// mark of the display tree alone: no document stores it, no write accepts it, and it is not in
// markTypes, which is the schema of what Dispatch keeps.
const DisplayHighlightMark = "searchHighlight"

// DisplaySnippetJSON is the display tree of a search hit's snippet: markdown, the snippet already
// read out of its source and balanced where it is a cut (SearchSnippet), read for display as it
// stands in mode, the mode of the text it was cut from (texttrees.ModeOfKind), with
// DisplayHighlightMark over every range the sentinels start and stop named. It does not balance
// the markdown again: SearchSnippet, reading in the same mode, decided where the snippet is a cut
// and where it is code, which no balancing of the snippet alone can see. The sentinels ride
// through the read rather than being taken out before it, because they are private-use
// characters, which the parser reads as ordinary word characters and leaves in the text nodes
// they fall in: a tree walk then has their exact places, where an offset into the markdown would
// have had to survive both the snippet's reading and the parse. The same reading leaves the ones
// the query matched in an address or a caption in the attribute they fall in, and the walk takes
// those out (highlightSnippet). Under DisplayBody, any sentinels inside an HTML comment are
// dropped with that comment before the highlight walk runs; because ts_headline marks one word at
// a time, a start and its stop stand together inside the comment and never leave the walk's
// highlight state unbalanced (the same invariant highlightSnippet relies on when stripping
// attributes).
//
// The snippet is read fresh rather than from the cache: every query cuts its own headline, so a
// cached snippet would be a tree nothing asks for again, taking the room of a body many readers
// do share.
func DisplaySnippetJSON(markdown, start, stop string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	tree := ReadForDisplay(markdown, mode)
	highlightSnippet(tree, start, stop, false)
	encoded, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: search snippet tree encoding failed", "error", err)
		return nil
	}
	return encoded
}

func highlightSnippet(node *Node, start, stop string, inside bool) (bool, int) {
	if node == nil {
		return inside, 0
	}
	strip := func(value string) string { return stripSentinels(value, start, stop) }
	node.Attrs, _ = node.Attrs.mapStrings(node.Type, true, strip)
	node.Marks = marksWithoutSentinels(node.Marks, strip)
	if node.Type == "text" {
		return inside, 0
	}
	var rewritten []*Node
	marks := 0
	for _, child := range node.Children {
		if child == nil {
			continue
		}
		var marked int
		if value := attrsOf[HTMLAttrs](child.Attrs.Core).Value.Value(); child.Type == "html" && holdsSentinel(value, start, stop) {
			rewritten, inside, marked = appendHTMLHighlightRuns(rewritten, value, start, stop, inside)
			marks += marked
			continue
		}
		if child.Type != "text" {
			inside, marked = highlightSnippet(child, start, stop, inside)
			marks += marked
			rewritten = append(rewritten, child)
			continue
		}
		child.Attrs, _ = child.Attrs.mapStrings(child.Type, true, strip)
		child.Marks = marksWithoutSentinels(child.Marks, strip)
		rewritten, inside, marked = appendHighlightRuns(rewritten, child, start, stop, inside)
		marks += marked
	}
	node.Children = rewritten
	return inside, marks
}

func marksWithoutSentinels(marks []Mark, strip func(string) string) []Mark {
	var cleaned []Mark
	for index, mark := range marks {
		attrs, changed := mark.Attrs.mapStrings(mark.Type, true, strip)
		if !changed {
			continue
		}
		if cleaned == nil {
			cleaned = slices.Clone(marks)
		}
		cleaned[index].Attrs = attrs
	}
	if cleaned == nil {
		return marks
	}
	return cleaned
}

func holdsSentinel(value, start, stop string) bool {
	return strings.Contains(value, start) || strings.Contains(value, stop)
}

func stripSentinels(value, start, stop string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, start, ""), stop, "")
}

type sentinelRuns struct {
	rest, start, stop string
	inside            bool
	marks             int
}

func (runs *sentinelRuns) next() (run string, inside, ok bool) {
	for runs.rest != "" {
		at, sentinel := len(runs.rest), ""
		for _, mark := range [...]string{runs.start, runs.stop} {
			if mark == "" {
				continue
			}
			if found := strings.Index(runs.rest, mark); found >= 0 && found < at {
				at, sentinel = found, mark
			}
		}
		run, inside = runs.rest[:at], runs.inside
		runs.rest = runs.rest[at+len(sentinel):]
		if sentinel != "" {
			runs.inside = sentinel == runs.start
			if runs.inside {
				runs.marks++
			}
		}
		if run != "" {
			return run, inside, true
		}
	}
	return "", runs.inside, false
}

func appendHighlightRuns(into []*Node, text *Node, start, stop string, inside bool) ([]*Node, bool, int) {
	if !strings.Contains(text.Text, start) && !strings.Contains(text.Text, stop) {
		if inside {
			text.Marks = highlighted(text.Marks)
		}
		return append(into, text), inside, 0
	}
	runs := sentinelRuns{rest: text.Text, start: start, stop: stop, inside: inside}
	for run, marked, ok := runs.next(); ok; run, marked, ok = runs.next() {
		node := &Node{Type: "text", Attrs: text.Attrs, Text: run, Marks: text.Marks}
		if marked {
			node.Marks = highlighted(text.Marks)
		}
		into = append(into, node)
	}
	return into, runs.inside, runs.marks
}

func appendHTMLHighlightRuns(into []*Node, value, start, stop string, inside bool) ([]*Node, bool, int) {
	runs := sentinelRuns{rest: value, start: start, stop: stop, inside: inside}
	for run, marked, ok := runs.next(); ok; run, marked, ok = runs.next() {
		if marked {
			into = append(into, &Node{Type: "text", Text: run, Marks: []Mark{{Type: DisplayHighlightMark}}})
		} else {
			into = append(into, &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(run)}}})
		}
	}
	return into, runs.inside, runs.marks
}

func highlighted(marks []Mark) []Mark {
	out := make([]Mark, len(marks), len(marks)+1)
	copy(out, marks)
	return append(out, Mark{Type: DisplayHighlightMark})
}

type displayCacheKey struct {
	sum  [sha256.Size]byte
	mode DisplayMode
}

var displayCache = sync.OnceValue(func() *bytelru.Cache[displayCacheKey, json.RawMessage] {
	return bytelru.New[displayCacheKey, json.RawMessage](displayCacheBound())
})

const displayCacheEntryBytes = 320

func keepDisplayTree(key displayCacheKey, tree json.RawMessage) {
	displayCache().PutSize(key, tree, displayCacheEntrySize(tree))
}

func displayCacheEntrySize(tree json.RawMessage) int64 {
	return int64(cap(tree)) + int64(unsafe.Sizeof(displayCacheKey{})) + displayCacheEntryBytes
}
