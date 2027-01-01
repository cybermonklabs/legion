package docs

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// LOCK_HOLDS_BATCH names the sizes of a batch that TestMeasureLockHolds measures, each of them. When it is not set,
// the test begins with the default size.
func init() {
	lockBatches = lockBatchSizes{
		sizes: func(t *testing.T) (sizes []int, all bool) {
			t.Helper()
			names := strings.FieldsFunc(os.Getenv("LOCK_HOLDS_BATCH"), func(r rune) bool { return r == ' ' || r == ',' })
			for _, name := range names {
				size, err := strconv.Atoi(name)
				if err != nil || size < 1 {
					t.Fatalf("LOCK_HOLDS_BATCH names %q, want a whole number of 1 or more", name)
				}
				sizes = append(sizes, size)
			}
			if len(sizes) > 0 {
				return sizes, true
			}
			return []int{defaultBlockBatchSize, defaultBlockBatchSize / 2, defaultBlockBatchSize / 4}, false
		},
		set: func(service *Service, size int) { service.blockBatchSize = size },
	}
}
