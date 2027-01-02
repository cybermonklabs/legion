package main

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	overloadStepsFile   = "overload-steps.json"
	overloadStepMinutes = 60
)

// overloadStep is one part of a run: a name, whole minutes, and the rate as a factor of the run's own.
type overloadStep struct {
	Name     string    `json:"name"`
	Minutes  int       `json:"minutes"`
	Factor   float64   `json:"factor"`
	From     time.Time `json:"from,omitzero"`
	To       time.Time `json:"to,omitzero"`
	stepSpan time.Duration
}

func parseOverloadSteps(text string) ([]overloadStep, error) {
	var steps []overloadStep
	total := 0
	for item := range strings.SplitSeq(text, ",") {
		name, rest, named := strings.Cut(strings.TrimSpace(item), "=")
		length, factor, rated := strings.Cut(rest, "@")
		if !named || !rated || name == "" {
			return nil, fmt.Errorf("-steps: %q is not <name>=<whole minutes>m@<factor>", item)
		}
		span, err := time.ParseDuration(length)
		if err != nil || span < time.Minute || span%time.Minute != 0 {
			return nil, fmt.Errorf("-steps: step %s lasts %q, not whole minutes", name, length)
		}
		f, err := strconv.ParseFloat(factor, 64)
		if err != nil || !finite(f) || f <= 0 {
			return nil, fmt.Errorf("-steps: step %s has the factor %q, not a number above 0", name, factor)
		}
		for _, s := range steps {
			if s.Name == name {
				return nil, fmt.Errorf("-steps: two steps are named %s", name)
			}
		}
		steps = append(steps, overloadStep{Name: name, Minutes: int(span / time.Minute), Factor: f, stepSpan: span})
		total += int(span / time.Minute)
	}
	if total > overloadStepMinutes {
		return nil, fmt.Errorf("-steps: the steps last %d minutes, more than the %d of one run", total, overloadStepMinutes)
	}
	return steps, nil
}

func overloadLength(steps []overloadStep) time.Duration {
	var total time.Duration
	for _, s := range steps {
		total += s.stepSpan
	}
	return total
}

// overloadSchedule is steps as the schedule of an hour, which the replay already sends by the minute.
func overloadSchedule(steps []overloadStep, hour time.Time) *mixScheduleInput {
	doc := mixScheduleDocument{Schema: mixScheduleSchema, Hour: hour, Counts: make([]int64, overloadStepMinutes), Factors: make([]float64, overloadStepMinutes)}
	for i := range doc.Factors {
		doc.Factors[i] = 1
	}
	i := 0
	for _, s := range steps {
		for range s.Minutes {
			doc.Factors[i] = s.Factor
			i++
		}
	}
	for i, f := range doc.Factors {
		doc.Counts[i] = int64(math.Round(1000 * f))
		doc.Total += doc.Counts[i]
		if f > doc.Factors[doc.BusiestMinute] {
			doc.BusiestMinute = i
		}
	}
	doc.Mean = float64(doc.Total) / overloadStepMinutes
	return &mixScheduleInput{name: "steps", doc: doc}
}

func placeOverloadSteps(steps []overloadStep, start time.Time) []overloadStep {
	out := make([]overloadStep, len(steps))
	for i, s := range steps {
		s.From, s.To = start.UTC(), start.Add(s.stepSpan).UTC()
		start = s.To
		out[i] = s
	}
	return out
}

// overloadRun is what -steps and -repeats add to a run of the mix.
type overloadRun struct {
	steps        []overloadStep
	repeats      bool
	inflightCap  int64
	livePages    int
	closeLiveAt  time.Duration
	stalls       []overloadStall
	proxyControl string
}

func (o *overloadRun) check(duration time.Duration) error {
	if o.inflightCap < 0 || o.livePages < -1 || o.closeLiveAt < 0 {
		return errors.New("-inflight-cap, -live-pages and -live-close-at may not be negative")
	}
	if o.closeLiveAt >= duration && o.closeLiveAt > 0 {
		return fmt.Errorf("-live-close-at %s is not inside the window of %s", o.closeLiveAt, duration)
	}
	for _, s := range o.stalls {
		if s.At+s.For > duration {
			return fmt.Errorf("-stall %s ends after the window of %s", s, duration)
		}
		if o.proxyControl == "" {
			return errors.New("-stall needs -proxy-control, the control address of the proxy before Postgres")
		}
	}
	return nil
}

func (st *step) openAttempts(a *api) error {
	o := st.cfg.overload
	if o == nil || st.mix == nil {
		return nil
	}
	if o.inflightCap > 0 {
		st.mix.inflightCap = o.inflightCap
	}
	if !o.repeats {
		return nil
	}
	l, err := newAttemptLog(st.cfg.out, st.mix.windowAgent)
	if err != nil {
		return err
	}
	l.until.Store(math.MaxInt64)
	a.attempts, a.client.Timeout = l, commandDeadline
	return nil
}

// greatestMultiple is the load of the run's fullest step as a multiple of production's.
func (st *step) greatestMultiple() float64 {
	most := 1.0
	if o := st.cfg.overload; o != nil && len(o.steps) > 0 {
		most = slices.MaxFunc(o.steps, func(a, b overloadStep) int { return cmp.Compare(a.Factor, b.Factor) }).Factor
	}
	return most * st.cfg.mixReplay.opt.multiple()
}

func stepFactor(steps []overloadStep, now time.Time) float64 {
	for _, s := range steps {
		if !now.Before(s.From) && now.Before(s.To) {
			return s.Factor
		}
	}
	return 1
}

func (st *step) placeSteps(a *api) {
	o := st.cfg.overload
	if o == nil {
		return
	}
	if st.mix != nil {
		steps, rate := placeOverloadSteps(o.steps, st.winStart), st.cfg.mixReplay.opt.multiple()
		st.mix.sessions.measure(st.winStart, func(now time.Time) float64 { return rate * stepFactor(steps, now) })
	}
	if a.attempts != nil {
		a.attempts.until.Store(st.winEnd.UnixNano())
	}
	if len(o.steps) > 0 {
		writeJSONFile(filepath.Join(st.cfg.out, overloadStepsFile), placeOverloadSteps(o.steps, st.winStart), 0o644, st.lg)
	}
}
