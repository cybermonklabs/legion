package citarget

import (
	"slices"
	"strings"
)

// ConfigurationKey is the declared --config name set, not Bazel's checksum.
// ci is the common CI wrapper and is deliberately not part of this selector.
func ConfigurationKey(value string) string {
	if value == "" {
		return ""
	}
	names := strings.Fields(value)
	kept := names[:0]
	for _, name := range names {
		if name != "ci" {
			kept = append(kept, name)
		}
	}
	slices.Sort(kept)
	return strings.Join(slices.Compact(kept), " ")
}
