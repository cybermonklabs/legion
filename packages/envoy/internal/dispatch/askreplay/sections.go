package askreplay

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/decisiondoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Section is one decision of a decisions.md version, as the ask repeat check's decisions arm reads
// it: its heading, its occurrence among the sections of that heading in the version (0 for the
// first), whether it is a ### section under ## Replaced, and its text as the parts the score reads.
type Section struct {
	Heading    string
	Occurrence int
	Replaced   bool
	Pieces     []string
}

// Text is the section's pieces, each on lines of its own.
func (s Section) Text() string { return strings.Join(s.Pieces, "\n\n") }

// DecisionSections uses the live check's walk to cut a stored version into decision sections.
// The export has already removed withheld blocks, so this read needs no visibility filter.
func DecisionSections(markdown string) ([]Section, error) {
	rendered, blocks, err := pmdoc.StoredRenderingBlocks(markdown)
	if err != nil {
		return nil, err
	}
	walks := decisiondoc.Walk(rendered, blocks)
	seen := map[string]int{}
	sections := make([]Section, 0, len(walks))
	for _, walk := range walks {
		occurrence := seen[walk.Heading]
		seen[walk.Heading] = occurrence + 1
		held := walk.Ranges(rendered, blocks)
		pieces := make([]string, len(held))
		for index, at := range held {
			pieces[index] = rendered[at.From:at.To]
		}
		sections = append(sections, Section{Heading: walk.Heading, Occurrence: occurrence, Replaced: walk.Replaced, Pieces: pieces})
	}
	return sections, nil
}
