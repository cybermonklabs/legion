//go:build testhooks

package memorybudget

import (
	"fmt"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// LimitEnv, set in a testhooks build, is the memory limit in bytes that Limit reports in place of
// the Go limit and the cgroup's. The memory tests set production's limit with it, so that a test
// server sizes what it holds as production's process does on a runner that states no limit.
const LimitEnv = "DISPATCH_TEST_MEMORY_LIMIT_BYTES"

func limitForTest() (int64, bool) {
	raw, set := os.LookupEnv(LimitEnv)
	if !set {
		return 0, false
	}
	limit, read := text.Digits(raw)
	if !read || limit == 0 {
		panic(fmt.Sprintf("%s=%q: want a positive number of bytes", LimitEnv, raw))
	}
	return limit, true
}
