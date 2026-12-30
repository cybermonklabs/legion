package memorybudget

import (
	"errors"
	"math"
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

func TestTheGoLimitIsNineTenthsOfTheContainersWhenNoneIsSet(t *testing.T) {
	t.Parallel()
	read := func(contents string, err error) func() ([]byte, error) {
		return func() ([]byte, error) { return []byte(contents), err }
	}
	for _, tc := range []struct {
		name       string
		gomemlimit string
		cgroup     func() ([]byte, error)
		want       Split
		set        []int64
	}{
		{"a 24 GiB container, as production's", "", read("25769803776\n", nil),
			Split{Container: 24 << 30, AgentCeiling: 4 << 30, AgentLimit: 3 << 30, Server: 18 << 30}, []int64{18 << 30}},
		{"an 8 GiB container", "", read("8589934592\n", nil),
			Split{Container: 8 << 30, AgentCeiling: 1431655765, AgentLimit: 1073741823, Server: 6442450944}, []int64{6442450944}},
		{"a 4 GiB container", "", read("4294967296\n", nil),
			Split{Container: 4 << 30, AgentCeiling: 715827882, AgentLimit: 536870911, Server: 3221225472}, []int64{3221225472}},
		{"GOMEMLIMIT set wins over the container's", "8GiB", read("25769803776\n", nil),
			Split{Container: 24 << 30, AgentCeiling: 4 << 30, AgentLimit: 3 << 30}, nil},
		{"a container with no limit", "", read("max\n", nil),
			Split{AgentCeiling: 4 << 30, AgentLimit: 3 << 30}, nil},
		{"no cgroup file", "", read("", errors.New("no such file")),
			Split{AgentCeiling: 4 << 30, AgentLimit: 3 << 30}, nil},
	} {
		var set []int64
		setLimit := func(limit int64) int64 {
			if limit >= 0 {
				set = append(set, limit)
			}
			return math.MaxInt64
		}
		getenv := func(name string) string {
			if name == "GOMEMLIMIT" {
				return tc.gomemlimit
			}
			return ""
		}
		got := setFromContainer(getenv, setLimit, tc.cgroup)
		if got != tc.want || !slices.Equal(set, tc.set) {
			t.Errorf("%s: shared the memory as %+v and set the Go limit to %v, want %+v and %v", tc.name, got, set, tc.want, tc.set)
		}
		if tc.want.Server > 0 && tc.want.Server+tc.want.AgentCeiling >= tc.want.Container {
			t.Errorf("%s: the server's limit %d and the agent's ceiling %d leave the container's %d no room", tc.name, tc.want.Server, tc.want.AgentCeiling, tc.want.Container)
		}
	}
}
