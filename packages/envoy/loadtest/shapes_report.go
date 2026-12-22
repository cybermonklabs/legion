package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// loadgen shapes-report reads each judged run of each candidate Cloud SQL shape and names the
// shape production should take: the cheapest whose counted runs, at least two, all pass. A run
// directory holds cluster.sh shape's run.json, the judge's report.json, the scratch instance's
// instance.json (the scratch tool's instance line), shape-price's price.json, graph-walkable's
// graphs-warm.json from before the warm-up and, for a shape that shares its instance, the
// neighbour load's neighbour.json. A run whose meaning graphs never became walkable, or became
// walkable too late, replayed nothing, so it holds no report.json.

const (
	shapesReportFile         = "shapes.json"
	shapesReportMarkdownFile = "SHAPES.md"
	shapeInstanceFile        = "instance.json"
	shapePriceFile           = "price.json"
	shapeNeighbourFile       = "neighbour.json"
	shapeGraphsWarmFile      = "graphs-warm.json"
	shapeRunRecordFile       = "run.json"
)

// shapeRunKind is what a run is to the campaign: a shape's first run on its copy, its second, a run
// of the base's build beside the shapes (control), a run again of a shape (rerun) or a run of the
// next tier (ladder).
type shapeRunKind string

const (
	shapeKindFirst   shapeRunKind = "first"
	shapeKindSecond  shapeRunKind = "second"
	shapeKindControl shapeRunKind = "control"
	shapeKindRerun   shapeRunKind = "rerun"
	shapeKindLadder  shapeRunKind = "ladder"
)

var shapeRunKinds = []shapeRunKind{shapeKindFirst, shapeKindSecond, shapeKindControl, shapeKindRerun, shapeKindLadder}

// shapeRunRecord is run.json, cluster.sh shape's record of a run for the campaign's late-run rule:
// the snapshot of the dump its copy was made from, the prepared copy, the copy's wave the run was
// in (1 for the first), its kind, and when its measured replay started, null where it replayed
// nothing.
type shapeRunRecord struct {
	DumpSnapshot time.Time    `json:"dump_snapshot"`
	Copy         string       `json:"copy"`
	Wave         int          `json:"wave"`
	Kind         shapeRunKind `json:"kind"`
	ReplayStart  *time.Time   `json:"replay_start"`
}

func (r shapeRunRecord) check() error {
	switch {
	case r.DumpSnapshot.IsZero():
		return fmt.Errorf("%s names no dump_snapshot, the RFC 3339 snapshot of the copy's dump", shapeRunRecordFile)
	case r.Copy == "":
		return fmt.Errorf("%s names no copy, the prepared copy's id", shapeRunRecordFile)
	case r.Wave < 1:
		return fmt.Errorf("%s's wave %d is not one of the copy's waves, numbered from 1", shapeRunRecordFile, r.Wave)
	case !slices.Contains(shapeRunKinds, r.Kind):
		return fmt.Errorf("%s's kind %q is not first, second, control, rerun or ladder", shapeRunRecordFile, r.Kind)
	}
	return nil
}

// shapeNextDumpRun is a run the next dump owes, by shape (or control) and kind: a late run's, with
// its directory, or a planned run's that had no place (no directory, kind where the plan gave one).
// DumpSnapshot is the dump it was owed on, WaitingSince the dump it has waited since.
type shapeNextDumpRun struct {
	Shape        string       `json:"shape"`
	Kind         shapeRunKind `json:"kind"`
	Dir          string       `json:"dir"`
	DumpSnapshot time.Time    `json:"dump_snapshot"`
	WaitingSince time.Time    `json:"waiting_since"`
	Reason       string       `json:"reason"`
}

// shapePrepared is the part of cluster.sh prepare's prepare.json (-prepared) the late-run rule
// reads: the dump's snapshot, the prepared copy's instance, whose name is the copy a run.json names,
// and when the copy was frozen and counted, after which the first wave's clones are made.
type shapePrepared struct {
	Snapshot time.Time `json:"snapshot"`
	Instance struct {
		Name string `json:"name"`
	} `json:"instance"`
	FrozenAt time.Time `json:"frozen_at"`
}

// late is whether the copy was frozen and counted after the dump turned 24 hours old, too late for
// the first wave's clones to start a replay.
func (p shapePrepared) late() bool { return p.FrozenAt.After(p.Snapshot.Add(dumpReplayWithin)) }

// shapeCopyLate is a prepared copy frozen and counted too late on its dump.
type shapeCopyLate struct {
	Copy         string    `json:"copy"`
	DumpSnapshot time.Time `json:"dump_snapshot"`
	FrozenAt     time.Time `json:"frozen_at"`
}

// shapeWindowLate is a dump whose window was late, why, and what the late-run rule made of it:
// shapeWindowStopsCampaign or shapeWindowMoves.
type shapeWindowLate struct {
	DumpSnapshot time.Time `json:"dump_snapshot"`
	Reason       string    `json:"reason"`
	Outcome      string    `json:"outcome"`
}

const (
	shapeWindowStopsCampaign = "campaign_stopped"
	shapeWindowMoves         = "next_dump"
)

// shapeDerive is cluster.sh derive's record (-derived): the snapshot of the dump the prepared copy
// was made from, when derive's move of that copy onto another disk type finished, that disk type,
// and the shapes the moved copy serves.
type shapeDerive struct {
	DumpSnapshot time.Time `json:"dump_snapshot"`
	FinishedAt   time.Time `json:"finished_at"`
	DiskType     string    `json:"disk_type"`
	Shapes       []string  `json:"shapes"`
}

// late is whether the move finished after the dump turned 24 hours old, past which no clone of the
// moved copy may start a replay.
func (d shapeDerive) late() bool { return d.FinishedAt.After(d.DumpSnapshot.Add(dumpReplayWithin)) }

// shapeNextDumpRoute is how the next dump runs a shape that a derive's moved copy serves, where the
// move finished too late or the shape's run on that dump was late: a restore straight onto the
// move's disk type (shapeRouteRestore).
type shapeNextDumpRoute struct {
	Shape    string `json:"shape"`
	Route    string `json:"route"`
	DiskType string `json:"disk_type"`
	Reason   string `json:"reason"`
}

const shapeRouteRestore = "restore"

// shapeControl is a control run, the base's build beside the shapes, which counts in no shape.
type shapeControl struct {
	Name      string          `json:"name"`
	Dir       string          `json:"dir"`
	Record    shapeRunRecord  `json:"run"`
	Late      bool            `json:"late"`
	LateRule  string          `json:"late_rule,omitempty"`
	StillCold *shapeStillCold `json:"still_cold,omitempty"`
}

// shapePrewarmLogFile is the run's log of the Dispatch pods' prewarm lines, which prewarm-rate reads.
const shapePrewarmLogFile = "prewarm-log.txt"

// shapeStillCold is what a void or late run posts for the architect: graphs-warm.json's large graphs
// not walkable, with why, and the prewarm's start and pass-end lines of its prewarm-log.txt as
// written, the lines prewarm-rate reads; LogAbsent where the run holds no such file.
type shapeStillCold struct {
	Graphs    []shapeColdGraph `json:"graphs"`
	PassLines []string         `json:"pass_lines"`
	LogAbsent bool             `json:"log_absent"`
}

type shapeColdGraph struct {
	Graph string `json:"graph"`
	Why   string `json:"why"`
}

// shapeGraphsWaitLate is graph-walkable's gave_up for a wait that passed its -deadline, past which
// the replay would start after the dump turned 24 hours old: the run is late, not void, and was
// never judged.
const shapeGraphsWaitLate = "late"

// shapeGraphsWarm is the part of graph-walkable -wait's output the report reads: walkable_at is
// null where the wait gave up, and each graph above the exact-read bound says whether a search
// may walk it, and why not.
type shapeGraphsWarm struct {
	WalkableAt *string `json:"walkable_at"`
	GaveUp     string  `json:"gave_up"`
	Graphs     []struct {
		Graph    string `json:"graph"`
		Large    bool   `json:"large"`
		Walkable bool   `json:"walkable"`
		Why      string `json:"why"`
	} `json:"graphs"`
}

// shapePassingRuns is how many counted runs a shape needs, every one of them passing, before it
// can be named: one run per shape gives no measure of the noise at the boundary.
const shapePassingRuns = 2

