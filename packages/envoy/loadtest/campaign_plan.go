package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// loadgen campaign-plan plans one dump's waves of shape runs on its copy before any runs: the
// dump's restores, when each run's clone, measured replay and headroom steps start, and whether
// each replay starts within 24 hours of the dump's snapshot, after which the judge holds a run to
// no dump (run.dump_age_hours) and graph-walkable's -deadline makes the run late.

// dumpReplayWithin is how long after the dump's snapshot a replay may start.
const dumpReplayWithin = 24 * time.Hour

// campaignPlan is campaign-plan's JSON. Restores are the dump's first restore and one restore onto
// each disk type the previous shapes-report routes a shape to; Owed are the runs it owes, longest
// waiting first, which take wave 1's first places. Headroom says whether the plan keeps the
// headroom steps in wave 1's runs; where it does not, HeadroomMissed are the runs whose replay
// started past the deadline in the plan that kept them.
type campaignPlan struct {
	DumpSnapshot   time.Time          `json:"dump_snapshot"`
	ReplayDeadline time.Time          `json:"replay_deadline"`
	CopyReady      time.Time          `json:"copy_ready"`
	CloneS         float64            `json:"clone_s"`
	WarmupS        float64            `json:"warmup_s"`
	WindowS        float64            `json:"window_s"`
	HeadroomS      float64            `json:"headroom_s"`
	RestartsS      float64            `json:"restarts_s"`
	Restores       []campaignRestore  `json:"restores"`
	Owed           []campaignOwed     `json:"owed"`
	Headroom       bool               `json:"headroom"`
	HeadroomMissed []campaignPlanMiss `json:"headroom_missed"`
	Waves          []campaignWave     `json:"waves"`
}

// campaignOwed is one run the previous shapes-report's next_dump owes: its shape, kind and the dump
// it has waited since.
type campaignOwed struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	WaitingSince time.Time    `json:"waiting_since"`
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

// campaignPlanMiss is a run whose replay the headroom steps in wave 1 pushed past the deadline.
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

// campaignRun is one run of a wave: its clone starts with the wave, its replay once the clone and
// its graph wait are done, its headroom steps (where it has them) after the replay's warm-up and
// window, and its restart steps after those. An owed run carries its kind and the dump it has
// waited since.
type campaignRun struct {
	Name          string       `json:"name"`
	Kind          shapeRunKind `json:"kind,omitempty"`
	WaitingSince  *time.Time   `json:"waiting_since,omitempty"`
	GraphWaitS    float64      `json:"graph_wait_s"`
	CloneStart    time.Time    `json:"clone_start"`
	ReplayStart   time.Time    `json:"replay_start"`
	HeadroomStart *time.Time   `json:"headroom_start"`
	End           time.Time    `json:"end"`
	ReplayFits    bool         `json:"replay_fits"`
}

// campaignSteps are the step times every run shares.
type campaignSteps struct {
	clone, warmup, window, headroom, restarts time.Duration
}

// campaignWaveRun is one NAME=WAIT of a -wave, or an owed run placed before them with its kind and
// the dump it has waited since.
type campaignWaveRun struct {
	name         string
	wait         time.Duration
	kind         shapeRunKind
	waitingSince *time.Time
}

// campaignWaves are the -wave flags in wave order.
type campaignWaves [][]campaignWaveRun

func (w *campaignWaves) String() string {
	var waves []string
	for _, wave := range *w {
		var runs []string
		for _, r := range wave {
			runs = append(runs, r.name+"="+r.wait.String())
		}
		waves = append(waves, strings.Join(runs, ","))
	}
	return strings.Join(waves, " ")
}

func (w *campaignWaves) Set(v string) error {
	var wave []campaignWaveRun
	for _, part := range strings.Split(v, ",") {
		name, wait, ok := strings.Cut(part, "=")
		if !ok || name == "" {
			return fmt.Errorf("-wave %q: %q is not NAME=WAIT", v, part)
		}
		d, err := time.ParseDuration(wait)
		if err != nil || d < 0 {
			return fmt.Errorf("-wave %q: the wait %q is not a duration of 0 or more", v, wait)
		}
		wave = append(wave, campaignWaveRun{name: name, wait: d})
	}
	*w = append(*w, wave)
	return nil
}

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
		r.kind, r.waitingSince = o.Kind, &since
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

