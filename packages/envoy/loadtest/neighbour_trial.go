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

// neighbourTrialAim puts each database's work in the middle of the band that the hour's CPU is judged
// by, so a load that costs a little more or less than its trial measured still holds.
const neighbourTrialAim = 1 + neighbourCPUTolerance/2

// Production's neighbour databases together read up to 0.9% of their blocks from disk in a minute,
// and a single one up to a quarter of its own, so the share is weighed over all of them together.
const (
	neighbourInMemoryDiskShare = 0.01
	neighbourInMemoryMinutes   = 5
)

const (
	neighbourFactorLeast      = 0.65
	neighbourFactorMost       = 1.6
	neighbourFactorMostFitted = 2.5
	neighbourFactorWorkShare  = 0.1
)

// The trial runs neighbourTrialMinutes in a row. A database of at least neighbourLargeWorkShare of the
// neighbours' work is a large one: the window is chosen by the worst of them, and each runs alone after
// a calibration's trial.
const (
	neighbourTrialMinutes   = 20
	neighbourLargeWorkShare = 0.05
)

const neighbourTrialRunNote = "a trial: part of the hour on a profile that carries no trial's factors is judged against no target and proves nothing"

// neighbourTrialWindow is the part of the hour whose statements are most like the whole hour's:
// Distances holds, for each large database that runs its own statements, half the sum of the
// differences between each statement's share of its reads' work there and in the hour.
type neighbourTrialWindow struct {
	StartMinute int                `json:"start_minute"`
	Minutes     int                `json:"minutes"`
	Distances   map[string]float64 `json:"distances"`
}

func (w neighbourTrialWindow) String() string {
	var far []string
	for _, db := range slices.Sorted(maps.Keys(w.Distances)) {
		far = append(far, fmt.Sprintf("%s's by %.1f%%", db, 100*w.Distances[db]))
	}
	if len(far) == 0 {
		return neighbourWindowSpan(w.StartMinute, w.Minutes)
	}
	return fmt.Sprintf("%s, whose mix differs from the hour's least: %s", neighbourWindowSpan(w.StartMinute, w.Minutes), strings.Join(far, ", "))
}

func neighbourTrialWindowOf(databases []neighbourDatabase) neighbourTrialWindow {
	var all float64
	for _, d := range databases {
		all += d.Target.workMs().sum()
	}
	best, least := neighbourTrialWindow{Minutes: neighbourTrialMinutes}, math.Inf(1)
	for start := 0; start+neighbourTrialMinutes <= 60; start++ {
		distances, worst := map[string]float64{}, 0.0
		for _, d := range databases {
			if d.Source == neighbourSourceOwn && d.Target.workMs().sum() >= neighbourLargeWorkShare*all {
				distances[d.Name] = d.mixDistance(start, neighbourTrialMinutes)
				worst = max(worst, distances[d.Name])
			}
		}
		if worst < least {
			best.StartMinute, best.Distances, least = start, distances, worst
		}
	}
	return best
}

func (d neighbourDatabase) mixDistance(start, n int) float64 {
	var part, whole []float64
	var partAll, wholeAll float64
	for _, s := range d.Statements {
		var calls float64
		for m := start; m < start+n; m++ {
			calls += s.Calls[m]
		}
		part, whole = append(part, calls*s.MeanExecMs), append(whole, s.Calls.sum()*s.MeanExecMs)
		partAll, wholeAll = partAll+part[len(part)-1], wholeAll+whole[len(whole)-1]
	}
	var apart float64
	for i := range part {
		apart += math.Abs(ratio(part[i], partAll)-ratio(whole[i], wholeAll)) / 2
	}
	return apart
}

// neighbourReadsChange is the widest change of a minute's reads, down and up, beside the hour's.
func neighbourReadsChange(p neighbourProfile) (change [2]float64) {
	for _, d := range p.Databases {
		if d.ReadsScale == nil {
			continue
		}
		set := p.Trial.of(d.Name)
		for m, v := range d.ReadsScale {
			if set != nil && set.Factor > 0 {
				v *= set.MinuteFactors[m] / (set.Factor * p.Trial.commonShare())
			}
			change[0], change[1] = min(change[0], v-1), max(change[1], v-1)
		}
	}
	return change
}

