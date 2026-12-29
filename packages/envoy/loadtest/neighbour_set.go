package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const neighbourFittedReadHash = "fitted-read"

const (
	neighbourSetAim         = 1 + neighbourCPUTolerance/2
	neighbourReadsCostLeast = 0.65
	neighbourReadsCostMost  = 2.5
	neighbourRuledWorkShare = 0.1
	neighbourWorkMost       = 1.3
	// A read whose rows are smaller stays a plain one above production's calls too: explain's plan is
	// about as large as the rows of a small one, and planning it for each call costs more than sending them.
	neighbourSerializeRowBytes = 64 << 10
	// Postgres plans a read inside an explain for its values and runs a prepared one on the general plan:
	// where the two touch other blocks by more than this, every call of the read stays plain.
	neighbourSerializeBlocksApart = 0.1
)

// neighbourSetting is how a profile's reads were set for each minute from earlier trials: each
// database is to cost Aim times the multiple of its own share of production's CPU in that minute. A
// load is the seconds that the server's statements take, each call at the mean of the newest trial
// that ran it, and Rise is what a second of that load costs the server at the load it is part of.
type neighbourSetting struct {
	Aim       float64                `json:"aim"`
	Trials    []neighbourTrial       `json:"trials"`
	ReadForms *neighbourReadForms    `json:"read_forms,omitempty"`
	CPURise   neighbourRise          `json:"cpu_rise"`
	WorkRise  neighbourRise          `json:"work_rise"`
	Databases []neighbourSetDatabase `json:"databases"`
	Forecast  neighbourForecast      `json:"forecast"`
	// TenTimesCalls is the forecast with the multiple of production's calls alone, and TenTimesWork the
	// one with a load that does the multiple of production's work.
	TenTimesCalls    neighbourForecast `json:"ten_times_calls"`
	TenTimesWork     neighbourForecast `json:"ten_times_work"`
	WorkOfProduction float64           `json:"work_of_production"`
	NoTrial          []string          `json:"no_trial,omitempty"`
	// RanForecast is what the reads that the newest trial ran would reach over the hour. These replace
	// them, so it missed.
	RanForecast *neighbourForecast `json:"ran_forecast,omitempty"`
	Beyond      []neighbourBeyond  `json:"beyond,omitempty"`
	Rulings     []neighbourRuling  `json:"rulings,omitempty"`
}

// neighbourBeyond is a limit that a setting passes, and the ruling that allows as much.
type neighbourBeyond struct {
	Limit  string  `json:"limit"`
	Value  float64 `json:"value"`
	Below  bool    `json:"below,omitempty"`
	Text   string  `json:"text"`
	Ruling string  `json:"ruling,omitempty"`
}

func (b neighbourBeyond) String() string {
	if b.Ruling == "" {
		return b.Text
	}
	return b.Text + ", which " + b.Ruling + " allows"
}

// neighbourRuling is INFRA-7170's architect's: the value up to which, or down to which, one limit may be passed.
type neighbourRuling struct {
	Limit     string  `json:"limit"`
	Value     float64 `json:"value"`
	Reference string  `json:"reference"`
}

const (
	neighbourLimitForecast = "forecast"
	neighbourLimitAgain    = "second-miss"
	neighbourLimitWork     = "work"
	neighbourLimitBorrowed = "borrowed"
	neighbourLimitReads    = "reads:"
	neighbourLimitBlocks   = "blocks:"
)

func parseNeighbourRuling(text string) (neighbourRuling, error) {
	limit, rest, ok := strings.Cut(text, "=")
	value, reference, both := strings.Cut(rest, ",")
	v, err := strconv.ParseFloat(value, 64)
	known := slices.Contains([]string{neighbourLimitForecast, neighbourLimitAgain, neighbourLimitWork, neighbourLimitBorrowed}, limit)
	for _, of := range []string{neighbourLimitReads, neighbourLimitBlocks} {
		known = known || strings.HasPrefix(limit, of) && limit != of
	}
	if !ok || !both || !known || err != nil || v <= 0 || reference == "" {
		return neighbourRuling{}, fmt.Errorf("-setting-ruling %q is no LIMIT=VALUE,REFERENCE: LIMIT is %s, %s, %s, %s, %sDATABASE or %sDATABASE, and VALUE how far the ruling lets it go", text,
			neighbourLimitForecast, neighbourLimitAgain, neighbourLimitWork, neighbourLimitBorrowed, neighbourLimitReads, neighbourLimitBlocks)
	}
	return neighbourRuling{Limit: limit, Value: v, Reference: reference}, nil
}

func (b neighbourBeyond) under(rulings []neighbourRuling) neighbourBeyond {
	b.Ruling = ""
	for _, r := range rulings {
		if r.Limit == b.Limit && (b.Below && b.Value >= r.Value || !b.Below && b.Value <= r.Value) {
			b.Ruling = r.Reference
		}
	}
	return b
}

// unruled are the limits passed that no ruling allows.
func (s neighbourSetting) unruled() []string {
	var out []string
	for _, b := range s.Beyond {
		if b.Ruling == "" {
			out = append(out, b.Text)
		}
	}
	return out
}

// posted leaves out the trials' own figures, which the profile alone holds.
func (s *neighbourSetting) posted() *neighbourSetting {
	if s == nil {
		return nil
	}
	out := *s
	out.Trials = slices.Clone(s.Trials)
	for i := range out.Trials {
		out.Trials[i].Databases = nil
	}
	return &out
}