// planCampaign plans the dump's restores and its waves: the waves once with the headroom steps in
// each of wave 1's runs, kept when every replay starts by the deadline, and otherwise with no
// headroom step.
func planCampaign(snapshot, ready time.Time, steps campaignSteps, waves campaignWaves, routes []shapeNextDumpRoute, owed []campaignOwed) campaignPlan {
	plan := campaignPlan{DumpSnapshot: snapshot, ReplayDeadline: snapshot.Add(dumpReplayWithin), CopyReady: ready,
		CloneS: steps.clone.Seconds(), WarmupS: steps.warmup.Seconds(), WindowS: steps.window.Seconds(),
		HeadroomS: steps.headroom.Seconds(), RestartsS: steps.restarts.Seconds(), Restores: campaignRestores(routes), Owed: owed}
	plan.Waves = scheduleCampaign(plan.ReplayDeadline, ready, steps, waves, true)
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			if !r.ReplayFits {
				plan.HeadroomMissed = append(plan.HeadroomMissed, campaignPlanMiss{Wave: w.Wave, Name: r.Name, ReplayStart: r.ReplayStart})
			}
		}
	}
	plan.Headroom = len(plan.HeadroomMissed) == 0
	if !plan.Headroom {
		plan.Waves = scheduleCampaign(plan.ReplayDeadline, ready, steps, waves, false)
	}
	return plan
}

// scheduleCampaign times each wave from ready, the next starting when the wave's longest run ends;
// with headroom, each of wave 1's runs takes the headroom steps.
func scheduleCampaign(deadline, ready time.Time, steps campaignSteps, waves campaignWaves, headroom bool) []campaignWave {
	var out []campaignWave
	start := ready
	for k, wave := range waves {
		w := campaignWave{Wave: k + 1, Start: start, End: start}
		for _, spec := range wave {
			r := campaignRun{Name: spec.name, Kind: spec.kind, WaitingSince: spec.waitingSince, GraphWaitS: spec.wait.Seconds(), CloneStart: start}
			r.ReplayStart = start.Add(steps.clone + spec.wait)
			end := r.ReplayStart.Add(steps.warmup + steps.window)
			if headroom && k == 0 && steps.headroom > 0 {
				at := end
				r.HeadroomStart = &at
				end = end.Add(steps.headroom)
			}
			r.End = end.Add(steps.restarts)
			r.ReplayFits = !r.ReplayStart.After(deadline)
			if r.End.After(w.End) {
				w.End = r.End
			}
			w.Runs = append(w.Runs, r)
		}
		out = append(out, w)
		start = w.End
	}
	return out
}