func neighbourTargetLine(target neighbourMinutes) string {
	p95, _ := neighbourP95Peak(target)
	peak, at := target.peak()
	return fmt.Sprintf("%.3f s/s over the hour, %.3f in its p95 minute (%d), %.3f in its highest (%d)", target.sum()/60, p95, slices.Index(target[:], p95), peak, at)
}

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
	CPUPerWork        float64                  `json:"cpu_s_per_work_s"`
	Forecast          []neighbourForecast      `json:"forecast"`
	Databases         []neighbourTrialDatabase `json:"databases,omitempty"`
	// MinuteReadings are the factors' minutes, one each but those in which all of the server was slow,
	// over every database whose reads are scheduled. Cloud Monitoring's work of a minute covers part of
	// the one before it, and the CPU and the calls do not, so each database's work is shared between the
	// minutes by the server's time in its statements, which the driver reads at the minutes' ends.
	MinuteReadings   []neighbourAloneMeans `json:"minute_readings,omitempty"`
	Idle             *neighbourIdleMinute  `json:"idle,omitempty"`
	Alone            []neighbourAloneRun   `json:"alone,omitempty"`
	Fit              *neighbourCostFit     `json:"fit,omitempty"`
	SlowMinuteRuling string                `json:"slow_minute_ruling,omitempty"`
	// ProductionCost is in the order of Forecast.
	ProductionCost []neighbourProductionCost `json:"production_cost,omitempty"`
	Outcome        string                    `json:"outcome"`
	Lowered        *neighbourLowered         `json:"lowered,omitempty"`
	Raised         *neighbourRaised          `json:"raised,omitempty"`
	Second         *neighbourSecondTrial     `json:"second_trial,omitempty"`
	notRaised      string
	// short is the load raised as far as it may be, where that leaves a forecast outside its limits.
	short *neighbourTrial
}

type neighbourTrialDatabase struct {
	Name   string  `json:"name"`
	Factor float64 `json:"factor"`
	// MinuteFactors is Factor moved between the minutes, each minute's reads making up what its writes
	// leave of the aim, times the share that raises that minute's reads where the reads are raised.
	MinuteFactors neighbourMinutes `json:"minute_factors"`
	WorkShare     float64          `json:"work_share"`
	WorkTarget    float64          `json:"work_target_s_per_s"`
	Work          float64          `json:"work_s_per_s"`
	// WritesWork holds the unnamed calls too, which no factor moves either.
	WritesWork float64             `json:"writes_work_s_per_s"`
	Calls      float64             `json:"calls_per_s"`
	CPU        float64             `json:"cpu_s_per_s"`
	Blocks     neighbourCallBlocks `json:"call_blocks"`
	// UnansweredShare is the calls that were not sent or failed, of those scheduled.
	UnansweredShare float64        `json:"unanswered_share"`
	ListValues      map[string]int `json:"list_values,omitempty"`
	Ruling          string         `json:"ruling,omitempty"`
}

// neighbourForecast is a group's CPU, of its target, over the hour and in the two minutes that its
// target is judged in. The trial's forecast has every database's work at the aim. Where the runs alone
// give a fit, that work and production's calls cost what they do by it, times what the trial cost beside
// its own fitted cost: the factors change the work and not the calls. Else each second of work costs
// the CPU it cost in the trial.
type neighbourForecast struct {
	Group string  `json:"group"`
	Hour  float64 `json:"hour_of_target"`
	P95   float64 `json:"p95_minute_of_target"`
	Peak  float64 `json:"highest_minute_of_target"`
}

func neighbourForecastOf(g neighbourCPUGroup) neighbourForecast {
	return neighbourForecast{Group: g.Name, Hour: g.CPUHourOfTarget, P95: g.CPUP95OfTarget, Peak: g.CPUPeakOfTarget}
}