type neighbourSetDatabase struct {
	Name      string  `json:"name"`
	WorkShare float64 `json:"work_share"`
	// ReadsCost and ReadsCalls are its reads over the hour, by what they cost and by their number, over
	// what the multiple of production's cost there and their number.
	ReadsCost    float64          `json:"reads_cost"`
	ReadsCalls   float64          `json:"reads_calls"`
	Minutes      neighbourMinutes `json:"minutes"`
	CPUOfTarget  float64          `json:"cpu_of_target"`
	TargetSPerS  float64          `json:"target_s_per_s"`
	Runs         bool             `json:"runs"`
	NoReadMinute []int            `json:"no_read_minutes,omitempty"`
	// Blocks forecasts a call of its reads over the hour by what each statement's calls touched in the
	// newest trial that ran it: a trial's own minutes mix the statements otherwise.
	Blocks *neighbourCallBlocks `json:"blocks,omitempty"`
}

type neighbourForecast struct {
	Hour         float64 `json:"hour_of_target"`
	P95          float64 `json:"p95_minute_of_target"`
	P95Minute    int     `json:"p95_minute"`
	Peak         float64 `json:"highest_minute_of_target"`
	PeakMinute   int     `json:"highest_minute"`
	Lowest       float64 `json:"lowest_of_target"`
	LowestMinute int     `json:"lowest_minute"`
}

func (f neighbourForecast) String() string {
	return fmt.Sprintf("%.3f of the CPU target over the hour, %.3f in its p95 minute (%d), %.3f in its highest (%d); minute %d lies lowest beside its own, at %.3f",
		f.Hour, f.P95, f.P95Minute, f.Peak, f.PeakMinute, f.LowestMinute, f.Lowest)
}

func (f neighbourForecast) within() bool { return len(f.beyond(neighbourLimitForecast, "")) == 0 }

// beyond is each figure that the hour is judged by and that misses, so that a ruling on one lets no
// worse other one pass.
func (f neighbourForecast) beyond(limit, text string) []neighbourBeyond {
	var out []neighbourBeyond
	for _, c := range []struct {
		what string
		of   float64
	}{{"the hour", f.Hour}, {fmt.Sprintf("the p95 minute (%d)", f.P95Minute), f.P95}, {fmt.Sprintf("the highest minute (%d)", f.PeakMinute), f.Peak}} {
		if c.of < 1 || c.of > 1+neighbourCPUTolerance {
			out = append(out, neighbourBeyond{Limit: limit, Value: c.of, Below: c.of < 1,
				Text: fmt.Sprintf("%s %.3f of the CPU target in %s, not from it to %.0f%% above it", text, c.of, c.what, 100*neighbourCPUTolerance)})
		}
	}
	return out
}

func neighbourForecastOf(cpu, target neighbourMinutes) neighbourForecast {
	p95, _ := neighbourP95Peak(target)
	f := neighbourForecast{Hour: ratio(cpu.sum(), target.sum()), P95Minute: slices.Index(target[:], p95), Lowest: math.Inf(1)}
	_, f.PeakMinute = target.peak()
	f.P95, f.Peak = ratio(cpu[f.P95Minute], target[f.P95Minute]), ratio(cpu[f.PeakMinute], target[f.PeakMinute])
	for m := range cpu {
		if of := ratio(cpu[m], target[m]); target[m] > 0 && of < f.Lowest {
			f.Lowest, f.LowestMinute = of, m
		}
	}
	return f
}

// neighbourReadForms is what a call of each read sends and costs in both forms, as measured on an
// instance that holds the seed.
type neighbourReadForms struct {
	File      string                                      `json:"file"`
	SHA256    string                                      `json:"sha256"`
	Source    string                                      `json:"source"`
	Databases map[string]map[string]neighbourReadFormCost `json:"databases"`
}

type neighbourReadFormCost struct {
	RowBytes    float64 `json:"row_bytes"`
	PlainMs     float64 `json:"plain_ms"`
	SerializeMs float64 `json:"serialize_ms"`
	// PlainBlocks and SerializeBlocks are what the same values touch in each form, planning left out.
	PlainBlocks     float64 `json:"plain_blocks"`
	SerializeBlocks float64 `json:"serialize_blocks"`
}

func (c neighbourReadFormCost) serializes() bool {
	return c.RowBytes > neighbourSerializeRowBytes && math.Abs(c.SerializeBlocks-c.PlainBlocks) <= neighbourSerializeBlocksApart*c.PlainBlocks
}

func readNeighbourReadForms(path string) (*neighbourReadForms, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-read-forms: %w", err)
	}
	var f neighbourReadForms
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("-read-forms %s does not decode: %w", path, err)
	}
	if f.Source == "" || len(f.Databases) == 0 {
		return nil, fmt.Errorf("-read-forms %s holds no source or no database", path)
	}
	for db, reads := range f.Databases {
		for hash, c := range reads {
			if c.RowBytes < 0 || c.PlainMs <= 0 || c.SerializeMs <= 0 || c.PlainBlocks <= 0 || c.SerializeBlocks <= 0 {
				return nil, fmt.Errorf("-read-forms %s gives %s's %s no rows' bytes, or no time or no blocks in one form", path, db, hash)
			}
		}
	}
	sum := sha256.Sum256(b)
	f.File, f.SHA256 = path, hex.EncodeToString(sum[:])
	return &f, nil
}

