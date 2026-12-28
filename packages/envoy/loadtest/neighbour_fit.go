package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"time"
)

// neighbourFitRuns is how many databases run alone for a fit: two unknowns fit any two runs, so a
// fit that can be refused needs more.
const (
	neighbourFitRuns      = 4
	neighbourFitTolerance = 0.1
	// neighbourFitToleranceSmall is for a database with under neighbourFactorWorkShare of the work, whose
	// miss moves the hour's CPU by a fifteenth of itself at most.
	neighbourFitToleranceSmall = 0.15
	// neighbourFitMinutesLeast is the fewest minutes that a run alone keeps where it leaves one out.
	neighbourFitMinutesLeast = 3
	// neighbourSlowTimes is how many times its own median of a window's other minutes the median
	// statement takes the server in a minute in which all of the server was slow.
	neighbourSlowTimes = 2
	// neighbourCommonShareMost is the most that every read may rise by to bring the CPU to its target.
	neighbourCommonShareMost = 1.3
)

// neighbourLimitSlack is what rounding may leave a figure past a limit that it was set to meet.
const neighbourLimitSlack = 1e-9

const (
	neighbourOutcomeBounds  = "factors_within_bounds"
	neighbourOutcomeRuled   = "ruled"
	neighbourOutcomeStands  = "factors_stand"
	neighbourOutcomeLowered = "factors_lowered"
	neighbourOutcomeStop    = "stop"
)

