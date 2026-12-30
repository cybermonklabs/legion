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

const DisplayCacheBytes = 64 << 20

var displayCacheBound = sync.OnceValue(func() int64 {
	return memorybudget.Share(memorybudget.Limit(), DisplayCacheBytes, memorybudget.Ceiling)
})

func DisplayTreeLongestKept() int {
	return int(displayCacheBound()) - int(unsafe.Sizeof(displayCacheKey{})) - displayCacheEntryBytes
}

func TextSum(text string) [32]byte { return sha256.Sum256([]byte(text)) }

func DisplayJSON(markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	return DisplayJSONOf(TextSum(markdown), markdown, mode)
}

func DisplayJSONOf(sum [32]byte, markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	tree, schema, err := UnderOneSchema(func(schema Schema) (json.RawMessage, error) {
		return DisplayJSONUnder(schema, sum, markdown, mode), nil
	})
	if err != nil {
		return nil
	}
	PutStoredDisplayTreeUnder(schema, sum, mode, tree)
	return tree
}

func DisplayTreeToStore(markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" {
		return nil
	}
	tree, _, err := UnderOneSchema(func(schema Schema) (json.RawMessage, error) {
		if tree, held := HeldDisplayTreeUnder(schema, TextSum(markdown), mode); held {
			return tree, nil
		}
		return encodeDisplayTree(markdown, mode), nil
	})
	if err != nil {
		return nil
	}
	return tree
}

func encodeDisplayTree(markdown string, mode DisplayMode) json.RawMessage {
	tree, err := json.Marshal(ReadForDisplay(markdown, mode).toDisplayJSON())
	if err != nil {
		slog.Warn("dispatch: display tree encoding failed", "error", err)
		return nil
	}
	return tree
}

func HeldDisplayTree(sum [32]byte, mode DisplayMode) (json.RawMessage, bool) {
	return HeldDisplayTreeUnder(ServedSchema(), sum, mode)
}

// HeldDisplayTreeUnder reads only a tree made under the captured effective schema.
func HeldDisplayTreeUnder(schema Schema, sum [32]byte, mode DisplayMode) (json.RawMessage, bool) {
	return displayCache().Get(displayCacheKey{sum: schema.DisplaySum(sum), mode: mode})
}

func PutStoredDisplayTree(sum [32]byte, mode DisplayMode, tree json.RawMessage) {
	PutStoredDisplayTreeUnder(ServedSchema(), sum, mode, tree)
}

// PutStoredDisplayTreeUnder labels a stored reading with the schema used to find it.
func PutStoredDisplayTreeUnder(schema Schema, sum [32]byte, mode DisplayMode, tree json.RawMessage) {
	if len(tree) == 0 || ServedSchema() != schema {
		return
	}
	keepDisplayTree(displayCacheKey{sum: schema.DisplaySum(sum), mode: mode}, tree)
}

// DisplayJSONUnder builds under the current manifest without keeping its result. The caller
// checks its captured schema before publishing or keeping the resulting bytes.
func DisplayJSONUnder(schema Schema, sum [32]byte, markdown string, mode DisplayMode) json.RawMessage {
	if markdown == "" || ServedSchema() != schema {
		return nil
	}
	if tree, held := HeldDisplayTreeUnder(schema, sum, mode); held {
		return tree
	}
	displayTreeBuilds.Add(1)
	tree := encodeDisplayTree(markdown, mode)
	return tree
}

var displayTreeBuilds atomic.Uint64

func DisplayTreeBuilds() uint64 { return displayTreeBuilds.Load() }

const DisplayHighlightMark = "searchHighlight"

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