// neighbourRise is what a second of load costs at the load that it is part of: the line through the
// newest trial's minutes, kept flat above them, and below them the way to the mean of the trial of
// the lowest load.
type neighbourRise struct {
	Base     float64 `json:"base"`
	PerLoad  float64 `json:"per_load"`
	Lowest   float64 `json:"lowest_load"`
	Highest  float64 `json:"highest_load"`
	LowLoad  float64 `json:"low_load,omitempty"`
	LowRate  float64 `json:"low_rate,omitempty"`
	MissMost float64 `json:"miss_most"`
}

func (r neighbourRise) rate(load float64) float64 {
	line := func(at float64) float64 { return r.Base + r.PerLoad*at }
	switch {
	case load >= r.Lowest || r.LowLoad == 0:
		return line(min(max(load, r.Lowest), r.Highest))
	case load <= r.LowLoad:
		return r.LowRate
	}
	return r.LowRate + (load-r.LowLoad)/(r.Lowest-r.LowLoad)*(line(r.Lowest)-r.LowRate)
}

func (r neighbourRise) of(load float64) float64 { return load * r.rate(load) }

// neighbourReach is the lowest x at which of, which rises with it, reaches want.
func neighbourReach(want float64, of func(x float64) float64) float64 {
	low, high := 0.0, 1.0
	for of(high) < want {
		if low, high = high, 2*high; high > 1e9 {
			return math.Inf(1)
		}
	}
	for range 60 {
		if mid := (low + high) / 2; of(mid) < want {
			low = mid
		} else {
			high = mid
		}
	}
	return high
}

func neighbourRiseOf(trials []neighbourTrial, of func(r neighbourTrialMinute) float64) neighbourRise {
	points := trials[len(trials)-1].Readings
	r := neighbourRise{Lowest: math.Inf(1)}
	n := float64(len(points))
	var load, rate float64
	for _, p := range points {
		load, rate = load+p.Load/n, rate+of(p)/p.Load/n
		r.Lowest, r.Highest = min(r.Lowest, p.Load), max(r.Highest, p.Load)
	}
	var apart, both float64
	for _, p := range points {
		apart, both = apart+(p.Load-load)*(p.Load-load), both+(p.Load-load)*(of(p)/p.Load-rate)
	}
	r.PerLoad = ratio(both, apart)
	if both < 0 {
		r.PerLoad = -ratio(-both, apart)
	}
	r.Base = rate - r.PerLoad*load
	for _, p := range points {
		r.MissMost = max(r.MissMost, math.Abs(r.of(p.Load)/of(p)-1))
	}
	for _, t := range trials[:len(trials)-1] {
		var sum, cost float64
		for _, p := range t.Readings {
			sum, cost = sum+p.Load, cost+of(p)
		}
		if mean := sum / float64(len(t.Readings)); mean < r.Lowest && (r.LowLoad == 0 || mean < r.LowLoad) {
			r.LowLoad, r.LowRate = mean, cost/sum
		}
	}
	return r
}

type neighbourRead struct {
	hash       string
	calls      *neighbourMinutes
	production neighbourMinutes
	serialize  bool
}

func (d *neighbourDatabase) reads() []neighbourRead {
	var out []neighbourRead
	for i := range d.Statements {
		s := &d.Statements[i]
		r := neighbourRead{hash: s.Hash, calls: &s.Calls, production: s.Calls, serialize: s.Serialize}
		if s.ProductionCalls != nil {
			r.production = *s.ProductionCalls
		}
		out = append(out, r)
	}
	if d.Fitted != nil {
		out = append(out, neighbourRead{hash: neighbourFittedReadHash, calls: &d.Fitted.Selects, production: d.Fitted.Selects})
	}
	return out
}

type neighbourCallCost struct{ plain, added float64 }

// neighbourLoadModel gives the load of a profile's minute: a call's time by database and statement,
// and each database's writes.
type neighbourLoadModel struct {
	calls  map[[2]string]neighbourCallCost
	writes map[string]neighbourMinutes
}

// readsLoad is what a database's reads take in minute m, in seconds a second, at k times its calls.
func (l neighbourLoadModel) readsLoad(d *neighbourDatabase, m int, k float64) float64 {
	var ms float64
	for _, r := range d.reads() {
		cost := l.calls[[2]string{d.Name, r.hash}]
		calls := k * r.calls[m]
		added := 0.0
		if r.serialize {
			added = max(0, calls-r.production[m])
		}
		ms += (calls-added)*cost.plain + added*cost.added
	}
	return ms / 60e3
}

func (l neighbourLoadModel) load(p neighbourProfile, m int) (all float64, by map[string]float64) {
	by = map[string]float64{}
	for i := range p.Databases {
		if d := &p.Databases[i]; d.IdleSeries == nil {
			by[d.Name] = l.readsLoad(d, m, 1) + l.writes[d.Name][m]
			all += by[d.Name]
		}
	}
	return all, by
}

