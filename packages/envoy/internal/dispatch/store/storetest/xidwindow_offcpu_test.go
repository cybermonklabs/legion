package storetest

import (
	"strings"
	"testing"
	"time"
)

// A gap's line names where its thread's time off a CPU went: the page faults it took, and each
// source of the kernel's delay accounting by its state - not exposed, exposed but not counted -
// or, where it counts, by the gap's value of it.
func TestAGapsLineNamesWhereItsTimeOffACPUWent(t *testing.T) {
	t.Parallel()
	off := XidOffCPU{MinorFaults: 8, MajorFaults: 2, BlkioTicks: 3, BlockIO: 6500 * time.Microsecond,
		Reclaim: 1200 * time.Microsecond, IRQ: 40 * time.Microsecond}
	absent := xidDelaySource{why: "taskstats: operation not permitted"}
	uncounted := xidDelaySource{exposed: true, why: "kernel.task_delayacct=0"}
	counted := xidDelaySource{exposed: true, counted: true}
	for _, test := range []struct {
		name    string
		sources xidOffCPUSourceStates
		want    []string
	}{
		{"neither exposed", xidOffCPUSourceStates{taskstats: absent, statBlkio: xidDelaySource{why: "/proc/thread-self/stat has no field 42"}},
			[]string{"taskstats: not exposed (taskstats: operation not permitted)", "delayacct_blkio_ticks: not exposed (/proc/thread-self/stat has no field 42)"}},
		{"both exposed, neither counted", xidOffCPUSourceStates{taskstats: uncounted, statBlkio: uncounted},
			[]string{"taskstats: exposed, not counted (kernel.task_delayacct=0)", "delayacct_blkio_ticks: exposed, not counted (kernel.task_delayacct=0)"}},
		{"both counted", xidOffCPUSourceStates{taskstats: counted, statBlkio: counted, taskstatsIRQ: true},
			[]string{"taskstats: block I/O 6.500 ms, swap-in 0.000 ms, direct reclaim 1.200 ms, thrashing 0.000 ms, IRQ 0.040 ms", "delayacct_blkio_ticks: +3 (ticks of 1/100 s)"}},
		{"both counted, taskstats with no IRQ delay", xidOffCPUSourceStates{taskstats: counted, statBlkio: counted},
			[]string{"IRQ not counted by this kernel's taskstats"}},
	} {
		line := off.detailFrom(test.sources)
		if !strings.HasPrefix(line, "its thread took 8 minor and 2 major page faults; ") {
			t.Errorf("%s: the line %q does not open with the gap's page faults", test.name, line)
		}
		for _, want := range test.want {
			if !strings.Contains(line, want) {
				t.Errorf("%s: the line %q does not say %q", test.name, line, want)
			}
		}
	}
}