type neighbourIdleMinute struct {
	File        string    `json:"file"`
	SHA256      string    `json:"sha256"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	CPU         float64   `json:"cpu_s_per_s"`
}

// neighbourSlowMinute is a minute in which all of the server was slow: OfOthers, the median over the
// statements of each one's mean time beside its own median in the window's other minutes, is over
// neighbourSlowTimes. It compares no statement with another, so a minute of heavier statements is none.
type neighbourSlowMinute struct {
	Minute     int     `json:"minute"`
	CPU        float64 `json:"cpu_s_per_s"`
	OfOthers   float64 `json:"of_other_minutes_median"`
	Statements int     `json:"statements"`
}

func (m neighbourSlowMinute) String() string {
	return fmt.Sprintf("the median of %d statements took %.1f times its own time of the other minutes in minute %d, at %.3f CPU s/s", m.Statements, m.OfOthers, m.Minute, m.CPU)
}

func neighbourSlowMinutes(run neighbourFile, cpu neighbourMinutes) []neighbourSlowMinute {
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	var times [60][]float64
	for _, d := range run.Databases {
		for _, s := range d.Statements {
			if s.ServerCalls == nil || s.ServerMeanMs == nil {
				continue
			}
			for m := first; m < first+n; m++ {
				var others []float64
				for o := first; o < first+n; o++ {
					if o != m && s.ServerCalls[o] > 0 {
						others = append(others, s.ServerMeanMs[o])
					}
				}
				slices.Sort(others)
				if s.ServerCalls[m] > 0 && len(others) > 0 && median(others) > 0 {
					times[m] = append(times[m], s.ServerMeanMs[m]/median(others))
				}
			}
		}
	}
	var out []neighbourSlowMinute
	for m, of := range times {
		slices.Sort(of)
		if len(of) > 0 && median(of) > neighbourSlowTimes {
			out = append(out, neighbourSlowMinute{Minute: m, CPU: cpu[m], OfOthers: median(of), Statements: len(of)})
		}
	}
	return out
}

// neighbourAloneMeans is the whole instance's CPU, the databases' work and the calls sent of them, a
// second.
type neighbourAloneMeans struct {
	CPU   float64 `json:"cpu_s_per_s"`
	Work  float64 `json:"work_s_per_s"`
	Calls float64 `json:"calls_per_s"`
}

// neighbourAloneRun is a run of one database alone, its means over the minutes its blocks were in
// memory. Whole is those means with the slow minute that the run leaves out.
type neighbourAloneRun struct {
	Database       string    `json:"database"`
	File           string    `json:"file"`
	SHA256         string    `json:"sha256"`
	StartMinute    int       `json:"start_minute"`
	Minutes        int       `json:"minutes"`
	DiskShares     []float64 `json:"disk_shares"`
	FitStartMinute int       `json:"fit_start_minute"`
	FitMinutes     int       `json:"fit_minutes"`
	neighbourAloneMeans
	Fitted      float64               `json:"fitted_cpu_s_per_s"`
	Miss        float64               `json:"off_fitted"`
	SlowMinutes []neighbourSlowMinute `json:"slow_minutes,omitempty"`
	Whole       *neighbourAloneMeans  `json:"with_slow_minute,omitempty"`
}

// neighbourCosts is what a second of work and a call cost. Neither holds the instance's own CPU, which
// the idle minute gives.
type neighbourCosts struct {
	WorkCPU float64 `json:"cpu_s_per_work_s"`
	CallCPU float64 `json:"cpu_s_per_call"`
}

func (c neighbourCosts) of(work, calls float64) float64 { return c.WorkCPU*work + c.CallCPU*calls }

func (c neighbourCosts) String() string {
	return fmt.Sprintf("%.3f CPU seconds a second of work and %.1f µs a call", c.WorkCPU, 1e6*c.CallCPU)
}

// toward is the costs a share of the way from c to other.
func (c neighbourCosts) toward(other neighbourCosts, share float64) neighbourCosts {
	return neighbourCosts{WorkCPU: c.WorkCPU + share*(other.WorkCPU-c.WorkCPU), CallCPU: c.CallCPU + share*(other.CallCPU-c.CallCPU)}
}

// neighbourCostsOf is the least squares of the relative error of each reading's CPU above the idle
// minute's, so that a small one counts as much as a large one. It gives false where every reading has
// the same mix of work and calls, which does not tell the two costs apart.
func neighbourCostsOf(readings []neighbourAloneMeans, idle float64) (neighbourCosts, bool) {
	var ww, wc, cc, w1, c1 float64
	for _, r := range readings {
		w, c := r.Work/(r.CPU-idle), r.Calls/(r.CPU-idle)
		ww, wc, cc, w1, c1 = ww+w*w, wc+w*c, cc+c*c, w1+w, c1+c
	}
	det := ww*cc - wc*wc
	if det <= 1e-9*ww*cc {
		return neighbourCosts{}, false
	}
	return neighbourCosts{WorkCPU: (w1*cc - c1*wc) / det, CallCPU: (c1*ww - w1*wc) / det}, true
}

// neighbourCallFreeCostsOf is the same least squares where a call costs nothing, the least it can.
func neighbourCallFreeCostsOf(readings []neighbourAloneMeans, idle float64) neighbourCosts {
	var ww, w1 float64
	for _, r := range readings {
		w := r.Work / (r.CPU - idle)
		ww, w1 = ww+w*w, w1+w
	}
	return neighbourCosts{WorkCPU: w1 / ww}
}

type neighbourCostFit struct {
	neighbourCosts
	NoFit string `json:"no_fit,omitempty"`
	// Whole is the fit with the slow minute that a run leaves out.
	Whole *neighbourCostFit `json:"with_slow_minute,omitempty"`
}

// neighbourProductionCost is what a group's own work and calls in production, at the multiple, would
// cost by the fit. It counts every database of the group and all its work and calls, those of
// statements that the load does not drive too, since the group's CPU target is their share of the
// instance's whole CPU. Each minute's work is the work target, which follows production's CPU for each
// second of work as the CPU target does; the calls are production's own there.
type neighbourProductionCost struct {
	neighbourForecast
	CPU neighbourMinutes `json:"cpu_s_per_s"`
}

// neighbourLowered is the one share that every factor above neighbourFactorMost was lowered by, and
// the work over the hour that the load then falls short of production's at the multiple.
type neighbourLowered struct {
	Share          float64                `json:"common_share"`
	ForecastBefore []neighbourForecast    `json:"forecast_before"`
	Databases      []neighbourMissingWork `json:"databases"`
	Missing        float64                `json:"missing_work_s_per_s"`
	MissingShare   float64                `json:"missing_work_share"`
}

// neighbourRaised is the one share that the hour's reads were raised by, beside each database's factor,
// and the forecast without it, with each database's work and calls at production's own.
// Each minute's reads were raised by what brings that minute's cost, its calls' too, to one share of its
// target, by Costs.
type neighbourRaised struct {
	Share float64 `json:"common_share"`
	// Needed is the share that would bring the forecast to neighbourTrialAim, where that is above
	// neighbourCommonShareMost and Share is that limit.
	Needed         float64             `json:"common_share_needed,omitempty"`
	ForecastBefore []neighbourForecast `json:"forecast_before"`
	Costs          neighbourCosts      `json:"costs"`
	Growth         *neighbourGrowth    `json:"growth,omitempty"`
	// Under is the forecast if the runs alone, or the trial's own minutes, hold the right costs.
	Under []neighbourForecastUnder `json:"under"`
}

type neighbourForecastUnder struct {
	What     string              `json:"what"`
	Costs    neighbourCosts      `json:"costs"`
	Forecast []neighbourForecast `json:"forecast"`
}

type neighbourMissingWork struct {
	Name         string  `json:"name"`
	FactorBefore float64 `json:"factor_before"`
	WorkTarget   float64 `json:"work_target_s_per_s"`
	Work         float64 `json:"work_s_per_s"`
	Missing      float64 `json:"missing_work_s_per_s"`
	MissingShare float64 `json:"missing_work_share"`
}

func (t *neighbourTrial) readRunsAlone(idle string, alone []string, slowRuling string) error {
	means := func(f neighbourCPUFile, r neighbourAloneRun, leftOut int) neighbourAloneMeans {
		var out neighbourAloneMeans
		n := 0.0
		for m := r.FitStartMinute; m < r.FitStartMinute+r.FitMinutes; m++ {
			if m != leftOut {
				out.CPU, out.Work, out.Calls, n = out.CPU+f.CPUSecondsPerSecond[m], out.Work+f.Databases[0].WorkUs[m]/60e6, out.Calls+f.Databases[0].CallsSent[m], n+1
			}
		}
		if n == 0 {
			return out
		}
		return neighbourAloneMeans{CPU: out.CPU / n, Work: out.Work / n, Calls: out.Calls / n}
	}
	var files []neighbourCPUFile
	slow := 0
	read := func(flag, path string) (neighbourCPUFile, string, error) {
		var f neighbourCPUFile
		b, err := os.ReadFile(path)
		if err != nil {
			return f, "", fmt.Errorf("%s: %w", flag, err)
		}
		if err := json.Unmarshal(b, &f); err != nil {
			return f, "", fmt.Errorf("%s %s: it does not decode as a %s: %w", flag, path, neighbourCPUFileName, err)
		}
		if f.ProfileSHA256 != t.ProfileSHA256 {
			return f, "", fmt.Errorf("%s %s: it is of the profile %s, not the trial's %s", flag, path, f.ProfileSHA256, t.ProfileSHA256)
		}
		sum := sha256.Sum256(b)
		return f, hex.EncodeToString(sum[:]), nil
	}
	if idle != "" {
		f, sum, err := read("-idle", idle)
		if err != nil {
			return err
		}
		if !f.Idle {
			return fmt.Errorf("-idle %s: it is of a run with load, no idle minute", idle)
		}
		t.Idle = &neighbourIdleMinute{File: idle, SHA256: sum, WindowStart: f.WindowStart, WindowEnd: f.WindowEnd, CPU: f.CPUSecondsPerSecond[0]}
	}
	for _, path := range alone {
		f, sum, err := read("-alone", path)
		if err != nil {
			return err
		}
		refuse := func(format string, args ...any) error {
			return fmt.Errorf("-alone %s: %s", path, fmt.Sprintf(format, args...))
		}
		if len(f.Only) != 1 || len(f.Databases) != 1 {
			return refuse("it is no run of one database alone")
		}
		if err := checkNeighbourWindow(f.StartMinute, f.Minutes); err != nil {
			return refuse("%v", err)
		}
		if f.ShareSource == neighbourShareStatements {
			return refuse("%s", neighbourNotInsights)
		}
		shares, err := f.diskShares()
		if err != nil {
			return refuse("%v", err)
		}
		d := f.Databases[0]
		if t.alone(d.Name) != nil {
			return refuse("%s ran alone twice", d.Name)
		}
		r := neighbourAloneRun{Database: d.Name, File: path, SHA256: sum, StartMinute: f.StartMinute, Minutes: len(shares), DiskShares: shares}
		r.FitStartMinute, r.FitMinutes = neighbourInMemory(f.StartMinute, shares)
		r.neighbourAloneMeans = means(f, r, -1)
		for _, m := range f.SlowMinutes {
			if m.Minute >= r.FitStartMinute && m.Minute < r.FitStartMinute+r.FitMinutes {
				r.SlowMinutes = append(r.SlowMinutes, m)
			}
		}
		slow += len(r.SlowMinutes)
		t.Alone, files = append(t.Alone, r), append(files, f)
	}
	if slowRuling == "" || slow != 1 {
		return nil
	}
	i := slices.IndexFunc(t.Alone, func(r neighbourAloneRun) bool { return len(r.SlowMinutes) > 0 })
	if r := &t.Alone[i]; r.FitMinutes > neighbourFitMinutesLeast {
		whole := r.neighbourAloneMeans
		r.Whole, r.neighbourAloneMeans = &whole, means(files[i], *r, r.SlowMinutes[0].Minute)
		t.SlowMinuteRuling = slowRuling
	}
	return nil
}

func (t *neighbourTrial) alone(database string) *neighbourAloneRun {
	for i := range t.Alone {
		if t.Alone[i].Database == database {
			return &t.Alone[i]
		}
	}
	return nil
}

func (t *neighbourTrial) missingRuns(p neighbourProfile) string {
	var missing []string
	if t.Idle == nil {
		missing = append(missing, "no minute with no load")
	}
	for _, db := range slices.Sorted(maps.Keys(p.TrialWindow.Distances)) {
		if t.alone(db) == nil {
			missing = append(missing, "no run of "+db+" alone")
		}
	}
	if len(missing) == 0 && len(t.Alone) < neighbourFitRuns {
		missing = append(missing, fmt.Sprintf("only %d runs of a database alone, of the %d that a fit takes", len(t.Alone), neighbourFitRuns))
	}
	return strings.Join(missing, ", ")
}

// neighbourCostFitOf sets the two costs by the runs alone, and each run's distance from its fitted cost.
// It gives false where the runs set no two costs. A run of a small database may lie further from it.
func (t *neighbourTrial) costFitOf(runs []neighbourAloneRun) (neighbourCostFit, bool) {
	idle := t.Idle.CPU
	var f neighbourCostFit
	var means []neighbourAloneMeans
	for i := range runs {
		r := &runs[i]
		r.Fitted, r.Miss = 0, 0
		cost := r.CPU - idle
		switch {
		case r.FitMinutes == 0:
			f.NoFit = fmt.Sprintf("%s alone had no minute with its blocks in memory", r.Database)
			return f, false
		case cost <= 0:
			f.NoFit = fmt.Sprintf("%s alone cost %.3f CPU s/s, no more than the idle minute's %.3f", r.Database, r.CPU, idle)
			return f, false
		}
		means = append(means, r.neighbourAloneMeans)
	}
	var ok bool
	if f.neighbourCosts, ok = neighbourCostsOf(means, idle); !ok {
		f.NoFit = "the databases all do the same work a call, so their runs do not tell the two costs apart"
		return f, false
	}
	var why []string
	if f.WorkCPU < 0 || f.CallCPU < 0 {
		why = append(why, fmt.Sprintf("a cost is negative (%s)", f.neighbourCosts))
	}
	for i := range runs {
		r := &runs[i]
		r.Fitted = f.of(r.Work, r.Calls)
		if r.Fitted > 0 {
			r.Miss = (r.CPU-idle)/r.Fitted - 1
		}
		most := neighbourFitTolerance
		if d := t.of(r.Database); d != nil && d.WorkShare < neighbourFactorWorkShare {
			most = neighbourFitToleranceSmall
		}
		if math.Abs(r.Miss) > most+neighbourLimitSlack {
			why = append(why, fmt.Sprintf("%s alone cost %+.1f%% from its fitted %.3f CPU s/s, over %.0f%%", r.Database, 100*r.Miss, r.Fitted, 100*most))
		}
	}
	for _, r := range runs {
		for _, m := range r.SlowMinutes {
			if len(why) > 0 && r.Whole == nil {
				why = append(why, fmt.Sprintf("all of the server was slow in %s's run alone: %s", r.Database, m))
			}
		}
	}
	f.NoFit = strings.Join(why, "; ")
	return f, true
}

// fit sets what a second of work and a call cost, and by them what production's own work and calls
// would, from the runs alone.
func (t *neighbourTrial) fit(p neighbourProfile) {
	t.Fit, t.ProductionCost = nil, nil
	if t.missingRuns(p) != "" {
		return
	}
	f, priced := t.costFitOf(t.Alone)
	t.Fit = &f
	whole := slices.Clone(t.Alone)
	for i, r := range whole {
		if r.Whole != nil {
			whole[i].neighbourAloneMeans = *r.Whole
			with, _ := t.costFitOf(whole)
			f.Whole = &with
		}
	}
	if !priced {
		return
	}
	t.forecast(p)
	for _, g := range neighbourGroupCosts(p, func(d neighbourDatabase) neighbourMinutes {
		cost := d.workTarget().scaled(f.WorkCPU)
		for m, calls := range d.Target.Calls {
			cost[m] += f.CallCPU * calls / 60
		}
		return cost
	}) {
		t.ProductionCost = append(t.ProductionCost, neighbourProductionCost{neighbourForecast: neighbourForecastOf(g), CPU: g.CPU})
	}
}

// looseFit is why the hour may not run by a fit that a small database's run misses by more than
// neighbourFitTolerance, empty where every large database's factor and the forecast by both costs are
// within their limits, or where no run misses it so.
func (t *neighbourTrial) looseFit(p neighbourProfile) string {
	i := slices.IndexFunc(t.Alone, func(r neighbourAloneRun) bool { return math.Abs(r.Miss) > neighbourFitTolerance+neighbourLimitSlack })
	if t.Fit == nil || t.Fit.NoFit != "" || i < 0 {
		return ""
	}
	loose := fmt.Sprintf("%s alone cost %+.1f%% from its fitted cost, over %.0f%%, which lets the hour run only", t.Alone[i].Database, 100*t.Alone[i].Miss, 100*neighbourFitTolerance)
	for _, d := range t.Databases {
		if d.outsideBounds() {
			return fmt.Sprintf("%s where every large database's factor is from %g to %g, and %s's is %.3f", loose, neighbourFactorLeast, neighbourFactorMost, d.Name, d.Factor)
		}
	}
	under, why := t.costsUnder()
	if why == "" && len(under) < 2 {
		why = "the trial's minutes do not tell the two costs apart"
	}
	if why != "" {
		return loose + " where the forecast is within its limits by the trial's minutes too, and " + why
	}
	for _, u := range t.forecastUnder(p, under) {
		held := neighbourTrial{Forecast: u.Forecast}
		if outside := held.forecasts(func(f neighbourForecast) bool { return f.over() || f.least() < 1 }); outside != "" {
			return fmt.Sprintf("%s where the forecast is within its limits by both costs, and by %s it is %s", loose, u.What, outside)
		}
	}
	return ""
}

// costsUnder is what a second of work and a call cost by the runs alone and, where they tell the two
// apart, by the trial's own minutes, or why those can hold no such costs.
func (t *neighbourTrial) costsUnder() ([]neighbourForecastUnder, string) {
	under := []neighbourForecastUnder{{What: "the runs alone", Costs: t.Fit.neighbourCosts}}
	costs, ok := neighbourCostsOf(t.MinuteReadings, t.Idle.CPU)
	switch {
	case !ok:
		return under, ""
	case costs.WorkCPU <= 0:
		return under, fmt.Sprintf("the trial's minutes give %s", costs)
	case costs.CallCPU < 0:
		costs = neighbourCallFreeCostsOf(t.MinuteReadings, t.Idle.CPU)
	}
	return append(under, neighbourForecastUnder{What: "the trial's minutes", Costs: costs}), ""
}

func (t neighbourTrial) forecastUnder(p neighbourProfile, under []neighbourForecastUnder) []neighbourForecastUnder {
	out := slices.Clone(under)
	for i := range out {
		t.forecastBy(p, &out[i].Costs)
		out[i].Forecast = t.Forecast
	}
	return out
}

// neighbourForecastEnds is the lowest and the highest figure of every group by any of the costs.
func neighbourForecastEnds(under []neighbourForecastUnder) (lowest, highest float64) {
	lowest = math.Inf(1)
	for _, u := range under {
		for _, f := range u.Forecast {
			lowest, highest = min(lowest, f.least()), max(highest, f.most())
		}
	}
	return lowest, highest
}

// settle takes the trial to its outcome, lowering the factors where that is the outcome, and gives why
// the calibration stops, empty where its hour runs.
func (t *neighbourTrial) settle(p neighbourProfile) string {
	t.Outcome, t.Lowered = neighbourOutcomeStop, nil
	if why := t.stop(); why != "" {
		return why
	}
	if t.Second != nil && t.notRaised != "" {
		return t.notRaised
	}
	if why := t.looseFit(p); why != "" && t.Second == nil {
		return why
	}
	var unruled, refused []string
	ruled := false
	for _, d := range t.Databases {
		ruled = ruled || d.Ruling != ""
		if !d.outsideBounds() || d.Ruling != "" {
			continue
		}
		said := fmt.Sprintf("%s's is %.3f with %s of the neighbours' work", d.Name, d.Factor, neighbourPercent(d.WorkShare))
		unruled = append(unruled, said)
		if d.Factor < neighbourFactorLeast || d.Factor > neighbourFactorMostFitted {
			refused = append(refused, said)
		}
	}
	dear := t.productionOutside()
	why := ""
	switch {
	case len(unruled) == 0 && ruled:
		t.Outcome = neighbourOutcomeRuled
		return ""
	case len(unruled) == 0:
		t.Outcome = neighbourOutcomeBounds
		return ""
	case len(refused) > 0:
		why = fmt.Sprintf("a reads' factor is below %g or above %g", neighbourFactorLeast, neighbourFactorMostFitted)
	case t.Second != nil:
		t.Outcome = neighbourOutcomeStands
		return ""
	case t.Fit == nil:
		why = fmt.Sprintf("a reads' factor above %g needs a fit, and the trial holds %s", neighbourFactorMost, t.missingRuns(p))
	case t.Fit.NoFit != "":
		why = fmt.Sprintf("a reads' factor above %g needs a fit, and the runs alone give no fit", neighbourFactorMost)
	case !slices.ContainsFunc(t.Forecast, neighbourForecast.over):
		t.Outcome = neighbourOutcomeStands
		return ""
	case dear != "":
		why = fmt.Sprintf("the forecast is above a limit, and production's own work and calls would not cost from the hour's target to %.0f%% above it, but %s of it, so the target may be what is wrong", 100*neighbourCPUTolerance, dear)
	case t.lower(p):
		t.Outcome = neighbourOutcomeLowered
		return ""
	default:
		why = fmt.Sprintf("the forecast is above a limit, and no common share of the factors above %g brings it within every one", neighbourFactorMost)
	}
	numbers := []string{"the reads' factors: " + strings.Join(unruled, ", "), "the forecast: " + neighbourForecastsText(t.Forecast)}
	if t.Fit != nil {
		numbers = append(numbers, t.fitLine())
	}
	return fmt.Sprintf("%s: INFRA-7170's architect decides before the hour, each ruling given as -factor-ruling DATABASE=REFERENCE (%s)", why, strings.Join(numbers, "; "))
}

// productionOutside names each group whose forecast is above a limit and whose own work and calls in
// production would not cost its hour's target to neighbourCPUTolerance above it. A group within its
// limits costs what it should, whatever its fitted cost.
func (t *neighbourTrial) productionOutside() string {
	var outside []string
	for i, c := range t.ProductionCost {
		if t.Forecast[i].over() && (c.Hour < 1-neighbourLimitSlack || c.Hour > 1+neighbourCPUTolerance+neighbourLimitSlack) {
			outside = append(outside, fmt.Sprintf("%s's %.3f", c.Group, c.Hour))
		}
	}
	return strings.Join(outside, " and ")
}

// lower multiplies every factor above neighbourFactorMost that no ruling keeps, a small database's too,
// by the largest one share that brings the forecast within its limits.
// It changes nothing and gives false where no share does, or where one takes a factor below its bound.
func (t *neighbourTrial) lower(p neighbourProfile) bool {
	whole, before := slices.Clone(t.Databases), t.Forecast
	lowers := func(d neighbourTrialDatabase) bool { return d.Factor > neighbourFactorMost && d.Ruling == "" }
	within := func(share float64) bool {
		for i, d := range whole {
			if lowers(d) {
				t.Databases[i].Factor, t.Databases[i].MinuteFactors = share*d.Factor, d.MinuteFactors.scaled(share)
			}
		}
		t.forecast(p)
		return !slices.ContainsFunc(t.Forecast, neighbourForecast.over)
	}
	share, above := 0.0, 1.0
	for range 50 {
		if mid := (share + above) / 2; within(mid) {
			share = mid
		} else {
			above = mid
		}
	}
	within(share)
	if slices.ContainsFunc(t.Forecast, func(f neighbourForecast) bool { return f.over() || f.least() < 1 }) ||
		slices.ContainsFunc(t.Databases, func(d neighbourTrialDatabase) bool {
			return d.WorkShare >= neighbourFactorWorkShare && d.Ruling == "" && d.Factor < neighbourFactorLeast
		}) {
		within(1)
		return false
	}
	low := &neighbourLowered{Share: share, ForecastBefore: before}
	var all float64
	for _, d := range p.Databases {
		target := d.workTarget().sum() / 60
		all += target
		i := slices.IndexFunc(whole, func(w neighbourTrialDatabase) bool { return w.Name == d.Name && lowers(w) })
		if i < 0 {
			continue
		}
		m := neighbourMissingWork{Name: d.Name, FactorBefore: whole[i].Factor, WorkTarget: target, Work: t.hourWork(d).sum() / 60}
		m.Missing = max(0, m.WorkTarget-m.Work)
		m.MissingShare = ratio(m.Missing, m.WorkTarget)
		low.Missing += m.Missing
		low.Databases = append(low.Databases, m)
	}
	low.MissingShare = ratio(low.Missing, all)
	t.Lowered = low
	return true
}

// raise takes a load that would fall short of a group's target to its aim: each database's work goes to
// production's own, and the hour's reads then rise by one share, at most neighbourCommonShareMost, which
// is no part of a factor. Below that limit the share puts the lowest and the highest figure of the
// forecasts by both costs equally far from neighbourTrialAim.
//
// A minute's calls do not rise with its CPU, so the work takes what the calls leave of each minute's
// target, and what a call costs decides how much that is. A group's CPU is its share of the work, so
// every database's work rises alike, and its reads make up what its writes do not add. The runs alone
// send fewer calls a second than the hour and may price them wrongly, while the trial's minutes send as
// many but differ little, so the minutes are set by the costs between the two that keep the forecast
// nearest its aim whichever is right. Where the load stays short, or no costs keep it within its limits
// under both, notRaised says why.
//
// With a second trial, the costs and their growth are those by which the minutes of both lie nearest one
// line, and the reads are set by them whatever the first trial's forecast.
func (t *neighbourTrial) raise(p neighbourProfile) {
	t.Raised, t.notRaised, t.short = nil, "", nil
	if t.FactorMinutes < neighbourInMemoryMinutes {
		return
	}
	if t.Second != nil {
		t.take(t.raisedBy(p, neighbourUnder("both trials", t.costsOfBoth())))
		return
	}
	short := t.forecasts(func(f neighbourForecast) bool { return f.least() < 1 }) != ""
	if t.Fit == nil || t.Fit.NoFit != "" {
		if short && t.Fit == nil {
			t.notRaised = "a common share of the reads needs a fit, and the trial holds " + t.missingRuns(p)
		} else if short {
			t.notRaised = "a common share of the reads needs a fit, and the runs alone give no fit"
		}
		return
	}
	under, why := t.costsUnder()
	if lowest, _ := neighbourForecastEnds(t.forecastUnder(p, under)); lowest >= 1 && !short {
		return
	}
	if why != "" {
		t.notRaised = "a common share of the reads needs what a call costs at the hour's rate, and " + why
		return
	}
	t.take(t.raisedBy(p, under))
}

// take is the raised load, or why the reads are not raised.
func (t *neighbourTrial) take(raised neighbourTrial, why string) {
	switch {
	case why != "":
		t.notRaised = why
	case raised.notRaised != "":
		t.notRaised, raised.notRaised = raised.notRaised, ""
		t.short = &raised
	default:
		*t = raised
	}
}

// raisedBy is the load raised to its aim by those costs, notRaised where that leaves a forecast outside
// its limits, or why no load can be raised.
func (t *neighbourTrial) raisedBy(p neighbourProfile, under []neighbourForecastUnder) (neighbourTrial, string) {
	up := *t
	up.Databases, up.Aim, up.notRaised = slices.Clone(t.Databases), 1, ""
	if err := up.setFactors(p); err != nil {
		return up, err.Error()
	}
	whole, before := slices.Clone(up.Databases), up.Forecast
	const steps = 100
	var best neighbourTrial
	nearest := math.Inf(1)
	for i := range steps + 1 {
		costs := under[0].Costs.toward(under[len(under)-1].Costs, float64(i)/steps)
		r := neighbourRaised{ForecastBefore: before, Costs: costs}
		if growth, _ := t.growth(&costs); t.Second != nil {
			r.Growth = &growth
		}
		var off float64
		aim := float64(neighbourTrialAim)
		for range 20 {
			r.Share, r.Needed, aim = up.raiseMinutes(p, whole, costs, aim)
			r.Under = up.forecastUnder(p, under)
			lowest, highest := neighbourForecastEnds(r.Under)
			off = max(highest-neighbourTrialAim, neighbourTrialAim-lowest)
			above := (lowest+highest)/2 - neighbourTrialAim
			if math.Abs(above) < 1e-9 || above < 0 && r.Needed > 0 || above > 0 && r.Share < 1+neighbourLimitSlack {
				break
			}
			aim -= above
		}
		if off < nearest || best.Raised == nil {
			nearest, best = off, up
			best.Databases, best.Raised = slices.Clone(up.Databases), &r
		}
		if len(under) == 1 {
			break
		}
	}
	best.forecastBy(p, &best.Raised.Costs)
	for _, u := range best.Raised.Under {
		held := neighbourTrial{Forecast: u.Forecast}
		if held.forecasts(func(f neighbourForecast) bool { return f.over() || !(f.least() >= 1) }) != "" {
			best.notRaised = fmt.Sprintf("at production's own work and calls it is %s, and the reads raised by %s leave a group outside its limits: %s",
				neighbourForecastsText(before), best.Raised.share(), best.Raised.byEach())
			break
		}
	}
	return best, ""
}

// raiseMinutes raises every database's work of a minute in whole by one share, by its reads alone, that
// brings the minute's cost by those costs to aim of its target, or to the most that
// neighbourCommonShareMost reaches. It answers by how much all reads of the hour rise, where that limit
// holds them by how much they would have to, and what each minute comes to.
func (t *neighbourTrial) raiseMinutes(p neighbourProfile, whole []neighbourTrialDatabase, costs neighbourCosts, aim float64) (share, needed, reached float64) {
	copy(t.Databases, whole)
	var all, rest, calls, target neighbourMinutes
	reads, writes := make([]neighbourMinutes, len(whole)), make([]neighbourMinutes, len(whole))
	for _, d := range p.Databases {
		work := t.hourWork(d)
		i := slices.IndexFunc(whole, func(w neighbourTrialDatabase) bool { return w.Name == d.Name })
		if i >= 0 {
			writes[i] = t.writesWork(d)
		}
		for m := range work {
			calls[m] += d.Target.Calls[m] / 60
			if i < 0 {
				rest[m] += work[m]
				continue
			}
			all[m], reads[i][m] = all[m]+work[m], work[m]-writes[i][m]
		}
	}
	for _, g := range p.Groups {
		for m, v := range g.CPUTarget {
			target[m] += v
		}
	}
	anchor := t.trialOf(costs)
	growth, _ := t.growth(&costs)
	at := func(aim float64) (by []neighbourMinutes, share float64) {
		by = make([]neighbourMinutes, len(whole))
		var raised, before float64
		for m := range all {
			up := ratio(max(0, growth.load(m, aim*target[m])/anchor-t.Idle.CPU-costs.of(rest[m], calls[m])), costs.WorkCPU*all[m])
			for i := range by {
				by[i][m] = 1
				if reads[i][m] > 0 {
					by[i][m] = max(0, up*(reads[i][m]+writes[i][m])-writes[i][m]) / reads[i][m]
				}
				raised, before = raised+by[i][m]*reads[i][m], before+reads[i][m]
			}
		}
		return by, ratio(raised, before)
	}
	by, share := at(aim)
	if held := min(max(share, 1), neighbourCommonShareMost); math.Abs(share-held) > neighbourLimitSlack {
		if share > held {
			needed = share
		}
		for range 20 {
			_, below := at(aim - 0.05)
			aim -= ratio(share-held, share-below) * 0.05
			by, share = at(aim)
		}
	}
	for i := range t.Databases {
		t.Databases[i].MinuteFactors = whole[i].MinuteFactors.times(by[i])
	}
	return share, needed, aim
}

// commonShare is what all reads of the hour together are raised by, beside their databases' factors.
func (t *neighbourTrial) commonShare() float64 {
	if t == nil || t.Raised == nil {
		return 1
	}
	return t.Raised.Share
}

// trialOf is what the trial's minutes cost beside what those costs give them.
func (t *neighbourTrial) trialOf(costs neighbourCosts) float64 {
	var cpu, work, calls float64
	for _, d := range t.Databases {
		cpu, work, calls = cpu+d.CPU, work+d.Work, calls+d.Calls
	}
	return ratio(cpu, t.Idle.CPU+costs.of(work, calls))
}

func (r neighbourRaised) byEach() string {
	var under []string
	for _, u := range r.Under {
		under = append(under, fmt.Sprintf("%s if %s hold the right costs (%s)", neighbourForecastsText(u.Forecast), u.What, u.Costs))
	}
	return strings.Join(under, ", and ")
}

func (r neighbourRaised) share() string {
	if r.Needed > 0 {
		return fmt.Sprintf("a common share of %.3f, where %.3f would be needed for %g of the targets", r.Share, r.Needed, neighbourTrialAim)
	}
	return fmt.Sprintf("a common share of %.3f", r.Share)
}

func (r neighbourRaised) String() string {
	return fmt.Sprintf("with each database's work and calls at production's, the neighbour's CPU would be %s, so the reads are raised by %s, which is no part of a factor, in each minute to one share of its target at %s; the forecast is then %s",
		neighbourForecastsText(r.ForecastBefore), r.share(), r.Costs, r.byEach())
}

func (t neighbourTrial) fitLine() string {
	if len(t.ProductionCost) == 0 {
		return "the runs alone give no fit: " + t.Fit.NoFit
	}
	var runs, costs []string
	for _, r := range t.Alone {
		runs = append(runs, fmt.Sprintf("%s %+.1f%%", r.Database, 100*r.Miss))
	}
	for _, c := range t.ProductionCost {
		costs = append(costs, c.String())
	}
	line := fmt.Sprintf("by the runs alone, less the idle minute's %.3f CPU s/s, a second of work costs %.3f CPU seconds and a call %.1f µs, each run from its fitted cost by %s; production's own work and calls would cost %s",
		t.Idle.CPU, t.Fit.WorkCPU, 1e6*t.Fit.CallCPU, strings.Join(runs, ", "), strings.Join(costs, "; "))
	if t.Fit.NoFit != "" {
		line += "; that is no fit: " + t.Fit.NoFit
	}
	return line
}

func (l neighbourLowered) String() string {
	var each []string
	for _, d := range l.Databases {
		each = append(each, fmt.Sprintf("%s's %.3f of %.3f s/s, %s", d.Name, d.Missing, d.WorkTarget, neighbourPercent(d.MissingShare)))
	}
	return fmt.Sprintf("the forecast was above a limit (%s), so the reads' factors above %g are lowered to %.3f of themselves, one common share, which brings it within the limits: %.3f s/s of work is missing, %s of all the neighbours' (%s)",
		neighbourForecastsText(l.ForecastBefore), neighbourFactorMost, l.Share, l.Missing, neighbourPercent(l.MissingShare), strings.Join(each, "; "))
}

// fitFigures is every figure that the fit, the forecast and the common share give, by what it is.
func (t *neighbourTrial) fitFigures() map[string]float64 {
	out := map[string]float64{}
	if t.Fit != nil {
		out["the CPU of a second of work"], out["the CPU of a call, in µs,"] = t.Fit.WorkCPU, 1e6*t.Fit.CallCPU
	}
	if t.Fit != nil && t.Fit.Whole != nil {
		out["the CPU of a second of work with the slow minute"], out["the CPU of a call with it, in µs,"] = t.Fit.Whole.WorkCPU, 1e6*t.Fit.Whole.CallCPU
	}
	for _, r := range t.Alone {
		out[r.Database+"'s run alone, its fitted CPU,"], out[r.Database+"'s run alone, its distance from that,"] = r.Fitted, r.Miss
	}
	shares := func(what string, f neighbourForecast) {
		out[what+" over the hour"], out[what+" in the p95 minute"], out[what+" in the highest minute"] = f.Hour, f.P95, f.Peak
	}
	for _, f := range t.Forecast {
		shares(f.Group+"'s forecast", f)
	}
	for _, c := range t.ProductionCost {
		what := "the cost of " + c.Group + "'s own work and calls"
		shares(what, c.neighbourForecast)
		out[what+", every minute's together,"] = c.CPU.sum()
	}
	if r := t.Raised; r != nil {
		out["the common share of the reads"], out["the common share needed"] = r.Share, r.Needed
		out["the CPU of a second of work that the minutes are set by"], out["the CPU of a call that they are set by, in µs,"] = r.Costs.WorkCPU, 1e6*r.Costs.CallCPU
		for _, u := range r.Under {
			out["the CPU of a second of work by "+u.What], out["the CPU of a call by "+u.What+", in µs,"] = u.Costs.WorkCPU, 1e6*u.Costs.CallCPU
			for _, f := range u.Forecast {
				shares(f.Group+"'s forecast by the costs of "+u.What, f)
			}
		}
		for _, f := range r.ForecastBefore {
			shares(f.Group+"'s forecast without the common share", f)
		}
	}
	if l := t.Lowered; l != nil {
		out["the common share"], out["the missing work"], out["the missing work's share"] = l.Share, l.Missing, l.MissingShare
		for _, f := range l.ForecastBefore {
			shares(f.Group+"'s forecast before the common share", f)
		}
		for _, d := range l.Databases {
			out[d.Name+"'s factor before the common share"], out[d.Name+"'s missing work"], out[d.Name+"'s missing work's share"] = d.FactorBefore, d.Missing, d.MissingShare
		}
	}
	return out
}

func checkNeighbourFit(stored, recomputed *neighbourTrial) []string {
	var diffs []string
	if stored.Outcome != recomputed.Outcome {
		diffs = append(diffs, fmt.Sprintf("the trial's outcome is %q, recomputed %q", stored.Outcome, recomputed.Outcome))
	}
	got, want := stored.fitFigures(), recomputed.fitFigures()
	all := maps.Clone(got)
	maps.Copy(all, want)
	for _, what := range slices.Sorted(maps.Keys(all)) {
		if !neighbourFigureNear(got[what], want[what]) {
			diffs = append(diffs, fmt.Sprintf("%s is %g, recomputed %g", what, got[what], want[what]))
		}
	}
	return diffs
}

func renderNeighbourFit(md *markdown, run neighbourFile) {
	t := run.Trial
	if t.Fit == nil {
		return
	}
	md.line("\n## The cost of production's own work and calls\n")
	md.line("After the trial, the instance ran one minute with no load, which cost %.3f CPU s/s (%s to %s), and then each large database alone, over whose minutes in memory, but one that a ruling leaves out, its CPU, less that, is set beside its work and the calls it sent. "+
		"The least squares of each run's relative error give %.3f CPU seconds for a second of work and %.1f µs for a call.\n",
		t.Idle.CPU, t.Idle.WindowStart.Format(time.RFC3339), t.Idle.WindowEnd.Format(time.RFC3339), t.Fit.WorkCPU, 1e6*t.Fit.CallCPU)
	if t.Fit.NoFit != "" {
		md.line("That is no fit: %s.\n", mdCell(t.Fit.NoFit))
	}
	md.header("Database alone", "Minutes", "The instance's CPU, s/s", "Work, s/s", "Calls a second", "Fitted CPU above the idle minute's, s/s", "The run's from that")
	for _, r := range t.Alone {
		minutes := r.FitMinutes
		if r.Whole != nil {
			minutes--
		}
		md.row(r.Database, fmt.Sprint(minutes), fmt.Sprintf("%.3f", r.CPU), fmt.Sprintf("%.3f", r.Work), fmt.Sprintf("%.1f", r.Calls), fmt.Sprintf("%.3f", r.Fitted), fmt.Sprintf("%+.1f%%", 100*r.Miss))
	}
	for _, r := range t.Alone {
		for _, m := range r.SlowMinutes {
			if r.Whole == nil {
				md.line("\nAll of the server was slow for a minute of %s's run alone, and the fit keeps that minute: %s.", r.Database, m)
				continue
			}
			with := "and that would be a fit too"
			if t.Fit.Whole.NoFit != "" {
				with = "and that would be no fit: " + mdCell(t.Fit.Whole.NoFit)
			}
			md.line("\nAll of the server was slow for a minute of %s's run alone, and the fit leaves that minute out by a ruling (%s): %s. With it, a second of work would cost %.3f CPU seconds and a call %.1f µs, %s.",
				r.Database, mdCell(t.SlowMinuteRuling), m, t.Fit.Whole.WorkCPU, 1e6*t.Fit.Whole.CallCPU, with)
		}
	}
	if len(t.ProductionCost) > 0 {
		md.line("\nAt those two costs, %g times production's own work and calls would cost this beside each group's CPU target. "+
			"It counts all the work and every call of each database of the group, those of statements that the load does not drive too, since the target is their share of the instance's whole CPU.\n", run.Multiple)
		md.header("Group", "Over the hour, CPU s/s", "In the target's p95 minute", "In its highest minute")
		for _, c := range t.ProductionCost {
			i := slices.IndexFunc(run.Groups, func(g neighbourGroup) bool { return g.Name == c.Group })
			if i < 0 {
				continue
			}
			g := neighbourCPUGroup{CPU: c.CPU, CPUTarget: run.Groups[i].CPUTarget}
			judgeNeighbourCPUGroup(&g, run.Hour, run.Hour, 0, 60)
			beside := func(cpu, target, of float64) string { return fmt.Sprintf("%.3f of %.3f (%.3f)", cpu, target, of) }
			md.row(c.Group, beside(c.CPU.sum()/60, g.CPUTarget.sum()/60, c.Hour), beside(c.CPU[g.CPUP95Minute], g.CPUTarget[g.CPUP95Minute], c.P95),
				beside(c.CPU[g.CPUPeakMinute], g.CPUTarget[g.CPUPeakMinute], c.Peak))
		}
	}
	if t.Lowered == nil {
		return
	}
	l := *t.Lowered
	md.line("\n## The lowered factors\n")
	md.line("With each database's work at %g of production's, the hour's CPU was forecast above a limit (%s), while production's own work and calls would cost the target to %.0f%% above it: only the calls that the factors add are too much. "+
		"So every factor above %g is lowered to %.3f of itself, the largest one share that brings the forecast within the limits. "+
		"%.3f s/s of work is then missing beside %g times production's, %s of all the other databases'.\n",
		t.Aim, neighbourForecastsText(l.ForecastBefore), 100*neighbourCPUTolerance, neighbourFactorMost, l.Share, l.Missing, run.Multiple, neighbourPercent(l.MissingShare))
	md.header("Database", "Factor before", "Factor", "Work target over the hour, s/s", "Work forecast, s/s", "Missing, s/s", "Of its target")
	for _, d := range l.Databases {
		md.row(d.Name, fmt.Sprintf("%.3f", d.FactorBefore), fmt.Sprintf("%.3f", t.of(d.Name).Factor), fmt.Sprintf("%.3f", d.WorkTarget), fmt.Sprintf("%.3f", d.Work), fmt.Sprintf("%.3f", d.Missing), neighbourPercent(d.MissingShare))
	}
}