// newNeighbourLoadModel times each statement by the newest trial that ran it. One that only an older
// trial ran takes its time there, by how much longer the calls of the statements that both ran took.
func newNeighbourLoadModel(p neighbourProfile, trials []neighbourTrial, forms *neighbourReadForms) neighbourLoadModel {
	l := neighbourLoadModel{calls: map[[2]string]neighbourCallCost{}, writes: map[string]neighbourMinutes{}}
	newest := trials[len(trials)-1]
	for i := len(trials) - 1; i >= 0; i-- {
		t := trials[i]
		var here, there float64
		for key, s := range newest.statements() {
			if old, ok := t.statements()[key]; ok && s.MeanMs > 0 && old.MeanMs > 0 {
				calls := s.Calls.sum()
				here, there = here+calls*s.MeanMs, there+calls*old.MeanMs
			}
		}
		longer := 1.0
		if there > 0 {
			longer = here / there
		}
		for key, s := range t.statements() {
			c := l.calls[key]
			if c.plain == 0 {
				c.plain = s.MeanMs * longer
			}
			if c.added == 0 {
				c.added = s.AddedMeanMs * longer
			}
			l.calls[key] = c
		}
	}
	for key, c := range l.calls {
		if c.added > 0 {
			continue
		}
		c.added = c.plain
		if forms != nil {
			if f, ok := forms.Databases[key[0]][key[1]]; ok {
				c.added = c.plain * f.SerializeMs / f.PlainMs
			}
		}
		l.calls[key] = c
	}
	for _, d := range p.Databases {
		var writes, unnamed float64
		for _, s := range newest.of(d.Name) {
			for _, r := range newest.Readings {
				switch ms := s.Calls[r.Minute] * s.MeanMs / 60e3; {
				case s.Unnamed:
					unnamed += ms
				case s.Writes:
					writes += ms
				}
			}
		}
		l.writes[d.Name] = neighbourOver(d.writeStatements(), newest).scaled(writes).plus(neighbourOver(d.unnamedCalls(p.Multiple), newest).scaled(unnamed))
	}
	return l
}

func (d neighbourDatabase) writeStatements() neighbourMinutes {
	var sent neighbourMinutes
	if d.Writes != nil {
		for _, op := range d.Writes.Operations {
			for m := range sent {
				sent[m] += op.Statements[m] + op.SyntheticStatements[m]
			}
		}
	}
	return sent
}

// unnamedCalls is production's calls beyond those of its named reads and its writes, at the multiple.
func (d neighbourDatabase) unnamedCalls(multiple float64) neighbourMinutes {
	calls := d.Target.Calls
	for m, w := range d.writeStatements() {
		calls[m] -= w
	}
	for _, s := range d.Statements {
		production := d.namedCalls(s, multiple)
		for m := range calls {
			calls[m] -= production[m]
		}
	}
	for m := range calls {
		calls[m] = max(0, calls[m])
	}
	return calls
}

// neighbourOver is each minute's part of calls over those of all of the trial's minutes in memory.
func neighbourOver(calls neighbourMinutes, t neighbourTrial) neighbourMinutes {
	var there float64
	for _, r := range t.Readings {
		there += calls[r.Minute]
	}
	for m := range calls {
		if there > 0 {
			calls[m] /= there
		} else {
			calls[m] = 1 / float64(len(t.Readings))
		}
	}
	return calls
}

type neighbourTrial struct {
	File          string    `json:"file"`
	SHA256        string    `json:"sha256"`
	ProfileSHA256 string    `json:"profile_sha256"`
	WindowStart   time.Time `json:"window_start"`
	StartMinute   int       `json:"start_minute"`
	Minutes       int       `json:"minutes"`
	DiskShares    []float64 `json:"disk_shares"`
	// Readings are the minutes in which the tables were in memory.
	Readings  []neighbourTrialMinute              `json:"readings"`
	Databases map[string][]neighbourStatementCost `json:"databases"`
	// NotJudged says of each database whose blocks a call are not judged why.
	NotJudged map[string]string `json:"not_judged,omitempty"`
}

type neighbourTrialMinute struct {
	Minute int     `json:"minute"`
	CPU    float64 `json:"cpu_s_per_s"`
	Work   float64 `json:"work_s_per_s"`
	Load   float64 `json:"load_s_per_s"`
}

func (t neighbourTrial) of(db string) []neighbourStatementCost { return t.Databases[db] }

func (t neighbourTrial) statements() map[[2]string]neighbourStatementCost {
	out := map[[2]string]neighbourStatementCost{}
	for db, costs := range t.Databases {
		for _, s := range costs {
			out[[2]string{db, s.Hash}] = s
		}
	}
	return out
}