func (f neighbourForecast) shares() [3]float64 { return [3]float64{f.Hour, f.P95, f.Peak} }

func (f neighbourForecast) least() float64 { return min(f.Hour, f.P95, f.Peak) }

func (f neighbourForecast) most() float64 { return max(f.Hour, f.P95, f.Peak) }

func (f neighbourForecast) over() bool {
	return f.most() > 1+neighbourCPUTolerance+neighbourLimitSlack
}

func (f neighbourForecast) String() string {
	return fmt.Sprintf("%s's %.3f of its target over the hour, %.3f in the target's p95 minute and %.3f in its highest", f.Group, f.Hour, f.P95, f.Peak)
}

// neighbourTrialHeld is what -out holds where a trial lets no profile be written.
type neighbourTrialHeld struct {
	Stop  string         `json:"stop"`
	Trial neighbourTrial `json:"trial"`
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

func takeNeighbourTrial(path, idle string, alone []string, second string, forSecond bool, out string, p *neighbourProfile, rulings neighbourRulings, slowRuling string, logger *log.Logger) error {
	trial, err := readNeighbourTrial(path, *p)
	if err != nil {
		return err
	}
	if err := trial.readRunsAlone(idle, alone, slowRuling); err != nil {
		return err
	}
	if slowRuling != "" && trial.SlowMinuteRuling == "" {
		logger.Printf("-slow-minute-ruling %s leaves no minute out: it takes the runs alone to hold one slow minute in all, in a run that keeps at least %d minutes without it", slowRuling, neighbourFitMinutesLeast)
	}
	trial.fit(*p)
	trial.raise(*p)
	if forSecond || second != "" {
		load, err := trial.forSecond(*p)
		if err != nil {
			return fmt.Errorf("the trial gives no load for a second one: %w", err)
		}
		if forSecond {
			logger.Printf("the load of a second trial: a common share of %.3f, by which the first forecasts %s", load.commonShare(), neighbourForecastsText(load.Forecast))
			p.carry(load)
			return nil
		}
		ran, err := readNeighbourSecondTrial(second, *p, load)
		if err != nil {
			return err
		}
		trial.takeSecond(*p, load, ran)
	}
	if trial.stop() == "" {
		if err := trial.rule(rulings); err != nil {
			return err
		}
	}
	stop := trial.settle(*p)
	for _, line := range trial.lines() {
		logger.Print(line)
	}
	if stop == "" {
		p.carry(trial)
		return nil
	}
	if err := writeCompactJSON(out, neighbourTrialHeld{Stop: stop, Trial: trial}); err != nil {
		return err
	}
	return fmt.Errorf("no profile is written, and the calibration stops before its hour: %s; %s holds the trial's figures", stop, out)
}

const neighbourNotInsights = "its work is the server's execution time, since Query Insights held none of its instance's, while production's is Query Insights' without I/O and lock waits: read the run again with neighbour-cpu"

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
	if f.ShareSource == neighbourShareStatements {
		return refuse("%s", neighbourNotInsights)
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
	if t.DiskShares, err = f.diskShares(); err != nil {
		return refuse("%v", err)
	}
	t.FactorStartMinute, t.FactorMinutes = neighbourInMemory(first, t.DiskShares)
	if t.FactorMinutes < neighbourInMemoryMinutes {
		return t, nil
	}
	readingsBy := make([]neighbourAloneMeans, t.FactorMinutes)
	for _, d := range p.Databases {
		if !d.schedulesReads() {
			continue
		}
		got := readings[d.Name]
		var cpu, work, calls, scheduled, unanswered, reads, writes float64
		for m := t.FactorStartMinute; m < t.FactorStartMinute+t.FactorMinutes; m++ {
			cpu, work = cpu+got.CPU[m]/float64(t.FactorMinutes), work+got.WorkUs[m]/60e6/float64(t.FactorMinutes)
			calls, reads, writes = calls+got.CallsSent[m]/float64(t.FactorMinutes), reads+got.ReadsServerMs[m], writes+got.WritesServerMs[m]
			scheduled, unanswered = scheduled+got.CallsScheduled[m], unanswered+got.CallsScheduled[m]-got.CallsSent[m]
		}
		if work == 0 || reads == 0 {
			return refuse("%s's reads are scheduled and took no time in %s, so no factor can be set for it: it did %.4f s/s of work there, and the server timed %.0f ms of its reads and %.0f ms of its writes",
				d.Name, neighbourWindowSpan(t.FactorStartMinute, t.FactorMinutes), work, reads, writes)
		}
		if got.CallBlocks == nil {
			return refuse("it holds no blocks for each call of %s, whose reads ran", d.Name)
		}
		for i := range readingsBy {
			r, m := &readingsBy[i], t.FactorStartMinute+i
			r.CPU, r.Calls = r.CPU+got.CPU[m], r.Calls+got.CallsSent[m]
			r.Work += work * float64(t.FactorMinutes) * (got.ReadsServerMs[m] + got.WritesServerMs[m]) / (reads + writes)
		}
		t.Databases = append(t.Databases, neighbourTrialDatabase{Name: d.Name, CPU: cpu, Work: work, WritesWork: work * writes / (reads + writes), Calls: calls, Blocks: *got.CallBlocks,
			UnansweredShare: ratio(unanswered, scheduled), ListValues: got.ListValues})
	}
	for i, r := range readingsBy {
		if !slices.ContainsFunc(f.SlowMinutes, func(s neighbourSlowMinute) bool { return s.Minute == t.FactorStartMinute+i }) {
			t.MinuteReadings = append(t.MinuteReadings, r)
		}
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
		reads := got.Work - got.WritesWork
		if reads <= 0 {
			return fmt.Errorf("the trial records no work of %s's reads, so it sets no factor for them", d.Name)
		}
		target := d.workTarget()
		got.WorkTarget = 0
		for m := t.FactorStartMinute; m < t.FactorStartMinute+t.FactorMinutes; m++ {
			got.WorkTarget += target[m] / float64(t.FactorMinutes)
		}
		got.WorkShare = ratio(d.Target.workMs().sum(), work)
		got.Factor = max(0, t.Aim*got.WorkTarget-got.WritesWork) / reads
		writes := t.writesWork(d)
		for m := range got.MinuteFactors {
			got.MinuteFactors[m] = got.Factor
			if target[m] > 0 {
				got.MinuteFactors[m] = max(0, t.Aim-writes[m]/target[m]) * got.WorkTarget / reads
			}
		}
	}
	t.forecast(p)
	return nil
}

// writesWork is what a database's writes cost in each minute of the hour, by the statements they send
// there and what those cost in the factors' minutes; writes scheduled in none of these count evenly.
func (t *neighbourTrial) writesWork(d neighbourDatabase) neighbourMinutes {
	var sent neighbourMinutes
	if d.Writes != nil {
		for _, op := range d.Writes.Operations {
			for m := range sent {
				sent[m] += op.Statements[m] + op.SyntheticStatements[m]
			}
		}
	}
	var mean float64
	for m := t.FactorStartMinute; m < t.FactorStartMinute+t.FactorMinutes; m++ {
		mean += sent[m] / float64(t.FactorMinutes)
	}
	for m := range sent {
		if mean > 0 {
			sent[m] /= mean
		} else {
			sent[m] = 1
		}
	}
	return sent.scaled(t.of(d.Name).WritesWork)
}

// hourWork is the work, in seconds a second, that a database would do in each minute of the hour with
// its reads at their factor, by what its calls took in the trial.
func (t *neighbourTrial) hourWork(d neighbourDatabase) neighbourMinutes {
	target := d.workTarget()
	got := t.of(d.Name)
	if got == nil {
		return target
	}
	work := t.writesWork(d)
	for m, w := range target {
		work[m] += got.MinuteFactors[m] * (got.Work - got.WritesWork) * w / got.WorkTarget
	}
	return work
}

func (t *neighbourTrial) forecast(p neighbourProfile) {
	var costs *neighbourCosts
	if t.Fit != nil && t.Fit.NoFit == "" {
		costs = &t.Fit.neighbourCosts
	}
	t.forecastBy(p, costs)
}

// forecastBy forecasts each group's CPU by what a second of work and a call cost, times what the trial
// cost beside those and, with a second trial, times what the minute's own CPU adds, or by what a second
// of the trial's work cost where costs is nil.
func (t *neighbourTrial) forecastBy(p neighbourProfile, costs *neighbourCosts) {
	var cpu, work float64
	for _, d := range t.Databases {
		cpu, work = cpu+d.CPU, work+d.Work
	}
	t.CPUPerWork, t.Forecast = ratio(cpu, work), nil
	var perWork, all, split, sent neighbourMinutes
	for _, d := range p.Databases {
		tilt := t.tilt(d.Name)
		for m, w := range t.hourWork(d) {
			all[m] += w
			split[m] += tilt * w
			sent[m] += d.Target.Calls[m] / 60
		}
	}
	growth, _ := t.growth(costs)
	for m := range perWork {
		perWork[m] = ratio(growth.cpu(m, t.loadOf(costs, all[m], sent[m])), split[m])
	}
	for _, g := range neighbourGroupCosts(p, func(d neighbourDatabase) neighbourMinutes {
		return t.hourWork(d).scaled(t.tilt(d.Name)).times(perWork)
	}) {
		t.Forecast = append(t.Forecast, neighbourForecastOf(g))
	}
}

func neighbourGroupCosts(p neighbourProfile, cost func(d neighbourDatabase) neighbourMinutes) []neighbourCPUGroup {
	var out []neighbourCPUGroup
	for _, group := range p.Groups {
		if group.CPUTarget.sum() == 0 {
			continue
		}
		g := neighbourCPUGroup{Name: group.Name, CPUTarget: group.CPUTarget}
		for _, d := range p.Databases {
			if !slices.Contains(group.Databases, d.Name) {
				continue
			}
			for m, v := range cost(d) {
				g.CPU[m] += v
			}
		}
		judgeNeighbourCPUGroup(&g, p.Hour, p.Hour, 0, 60)
		out = append(out, g)
	}
	return out
}

func (t neighbourTrial) forecasts(keep func(f neighbourForecast) bool) string {
	var kept []neighbourForecast
	for _, f := range t.Forecast {
		if keep(f) {
			kept = append(kept, f)
		}
	}
	return neighbourForecastsText(kept)
}

func neighbourForecastsText(forecasts []neighbourForecast) string {
	var out []string
	for _, f := range forecasts {
		out = append(out, f.String())
	}
	return strings.Join(out, "; ")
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
		if answered := 1 - d.UnansweredShare; answered < neighbourMinuteSentFloor {
			outside = append(outside, fmt.Sprintf("%s: %.3f of its calls were sent and answered in the minutes that the factors come from, under %g of them, so its work looks less than it is", d.Name, answered, neighbourMinuteSentFloor))
		}
		if d.Blocks.outside() {
			outside = append(outside, d.Name+": "+d.Blocks.String())
		}
	}
	if short := t.forecasts(func(f neighbourForecast) bool { return f.least() < 1 }); short != "" {
		outside = append(outside, fmt.Sprintf("with each database's work at %g of production's, the hour's CPU would fall short of its target: %s (a second of work cost %.3f CPU seconds in the trial), and %s", t.Aim, short, t.CPUPerWork, t.notRaised))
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

func (t neighbourTrial) lines() []string {
	out := []string{fmt.Sprintf("trial %s of the profile %s: %s, the blocks in memory from minute %d on, %d minutes",
		t.File, t.ProfileSHA256, neighbourWindowSpan(t.StartMinute, t.Minutes), t.FactorStartMinute, t.FactorMinutes)}
	for _, d := range t.Databases {
		ruling := ""
		if d.Ruling != "" {
			ruling = "; ruled on by " + d.Ruling
		}
		out = append(out, fmt.Sprintf("%s: reads' factor %.3f for %g of a work target of %.3f s/s, measured %.3f, its writes %.3f, on %.3f CPU s/s; %s of the neighbours' work; %s%s",
			d.Name, d.Factor, t.Aim, d.WorkTarget, d.Work, d.WritesWork, d.CPU, neighbourPercent(d.WorkShare), d.Blocks, ruling))
	}
	if len(t.Forecast) == 0 {
		return out
	}
	out = append(out, fmt.Sprintf("a second of work cost %.3f CPU seconds, so the hour's CPU is forecast at %s", t.CPUPerWork, neighbourForecastsText(t.Forecast)))
	if over := t.forecasts(neighbourForecast.over); over != "" && (t.Outcome == neighbourOutcomeBounds || t.Outcome == neighbourOutcomeRuled) {
		out = append(out, fmt.Sprintf("the forecast is more than %.0f%% above the target with the work right (%s): the factors stay and the hour runs, since the target may be what is wrong", 100*neighbourCPUTolerance, over))
	}
	if t.Fit != nil {
		out = append(out, t.fitLine())
	}
	if t.Lowered != nil {
		out = append(out, t.Lowered.String())
	}
	if t.Raised != nil {
		out = append(out, t.Raised.String())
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
			d.Statements[j].Calls = roundMinutes(d.Statements[j].Calls.times(set.MinuteFactors))
			d.Statements[j].ListValues = set.ListValues[d.Statements[j].Hash]
		}
		if d.Fitted != nil {
			d.Fitted.Selects = roundMinutes(d.Fitted.Selects.times(set.MinuteFactors))
		}
	}
}

// recomputed is the trial made again from what the profile records of it and of the runs alone, and why
// the calibration would stop, empty where it would not.
func (t neighbourTrial) recomputed(p neighbourProfile) (neighbourTrial, string, error) {
	if err := checkNeighbourWindow(t.StartMinute, t.Minutes); err != nil || len(t.DiskShares) != t.Minutes {
		return t, "", fmt.Errorf("its trial of %d minutes from minute %d holds %d minutes' shares of blocks from disk", t.Minutes, t.StartMinute, len(t.DiskShares))
	}
	t.Databases, t.Alone, t.Aim = slices.Clone(t.Databases), slices.Clone(t.Alone), neighbourTrialAim
	second := t.Second
	t.Fit, t.Raised, t.Second = nil, nil, nil
	t.FactorStartMinute, t.FactorMinutes = neighbourInMemory(t.StartMinute, t.DiskShares)
	if t.FactorMinutes < neighbourInMemoryMinutes {
		return t, "", errors.New(t.stop())
	}
	if err := t.setFactors(p); err != nil {
		return t, "", err
	}
	t.fit(p)
	t.raise(p)
	if second != nil {
		load, err := t.forSecond(p)
		if err != nil {
			return t, "", err
		}
		t.takeSecond(p, load, *second)
	}
	stop := t.settle(p)
	return t, stop, nil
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
		}{{"reads' factor", got.Factor, want.Factor}, {"work target in the trial", got.WorkTarget, want.WorkTarget}, {"share of the neighbours' work", got.WorkShare, want.WorkShare}} {
			if !neighbourFigureNear(c.got, c.want) {
				diffs = append(diffs, fmt.Sprintf("%s's %s is %g, recomputed %g", want.Name, c.what, c.got, c.want))
			}
		}
		for m, k := range want.MinuteFactors {
			if !neighbourFigureNear(got.MinuteFactors[m], k) {
				diffs = append(diffs, fmt.Sprintf("%s's reads' factor in minute %d is %g, recomputed %g", want.Name, m, got.MinuteFactors[m], k))
				break
			}
		}
	}
	return append(diffs, checkNeighbourFit(stored, recomputed)...)
}
