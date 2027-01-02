package memorybudget

import (
	"errors"
	"math"
	"runtime/debug"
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
