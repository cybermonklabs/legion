package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// loadgen campaign-plan plans one dump's waves of shape runs on its copy before any runs: the
// dump's restores, when each run's clone, measured replay and headroom steps start, and whether
// each replay starts within its window, 24 hours from its copy's ready time (start_by), after which
// the run is void.

// dumpReplayWithin is how long after its window opens a copy's build or a run's start may come.
const dumpReplayWithin = 24 * time.Hour

// copyWindow is the window in which a copy of the dump snapshotted at snapshot must start its build
// (its restore), and runWindow the window in which a run on a copy ready at copyReady must start
// (its replay's warm-up). Every rule of the window and of lateness in campaign-plan, shapes-report
// and the campaign reads them here, so that a change of the window is made in one place.
func copyWindow(snapshot time.Time) (start, end time.Time) {
	return snapshot, snapshot.Add(dumpReplayWithin)
}

func runWindow(copyReady time.Time) (start, end time.Time) {
	return copyReady, copyReady.Add(dumpReplayWithin)
}

// Why a run is late. It is late for want of a place (runLateForPlace) only where every place it
// could take, with room for its store, was held by runs ahead of it in the order until too late for
// its clone and patch, while its own steps would have fitted with a place free; otherwise it is late
// from its own steps (runLateOwnSteps, cluster.sh's late.cause): its verdict wait, n4-48's move,
// its clone, its patch or its prewarm, whether or not a place was free.
const (
	runLateForPlace = "for_place"
	runLateOwnSteps = "own_steps"
)

// runLate is whether a run is late, and why ("" where it is in time): late where its clone, made at
// cloneAt, is not made and patched (clone) by end, its window's end. placeAt is when a place with
// room for its store was first offered to it; places are offered to the runs in order, so a placeAt
// too late means runs ahead of it held every place. ownReadyAt is when its own steps let it clone:
// its copy, or n4-48's move, ready, and a run that waits for verdicts their coming. It is the one
// place that decides a run's lateness.
func runLate(end, cloneAt, placeAt, ownReadyAt time.Time, clone time.Duration) string {
	switch {
	case !cloneAt.Add(clone).After(end):
		return ""
	case !ownReadyAt.Add(clone).After(end) && placeAt.Add(clone).After(end):
		return runLateForPlace
	}
	return runLateOwnSteps
}

// campaignPlan is campaign-plan's JSON. CopyReady is when the prepared copy is ready to clone, and
// Copies are the dump's other copies, each with its runs and when it is ready. Restores are the
// dump's first restore and one restore onto each disk type the previous shapes-report routes a
// shape to; Owed are the runs it owes, longest waiting first, which take wave 1's first places.
// Places is the most runs that go at once. Recalls are the copies' recall checks, each RecallS long
// on the instance of its host run after that run. Headroom says whether the plan keeps the headroom
// steps in wave 1's runs; where it does not, HeadroomMissed are the runs whose replay started past
// its start_by in the plan that kept them. InstanceHours are the runs' instances' hours together, at
// InstanceUSD where -price names every run.
type campaignPlan struct {
	DumpSnapshot   time.Time          `json:"dump_snapshot"`
	ReplayDeadline time.Time          `json:"replay_deadline"`
	CopyReady      time.Time          `json:"copy_ready"`
	Copies         campaignPlanCopies `json:"copies"`
	CloneS         float64            `json:"clone_s"`
	WarmupS        float64            `json:"warmup_s"`
	WindowS        float64            `json:"window_s"`
	HeadroomS      float64            `json:"headroom_s"`
	RestartsS      float64            `json:"restarts_s"`
	RecallS        float64            `json:"recall_s"`
	Places         int                `json:"places"`
	Restores       []campaignRestore  `json:"restores"`
	Owed           []campaignOwed     `json:"owed"`
	Recalls        []campaignRecall   `json:"recalls"`
	Headroom       bool               `json:"headroom"`
	HeadroomMissed []campaignPlanMiss `json:"headroom_missed"`
	Waves          []campaignWave     `json:"waves"`
	InstanceHours  float64            `json:"instance_hours"`
	InstanceUSD    *float64           `json:"instance_usd"`
}

