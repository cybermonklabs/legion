package runner

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// cgroupRoot writes files, by path below it, into a cgroup mount of the test's own.
func cgroupRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDefaultJobsRespectsGOMAXPROCS(t *testing.T) {
	if expected := os.Getenv("MODEL_JOBS_CHILD"); expected != "" {
		want, err := strconv.Atoi(expected)
		if err != nil {
			t.Fatal(err)
		}
		if DefaultJobs != want {
			t.Fatalf("DefaultJobs = %d, want %d", DefaultJobs, want)
		}
		fmt.Printf("observed-default-jobs=%d\n", DefaultJobs)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"1", "3"} {
		t.Run(value, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^TestDefaultJobsRespectsGOMAXPROCS$")
			cmd.Env = append(os.Environ(), "GOMAXPROCS="+value, "MODEL_JOBS_CHILD="+value)
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "observed-default-jobs="+value+"\n") {
				t.Fatalf("child for %s: %v\n%s", value, err, out)
			}
		})
	}
}

// TestCgroupCPUs: the least quota of the cgroups from the process's own up to the mount root, in
// whichever hierarchy holds one, cgroup v2's cpu.max or cgroup v1's cpu.cfs_quota_us and
// cpu.cfs_period_us, in whole CPUs rounded up; no quota, no file and a text that is not a quota and
// a period are each no limit.
func TestCgroupCPUs(t *testing.T) {
	const v1Root = "4:cpu,cpuacct:/\n0::/\n"
	for _, test := range []struct {
		name       string
		membership string
		files      map[string]string
		cpus       int
		ok         bool
	}{
		{"cgroup v2, a quota of 8", "0::/\n", map[string]string{"cpu.max": "800000 100000\n"}, 8, true},
		// The box this was measured on: its processes sit in cgroups below the root that grants 8,
		// and Go reads the process's own cgroup alone.
		{"cgroup v2, the root's quota above the process's cgroup", "0::/box.scope\n", map[string]string{"cpu.max": "800000 100000\n", "box.scope/cpu.max": "max 100000\n"}, 8, true},
		{"cgroup v2, the process's own quota below the root's", "0::/box.scope\n", map[string]string{"cpu.max": "800000 100000\n", "box.scope/cpu.max": "400000 100000\n"}, 4, true},
		{"cgroup v2, a quota between the two", "0::/slice/job.scope\n", map[string]string{"cpu.max": "max 100000\n", "slice/cpu.max": "200000 100000\n"}, 2, true},
		{"cgroup v2, 2.5 CPUs", "0::/\n", map[string]string{"cpu.max": "250000 100000\n"}, 3, true},
		{"cgroup v2, no quota", "0::/box.scope\n", map[string]string{"cpu.max": "max 100000\n", "box.scope/cpu.max": "max 100000\n"}, 0, false},
		{"cgroup v2, not a quota and a period", "0::/\n", map[string]string{"cpu.max": "800000\n"}, 0, false},
		// q+p-1 overflows int64 here; the ceiling is 1<<62, held to int.
		{"cgroup v2, a quota near the int64 limit", "0::/\n", map[string]string{"cpu.max": "9223372036854775807 2\n"}, min(1<<62, math.MaxInt), true},
		{"cgroup v2, a path that leads out of the mount reads the root", "0::/../../outside\n", map[string]string{"cpu.max": "300000 100000\n"}, 3, true},
		{"no membership read reads each root", "", map[string]string{"cpu.max": "300000 100000\n"}, 3, true},
		// Legion issue pods mount cgroup v1, where no cpu.max exists.
		{"cgroup v1, a quota of 3", v1Root, map[string]string{"cpu/cpu.cfs_quota_us": "300000\n", "cpu/cpu.cfs_period_us": "100000\n"}, 3, true},
		{"cgroup v1, the pod's quota below the root's", "4:cpu,cpuacct:/pod\n", map[string]string{"cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n", "cpu/pod/cpu.cfs_quota_us": "200000\n", "cpu/pod/cpu.cfs_period_us": "100000\n"}, 2, true},
		{"cgroup v1, no quota", v1Root, map[string]string{"cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n"}, 0, false},
		{"cgroup v1, no period", v1Root, map[string]string{"cpu/cpu.cfs_quota_us": "300000\n"}, 0, false},
		{"neither hierarchy", "0::/\n", nil, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			cpus, ok := cgroupCPUs(cgroupRoot(t, test.files), test.membership)
			if cpus != test.cpus || ok != test.ok {
				t.Fatalf("cgroupCPUs = %d, %t; want %d, %t", cpus, ok, test.cpus, test.ok)
			}
		})
	}
}

// TestUsableCPUsTakesTheLeast: a quota below Go's own count sets the count, one above it does not,
// and no quota leaves Go's count, GOMAXPROCS capped at the CPUs the affinity mask allows.
func TestUsableCPUsTakesTheLeast(t *testing.T) {
	own := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	self := filepath.Join(cgroupRoot(t, map[string]string{"cgroup": "0::/box.scope\n"}), "cgroup")
	usable := func(files map[string]string) int { return usableCPUs(cgroupRoot(t, files), self) }
	if got := usable(map[string]string{"cpu.max": "100000 100000\n"}); got != 1 {
		t.Errorf("a root quota of 1 CPU gives %d CPUs", got)
	}
	if got := usable(map[string]string{"cpu/cpu.cfs_quota_us": "100000\n", "cpu/cpu.cfs_period_us": "100000\n"}); got != 1 {
		t.Errorf("a cgroup v1 quota of 1 CPU gives %d CPUs", got)
	}
	if got := usable(map[string]string{"cpu.max": "max 100000\n"}); got != own {
		t.Errorf("no quota gives %d CPUs, not Go's own %d", got, own)
	}
	above := (own + 1) * 100000
	if got := usable(map[string]string{"cpu.max": strconv.Itoa(above) + " 100000\n"}); got != own {
		t.Errorf("a quota above Go's own %d CPUs gives %d", own, got)
	}
	previous := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	if got := usable(nil); got != 1 {
		t.Errorf("GOMAXPROCS 1 gives %d CPUs", got)
	}
	runtime.GOMAXPROCS(runtime.NumCPU() + 2)
	if got := usable(nil); got != runtime.NumCPU() {
		t.Errorf("GOMAXPROCS above the %d CPUs Go counts gives %d CPUs", runtime.NumCPU(), got)
	}
}

// distinctCPUs sets CPUs, for the test, to a count that neither runtime.NumCPU nor GOMAXPROCS
// gives, and returns it as text, so a check that passes Go's own count where it should pass CPUs
// fails on a box with no CPU quota too, as on a CI runner. No test of the package runs in parallel.
func distinctCPUs(t *testing.T) string {
	t.Helper()
	previous := CPUs
	CPUs = max(runtime.NumCPU(), runtime.GOMAXPROCS(0)) + 3
	t.Cleanup(func() { CPUs = previous })
	return strconv.Itoa(CPUs)
}
