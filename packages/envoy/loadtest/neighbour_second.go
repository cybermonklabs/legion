package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
)

// neighbourSecondTrial is a run of some of the hour's minutes at the load that the first trial sets for
// them. A server takes longer over a read the busier it is, and the first trial runs it at less than the
// hour's load, so a forecast from that trial alone puts the hour too low. The minutes of both tell how
// the cost of the load grows with the CPU, and each minute's reads are then set by the cost at its own.
type neighbourSecondTrial struct {
	File          string  `json:"file"`
	SHA256        string  `json:"sha256"`
	ProfileSHA256 string  `json:"profile_sha256"`
	StartMinute   int     `json:"start_minute"`
	Minutes       int     `json:"minutes"`
	CommonShare   float64 `json:"common_share"`
	// Readings are its minutes: the CPU it cost, and the work and calls that the first trial puts there.
	Readings []neighbourAloneMeans `json:"minute_readings"`
	// SlowMinutes are those of the hour in which all of the server was slow, which tell no cost.
	SlowMinutes []int                     `json:"slow_minutes,omitempty"`
	Databases   []neighbourSecondDatabase `json:"databases"`
}

type neighbourSecondDatabase struct {
	Name       string  `json:"name"`
	Work       float64 `json:"work_s_per_s"`
	WorkTarget float64 `json:"work_target_s_per_s"`
	// WorkForecast is its work there by the first trial.
	WorkForecast float64 `json:"work_forecast_s_per_s"`
	// Factor is the reads' factor by which its work would have been the target at this trial's load.
	Factor float64 `json:"factor_at_its_load"`
}

// neighbourGrowth is what a load costs at a CPU, beside what the first trial's cost gives it. Between the
// lowest and the highest CPU of the second trial's minutes it is the line through those minutes, by the
// median slope of their pairs, so that one dear minute does not turn it; above, it
// stays what it is at the highest, and below, it rises to the line from 1 at the first trial's own CPU.
// Each of the second trial's minutes costs its own share of the line besides, since its statements are
// others than the first trial's.
type neighbourGrowth struct {
	FirstCPU    float64   `json:"first_cpu_s_per_s"`
	LowestCPU   float64   `json:"second_lowest_cpu_s_per_s"`
	HighestCPU  float64   `json:"second_highest_cpu_s_per_s"`
	Base        float64   `json:"base"`
	PerCPU      float64   `json:"per_cpu_s_per_s"`
	StartMinute int       `json:"start_minute"`
	OfLine      []float64 `json:"minutes_of_line"`
}

func (g neighbourGrowth) at(cpu float64) float64 {
	line := func(cpu float64) float64 { return g.Base + g.PerCPU*cpu }
	switch {
	case cpu <= g.FirstCPU:
		return 1
	case cpu >= g.LowestCPU:
		return line(min(cpu, g.HighestCPU))
	}
	return 1 + (cpu-g.FirstCPU)/(g.LowestCPU-g.FirstCPU)*(line(g.LowestCPU)-1)
}

func (g neighbourGrowth) none() bool { return g.HighestCPU == 0 }

func (g neighbourGrowth) ofLine(m int) float64 {
	if i := m - g.StartMinute; i >= 0 && i < len(g.OfLine) {
		return g.OfLine[i]
	}
	return 1
}

// load is what costs that CPU in minute m, by the first trial's cost.
func (g neighbourGrowth) load(m int, cpu float64) float64 {
	if g.none() {
		return cpu
	}
	return ratio(cpu, g.at(cpu)*g.ofLine(m))
}

// cpu is load's inverse, the CPU that a load costs in minute m, infinite where no CPU carries it.
func (g neighbourGrowth) cpu(m int, load float64) float64 {
	if g.none() {
		return load
	}
	low, high := 0.0, 10*max(load, g.HighestCPU)
	if g.load(m, high) < load {
		return math.Inf(1)
	}
	for range 60 {
		if mid := (low + high) / 2; g.load(m, mid) < load {
			low = mid
		} else {
			high = mid
		}
	}
	return high
}

func (t *neighbourTrial) loadOf(costs *neighbourCosts, work, calls float64) float64 {
	if costs == nil {
		return t.CPUPerWork * work
	}
	return t.trialOf(*costs) * (t.Idle.CPU + costs.of(work, calls))
}

