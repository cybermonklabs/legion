package textout

import "os"

// PlantedUnchecked is the acceptance run's planted finding: errcheck flags its unchecked Close,
// which the base does not have. The next commit reverts it.
func PlantedUnchecked(f *os.File) {
	f.Close()
}
