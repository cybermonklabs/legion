package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
)

// Production's neighbour databases together read up to 0.9% of their blocks from disk in a minute,
// and a single one up to a quarter of its own, so the share is weighed over all of them together.
const (
	neighbourInMemoryDiskShare = 0.01
	neighbourInMemoryMinutes   = 5
)

const neighbourTrialMinutes = 10

// neighbourTrialRunIn is how many of the trial's minutes run before the first that is judged: the warm-up
// runs at the hour's mean load, and a CPU minute of Cloud Monitoring can hold seconds of the one before.
const neighbourTrialRunIn = 2

const neighbourTrialRunNote = "a trial: part of the hour on a profile whose reads no trial set is judged against no target and proves nothing"

// neighbourTrialWindow is the part of the hour that a trial runs. It holds the hour's highest minute,
// and its p95 minute too where the two lie close enough, since the hour is judged in both. Of those
// parts it is the one whose mean CPU target is nearest the hour's: what a load costs is read from the
// trial's minutes, so they reach down to the hour's usual load.
type neighbourTrialWindow struct {
	StartMinute int `json:"start_minute"`
	Minutes     int `json:"minutes"`
}

func neighbourTrialWindowOf(target neighbourMinutes) neighbourTrialWindow {
	p95, peak := neighbourP95Peak(target)
	judged, highest := slices.Index(target[:], p95), slices.Index(target[:], peak)
	if max(judged-highest, highest-judged) >= neighbourTrialMinutes {
		judged = highest
	}
	best, least := neighbourTrialWindow{Minutes: neighbourTrialMinutes}, math.Inf(1)
	earliest := max(0, max(judged, highest)-neighbourTrialMinutes+1)
	latest := min(max(earliest, min(judged, highest)-neighbourTrialRunIn), 60-neighbourTrialMinutes)
	for start := min(earliest, latest); start <= latest; start++ {
		var sum float64
		for _, v := range target[start : start+neighbourTrialMinutes] {
			sum += v
		}
		if apart := math.Abs(sum/neighbourTrialMinutes - target.sum()/60); apart < least {
			best.StartMinute, least = start, apart
		}
	}
	return best
}

func neighbourTargetLine(target neighbourMinutes) string {
	p95, _ := neighbourP95Peak(target)
	peak, at := target.peak()
	return fmt.Sprintf("%.3f s/s over the hour, %.3f in its p95 minute (%d), %.3f in its highest (%d)", target.sum()/60, p95, slices.Index(target[:], p95), peak, at)
}

type neighbourCallBlocks struct {
	Calls            int64   `json:"calls"`
	Run              float64 `json:"run_per_call"`
	Production       float64 `json:"production_per_call"`
	OfProduction     float64 `json:"of_production"`
	LeftOutWorkShare float64 `json:"left_out_work_share"`
	Within           bool    `json:"within"`
	// Drift is OfProduction in the hour's last 15 minutes over that in its first: a load that empties
	// or fills its tables as it runs reads less or more of them for the same calls.
	Drift     float64 `json:"last_of_first_quarter,omitempty"`
	NotJudged string  `json:"not_judged,omitempty"`
	// AllPerCall is the run's mean over every statement it sent, its writes too, as pg_stat_statements
	// counts production's.
	AllPerCall float64              `json:"all_statements_per_call,omitempty"`
	Stat       *neighbourStatBlocks `json:"production_stat,omitempty"`
}

// spareBorrowers leaves a database that runs another's statements out of the judgement of blocks a
// call: production's records hold what those statements touch in the lender alone.
func (f *neighbourCPUFile) spareBorrowers(run neighbourFile) {
	i := slices.IndexFunc(run.Sources, func(s neighbourSourceShare) bool { return s.Source == neighbourSourceBorrowed })
	if i < 0 || run.Sources[i].WorkShare > neighbourBorrowedMost {
		return
	}
	for j, d := range run.Databases {
		b := f.Databases[j].CallBlocks
		if lender, ok := strings.CutPrefix(d.Source, neighbourSourceBorrowed+":"); ok && b != nil {
			var blocks, calls float64
			for _, s := range d.Statements {
				n, touched := s.touched()
				blocks, calls = blocks+touched, calls+n
			}
			b.AllPerCall, b.Stat = ratio(blocks, calls), d.StatBlocks
			b.NotJudged = fmt.Sprintf("it runs %s's statements, since production's records hold too few of its own, and what a call of them touches there says nothing of it; the databases that do so hold %s of the neighbours' work, at most %s",
				lender, neighbourPercent(run.Sources[i].WorkShare), neighbourPercent(neighbourBorrowedMost))
		}
	}
}