// growth is how the cost of a load by those costs grows from the first trial to the second, and the
// mean square of the minutes' distances from it. With no second trial a load costs what it cost in the
// first.
func (t *neighbourTrial) growth(costs *neighbourCosts) (neighbourGrowth, float64) {
	if t.Second == nil {
		return neighbourGrowth{}, 0
	}
	over := func(r neighbourAloneMeans) float64 { return ratio(r.CPU, t.loadOf(costs, r.Work, r.Calls)) }
	g := neighbourGrowth{LowestCPU: math.Inf(1), StartMinute: t.Second.StartMinute}
	for _, d := range t.Databases {
		g.FirstCPU += d.CPU
	}
	var told []neighbourAloneMeans
	for i, r := range t.Second.Readings {
		if slices.Contains(t.Second.SlowMinutes, g.StartMinute+i) {
			continue
		}
		told = append(told, r)
		g.LowestCPU, g.HighestCPU = min(g.LowestCPU, r.CPU), max(g.HighestCPU, r.CPU)
	}
	var slopes, bases []float64
	for i, r := range told {
		for _, q := range told[:i] {
			if r.CPU != q.CPU {
				slopes = append(slopes, (over(r)-over(q))/(r.CPU-q.CPU))
			}
		}
	}
	if len(slopes) > 0 {
		slices.Sort(slopes)
		g.PerCPU = median(slopes)
	}
	for _, r := range told {
		bases = append(bases, over(r)-g.PerCPU*r.CPU)
	}
	if len(bases) > 0 {
		slices.Sort(bases)
		g.Base = median(bases)
	}
	for i, r := range t.Second.Readings {
		g.OfLine = append(g.OfLine, 1)
		if !slices.Contains(t.Second.SlowMinutes, g.StartMinute+i) {
			g.OfLine[i] = ratio(over(r), g.at(r.CPU))
		}
	}
	var off float64
	readings := slices.Concat(t.MinuteReadings, told)
	for _, r := range readings {
		off += math.Pow(over(r)-g.at(r.CPU), 2) / float64(len(readings))
	}
	return g, off
}

// tilt is how a database's work grew from the first trial to the second, beside that of all of them: the
// CPU is split between the groups by their work, so one whose reads slow down more takes more of it.
func (t *neighbourTrial) tilt(name string) float64 {
	if t.Second == nil {
		return 1
	}
	var ran, forecast float64
	for _, d := range t.Second.Databases {
		ran, forecast = ran+d.Work, forecast+d.WorkForecast
	}
	for _, d := range t.Second.Databases {
		if grew := ratio(d.Work*forecast, d.WorkForecast*ran); d.Name == name && grew > 0 {
			return grew
		}
	}
	return 1
}

// costsOfBoth is the costs of a second of work and of a call, between those of the runs alone and of the
// first trial's minutes, by which the minutes of both trials lie nearest their growth.
func (t *neighbourTrial) costsOfBoth() neighbourCosts {
	ends := t.pricedCosts()
	const steps = 100
	best, nearest := ends[0], math.Inf(1)
	for i := range steps + 1 {
		costs := ends[0].toward(ends[len(ends)-1], float64(i)/steps)
		if _, off := t.growth(&costs); off < nearest {
			best, nearest = costs, off
		}
	}
	return best
}

// pricedCosts is the costs by the runs alone and by the first trial's minutes, those that hold no
// negative one, whether or not the runs alone fit, or a second of the trial's work alone.
func (t *neighbourTrial) pricedCosts() []neighbourCosts {
	var out []neighbourCosts
	if t.Fit != nil && t.Fit.WorkCPU > 0 && t.Fit.CallCPU >= 0 {
		out = append(out, t.Fit.neighbourCosts)
	}
	if costs, ok := neighbourCostsOf(t.MinuteReadings, t.Idle.CPU); ok && costs.WorkCPU > 0 {
		if costs.CallCPU < 0 {
			costs = neighbourCallFreeCostsOf(t.MinuteReadings, t.Idle.CPU)
		}
		out = append(out, costs)
	}
	if len(out) == 0 {
		out = append(out, neighbourCosts{WorkCPU: t.CPUPerWork})
	}
	return out
}

