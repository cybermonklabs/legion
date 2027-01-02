package mentions

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Names is what a text writes that can lead somewhere, its addresses and its bare names, as a search of
// the text alone finds it. Mentions then asks a Resolver where the bare ones and the short ids lead. The
// zero Names is of no text.
type Names struct {
	body    string
	located []text.Located
	bare    []bareMention
}

func SearchNames(body string, origins text.Origins) Names {
	spans := text.ReferenceSpans(body)
	located, code := text.ExtractSpans(body, origins, spans, true)
	bare := bareCandidates(body, spans)
	for index := range bare {
		bare[index].inCode = text.InCode(code, bare[index].offset)
	}
	return Names{body: body, located: located, bare: bare}
}

// Body is the text that was searched.
func (n Names) Body() string { return n.body }

// Edited is SearchNames of body, a later text of the same document, which searches only the blocks that
// changed. ends is where each top-level block of body ends, or nil, and then it searches the whole text.
// Both texts have to read back as their documents: a block of such a text leaves nothing open, so the
// text around it decides nothing in it.
func (n Names) Edited(body string, ends []uint32, origins text.Origins) Names {
	changed := changedIn(n.body, body, ends)
	read := SearchNames(body[changed.from:changed.to], origins)
	return Names{
		body:    body,
		located: spliced(n.located, read.located, changed, func(item *text.Located) *int { return &item.Offset }),
		bare:    spliced(n.bare, read.bare, changed, func(item *bareMention) *int { return &item.offset }),
	}
}

type changedText struct{ from, to, moved int }

func changedIn(before, after string, ends []uint32) changedText {
	changed := changedText{to: len(after), moved: len(after) - len(before)}
	for _, end := range ends {
		// With the byte behind it, which shows that the block ends there in both texts.
		behind := int(end) + 1
		if behind > min(len(before), len(after)) || before[changed.from:behind] != after[changed.from:behind] {
			break
		}
		changed.from = int(end)
	}
	for _, end := range slices.Backward(ends) {
		at := int(end)
		if min(at, at-changed.moved) < changed.from || before[at-changed.moved:changed.to-changed.moved] != after[at:changed.to] {
			break
		}
		changed.to = at
	}
	return changed
}

func spliced[T any](before, read []T, changed changedText, offset func(*T) *int) []T {
	first := func(at int) int {
		index, _ := slices.BinarySearchFunc(before, at, func(item T, at int) int { return *offset(&item) - at })
		return index
	}
	kept := first(changed.from)
	after := slices.Concat(before[:kept], read, before[first(changed.to-changed.moved):])
	for index := range after[kept:] {
		if index < len(read) {
			*offset(&after[kept+index]) += changed.from
		} else {
			*offset(&after[kept+index]) += changed.moved
		}
	}
	return after
}

// Mentions is every reference of the text and where it leads.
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
