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
	if limit, set := limitForTest(); set {
		return limit
	}
	return limitOf(debug.SetMemoryLimit(-1), readCgroupMemoryMax)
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

// Split shares one container's memory limit between the server and its agent process.
type Split struct {
	// Container is the container's memory limit in bytes, 0 where it has none.
	Container int64
	// AgentCeiling is the memory in bytes above which the server kills its agent process: the
	// smaller of AgentCeilingMost and a sixth of Container.
	AgentCeiling int64
	// AgentLimit is the agent process's own Go memory limit in bytes, three quarters of its ceiling.
	AgentLimit int64
	// Server is the server's Go memory limit in bytes: nine tenths of what Container leaves after
	// AgentCeiling, and 0 where Container is 0.
	Server int64
}

// SplitOf shares a container memory limit of container bytes, 0 for none.
func SplitOf(container int64) Split {
	split := Split{Container: max(container, 0), AgentCeiling: AgentCeilingMost}
	if split.Container > 0 {
		split.AgentCeiling = min(AgentCeilingMost, split.Container/6)
		rest := split.Container - split.AgentCeiling
		split.Server = rest/10*9 + rest%10*9/10
	}
	split.AgentLimit = split.AgentCeiling/4*3 + split.AgentCeiling%4*3/4
	return split
}

// SetFromContainer reads the container's memory limit (cgroup v2 memory.max, or in a testhooks
// build the limit that LimitEnv sets) and shares it with SplitOf. It sets the server's Go memory
// limit to the split's Server where GOMEMLIMIT sets none; where GOMEMLIMIT is set, it sets nothing
// and the split's Server is 0, as it is with no container limit.
func SetFromContainer() Split {
	return setFromContainer(os.Getenv, debug.SetMemoryLimit, readCgroupMemoryMax)
}

// ContainerLimit is the container's memory limit in bytes (cgroup v2 memory.max), 0 where it has
// none: the limit SetFromContainer shares, whatever Go memory limit this process has.
func ContainerLimit() int64 {
	return limitOf(math.MaxInt64, readCgroupMemoryMax)
}

func setFromContainer(getenv func(string) string, setLimit func(int64) int64, readCgroup func() ([]byte, error)) Split {
	split := SplitOf(containerLimit(readCgroup))
	if getenv("GOMEMLIMIT") != "" {
		split.Server = 0
	}
	if split.Server > 0 {
		setLimit(split.Server)
	}
	return split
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