// forSecond is the load of a second trial: the first's factors, with the reads raised as far as the
// common share may go where the forecast from the first alone says that they need it, and whether or not
// that forecast stops the calibration.
func (t *neighbourTrial) forSecond(p neighbourProfile) (neighbourTrial, error) {
	switch {
	case t.FactorMinutes < neighbourInMemoryMinutes:
		return *t, errors.New(t.stop())
	case t.Idle == nil:
		return *t, errors.New("a second trial needs the first's minute with no load")
	case t.short != nil:
		return *t.short, nil
	case t.notRaised != "":
		load, why := t.raisedBy(p, neighbourUnder("both trials", t.pricedCosts()...))
		if why != "" {
			return *t, errors.New(why)
		}
		return load, nil
	}
	return *t, nil
}

func neighbourUnder(what string, costs ...neighbourCosts) []neighbourForecastUnder {
	var out []neighbourForecastUnder
	for _, c := range costs {
		out = append(out, neighbourForecastUnder{What: what, Costs: c})
	}
	return out
}

// takeSecond sets the reads again by what a second trial of load cost.
func (t *neighbourTrial) takeSecond(p neighbourProfile, load neighbourTrial, second neighbourSecondTrial) {
	second.CommonShare = load.commonShare()
	second.Readings = slices.Clone(second.Readings)
	for i := range second.Readings {
		r, m := &second.Readings[i], second.StartMinute+i
		r.Work, r.Calls = 0, 0
		for _, d := range p.Databases {
			r.Work, r.Calls = r.Work+load.hourWork(d)[m], r.Calls+d.Target.Calls[m]/60
		}
	}
	second.Databases = slices.Clone(second.Databases)
	for i := range second.Databases {
		at := &second.Databases[i]
		d := p.Databases[slices.IndexFunc(p.Databases, func(d neighbourDatabase) bool { return d.Name == at.Name })]
		set, target, writes := load.of(at.Name), d.workTarget(), load.writesWork(d)
		at.WorkForecast = 0
		var raised, work, written float64
		for m := second.StartMinute; m < second.StartMinute+second.Minutes; m++ {
			at.WorkForecast += load.hourWork(d)[m] / float64(second.Minutes)
			raised, work, written = raised+set.MinuteFactors[m]*target[m], work+target[m], written+writes[m]/float64(second.Minutes)
		}
		at.Factor = ratio(raised, work) * ratio(at.WorkTarget-written, at.Work-written)
	}
	t.Second = &second
	t.forecast(p)
	t.raise(p)
}

