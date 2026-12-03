package askreplay

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Section is one decision of a decisions.md version, as the ask repeat check's decisions arm reads
// it (api/ask_repeat_decisions.go askRepeatDecisionSections): its heading, its occurrence among
// the sections of that heading in the version (0 for the first), whether it is a `###` section
// under `## Replaced`, and its text as the parts the score reads.
type Section struct {
	Heading    string
	Occurrence int
	Replaced   bool
	// Pieces are the section's text: each of its blocks, those between which only blanks stand
	// merged into one piece, and a block that runs past the heading that closes the section (a
	// list, a quote or a typed block holding that heading) cut at the start of that heading's
	// line, so no word past it is the section's.
	Pieces []string
}

// Text is the section's pieces, each on lines of its own.
func (s Section) Text() string { return strings.Join(s.Pieces, "\n\n") }

// replacedHeading is the section that holds replaced decisions (api/decisions.go); its own `###`
// sections are the replaced ones, and it is no decision itself.
const replacedHeading = "Replaced"

// DecisionSections cuts a decisions.md version into its sections as the decisions arm cuts the
// version it scores: the markdown parsed as a stored rendering and rendered with its block offsets
// (askRepeatDecisionRendering), and its blocks walked as the Decisions view walks them
// (decisionSectionsIn): each `##` heading outside `## Replaced`, and each `###` heading under it,
// with every block after it up to the next heading of its level or higher. The export cut every
// withheld block out of the version already, so every block left is the section's.
func DecisionSections(markdown string) ([]Section, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return nil, err
	}
	rendered, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		return nil, err
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	slices.SortStableFunc(blocks, func(a, b model.ArtifactBlock) int { return a.From - b.From })

	type walked struct {
		heading  string
		level    int
		replaced bool
		members  []int
		closedAt int
	}
	var walks []walked
	var current *walked
	inReplaced := false
	for index, block := range blocks {
		level, title := headingOf(rendered, block)
		if level > 0 {
			if current != nil && level <= current.level {
				current.closedAt = block.From
				walks = append(walks, *current)
				current = nil
			}
			if level <= 2 {
				inReplaced = level == 2 && title == replacedHeading
			}
			if current == nil {
				if !(inReplaced && level == 3 || !inReplaced && level == 2) {
					continue
				}
				current = &walked{heading: title, level: level, replaced: inReplaced, members: []int{index}}
				continue
			}
		}
		if current != nil {
			current.members = append(current.members, index)
		}
	}
	if current != nil {
		current.closedAt = len(rendered)
		walks = append(walks, *current)
	}

	seen := map[string]int{}
	sections := make([]Section, 0, len(walks))
	for _, walk := range walks {
		occurrence := seen[walk.heading]
		seen[walk.heading] = occurrence + 1
		closing := walk.closedAt
		if closing < len(rendered) {
			closing = strings.LastIndexByte(rendered[:closing], '\n') + 1
		}
		var held [][2]int
		for _, member := range walk.members {
			if to := min(blocks[member].To, closing); to > blocks[member].From {
				held = append(held, [2]int{blocks[member].From, to})
			}
		}
		// The ranges merged where they overlap, touch or hold only blanks between them
		// (mergeByteRanges with acrossBlank).
		var merged [][2]int
		for _, next := range held {
			if last := len(merged) - 1; last >= 0 && (next[0] <= merged[last][1] ||
				strings.TrimSpace(rendered[merged[last][1]:next[0]]) == "") {
				merged[last][1] = max(merged[last][1], next[1])
				continue
			}
			merged = append(merged, next)
		}
		pieces := make([]string, len(merged))
		for index, at := range merged {
			pieces[index] = rendered[at[0]:at[1]]
		}
		sections = append(sections, Section{Heading: walk.heading, Occurrence: occurrence, Replaced: walk.replaced, Pieces: pieces})
	}
	return sections, nil
}

// headingOf reads a block's heading level and title from its own canonical markdown, as the
// Decisions view reads it: `## Title` is level 2 with the title "Title"; a block that is no
// heading answers level 0.
func headingOf(markdown string, block model.ArtifactBlock) (int, string) {
	if block.Type != "heading" || block.From < 0 || block.To > len(markdown) || block.From > block.To {
		return 0, ""
	}
	text := strings.TrimSpace(markdown[block.From:block.To])
	level := 0
	for level < len(text) && text[level] == '#' {
		level++
	}
	if level == 0 {
		return 0, ""
	}
	return level, strings.TrimSpace(text[level:])
}
