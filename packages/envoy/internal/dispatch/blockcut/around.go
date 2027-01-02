package blockcut

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

func (b *block) marksAround(p *paragraph, letters textparts.Range) []string {
	marks := []string{}
	for _, r := range b.runs {
		if r.in != p || r.letters.Start >= letters.Start && r.letters.End <= letters.End {
			continue
		}
		for _, mark := range r.node.Marks {
			if !slices.Contains(marks, mark.Type) {
				marks = append(marks, mark.Type)
			}
		}
	}
	return marks
}