func renderCampaignPlan(plan campaignPlan) string {
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	seconds := func(s float64) string { return (time.Duration(s) * time.Second).String() }
	var b strings.Builder
	b.WriteString("# Campaign plan\n\n")
	fmt.Fprintf(&b, "Dump snapshot %s: every replay starts by %s, 24 hours after it. The copy is ready at %s.\n\n",
		stamp(plan.DumpSnapshot), stamp(plan.ReplayDeadline), stamp(plan.CopyReady))
	fmt.Fprintf(&b, "Each run: clone %s, its graph wait, warm-up %s, window %s, headroom steps %s (wave 1's runs, where the plan keeps them), restart steps %s.\n\n",
		seconds(plan.CloneS), seconds(plan.WarmupS), seconds(plan.WindowS), seconds(plan.HeadroomS), seconds(plan.RestartsS))
	if plan.Headroom {
		b.WriteString("**Headroom: kept.** With the headroom steps in each of wave 1's runs, every replay starts by the deadline.\n\n")
	} else {
		var missed []string
		for _, m := range plan.HeadroomMissed {
			missed = append(missed, fmt.Sprintf("wave %d's %s at %s", m.Wave, m.Name, stamp(m.ReplayStart)))
		}
		fmt.Fprintf(&b, "**Headroom: dropped.** With the headroom steps in each of wave 1's runs, the replay of %s would start past the deadline, so no run below takes them.\n\n",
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
	b.WriteString("\n| Wave | Run | Kind | Waiting since | Graph wait | Clone start | Replay start | Headroom start | End | Replay fits |\n")
	b.WriteString("| ---: | --- | --- | --- | ---: | --- | --- | --- | --- | --- |\n")
	for _, w := range plan.Waves {
		for _, r := range w.Runs {
			headroom, fits, since := "-", "no", "-"
			if r.HeadroomStart != nil {
				headroom = stamp(*r.HeadroomStart)
			}
			if r.ReplayFits {
				fits = "yes"
			}
			if r.WaitingSince != nil {
				since = stamp(*r.WaitingSince)
			}
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n", w.Wave, r.Name, cmp.Or(string(r.Kind), "-"), since,
				seconds(r.GraphWaitS), stamp(r.CloneStart), stamp(r.ReplayStart), headroom, stamp(r.End), fits)
		}
	}
	return b.String()
}

func runCampaignPlan(args []string) error {
	fs := newCommandFlagSet("campaign-plan", "-dump-snapshot <RFC 3339> -copy-ready <RFC 3339> -clone <d> -warmup <d> -window <d> -headroom <d> -restarts <d> -wave NAME=WAIT[,NAME=WAIT...] [-wave ...] [-previous <shapes.json>] -out <plan.json>",
		`Plans one dump's shape runs on its copy, running nothing: the dump's restores, when each run's
clone, measured replay and headroom steps start, and whether each replay starts within 24 hours of
the dump's snapshot, the latest a replay may start (the judge's run.dump_age_hours; past it
graph-walkable's -deadline makes the run late). The first wave starts at -copy-ready. A wave's runs
start together, each on a clone of its own, and the next wave starts when the wave's longest run
ends. A run is its clone (-clone), its graph wait (the WAIT its -wave gives it, from the dry run's
prewarm rate), the measured replay's warm-up (-warmup) and window (-window), the headroom steps
(-headroom, in wave 1's runs only) and the restart steps (-restarts); its replay starts when its
graph wait ends, and its headroom steps when its window ends. The plan keeps the headroom steps
when, with them in each of wave 1's runs, the replay of every run of every wave starts within the
24 hours; otherwise it plans again with no headroom step in any run, and names each run whose
replay the headroom steps pushed past them. Each run's replay_fits is the kept plan's. The
restores are the dump's first restore and, beside it, one restore straight onto each disk type the
previous dump's shapes-report routes a shape to (-previous's next_dump_routes: a shape a copy moved
onto that disk type serves, whose move finished too late or whose run was late), naming its shapes.
The runs -previous's next_dump owes (owed) take wave 1's first places, longest waiting first (by
waiting_since, earliest first): each takes the graph wait and the place of the first run of its
shape the -wave flags name that no owed run took before it (or, where every one is taken, that
graph wait as one more run), so a shape owed a run and named in a -wave is planned once; then the
runs fill the waves in order, each wave keeping the size its -wave gives it, and any left over make
more waves of the last wave's size. An owed run whose shape no -wave names is refused, naming it.
It plans whatever it is given, a replay past the 24 hours included, and exits 0 with the plan.
Writes the JSON to -out and a Markdown table beside it, -out's name with .md in place of .json.

JSON fields:
  dump_snapshot, replay_deadline (the snapshot plus 24 hours), copy_ready; clone_s, warmup_s,
  window_s, headroom_s and restarts_s, in seconds; restores, each with kind ("first", the dump's
  first restore, or "route") and, for a route, disk_type, shapes and reasons; owed, each with
  shape, kind and waiting_since; headroom (whether the plan keeps the headroom steps);
  headroom_missed (where it does not: wave, name and replay_start of each run whose replay started
  past the deadline with them); waves, each with wave (1 for the first), start, end and runs: name,
  kind and waiting_since (an owed run's), graph_wait_s, clone_start, replay_start, headroom_start
  (null where the run takes no headroom step), end and replay_fits (its replay starts by
  replay_deadline).`)
	snapshotFlag := fs.String("dump-snapshot", "", "the RFC 3339 time of the dump's snapshot, the copy's source (required)")
	readyFlag := fs.String("copy-ready", "", "the RFC 3339 time the copy is frozen and counted, when the first wave starts; not before -dump-snapshot (required)")
	var steps campaignSteps
	fs.DurationVar(&steps.clone, "clone", 0, "the time to clone the copy and set the clone's shape, at the start of each run (required)")
	fs.DurationVar(&steps.warmup, "warmup", 0, "the measured replay's warm-up (required)")
	fs.DurationVar(&steps.window, "window", 0, "the measured replay's window, above 0 (required)")
	fs.DurationVar(&steps.headroom, "headroom", 0, "the headroom steps' total, after the window, in wave 1's runs where the plan keeps them; 0 for none (required)")
	fs.DurationVar(&steps.restarts, "restarts", 0, "the restart steps' total, the last steps of each run; 0 for none (required)")
	var waves campaignWaves
	fs.Var(&waves, "wave", "one wave's runs as NAME=WAIT[,NAME=WAIT...], WAIT each run's graph-wait estimate (a duration, from the dry run's prewarm rate), repeated for each wave in wave order (at least one)")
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
	case steps.window <= 0:
		return fmt.Errorf("-window must be above 0, not %s", steps.window)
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
			owed = append(owed, campaignOwed{Shape: n.Shape, Kind: n.Kind, WaitingSince: n.WaitingSince})
		}
		slices.SortStableFunc(owed, func(a, b campaignOwed) int { return a.WaitingSince.Compare(b.WaitingSince) })
		if waves, err = placeOwed(waves, owed); err != nil {
			return err
		}
	}
	plan := planCampaign(snapshot, ready, steps, waves, routes, owed)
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