func readNeighbourTrial(path string, p neighbourProfile) (neighbourTrial, error) {
	refuse := func(format string, args ...any) (neighbourTrial, error) {
		return neighbourTrial{}, fmt.Errorf("-trials %s: %s", path, fmt.Sprintf(format, args...))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return refuse("%v", err)
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return refuse("it does not decode as a %s: %v", neighbourCPUFileName, err)
	}
	if err := checkNeighbourWindow(f.StartMinute, f.Minutes); err != nil {
		return refuse("%v", err)
	}
	switch {
	case f.Void:
		return refuse("the run is void: %s", strings.Join(f.VoidReasons, "; "))
	case !f.Hour.Equal(p.Hour):
		return refuse("it is of the hour from %s, not %s", f.Hour.Format(time.RFC3339), p.Hour.Format(time.RFC3339))
	case f.Multiple != p.Multiple:
		return refuse("it ran at multiple %g, not %g", f.Multiple, p.Multiple)
	case len(f.Only) > 0:
		return refuse("it is no run of the whole load")
	case f.ShareSource == neighbourShareStatements:
		return refuse("its work is the server's execution time, since Query Insights held none of its instance's, while production's is Query Insights' without I/O and lock waits: read the run again with neighbour-cpu")
	}
	ran := map[string]neighbourCPUDatabase{}
	for _, d := range f.Databases {
		ran[d.Name] = d
	}
	sum := sha256.Sum256(b)
	t := neighbourTrial{File: path, SHA256: hex.EncodeToString(sum[:]), ProfileSHA256: f.ProfileSHA256, WindowStart: f.WindowStart,
		StartMinute: f.StartMinute, Minutes: neighbourWindowMinutes(f.StartMinute, f.Minutes),
		Databases: map[string][]neighbourStatementCost{}, NotJudged: map[string]string{}}
	for _, d := range p.Databases {
		if d.IdleSeries != nil {
			continue
		}
		got, ok := ran[d.Name]
		if !ok {
			return refuse("it holds no figures of %s", d.Name)
		}
		for m, target := range neighbourDatabaseRunOf(d, p.Instance).CPUTarget {
			if !neighbourFigureNear(got.CPUTarget[m], target) {
				return refuse("it ran a profile of other targets: %s's CPU target in minute %d is %g there and %g here", d.Name, m, got.CPUTarget[m], target)
			}
		}
		if len(got.Statements) == 0 && len(d.reads()) > 0 {
			return refuse("it holds no time of %s's statements: read the run again with neighbour-cpu", d.Name)
		}
		t.Databases[d.Name] = got.Statements
		if got.CallBlocks != nil && got.CallBlocks.NotJudged != "" {
			t.NotJudged[d.Name] = got.CallBlocks.NotJudged
		}
	}
	if t.DiskShares, err = f.diskShares(); err != nil {
		return refuse("%v", err)
	}
	first, n := neighbourInMemory(t.StartMinute, t.DiskShares)
	if n < neighbourInMemoryMinutes {
		return refuse("the tables were in memory in its last %d minutes alone, and a trial takes %d", n, neighbourInMemoryMinutes)
	}
	for m := first; m < first+n; m++ {
		r := neighbourTrialMinute{Minute: m}
		for _, d := range f.Databases {
			r.CPU += d.CPU[m]
			r.Work += d.WorkUs[m] / 60e6
		}
		if f.SentShare[m] < neighbourMinuteSentFloor {
			return refuse("it sent %.3f of its calls in minute %d, under %g, so its minutes do not show what the load costs", f.SentShare[m], m, neighbourMinuteSentFloor)
		}
		if r.CPU <= 0 || r.Work <= 0 {
			return refuse("it holds no CPU or no work in minute %d: Cloud Monitoring gives a minute some minutes after it ends, so read the run again with neighbour-cpu", m)
		}
		t.Readings = append(t.Readings, r)
	}
	return t, nil
}

// weigh gives each minute of the trial its load, by the times that l gives the calls that ran.
func (t *neighbourTrial) weigh(l neighbourLoadModel) error {
	for i := range t.Readings {
		r := &t.Readings[i]
		r.Load = 0
		for key, s := range t.statements() {
			cost := l.calls[key]
			r.Load += s.Calls[r.Minute] * cost.plain / 60e3
			if s.AddedCalls != nil {
				r.Load += s.AddedCalls[r.Minute] * cost.added / 60e3
			}
		}
		if r.Load <= 0 {
			return fmt.Errorf("-trials %s: the server timed no statement in minute %d", t.File, r.Minute)
		}
	}
	return nil
}

func neighbourCPUTargets(p neighbourProfile) (all neighbourMinutes, by map[string]neighbourMinutes, work neighbourMinutes, share map[string]float64) {
	by, share = map[string]neighbourMinutes{}, map[string]float64{}
	for _, d := range p.Databases {
		if d.IdleSeries != nil {
			continue
		}
		run := neighbourDatabaseRunOf(d, p.Instance)
		by[d.Name], share[d.Name] = run.CPUTarget, run.WorkTarget.sum()
		for m := range all {
			all[m] += run.CPUTarget[m]
			work[m] += run.WorkTarget[m]
		}
	}
	for db := range share {
		share[db] = ratio(share[db], work.sum())
	}
	return all, by, work, share
}

// ownReads is p with reads that can change apart from p's.
func (p neighbourProfile) ownReads() neighbourProfile {
	p.Databases = slices.Clone(p.Databases)
	for i := range p.Databases {
		d := &p.Databases[i]
		d.Statements = slices.Clone(d.Statements)
		if d.Fitted != nil {
			fitted := *d.Fitted
			d.Fitted = &fitted
		}
	}
	return p
}

// markSerialized has each read of large rows run on the server, above production's calls, without
// sending them. A read that a trial timed and the forms do not hold could send any number of bytes.
func (p *neighbourProfile) markSerialized(trials []neighbourTrial, forms *neighbourReadForms) error {
	for i := range p.Databases {
		d := &p.Databases[i]
		shapes := map[string]string{}
		for j := range d.Statements {
			s := &d.Statements[j]
			shape := neighbourStatementShape(s.Text)
			if other, ok := shapes[shape]; ok {
				return fmt.Errorf("%s's statements %s and %s differ in the length of a list alone, and the server's counters tell neither's calls apart", d.Name, other, s.Hash)
			}
			shapes[shape] = s.Hash
			if forms == nil {
				continue
			}
			form, ok := forms.Databases[d.Name][s.Hash]
			if !ok && slices.ContainsFunc(trials, func(t neighbourTrial) bool {
				_, timed := t.statements()[[2]string{d.Name, s.Hash}]
				return timed
			}) {
				return fmt.Errorf("-read-forms %s does not hold %s's %s, which a trial ran, so nothing tells what its calls send", forms.File, d.Name, s.Hash)
			}
			s.Serialize = form.serializes()
		}
	}
	return nil
}

