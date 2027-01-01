package mentions

import (
	"math"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Names is what one document's markdown writes that can lead somewhere, its addresses and its bare names,
// as a search of the text alone finds it. Mentions then asks a Resolver where the bare ones and the short
// ids lead. An edit searches the text it starts from before it locks anything, and only the blocks it
// changed after that (Edited).
type Names struct {
	body    string
	ends    []uint32
	origins text.Origins
	located []text.Located
	bare    []bareMention
}

// SearchNames searches body. ends is where each top-level block of it ends, in order, or nil where the
// text is not known to read back as the document: Edited then searches whole texts.
func SearchNames(body string, ends []uint32, origins text.Origins) Names {
	spans := text.ReferenceSpans(body)
	located, code := text.ExtractSpans(body, origins, spans, true)
	bare := bareCandidates(body, spans)
	for index := range bare {
		bare[index].inCode = text.InCode(code, bare[index].offset)
	}
	return Names{body: body, ends: ends, origins: origins, located: located, bare: bare}
}

// Searched says whether n is the answer of a search.
func (n Names) Searched() bool { return n.body != "" }

// Body is the text that was searched.
func (n Names) Body() string { return n.body }

// Edited is SearchNames of body, a later text of the same document. It searches the blocks between what
// both texts begin with and what both end with, beside one block on each side: what the text writes before
// that decides nothing in them, since a block that reads back as it was written leaves nothing open. A
// link to a person is read from the brackets around it, so a text with one is searched whole.
func (n Names) Edited(body string, ends []uint32) Names {
	changed, ok := n.changedIn(body, ends)
	if !ok {
		return SearchNames(body, ends, n.origins)
	}
	read := SearchNames(body[changed.from:changed.to], nil, n.origins)
	if slices.ContainsFunc(n.located, isPerson) || slices.ContainsFunc(read.located, isPerson) {
		return SearchNames(body, ends, n.origins)
	}
	return Names{
		body: body, ends: ends, origins: n.origins,
		located: spliced(n.located, read.located, changed, func(item *text.Located) *int { return &item.Offset }),
		bare:    spliced(n.bare, read.bare, changed, func(item *bareMention) *int { return &item.offset }),
	}
}

// changedText is a part of a text, from and to, whose names from first on are to be searched. moved is how
// much further on the text behind the part stands than it did before.
type changedText struct{ from, first, to, moved int }

func (n Names) changedIn(body string, ends []uint32) (changed changedText, ok bool) {
	if len(ends) == 0 || len(n.ends) == 0 {
		return changedText{}, false
	}
	same := sameStart(n.body, body)
	behind := sameEnd(n.body[same:], body[same:])
	changed = changedText{to: len(body), moved: len(body) - len(n.body)}
	if at, found := lastEndBefore(ends, same); found {
		if !endsAt(n.ends, at) {
			return changedText{}, false
		}
		changed.first = at
		changed.from, _ = lastEndBefore(ends, at)
	}
	if at, found := firstEndFrom(ends, len(body)-behind); found {
		if !endsAt(n.ends, at-changed.moved) {
			return changedText{}, false
		}
		if to, found := firstEndFrom(ends, at+1); found {
			changed.to = to
		}
	}
	return changed, true
}

func lastEndBefore(ends []uint32, offset int) (int, bool) {
	at, _ := slices.BinarySearch(ends, uint32(min(max(offset, 0), math.MaxUint32)))
	if at == 0 {
		return 0, false
	}
	return int(ends[at-1]), true
}

func firstEndFrom(ends []uint32, offset int) (int, bool) {
	at, _ := slices.BinarySearch(ends, uint32(min(max(offset, 0), math.MaxUint32)))
	if at == len(ends) {
		return 0, false
	}
	return int(ends[at]), true
}

func endsAt(ends []uint32, offset int) bool {
	at, found := firstEndFrom(ends, offset)
	return found && at == offset
}

func spliced[T any](before, read []T, changed changedText, offset func(*T) *int) []T {
	past := func(items []T, at int) int {
		index, _ := slices.BinarySearchFunc(items, at, func(item T, at int) int { return *offset(&item) - at })
		return index
	}
	kept, left := past(before, changed.first), past(before, changed.to-changed.moved)
	read = read[past(read, changed.first-changed.from):]
	after := make([]T, 0, kept+len(read)+len(before)-left)
	after = append(append(append(after, before[:kept]...), read...), before[left:]...)
	for index := kept; index < len(after); index++ {
		if index < kept+len(read) {
			*offset(&after[index]) += changed.from
		} else {
			*offset(&after[index]) += changed.moved
		}
	}
	return after
}

const comparedBytes = 4096

func sameStart(before, after string) int {
	at, shorter := 0, min(len(before), len(after))
	for at+comparedBytes <= shorter && before[at:at+comparedBytes] == after[at:at+comparedBytes] {
		at += comparedBytes
	}
	for at < shorter && before[at] == after[at] {
		at++
	}
	return at
}

func sameEnd(before, after string) int {
	at, shorter := 0, min(len(before), len(after))
	for at+comparedBytes <= shorter && before[len(before)-at-comparedBytes:len(before)-at] == after[len(after)-at-comparedBytes:len(after)-at] {
		at += comparedBytes
	}
	for at < shorter && before[len(before)-1-at] == after[len(after)-1-at] {
		at++
	}
	return at
}

func isPerson(item text.Located) bool { return item.Kind == "person" }

// Mentions is every reference of the text and where it leads. What n holds stays as it is, so another
// Resolver can be asked later.
func (n Names) Mentions(r Resolver) ([]text.Located, error) {
	if r == nil {
		return n.located, nil
	}
	located, err := resolvePrefixes(n.located, r)
	if err != nil || len(n.bare) == 0 {
		return located, err
	}
	keys, hasID := namesToAsk(n.bare)
	var issues map[string]bool
	if len(keys) > 0 {
		if issues, err = r.Issues(keys); err != nil {
			return nil, err
		}
	}
	var questions Questions
	if hasID {
		if questions, err = r.Questions(); err != nil {
			return nil, err
		}
	}

	resolved := make([]text.Located, 0, len(located)+len(n.bare))
	for _, item := range n.bare {
		ref, leads := text.Ref{Kind: "issue", IssueKey: item.key, ID: item.key}, item.key != "" && issues[item.key]
		if item.key == "" {
			var count int
			ref, count = questions.named(item.id)
			leads = count == 1
		}
		if !leads {
			continue
		}
		for len(located) > 0 && located[0].Offset < item.offset {
			resolved, located = append(resolved, located[0]), located[1:]
		}
		resolved = append(resolved, text.Located{Ref: ref, Offset: item.offset, InCode: item.inCode})
	}
	return append(resolved, located...), nil
}

func namesToAsk(bare []bareMention) (keys []string, hasID bool) {
	seen := map[string]struct{}{}
	for _, item := range bare {
		if item.key == "" {
			hasID = true
			continue
		}
		if _, found := seen[item.key]; !found {
			seen[item.key] = struct{}{}
			keys = append(keys, item.key)
		}
	}
	return keys, hasID
}
