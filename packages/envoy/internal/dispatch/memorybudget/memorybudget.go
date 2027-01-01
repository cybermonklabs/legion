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

// SetGoLimit shares the container's memory limit (cgroup v2 memory.max, or in a testhooks build the
// limit that LimitEnv sets) between the server and its agent process with SplitOf, and sets the Go
// memory limit to the split's Server where setting, the value of GOMEMLIMIT, is empty. It returns
// the process's memory limit (Limit), the Go memory limit the process then runs with, and the split.
func SetGoLimit(setting string) (memory, goLimit int64, split Split) {
	split = setGoLimit(setting, containerLimit(readCgroupMemoryMax), debug.SetMemoryLimit)
	return Limit(), debug.SetMemoryLimit(-1), split
}

func setGoLimit(setting string, container int64, setLimit func(int64) int64) Split {
	split := SplitOf(container)
	if limit := goLimitFor(setting, split.Container); limit > 0 {
		setLimit(limit)
	}
	return split
}

func goLimitFor(setting string, memory int64) int64 {
	if setting != "" {
		return 0
	}
	return SplitOf(memory).Server
}

const cgroupMemoryMax = "/sys/fs/cgroup/memory.max"

func Limit() int64 {
	if limit, set := limitForTest(); set {
		return limit
	}
	return limitOf(startGoLimit, readCgroupMemoryMax)
}

func readCgroupMemoryMax() ([]byte, error) { return os.ReadFile(cgroupMemoryMax) }

func containerLimit(readCgroup func() ([]byte, error)) int64 {
	if limit, set := limitForTest(); set {
		return limit
	}
	return limitOf(math.MaxInt64, readCgroup)
}

// AgentCeilingMost is the largest memory ceiling of the agent process, in bytes: its server kills
// it above its ceiling.
const AgentCeilingMost = 4 << 30

// Split shares one container's memory limit between the server and its agent process. Server is
// the Go memory limit the server sets itself where GOMEMLIMIT sets none, AgentCeiling the memory
// above which the server kills its agent, and AgentLimit the agent's own Go memory limit.
type Split struct {
	Container    int64
	AgentCeiling int64
	AgentLimit   int64
	Server       int64
}

// SplitOf shares a container memory limit of container bytes, 0 for none. The server's share is
// GoLimitPercent of the container's, and the agent's ceiling two thirds of what that share leaves,
// at most AgentCeilingMost, so the two together stay under the container's limit.
func SplitOf(container int64) Split {
	split := Split{Container: max(container, 0), AgentCeiling: AgentCeilingMost}
	if split.Container > 0 {
		split.Server = split.Container / 100 * GoLimitPercent
		split.AgentCeiling = min(AgentCeilingMost, (split.Container-split.Server)/3*2)
	}
	split.AgentLimit = split.AgentCeiling/4*3 + split.AgentCeiling%4*3/4
	return split
}

// ContainerLimit is the container's memory limit in bytes (cgroup v2 memory.max), 0 where it has
// none: the limit SetGoLimit shares, whatever Go memory limit this process has.
func ContainerLimit() int64 {
	return limitOf(math.MaxInt64, readCgroupMemoryMax)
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