// setNeighbourReads sets p's reads for each minute from the trials, the newest last, and answers p as it
// was, at the multiple of production's calls, with the times that set the reads.
func setNeighbourReads(p *neighbourProfile, trials []neighbourTrial, forms *neighbourReadForms, rulings []neighbourRuling) (base neighbourProfile, model neighbourLoadModel, err error) {
	if len(trials) == 0 {
		return base, model, errors.New("no trial to set the reads from")
	}
	trials = slices.Clone(trials)
	slices.SortStableFunc(trials, func(a, b neighbourTrial) int { return a.WindowStart.Compare(b.WindowStart) })
	if err := p.markSerialized(trials, forms); err != nil {
		return base, model, err
	}
	set := &neighbourSetting{Aim: neighbourSetAim, ReadForms: forms, Rulings: rulings}
	model = newNeighbourLoadModel(*p, trials, forms)
	for i := range trials {
		trials[i].Readings = slices.Clone(trials[i].Readings)
		if err := trials[i].weigh(model); err != nil {
			return base, model, err
		}
	}
	set.Trials = trials
	set.CPURise = neighbourRiseOf(trials, func(r neighbourTrialMinute) float64 { return r.CPU })
	set.WorkRise = neighbourRiseOf(trials, func(r neighbourTrialMinute) float64 { return r.Work })
	all, targets, work, _ := neighbourCPUTargets(*p)

	var plain, atWork neighbourMinutes
	for m := range plain {
		load, _ := model.load(*p, m)
		plain[m] = set.CPURise.of(load)
		atWork[m] = set.CPURise.of(neighbourReach(work[m], set.WorkRise.of))
	}
	set.TenTimesCalls, set.TenTimesWork = neighbourForecastOf(plain, all), neighbourForecastOf(atWork, all)

	base = p.ownReads()
	for i := range p.Databases {
		d := &p.Databases[i]
		if d.IdleSeries != nil {
			continue
		}
		for j := range d.Statements {
			for _, t := range trials {
				if ran, ok := t.statements()[[2]string{d.Name, d.Statements[j].Hash}]; ok {
					d.Statements[j].ListValues = ran.ListValues
				}
			}
		}
		var times neighbourMinutes
		for m := range times {
			times[m] = 1
			if model.readsLoad(d, m, 1) > 0 && all[m] > 0 {
				want := neighbourReach(set.Aim*all[m], set.CPURise.of)*targets[d.Name][m]/all[m] - model.writes[d.Name][m]
				times[m] = 0
				if want > 0 {
					times[m] = neighbourReach(want, func(k float64) float64 { return model.readsLoad(d, m, k) })
				}
			}
		}
		for _, r := range d.reads() {
			if model.calls[[2]string{d.Name, r.hash}].plain > 0 {
				*r.calls = roundMinutes(r.calls.times(times))
			} else if calls := r.calls.sum(); calls > 0 {
				set.NoTrial = append(set.NoTrial, fmt.Sprintf("%s's %s, %.0f calls over the hour", d.Name, r.hash, calls))
			}
		}
	}
	set.judge(*p, base, model, nil)
	p.Setting = set
	return base, model, nil
}

// judge holds the reads of p, a profile of this setting's hour, beside those of base, which are the
// multiple of production's. The measured minutes cost what they cost in the trial of p's reads.
func (s *neighbourSetting) judge(p, base neighbourProfile, model neighbourLoadModel, measured []neighbourTrialMinute) {
	all, targets, work, share := neighbourCPUTargets(p)
	cpu, did, by := neighbourSetCPU(p, model, *s)
	for _, r := range measured {
		cpu[r.Minute] = r.CPU
	}
	s.Forecast, s.WorkOfProduction, s.Databases = neighbourForecastOf(cpu, all), ratio(did.sum(), work.sum()), nil
	for i := range p.Databases {
		d := &p.Databases[i]
		if d.IdleSeries != nil {
			continue
		}
		before := &base.Databases[slices.IndexFunc(base.Databases, func(b neighbourDatabase) bool { return b.Name == d.Name })]
		to := neighbourSetDatabase{Name: d.Name, WorkShare: share[d.Name], TargetSPerS: targets[d.Name].sum() / 60, CPUOfTarget: ratio(by[d.Name], targets[d.Name].sum())}
		var cost, calls, costBefore, callsBefore float64
		for m := range to.Minutes {
			var now, then float64
			for _, r := range d.reads() {
				now += r.calls[m]
			}
			for _, r := range before.reads() {
				then += r.calls[m]
			}
			to.Minutes[m] = 1
			if then > 0 {
				if to.Minutes[m] = now / then; now == 0 {
					to.NoReadMinute = append(to.NoReadMinute, m)
				}
			}
			cost, costBefore = cost+model.readsLoad(d, m, 1), costBefore+model.readsLoad(before, m, 1)
			calls, callsBefore = calls+now, callsBefore+then
		}
		to.ReadsCost, to.ReadsCalls = ratio(cost, costBefore), ratio(calls, callsBefore)
		to.Runs = costBefore > 0
		to.Blocks = neighbourSetBlocks(d, s.Trials)
		s.Databases = append(s.Databases, to)
	}
	s.Beyond = s.beyond(neighbourBorrowedShare(p.Databases, share))
}

func neighbourBorrowedShare(databases []neighbourDatabase, share map[string]float64) float64 {
	var out float64
	for _, d := range databases {
		if strings.HasPrefix(d.Source, neighbourSourceBorrowed+":") {
			out += share[d.Name]
		}
	}
	return out
}

