package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

// neighbourTrialAim is the middle of the band the hour's CPU is judged by, so a load that costs a
// little more or less than its trial measured still holds.
const neighbourTrialAim = 1 + neighbourCPUTolerance/2

// Production's neighbour databases together read up to 0.9% of their blocks from disk in a minute,
// and a single one up to a quarter of its own, so the share is weighed over all of them together.
const (
	neighbourInMemoryDiskShare = 0.01
	neighbourInMemoryMinutes   = 5
)

const (
	neighbourFactorLeast     = 0.65
	neighbourFactorMost      = 1.6
	neighbourFactorWorkShare = 0.1
)

const neighbourTrialRunNote = "a trial: part of the hour on a profile that carries no trial's factors is judged against no target and proves nothing"

type neighbourTrial struct {
	File              string                   `json:"file"`
	SHA256            string                   `json:"sha256"`
	ProfileSHA256     string                   `json:"profile_sha256"`
	StartMinute       int                      `json:"start_minute"`
	Minutes           int                      `json:"minutes"`
	DiskShares        []float64                `json:"disk_shares"`
	FactorStartMinute int                      `json:"factor_start_minute"`
	FactorMinutes     int                      `json:"factor_minutes"`
	Aim               float64                  `json:"aim"`
	Databases         []neighbourTrialDatabase `json:"databases,omitempty"`
}

type neighbourTrialDatabase struct {
	Name      string              `json:"name"`
	Factor    float64             `json:"factor"`
	WorkShare float64             `json:"work_share"`
	CPUTarget float64             `json:"cpu_target_s_per_s"`
	CPU       float64             `json:"cpu_s_per_s"`
	WritesCPU float64             `json:"writes_cpu_s_per_s"`
	Blocks    neighbourCallBlocks `json:"call_blocks"`
	Ruling    string              `json:"ruling,omitempty"`
}

