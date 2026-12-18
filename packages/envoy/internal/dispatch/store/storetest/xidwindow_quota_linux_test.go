//go:build !race

package storetest

import (
	"bufio"
	"strings"
	"time"
)

// xidQuota is the scope's quota: 10% of a CPU over a 10 ms period, cpu.max "1000 10000".
var xidQuota = []string{"-p", "CPUQuota=10%", "-p", "CPUQuotaPeriodSec=10ms"}

// xidQuotaCPUMax is the cpu.max the child's cgroup holds once xidQuota is set.
const xidQuotaCPUMax = "1000 10000"

// xidQuotaStretch is how long the child reads itself for, and xidQuotaSlack how far its run time
// and run_delay may fall short of, or past, its time on the clock. The child reads its clocks
// exactly at their stamp, and over a stretch of 2 s such a spinning thread read 1.519 ms neither
// running nor waiting with no quota, and -0.312 and 0.593 ms under quotas of 20% and 50%; under
// this quota, 0.169 to 0.345 ms over half a second (2026-11-21), the stretch then. The stretch is
// 200 ms since INFRA-6340, twenty of the quota's periods. Its reading is to be read from the
// test-event artifact of CI's storetest_quota_test (INFRA-6313: go test -json carries each row's
// t.Logf of its stretch), since no machine but CI's runner, which has systemd-run and sudo, can
// run these rows.
const (
	xidQuotaStretch = 200 * time.Millisecond
	xidQuotaSlack   = 5 * time.Millisecond
)

// xidQuotaChild is the child, in Python, which CI's runners already run
// (//packages/envoy/scripts:callout_check_stack_test runs python3 in scripts/callout-check.sh): one
// thread, which the runtime never hands to another, so no runtime of the child's own sleeps it - a
// Go child's locked goroutine, preempted every 10 ms, sleeps its thread until another thread hands
// its P back, which under the quota waits for the next period, and an unlocked one moves between
// threads. In mode spin it spins for the stretch; in mode sleep it runs 1 ms of CPU and sleeps
// 10 ms, again and again. It prints one line, which xidQuotaLine reads.
const xidQuotaChild = `
import sys, time

def fail(message):
    print('XIDQUOTA error="%s"' % message.replace('"', "'"))
    sys.exit(3)

def clocks():
    for _ in range(1000):
        with open("/proc/thread-self/schedstat") as f:
            before = f.read()
        at = time.monotonic_ns()
        cpu = time.clock_gettime_ns(time.CLOCK_THREAD_CPUTIME_ID)
        with open("/proc/thread-self/schedstat") as f:
            after = f.read()
        if before.split()[1:] == after.split()[1:]:
            return at, cpu, int(before.split()[1])
    fail("the thread's clocks were never read between two switches")

def cgroup():
    with open("/proc/self/cgroup") as f:
        for line in f:
            if line.startswith("0::"):
                return "/sys/fs/cgroup" + line[3:].strip()
    fail("no cgroup v2 line in /proc/self/cgroup")

def throttled(path):
    with open(path + "/cpu.stat") as f:
        for line in f:
            name, value = line.split()
            if name == "throttled_usec":
                return int(value) * 1000
    fail(path + "/cpu.stat holds no throttled_usec")

mode, stretch = sys.argv[1], int(sys.argv[2])
path = cgroup()
with open(path + "/cpu.max") as f:
    cpumax = f.read().strip()
throttled_from = throttled(path)
at0, cpu0, delay0 = clocks()
while time.monotonic_ns() < at0 + stretch:
    if mode == "sleep":
        start = time.clock_gettime_ns(time.CLOCK_THREAD_CPUTIME_ID)
        while time.clock_gettime_ns(time.CLOCK_THREAD_CPUTIME_ID) - start < 1000000:
            pass
        time.sleep(0.01)
at1, cpu1, delay1 = clocks()
print("XIDQUOTA clock=%d ran=%d delay=%d throttled=%d cpumax=\"%s\"" % (at1 - at0, cpu1 - cpu0, delay1 - delay0, throttled(path) - throttled_from, cpumax))
`

// xidQuotaStretchReading is the child's reading: its time on the clock, the time its thread ran
// and waited for a CPU meanwhile, and the time its cgroup's cpu.stat says it was throttled.
type xidQuotaStretchReading struct {
	clock, ran, delay, throttled time.Duration
	how                          string
}

// asleep is the stretch's time neither running nor waiting for a CPU.
func (s xidQuotaStretchReading) asleep() time.Duration { return s.clock - s.ran - s.delay }

// xidQuotaLine finds the child's XIDQUOTA line in its output and answers its fields by name: each
// name=value, a value either a decimal or a double-quoted string.
func xidQuotaLine(output string) (map[string]string, bool) {
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		rest, ok := strings.CutPrefix(scanner.Text(), "XIDQUOTA ")
		if !ok {
			continue
		}
		fields := map[string]string{}
		for rest != "" {
			name, value, ok := strings.Cut(rest, "=")
			if !ok {
				return nil, false
			}
			if quoted, after, ok := strings.Cut(strings.TrimPrefix(value, `"`), `"`); ok && strings.HasPrefix(value, `"`) {
				fields[name], rest = quoted, strings.TrimPrefix(after, " ")
				continue
			}
			value, rest, _ = strings.Cut(value, " ")
			fields[name] = value
		}
		return fields, true
	}
	return nil, false
}