// shapeVoidPrefix starts the report lines whose failure voids a run rather than failing it: a run
// whose stand-ins or servers were not what the measure assumes says nothing of the shape.
const shapeVoidPrefix = "void."

// shapeCase is how a shape's run counts under the database CPU requirement: shared, with the
// other databases' test-owned load at ten times beside Dispatch's, or alone, Dispatch on an
// instance of its own.
type shapeCase string

const (
	shapeShared shapeCase = "shared"
	shapeAlone  shapeCase = "alone"
)

// shapeRunArg is one -run: the shape's name, its case and the directory of one judged run.
type shapeRunArg struct {
	Name string
	Case shapeCase
	Dir  string
}

type shapeRunArgs []shapeRunArg

func (s *shapeRunArgs) String() string {
	parts := make([]string, len(*s))
	for i, a := range *s {
		parts[i] = a.Name + ":" + string(a.Case) + ":" + a.Dir
	}
	return strings.Join(parts, ",")
}

func (s *shapeRunArgs) Set(v string) error {
	name, rest, ok := strings.Cut(v, ":")
	c, dir, ok2 := strings.Cut(rest, ":")
	switch {
	case !ok || !ok2 || name == "" || dir == "":
		return fmt.Errorf("-run %q is not NAME:shared|alone:DIR", v)
	case shapeCase(c) != shapeShared && shapeCase(c) != shapeAlone:
		return fmt.Errorf("-run %q: the case %q is not shared or alone", v, c)
	}
	for _, a := range *s {
		switch {
		case a.Name == name && a.Case != shapeCase(c):
			return fmt.Errorf("-run %q: shape %s was given as %s before", v, name, a.Case)
		case a.Dir == dir:
			return fmt.Errorf("-run %q: the directory %s is given twice", v, dir)
		}
	}
	*s = append(*s, shapeRunArg{Name: name, Case: shapeCase(c), Dir: dir})
	return nil
}

// shapeInstance is the part of the scratch tool's instance line the report names. The tool may copy
// the disk size as Cloud SQL's API writes an int64, a string, or as a number, and json.Number takes
// either.
type shapeInstance struct {
	Name             string      `json:"name"`
	Zone             string      `json:"zone"`
	Tier             string      `json:"tier"`
	Edition          string      `json:"edition"`
	AvailabilityType string      `json:"availabilityType"`
	DataDiskType     string      `json:"dataDiskType"`
	DataDiskSizeGb   json.Number `json:"dataDiskSizeGb"`
	DataCacheEnabled bool        `json:"dataCacheEnabled"`
}

// shapePrice is the part of shape-price's output the choice reads.
type shapePrice struct {
	MonthlyUSD struct {
		Zonal    struct{ Total float64 } `json:"zonal"`
		Regional struct{ Total float64 } `json:"regional"`
	} `json:"monthly_usd"`
}

// shapeLine is one measure of a run's report as the summary shows it.
type shapeLine struct {
	ID    string       `json:"id"`
	Value *float64     `json:"value"`
	Limit *float64     `json:"limit,omitempty"`
	State measureState `json:"state"`
}

// shapeRun is one judged run of a shape, with its run.json. A void run counts for nothing, and
// VoidClass says why: a Dispatch server's CPU, the stub embedder's draws, a search answered without
// a warm meaning graph, no void line, or a run short of ten times. A late run, whose graph wait
// passed the dump's 24 hours, replayed nothing and counts for nothing either, nor does a run that
// goes to the next dump (NextDump); LateRule is what the campaign's late-run rule made of it. A
// counted run passes when its database CPU lines and its search lines pass and its case holds.
type shapeRun struct {
	Dir         string             `json:"dir"`
	Record      shapeRunRecord     `json:"run"`
	Instance    shapeInstance      `json:"instance"`
	Late        bool               `json:"late"`
	NextDump    bool               `json:"next_dump"`
	LateRule    string             `json:"late_rule,omitempty"`
	Void        bool               `json:"void"`
	VoidClass   string             `json:"void_class,omitempty"`
	VoidReasons []string           `json:"void_reasons,omitempty"`
	CPU         bool               `json:"cpu"`
	Search      bool               `json:"search"`
	Passes      bool               `json:"passes"`
	Reasons     []string           `json:"reasons,omitempty"`
	Lines       []shapeLine        `json:"lines"`
	Readings    map[string]float64 `json:"readings"`
	StillCold   *shapeStillCold    `json:"still_cold,omitempty"`
}

// The classes of a void run.
const (
	voidServerCPU   = "server_cpu"
	voidEmbedder    = "embedder"
	voidColdGraph   = "cold_meaning_graph"
	voidNoVoidLines = "no_void_lines"
	voidShort       = "short_of_ten_times"
)

// shapeResult is one shape in shapes.json, with its runs in the order given. A shape alone's prices
// include ExtrasRegionalUSD and ExtrasZonalUSD, the instances its neighbours would take. Stopped
// says why the shape runs no more: an operator's -stopped, the late-run rule, a second run void for
// a server's CPU (the first such void reruns on a larger fleet), or two runs in a row void for the
// same other reason.
// Out is a shape with a failing counted run or a stop; Eligible one that is not out and has at
// least shapePassingRuns passing counted runs.
type shapeResult struct {
	Name              string     `json:"name"`
	Case              shapeCase  `json:"case"`
	Tier              string     `json:"tier"`
	PriceRegionalUSD  float64    `json:"price_regional_usd_month"`
	PriceZonalUSD     float64    `json:"price_zonal_usd_month"`
	ExtrasRegionalUSD float64    `json:"extras_regional_usd_month,omitempty"`
	ExtrasZonalUSD    float64    `json:"extras_zonal_usd_month,omitempty"`
	Runs              []shapeRun `json:"runs"`
	CountedPasses     int        `json:"counted_passes"`
	CountedFails      int        `json:"counted_fails"`
	Stopped           string     `json:"stopped,omitempty"`
	Out               bool       `json:"out"`
	Eligible          bool       `json:"eligible"`
}

// shapesSummary is shapes.json. Named is the cheapest eligible shape once no shape that costs no
// more can still be named. Waiting are the shapes, cheapest first, that are neither out nor eligible
// and cost no more than the cheapest eligible shape (every such shape, where none is eligible).
// NextDump are the runs the next dump owes; the next wave of this dump runs none of their shapes.
// NextDumpRoutes are the shapes a derive's moved copy (-derived) serves whose move finished too late
// or whose run on it was late, which the next dump restores straight onto the move's disk type.
// Rerun are the other shapes not out with no counted run, which always run again; SecondRuns are
// the other waiting shapes with a passing counted run, each owed its next run; SecondRunAsked are
// the shapes whose second run was asked for outside that price rule (-second-run). Where nothing is
// named or waiting: LadderNext when every shape has a failing counted run, so the next wave adds
// the next tier; else StoppedOut names the shapes that only a stop took out, and the campaign stops
// there. CopiesLate are the prepared copies frozen and counted too late (-prepared), and
// WindowsLate the dumps whose window was late; CampaignStopped says why one of those stopped the
// campaign, and then nothing is named and nothing runs next.
type shapesSummary struct {
	Rule            string               `json:"rule"`
	Shapes          []shapeResult        `json:"shapes"`
	Controls        []shapeControl       `json:"controls,omitempty"`
	Named           *string              `json:"named"`
	Waiting         []string             `json:"waiting,omitempty"`
	Rerun           []string             `json:"rerun,omitempty"`
	SecondRuns      []string             `json:"second_runs,omitempty"`
	SecondRunAsked  []string             `json:"second_run_asked,omitempty"`
	LadderNext      bool                 `json:"ladder_next,omitempty"`
	StoppedOut      []string             `json:"stopped_out,omitempty"`
	NextDump        []shapeNextDumpRun   `json:"next_dump"`
	NextDumpRoutes  []shapeNextDumpRoute `json:"next_dump_routes"`
	CopiesLate      []shapeCopyLate      `json:"copies_late"`
	WindowsLate     []shapeWindowLate    `json:"windows_late"`
	CampaignStopped *string              `json:"campaign_stopped"`
}

