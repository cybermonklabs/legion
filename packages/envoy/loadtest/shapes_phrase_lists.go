package main

import (
	"fmt"
	"strings"
)

func (s *searchRecord) phraseReading() *searchPhraseReading {
	if s == nil || s.Quotes == nil {
		return nil
	}
	return s.Quotes.Reading
}

func phraseListDifferences(sum shapesSummary) (differ []string) {
	var runs []shapeRun
	for _, s := range sum.Shapes {
		runs = append(runs, s.Runs...)
	}
	for _, c := range sum.Controls {
		runs = append(runs, c.shapeRun)
	}
	first := map[string]shapeRun{}
	for _, r := range runs {
		if r.Phrases == nil {
			continue
		}
		key := recallKey(r.Record.checkedCopy(), r.Record.DumpSnapshot)
		ref, known := first[key]
		if !known {
			first[key] = r
			continue
		}
		if r.Phrases.ListSHA256 != ref.Phrases.ListSHA256 {
			differ = append(differ, fmt.Sprintf("%s and %s, of the copy %s: %d of %d samples weighed, and %d of %d", r.Dir, ref.Dir, r.Record.checkedCopy(),
				r.Phrases.Samples, r.Phrases.Planned, ref.Phrases.Samples, ref.Phrases.Planned))
		}
	}
	return differ
}

func writeShapePhraseLists(b *strings.Builder, sum shapesSummary) {
	differ := phraseListDifferences(sum)
	if len(differ) == 0 {
		return
	}
	b.WriteString("\n## Runs of one copy that searched for different phrases\n\nSo their searches with quotes do not compare the shapes on the same texts.\n\n")
	for _, line := range differ {
		fmt.Fprintf(b, "- %s\n", line)
	}
}
