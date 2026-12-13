package memorybudget

import (
	"errors"
	"math"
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
	const floor, ceiling = 64 << 20, 1 << 30
	for _, tc := range []struct {
		limit, want int64
	}{
		{0, floor},
		{512 << 20, floor},
		{4 << 30, 256 << 20},
		{24 << 30, ceiling},
	} {
		if got := Share(tc.limit, floor, ceiling); got != tc.want {
			t.Errorf("Share(%d) = %d, want %d", tc.limit, got, tc.want)
		}
	}
}
