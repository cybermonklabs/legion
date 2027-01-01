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

const GoLimitPercent = 75

var startGoLimit = debug.SetMemoryLimit(-1)

func StartGoLimit() int64 { return startGoLimit }

func SetGoLimit(setting string) (memory, goLimit int64) {
	memory = Limit()
	if limit := goLimitFor(setting, memory); limit > 0 {
		debug.SetMemoryLimit(limit)
	}
	return memory, debug.SetMemoryLimit(-1)
}

func goLimitFor(setting string, memory int64) int64 {
	if setting != "" {
		return 0
	}
	return memory / 100 * GoLimitPercent
}

const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

func Limit() int64 {
	if limit, set := limitForTest(); set {
		return limit
	}
	return limitOf(startGoLimit, func() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) })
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