// neighbourTrialHeld is what -out holds where a trial lets no profile be written.
type neighbourTrialHeld struct {
	Stop        string         `json:"stop,omitempty"`
	NeedsRuling string         `json:"needs_ruling,omitempty"`
	Trial       neighbourTrial `json:"trial"`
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
				if s.ServerCalls != nil {
					n := s.ServerCalls.sum()
					blocks, calls = blocks+n*s.ServerMeanBlocks, calls+n
				}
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
		if s.ProductionBlocks == 0 || s.ServerCalls == nil || s.ServerCalls.sum() == 0 {
			leftOut += s.Share
			continue
		}
		b.Calls += sent
		run += float64(sent) * s.ServerMeanBlocks
		production += float64(sent) * s.ProductionBlocks
		if s.ServerBlocks == nil {
			continue
		}
		for m := range 15 {
			for i, at := range []int{m, 45 + m} {
				quarterRun[i] += s.ServerBlocks[at]
				quarterProduction[i] += s.ServerCalls[at] * s.ProductionBlocks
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

type neighbourRulings map[string]string

func (r neighbourRulings) String() string { return "" }

func (r neighbourRulings) Set(v string) error {
	db, reference, _ := strings.Cut(v, "=")
	if db == "" || reference == "" {
		return fmt.Errorf("%q is not DATABASE=REFERENCE", v)
	}
	if _, ok := r[db]; ok {
		return fmt.Errorf("%s has a ruling already", db)
	}
	r[db] = reference
	return nil
}

func (f neighbourCPUFile) isTrial() bool {
	return f.Trial == nil && neighbourWindowMinutes(f.StartMinute, f.Minutes) != 60
}

func (d neighbourDatabase) schedulesReads() bool {
	var calls float64
	for _, s := range d.Statements {
		calls += s.Calls.sum()
	}
	if d.Fitted != nil {
		calls += d.Fitted.Selects.sum()
	}
	return calls > 0
}

func takeNeighbourTrial(path, out string, p *neighbourProfile, rulings neighbourRulings, logger *log.Logger) error {
	trial, err := readNeighbourTrial(path, *p)
	if err != nil {
		return err
	}
	held := neighbourTrialHeld{Stop: trial.stop()}
	if held.Stop == "" {
		if err := trial.rule(rulings); err != nil {
			return err
		}
		held.NeedsRuling = trial.unruled()
	}
	for _, line := range trial.lines() {
		logger.Print(line)
	}
	if held.Stop == "" && held.NeedsRuling == "" {
		p.carry(trial)
		return nil
	}
	held.Trial = trial
	if err := writeCompactJSON(out, held); err != nil {
		return err
	}
	if held.Stop != "" {
		return fmt.Errorf("no profile is written, and the calibration stops before its hour: %s; %s holds the trial's figures", held.Stop, out)
	}
	return fmt.Errorf("no profile is written: %s; %s holds the trial's figures", held.NeedsRuling, out)
}

func readNeighbourTrial(path string, p neighbourProfile) (neighbourTrial, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return neighbourTrial{}, fmt.Errorf("-trial: %w", err)
	}
	refuse := func(format string, args ...any) (neighbourTrial, error) {
		return neighbourTrial{}, fmt.Errorf("-trial %s: %s", path, fmt.Sprintf(format, args...))
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return refuse("it does not decode as a %s: %v", neighbourCPUFileName, err)
	}
	switch {
	case !f.Hour.Equal(p.Hour):
		return refuse("it is of the hour from %s, not %s", f.Hour.Format(time.RFC3339), p.Hour.Format(time.RFC3339))
	case f.Multiple != p.Multiple:
		return refuse("it ran at multiple %g, not %g", f.Multiple, p.Multiple)
	case f.Trial != nil:
		return refuse("it ran the profile %s, which carries the factors of the trial %s already: a trial runs a profile that carries none", f.ProfileSHA256, f.Trial.File)
	}
	if err := checkNeighbourWindow(f.StartMinute, f.Minutes); err != nil {
		return refuse("%v", err)
	}
	readings := map[string]neighbourCPUDatabase{}
	for _, d := range f.Databases {
		readings[d.Name] = d
	}
	for _, d := range p.Databases {
		if d.IdleSeries != nil {
			continue
		}
		got, ok := readings[d.Name]
		if !ok {
			return refuse("it holds no figures of %s", d.Name)
		}
		for m, target := range neighbourDatabaseRunOf(d, p.Instance).CPUTarget {
			if !neighbourFigureNear(got.CPUTarget[m], target) {
				return refuse("it ran the profile %s, which is not this one without a trial: %s's CPU target in minute %d is %g there and %g here", f.ProfileSHA256, d.Name, m, got.CPUTarget[m], target)
			}
		}
	}

	sum := sha256.Sum256(b)
	first, n := f.StartMinute, neighbourWindowMinutes(f.StartMinute, f.Minutes)
	t := neighbourTrial{File: path, SHA256: hex.EncodeToString(sum[:]), ProfileSHA256: f.ProfileSHA256, StartMinute: first, Minutes: n, Aim: neighbourTrialAim}
	var missing []int
	for m := first; m < first+n; m++ {
		var disk, accesses float64
		for _, d := range f.Databases {
			disk += d.Disk[m]
			accesses += d.Disk[m] + d.BufferCache[m]
		}
		if f.MeasuredCPU[m] <= 0 || accesses <= 0 {
			missing = append(missing, m)
		}
		t.DiskShares = append(t.DiskShares, ratio(disk, accesses))
	}
	if len(missing) > 0 {
		return refuse("it holds no CPU or no block accesses of the neighbour databases in minutes %v: Cloud Monitoring gives a minute some minutes after it ends, so read the run again with neighbour-cpu", missing)
	}
	t.FactorStartMinute, t.FactorMinutes = neighbourInMemory(first, t.DiskShares)
	if t.FactorMinutes < neighbourInMemoryMinutes {
		return t, nil
	}
	for _, d := range p.Databases {
		if !d.schedulesReads() {
			continue
		}
		got := readings[d.Name]
		var cpu, reads, writes float64
		for m := t.FactorStartMinute; m < t.FactorStartMinute+t.FactorMinutes; m++ {
			cpu, reads, writes = cpu+got.CPU[m], reads+got.ReadsServerMs[m], writes+got.WritesServerMs[m]
		}
		cpu /= float64(t.FactorMinutes)
		if cpu == 0 || reads == 0 {
			return refuse("%s's reads are scheduled and took no time in %s, so no factor can be set for it: it used %.4f CPU-s/s there, and the server timed %.0f ms of its reads and %.0f ms of its writes",
				d.Name, neighbourWindowSpan(t.FactorStartMinute, t.FactorMinutes), cpu, reads, writes)
		}
		if got.CallBlocks == nil {
			return refuse("it holds no blocks for each call of %s, whose reads ran", d.Name)
		}
		t.Databases = append(t.Databases, neighbourTrialDatabase{Name: d.Name, CPU: cpu, WritesCPU: cpu * writes / (reads + writes), Blocks: *got.CallBlocks})
	}
	err = t.setFactors(p)
	return t, err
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

func (t *neighbourTrial) setFactors(p neighbourProfile) error {
	var work float64
	for _, d := range p.Databases {
		work += d.Target.workMs().sum()
	}
	for _, d := range p.Databases {
		if !d.schedulesReads() {
			continue
		}
		got := t.of(d.Name)
		if got == nil {
			return fmt.Errorf("the trial records no figures of %s, whose reads the profile schedules", d.Name)
		}
		reads := got.CPU - got.WritesCPU
		if reads <= 0 {
			return fmt.Errorf("the trial records no CPU of %s's reads, so it sets no factor for them", d.Name)
		}
		target := neighbourDatabaseRunOf(d, p.Instance).CPUTarget
		got.CPUTarget = 0
		for m := t.FactorStartMinute; m < t.FactorStartMinute+t.FactorMinutes; m++ {
			got.CPUTarget += target[m] / float64(t.FactorMinutes)
		}
		got.WorkShare = ratio(d.Target.workMs().sum(), work)
		got.Factor = max(0, t.Aim*got.CPUTarget-got.WritesCPU) / reads
	}
	return nil
}

func (t *neighbourTrial) of(database string) *neighbourTrialDatabase {
	if t == nil {
		return nil
	}
	for i := range t.Databases {
		if t.Databases[i].Name == database {
			return &t.Databases[i]
		}
	}
	return nil
}

func (t neighbourTrial) stop() string {
	if t.FactorMinutes < neighbourInMemoryMinutes {
		var shares []string
		for _, s := range t.DiskShares {
			shares = append(shares, fmt.Sprintf("%.2f%%", 100*s))
		}
		return fmt.Sprintf("the neighbour databases' blocks were in memory in the last %d of the trial's %d minutes, fewer than %d (at most %g%% of a minute's blocks from disk; minute by minute %s)",
			t.FactorMinutes, t.Minutes, neighbourInMemoryMinutes, 100*neighbourInMemoryDiskShare, strings.Join(shares, ", "))
	}
	var outside []string
	for _, d := range t.Databases {
		if d.Blocks.outside() {
			outside = append(outside, d.Name+": "+d.Blocks.String())
		}
	}
	return strings.Join(outside, "; ")
}

func (d neighbourTrialDatabase) outsideBounds() bool {
	return d.WorkShare >= neighbourFactorWorkShare && (d.Factor < neighbourFactorLeast || d.Factor > neighbourFactorMost)
}

func (t *neighbourTrial) rule(rulings neighbourRulings) error {
	for _, db := range slices.Sorted(maps.Keys(rulings)) {
		d := t.of(db)
		switch {
		case d == nil:
			return fmt.Errorf("-factor-ruling names %s, for which the trial sets no factor", db)
		case !d.outsideBounds():
			return fmt.Errorf("-factor-ruling names %s, whose factor of %.3f with %s of the neighbours' work needs no ruling", db, d.Factor, neighbourPercent(d.WorkShare))
		}
		d.Ruling = rulings[db]
	}
	return nil
}

func (t neighbourTrial) unruled() string {
	var waiting []string
	for _, d := range t.Databases {
		if d.outsideBounds() && d.Ruling == "" {
			waiting = append(waiting, fmt.Sprintf("%s's is %.3f with %s of the neighbours' work", d.Name, d.Factor, neighbourPercent(d.WorkShare)))
		}
	}
	if len(waiting) == 0 {
		return ""
	}
	return fmt.Sprintf("a reads' factor below %g or above %g goes to INFRA-7170's architect before the hour, and %s: give each ruling as -factor-ruling DATABASE=REFERENCE",
		neighbourFactorLeast, neighbourFactorMost, strings.Join(waiting, ", "))
}

func (t neighbourTrial) lines() []string {
	out := []string{fmt.Sprintf("trial %s of the profile %s: %s, the blocks in memory from minute %d on, %d minutes",
		t.File, t.ProfileSHA256, neighbourWindowSpan(t.StartMinute, t.Minutes), t.FactorStartMinute, t.FactorMinutes)}
	for _, d := range t.Databases {
		ruling := ""
		if d.Ruling != "" {
			ruling = "; ruled on by " + d.Ruling
		}
		out = append(out, fmt.Sprintf("%s: reads' factor %.3f for %g of a CPU target of %.3f s/s, measured %.3f, its writes %.3f; %s of the neighbours' work; %s%s",
			d.Name, d.Factor, t.Aim, d.CPUTarget, d.CPU, d.WritesCPU, neighbourPercent(d.WorkShare), d.Blocks, ruling))
	}
	return out
}

func (p *neighbourProfile) carry(t neighbourTrial) {
	p.Trial = &t
	for i := range p.Databases {
		d := &p.Databases[i]
		set := t.of(d.Name)
		if set == nil {
			continue
		}
		for j := range d.Statements {
			d.Statements[j].Calls = roundMinutes(d.Statements[j].Calls.scaled(set.Factor))
		}
		if d.Fitted != nil {
			d.Fitted.Selects = roundMinutes(d.Fitted.Selects.scaled(set.Factor))
		}
	}
}

func (t neighbourTrial) recomputed(p neighbourProfile) (neighbourTrial, error) {
	if err := checkNeighbourWindow(t.StartMinute, t.Minutes); err != nil || len(t.DiskShares) != t.Minutes {
		return t, fmt.Errorf("its trial of %d minutes from minute %d holds %d minutes' shares of blocks from disk", t.Minutes, t.StartMinute, len(t.DiskShares))
	}
	t.Databases, t.Aim = slices.Clone(t.Databases), neighbourTrialAim
	t.FactorStartMinute, t.FactorMinutes = neighbourInMemory(t.StartMinute, t.DiskShares)
	if t.FactorMinutes < neighbourInMemoryMinutes {
		return t, errors.New(t.stop())
	}
	err := t.setFactors(p)
	return t, err
}

func checkNeighbourTrial(stored, recomputed *neighbourTrial) []string {
	if stored == nil || recomputed == nil {
		return nil
	}
	var diffs []string
	if stored.FactorStartMinute != recomputed.FactorStartMinute || stored.FactorMinutes != recomputed.FactorMinutes {
		diffs = append(diffs, fmt.Sprintf("the reads' factors come from %s of the trial, recomputed %s",
			neighbourWindowSpan(stored.FactorStartMinute, stored.FactorMinutes), neighbourWindowSpan(recomputed.FactorStartMinute, recomputed.FactorMinutes)))
	}
	if stored.Aim != recomputed.Aim {
		diffs = append(diffs, fmt.Sprintf("the reads' factors aim at %g of the CPU target, not %g", stored.Aim, recomputed.Aim))
	}
	for _, want := range recomputed.Databases {
		got := stored.of(want.Name)
		for _, c := range []struct {
			what      string
			got, want float64
		}{{"reads' factor", got.Factor, want.Factor}, {"CPU target in the trial", got.CPUTarget, want.CPUTarget}, {"share of the neighbours' work", got.WorkShare, want.WorkShare}} {
			if !neighbourFigureNear(c.got, c.want) {
				diffs = append(diffs, fmt.Sprintf("%s's %s is %g, recomputed %g", want.Name, c.what, c.got, c.want))
			}
		}
	}
	for _, held := range []string{recomputed.stop(), recomputed.unruled()} {
		if held != "" {
			diffs = append(diffs, "the trial lets no profile be written: "+held)
		}
	}
	return diffs
}
