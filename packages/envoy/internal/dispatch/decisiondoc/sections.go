// Package decisiondoc interprets sections of an issue's decisions document.
package decisiondoc

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	// DocumentName is the fallback when no document has the decisions role's slug.
	DocumentName = "decisions.md"
	// ReplacedHeading holds replaced decisions as its own ### sections; it is not a decision.
	ReplacedHeading = "Replaced"
	// unsurePrefix opens the paragraph that marks a decision unsure.
	unsurePrefix = "Unsure:"
)

// RoleSlug is the slug by which a reference first looks up the decisions document.
func RoleSlug() string { return model.RoleDocumentSlugs[model.ArtifactRoleDecisions] }

// Section is one decision. Its heading is at FirstBlock and its members are
// blocks[FirstBlock:AfterBlock] in the order Walk gives the blocks. Start and End are the
// heading's start and the furthest end of any member in the markdown. ClosedAt is where
// the heading that closes the section starts (or len(markdown) at the end of the document).
type Section struct {
	Heading    string
	Replaced   bool
	Unsure     bool
	FirstBlock int
	AfterBlock int
	Start      int
	End        int
	ClosedAt   int
}

// Walk cuts canonical markdown into each ## section outside ## Replaced and each ### section
// under it, up to the next heading of the same level or higher. It sorts blocks in place by
// where they start. A member can extend beyond ClosedAt if it contains the closing heading.
func Walk(markdown string, blocks []model.ArtifactBlock) []Section {
	slices.SortStableFunc(blocks, func(a, b model.ArtifactBlock) int { return cmp.Compare(a.From, b.From) })
	var sections []Section
	var current Section
	level := 0
	inReplaced := false
	for index, block := range blocks {
		depth, title := headingOf(markdown, block)
		if depth > 0 {
			if level != 0 && depth <= level {
				current.AfterBlock, current.ClosedAt = index, block.From
				sections = append(sections, current)
				level = 0
			}
			if depth <= 2 {
				inReplaced = depth == 2 && title == ReplacedHeading
			}
			if level == 0 {
				if IsHeading(depth, inReplaced) {
					current = Section{Heading: title, Replaced: inReplaced, FirstBlock: index, Start: block.From, End: block.To}
					level = depth
				}
				continue
			}
		}
		if level == 0 {
			continue
		}
		current.End = max(current.End, block.To)
		if block.Type == "paragraph" &&
			strings.HasPrefix(strings.TrimSpace(SliceMarkdown(markdown, block.From, block.To)), unsurePrefix) {
			current.Unsure = true
		}
	}
	if level != 0 {
		current.AfterBlock, current.ClosedAt = len(blocks), len(markdown)
		sections = append(sections, current)
	}
	return sections
}

// IsHeading reports whether a heading of this level opens a decision.
func IsHeading(level int, inReplaced bool) bool {
	if inReplaced {
		return level == 3
	}
	return level == 2
}

func headingOf(markdown string, block model.ArtifactBlock) (int, string) {
	if block.Type != "heading" {
		return 0, ""
	}
	text := strings.TrimSpace(SliceMarkdown(markdown, block.From, block.To))
	level := 0
	for level < len(text) && text[level] == '#' {
		level++
	}
	if level == 0 {
		return 0, ""
	}
	return level, strings.TrimSpace(text[level:])
}

// SliceMarkdown returns markdown[from:to], or "" when the block range is outside the markdown.
func SliceMarkdown(markdown string, from, to int) string {
	if from < 0 || to > len(markdown) || from > to {
		return ""
	}
	return markdown[from:to]
}

// ByteRange is a half-open range in the document's markdown.
type ByteRange struct{ From, To int }

// Ranges returns the section's text ranges for scoring. A block that contains the heading that
// closes the section is cut at the start of that heading's line, so it lends no words to the
// preceding decision. Pass blocks in the order Walk gave them.
func (s Section) Ranges(markdown string, blocks []model.ArtifactBlock) []ByteRange {
	closing := s.ClosedAt
	if closing < len(markdown) {
		closing = strings.LastIndexByte(markdown[:closing], '\n') + 1
	}
	var held []ByteRange
	for _, block := range blocks[s.FirstBlock:s.AfterBlock] {
		if to := min(block.To, closing); to > block.From {
			held = appendRange(markdown, held, ByteRange{From: block.From, To: to}, true)
		}
	}
	return held
}

// MergeByteRanges merges ranges sorted by From in place. Ranges that overlap or touch are
// merged, and with acrossBlank, so are those separated by whitespace alone.
func MergeByteRanges(markdown string, ranges []ByteRange, acrossBlank bool) []ByteRange {
	merged := ranges[:0]
	for _, next := range ranges {
		merged = appendRange(markdown, merged, next, acrossBlank)
	}
	return merged
}

func appendRange(markdown string, merged []ByteRange, next ByteRange, acrossBlank bool) []ByteRange {
	if last := len(merged) - 1; last >= 0 && (next.From <= merged[last].To ||
		acrossBlank && strings.TrimSpace(markdown[merged[last].To:next.From]) == "") {
		merged[last].To = max(merged[last].To, next.To)
		return merged
	}
	return append(merged, next)
}
