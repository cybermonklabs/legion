package runner

import (
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// CPUs is how many CPUs this process may use: the least of Go's own count (GOMAXPROCS, at most
// the CPUs the affinity mask allows) and the CPU quota of every cgroup from the process's own up to
// the root of the cgroup mount, in whole CPUs rounded up. Go reads the quota of the process's own
// cgroup alone, not one above it: on a box whose cgroup root grants 8 of 288 CPUs to the cgroups
// below it, Go 1.27.3 counts 288, and `go test -fuzz` started a fuzz worker for each. It is the
// fuzz stage's worker count and its GOMAXPROCS, and goes down to 1 where a quota grants one CPU or
// less, where Go would set GOMAXPROCS no lower than 2: one worker gets one CPU's worth of threads.
var CPUs = usableCPUs("/sys/fs/cgroup", "/proc/self/cgroup")

// usableCPUs is CPUs, with root the cgroup mount and self the file of the process's cgroups.
func usableCPUs(root, self string) int {
	n := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	membership, _ := os.ReadFile(self)
	if quota, ok := cgroupCPUs(root, string(membership)); ok {
		n = min(n, quota)
	}
	return max(1, n)
}

// cgroupCPUs is the least CPU quota, in whole CPUs rounded up, of the cgroups from the process's
// own up to root, with membership the text of /proc/self/cgroup, which names the process's cgroup
// in each hierarchy relative to the mount root: cgroup v2's cpu.max ("<quota> <period>", "max" for
// none) along the path of the "0::" line, and cgroup v1's cpu.cfs_quota_us over cpu.cfs_period_us
// (a quota of -1 for none) along the path of the cpu controller's line, under root/cpu; Legion
// issue pods mount cgroup v1. A hierarchy membership does not name is read at its root alone, and
// so is a path that leads out of the mount. ok is false when no cgroup holds a quota.
func cgroupCPUs(root, membership string) (int, bool) {
	v2, v1 := "/", "/"
	for line := range strings.Lines(membership) {
		id, rest, _ := strings.Cut(strings.TrimSpace(line), ":")
		controllers, path, ok := strings.Cut(rest, ":")
		switch {
		case !ok:
		case id == "0" && controllers == "":
			v2 = path
		case slices.Contains(strings.Split(controllers, ","), "cpu"):
			v1 = path
		}
	}
	least, found := 0, false
	walk := func(base, path string, quota func(dir string) (int, bool)) {
		dir := filepath.Join(base, path)
		if dir != base && !strings.HasPrefix(dir, base+string(filepath.Separator)) {
			dir = base
		}
		for {
			if cpus, ok := quota(dir); ok && (!found || cpus < least) {
				least, found = cpus, true
			}
			if dir == base {
				return
			}
			dir = filepath.Dir(dir)
		}
	}
	walk(filepath.Clean(root), v2, func(dir string) (int, bool) {
		text, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
		if err != nil {
			return 0, false
		}
		quota, period, _ := strings.Cut(strings.TrimSpace(string(text)), " ")
		return wholeCPUs(quota, period)
	})
	walk(filepath.Join(root, "cpu"), v1, func(dir string) (int, bool) {
		quota, qErr := os.ReadFile(filepath.Join(dir, "cpu.cfs_quota_us"))
		period, pErr := os.ReadFile(filepath.Join(dir, "cpu.cfs_period_us"))
		if qErr != nil || pErr != nil {
			return 0, false
		}
		return wholeCPUs(strings.TrimSpace(string(quota)), strings.TrimSpace(string(period)))
	})
	return least, found
}

// wholeCPUs is a quota over its period, both in microseconds, in whole CPUs rounded up; ok is
// false for no quota ("max", -1) and for text that is not two positive numbers.
func wholeCPUs(quota, period string) (int, bool) {
	q, qErr := strconv.ParseInt(quota, 10, 64)
	p, pErr := strconv.ParseInt(period, 10, 64)
	if qErr != nil || pErr != nil || q <= 0 || p <= 0 {
		return 0, false
	}
	// q/p rounded up without q+p-1, which overflows int64 for a quota near its limit, and held to
	// int, which has 32 bits on a 32-bit platform.
	cpus := q / p
	if q%p != 0 {
		cpus++
	}
	return int(min(cpus, math.MaxInt)), true
}