const shapesRule = "a run is void when a void.* line does not pass or the report holds none, or when a gated run.* or load.* line " +
	"does not pass (it is no run at ten times) and no CPU or search line fails, a short run that already misses a limit failing; " +
	"a counted run passes when both database CPU lines pass (db.cpu.p95_1m at most 0.65, db.cpu.max_1m at most 0.85), every gated " +
	"search line passes (the search family's lines and the route lines of search routes) and its case holds (a shared shape's run " +
	"recorded its neighbour load, a shape alone's recorded none); a late run (its graph wait passed the dump's 24 hours) counts " +
	"for nothing; a late copy or move whose runs are all one shape's counts against that shape; a dump's window is late when a " +
	"copy prepared from it that serves more than one shape was frozen and counted past its 24 hours, or when every run of its " +
	"first wave that waits for a prewarm (any but a control), of a shape not counted late on the dump before, is late, and then " +
	"the campaign stops on the campaign's first dump or where the dump before was window-late too, and otherwise every run of " +
	"the dump goes to the next dump, counting for nothing and against no shape; a planned run with no place in time and no run " +
	"goes to the next dump against no shape; every other late run goes to the next dump and counts against its shape, and one " +
	"of a shape a derive's moved copy serves gets a restore straight onto the move's disk type there, as does every shape of a " +
	"move that finished past the 24 hours; a shape counted late on two dumps in a row stops; a control run counts in no shape; " +
	"a shape is out with a failing counted run or a stop (an operator's, the late-run rule's, " +
	"a second run void for a Dispatch server's CPU, or two runs in a row void for reasons other than a server's CPU), and eligible " +
	"when not out with two passing counted runs; a shape with no counted run always runs again (on the next dump where that dump " +
	"owes it a run), a second run goes only to a shape " +
	"that costs no more than the cheapest eligible one (or one asked for), and the cheapest eligible shape by regional monthly price " +
	"is named once none of those remains; with nothing named or left, the next tier comes only when every shape failed a counted run"

// shapeReadingIDs are the ungated lines the summary carries beside the verdict, for the storage
// choice the shapes inform.
var shapeReadingIDs = []string{
	"db.io.read_ms_mean", "db.disk.read_iops.mean", "db.disk.read_iops.max_1m", "db.hot_set.bytes",
	"db.memory.quota", "db.memory.total_usage_max", "db.data_cache.hit_ratio", "db.data_cache.bytes_used_max",
}

// isSearchLine is whether a gated measure judges the search family: its family lines, or a route
// line of a route the family table holds under search.
func isSearchLine(id string) bool {
	if strings.HasPrefix(id, "family."+string(familySearch)+".") {
		return true
	}
	rest, ok := strings.CutPrefix(id, "route.")
	if !ok {
		return false
	}
	cut := strings.LastIndexByte(rest, '.')
	if cut < 0 {
		return false
	}
	method, pattern, ok := strings.Cut(rest[:cut], " ")
	return ok && classifyRoute(method, pattern).Family == familySearch
}

// judgeShapeRun decides one run from its files. A control is read for the late-run rule alone, and
// a late run for its shape's tier and price.
func judgeShapeRun(arg shapeRunArg) (shapeRun, shapePrice, error) {
	run := shapeRun{Dir: arg.Dir, Readings: map[string]float64{}}
	var price shapePrice
	where := func(err error) error { return fmt.Errorf("shape %s, run %s: %w", arg.Name, arg.Dir, err) }
	var err error
	if run.Record, _, err = readStepFile[shapeRunRecord](filepath.Join(arg.Dir, shapeRunRecordFile), "run record", "a run record", false); err != nil {
		return run, price, where(err)
	}
	if err := run.Record.check(); err != nil {
		return run, price, where(err)
	}
	warm, found, err := readStepFile[shapeGraphsWarm](filepath.Join(arg.Dir, shapeGraphsWarmFile), "graphs", "a graph-walkable output", true)
	if err != nil {
		return run, price, where(err)
	}
	run.Late = found && warm.WalkableAt == nil && warm.GaveUp == shapeGraphsWaitLate
	if run.Record.Kind == shapeKindControl {
		return run, price, nil
	}
	if run.Instance, _, err = readStepFile[shapeInstance](filepath.Join(arg.Dir, shapeInstanceFile), "instance", "an instance line", false); err != nil {
		return run, price, where(err)
	}
	if price, _, err = readStepFile[shapePrice](filepath.Join(arg.Dir, shapePriceFile), "price", "a shape-price output", false); err != nil {
		return run, price, where(err)
	}
	if price.MonthlyUSD.Regional.Total <= 0 || price.MonthlyUSD.Zonal.Total <= 0 {
		return run, price, where(fmt.Errorf("%s holds no regional and zonal monthly total", filepath.Join(arg.Dir, shapePriceFile)))
	}
	if run.Late {
		return run, price, nil
	}
	if found && warm.WalkableAt == nil {
		var cold []string
		for _, g := range warm.Graphs {
			if g.Large && !g.Walkable {
				cold = append(cold, g.Graph)
			}
		}
		run.Void, run.VoidClass = true, voidColdGraph
		run.VoidReasons = append(run.VoidReasons, fmt.Sprintf("the meaning graphs were not walkable before the warm-up (%s gave up: %s; still cold: %s), so nothing was replayed",
			shapeGraphsWarmFile, cmp.Or(warm.GaveUp, "no reason given"), cmp.Or(strings.Join(cold, ", "), "none named")))
		return run, price, nil
	}
	rep, _, err := readStepFile[report](filepath.Join(arg.Dir, reportFile), "report", "a judge report", false)
	if err != nil {
		return run, price, where(err)
	}
	_, err = os.Stat(filepath.Join(arg.Dir, shapeNeighbourFile))
	neighbours := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return run, price, where(err)
	}

	run.CPU, run.Search = true, true
	var cpuLines, searchLines, voidLines int
	var short []string
	missed := false
	for _, m := range rep.Measures {
		if slices.Contains(shapeReadingIDs, m.ID) && m.Value != nil {
			run.Readings[m.ID] = *m.Value
			continue
		}
		switch {
		case strings.HasPrefix(m.ID, shapeVoidPrefix):
			voidLines++
			if m.State != measurePass {
				run.VoidReasons = append(run.VoidReasons, fmt.Sprintf("%s is %s", m.ID, m.State))
				// A server's CPU is the class that decides a rerun on a larger fleet, so it wins.
				if class := voidLineClass(m.ID); run.VoidClass == "" || class == voidServerCPU {
					run.VoidClass = class
				}
			}
		case !m.Gated:
			continue
		case strings.HasPrefix(m.ID, "run.") || strings.HasPrefix(m.ID, "load."):
			if m.State != measurePass {
				short = append(short, fmt.Sprintf("%s is %s: no run at ten times", m.ID, m.State))
			}
		case m.ID == measureDBCPUP95 || m.ID == measureDBCPUMax:
			cpuLines++
			if m.State != measurePass {
				run.CPU = false
				run.Reasons = append(run.Reasons, fmt.Sprintf("%s is %s", m.ID, m.State))
				missed = missed || m.State == measureFail
			}
		case isSearchLine(m.ID):
			searchLines++
			if m.State != measurePass {
				run.Search = false
				run.Reasons = append(run.Reasons, fmt.Sprintf("%s is %s", m.ID, m.State))
				missed = missed || m.State == measureFail
			}
		default:
			continue
		}
		run.Lines = append(run.Lines, shapeLine{ID: m.ID, Value: m.Value, Limit: m.Limit, State: m.State})
	}
	if voidLines == 0 {
		run.VoidReasons = append(run.VoidReasons, "the report holds no "+shapeVoidPrefix+"* line, so nothing shows its stand-ins and servers were sound")
		run.VoidClass = voidNoVoidLines
	}
	// A run short of ten times that already misses a CPU or search limit fails: more load would
	// only take that line further past its limit. One that misses none says nothing, and is void.
	if len(short) > 0 {
		if missed {
			run.Reasons = append(run.Reasons, short...)
		} else {
			run.VoidReasons = append(run.VoidReasons, short...)
			if run.VoidClass == "" {
				run.VoidClass = voidShort
			}
		}
	}
	if cpuLines < 2 {
		run.CPU = false
		run.Reasons = append(run.Reasons, "the report holds no gated database CPU lines")
	}
	if searchLines == 0 {
		run.Search = false
		run.Reasons = append(run.Reasons, "the report holds no gated search line")
	}
	caseHolds := true
	switch {
	case arg.Case == shapeShared && !neighbours:
		caseHolds = false
		run.Reasons = append(run.Reasons, "a shared shape's run recorded no neighbour load ("+shapeNeighbourFile+")")
	case arg.Case == shapeAlone && neighbours:
		caseHolds = false
		run.Reasons = append(run.Reasons, "a shape alone holds a neighbour load ("+shapeNeighbourFile+")")
	}
	run.Void = len(run.VoidReasons) > 0
	run.Passes = !run.Void && len(short) == 0 && run.CPU && run.Search && caseHolds
	return run, price, nil
}