// campaignRecall is one copy's recall check in the plan: its host run, the copy's run whose
// restart steps start first, in its wave, and when the check starts, at the host's end, and ends.
type campaignRecall struct {
	Copy  string    `json:"copy"`
	Run   string    `json:"run"`
	Wave  int       `json:"wave"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

// campaignOwed is one run the previous shapes-report's next_dump owes: its shape, kind, the dump it
// has waited since, HeldRuling "first" for a held shape the database owner's or the window's ruling
// made pending again, and Steps, on a run owed for lost readings, the only steps it runs.
type campaignOwed struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	WaitingSince time.Time    `json:"waiting_since"`
	HeldRuling   string       `json:"held_ruling,omitempty"`
	Steps        []string     `json:"steps,omitempty"`
}

// campaignRestore is one restore of the dump: the first (Kind campaignRestoreFirst), the prepared
// copy's, or one straight onto a route's disk type (campaignRestoreRoute) for the shapes it serves,
// with each route's reason.
type campaignRestore struct {
	Kind     string   `json:"kind"`
	DiskType string   `json:"disk_type,omitempty"`
	Shapes   []string `json:"shapes,omitempty"`
	Reasons  []string `json:"reasons,omitempty"`
}

const (
	campaignRestoreFirst = "first"
	campaignRestoreRoute = "route"
)

// campaignPlanMiss is a run whose replay the headroom steps in wave 1 pushed past its start_by.
type campaignPlanMiss struct {
	Wave        int       `json:"wave"`
	Name        string    `json:"name"`
	ReplayStart time.Time `json:"replay_start"`
}

type campaignWave struct {
	Wave  int           `json:"wave"`
	Start time.Time     `json:"start"`
	End   time.Time     `json:"end"`
	Runs  []campaignRun `json:"runs"`
}

// campaignRun is one run of a wave: its clone starts once a place is free and its copy is ready,
// its replay once the clone and its graph wait are done, its headroom steps (where it has them)
// after the replay's warm-up and measured hour, and its restart steps after those. StartBy is its
// window's end (runWindow), 24 hours after its copy was ready, the prepared copy's for a run of
// n4-48's move. CloneFits is whether its clone is made and patched by StartBy; where it is not, the
// run is late (runLate), from its own steps where CopyFits is false, else for want of a place.
// RecallWait, which the campaign marks, is a run late from its own steps only because its case's
// verdicts waited on a recall check that counts toward no hold, so it counts toward no hold.
// ReplayFits is whether its replay starts by StartBy. An owed run carries its kind and the dump it
// has waited since, and an owed run for lost readings the steps it runs, no headroom step and a
// restart step only where they name one; a wait taken from a rate carries the bytes and the rate it
// came from. A run that hosts its copy's recall check keeps its instance until RecallEnd. Its
// instance lives from its clone's start to its end, or RecallEnd, InstanceHours, at InstanceUSD
// where -price names it.
type campaignRun struct {
	Name              string       `json:"name"`
	Kind              shapeRunKind `json:"kind,omitempty"`
	WaitingSince      *time.Time   `json:"waiting_since,omitempty"`
	Steps             []string     `json:"steps,omitempty"`
	GraphWaitS        float64      `json:"graph_wait_s"`
	WaitBytes         float64      `json:"wait_bytes,omitempty"`
	WaitRateBytesPerS float64      `json:"wait_rate_bytes_per_s,omitempty"`
	CloneStart        time.Time    `json:"clone_start"`
	StartBy           time.Time    `json:"start_by"`
	ReplayStart       time.Time    `json:"replay_start"`
	HeadroomStart     *time.Time   `json:"headroom_start"`
	End               time.Time    `json:"end"`
	RecallEnd         *time.Time   `json:"recall_end"`
	CopyFits          bool         `json:"copy_fits"`
	CloneFits         bool         `json:"clone_fits"`
	ReplayFits        bool         `json:"replay_fits"`
	RecallWait        bool         `json:"recall_wait,omitempty"`
	InstanceHours     float64      `json:"instance_hours"`
	InstanceUSD       *float64     `json:"instance_usd"`
}

// campaignSteps are the step times every run shares, and a recall check's: measured is the measured
// replay's length after its warm-up, its measured hour.
type campaignSteps struct {
	clone, warmup, measured, headroom, restarts, recall time.Duration
}

// campaignRecallCopy is one -recall-copy: a copy and the -wave names of its runs.
type campaignRecallCopy struct {
	copy string
	runs []string
}

type campaignRecallCopies []campaignRecallCopy

func (c *campaignRecallCopies) String() string {
	var parts []string
	for _, rc := range *c {
		parts = append(parts, rc.copy+"="+strings.Join(rc.runs, ","))
	}
	return strings.Join(parts, " ")
}

func (c *campaignRecallCopies) Set(v string) error {
	copyName, names, ok := strings.Cut(v, "=")
	runs := strings.Split(names, ",")
	switch {
	case !ok || copyName == "" || slices.Contains(runs, ""):
		return fmt.Errorf("-recall-copy %q is not COPY=NAME[,NAME...]", v)
	case slices.ContainsFunc(*c, func(o campaignRecallCopy) bool { return o.copy == copyName }):
		return fmt.Errorf("-recall-copy names copy %s twice", copyName)
	}
	for _, o := range *c {
		if i := slices.IndexFunc(runs, func(r string) bool { return slices.Contains(o.runs, r) }); i >= 0 {
			return fmt.Errorf("-recall-copy gives run %s to copies %s and %s: a run clones one copy", runs[i], o.copy, copyName)
		}
	}
	*c = append(*c, campaignRecallCopy{copy: copyName, runs: runs})
	return nil
}

// campaignPlanCopy is one -copy or -move: a copy of the dump other than the prepared one, the -wave
// names of the runs that clone it, when it is ready to clone, and whether it is n4-48's Hyperdisk
// copy, the prepared copy moved onto Hyperdisk (-move), ready when its move ends, whose runs' 24
// hours run from the prepared copy's ready time.
type campaignPlanCopy struct {
	Copy  string    `json:"copy"`
	Runs  []string  `json:"runs"`
	Ready time.Time `json:"ready"`
	Moved bool      `json:"moved,omitempty"`
}

// flag is the flag that gave the copy.
func (c campaignPlanCopy) flag() string {
	if c.Moved {
		return "-move"
	}
	return "-copy"
}

type campaignPlanCopies []campaignPlanCopy

func (c *campaignPlanCopies) String() string {
	var parts []string
	for _, pc := range *c {
		parts = append(parts, pc.Copy+"="+strings.Join(pc.Runs, ",")+"@"+pc.Ready.UTC().Format(time.RFC3339))
	}
	return strings.Join(parts, " ")
}

func (c *campaignPlanCopies) Set(v string) error { return c.add(campaignPlanCopy{}, v) }

// add appends the copy v gives, as COPY=NAME[,NAME...]@TIME, to c, moved as pc is.
func (c *campaignPlanCopies) add(pc campaignPlanCopy, v string) error {
	copyName, rest, ok := strings.Cut(v, "=")
	names, at, ok2 := strings.Cut(rest, "@")
	ready, err := time.Parse(time.RFC3339, at)
	runs := strings.Split(names, ",")
	switch {
	case !ok || !ok2 || copyName == "" || slices.Contains(runs, "") || err != nil:
		return fmt.Errorf("%s %q is not COPY=NAME[,NAME...]@TIME, TIME an RFC 3339 time", pc.flag(), v)
	case slices.ContainsFunc(*c, func(o campaignPlanCopy) bool { return o.Copy == copyName }):
		return fmt.Errorf("%s names copy %s, which a -copy or -move gives already", pc.flag(), copyName)
	}
	for _, o := range *c {
		if i := slices.IndexFunc(runs, func(r string) bool { return slices.Contains(o.Runs, r) }); i >= 0 {
			return fmt.Errorf("%s gives run %s to copies %s and %s: a run clones one copy", pc.flag(), runs[i], o.Copy, copyName)
		}
	}
	pc.Copy, pc.Runs, pc.Ready = copyName, runs, ready
	*c = append(*c, pc)
	return nil
}

// campaignPlanMove is -move, n4-48's Hyperdisk copy, kept among the dump's copies.
type campaignPlanMove struct{ copies *campaignPlanCopies }

func (m campaignPlanMove) String() string {
	if m.copies == nil {
		return ""
	}
	var moves campaignPlanCopies
	for _, pc := range *m.copies {
		if pc.Moved {
			moves = append(moves, pc)
		}
	}
	return moves.String()
}

func (m campaignPlanMove) Set(v string) error { return m.copies.add(campaignPlanCopy{Moved: true}, v) }

// campaignWaveRun is one run of a -wave, with its kind where given, or an owed run placed before
// them with its kind, the dump it has waited since and the steps it runs. A run named with no WAIT
// takes its wait from -scope-bytes and -rate, which bytes and rate keep.
type campaignWaveRun struct {
	name         string
	wait         time.Duration
	waitGiven    bool
	bytes, rate  float64
	kind         shapeRunKind
	waitingSince *time.Time
	steps        []string
}

// first is whether the run is one of the first runs, which take a free place ahead of every run but
// the owed ones; a run given no kind is taken as one.
func (r campaignWaveRun) first() bool { return r.kind == "" || r.kind == shapeKindFirst }

// campaignWaves are the -wave flags in wave order.
type campaignWaves [][]campaignWaveRun

func (w *campaignWaves) String() string {
	var waves []string
	for _, wave := range *w {
		var runs []string
		for _, r := range wave {
			name := r.name
			if r.kind != "" {
				name += ":" + string(r.kind)
			}
			runs = append(runs, name+"="+r.wait.String())
		}
		waves = append(waves, strings.Join(runs, ","))
	}
	return strings.Join(waves, " ")
}

func (w *campaignWaves) Set(v string) error {
	var wave []campaignWaveRun
	for _, part := range strings.Split(v, ",") {
		run, wait, given := strings.Cut(part, "=")
		name, kind, kinded := strings.Cut(run, ":")
		switch {
		case name == "":
			return fmt.Errorf("-wave %q: %q is not NAME[:KIND][=WAIT]", v, part)
		case kinded && !slices.Contains(shapeRunKinds, shapeRunKind(kind)):
			return fmt.Errorf("-wave %q: the kind %q is not first, second, control, control-delay, rerun or ladder", v, kind)
		}
		r := campaignWaveRun{name: name, waitGiven: given, kind: shapeRunKind(kind)}
		if given {
			d, err := time.ParseDuration(wait)
			if err != nil || d < 0 {
				return fmt.Errorf("-wave %q: the wait %q is not a duration of 0 or more", v, wait)
			}
			r.wait = d
		}
		wave = append(wave, r)
	}
	*w = append(*w, wave)
	return nil
}

// campaignNamedNumbers is a flag of NAME=NUMBER, each number above 0, given once for each name.
type campaignNamedNumbers struct {
	flag   string
	values map[string]float64
}

func (n *campaignNamedNumbers) String() string {
	if n == nil {
		return ""
	}
	var parts []string
	for _, name := range slices.Sorted(maps.Keys(n.values)) {
		parts = append(parts, fmt.Sprintf("%s=%g", name, n.values[name]))
	}
	return strings.Join(parts, ",")
}

func (n *campaignNamedNumbers) Set(v string) error {
	name, number, ok := strings.Cut(v, "=")
	f, err := strconv.ParseFloat(number, 64)
	switch {
	case !ok || name == "" || err != nil || !(f > 0) || math.IsInf(f, 0):
		return fmt.Errorf("-%s %q is not NAME=NUMBER, the number above 0", n.flag, v)
	case n.values[name] != 0:
		return fmt.Errorf("-%s names %s twice", n.flag, name)
	}
	n.values[name] = f
	return nil
}

// resolveWaits gives each run named with no WAIT its graph wait: its scope's bytes over its cold
// read rate, as the dry run measured them. A run with neither is refused, naming it.
func resolveWaits(waves campaignWaves, bytes, rates map[string]float64) error {
	for _, wave := range waves {
		for i := range wave {
			r := &wave[i]
			if r.waitGiven {
				continue
			}
			b, rate := bytes[r.name], rates[r.name]
			if b == 0 || rate == 0 {
				return fmt.Errorf("-wave names %s with no WAIT, and -scope-bytes and -rate do not both name it: give its wait or both", r.name)
			}
			r.bytes, r.rate = b, rate
			r.wait = time.Duration(b / rate * float64(time.Second))
		}
	}
	return nil
}

// campaignMonthHours is the hours of the month a monthly list price is given for.
const campaignMonthHours = 730

// campaignMaxPlaces is the most runs that go at once in dispatch-scratch.
const campaignMaxPlaces = 6

// campaignRestores is the dump's first restore and, beside it, one restore onto each disk type the
// routes name, with the shapes it serves, in the order the routes first name each disk type.
func campaignRestores(routes []shapeNextDumpRoute) []campaignRestore {
	out := []campaignRestore{{Kind: campaignRestoreFirst}}
	for _, r := range routes {
		i := slices.IndexFunc(out, func(c campaignRestore) bool { return c.Kind == campaignRestoreRoute && c.DiskType == r.DiskType })
		if i < 0 {
			out = append(out, campaignRestore{Kind: campaignRestoreRoute, DiskType: r.DiskType})
			i = len(out) - 1
		}
		out[i].Shapes = append(out[i].Shapes, r.Shape)
		out[i].Reasons = append(out[i].Reasons, r.Shape+": "+r.Reason)
	}
	return out
}

// placeOwed puts the owed runs, longest waiting first, in wave 1's first places. Each takes the
// graph wait, and the place, of the first run of its shape the waves name that no owed run took
// before it, or, where every one is taken, the graph wait of the first, as one more run. The runs
// then fill the waves in order, each wave keeping its size, and any left over make more waves of
// the last wave's size. An owed run whose shape no wave names is refused: its graph wait is unknown.
func placeOwed(waves campaignWaves, owed []campaignOwed) (campaignWaves, error) {
	if len(owed) == 0 {
		return waves, nil
	}
	var named []campaignWaveRun
	for _, w := range waves {
		named = append(named, w...)
	}
	taken := make([]bool, len(named))
	var runs []campaignWaveRun
	for _, o := range owed {
		first := slices.IndexFunc(named, func(r campaignWaveRun) bool { return r.name == o.Shape })
		if first < 0 {
			return nil, fmt.Errorf("-previous owes %s a %s run, waiting since %s, and no -wave names %s: give its graph wait in a -wave",
				o.Shape, cmp.Or(string(o.Kind), "planned"), o.WaitingSince.UTC().Format(time.RFC3339), o.Shape)
		}
		i := first
		for k := first; k < len(named); k++ {
			if named[k].name == o.Shape && !taken[k] {
				i = k
				taken[k] = true
				break
			}
		}
		r := named[i]
		since := o.WaitingSince
		r.kind, r.waitingSince, r.steps = o.Kind, &since, o.Steps
		runs = append(runs, r)
	}
	for k, r := range named {
		if !taken[k] {
			runs = append(runs, r)
		}
	}
	var placed campaignWaves
	for k := 0; len(runs) > 0; k++ {
		size := len(waves[min(k, len(waves)-1)])
		n := min(size, len(runs))
		placed = append(placed, runs[:n])
		runs = runs[n:]
	}
	return placed, nil
}

// planCampaign plans the dump's restores and its waves on places places: the waves once with the
// headroom steps in each of wave 1's runs, kept when every replay starts by its start_by, and
// otherwise with no headroom step; each copy's recall check holds its host's place, so it counts in
// both. ready is when the prepared copy is ready to clone, others the dump's other copies, and
// seventh wave 1's run that takes the first place to free.
func planCampaign(snapshot, ready time.Time, others campaignPlanCopies, steps campaignSteps, places int, waves campaignWaves, copies campaignRecallCopies, routes []shapeNextDumpRoute, owed []campaignOwed, seventh string, prices map[string]float64) campaignPlan {
	_, end := runWindow(ready)
	plan := campaignPlan{DumpSnapshot: snapshot, ReplayDeadline: end, CopyReady: ready, Copies: append(campaignPlanCopies{}, others...),
		CloneS: steps.clone.Seconds(), WarmupS: steps.warmup.Seconds(), WindowS: steps.measured.Seconds(),
		HeadroomS: steps.headroom.Seconds(), RestartsS: steps.restarts.Seconds(), RecallS: steps.recall.Seconds(),
		Places: places, Restores: campaignRestores(routes), Owed: owed}
	plan.Waves, plan.Recalls = scheduleCampaign(ready, others, steps, places, waves, copies, seventh, prices, true)
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			if !r.ReplayFits {
				plan.HeadroomMissed = append(plan.HeadroomMissed, campaignPlanMiss{Wave: w.Wave, Name: r.Name, ReplayStart: r.ReplayStart})
			}
		}
	}
	plan.Headroom = len(plan.HeadroomMissed) == 0
	if !plan.Headroom {
		plan.Waves, plan.Recalls = scheduleCampaign(ready, others, steps, places, waves, copies, seventh, prices, false)
	}
	return plan
}

// priceInstances sets each run's instance hours, from its clone's start to its end or its recall
// check's, and the plan's together; with prices (USD a month by run name, every run named), their
// list price at campaignMonthHours hours a month.
func priceInstances(plan *campaignPlan, prices map[string]float64) {
	total := 0.0
	for i := range plan.Waves {
		for k := range plan.Waves[i].Runs {
			r := &plan.Waves[i].Runs[k]
			end := r.End
			if r.RecallEnd != nil {
				end = *r.RecallEnd
			}
			r.InstanceHours = end.Sub(r.CloneStart).Hours()
			plan.InstanceHours += r.InstanceHours
			if usd, ok := prices[r.Name]; ok {
				v := r.InstanceHours * usd / campaignMonthHours
				r.InstanceUSD = &v
				total += v
			}
		}
	}
	if len(prices) > 0 {
		plan.InstanceUSD = &total
	}
}

// scheduleCampaign times each wave on places places, the next wave starting when the wave's last
// run, or recall check, ends; with headroom, each of wave 1's runs takes the headroom steps, but a
// run owed for lost readings, which runs its steps alone: no headroom step, and the restart steps
// only where its steps name one. A run clones once a place is free and its own copy is ready: the
// prepared copy at ready, another at its -copy's time and n4-48's at its -move's end (others).
// Each place, as it frees, goes to the first run in order whose copy is ready by then, or, where
// none is, to the run whose copy is ready first, once it is, so no place waits on a copy, or a
// planned prewarm, while another run could take it. The order is owed runs first, longest waiting
// first, then the first runs, then the others (a second run and its controls), each by the cheaper
// (prices, by run name), then the longer graph wait, but in wave 1 seventh last of the first runs,
// so where wave 1 has more first runs than places, seventh starts on the first place to free, and a
// second run takes a place ahead of a first run only where that run's copy is not ready. A place
// that frees is offered to the runs in order up to the one that takes it, so a run's first offer
// is its placeAt for runLate. A copy's recall check runs on the instance of its first run at the
// head's build (any but the base's control) to reach its restart steps, which every run takes
// last, so the copy's run that ends first in its first wave, and holds that run's place until it
// ends; the checks are in the order they start.
func scheduleCampaign(ready time.Time, others campaignPlanCopies, steps campaignSteps, places int, waves campaignWaves, copies campaignRecallCopies, seventh string, prices map[string]float64, headroom bool) ([]campaignWave, []campaignRecall) {
	copyOf := map[string]string{}
	for _, c := range copies {
		for _, name := range c.runs {
			copyOf[name] = c.copy
		}
	}
	copyReady, windowFrom := map[string]time.Time{}, map[string]time.Time{}
	for _, c := range others {
		for _, name := range c.Runs {
			copyReady[name], windowFrom[name] = c.Ready, c.Ready
			if c.Moved {
				windowFrom[name] = ready
			}
		}
	}
	copyAt := func(name string) time.Time {
		if at, ok := copyReady[name]; ok {
			return at
		}
		return ready
	}
	windowAt := func(name string) time.Time {
		if at, ok := windowFrom[name]; ok {
			return at
		}
		return ready
	}
	var out []campaignWave
	recalls := []campaignRecall{}
	hosted := map[string]bool{}
	start := ready
	for k, wave := range waves {
		// readyAt is when run r may clone: once its copy is ready, and, past wave 1, the wave starts.
		readyAt := func(r campaignWaveRun) time.Time {
			at := copyAt(r.name)
			if k > 0 && at.Before(start) {
				return start
			}
			return at
		}
		if k == 0 {
			start = readyAt(slices.MinFunc(wave, func(a, b campaignWaveRun) int { return readyAt(a).Compare(readyAt(b)) }))
		}
		w := campaignWave{Wave: k + 1, Start: start}
		// free is when each place frees, and last the run on it whose end is not yet ruled on, or -1.
		free, last := make([]time.Time, places), make([]int, places)
		for p := range free {
			free[p], last[p] = start, -1
		}
		// endRun rules on the run on place p, which ended first of the wave's running runs: it hosts
		// its copy's recall check where no run of the copy did before it, holding the place.
		endRun := func(p int) {
			r := &w.Runs[last[p]]
			last[p] = -1
			c, ok := copyOf[r.Name]
			if !ok || hosted[c] || r.Kind == shapeKindControl {
				return
			}
			hosted[c] = true
			end := r.End.Add(steps.recall)
			r.RecallEnd, free[p] = &end, end
			recalls = append(recalls, campaignRecall{Copy: c, Run: r.Name, Wave: w.Wave, Start: r.End, End: end})
		}
		// first is the place that frees first, of those with a run not yet ruled on where running.
		first := func(running bool) int {
			at := -1
			for p := range free {
				if (!running || last[p] >= 0) && (at < 0 || free[p].Before(free[at])) {
					at = p
				}
			}
			return at
		}
		byWait := slices.Clone(wave)
		slices.SortStableFunc(byWait, func(a, b campaignWaveRun) int {
			// The owed runs keep wave 1's first places, longest waiting first.
			switch owedA, owedB := a.waitingSince != nil, b.waitingSince != nil; {
			case owedA && owedB:
				return 0
			case owedA:
				return -1
			case owedB:
				return 1
			}
			if a.first() != b.first() {
				if a.first() {
					return -1
				}
				return 1
			}
			if k == 0 && (a.name == seventh) != (b.name == seventh) {
				if a.name == seventh {
					return 1
				}
				return -1
			}
			return cmp.Or(cmp.Compare(prices[a.name], prices[b.name]), cmp.Compare(b.wait, a.wait))
		})
		// offered[i] is when a place was first offered to byWait[i], zero while none was.
		offered := make([]time.Time, len(byWait))
		for len(byWait) > 0 {
			p := first(false)
			for last[p] >= 0 {
				endRun(p)
				p = first(false)
			}
			i := slices.IndexFunc(byWait, func(r campaignWaveRun) bool { return !readyAt(r).After(free[p]) })
			if i < 0 {
				i = 0
				for j := range byWait {
					if readyAt(byWait[j]).Before(readyAt(byWait[i])) {
						i = j
					}
				}
			}
			for j := range i + 1 {
				if offered[j].IsZero() {
					offered[j] = free[p]
				}
			}
			spec, placeAt := byWait[i], offered[i]
			byWait, offered = slices.Delete(byWait, i, i+1), slices.Delete(offered, i, i+1)
			at := free[p]
			if t := readyAt(spec); t.After(at) {
				at = t
			}
			r := campaignRun{Name: spec.name, Kind: spec.kind, WaitingSince: spec.waitingSince, Steps: spec.steps, GraphWaitS: spec.wait.Seconds(),
				WaitBytes: spec.bytes, WaitRateBytesPerS: spec.rate, CloneStart: at}
			r.ReplayStart = at.Add(steps.clone + spec.wait)
			end := r.ReplayStart.Add(steps.warmup + steps.measured)
			if headroom && k == 0 && steps.headroom > 0 && spec.steps == nil {
				h := end
				r.HeadroomStart = &h
				end = end.Add(steps.headroom)
			}
			restarts := steps.restarts
			if spec.steps != nil && !slices.ContainsFunc(spec.steps, func(s string) bool { return s != "1" && s != "2" }) {
				restarts = 0
			}
			r.End = end.Add(restarts)
			_, r.StartBy = runWindow(windowAt(spec.name))
			late := runLate(r.StartBy, at, placeAt, copyAt(spec.name), steps.clone)
			r.CopyFits, r.CloneFits = late != runLateOwnSteps, late == ""
			r.ReplayFits = !r.ReplayStart.After(r.StartBy)
			w.Runs = append(w.Runs, r)
			free[p], last[p] = r.End, len(w.Runs)-1
		}
		for p := first(true); p >= 0; p = first(true) {
			endRun(p)
		}
		w.End = slices.MaxFunc(free, time.Time.Compare)
		out = append(out, w)
		start = w.End
	}
	return out, recalls
}

func renderCampaignPlan(plan campaignPlan) string {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	seconds := func(s float64) string { return (time.Duration(s) * time.Second).String() }
	var b strings.Builder
	b.WriteString("# Campaign plan\n\n")
	fmt.Fprintf(&b, "Dump snapshot %s. The prepared copy is ready at %s, and its runs start by %s, 24 hours after it.\n\n",
		stamp(plan.DumpSnapshot), stamp(plan.CopyReady), stamp(plan.ReplayDeadline))
	for _, c := range plan.Copies {
		if c.Moved {
			fmt.Fprintf(&b, "n4-48's move %s ends at %s for %s, whose 24 hours run from the prepared copy's ready time.\n\n", c.Copy, stamp(c.Ready), strings.Join(c.Runs, ", "))
			continue
		}
		fmt.Fprintf(&b, "Copy %s is ready at %s for %s.\n\n", c.Copy, stamp(c.Ready), strings.Join(c.Runs, ", "))
	}
	fmt.Fprintf(&b, "Each run: clone %s, its graph wait, warm-up %s, measured hour %s, headroom steps %s (wave 1's runs, where the plan keeps them), restart steps %s.\n\n",
		seconds(plan.CloneS), seconds(plan.WarmupS), seconds(plan.WindowS), seconds(plan.HeadroomS), seconds(plan.RestartsS))
	if plan.Headroom {
		b.WriteString("**Headroom: kept.** With the headroom steps in each of wave 1's runs, every replay starts by its start_by.\n\n")
	} else {
		var missed []string
		for _, m := range plan.HeadroomMissed {
			missed = append(missed, fmt.Sprintf("wave %d's %s at %s", m.Wave, m.Name, stamp(m.ReplayStart)))
		}
		fmt.Fprintf(&b, "**Headroom: dropped.** With the headroom steps in each of wave 1's runs, the replay of %s would start past its start_by, so no run below takes them.\n\n",
			strings.Join(missed, ", "))
	}
	b.WriteString("| Restore | Disk type | Shapes | Why |\n| --- | --- | --- | --- |\n")
	for _, r := range plan.Restores {
		if r.Kind == campaignRestoreFirst {
			b.WriteString("| first | the prepared copy's | the waves below | the dump's first restore |\n")
			continue
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.Kind, r.DiskType, strings.Join(r.Shapes, ", "), strings.Join(r.Reasons, "; "))
	}
	if len(plan.Owed) > 0 {
		b.WriteString("\nOwed by the previous dump, longest waiting first, in wave 1's first places:\n\n| Shape | Kind | Waiting since |\n| --- | --- | --- |\n")
		for _, o := range plan.Owed {
			fmt.Fprintf(&b, "| %s | %s | %s |\n", o.Shape, cmp.Or(string(o.Kind), "planned"), stamp(o.WaitingSince))
		}
	}
	b.WriteString("\n| Wave | Start | End |\n| ---: | --- | --- |\n")
	for _, w := range plan.Waves {
		fmt.Fprintf(&b, "| %d | %s | %s |\n", w.Wave, stamp(w.Start), stamp(w.End))
	}
	if len(plan.Recalls) > 0 {
		fmt.Fprintf(&b, "\nRecall checks, %s each on the instance of the copy's first run at the head's build (any but the base's control) to reach its restart steps, after that run:\n\n| Copy | Host run | Wave | Start | End |\n| --- | --- | ---: | --- | --- |\n",
			seconds(plan.RecallS))
		for _, rc := range plan.Recalls {
			fmt.Fprintf(&b, "| %s | %s | %d | %s | %s |\n", rc.Copy, rc.Run, rc.Wave, stamp(rc.Start), stamp(rc.End))
		}
	}
	b.WriteString("\n| Wave | Run | Kind | Waiting since | Graph wait | Clone start | Replay start | Headroom start | End | Clone fits | Replay fits | Instance hours | Instance USD |\n")
	b.WriteString("| ---: | --- | --- | --- | ---: | --- | --- | --- | --- | --- | --- | ---: | ---: |\n")
	usd := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.2f", *v)
	}
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			headroom, since := "-", "-"
			if r.HeadroomStart != nil {
				headroom = stamp(*r.HeadroomStart)
			}
			if r.WaitingSince != nil {
				since = stamp(*r.WaitingSince)
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %.2f | %s |\n", w.Wave, r.Name, cmp.Or(string(r.Kind), "-"), since,
				seconds(r.GraphWaitS), stamp(r.CloneStart), stamp(r.ReplayStart), headroom, stamp(r.End), yes(r.CloneFits), yes(r.ReplayFits), r.InstanceHours, usd(r.InstanceUSD))
		}
	}
	fmt.Fprintf(&b, "\nAt most %d runs at once. The runs' instances: %.2f instance-hours, list price %s USD.\n", plan.Places, plan.InstanceHours, usd(plan.InstanceUSD))
	return b.String()
}

func runCampaignPlan(args []string) error {
	fs := newCommandFlagSet("campaign-plan", "-dump-snapshot <RFC 3339> -copy-ready <RFC 3339> [-copy COPY=NAME[,NAME...]@<RFC 3339> ...] [-move COPY=NAME[,NAME...]@<RFC 3339>] -clone <d> -warmup <d> -window <d> -headroom <d> -restarts <d> -wave NAME[:KIND][=WAIT][,NAME[:KIND][=WAIT]...] [-wave ...] [-places N] [-seventh NAME] [-rate NAME=BYTES_PER_S ...] [-scope-bytes NAME=BYTES ...] [-recall-time <d> -recall-copy COPY=NAME[,NAME...] ...] [-price NAME=USD_PER_MONTH ...] [-previous <shapes.json>] -out <plan.json>",
		`Plans one dump's shape runs on its copy, running nothing: the dump's restores, when each run's
clone, measured replay and headroom steps start, whether each replay starts within its window, 24
hours from its copy's ready time (its start_by; for a run of n4-48's move, -move, the prepared
copy's), and the runs' instance-hours and their list price.
The prepared copy is ready at -copy-ready, and each other copy of the dump (-copy: the A' copy or a
restore onto a route's disk type) at its own time; n4-48's Hyperdisk copy, the prepared copy moved
onto Hyperdisk once on the dump, is ready when its move ends (-move), and its runs take no place
before then. A run clones, on a clone of its
own, once a place is free and its own copy is ready, on at most -places places (6, the most
dispatch-scratch takes, or fewer where a larger fleet or the quota leaves no room): each place, as
it frees, goes to the first run in order whose copy is ready by then, or, where none is, to the run
whose copy is ready first, once it is, so no place waits on a copy or on a planned prewarm while
another run could take it. The order is the owed runs first (below), then the first runs (a -wave
run of kind first, or given no kind), then the others (a second run, a control, a rerun or a
ladder run), each by the cheaper (-price), then the longer graph wait, but wave 1's -seventh run
(prod-32) last of the first runs, so where wave 1 has more first runs than places it is the one
that starts on the first place to free, and a second run takes a place ahead of a first run only
where that run's copy is not ready or its move has not ended; each run past the places has its
fit to its start_by taken from that start. A run whose clone is not made and patched by its
start_by (clone_fits false) is late: for want of a place only where every place it could take was
held by runs ahead of it in the order until too late for its clone and patch, while its own steps
would have fitted with a place free (copy_fits true); otherwise from its own steps (copy_fits
false: its copy, n4-48's move, or a place a run behind it took while its own copy was not ready),
whether or not a place was free. Every other run clones, whatever its planned prewarm, so its
lateness is measured. The next wave starts when the wave's last run ends. A run is its
clone (-clone), its graph wait, the measured replay's warm-up (-warmup) and measured hour
(-window), the headroom steps (-headroom, in wave 1's runs only) and the restart steps
(-restarts); its replay starts when its graph wait ends, and its headroom steps when its measured
hour ends. An owed run for
readings an earlier run lost (next_dump's steps) runs those steps alone: no headroom step, and the
restart steps only where its steps name a prewarm step. A run's graph wait is
the WAIT its -wave gives it, or, for a run named with no WAIT, its scope's bytes (-scope-bytes)
over its cold read rate (-rate), as the dry run measured them. Each copy's recall check
(-recall-copy naming the copy's runs, -recall-time its length) runs on the instance of the copy's
first run at the head's build (any but the base's control) to reach its restart steps, after that
run ends, and holds that run's place until it
ends, so the wave ends no earlier than the check; it adds nothing before any run's start. The plan
keeps the headroom steps when, with them in each of wave 1's runs and the recall checks, the replay
of every run of every wave starts by its start_by; otherwise it plans again with no headroom
step in any run, and names each run whose replay the headroom steps pushed past them. Each run's
replay_fits is the kept plan's. Each run's instance lives from its clone's start to its end, or to
its recall check's end; with -price, which must name every run, its hours are priced at the
shape's monthly list price over 730 hours. The restores are the dump's
first restore and, beside it, one restore straight onto each disk type the previous dump's
shapes-report routes a shape to (-previous's next_dump_routes: a shape a copy moved onto that disk
type serves, whose move finished too late or whose run was late), naming its shapes.
The runs -previous's next_dump owes (owed) take wave 1's first places: a held shape's run that the
database owner's ruling, or the window's ruling on a window the owner sent to it, made pending
again (held_ruling "first") ahead of every other,
then longest waiting first (by waiting_since, earliest first): each takes the graph wait and the
place of the first run of its shape the -wave flags name that no owed run took before it (or,
where every one is taken, that graph wait as one more run), so a shape owed a run and named in a
-wave is planned once; then the
runs fill the waves in order, each wave keeping the size its -wave gives it, and any left over make
more waves of the last wave's size. An owed run whose shape no -wave names is refused, naming it.
It plans whatever it is given, a replay past its start_by included, and exits 0 with the plan.
Writes the JSON to -out and a Markdown table beside it, -out's name with .md in place of .json.

JSON fields:
  dump_snapshot, replay_deadline (the prepared copy's runs' start_by), copy_ready; clone_s, warmup_s,
  window_s, headroom_s, restarts_s and recall_s, in seconds; places; restores, each with kind
  ("first", the dump's first restore, or "route") and, for a route, disk_type, shapes and reasons;
  owed, each with shape, kind, waiting_since, held_ruling ("first": a held shape's run the
  database owner's or the window's ruling made pending again) and steps (an owed run for lost
  readings); recalls, each with copy,
  run (its host), wave, start and end;
  headroom (whether the plan keeps the headroom steps); headroom_missed (where it does not: wave,
  name and replay_start of each run
  whose replay started past the deadline with them); waves, each with wave (1 for the first),
  start, end and runs: name, kind (its -wave's, or an owed run's) and waiting_since and steps (an
  owed run's), graph_wait_s, wait_bytes and
  wait_rate_bytes_per_s (a wait from a rate), clone_start, replay_start, headroom_start (null where
  the run takes no headroom step), end, recall_end (null but on a recall check's host), start_by
  (24 hours after its copy, or for a run of n4-48's move the prepared copy, was ready), copy_fits
  (false where it is late from its own steps), clone_fits (its clone is made and patched by
  start_by), replay_fits (its replay starts by start_by), recall_wait (only where the campaign
  marked it late from its own steps only because its case's verdicts waited on a recall check that
  counts toward no hold), instance_hours and instance_usd (null without -price); instance_hours and
  instance_usd, the runs' together; copies, each with copy, runs, ready (-copy, or for n4-48's
  move -move's end) and moved (-move).`)
	snapshotFlag := fs.String("dump-snapshot", "", "the RFC 3339 time of the dump's snapshot, the copy's source (required)")
	readyFlag := fs.String("copy-ready", "", "the RFC 3339 time the prepared copy is frozen and counted, from when its runs clone; not before -dump-snapshot (required)")
	var others campaignPlanCopies
	fs.Var(&others, "copy", "a copy of the dump other than the prepared one, as COPY=NAME[,NAME...]@READY: the -wave names of the runs that clone it and the RFC 3339 time it is ready, not before -dump-snapshot; repeated for each (default: every run clones the prepared copy)")
	fs.Var(campaignPlanMove{&others}, "move", "n4-48's Hyperdisk copy, the prepared copy moved onto Hyperdisk once on the dump, as COPY=NAME[,NAME...]@END: the -wave names of the runs that clone it and the RFC 3339 time its move ends, not before -dump-snapshot; its runs take no place before then, and their 24 hours run from -copy-ready")
	var steps campaignSteps
	fs.DurationVar(&steps.clone, "clone", 0, "the time to clone the copy and set the clone's shape, at the start of each run (required)")
	fs.DurationVar(&steps.warmup, "warmup", 0, "the measured replay's warm-up (required)")
	fs.DurationVar(&steps.measured, "window", 0, "the measured replay's length after its warm-up, its measured hour, above 0 (required)")
	fs.DurationVar(&steps.headroom, "headroom", 0, "the headroom steps' total, after the measured hour, in wave 1's runs where the plan keeps them; 0 for none (required)")
	fs.DurationVar(&steps.restarts, "restarts", 0, "the restart steps' total, the last steps of each run; 0 for none (required)")
	var waves campaignWaves
	fs.Var(&waves, "wave", "one wave's runs as NAME[:KIND][=WAIT][,NAME[:KIND][=WAIT]...], KIND the run's kind (first, second, control, control-delay, rerun or ladder; none is taken as a first run), WAIT its graph-wait estimate (a duration; with none, from -scope-bytes over -rate), repeated for each wave in wave order (at least one)")
	places := fs.Int("places", campaignMaxPlaces, "the most runs that go at once, 1 to 6: fewer where a larger fleet or dispatch-scratch's quota leaves no room; a wave's runs past them queue for the first place to free")
	seventh := fs.String("seventh", "prod-32", "wave 1's run that takes its place last, the first place to free where wave 1 has more runs than places")
	rates := campaignNamedNumbers{flag: "rate", values: map[string]float64{}}
	fs.Var(&rates, "rate", "a run's cold read rate as NAME=BYTES_PER_S, the dry run's (prod-32's serves the PD-SSD shapes), for a -wave run named with no WAIT; repeated for each")
	scopeBytes := campaignNamedNumbers{flag: "scope-bytes", values: map[string]float64{}}
	fs.Var(&scopeBytes, "scope-bytes", "the copy's bytes in a run's prewarm scope as NAME=BYTES, for a -wave run named with no WAIT; repeated for each")
	prices := campaignNamedNumbers{flag: "price", values: map[string]float64{}}
	fs.Var(&prices, "price", "a run's shape's monthly list price as NAME=USD_PER_MONTH, which prices its instance-hours and puts the cheaper run first; given once, it must name every run; repeated for each")
	fs.DurationVar(&steps.recall, "recall-time", 0, "a copy's recall check's expected length, after its host run; required with -recall-copy (default: no recall check)")
	var copies campaignRecallCopies
	fs.Var(&copies, "recall-copy", "a copy whose recall check the plan holds a place for, as COPY=NAME[,NAME...], the -wave names of the copy's runs; repeated for each copy")
	previous := fs.String("previous", "", "the previous dump's shapes-report shapes.json: each of its next_dump_routes adds a restore onto the route's disk type, and the runs its next_dump owes take wave 1's first places (default: none, the first restore alone)")
	out := fs.String("out", "", "the JSON file the plan is written to, a name ending in .json; the Markdown goes beside it with .md (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, name := range []string{"dump-snapshot", "copy-ready", "clone", "warmup", "window", "headroom", "restarts", "out"} {
		if !given[name] {
			return fmt.Errorf("-%s is required", name)
		}
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case len(waves) == 0:
		return errors.New("-wave is required: each wave's runs as NAME=WAIT, in wave order")
	case !strings.HasSuffix(*out, ".json"):
		return fmt.Errorf("-out %q does not end in .json: the Markdown is written beside it with .md", *out)
	case steps.clone < 0 || steps.warmup < 0 || steps.headroom < 0 || steps.restarts < 0:
		return fmt.Errorf("-clone %s, -warmup %s, -headroom %s and -restarts %s: none may be below 0", steps.clone, steps.warmup, steps.headroom, steps.restarts)
	case steps.measured <= 0:
		return fmt.Errorf("-window must be above 0, not %s", steps.measured)
	case *places < 1 || *places > campaignMaxPlaces:
		return fmt.Errorf("-places %d is not 1 to %d, the most runs dispatch-scratch takes at once", *places, campaignMaxPlaces)
	case steps.recall < 0 || (steps.recall > 0) != (len(copies) > 0):
		return fmt.Errorf("-recall-time %s and %d -recall-copy: give both, -recall-time above 0, or neither", steps.recall, len(copies))
	}
	named := func(name string) bool {
		return slices.ContainsFunc(waves, func(w []campaignWaveRun) bool {
			return slices.ContainsFunc(w, func(r campaignWaveRun) bool { return r.name == name })
		})
	}
	for _, c := range copies {
		for _, name := range c.runs {
			if !named(name) {
				return fmt.Errorf("-recall-copy %s names %s, which no -wave names", c.copy, name)
			}
		}
	}
	for _, c := range others {
		for _, name := range c.Runs {
			if !named(name) {
				return fmt.Errorf("%s %s names %s, which no -wave names", c.flag(), c.Copy, name)
			}
		}
	}
	if err := resolveWaits(waves, scopeBytes.values, rates.values); err != nil {
		return err
	}
	snapshot, err := time.Parse(time.RFC3339, *snapshotFlag)
	if err != nil {
		return fmt.Errorf("-dump-snapshot %q is not an RFC 3339 time", *snapshotFlag)
	}
	ready, err := time.Parse(time.RFC3339, *readyFlag)
	if err != nil {
		return fmt.Errorf("-copy-ready %q is not an RFC 3339 time", *readyFlag)
	}
	if ready.Before(snapshot) {
		return fmt.Errorf("-copy-ready %s is before -dump-snapshot %s: a copy is made from its dump", *readyFlag, *snapshotFlag)
	}
	for _, c := range others {
		if c.Ready.Before(snapshot) {
			return fmt.Errorf("%s %s is ready at %s, before -dump-snapshot %s: a copy is made from its dump", c.flag(), c.Copy, c.Ready.UTC().Format(time.RFC3339), *snapshotFlag)
		}
	}
	var routes []shapeNextDumpRoute
	owed := []campaignOwed{}
	if *previous != "" {
		b, err := os.ReadFile(*previous)
		if err != nil {
			return fmt.Errorf("-previous: %w", err)
		}
		var prev struct {
			NextDumpRoutes *[]shapeNextDumpRoute `json:"next_dump_routes"`
			NextDump       []shapeNextDumpRun    `json:"next_dump"`
		}
		if err := json.Unmarshal(b, &prev); err != nil || prev.NextDumpRoutes == nil {
			return fmt.Errorf("-previous %s holds no next_dump_routes: give the previous dump's shapes-report shapes.json", *previous)
		}
		routes = *prev.NextDumpRoutes
		for _, n := range prev.NextDump {
			owed = append(owed, campaignOwed{Shape: n.Shape, Kind: n.Kind, WaitingSince: n.WaitingSince, HeldRuling: n.HeldRuling, Steps: n.Steps})
		}
		slices.SortStableFunc(owed, func(a, b campaignOwed) int {
			if fa, fb := a.HeldRuling == shapeHeldFirst, b.HeldRuling == shapeHeldFirst; fa != fb {
				if fa {
					return -1
				}
				return 1
			}
			return a.WaitingSince.Compare(b.WaitingSince)
		})
		if waves, err = placeOwed(waves, owed); err != nil {
			return err
		}
	}
	plan := planCampaign(snapshot, ready, others, steps, *places, waves, copies, routes, owed, *seventh, prices.values)
	if len(prices.values) > 0 {
		for _, w := range plan.Waves {
			for _, r := range w.Runs {
				if prices.values[r.Name] == 0 {
					return fmt.Errorf("-price names no %s, a run of the plan: give every run's monthly price, or none", r.Name)
				}
			}
		}
	}
	priceInstances(&plan, prices.values)
	if err := writeIndentedJSON(*out, plan); err != nil {
		return err
	}
	md := strings.TrimSuffix(*out, ".json") + ".md"
	if err := os.WriteFile(md, []byte(renderCampaignPlan(plan)), 0o644); err != nil {
		return err
	}
	runs, fit := 0, 0
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			runs++
			if r.ReplayFits {
				fit++
			}
		}
	}
	kept := "kept"
	if !plan.Headroom {
		kept = "dropped"
	}
	newLogger("campaign-plan").Printf("%d waves, the last ending at %s; headroom %s; %d of %d replays start by %s; wrote %s and %s",
		len(plan.Waves), plan.Waves[len(plan.Waves)-1].End.UTC().Format(time.RFC3339), kept, fit, runs,
		plan.ReplayDeadline.UTC().Format(time.RFC3339), *out, md)
	return nil
}
