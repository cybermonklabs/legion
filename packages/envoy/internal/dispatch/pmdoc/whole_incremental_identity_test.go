package pmdoc

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

func (a parityAnswer) renamed(names map[string]string, minted string) parityAnswer {
	count := 0
	for _, offset := range a.offsets {
		if _, named := names[offset.ID]; !named && strings.HasPrefix(offset.ID, minted+"-") {
			count++
			names[offset.ID] = fmt.Sprintf("%s#%d", minted, count)
		}
	}
	if len(names) == 0 {
		return a
	}
	ids := slices.SortedFunc(maps.Keys(names), func(left, right string) int {
		return len(right) - len(left)
	})
	pairs := make([]string, 0, 2*len(ids))
	for _, id := range ids {
		pairs = append(pairs, id, names[id])
	}
	replace := strings.NewReplacer(pairs...).Replace
	a.offsets = slices.Clone(a.offsets)
	for index := range a.offsets {
		if name, held := names[a.offsets[index].ID]; held {
			a.offsets[index].ID = name
		}
	}
	a.records = slices.Clone(a.records)
	for index := range a.records {
		a.records[index] = replace(a.records[index])
	}
	a.found, a.refusal, a.verdict, a.stored, a.markdown = replace(a.found), replace(a.refusal), replace(a.verdict), replace(a.stored), replace(a.markdown)
	return a
}
