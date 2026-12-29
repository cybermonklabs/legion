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
		want       int64
	}{
		{"a 4 GiB container", "", read("4294967296\n", nil), 3865470566},
		{"a 24 GiB container", "", read("25769803776\n", nil), 23192823398},
		{"GOMEMLIMIT set wins over the container's", "8GiB", read("4294967296\n", nil), 0},
		{"a container with no limit", "", read("max\n", nil), 0},
		{"no cgroup file", "", read("", errors.New("no such file")), 0},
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
		var want []int64
		if tc.want > 0 {
			want = []int64{tc.want}
		}
		if got != tc.want || !slices.Equal(set, want) {
			t.Errorf("%s: set the Go limit to %v and answered %d, want %v and %d", tc.name, set, got, want, tc.want)
		}
	}
}
