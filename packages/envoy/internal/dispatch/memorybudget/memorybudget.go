package memorybudget

import (
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const Ceiling = 1 << 30

const Divisor = 16

const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

func Limit() int64 {
	return limitOf(debug.SetMemoryLimit(-1), readCgroupMemoryMax)
}

func readCgroupMemoryMax() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) }

// SetFromContainer sets the Go memory limit to 90% of the container's memory limit (cgroup v2
// memory.max) when GOMEMLIMIT is not set, and answers the limit it set: 0 where GOMEMLIMIT is set
// or the container has no limit, and nothing is set.
func SetFromContainer() int64 {
	return setFromContainer(os.Getenv, debug.SetMemoryLimit, readCgroupMemoryMax)
}

func setFromContainer(getenv func(string) string, setLimit func(int64) int64, readCgroup func() ([]byte, error)) int64 {
	if getenv("GOMEMLIMIT") != "" {
		return 0
	}
	container := limitOf(math.MaxInt64, readCgroup)
	if container <= 0 {
		return 0
	}
	limit := container/10*9 + container%10*9/10
	setLimit(limit)
	return limit
}

func limitOf(goLimit int64, readCgroup func() ([]byte, error)) int64 {
	if goLimit != math.MaxInt64 {
		return goLimit
	}
	read, err := readCgroup()
	if err != nil {
		return 0
	}
	bytes, err := strconv.ParseInt(strings.TrimSpace(string(read)), 10, 64)
	if err != nil || bytes <= 0 {
		return 0
	}
	return bytes
}

func Share(limit, floor, ceiling int64) int64 {
	if limit <= 0 {
		return floor
	}
	return min(max(limit/Divisor, floor), ceiling)
}
