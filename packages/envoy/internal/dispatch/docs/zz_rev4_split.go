//go:build testhooks

package docs

import "time"

// splitWork times one part of an edit. The answered function reports the microseconds to
// CountStoredWorkForTest, as the kind "split-" and the part's name.
func splitWork(part string) func() {
	start := time.Now()
	return func() {
		countStoredWork(StoredWorkKind("split-"+part), int(time.Since(start).Microseconds()))
	}
}

func splitCount(part string) { countStoredWork(StoredWorkKind("split-"+part), 1) }