func neighbourSetBlocks(d *neighbourDatabase, trials []neighbourTrial) *neighbourCallBlocks {
	var b neighbourCallBlocks
	var run, production, ran, leftOut float64
	reads := d.reads()
	for i, r := range reads {
		calls := r.calls.sum()
		if calls == 0 {
			continue
		}
		share := 1.0
		if i < len(d.Statements) {
			share = d.Statements[i].Share
		}
		ran += share
		var plain, added, there float64
		for _, t := range trials {
			c := t.statements()[[2]string{d.Name, r.hash}]
			plain, added, there = cmp.Or(c.Blocks, plain), cmp.Or(c.AddedBlocks, added), cmp.Or(c.ProductionBlocks, there)
		}
		if plain == 0 && added == 0 || there == 0 {
			leftOut += share
			continue
		}
		plain, added = cmp.Or(plain, added), cmp.Or(added, plain)
		var unsent float64
		for m := range r.calls {
			if r.serialize {
				unsent += max(0, r.calls[m]-r.production[m])
			}
		}
		b.Calls += int64(math.Round(calls))
		run, production = run+(calls-unsent)*plain+unsent*added, production+calls*there
	}
	if ran == 0 {
		return nil
	}
	b.LeftOutWorkShare, b.NotJudged = ratio(leftOut, ran), trials[len(trials)-1].NotJudged[d.Name]
	if b.Calls > 0 {
		b.Run, b.Production = run/float64(b.Calls), production/float64(b.Calls)
		b.OfProduction = b.Run / b.Production
		b.Within = math.Abs(b.OfProduction-1) <= neighbourBlockTolerance
	}
	return &b
}

func neighbourSetCPU(p neighbourProfile, model neighbourLoadModel, set neighbourSetting) (cpu, work neighbourMinutes, by map[string]float64) {
	by = map[string]float64{}
	for m := range cpu {
		load, each := model.load(p, m)
		cpu[m], work[m] = set.CPURise.of(load), set.WorkRise.of(load)
		for db, l := range each {
			by[db] += cpu[m] * ratio(l, load)
		}
	}
	return cpu, work, by
}

// beyond names each limit that the setting passes and that INFRA-7170's architect rules on before the hour
// starts.
func (s neighbourSetting) beyond(borrowed float64) []neighbourBeyond {
	var out []neighbourBeyond
	add := func(b neighbourBeyond) { out = append(out, b.under(s.Rulings)) }
	for _, b := range s.Forecast.beyond(neighbourLimitForecast, "the reads reach") {
		add(b)
	}
	if s.WorkOfProduction > neighbourWorkMost {
		add(neighbourBeyond{Limit: neighbourLimitWork, Value: s.WorkOfProduction, Text: fmt.Sprintf("the work of all together is %.2f times ten times production's, above %g", s.WorkOfProduction, neighbourWorkMost)})
	}
	if borrowed > neighbourBorrowedMost {
		add(neighbourBeyond{Limit: neighbourLimitBorrowed, Value: borrowed, Text: fmt.Sprintf("databases that run another's statements hold %s of the work, above %s", neighbourPercent(borrowed), neighbourPercent(neighbourBorrowedMost))})
	}
	for _, d := range s.Databases {
		switch {
		case d.Runs && d.ReadsCost < neighbourReadsCostLeast:
			add(neighbourBeyond{Limit: neighbourLimitReads + d.Name, Value: d.ReadsCost, Below: true, Text: fmt.Sprintf("%s's reads cost %.2f times what ten times production's cost there, below %g", d.Name, d.ReadsCost, neighbourReadsCostLeast)})
		case d.ReadsCost > neighbourReadsCostMost && d.WorkShare >= neighbourRuledWorkShare:
			add(neighbourBeyond{Limit: neighbourLimitReads + d.Name, Value: d.ReadsCost, Text: fmt.Sprintf("%s's reads cost %.2f times what ten times production's cost there, above %g", d.Name, d.ReadsCost, neighbourReadsCostMost)})
		}
	}
	for _, d := range s.Databases {
		if d.Blocks != nil && d.Blocks.outside() {
			add(neighbourBeyond{Limit: neighbourLimitBlocks + d.Name, Value: d.Blocks.OfProduction, Below: d.Blocks.OfProduction < 1, Text: fmt.Sprintf("%s's hour is forecast at %s", d.Name, d.Blocks)})
		}
	}
	return out
}

func (s neighbourSetting) lines() []string {
	newest := s.Trials[len(s.Trials)-1]
	out := []string{fmt.Sprintf("the reads are set for each minute from %d trials, the newest %s (%s): each database at %.2f of its CPU target; the forecast is %s", len(s.Trials), newest.File, neighbourWindowSpan(newest.StartMinute, newest.Minutes), s.Aim, s.Forecast),
		fmt.Sprintf("a second of load costs %.3f CPU seconds at %.1f s/s and %.3f at %.1f; the line misses a minute of the newest trial by up to %.1f%%", s.CPURise.rate(s.CPURise.Lowest), s.CPURise.Lowest, s.CPURise.rate(s.CPURise.Highest), s.CPURise.Highest, 100*s.CPURise.MissMost),
		fmt.Sprintf("the work of all together is %.2f times ten times production's; ten times production's calls alone would reach %s; ten times its work would reach %s", s.WorkOfProduction, s.TenTimesCalls, s.TenTimesWork)}
	for _, d := range s.Databases {
		peak, _ := d.Minutes.peak()
		line := fmt.Sprintf("%s (%s of the work): its reads cost %.2f times what ten times production's cost, in %.2f times their calls, %.2f to %.2f in a minute; its CPU is forecast at %.3f of its own target of %.3f s/s",
			d.Name, neighbourPercent(d.WorkShare), d.ReadsCost, d.ReadsCalls, slices.Min(d.Minutes[:]), peak, d.CPUOfTarget, d.TargetSPerS)
		if d.Blocks != nil {
			line += "; " + d.Blocks.String()
		}
		out = append(out, line)
	}
	if len(s.NoTrial) > 0 {
		out = append(out, "no trial timed these, which keep ten times production's calls and cost nothing in the forecast: "+strings.Join(s.NoTrial, "; "))
	}
	for _, b := range s.Beyond {
		out = append(out, "beyond a limit: "+b.String())
	}
	return out
}

