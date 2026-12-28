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
	return limitOf(debug.SetMemoryLimit(-1), func() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) })
}

func Container() int64 {
	return limitOf(math.MaxInt64, func() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) })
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
