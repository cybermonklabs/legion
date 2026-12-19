// Package memorybudget sizes the caches a Dispatch process keeps in memory from the memory the
// process may use. A fixed bound that suits a 4 GiB pod holds the lists of a few large issues in a
// 24 GiB one, where every read past them goes back to the database; a share of the limit holds
// what the pod can afford.
package memorybudget

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// Ceiling caps each Dispatch cache's share so larger processes still leave room for other work.
const Ceiling = 1 << 30

// Divisor sets each cache's share of the process's memory: one sixteenth.
const Divisor = 16

// cgroupMemoryMax is the memory limit of the process's own cgroup under cgroup v2, which a
// container sees at its cgroup's root.
const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

// Limit is the memory this process may use: its Go memory limit where one is set (GOMEMLIMIT, or
// debug.SetMemoryLimit before the first call), else its cgroup's memory.max, else 0 for none
// known. A deployment sets the container's memory limit and no GOMEMLIMIT, and the server's boot
// sets its Go memory limit to 90% of that container limit before it sizes a cache (cmd/dispatch's
// setGoMemoryLimit), so a serving process reads that Go limit, and the cgroup where none is set.
func Limit() int64 {
	return limitOf(debug.SetMemoryLimit(-1), func() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) })
}

// limitOf is Limit given the Go memory limit and the read of memory.max.
func limitOf(goLimit int64, readCgroup func() ([]byte, error)) int64 {
	if goLimit != math.MaxInt64 {
		return goLimit
	}
	read, err := readCgroup()
	if err != nil {
		return 0
	}
	// memory.max holds a number of bytes, or "max" for a cgroup with no limit.
	bytes, err := strconv.ParseInt(strings.TrimSpace(string(read)), 10, 64)
	if err != nil || bytes <= 0 {
		return 0
	}
	return bytes
}

// Share is a cache's bound in a process that may use limit bytes: limit / Divisor, at least floor
// and at most ceiling, and floor where no limit is known.
func Share(limit, floor, ceiling int64) int64 {
	if limit <= 0 {
		return floor
	}
	return min(max(limit/Divisor, floor), ceiling)
}
