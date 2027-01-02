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

const dumpReplayWithin = 24 * time.Hour

func copyWindow(snapshot time.Time) (start, end time.Time) {
	return snapshot, snapshot.Add(dumpReplayWithin)
}

func runWindow(copyReady time.Time) (start, end time.Time) {
	return copyReady, copyReady.Add(dumpReplayWithin)
}

const (
	runLateForPlace          = "for_place"
	runLateOwnSteps          = "own_steps"
	runLateForLoadRuling     = "for_load_ruling"
	runLateForSearchIndexFix = "for_search_index_fix"
	runLateForWalkDepth      = "for_walk_depth"
	runLateForHold           = "for_hold"
)

func runLate(end, cloneAt, placeAt, ownReadyAt time.Time, clone time.Duration) string {
	switch {
	case !cloneAt.Add(clone).After(end):
		return ""
	case !ownReadyAt.Add(clone).After(end) && placeAt.Add(clone).After(end):
		return runLateForPlace
	}
	return runLateOwnSteps
}

type campaignPlan struct {
	DumpSnapshot   time.Time          `json:"dump_snapshot"`
	ReplayDeadline time.Time          `json:"replay_deadline"`
	CopyReady      time.Time          `json:"copy_ready"`
	Copies         campaignPlanCopies `json:"copies"`
	CloneS         float64            `json:"clone_s"`
	ListsS         float64            `json:"lists_s"`
	WarmupS        float64            `json:"warmup_s"`
	WindowS        float64            `json:"window_s"`
	HeadroomS      float64            `json:"headroom_s"`
	RestartsS      float64            `json:"restarts_s"`
	AfterHourS     float64            `json:"after_hour_s"`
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

type campaignRecall struct {
	Copy  string    `json:"copy"`
	Run   string    `json:"run"`
	Wave  int       `json:"wave"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type campaignOwed struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	WaitingSince time.Time    `json:"waiting_since"`
	HeldRuling   string       `json:"held_ruling,omitempty"`
	Steps        []string     `json:"steps,omitempty"`
}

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

type campaignRun struct {
	Name              string       `json:"name"`
	Kind              shapeRunKind `json:"kind,omitempty"`
	WaitingSince      *time.Time   `json:"waiting_since,omitempty"`
	Steps             []string     `json:"steps,omitempty"`
	GraphWaitS        float64      `json:"graph_wait_s"`
	SearchReadS       float64      `json:"search_read_s,omitempty"`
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
	LateCause         string       `json:"late_cause,omitempty"`
	InstanceHours     float64      `json:"instance_hours"`
	InstanceUSD       *float64     `json:"instance_usd"`
}

type campaignSteps struct {
	clone, lists, warmup, measured, headroom, restarts, recall, afterHour time.Duration

	split campaignPlanSplit
}

type campaignPlanSplit struct {
	run  string
	took time.Duration
}

func (s *campaignPlanSplit) set(v string) error {
	name, took, ok := strings.Cut(v, "=")
	d, err := time.ParseDuration(took)
	if !ok || name == "" || err != nil || d <= 0 {
		return errors.New("it is not NAME=DURATION, the duration above 0")
	}
	s.run, s.took = name, d
	return nil
}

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

type campaignPlanCopy struct {
	Copy  string    `json:"copy"`
	Runs  []string  `json:"runs"`
	Ready time.Time `json:"ready"`
	Moved bool      `json:"moved,omitempty"`
}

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

type campaignWaveRun struct {
	name         string
	wait, read   time.Duration
	waitGiven    bool
	bytes, rate  float64
	kind         shapeRunKind
	waitingSince *time.Time
	steps        []string
}

func (r campaignWaveRun) first() bool { return r.kind == "" || r.kind == shapeKindFirst }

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

func resolveWaits(waves campaignWaves, bytes, rates, reads map[string]float64) error {
	for _, wave := range waves {
		for i := range wave {
			r := &wave[i]
			r.read = time.Duration(reads[r.name] / searchReadSlowestBytesPerS * float64(time.Second))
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

const campaignMonthHours = 730

const campaignMaxPlaces = 6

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

func planCampaign(snapshot, ready time.Time, others campaignPlanCopies, steps campaignSteps, places int, waves campaignWaves, copies campaignRecallCopies, routes []shapeNextDumpRoute, owed []campaignOwed, seventh string, prices map[string]float64) campaignPlan {
	_, end := runWindow(ready)
	plan := campaignPlan{DumpSnapshot: snapshot, ReplayDeadline: end, CopyReady: ready, Copies: append(campaignPlanCopies{}, others...),
		CloneS: steps.clone.Seconds(), ListsS: steps.lists.Seconds(), WarmupS: steps.warmup.Seconds(), WindowS: steps.measured.Seconds(),
		HeadroomS: steps.headroom.Seconds(), RestartsS: steps.restarts.Seconds(), AfterHourS: steps.afterHour.Seconds(), RecallS: steps.recall.Seconds(),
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
		free, last := make([]time.Time, places), make([]int, places)
		for p := range free {
			free[p], last[p] = start, -1
		}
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
			read := spec.read
			if spec.kind == shapeKindControl {
				read = 0
			}
			r := campaignRun{Name: spec.name, Kind: spec.kind, WaitingSince: spec.waitingSince, Steps: spec.steps, GraphWaitS: spec.wait.Seconds(), SearchReadS: read.Seconds(),
				WaitBytes: spec.bytes, WaitRateBytesPerS: spec.rate, CloneStart: at}
			r.ReplayStart = at.Add(steps.clone + max(spec.wait, read))
			end := r.ReplayStart.Add(steps.lists + steps.warmup + steps.measured)
			if spec.kind != shapeKindControl {
				end = end.Add(steps.afterHour)
			}
			if headroom && k == 0 && steps.headroom > 0 && spec.steps == nil {
				h := end
				r.HeadroomStart = &h
				end = end.Add(steps.headroom)
			}
			if spec.name == steps.split.run && spec.first() && spec.steps == nil {
				end = end.Add(steps.split.took)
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
	fmt.Fprintf(&b, "Each run: clone %s, its graph wait or, where that is longer, the servers' read of search_items beside it, its replay's lists %s at most, warm-up %s, measured hour %s, item 2's restart and counts %s (a run at the head's build), headroom steps %s (wave 1's runs, where the plan keeps them), restart steps %s.\n\n",
		seconds(plan.CloneS), seconds(plan.ListsS), seconds(plan.WarmupS), seconds(plan.WindowS), seconds(plan.AfterHourS), seconds(plan.HeadroomS), seconds(plan.RestartsS))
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
	b.WriteString("\n| Wave | Run | Kind | Waiting since | Graph wait | Search read | Clone start | Replay start | Headroom start | End | Clone fits | Replay fits | Instance hours | Instance USD |\n")
	b.WriteString("| ---: | --- | --- | --- | ---: | ---: | --- | --- | --- | --- | --- | --- | ---: | ---: |\n")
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
			fmt.Fprintf(&b, "| %d | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %.2f | %s |\n", w.Wave, r.Name, cmp.Or(string(r.Kind), "-"), since,
				seconds(r.GraphWaitS), seconds(r.SearchReadS), stamp(r.CloneStart), stamp(r.ReplayStart), headroom, stamp(r.End), yes(r.CloneFits), yes(r.ReplayFits), r.InstanceHours, usd(r.InstanceUSD))
		}
	}
	fmt.Fprintf(&b, "\nAt most %d runs at once. The runs' instances: %.2f instance-hours, list price %s USD.\n", plan.Places, plan.InstanceHours, usd(plan.InstanceUSD))
	return b.String()
}

func runCampaignPlan(args []string) error {
	fs := newCommandFlagSet("campaign-plan", "-dump-snapshot <RFC 3339> -copy-ready <RFC 3339> [-copy COPY=NAME[,NAME...]@<RFC 3339> ...] [-move COPY=NAME[,NAME...]@<RFC 3339>] -clone <d> -warmup <d> -window <d> -headroom <d> -restarts <d> [-after-hour <d>] [-connection-memory-split NAME=<d>] -wave NAME[:KIND][=WAIT][,NAME[:KIND][=WAIT]...] [-wave ...] [-places N] [-seventh NAME] [-rate NAME=BYTES_PER_S ...] [-scope-bytes NAME=BYTES ...] [-recall-time <d> -recall-copy COPY=NAME[,NAME...] ...] [-price NAME=USD_PER_MONTH ...] [-previous <shapes.json>] -out <plan.json>",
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
(-restarts); its replay starts when its graph wait ends and, but for a control, the servers have
read its search_items (-search-read-bytes) at 40 MB/s, the slowest they allow themselves, beside
that wait, and its headroom steps when its measured hour ends. An owed run for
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
  dump_snapshot, replay_deadline (the prepared copy's runs' start_by), copy_ready; clone_s, lists_s, warmup_s,
  window_s, headroom_s, restarts_s, after_hour_s and recall_s, in seconds; places; restores, each with kind
  ("first", the dump's first restore, or "route") and, for a route, disk_type, shapes and reasons;
  owed, each with shape, kind, waiting_since, held_ruling ("first": a held shape's run the
  database owner's or the window's ruling made pending again) and steps (an owed run for lost
  readings); recalls, each with copy,
  run (its host), wave, start and end;
  headroom (whether the plan keeps the headroom steps); headroom_missed (where it does not: wave,
  name and replay_start of each run
  whose replay started past the deadline with them); waves, each with wave (1 for the first),
  start, end and runs: name, kind (its -wave's, or an owed run's) and waiting_since and steps (an
  owed run's), graph_wait_s, search_read_s (with -search-read-bytes), wait_bytes and
  wait_rate_bytes_per_s (a wait from a rate), clone_start, replay_start, headroom_start (null where
  the run takes no headroom step), end, recall_end (null but on a recall check's host), start_by
  (24 hours after its copy, or for a run of n4-48's move the prepared copy, was ready), copy_fits
  (false where it is late from its own steps), clone_fits (its clone is made and patched by
  start_by), replay_fits (its replay starts by start_by), recall_wait (only where the campaign
  marked it late from its own steps only because its case's verdicts waited on a recall check that
  counts toward no hold), late_cause (for_load_ruling only where the campaign marked it late
  for INFRA-7170's architect's ruling on a database's load at the first dump's hour,
  for_search_index_fix only where it marked it late for INFRA-7302's fix of its copy's search
  index build, for_walk_depth only where it marked it late for the word on how deep the
  campaign's runs walk the meaning graphs, for_hold only where the word on the first run held
  it past its last start, each counting toward no stop and no hold),
  instance_hours and instance_usd (null without -price); instance_hours and
  instance_usd, the runs' together; copies, each with copy, runs, ready (-copy, or for n4-48's
  move -move's end) and moved (-move).`)
	snapshotFlag := fs.String("dump-snapshot", "", "the RFC 3339 time of the dump's snapshot, the copy's source (required)")
	readyFlag := fs.String("copy-ready", "", "the RFC 3339 time the prepared copy is frozen and counted, from when its runs clone; not before -dump-snapshot (required)")
	var others campaignPlanCopies
	fs.Var(&others, "copy", "a copy of the dump other than the prepared one, as COPY=NAME[,NAME...]@READY: the -wave names of the runs that clone it and the RFC 3339 time it is ready, not before -dump-snapshot; repeated for each (default: every run clones the prepared copy)")
	fs.Var(campaignPlanMove{&others}, "move", "n4-48's Hyperdisk copy, the prepared copy moved onto Hyperdisk once on the dump, as COPY=NAME[,NAME...]@END: the -wave names of the runs that clone it and the RFC 3339 time its move ends, not before -dump-snapshot; its runs take no place before then, and their 24 hours run from -copy-ready")
	var steps campaignSteps
	fs.DurationVar(&steps.clone, "clone", 0, "the time to clone the copy and set the clone's shape, at the start of each run (required)")
	fs.DurationVar(&steps.lists, "lists", 0, "the most that the measured replay takes to make its lists from the copy, before its load and its warm-up begin (default 0)")
	fs.DurationVar(&steps.warmup, "warmup", 0, "the measured replay's warm-up (required)")
	fs.DurationVar(&steps.measured, "window", 0, "the measured replay's length after its warm-up, its measured hour, above 0 (required)")
	fs.DurationVar(&steps.headroom, "headroom", 0, "the headroom steps' total, each with its own warm-up, after the measured hour, in wave 1's runs where the plan keeps them; 0 for none (required)")
	fs.DurationVar(&steps.restarts, "restarts", 0, "the restart steps' total, each with its own warm-up, the last steps of each run; 0 for none (required)")
	fs.DurationVar(&steps.afterHour, "after-hour", 0, "item 2's time after a run's measured hour and before its headroom steps: its bound and the dry run's collection and restart, taken by each run at the head's build, never the base's control (default 0: none)")
	fs.Func("connection-memory-split", "the -wave name of the run whose first run splits the memory of Dispatch's sessions, and that step's warm-up, replay and three states together, as NAME=DURATION, added after its headroom steps (default: no run)", steps.split.set)
	var waves campaignWaves
	fs.Var(&waves, "wave", "one wave's runs as NAME[:KIND][=WAIT][,NAME[:KIND][=WAIT]...], KIND the run's kind (first, second, control, control-delay, rerun or ladder; none is taken as a first run), WAIT its graph-wait estimate (a duration; with none, from -scope-bytes over -rate), repeated for each wave in wave order (at least one)")
	places := fs.Int("places", campaignMaxPlaces, "the most runs that go at once, 1 to 6: fewer where a larger fleet or dispatch-scratch's quota leaves no room; a wave's runs past them queue for the first place to free")
	seventh := fs.String("seventh", "prod-32", "wave 1's run that takes its place last, the first place to free where wave 1 has more runs than places")
	rates := campaignNamedNumbers{flag: "rate", values: map[string]float64{}}
	fs.Var(&rates, "rate", "a run's cold read rate as NAME=BYTES_PER_S, the dry run's (prod-32's serves the PD-SSD shapes), for a -wave run named with no WAIT; repeated for each")
	scopeBytes := campaignNamedNumbers{flag: "scope-bytes", values: map[string]float64{}}
	fs.Var(&scopeBytes, "scope-bytes", "the copy's bytes in a run's prewarm scope as NAME=BYTES, for a -wave run named with no WAIT; repeated for each")
	reads := campaignNamedNumbers{flag: "search-read-bytes", values: map[string]float64{}}
	fs.Var(&reads, "search-read-bytes", "the bytes of search_items that a run's servers read into the database machine's memory before its load, as NAME=BYTES; repeated for each (default: no such read)")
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
	case steps.lists < 0:
		return fmt.Errorf("-lists may not be below 0, and is %s", steps.lists)
	case steps.clone < 0 || steps.warmup < 0 || steps.headroom < 0 || steps.restarts < 0 || steps.afterHour < 0:
		return fmt.Errorf("-clone %s, -warmup %s, -headroom %s, -restarts %s and -after-hour %s: none may be below 0", steps.clone, steps.warmup, steps.headroom, steps.restarts, steps.afterHour)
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
	if s := steps.split.run; s != "" && !named(s) {
		return fmt.Errorf("-connection-memory-split names %s, which no -wave names", s)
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
	if err := resolveWaits(waves, scopeBytes.values, rates.values, reads.values); err != nil {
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