// neighbourStop is the file that a setting beyond its limits leaves in place of a profile: cluster.sh
// calibrate takes it as the end of the calibration before its hour.
type neighbourStop struct {
	Stop    string            `json:"stop"`
	Setting *neighbourSetting `json:"setting"`
}

type neighbourTrialsInput struct {
	paths      []string
	forms, ran string
	rulings    []neighbourRuling
}

// takeNeighbourTrials sets p's reads from the trials. Where the newest one's own reads pass no limit
// without a ruling, the answer is the profile that this trial ran, and p takes its setting. Where they
// meet the CPU limits of the hour and pass another limit, no reads are set again either.
func takeNeighbourTrials(in neighbourTrialsInput, p *neighbourProfile) (stands []byte, err error) {
	var trials []neighbourTrial
	for _, path := range in.paths {
		t, err := readNeighbourTrial(path, *p)
		if err != nil {
			return nil, err
		}
		trials = append(trials, t)
	}
	var forms *neighbourReadForms
	if in.forms != "" {
		if forms, err = readNeighbourReadForms(in.forms); err != nil {
			return nil, err
		}
	}
	base, model, err := setNeighbourReads(p, trials, forms, in.rulings)
	if err != nil {
		return nil, err
	}
	set := p.Setting
	if in.ran == "" {
		return nil, nil
	}
	ran, sum, err := readNeighbourProfile(in.ran)
	if err != nil {
		return nil, fmt.Errorf("-ran: %w", err)
	}
	newest := set.Trials[len(set.Trials)-1]
	switch {
	case newest.ProfileSHA256 != sum:
		return nil, fmt.Errorf("-ran %s has the sha256 %s, and the newest trial, %s, ran the profile %s", in.ran, sum, newest.File, newest.ProfileSHA256)
	case ran.Setting == nil:
		return nil, fmt.Errorf("-ran %s holds reads that no trial set, which no hour runs: give the trials alone", in.ran)
	}
	own := *set
	own.judge(ran, base, model, newest.Readings)
	set.RanForecast, own.RanForecast = &own.Forecast, &own.Forecast
	if len(own.unruled()) == 0 {
		p.Setting = &own
		return os.ReadFile(in.ran)
	}
	if own.Forecast.within() {
		p.Setting = &own
		return nil, nil
	}
	if ran.Setting.RanForecast != nil {
		for _, again := range own.Forecast.beyond(neighbourLimitAgain, "the forecast misses again: the trial's own reads would reach") {
			set.Beyond = append(set.Beyond, again.under(set.Rulings))
		}
	}
	return nil, nil
}

// checkNeighbourSetting is how the stored setting differs from the one that its own trials give. What the
// newest trial's reads reached is of another profile, which this one does not hold.
func checkNeighbourSetting(stored, recomputed *neighbourSetting) []string {
	if stored == nil {
		return nil
	}
	figures := func(s neighbourSetting) (out any) {
		s.RanForecast = nil
		s.Beyond = slices.DeleteFunc(slices.Clone(s.Beyond), func(b neighbourBeyond) bool { return b.Limit == neighbourLimitAgain })
		b, err := json.Marshal(s)
		if err == nil {
			err = json.Unmarshal(b, &out)
		}
		if err != nil {
			return err.Error()
		}
		return out
	}
	diffs := neighbourFigureDiffs("the setting's", figures(*stored), figures(*recomputed))
	if beyond := stored.unruled(); len(beyond) > 0 {
		diffs = append(diffs, "the setting is beyond a limit and holds no ruling on it: "+strings.Join(beyond, "; "))
	}
	return diffs
}

func neighbourFigureDiffs(at string, got, want any) []string {
	differs := []string{fmt.Sprintf("%s is %v, recomputed %v", at, got, want)}
	switch want := want.(type) {
	case float64:
		if got, ok := got.(float64); ok && neighbourFigureNear(got, want) {
			return nil
		}
		return differs
	case []any:
		got, ok := got.([]any)
		if !ok || len(got) != len(want) {
			return differs
		}
		var out []string
		for i := range want {
			name := strconv.Itoa(i)
			if of, ok := want[i].(map[string]any); ok && of["name"] != nil {
				name = fmt.Sprint(of["name"])
			}
			out = append(out, neighbourFigureDiffs(at+" "+name, got[i], want[i])...)
		}
		return out
	case map[string]any:
		got, ok := got.(map[string]any)
		if !ok {
			return differs
		}
		names := maps.Clone(want)
		maps.Copy(names, got)
		var out []string
		for _, name := range slices.Sorted(maps.Keys(names)) {
			if _, ok := want[name].(string); ok && name == "text" {
				continue
			}
			out = append(out, neighbourFigureDiffs(at+" "+name, got[name], want[name])...)
		}
		return out
	}
	if got != want {
		return differs
	}
	return nil
}