func readNeighbourSecondTrial(path string, p neighbourProfile, load neighbourTrial) (neighbourSecondTrial, error) {
	refuse := func(format string, args ...any) (neighbourSecondTrial, error) {
		return neighbourSecondTrial{}, fmt.Errorf("-second-trial %s: %s", path, fmt.Sprintf(format, args...))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return neighbourSecondTrial{}, fmt.Errorf("-second-trial: %w", err)
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return refuse("it does not decode as a %s: %v", neighbourCPUFileName, err)
	}
	first, n := f.StartMinute, neighbourWindowMinutes(f.StartMinute, f.Minutes)
	switch {
	case !f.Hour.Equal(p.Hour) || f.Multiple != p.Multiple:
		return refuse("it is of the hour from %s at multiple %g, not of %s at %g", f.Hour.Format("15:04Z"), f.Multiple, p.Hour.Format("15:04Z"), p.Multiple)
	case f.Trial == nil:
		return refuse("it ran the profile %s, which carries no factor: a second trial runs what -for-second-trial writes", f.ProfileSHA256)
	case f.ShareSource == neighbourShareStatements:
		return refuse("%s", neighbourNotInsights)
	}
	if err := checkNeighbourWindow(f.StartMinute, f.Minutes); err != nil {
		return refuse("%v", err)
	}
	shares, err := f.diskShares()
	if err != nil {
		return refuse("%v", err)
	}
	if i := slices.IndexFunc(shares, func(s float64) bool { return s > neighbourInMemoryDiskShare }); i >= 0 {
		return refuse("%s of minute %d's blocks came from disk, over %s", neighbourPercent(shares[i]), first+i, neighbourPercent(neighbourInMemoryDiskShare))
	}
	for m := first; m < first+n; m++ {
		if f.SentShare[m] < neighbourMinuteSentFloor {
			return refuse("%.3f of minute %d's calls were sent and answered, under %g", f.SentShare[m], m, neighbourMinuteSentFloor)
		}
	}
	var slow []int
	for _, s := range f.SlowMinutes {
		slow = append(slow, s.Minute)
	}
	for _, g := range p.Groups {
		p95, _ := neighbourP95Peak(g.CPUTarget)
		_, highest := g.CPUTarget.peak()
		for _, m := range []int{slices.Index(g.CPUTarget[:], p95), highest} {
			switch {
			case g.CPUTarget.sum() == 0:
			case m < first || m >= first+n:
				return refuse("it ran %s, without minute %d, by which %s is judged", neighbourWindowSpan(first, n), m, g.Name)
			case slices.Contains(slow, m):
				return refuse("all of the server was slow in minute %d, by which %s is judged", m, g.Name)
			}
		}
	}
	sum := sha256.Sum256(b)
	second := neighbourSecondTrial{SlowMinutes: slow, File: path, SHA256: hex.EncodeToString(sum[:]), ProfileSHA256: f.ProfileSHA256, StartMinute: first, Minutes: n, Readings: make([]neighbourAloneMeans, n)}
	for _, d := range load.Databases {
		i := slices.IndexFunc(f.Databases, func(got neighbourCPUDatabase) bool { return got.Name == d.Name })
		ran := f.Trial.of(d.Name)
		if i < 0 || ran == nil {
			return refuse("it holds no figures or no factor of %s", d.Name)
		}
		got, at := f.Databases[i], neighbourSecondDatabase{Name: d.Name}
		var scheduled, sent float64
		for m := first; m < first+n; m++ {
			if !neighbourFigureNear(ran.MinuteFactors[m], d.MinuteFactors[m]) {
				return refuse("it ran %s's reads at %g in minute %d, and this trial sets %g: it is a run of another trial's load", d.Name, ran.MinuteFactors[m], m, d.MinuteFactors[m])
			}
			second.Readings[m-first].CPU += got.CPU[m]
			scheduled, sent = scheduled+got.CallsScheduled[m], sent+got.CallsSent[m]
			at.Work, at.WorkTarget = at.Work+got.WorkUs[m]/60e6/float64(n), at.WorkTarget+got.WorkTarget[m]/float64(n)
		}
		if ratio(sent, scheduled) < neighbourMinuteSentFloor {
			return refuse("%.3f of %s's calls were sent and answered, under %g", ratio(sent, scheduled), d.Name, neighbourMinuteSentFloor)
		}
		second.Databases = append(second.Databases, at)
	}
	return second, nil
}

func renderNeighbourSecondTrial(md *markdown, t neighbourTrial) {
	s, r := t.Second, t.Raised
	if s == nil || r == nil || r.Growth == nil {
		return
	}
	md.line("\n## The second trial\n")
	md.line("A server takes longer over a read the busier it is, so %s ran again at the load that the first trial set, with a common share of %.3f (%s, sha256 %s, of the profile %s). "+
		"Beside its cost at the first trial's %.1f CPU s/s, the same load costs %.3f times as much at %.1f and %.3f times at %.1f, and a minute of the second trial from %.3f to %.3f of the line between. Each minute's reads are set by the cost at its own CPU, and those of the second trial's minutes by their own.\n",
		neighbourWindowSpan(s.StartMinute, s.Minutes), s.CommonShare, s.File, s.SHA256, s.ProfileSHA256, r.Growth.FirstCPU, r.Growth.at(r.Growth.LowestCPU), r.Growth.LowestCPU, r.Growth.at(r.Growth.HighestCPU), r.Growth.HighestCPU, slices.Min(r.Growth.OfLine), slices.Max(r.Growth.OfLine))
	md.header("Database", "Work in the second trial, s/s", "The first trial's forecast of it, s/s", "Ten times production's there, s/s", "Factor by which it would have been that", "Its reads in the hour, times production's calls at the multiple")
	for _, d := range s.Databases {
		md.row(d.Name, fmt.Sprintf("%.3f", d.Work), fmt.Sprintf("%.3f", d.WorkForecast), fmt.Sprintf("%.3f", d.WorkTarget), fmt.Sprintf("%.3f", d.Factor), fmt.Sprintf("%.3f", t.of(d.Name).Factor*t.commonShare()))
	}
}
