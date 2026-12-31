//go:build testhooks

package xidwindowtest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const (
	XidSoftirqRunHold = 500 * time.Microsecond
	XidSoftirqGapHold = 2400 * time.Microsecond
)

type xidSoftirqVector struct {
	name   string
	device bool
}

var xidSoftirqVectors = [...]xidSoftirqVector{
	{"HI", true}, {"TIMER", false}, {"NET_TX", true}, {"NET_RX", true}, {"BLOCK", true},
	{"IRQ_POLL", true}, {"TASKLET", true}, {"SCHED", false}, {"HRTIMER", false}, {"RCU", false},
}

type XidSoftirqs [len(xidSoftirqVectors)]int64

func (s XidSoftirqs) Device() int64 {
	var n int64
	for i, count := range s {
		if xidSoftirqVectors[i].device {
			n += count
		}
	}
	return n
}

func (s XidSoftirqs) String() string {
	var moved []string
	for i, count := range s {
		if count != 0 {
			moved = append(moved, fmt.Sprintf("%s +%d", xidSoftirqVectors[i].name, count))
		}
	}
	if len(moved) == 0 {
		return "no softirq"
	}
	return strings.Join(moved, ", ")
}

var xidInterruptTimeCharged = xidReadInterruptTimeCharged

func XidChargeInterruptTime(t testing.TB) {
	t.Helper()
	xidInterruptTimeCharged = func() bool { return true }
	testcleanup.Add(t, func() { xidInterruptTimeCharged = xidReadInterruptTimeCharged })
}

type xidSoftirqReading struct {
	counts XidSoftirqs
	cpu    int
	cost   time.Duration
	ok     bool
}

func countGap(gap *XidGap, before, after XidStatement) {
	from, to := before.endedIRQ, after.startedIRQ
	if !gap.Read || !from.ok || !to.ok || from.cpu != to.cpu {
		return
	}
	gap.Counted = true
	gap.SoftirqCPU = from.cpu
	for i := range gap.Softirqs {
		gap.Softirqs[i] = int64(uint32(to.counts[i] - from.counts[i]))
	}
}

func (g XidGap) SoftirqHold() time.Duration {
	if !g.Counted || !xidInterruptTimeCharged() {
		return 0
	}
	return min(time.Duration(g.Softirqs.Device())*XidSoftirqRunHold, XidSoftirqGapHold, max(g.Ran, 0))
}

func (g XidGap) Bound() time.Duration { return XidMaxGap + g.SoftirqHold() }
