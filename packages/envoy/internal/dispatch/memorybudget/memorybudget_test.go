package memorybudget

import (
	"errors"
	"math"
	"runtime/debug"
	"slices"
	"testing"
)

func TestLimitTakesTheGoLimitThenTheCgroupsAndElseNone(t *testing.T) {
	t.Parallel()
	read := func(contents string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(contents), err }
	}
	for _, tc := range []struct {
		name    string
		goLimit int64
		cgroup  func() ([]byte, error)
		want    int64
	}{
		{"a Go limit wins over the cgroup's", 8 << 30, read("25769803776\n", nil), 8 << 30},
		{"the cgroup's bytes with no Go limit", math.MaxInt64, read("25769803776\n", nil), 24 << 30},
		{"a cgroup with no limit", math.MaxInt64, read("max\n", nil), 0},
		{"no cgroup file", math.MaxInt64, read("", errors.New("no such file")), 0},
		{"a cgroup file that holds no number", math.MaxInt64, read("lots\n", nil), 0},
	} {
		if got := limitOf(tc.goLimit, tc.cgroup); got != tc.want {
			t.Errorf("%s: limit %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestGoTakesThreeQuartersOfTheMemoryUnlessItsSettingIsGiven(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		setting      string
		memory, want int64
	}{
		{"", 24 << 30, 18 << 30},
		{"", 0, 0},
		{"8GiB", 24 << 30, 0},
		{"off", 24 << 30, 0},
	} {
		if got := goLimitFor(tc.setting, tc.memory); got > tc.want || got < tc.want-100 {
			t.Errorf("GOMEMLIMIT=%q with %d bytes of memory: Go's limit is set to %d, want %d (0 leaves it)", tc.setting, tc.memory, got, tc.want)
		}
	}
}

func TestALimitGivenToGoLeavesTheProcesssLimitAsItWas(t *testing.T) {
	memory, goLimit := Limit(), StartGoLimit()
	previous := debug.SetMemoryLimit(1_234_567_891)
	defer debug.SetMemoryLimit(previous)
	if gotMemory, gotGoLimit := Limit(), StartGoLimit(); gotMemory != memory || gotGoLimit != goLimit {
		t.Errorf("once Go's limit is another one, the process's limit is %d and the one Go started with %d; want %d and %d", gotMemory, gotGoLimit, memory, goLimit)
	}
}

func TestShareIsASixteenthBetweenItsFloorAndCeiling(t *testing.T) {
	t.Parallel()
	const floor = 64 << 20
	for _, tc := range []struct {
		limit, want int64
	}{
		{0, floor},
		{512 << 20, floor},
		{4 << 30, 256 << 20},
		{24 << 30, 1 << 30},
	} {
		if got := Share(tc.limit, floor, Ceiling); got != tc.want {
			t.Errorf("Share(%d) = %d, want %d", tc.limit, got, tc.want)
		}
	}
}

func TestTheServerAndItsAgentShareTheContainersMemory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		gomemlimit string
		container  int64
		want       Split
		set        []int64
	}{
		{"a 24 GiB container, as production's", "", 24 << 30,
			Split{Container: 24 << 30, AgentCeiling: 4 << 30, AgentLimit: 3 << 30, Server: 19327352775}, []int64{19327352775}},
		{"an 8 GiB container", "", 8 << 30,
			Split{Container: 8 << 30, AgentCeiling: 1431655810, AgentLimit: 1073741857, Server: 6442450875}, []int64{6442450875}},
		{"a 4 GiB container", "", 4 << 30,
			Split{Container: 4 << 30, AgentCeiling: 715827930, AgentLimit: 536870947, Server: 3221225400}, []int64{3221225400}},
		{"GOMEMLIMIT set wins over the container's", "8GiB", 24 << 30,
			Split{Container: 24 << 30, AgentCeiling: 4 << 30, AgentLimit: 3 << 30, Server: 19327352775}, nil},
		{"a container with no limit", "", 0,
			Split{AgentCeiling: 4 << 30, AgentLimit: 3 << 30}, nil},
	} {
		var set []int64
		got := setGoLimit(tc.gomemlimit, tc.container, func(limit int64) int64 {
			set = append(set, limit)
			return math.MaxInt64
		})
		if got != tc.want || !slices.Equal(set, tc.set) {
			t.Errorf("%s: shared the memory as %+v and set the Go limit to %v, want %+v and %v", tc.name, got, set, tc.want, tc.set)
		}
	}
}

func TestTheServersGoLimitAndItsAgentsCeilingStayUnderTheContainers(t *testing.T) {
	t.Parallel()
	checked := 0
	for container := int64(1); container < math.MaxInt64/2; container += container/4 + 1 {
		var set []int64
		split := setGoLimit("", container, func(limit int64) int64 {
			set = append(set, limit)
			return math.MaxInt64
		})
		if container >= 1<<20 && (len(set) != 1 || split.AgentCeiling <= 0 || split.AgentLimit <= 0) {
			t.Errorf("a container of %d bytes: the Go limit was set to %v and the agent's ceiling and limit are %d and %d; want one Go limit and an agent with memory",
				container, set, split.AgentCeiling, split.AgentLimit)
			continue
		}
		if len(set) == 0 {
			continue
		}
		checked++
		if set[0] != split.Server || set[0]+split.AgentCeiling >= container || split.AgentLimit >= split.AgentCeiling {
			t.Errorf("a container of %d bytes: the server's Go limit %d (its share %d) and the agent's ceiling %d and limit %d leave the container no room",
				container, set[0], split.Server, split.AgentCeiling, split.AgentLimit)
		}
	}
	if checked < 100 {
		t.Fatalf("the Go limit was set for %d container sizes, want at least 100: UNKNOWN whether the server and its agent fit", checked)
	}
}
