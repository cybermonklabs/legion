package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// missingSources names each source of a stamped table that gives it no keys: the registry lacks the source, or its own
// keys come with another change. A stamp leaves such a source out without a word, and its rows then count as filled, so
// neither the key fill nor a later stamp of the source brings them what they lack.
func (l RowSecurityList) missingSources() []string {
	var missing []string
	for _, name := range slices.Sorted(maps.Keys(l)) {
		table := l[name]
		if !table.installed() || len(table.CustomKeyColumns) != 0 {
			continue
		}
		for _, edge := range table.edges() {
			if _, found := l[edge.Table]; !found {
				missing = append(missing, name+" from "+edge.Table+", which has no class")
			} else if !l.gives(edge) {
				missing = append(missing, name+" from "+edge.Table+", which holds no keys")
			}
		}
	}
	return slices.Compact(missing)
}

func (l RowSecurityList) refuseMissingSources() error {
	if missing := l.missingSources(); len(missing) != 0 {
		return fmt.Errorf("row security: these tables take keys that nothing gives them: %s", strings.Join(missing, "; "))
	}
	return nil
}