func (b neighbourCallBlocks) outside() bool { return !b.Within && b.NotJudged == "" }

func neighbourCallBlocksOf(d neighbourDatabaseRun) *neighbourCallBlocks {
	var b neighbourCallBlocks
	var run, production, ran, leftOut float64
	var quarterRun, quarterProduction [2]float64
	reads := false
	for _, s := range d.Statements {
		if s.Origin == neighbourOriginWrites {
			continue
		}
		var scheduled, sent int64
		for m := range s.Sent {
			scheduled += s.Scheduled[m]
			sent += s.Sent[m]
		}
		reads = reads || scheduled+sent > 0
		if sent == 0 {
			continue
		}
		ran += s.Share
		calls, blocks := s.touched()
		if s.ProductionBlocks == 0 || calls == 0 {
			leftOut += s.Share
			continue
		}
		b.Calls += sent
		run += float64(sent) * blocks / calls
		production += float64(sent) * s.ProductionBlocks
		if s.ServerBlocks == nil {
			continue
		}
		for m := range 15 {
			for i, at := range []int{m, 45 + m} {
				quarterRun[i] += s.ServerBlocks[at] + s.AddedBlocks[at]
				quarterProduction[i] += (s.ServerCalls[at] + s.AddedCalls[at]) * s.ProductionBlocks
			}
		}
	}
	if !reads {
		return nil
	}
	if b.Calls == 0 {
		b.LeftOutWorkShare = 1
		return &b
	}
	b.Run, b.Production, b.LeftOutWorkShare = run/float64(b.Calls), production/float64(b.Calls), ratio(leftOut, ran)
	b.OfProduction = b.Run / b.Production
	b.Within = math.Abs(b.OfProduction-1) <= neighbourBlockTolerance
	b.Drift = ratio(ratio(quarterRun[1], quarterProduction[1]), ratio(quarterRun[0], quarterProduction[0]))
	return &b
}

func (b neighbourCallBlocks) String() string {
	if b.Calls == 0 {
		return "its blocks for each call are not known: no read statement of it ran whose blocks both the run's server and production's series give"
	}
	outside := ""
	switch {
	case b.NotJudged != "":
		outside = " and not judged (" + b.NotJudged + ")"
	case !b.Within:
		outside = fmt.Sprintf(", over %.0f%% from it", 100*neighbourBlockTolerance)
	}
	return fmt.Sprintf("%.1f blocks a call, %.3f of production's %.1f for the same calls%s, %s of its reads' work left out",
		b.Run, b.OfProduction, b.Production, outside, neighbourPercent(b.LeftOutWorkShare))
}

func (f neighbourCPUFile) isTrial() bool {
	return f.Setting == nil && neighbourWindowMinutes(f.StartMinute, f.Minutes) != 60
}

// diskShares is each minute's share of blocks from disk, of all the databases that ran.
func (f neighbourCPUFile) diskShares() ([]float64, error) {
	var shares []float64
	var missing []int
	for m := f.StartMinute; m < f.StartMinute+neighbourWindowMinutes(f.StartMinute, f.Minutes); m++ {
		var disk, accesses float64
		for _, d := range f.Databases {
			disk += d.Disk[m]
			accesses += d.Disk[m] + d.BufferCache[m]
		}
		if f.MeasuredCPU[m] <= 0 || accesses <= 0 {
			missing = append(missing, m)
		}
		shares = append(shares, ratio(disk, accesses))
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("it holds no CPU or no block accesses of the neighbour databases in minutes %v: Cloud Monitoring gives a minute some minutes after it ends, so read the run again with neighbour-cpu", missing)
	}
	return shares, nil
}

func neighbourFigureNear(got, want float64) bool {
	return math.Abs(got-want) <= 1e-6*max(1, math.Abs(want))
}

func neighbourInMemory(first int, diskShares []float64) (int, int) {
	start := len(diskShares)
	for start > 0 && diskShares[start-1] <= neighbourInMemoryDiskShare {
		start--
	}
	return first + start, len(diskShares) - start
}
