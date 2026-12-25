package marks

import (
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Visibility is the record's visibility for a mark of owner and binding from the session's live
// contexts: where every context whose decoded authority names owner and binding shares one
// project list of at most native.MarkProjectsMax keys, that list, an empty one included; unknown
// where the lists differ, where a live context is void or unanswered, where the list is longer, or
// where no context matches.
func Visibility(owner string, binding uint64, contexts []Authority) native.Visibility {
	var shared []string
	matched := false
	for _, auth := range contexts {
		d, ok := auth.(Decoded)
		if !ok {
			return native.Visibility{}
		}
		if d.Owner() != owner || d.BindingGeneration() != binding {
			continue
		}
		list := slices.Compact(slices.Sorted(slices.Values(d.Projects())))
		if matched && !slices.Equal(list, shared) {
			return native.Visibility{}
		}
		shared, matched = list, true
	}
	if !matched || len(shared) > native.MarkProjectsMax {
		return native.Visibility{}
	}
	return native.Visibility{Known: true, Projects: append([]string{}, shared...)}
}