// voidLineClass is the class of a void run that the void line id fails: void.dispatch.* a server's
// CPU, void.embed.* the stub embedder, void.search.* a cold meaning graph, and any other the word
// after "void.".
func voidLineClass(id string) string {
	kind, _, _ := strings.Cut(strings.TrimPrefix(id, shapeVoidPrefix), ".")
	switch kind {
	case "dispatch":
		return voidServerCPU
	case "embed":
		return voidEmbedder
	case "search":
		return voidColdGraph
	}
	return kind
}

// summarizeShapes groups the runs by shape, cheapest first, decides each shape and names the
// cheapest eligible one once no shape that costs no more can still be named, or says which shapes
// the next wave runs. aloneExtras are the shape-price outputs of the instances a shape alone's
// neighbours would take, added to each such shape's price; stopped are the operator's stops by
// shape name, asked the shapes whose second run was asked for outside the price rule, prepared
// prepare's records of the prepared copies, derived derive's records of its moves of a prepared
// copy onto another disk type, and plans campaign-plan's outputs for the dumps.
func summarizeShapes(args shapeRunArgs, aloneExtras []string, stopped map[string]string, asked, prepared, derived, plans []string) (shapesSummary, error) {
	// The late lists are arrays even when empty, so campaign-plan -previous tells a report with no
	// route from a file that is no report.
	sum := shapesSummary{Rule: shapesRule, NextDump: []shapeNextDumpRun{}, NextDumpRoutes: []shapeNextDumpRoute{},
		CopiesLate: []shapeCopyLate{}, WindowsLate: []shapeWindowLate{}}
	var extras shapePrice
	for _, file := range aloneExtras {
		p, _, err := readStepFile[shapePrice](file, "neighbour instance's price", "a shape-price output", false)
		if err != nil {
			return sum, err
		}
		if p.MonthlyUSD.Regional.Total <= 0 || p.MonthlyUSD.Zonal.Total <= 0 {
			return sum, fmt.Errorf("-alone-extra %s holds no regional and zonal monthly total", file)
		}
		extras.MonthlyUSD.Regional.Total += p.MonthlyUSD.Regional.Total
		extras.MonthlyUSD.Zonal.Total += p.MonthlyUSD.Zonal.Total
	}
	var preps []shapePrepared
	for _, file := range prepared {
		p, _, err := readStepFile[shapePrepared](file, "prepare record", "a prepare record", false)
		if err != nil {
			return sum, fmt.Errorf("-prepared %s: %w", file, err)
		}
		if p.Snapshot.IsZero() || p.Instance.Name == "" || p.FrozenAt.IsZero() {
			return sum, fmt.Errorf("-prepared %s needs snapshot, instance.name and frozen_at, prepare's record of its copy", file)
		}
		preps = append(preps, p)
	}
	var derives []shapeDerive
	for _, file := range derived {
		d, _, err := readStepFile[shapeDerive](file, "derive record", "a derive record", false)
		if err != nil {
			return sum, fmt.Errorf("-derived %s: %w", file, err)
		}
		if d.DumpSnapshot.IsZero() || d.FinishedAt.IsZero() || d.DiskType == "" || len(d.Shapes) == 0 {
			return sum, fmt.Errorf("-derived %s needs dump_snapshot, finished_at, disk_type and shapes, derive's record of its move", file)
		}
		derives = append(derives, d)
	}
	var planned []campaignPlan
	for _, file := range plans {
		p, _, err := readStepFile[campaignPlan](file, "plan", "a campaign-plan output", false)
		if err != nil {
			return sum, fmt.Errorf("-plan %s: %w", file, err)
		}
		if p.DumpSnapshot.IsZero() {
			return sum, fmt.Errorf("-plan %s names no dump_snapshot: give campaign-plan's output", file)
		}
		planned = append(planned, p)
	}
	judged := make([]judgedRun, 0, len(args))
	for _, arg := range args {
		run, price, err := judgeShapeRun(arg)
		if err != nil {
			return sum, err
		}
		if run.Void || run.Late {
			if run.StillCold, err = readStillCold(arg.Dir); err != nil {
				return sum, fmt.Errorf("shape %s, run %s: %w", arg.Name, arg.Dir, err)
			}
		}
		judged = append(judged, judgedRun{arg: arg, run: run, price: price})
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	// A planned run whose replay did not fit and that has no run directory was late for want of a
	// place: it goes to the next dump and counts against no shape.
	var unplaced []owedRun
	var plannedDumps []time.Time
	for _, p := range planned {
		plannedDumps = append(plannedDumps, p.DumpSnapshot)
		for _, w := range p.Waves {
			for _, r := range w.Runs {
				if r.ReplayFits || slices.ContainsFunc(judged, func(j judgedRun) bool {
					return j.arg.Name == r.Name && j.run.Record.Wave == w.Wave && j.run.Record.DumpSnapshot.Equal(p.DumpSnapshot)
				}) {
					continue
				}
				unplaced = append(unplaced, owedRun{shape: r.Name, kind: r.Kind, dump: p.DumpSnapshot,
					reason: fmt.Sprintf("goes to the next dump: late for want of a place: its replay, planned in wave %d for %s, would start past the snapshot plus 24 hours", w.Wave, stamp(r.ReplayStart))})
			}
		}
	}
	rule := ruleLateRuns(judged, preps, derives, plannedDumps)
	index := map[string]int{}
	for _, j := range judged {
		arg, run, price := j.arg, j.run, j.price
		if run.Record.Kind == shapeKindControl {
			sum.Controls = append(sum.Controls, shapeControl{Name: arg.Name, Dir: arg.Dir, Record: run.Record, Late: run.Late, LateRule: run.LateRule, StillCold: run.StillCold})
			continue
		}
		i, seen := index[arg.Name]
		if !seen {
			i = len(sum.Shapes)
			index[arg.Name] = i
			s := shapeResult{Name: arg.Name, Case: arg.Case, Tier: run.Instance.Tier,
				PriceRegionalUSD: price.MonthlyUSD.Regional.Total, PriceZonalUSD: price.MonthlyUSD.Zonal.Total}
			if arg.Case == shapeAlone {
				if len(aloneExtras) == 0 {
					return sum, fmt.Errorf("shape %s runs alone, so its price holds the instances its neighbours would take: give each as -alone-extra", arg.Name)
				}
				s.ExtrasRegionalUSD, s.ExtrasZonalUSD = extras.MonthlyUSD.Regional.Total, extras.MonthlyUSD.Zonal.Total
				s.PriceRegionalUSD += s.ExtrasRegionalUSD
				s.PriceZonalUSD += s.ExtrasZonalUSD
			}
			sum.Shapes = append(sum.Shapes, s)
		}
		s := &sum.Shapes[i]
		if run.Instance.Tier != s.Tier {
			return sum, fmt.Errorf("shape %s: run %s ran on tier %q, its first run on %q: one shape's runs share a tier", arg.Name, arg.Dir, run.Instance.Tier, s.Tier)
		}
		s.Runs = append(s.Runs, run)
		switch {
		case run.Late, run.NextDump, run.Void:
		case run.Passes:
			s.CountedPasses++
		default:
			s.CountedFails++
		}
	}
	for name := range stopped {
		if _, ok := index[name]; !ok {
			return sum, fmt.Errorf("-stopped names %s, which no -run gives", name)
		}
	}
	for _, name := range asked {
		if _, ok := index[name]; !ok {
			return sum, fmt.Errorf("-second-run names %s, which no -run gives", name)
		}
	}
	for i := range sum.Shapes {
		s := &sum.Shapes[i]
		s.Stopped = cmp.Or(stopped[s.Name], rule.stops[s.Name], voidStop(s.Runs))
		s.Out = s.CountedFails > 0 || s.Stopped != ""
		s.Eligible = !s.Out && s.CountedPasses >= shapePassingRuns
	}
	sum.CopiesLate, sum.WindowsLate = append(sum.CopiesLate, rule.copies...), append(sum.WindowsLate, rule.windows...)
	if len(rule.campaign) > 0 {
		why := strings.Join(rule.campaign, "; ")
		sum.CampaignStopped = &why
	}
	// A run that goes to the next dump is owed until a run of its shape and kind on a later dump, or
	// a planned one with no place there, took its place; a stopped shape is owed none.
	var candidates []owedRun
	for _, i := range rule.moved {
		j := judged[i]
		candidates = append(candidates, owedRun{shape: j.arg.Name, kind: j.run.Record.Kind, dir: j.arg.Dir, dump: j.run.Record.DumpSnapshot, reason: j.run.LateRule})
	}
	candidates = append(candidates, unplaced...)
	owed := map[string]bool{}
	for _, c := range candidates {
		control := c.kind == shapeKindControl
		if i, ok := index[c.shape]; ok && !control && sum.Shapes[i].Stopped != "" {
			continue
		}
		takes := func(shape string, kind shapeRunKind, dump time.Time) bool {
			return shape == c.shape && (kind == c.kind || kind == "" || c.kind == "") && dump.After(c.dump)
		}
		if slices.ContainsFunc(judged, func(o judgedRun) bool { return takes(o.arg.Name, o.run.Record.Kind, o.run.Record.DumpSnapshot) }) ||
			slices.ContainsFunc(unplaced, func(o owedRun) bool { return takes(o.shape, o.kind, o.dump) }) {
			continue
		}
		sum.NextDump = append(sum.NextDump, shapeNextDumpRun{Shape: c.shape, Kind: c.kind, Dir: c.dir, DumpSnapshot: c.dump,
			WaitingSince: waitingSince(c, candidates, judged), Reason: c.reason})
		owed[c.shape] = owed[c.shape] || !control
	}
	// A derive's shape is routed onto its disk type where the move finished too late or the shape's
	// run on that dump was late, until a run of the shape on a later dump took its place; a stopped
	// shape is routed nowhere.
	for _, d := range derives {
		for _, name := range d.Shapes {
			why := ""
			switch {
			case d.late():
				why = fmt.Sprintf("the move of its copy onto %s finished at %s, past the dump's snapshot %s plus 24 hours, too late for a clone of it to start a replay",
					d.DiskType, stamp(d.FinishedAt), stamp(d.DumpSnapshot))
			case slices.ContainsFunc(judged, func(o judgedRun) bool {
				return o.arg.Name == name && o.run.Late && o.run.Record.DumpSnapshot.Equal(d.DumpSnapshot)
			}):
				why = fmt.Sprintf("its run on its copy moved onto %s was late on dump %s", d.DiskType, stamp(d.DumpSnapshot))
			default:
				continue
			}
			if i, ok := index[name]; ok && sum.Shapes[i].Stopped != "" {
				continue
			}
			if slices.ContainsFunc(judged, func(o judgedRun) bool {
				return o.arg.Name == name && o.run.Record.DumpSnapshot.After(d.DumpSnapshot)
			}) || slices.ContainsFunc(sum.NextDumpRoutes, func(r shapeNextDumpRoute) bool { return r.Shape == name && r.DiskType == d.DiskType }) {
				continue
			}
			sum.NextDumpRoutes = append(sum.NextDumpRoutes, shapeNextDumpRoute{Shape: name, Route: shapeRouteRestore, DiskType: d.DiskType,
				Reason: why + ", so the next dump restores straight onto " + d.DiskType})
			owed[name] = true
		}
	}
	slices.SortStableFunc(sum.Shapes, compareShapePrice)
	if sum.CampaignStopped != nil {
		return sum, nil
	}
	var cheapestEligible *shapeResult
	if i := slices.IndexFunc(sum.Shapes, func(s shapeResult) bool { return s.Eligible }); i >= 0 {
		cheapestEligible = &sum.Shapes[i]
	}
	// A shape with no counted run always runs again, on the next dump where that dump owes it a run.
	// A second run goes only to a shape that costs no more than the cheapest eligible one, and that
	// one is named once none of those remains.
	for i := range sum.Shapes {
		s := &sum.Shapes[i]
		if s.Out || s.Eligible {
			continue
		}
		costsNoMore := cheapestEligible == nil || s.PriceRegionalUSD <= cheapestEligible.PriceRegionalUSD
		if costsNoMore {
			sum.Waiting = append(sum.Waiting, s.Name)
		}
		switch {
		case owed[s.Name]:
		case s.CountedPasses == 0:
			sum.Rerun = append(sum.Rerun, s.Name)
		case costsNoMore:
			sum.SecondRuns = append(sum.SecondRuns, s.Name)
		}
	}
	for _, s := range sum.Shapes {
		if slices.Contains(asked, s.Name) && !s.Out {
			sum.SecondRunAsked = append(sum.SecondRunAsked, s.Name)
		}
	}
	switch {
	case cheapestEligible != nil && len(sum.Waiting) == 0:
		sum.Named = &cheapestEligible.Name
	case cheapestEligible != nil || len(sum.Waiting) > 0:
	case !slices.ContainsFunc(sum.Shapes, func(s shapeResult) bool { return s.CountedFails == 0 }):
		sum.LadderNext = true
	default:
		for _, s := range sum.Shapes {
			if s.CountedFails == 0 {
				sum.StoppedOut = append(sum.StoppedOut, s.Name)
			}
		}
	}
	return sum, nil
}

// voidStop is why a shape's void runs stop it, or "": a second run void for a server's CPU (the
// first reruns on a larger fleet), or two runs in a row void for reasons other than a server's CPU.
// A late run replayed nothing and a run that goes to the next dump is run again there, so each is
// passed over.
func voidStop(runs []shapeRun) string {
	serverCPU := 0
	var prev shapeRun
	for _, r := range runs {
		if r.Late || r.NextDump {
			continue
		}
		switch {
		case !r.Void:
		case r.VoidClass == voidServerCPU:
			if serverCPU++; serverCPU == 2 {
				return "a second run was void for a Dispatch server's CPU, after its rerun on a larger fleet"
			}
		case prev.Void && prev.VoidClass != voidServerCPU:
			return fmt.Sprintf("two runs in a row were void, for %s and then %s", prev.VoidClass, r.VoidClass)
		}
		prev = r
	}
	return ""
}

// judgedRun is one -run and what judgeShapeRun read of it.
type judgedRun struct {
	arg   shapeRunArg
	run   shapeRun
	price shapePrice
}

// owedRun is a run the next dump may owe: one that goes there, with its directory, or a planned run
// that had no place, with none.
type owedRun struct {
	shape  string
	kind   shapeRunKind
	dir    string
	dump   time.Time
	reason string
}

// waitingSince is the dump c has waited since: the earliest of the owed runs of its shape and kind
// before it with no run of theirs between them that stayed on its dump.
func waitingSince(c owedRun, owed []owedRun, judged []judgedRun) time.Time {
	same := func(shape string, kind shapeRunKind) bool {
		return shape == c.shape && (kind == c.kind || kind == "" || c.kind == "")
	}
	var earlier []owedRun
	for _, o := range owed {
		if same(o.shape, o.kind) && o.dump.Before(c.dump) {
			earlier = append(earlier, o)
		}
	}
	slices.SortFunc(earlier, func(a, b owedRun) int { return b.dump.Compare(a.dump) })
	since := c.dump
	for _, e := range earlier {
		if !e.dump.Before(since) {
			continue
		}
		if slices.ContainsFunc(judged, func(j judgedRun) bool {
			at := j.run.Record.DumpSnapshot
			return same(j.arg.Name, j.run.Record.Kind) && !j.run.NextDump && at.After(e.dump) && !at.After(since)
		}) {
			break
		}
		since = e.dump
	}
	return since
}

// shapePrewarmMessages are the msg of the prewarm's lines prewarm-rate reads.
var shapePrewarmMessages = []string{prewarmStartMessage, prewarmDoneMessage, prewarmSessionMessage}

// readStillCold is what a void or late run in dir posts: graphs-warm.json's large graphs not
// walkable, and the lines of prewarm-log.txt that hold a msg prewarm-rate reads, as written.
func readStillCold(dir string) (*shapeStillCold, error) {
	cold := &shapeStillCold{Graphs: []shapeColdGraph{}, PassLines: []string{}}
	warm, _, err := readStepFile[shapeGraphsWarm](filepath.Join(dir, shapeGraphsWarmFile), "graphs", "a graph-walkable output", true)
	if err != nil {
		return nil, err
	}
	for _, g := range warm.Graphs {
		if g.Large && !g.Walkable {
			cold.Graphs = append(cold.Graphs, shapeColdGraph{Graph: g.Graph, Why: g.Why})
		}
	}
	f, err := os.Open(filepath.Join(dir, shapePrewarmLogFile))
	if errors.Is(err, os.ErrNotExist) {
		cold.LogAbsent = true
		return cold, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := sc.Text()
		if slices.ContainsFunc(shapePrewarmMessages, func(m string) bool { return strings.Contains(line, m) }) {
			cold.PassLines = append(cold.PassLines, line)
		}
	}
	return cold, sc.Err()
}

// lateRuling is what the campaign's late-run rule makes of the runs: each shape it stops, with why;
// the runs that go to the next dump, as indexes into the runs; the late copies and windows; and why
// the campaign stops, empty where it does not.
type lateRuling struct {
	stops    map[string]string
	moved    []int
	copies   []shapeCopyLate
	windows  []shapeWindowLate
	campaign []string
}

// ruleLateRuns applies the campaign's late-run rule and sets each run's NextDump and LateRule. The
// dumps are ordered by snapshot, the campaign's first the earliest that a run, a prepared copy, a
// derive or a plan (planned) names. A late copy (prepared) or move (derives) whose runs are all one
// shape's counts against that shape on its dump. A dump's window is late when a copy prepared from
// it that serves more than one shape, or none a run names, was frozen and counted past its 24
// hours, or when every run of its first wave that waits for a prewarm (every kind but a control,
// which runs the base's build) is late, counting only the shapes that were not counted late on
// the dump before, with at least one such run: the campaign stops where that dump is the
// campaign's first or the dump before was window-late too, and otherwise every run of the dump
// goes to the next dump. Every other late run goes to the next dump and counts against its shape.
// A shape counted late on two dumps in a row stops.
func ruleLateRuns(runs []judgedRun, prepared []shapePrepared, derives []shapeDerive, planned []time.Time) lateRuling {
	rule := lateRuling{stops: map[string]string{}}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	var dumps []time.Time
	addDump := func(t time.Time) {
		if !slices.ContainsFunc(dumps, t.Equal) {
			dumps = append(dumps, t)
		}
	}
	for _, j := range runs {
		addDump(j.run.Record.DumpSnapshot)
	}
	for _, p := range prepared {
		addDump(p.Snapshot)
	}
	for _, d := range derives {
		addDump(d.DumpSnapshot)
	}
	for _, t := range planned {
		addDump(t)
	}
	slices.SortFunc(dumps, time.Time.Compare)
	shapesOf := func(copyName string, dump time.Time) []string {
		var shapes []string
		for _, j := range runs {
			if rec := j.run.Record; rec.Copy == copyName && rec.Kind != shapeKindControl && rec.DumpSnapshot.Equal(dump) && !slices.Contains(shapes, j.arg.Name) {
				shapes = append(shapes, j.arg.Name)
			}
		}
		return shapes
	}
	// counted[d] holds, by shape, why its lateness on dumps[d] counts against it.
	counted := make([]map[string]string, len(dumps))
	windowWhy := make([]string, len(dumps))
	outcome := make([]string, len(dumps))
	for d, dump := range dumps {
		counted[d] = map[string]string{}
		for _, p := range prepared {
			if !p.late() || !p.Snapshot.Equal(dump) {
				continue
			}
			rule.copies = append(rule.copies, shapeCopyLate{Copy: p.Instance.Name, DumpSnapshot: p.Snapshot, FrozenAt: p.FrozenAt})
			late := fmt.Sprintf("copy %s was frozen and counted at %s, past the snapshot plus 24 hours", p.Instance.Name, stamp(p.FrozenAt))
			if shapes := shapesOf(p.Instance.Name, dump); len(shapes) == 1 {
				counted[d][shapes[0]] = cmp.Or(counted[d][shapes[0]], late+", and it serves this shape alone")
			} else {
				windowWhy[d] = cmp.Or(windowWhy[d], late)
			}
		}
		for _, m := range derives {
			if m.late() && m.DumpSnapshot.Equal(dump) && len(m.Shapes) == 1 {
				counted[d][m.Shapes[0]] = cmp.Or(counted[d][m.Shapes[0]], fmt.Sprintf("the move of its copy onto %s, which serves it alone, finished at %s, past the snapshot plus 24 hours",
					m.DiskType, stamp(m.FinishedAt)))
			}
		}
		var waiting []string
		allLate := true
		for _, j := range runs {
			rec := j.run.Record
			if rec.Wave != 1 || rec.Kind == shapeKindControl || !rec.DumpSnapshot.Equal(dump) || (d > 0 && counted[d-1][j.arg.Name] != "") {
				continue
			}
			waiting = append(waiting, j.arg.Name)
			allLate = allLate && j.run.Late
		}
		if len(waiting) > 0 && allLate {
			windowWhy[d] = cmp.Or(windowWhy[d], fmt.Sprintf("every run of its first wave that waits for a prewarm, of a shape not late on the dump before (%s), was late", strings.Join(waiting, ", ")))
		}
		if windowWhy[d] != "" {
			w := shapeWindowLate{DumpSnapshot: dump, Reason: windowWhy[d], Outcome: shapeWindowMoves}
			switch {
			case d == 0:
				w.Outcome = shapeWindowStopsCampaign
				rule.campaign = append(rule.campaign, fmt.Sprintf("the late-run rule's late window: on dump %s, the campaign's first, %s", stamp(dump), windowWhy[d]))
			case windowWhy[d-1] != "":
				w.Outcome = shapeWindowStopsCampaign
				rule.campaign = append(rule.campaign, fmt.Sprintf("the late-run rule's late window: on dump %s %s, and the window of the dump before, %s, was late too", stamp(dump), windowWhy[d], stamp(dumps[d-1])))
			}
			outcome[d] = w.Outcome
			rule.windows = append(rule.windows, w)
			continue
		}
		for _, j := range runs {
			if rec := j.run.Record; j.run.Late && rec.Kind != shapeKindControl && rec.DumpSnapshot.Equal(dump) {
				counted[d][j.arg.Name] = cmp.Or(counted[d][j.arg.Name], "a run of it was late from its own prewarm")
			}
		}
	}
	for i := range runs {
		j := &runs[i]
		d := slices.IndexFunc(dumps, j.run.Record.DumpSnapshot.Equal)
		switch {
		case outcome[d] == shapeWindowStopsCampaign:
			if j.run.Late {
				j.run.LateRule = "stops the campaign: the late-run rule's late window: " + windowWhy[d]
			}
		case outcome[d] == shapeWindowMoves:
			j.run.NextDump, j.run.LateRule = true, "goes to the next dump: the late-run rule's late window: "+windowWhy[d]
			rule.moved = append(rule.moved, i)
		case j.run.Late:
			j.run.NextDump, j.run.LateRule = true, "goes to the next dump: the late-run rule's late run"
			rule.moved = append(rule.moved, i)
		}
	}
	for d := 1; d < len(dumps); d++ {
		for shape, why := range counted[d] {
			if before := counted[d-1][shape]; before != "" {
				rule.stops[shape] = cmp.Or(rule.stops[shape], fmt.Sprintf("the late-run rule's late shape: on dump %s %s, and on the dump before, %s, %s",
					stamp(dumps[d]), why, stamp(dumps[d-1]), before))
			}
		}
	}
	return rule
}

// compareShapePrice orders shapes by regional monthly price, then zonal, then name.
func compareShapePrice(a, b shapeResult) int {
	return cmp.Or(cmp.Compare(a.PriceRegionalUSD, b.PriceRegionalUSD),
		cmp.Compare(a.PriceZonalUSD, b.PriceZonalUSD), cmp.Compare(a.Name, b.Name))
}

// shapesDecision is the summary's outcome in one sentence: the campaign stopped by a late copy,
// the named shape, the next tier, the campaign's stop for want of a shape, or no name yet.
func shapesDecision(sum shapesSummary) string {
	switch {
	case sum.CampaignStopped != nil:
		return "the campaign stopped: " + *sum.CampaignStopped
	case sum.Named != nil:
		return "the named shape is " + *sum.Named
	case sum.LadderNext:
		return "every shape failed a counted run, so the next wave adds the next tier"
	case len(sum.StoppedOut) > 0:
		return "no shape can still be named and " + strings.Join(sum.StoppedOut, ", ") +
			" left only by a stop, so the campaign adds no tier and stops"
	}
	return "no shape is named yet"
}

// nextShapeRuns says which eligible shape waits on others, where none is named yet, and what the
// next wave runs: each second run owed, each asked-for second run and a run again of each shape in
// Rerun; then what the next dump owes; "" where nothing runs next or the campaign stopped.
func nextShapeRuns(sum shapesSummary) string {
	if sum.CampaignStopped != nil {
		return ""
	}
	var next []string
	if i := slices.IndexFunc(sum.Shapes, func(s shapeResult) bool { return s.Eligible }); i >= 0 && sum.Named == nil {
		next = append(next, sum.Shapes[i].Name+" is eligible and is named once "+strings.Join(sum.Waiting, ", ")+", none costing more, is out")
	}
	if len(sum.SecondRuns) > 0 {
		next = append(next, strings.Join(sum.SecondRuns, ", ")+" runs again for its next passing run")
	}
	if len(sum.SecondRunAsked) > 0 {
		next = append(next, strings.Join(sum.SecondRunAsked, ", ")+" runs the second run asked for")
	}
	if len(sum.Rerun) > 0 {
		next = append(next, strings.Join(sum.Rerun, ", ")+" has no counted run yet, so each runs again")
	}
	var owed []string
	for _, n := range sum.NextDump {
		owed = append(owed, fmt.Sprintf("%s's %s run", n.Shape, cmp.Or(string(n.Kind), "planned")))
	}
	if len(owed) > 0 {
		next = append(next, "the next dump owes "+strings.Join(owed, ", "))
	}
	var routes []string
	for _, r := range sum.NextDumpRoutes {
		routes = append(routes, fmt.Sprintf("%s on a %s straight onto %s", r.Shape, r.Route, r.DiskType))
	}
	if len(routes) > 0 {
		next = append(next, "the next dump runs "+strings.Join(routes, ", "))
	}
	return strings.Join(next, "; ")
}

func renderShapesMarkdown(sum shapesSummary) string {
	var b strings.Builder
	b.WriteString("# Candidate shapes at ten times\n\n")
	fmt.Fprintf(&b, "Rule: %s.\n\n", sum.Rule)
	fmt.Fprintf(&b, "**Decision: %s.**\n\n", shapesDecision(sum))
	if next := nextShapeRuns(sum); next != "" {
		fmt.Fprintf(&b, "Next: %s.\n\n", next)
	}
	b.WriteString("| Shape | Case | Tier | Regional $/month | Zonal $/month | Of which neighbour instances (regional) | Counted passes | Counted fails | Void runs | Late runs | Stopped | Eligible |\n")
	b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | --- |\n")
	yes := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	stamp := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }
	for _, s := range sum.Shapes {
		void, late := 0, 0
		for _, r := range s.Runs {
			switch {
			case r.Late:
				late++
			case r.Void:
				void++
			}
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %.0f | %.0f | %.0f | %d | %d | %d | %d | %s | %s |\n", s.Name, s.Case, s.Tier, s.PriceRegionalUSD,
			s.PriceZonalUSD, s.ExtrasRegionalUSD, s.CountedPasses, s.CountedFails, void, late, s.Stopped, yes(s.Eligible))
	}
	b.WriteString("\n## Late runs\n\n")
	if sum.CampaignStopped != nil {
		fmt.Fprintf(&b, "**Campaign stopped:** %s.\n\n", *sum.CampaignStopped)
	}
	b.WriteString("| Late window's dump | Why | Outcome |\n| --- | --- | --- |\n")
	for _, w := range sum.WindowsLate {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", stamp(w.DumpSnapshot), w.Reason, w.Outcome)
	}
	b.WriteString("\n| Late copy | Dump | Frozen and counted at |\n| --- | --- | --- |\n")
	for _, c := range sum.CopiesLate {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", c.Copy, stamp(c.DumpSnapshot), stamp(c.FrozenAt))
	}
	b.WriteString("\nThe next dump owes:\n\n| Shape | Kind | Owed on dump | Waiting since | Run | Why |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, n := range sum.NextDump {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", n.Shape, n.Kind, stamp(n.DumpSnapshot), stamp(n.WaitingSince), cmp.Or(n.Dir, "none: planned, no place"), n.Reason)
	}
	b.WriteString("\nThe next dump's routes:\n\n| Shape | Route | Disk type | Why |\n| --- | --- | --- | --- |\n")
	for _, r := range sum.NextDumpRoutes {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.Shape, r.Route, r.DiskType, r.Reason)
	}
	b.WriteString("\n## Runs\n\n| Shape | Run | Copy | Dump | Wave | Kind | Edition | Disk | Data cache | Late | Void | CPU | Search | Passes | Why |\n")
	b.WriteString("| --- | --- | --- | --- | ---: | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			why := strings.Join(append(slices.Clone(r.VoidReasons), r.Reasons...), "; ")
			if r.LateRule != "" {
				why = r.LateRule
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s | %s | %s %s GB | %s | %s | %s | %s | %s | %s | %s |\n", s.Name, r.Dir, r.Record.Copy,
				stamp(r.Record.DumpSnapshot), r.Record.Wave, r.Record.Kind, r.Instance.Edition, r.Instance.DataDiskType, r.Instance.DataDiskSizeGb,
				yes(r.Instance.DataCacheEnabled), yes(r.Late), yes(r.Void), yes(r.CPU), yes(r.Search), yes(r.Passes), why)
		}
	}
	if len(sum.Controls) > 0 {
		b.WriteString("\n## Controls\n\nA control runs the base's build and counts in no shape.\n\n| Control | Run | Copy | Dump | Wave | Late | Why |\n")
		b.WriteString("| --- | --- | --- | --- | ---: | --- | --- |\n")
		for _, c := range sum.Controls {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %d | %s | %s |\n", c.Name, c.Dir, c.Record.Copy, stamp(c.Record.DumpSnapshot), c.Record.Wave, yes(c.Late), c.LateRule)
		}
	}
	b.WriteString("\n## Graphs still cold and prewarm lines of each void or late run\n")
	post := func(name, dir string, cold *shapeStillCold) {
		if cold == nil {
			return
		}
		fmt.Fprintf(&b, "\n### %s, %s\n\n", name, dir)
		for _, g := range cold.Graphs {
			fmt.Fprintf(&b, "- %s still cold: %s\n", g.Graph, cmp.Or(g.Why, "no reason given"))
		}
		if len(cold.Graphs) == 0 {
			b.WriteString("- no large graph still cold\n")
		}
		if cold.LogAbsent {
			fmt.Fprintf(&b, "\n%s is absent.\n", shapePrewarmLogFile)
			return
		}
		fmt.Fprintf(&b, "\n%s's prewarm lines:\n\n```\n%s\n```\n", shapePrewarmLogFile, strings.Join(cold.PassLines, "\n"))
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			post(s.Name, r.Dir, r.StillCold)
		}
	}
	for _, c := range sum.Controls {
		post(c.Name, c.Dir, c.StillCold)
	}
	num := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprintf("%.4g", *v)
	}
	b.WriteString("\n## Lines\n\n| Shape | Run | Line | Value | Limit | State |\n| --- | --- | --- | ---: | ---: | --- |\n")
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, l := range r.Lines {
				fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", s.Name, r.Dir, l.ID, num(l.Value), num(l.Limit), l.State)
			}
		}
	}
	b.WriteString("\n## Readings\n\n| Shape | Run | Reading | Value |\n| --- | --- | --- | ---: |\n")
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			for _, id := range shapeReadingIDs {
				if v, ok := r.Readings[id]; ok {
					fmt.Fprintf(&b, "| %s | %s | %s | %.4g |\n", s.Name, r.Dir, id, v)
				}
			}
		}
	}
	return b.String()
}

