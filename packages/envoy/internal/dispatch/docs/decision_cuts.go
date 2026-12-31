package docs

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/decisionread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// kept for one release: decisions-step
type decisionCut struct {
	text  string
	sum   string
	start int
	alone bool
}

// kept for one release: decisions-step
type sectionKey struct {
	heading    string
	occurrence int
}

// kept for one release: decisions-step
func decisionCuts(markdown string) (cuts map[sectionKey]decisionCut, read bool) {
	outline, err := pmdoc.RenderingOutline(markdown)
	if err != nil {
		return map[sectionKey]decisionCut{}, false
	}
	typed := outline.TypedBlocks
	cuts = map[sectionKey]decisionCut{}
	seen := map[string]int{}
	type section struct {
		key    sectionKey
		level  int
		start  int
		within int
	}
	var open *section
	inReplaced := false
	var holders []int
	next := 0
	ended := func(closing, separator int) int {
		end := closing
		for end > open.start && closing-end < separator {
			char := markdown[end-1]
			if char != '\n' && (char != '\r' || end < len(markdown) && markdown[end] == '\n') {
				break
			}
			end--
		}
		return end
	}
	closeAt := func(closing, separator, containerEnd int) {
		if open == nil {
			return
		}
		end := ended(closing, separator)
		holders = holders[:0]
		for index := open.within; index >= 0; index = typed[index].Within {
			holders = append(holders, index)
		}
		for index := len(holders) - 1; index >= 0; index-- {
			if end == typed[holders[index]].End {
				end = strings.LastIndexAny(markdown[:end], "\r\n")
			}
		}
		end = max(end, containerEnd)
		for next < len(typed) && typed[next].Start <= open.start {
			next++
		}
		for ; next < len(typed) && typed[next].Start < closing; next++ {
			end = max(end, typed[next].End)
		}
		text := markdown[open.start:end]
		cuts[open.key] = decisionCut{
			text:  text,
			sum:   decisionread.TextSum(text),
			start: open.start,
			alone: open.within == -1 || end <= typed[open.within].End,
		}
		open = nil
	}
	for _, at := range outline.Headings {
		line := markdown[at.Start:]
		if end := strings.IndexAny(line, "\r\n"); end >= 0 {
			line = line[:end]
		}
		level, heading := markdownHeading(line)
		if level == 0 {
			continue
		}
		if open != nil && level <= open.level {
			closeAt(at.LineStart, len("\n\n"), at.ContainerEnd)
		}
		if level <= 2 {
			inReplaced = level == 2 && heading == replacedPartTitle
		}
		if open == nil && at.ContainerEnd < 0 && opensDecisionSection(level, inReplaced) {
			occurrence := seen[heading]
			seen[heading] = occurrence + 1
			open = &section{
				key:    sectionKey{heading: heading, occurrence: occurrence},
				level:  level,
				start:  at.LineStart,
				within: at.Within,
			}
		}
	}
	closeAt(len(markdown), len("\n"), -1)
	return cuts, true
}

// kept for one release: decisions-step
func markdownHeading(line string) (int, string) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, ""
	}
	return level, strings.TrimSpace(line[level:])
}
