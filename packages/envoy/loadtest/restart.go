package main

import (
	"context"
	"log"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

const (
	afterRestart  = 60 * time.Second
	restartBucket = 5 * time.Second
)

type restartSummary struct {
	AtS               float64   `json:"at_s"`
	At                time.Time `json:"at"`
	Done              time.Time `json:"done"`
	DurationS         float64   `json:"duration_s"`
	OldPID            int       `json:"old_pid"`
	NewPID            int       `json:"new_pid"`
	Error             string    `json:"error,omitempty"`
	DispatchCPUS      *float64  `json:"dispatch_cpu_s_60s"`
	DispatchCPUSPer5s []float64 `json:"dispatch_cpu_s_per_5s"`
	PostgresCPUS      *float64  `json:"postgres_cpu_s_60s"`
	PostgresCPUSPer5s []float64 `json:"postgres_cpu_s_per_5s"`
}

type restarter struct {
	stackSh   string
	stackPath string
	at        time.Time
	begun     atomic.Bool
	done      chan struct{}
	sum       restartSummary
}

func (r *restarter) run(ctx context.Context, smp *sampler, lg *log.Logger) {
	defer close(r.done)
	if !sleepUntil(ctx, r.at) {
		r.sum.Error = "the step ended before the restart was due"
		return
	}
	old, beforeOK := r.readDispatchPID()
	if !beforeOK {
		old = smp.currentPIDs()["dispatch"]
	}
	r.sum.OldPID = old
	smp.setRestarting("dispatch")
	smp.sampleNow()
	r.sum.At = time.Now()
	r.begun.Store(true)
	go smp.followExit("dispatch", old)
	lg.Printf("restart: stack.sh restart-dispatch (dispatch pid %d)", old)
	out, err := exec.CommandContext(ctx, "bash", r.stackSh, "restart-dispatch").CombinedOutput()
	r.sum.Done = time.Now()
	r.sum.DurationS = r.sum.Done.Sub(r.sum.At).Seconds()
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		lg.Printf("restart: %s", line)
	}
	after, afterOK := r.readDispatchPID()
	r.sum.NewPID = old
	if afterOK && after > 0 {
		r.sum.NewPID = after
	}
	smp.refreshPIDs()
	smp.endRestart(err == nil || (beforeOK && afterOK && after > 0 && after != old))
	if err != nil {
		r.sum.Error = "stack.sh restart-dispatch: " + err.Error()
		lg.Printf("restart: %s", r.sum.Error)
		return
	}
	lg.Printf("restart: dispatch pid %d -> %d in %.1f s", old, r.sum.NewPID, r.sum.DurationS)
}

func (r *restarter) readDispatchPID() (int, bool) {
	if r.stackPath == "" {
		return 0, false
	}
	stack, err := loadStack(r.stackPath)
	if err != nil {
		return 0, false
	}
	return max(0, stack.PIDs.Dispatch), true
}

func (r *restartSummary) fillCPU(ss []sample) {
	if r.At.IsZero() {
		return
	}
	r.DispatchCPUS, r.DispatchCPUSPer5s = cpuAfter(ss, "dispatch", r.At)
	r.PostgresCPUS, r.PostgresCPUSPer5s = cpuAfter(ss, "postgres", r.At)
}

func cpuAfter(ss []sample, name string, at time.Time) (*float64, []float64) {
	var total *float64
	if v, ok := cpuSecondsBetween(ss, name, at, at.Add(afterRestart)); ok {
		total = &v
	}
	per := []float64{}
	for from := at; from.Before(at.Add(afterRestart)); from = from.Add(restartBucket) {
		v, ok := cpuSecondsBetween(ss, name, from, from.Add(restartBucket))
		if !ok {
			break
		}
		per = append(per, v)
	}
	return total, per
}

func cpuSecondsBetween(ss []sample, name string, from, to time.Time) (float64, bool) {
	a, okA := ticksAt(ss, name, from)
	b, okB := ticksAt(ss, name, to)
	if !okA || !okB {
		return 0, false
	}
	return (b - a) / clkTck, true
}

func ticksAt(ss []sample, name string, t time.Time) (float64, bool) {
	for i := 1; i < len(ss); i++ {
		p, q := ss[i-1], ss[i]
		if t.Before(p.At) || t.After(q.At) {
			continue
		}
		tp, okP := p.CPUTicks[name]
		tq, okQ := q.CPUTicks[name]
		if !okP || !okQ {
			return 0, false
		}
		span := q.At.Sub(p.At)
		if span <= 0 {
			return tq, true
		}
		return tp + (tq-tp)*float64(t.Sub(p.At))/float64(span), true
	}
	return 0, false
}