func runShapesReport(args []string) error {
	fs := newCommandFlagSet("shapes-report", "-out <dir> -run NAME:shared|alone:DIR [-run ...] [-alone-extra <price.json> ...] [-stopped NAME=REASON ...] [-second-run NAME ...] [-prepared <prepare.json> ...] [-derived <derive.json> ...] [-plan <plan.json> ...]",
		`Names the candidate Cloud SQL shape production should take, from each judged run of each shape.
A run's directory holds cluster.sh shape's run.json (dump_snapshot, copy, wave, kind: first, second,
control, rerun or ladder, and replay_start), the judge's report.json, the scratch instance's
instance.json (the scratch tool's instance line), shape-price's price.json, graph-walkable's
graphs-warm.json, the prewarm's prewarm-log.txt and, for a shared shape, the neighbour load's
neighbour.json; a run without a run.json, or with another kind, is refused, naming it. A run is
void, and counts for nothing, when its graphs-warm.json says the wait gave up (a graph above the
bound not walkable, so nothing was replayed and it holds no report.json), when a void.* line does
not pass or the report holds none, or when a gated run.* or load.* line does not pass (it is no run
at ten times) and none of its CPU and search lines fails; a short run that already misses one of
those limits fails. A counted run passes when both database CPU lines pass, every gated search
line passes (the search family's lines and the route lines of search routes) and its case holds: a
shared shape's run recorded its neighbour load and a shape alone's recorded none. An unmeasured
line never passes. A shape alone is priced with the instances its neighbours would then take
(-alone-extra). A control run (kind control, the base's build) counts in no shape; only the
late-run rule reads it. Each void or late run posts (still_cold) graphs-warm.json's large graphs
not walkable, with why, and the lines of its prewarm-log.txt that prewarm-rate reads, as written,
or says the file is absent.
A late run (graphs-warm.json's gave_up "late": the replay would have started after the dump turned
24 hours old) replayed nothing and counts for nothing. The late-run rule orders the dumps by
snapshot, the campaign's first the earliest that a run, a -prepared copy, a -derived move or a
-plan names:
  - a late copy (-prepared, frozen and counted past the snapshot plus 24 hours) or move (-derived,
    finished past it) whose runs are all one shape's counts against that shape on its dump;
  - a dump's window is late when a copy prepared from it that serves more than one shape, or none
    that a run names, was frozen and counted past the snapshot plus 24 hours, or when every run of
    its first wave (wave 1) that waits for a prewarm (every kind but a control), of a shape not
    counted late on the dump before, is late, with at least one such run; then the campaign stops
    (campaign_stopped) on the campaign's first dump or where the dump before was window-late too,
    and otherwise every run of the dump goes to the next dump, counts for nothing and counts
    against no shape;
  - a planned run (-plan, campaign-plan's output for a dump) whose replay_fits is false and that
    has no run directory of its shape, dump and wave was late for want of a place: it goes to the
    next dump and counts against no shape;
  - every other late run goes to the next dump and counts against its shape;
  - a shape counted late on two dumps in a row stops.
A run that goes to the next dump is owed (next_dump, with the dump it has waited since) until a
run of its shape and kind, or a planned one with no place, is given on a later dump. Each shape of
a -derived move gets next_dump_routes' restore straight onto the move's disk type on the next dump
where the move finished past the snapshot plus 24 hours, or where the shape's run on that dump was
late.
A shape is out with a failing counted run, or when it is stopped: by -stopped, by the late-run
rule, by a second run void for a Dispatch server's CPU (the first reruns on a larger fleet), or by
two runs in a row void for reasons other than a server's CPU, a late run or one that goes to the
next dump between them passed over. A shape is eligible when it is not out and has two passing
counted runs. A shape not out with no counted run always runs again, on the next dump where the
next dump owes it a run. A second run goes only to a shape with one passing run that costs no
more than every eligible shape, or to a shape -second-run names. The named shape is the cheapest
eligible one by regional monthly price, once no shape that costs no more can still be named. Where
nothing is named and no shape can still be, the next wave adds the next tier only when every shape
failed a counted run; where a stop took a shape out instead, the campaign adds no tier and stops.
A campaign the late-run rule stopped names nothing. Writes shapes.json (beside the shapes:
controls, next_dump, next_dump_routes, copies_late, windows_late and campaign_stopped) and
SHAPES.md, and exits 0 when a shape is named and 1 when none is.`)
	out := fs.String("out", "", "the directory shapes.json and SHAPES.md are written to (required)")
	var runs shapeRunArgs
	fs.Var(&runs, "run", "one judged run of a shape as NAME:shared|alone:DIR, repeated for each run in the order they ran; a shape's runs share its NAME and case (at least one)")
	var extras repeatedValues
	fs.Var(&extras, "alone-extra", "shape-price's output for one instance the neighbour databases would take were Dispatch alone, repeated for each; required with a shape alone, added to its price")
	stopped := shapeStops{}
	fs.Var(stopped, "stopped", "a shape that runs no more, as NAME=REASON (for example a copy that was ready too late for its first run), repeated for each")
	var asked repeatedValues
	fs.Var(&asked, "second-run", "a shape whose second run was asked for outside the price rule, which it gets at any price, repeated for each")
	var prepared repeatedValues
	fs.Var(&prepared, "prepared", "cluster.sh prepare's prepare.json for one prepared copy, of which it reads snapshot, instance.name and frozen_at, repeated for each")
	var derived repeatedValues
	fs.Var(&derived, "derived", "cluster.sh derive's record of one move of a prepared copy onto another disk type, {dump_snapshot, finished_at, disk_type, shapes}, repeated for each")
	var plans repeatedValues
	fs.Var(&plans, "plan", "campaign-plan's output for one dump, whose runs with replay_fits false and no run directory were late for want of a place, repeated for each")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *out == "":
		return errors.New("-out is required: the directory shapes.json and SHAPES.md are written to")
	case len(runs) == 0:
		return errors.New("-run is required: give each judged run as NAME:shared|alone:DIR")
	}
	sum, err := summarizeShapes(runs, extras, stopped, asked, prepared, derived, plans)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if err := writeIndentedJSON(filepath.Join(*out, shapesReportFile), sum); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, shapesReportMarkdownFile), []byte(renderShapesMarkdown(sum)), 0o644); err != nil {
		return err
	}
	if sum.Named == nil {
		why := shapesDecision(sum)
		if next := nextShapeRuns(sum); next != "" {
			why += "; " + next
		}
		return exitStatusError{status: 1, err: fmt.Errorf("%s (see %s)", why, filepath.Join(*out, shapesReportMarkdownFile))}
	}
	newLogger("shapes-report").Printf("the named shape is %s; wrote %s", *sum.Named, filepath.Join(*out, shapesReportFile))
	return nil
}

// repeatedValues is a flag given once for each value.
type repeatedValues []string

func (r *repeatedValues) String() string { return strings.Join(*r, ",") }

func (r *repeatedValues) Set(v string) error {
	if v == "" {
		return errors.New("the value is empty")
	}
	*r = append(*r, v)
	return nil
}

// shapeStops are -stopped's shapes and their reasons.
type shapeStops map[string]string

func (s shapeStops) String() string {
	var parts []string
	for name, reason := range s {
		parts = append(parts, name+"="+reason)
	}
	slices.Sort(parts)
	return strings.Join(parts, ",")
}

func (s shapeStops) Set(v string) error {
	name, reason, ok := strings.Cut(v, "=")
	switch {
	case !ok || name == "" || strings.TrimSpace(reason) == "":
		return fmt.Errorf("-stopped %q is not NAME=REASON", v)
	case s[name] != "":
		return fmt.Errorf("-stopped names %s twice", name)
	}
	s[name] = reason
	return nil
}
