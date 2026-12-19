//go:build linux && !race && testhooks

package storetest

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A CPU quota's throttling is a wait for a CPU to the rig, not a sleep of the code's: the kernel
// counts the time a quota throttles a thread in the thread's run_delay, which the rig reads as
// Runnable and takes out of a gap, so no judgment needs the cgroup's cpu.stat (XidGap). This holds
// it on the kernel the test runs on. A child (xidQuotaChild) spins in a scope of its own with a
// quota of 10% over a 10 ms period (xidQuota), so it runs about 1 ms of each period and waits
// throttled the rest, and reads its own thread's clocks as the rig reads a gap's - run_delay
// between two reads of schedstat that agree, the thread's CPU time and the clock between them - at
// the two ends of xidQuotaStretch. The time it ran and its run_delay must account for its time on
// the clock to within xidQuotaSlack, while its cgroup's cpu.stat shows it throttled for most of
// the stretch: throttled time that the kernel counted anywhere but run_delay would read as time
// asleep. cpu.stat is read only to show that the quota throttled, never to judge a window.
func TestAQuotasThrottlingReadsAsAWaitForACPU(t *testing.T) {
	// Parallel: it measures nothing with the rig (no Measure), and its child has a scope of its own.
	t.Parallel()
	RequireXidGapJudgment(t)
	stretch := measureUnderQuota(t, "spin")
	t.Logf("a spinning thread under a quota: %s", stretch)
	if stretch.throttled < xidQuotaStretch/2 {
		t.Fatalf("the quota throttled the thread %s of %s: it did not throttle, so this run proves nothing\n%s",
			XidMillis(stretch.throttled), XidMillis(stretch.clock), stretch)
	}
	if asleep := stretch.asleep(); asleep > xidQuotaSlack || asleep < -xidQuotaSlack {
		t.Fatalf("a thread its quota throttled %s of %s read %s neither running nor waiting for a CPU, past %s: the kernel did not count the throttled time in run_delay, where the rig reads it as the machine's\n%s",
			XidMillis(stretch.throttled), XidMillis(stretch.clock), XidMillis(asleep), XidMillis(xidQuotaSlack), stretch)
	}
}

// The same reading sees a sleep under the quota as a sleep, so the row above can fail: a thread
// that runs 1 ms of CPU and then sleeps 10 ms, again and again, reads most of its time neither
// running nor waiting for a CPU.
func TestAQuotasReadingSeesASleepAsASleep(t *testing.T) {
	// Parallel: it measures nothing with the rig (no Measure), and its child has a scope of its own.
	t.Parallel()
	RequireXidGapJudgment(t)
	stretch := measureUnderQuota(t, "sleep")
	t.Logf("a thread that sleeps under a quota: %s", stretch)
	if asleep := stretch.asleep(); asleep < xidQuotaStretch/4 {
		t.Fatalf("a thread that sleeps 10 ms after each 1 ms of CPU read %s asleep in %s, want at least %s\n%s",
			XidMillis(asleep), XidMillis(stretch.clock), XidMillis(xidQuotaStretch/4), stretch)
	}
}

func (s xidQuotaStretchReading) String() string {
	return fmt.Sprintf("%s on the clock: ran %s, run_delay %s, neither %s; its cgroup throttled %s (%s)",
		XidMillis(s.clock), XidMillis(s.ran), XidMillis(s.delay), XidMillis(s.asleep()), XidMillis(s.throttled), s.how)
}

// measureUnderQuota runs the child in mode in a scope with the quota xidQuota and answers its
// reading. The scope comes from the user's systemd manager (systemd-run --user --scope), else from
// the system's through sudo -n, as the calling user (--uid, --gid). That second way is safe to
// try: -n makes sudo refuse at once where it would ask for a password, and what it runs is this
// file's own Python child, as the user running the test, in a transient scope that ends with it;
// the child reads only its own /proc files and its own cgroup's. A machine that gives neither, or
// has no python3, cannot show a quota's throttling at all (requireXidQuota).
func measureUnderQuota(t *testing.T, mode string) xidQuotaStretchReading {
	t.Helper()
	// The child starts under the quota, where each millisecond of its CPU takes ten on the clock, so
	// it starts isolated (-I: it reads no PYTHON variable, and its path holds neither the user's
	// site directory nor the script's) and without the site module (-S): it imports sys and time
	// alone, which the interpreter finds without site.
	child := []string{"python3", "-I", "-S", "-c", xidQuotaChild, mode, strconv.FormatInt(int64(xidQuotaStretch), 10)}
	ways := []struct {
		how  string
		args []string
	}{
		{"systemd-run --user --scope", append(append([]string{"systemd-run", "--user", "--scope", "--quiet"}, xidQuota...), child...)},
		{"sudo -n systemd-run --scope", append(append([]string{"sudo", "-n", "systemd-run", "--scope", "--quiet",
			"--uid=" + strconv.Itoa(os.Getuid()), "--gid=" + strconv.Itoa(os.Getgid())}, xidQuota...), child...)},
	}
	var refusals []string
	for _, way := range ways {
		// The child's exit is waited for through the shared wait, whose one bound is the test
		// binary's deadline; its context ends there too, which ends a child still running then.
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(testwait.Context(t), way.args[0], way.args[1:]...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		var err error
		testwait.Returns(t, "the child under the quota ("+way.how+") to exit", func() { err = cmd.Run() })
		line, found := xidQuotaLine(stdout.String())
		if !found {
			refusals = append(refusals, fmt.Sprintf("%s: %v: %s", way.how, err, strings.TrimSpace(stderr.String())))
			continue
		}
		if message, failed := line["error"]; failed {
			t.Fatalf("the child under the quota (%s): %s", way.how, message)
		}
		if line["cpumax"] != xidQuotaCPUMax {
			t.Fatalf("the child ran in a cgroup holding cpu.max %q, not %q (%s): the quota was not set, so this run proves nothing", line["cpumax"], xidQuotaCPUMax, way.how)
		}
		reading := xidQuotaStretchReading{how: way.how}
		for name, into := range map[string]*time.Duration{"clock": &reading.clock, "ran": &reading.ran, "delay": &reading.delay, "throttled": &reading.throttled} {
			ns, err := strconv.ParseInt(line[name], 10, 64)
			if err != nil {
				t.Fatalf("the child's line %q has no %s: %v", stdout.String(), name, err)
			}
			*into = time.Duration(ns)
		}
		return reading
	}
	requireXidQuota(t, strings.Join(refusals, "; "))
	return xidQuotaStretchReading{}
}

// requireXidQuota stops a run that could not put the child under a quota, naming why: it fails
// where the run sets XidRequireGapsEnv, as CI's step that runs these rows does, so a runner that
// cannot set a quota turns that step red rather than green on nothing; and it skips everywhere
// else, as RequireXidGapJudgment does, so a plain go test on a machine without a user systemd
// manager, passwordless sudo or python3 is not failed by a rig that is fine.
func requireXidQuota(t *testing.T, why string) {
	t.Helper()
	problem := "this machine runs no child under a CPU quota, so this run cannot show how a quota's throttling reads: " + why
	if xidGapsRequired() {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %s", problem)
	}
	t.Skip(problem)
}
