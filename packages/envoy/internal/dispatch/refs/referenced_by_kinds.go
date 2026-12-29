package refs

import (
	"maps"
	"slices"
)

// Names is each kind the set holds, sorted: a kind the list it was parsed from named that this
// build reads, never a member it skipped.
func (kinds ReferencedByKinds) Names() []string {
	return slices.Sorted(maps.Keys(kinds.held))
}
