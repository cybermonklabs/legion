package manifest

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// Runner is a machine a deep leg runs on: its CPUs, its memory and its job's time limit.
type Runner struct{ CPUs, MemoryGiB, LimitMinutes int }

// HostedRunner is GitHub's hosted arm64 runner, which runs the deep legs.
var HostedRunner = Runner{CPUs: 4, MemoryGiB: 15, LimitMinutes: 360}

const (
	TranspileHeapGiB = 2
	TLCOverheadGiB   = 0.25
	SetupMinutes     = 15
	// ScheduleAnomalyAllowance doubles the measured 9m50s overshoot when the
	// ordering-and-replay leg ran every Git command at zero time (four slots).
	// It protects the hard job limit, not the 80% planning threshold, and is
	// empirical rather than a bound on unseen schedules.
	ScheduleAnomalyAllowance = 2 * (9*time.Minute + 50*time.Second)
)

// NeedsIsolatedTLC reports whether the hosted runner can hold a TLC process and the shared
// transpiler at once. Where it cannot, only one JVM runs at a time during the model.
func (s *Search) NeedsIsolatedTLC() bool {
	return s != nil && gib(cmp.Or(s.Heap, "1G"))+TLCOverheadGiB+TranspileHeapGiB > checkerHeapLimit(HostedRunner)
}

func checkerHeapLimit(r Runner) float64 {
	return float64(r.MemoryGiB - 2) // Reserve one GiB each for the OS and for simulators and Go.
}

// FitResult is the fit rule's reading of one leg on one runner.
type FitResult struct {
	Jobs         int
	WorstMinutes float64
	HeapGiB      float64
	Fits         bool
	Reason       string
}

// The runner's bounds for the commands the manifest does not bound, which Fit reads too; every
// other such command takes checker.Timeout. Each is a wide margin over what its command takes, so
// it stops a stuck command without cutting a slow one short.
const (
	// LeanBuildBound bounds `lake build` of a Lean model's own tree, which builds its dependencies.
	LeanBuildBound = 30 * time.Minute
	// WarmLeanBuildBound bounds `lake build` of a fault's copy of the built tree, whose
	// dependencies are already built.
	WarmLeanBuildBound = 10 * time.Minute
	// GoMetadataBound bounds `go list` of a Go check's package and `go env GOCACHE`, which build
	// nothing; `go test -list` builds the test binary, so it keeps checker.Timeout.
	GoMetadataBound = 2 * time.Minute
	// FaultPatchBound bounds both git apply and its removal summary during fault preparation.
	FaultPatchBound = 5 * time.Second
)

// LiteralGoRun matches a Go run pattern that names its tests, `^Name$` or `^(A|B)$`, which the
// runner runs without listing them first.
var LiteralGoRun = regexp.MustCompile(`^\^(?:(` + Ident + `)|\((` + Ident + `(?:\|` + Ident + `)*)\))\$$`)

// ModelOf reads one model object of the manifest as Models gives it, without the manifest's checks.
func ModelOf(entry []byte) (Model, error) {
	var raw json.RawMessage
	if err := json.Unmarshal(entry, &raw); err != nil {
		return Model{}, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	value, err := decode(d)
	if err != nil {
		return Model{}, err
	}
	if _, ok := value.(object); !ok {
		return Model{}, errors.New("a model entry is a JSON object")
	}
	return Manifest{models: []any{value}}.Models()[0], nil
}

// Fit gives the largest --jobs, from r's CPUs down to 1, at which the leg fits r, or the terms that
// break at each. An empty leg is the whole depth. The time estimate covers same-instant queue
// orders in the command model, with every command taking its full bound and every search missing.
// It does not bound host delays or orders caused by commands finishing before their caps.
func Fit(m Model, depth, leg string, r Runner) FitResult {
	if _, _, err := selected(m, depth, leg); err != nil {
		return FitResult{Reason: err.Error()}
	}
	var breaks []string
	for jobs := r.CPUs; jobs >= 1; jobs-- {
		at := FitAt(m, depth, leg, r, jobs)
		if at.Fits {
			return at
		}
		breaks = append(breaks, at.Reason)
	}
	return FitResult{Reason: fmt.Sprintf("fits a runner of %d CPUs, %d GiB and a %d-minute limit at no --jobs: %s",
		r.CPUs, r.MemoryGiB, r.LimitMinutes, cmp.Or(strings.Join(breaks, "; "), "it has no CPU"))}
}

// FitAt reads the leg on r at --jobs jobs alone: W(J), H(J), and each term that breaks.
func FitAt(m Model, depth, leg string, r Runner, jobs int) FitResult {
	if _, _, err := selected(m, depth, leg); err != nil {
		return FitResult{Jobs: jobs, Reason: err.Error()}
	}
	sp := legSpan(m, depth, leg, jobs, TranspileHeapGiB)
	worst, peak := sp.high.Minutes(), sp.peakHeap
	limit := 0.8 * float64(r.LimitMinutes)
	var terms []string
	if jobs > r.CPUs {
		terms = append(terms, fmt.Sprintf("the CPU term: --jobs %d on %d CPUs", jobs, r.CPUs))
	}
	if worst+SetupMinutes > limit {
		terms = append(terms, fmt.Sprintf("the time term: %s of %s minutes (a worst case of %s and %d of setup)",
			figure(worst+SetupMinutes), figure(limit), figure(worst), SetupMinutes))
	}
	withAllowance := worst + SetupMinutes + ScheduleAnomalyAllowance.Minutes()
	if withAllowance > float64(r.LimitMinutes) {
		terms = append(terms, fmt.Sprintf("the hard time limit: %s of %d minutes including setup and the schedule anomaly allowance",
			figure(withAllowance), r.LimitMinutes))
	}
	if peak > checkerHeapLimit(r) {
		terms = append(terms, fmt.Sprintf("the memory term: %s of %d GiB (a peak heap of %s and 1 for the simulators and Go)",
			figure(peak+1), r.MemoryGiB-1, figure(peak)))
	}
	result := FitResult{Jobs: jobs, WorstMinutes: worst, HeapGiB: peak, Fits: len(terms) == 0}
	if !result.Fits {
		result.Reason = fmt.Sprintf("at --jobs %d, %s", jobs, strings.Join(terms, ", and "))
		if sp.serialReason != "" && (worst+SetupMinutes > limit || withAllowance > float64(r.LimitMinutes)) {
			result.Reason += "; " + sp.serialReason + ", so the estimate is the sum of the command bounds"
		}
	}
	return result
}

// WorstCase is the end of a run of these stages, as `models run --stage` selects them, at --jobs
// jobs, with every checker taking its full bound and every search missing.
func WorstCase(m Model, depth string, stages []string, jobs int) time.Duration {
	var props []Property
	for _, p := range m.Properties {
		if p.ChecksAt(depth) {
			props = append(props, p)
		}
	}
	return spanOf(m, depth, stages, props, jobs, TranspileHeapGiB).high
}

func figure(x float64) string { return strconv.FormatFloat(math.Round(x*100)/100, 'f', -1, 64) }

// fits refuses a model whose deep leg, each leg of depths.deep.legs on its own, fits HostedRunner at
// no --jobs, so a change that grows a leg fails its own pull request.
func (v validator) fits(m object) error {
	model := Manifest{models: []any{m}, root: v.root}.Models()[0]
	legs := model.Depths["deep"].Legs
	if len(legs) == 0 {
		if fit := Fit(model, "deep", "", HostedRunner); !fit.Fits {
			return v.error("depths.deep", fit.Reason)
		}
		return nil
	}
	for i, leg := range legs {
		if fit := Fit(model, "deep", leg.Name, HostedRunner); !fit.Fits {
			return v.error(fmt.Sprintf("depths.deep.legs[%d]", i), fit.Reason)
		}
	}
	return nil
}

// selected gives the stages a leg runs, nil for every stage of the depth, and the properties it
// decides, as the selection package selects them.
func selected(m Model, depth, leg string) ([]string, []Property, error) {
	d, ok := m.Depths[depth]
	if !ok {
		return nil, nil, fmt.Errorf("%s has no depth %s", m.ID, depth)
	}
	var split Leg
	if leg != "" {
		l, ok := d.Leg(leg)
		if !ok {
			return nil, nil, fmt.Errorf("%s has no leg %s at %s", m.ID, leg, depth)
		}
		split = l
	}
	var props []Property
	for _, p := range m.Properties {
		if p.ChecksAt(depth) {
			props = append(props, p)
		}
	}
	m.Properties = props
	return split.Stages, split.Select(m).Properties, nil
}

// legSpan runs the leg's schedule at --jobs jobs in every start order (spanOf), with the run's
// transpile server at transpileHeap GiB.
func legSpan(m Model, depth, leg string, jobs int, transpileHeap float64) span {
	stages, props, _ := selected(m, depth, leg)
	return spanOf(m, depth, stages, props, jobs, transpileHeap)
}

// PeakSlots is the most --jobs slots the leg's schedule holds at once at --jobs jobs, over its
// start orders.
func PeakSlots(m Model, depth, leg string, jobs int) int {
	return legSpan(m, depth, leg, jobs, TranspileHeapGiB).peakSlots
}

// quintLanes are the stages of a Quint run that start together once typecheck ends: test,
// inductive, simulate, exhaustive and go-tests. Which of them asks for its first slots first is a
// race between their goroutines, decided by the scratch trees each copies first.
const quintLanes = 5

// A span is the latest end and largest peaks of heap and slots across the simulated queue orders.
type span struct {
	high         time.Duration
	peakHeap     float64
	peakSlots    int
	serialReason string
}

func spanOf(m Model, depth string, stages []string, props []Property, jobs int, transpileHeap float64) span {
	return spanWithTranspiler(m, depth, stages, props, jobs, transpileHeap, m.Depths[depth].Exhaustive.NeedsIsolatedTLC() && (stages == nil || slices.Contains(stages, "exhaustive")))
}

func spanWithTranspiler(m Model, depth string, stages []string, props []Property, jobs int, transpileHeap float64, isolateJava bool) span {
	s := newSchedule(jobs, transpileHeap)
	s.isolateJava = isolateJava
	s.run(m, depth, stages, props)
	// A family deadline covers commands with different slot weights and their queues.
	// Do not rely on an individual grant order for a deadline that covers several grants.
	hasFamilies := (stages == nil || slices.Contains(stages, "exhaustive")) && runsFamilies(m, depth, props)
	reason := "the leg includes a family deadline shared by several commands"
	if !hasFamilies {
		if result, _, complete := s.plan.longest(s.jobs, orderStateLimit, isolateJava); complete {
			return result
		}
		reason = "the order search did not finish"
	}
	// A truncated search supplies no maximum. The sum of command caps is an upper
	// bound in this model because time advances only while a command is running.
	serial := s.plan.bounds(s.jobs, isolateJava)
	serial.serialReason = reason
	return serial
}

const orderStateLimit = 500_000

// A schedule translates the chosen stages into command chains, worker pools and prerequisites.
// No work is dispatched here: the order search runs this graph without the builder's order.
type schedule struct {
	jobs          int
	plan          orderPlan
	transpileHeap float64
	isolateJava   bool
	transpiles    map[string]int
	latches       map[string]*latch
	finished      map[string][]int
}

type latch struct {
	node int
	open bool
}

func newSchedule(jobs int, transpileHeap float64) *schedule {
	return &schedule{
		jobs: max(1, jobs), transpileHeap: transpileHeap,
		transpiles: map[string]int{}, latches: map[string]*latch{}, finished: map[string][]int{},
	}
}

func (s *schedule) check(n int, bound time.Duration, gib float64, done func()) {
	s.plan.command(s.jobs, n, gib != 0 && s.isolateJava, gib, bound, done)
}

// series adds checks that run one after another, each on one slot.
func (s *schedule) series(bounds []time.Duration, done func()) {
	if len(bounds) == 0 {
		done()
		return
	}
	s.check(1, bounds[0], 0, func() { s.series(bounds[1:], done) })
}

// The first worker to ask for a tree's entry enables its one transpile. Every worker
// waits both for its own prerequisites and that shared command.
func (s *schedule) transpile(key string, bound time.Duration, done func()) {
	p := &s.plan
	id, ok := s.transpiles[key]
	if !ok {
		id = p.newNode(orderNode{kind: orderCommand, used: 1, java: s.isolateJava,
			heap: s.transpileHeap, resident: !s.isolateJava, forTime: bound})
		s.transpiles[key] = id
	}
	ready := p.add(orderNode{})
	p.nodes[id].any = append(p.nodes[id].any, ready)
	p.then([]int{ready, id}, done)
}

func (s *schedule) latch(name string) *latch {
	if l, ok := s.latches[name]; ok {
		return l
	}
	l := &latch{node: s.plan.newNode(orderNode{})}
	for prefix, deps := range s.finished {
		if strings.HasPrefix(name, prefix) {
			l.open = true
			s.plan.nodes[l.node].deps = deps
			break
		}
	}
	s.latches[name] = l
	return l
}

func (s *schedule) open(l *latch) {
	if !l.open {
		l.open = true
		s.plan.nodes[l.node].deps = s.plan.after
	}
}

// A stage's end decides every row it did not publish earlier, including rows
// that another lane first names when it builds its prerequisites later.
func (s *schedule) openAll(prefix string) {
	s.finished[prefix] = s.plan.after
	for name, l := range s.latches {
		if strings.HasPrefix(name, prefix) {
			s.open(l)
		}
	}
}

func (s *schedule) await(ls []*latch, then func()) {
	deps := slices.Clone(s.plan.after)
	for _, l := range ls {
		deps = append(deps, l.node)
	}
	s.plan.then(deps, then)
}

func (s *schedule) countdown(n int, then func()) func() {
	if n == 0 {
		then()
	}
	var deps []int
	return func() {
		deps = append(deps, s.plan.after...)
		if n--; n == 0 {
			s.plan.then(s.plan.join(deps), then)
		}
	}
}

type pool struct {
	plan *orderPlan
	id   int
}

func (p *pool) add(task func(done func())) { p.plan.poolTask(p.id, task) }

func (s *schedule) newPool(workers, tasks int) *pool {
	return s.plan.makePool(width(s.jobs, workers, tasks))
}

// width is the runner's pool width for tasks on --jobs jobs, each wanting workers slots at once
// (runner/fault.go, faultConcurrency).
func width(jobs, workers, tasks int) int { return min(tasks, max(1, jobs/max(1, workers))) }

func (s *schedule) run(m Model, depth string, stages []string, props []Property) {
	d := m.Depths[depth]
	runs := func(stage string) bool { return stages == nil || slices.Contains(stages, stage) }
	if m.Kind == "lean" {
		s.lean(m, depth, d, runs, props)
	} else {
		s.quint(m, depth, d, runs, props)
	}
}

func parseBound(text string) time.Duration {
	d, _ := time.ParseDuration(text) // The manifest validates every bound it holds.
	return d
}

// gib reads a JVM heap size such as 4G.
func gib(size string) float64 {
	n, _ := strconv.ParseFloat(size[:len(size)-1], 64)
	switch strings.ToLower(size[len(size)-1:]) {
	case "m":
		n /= 1 << 10
	case "k":
		n /= 1 << 20
	}
	return n
}

// goChecks are the commands of one Go check, each on a slot of its own for its bound
// (runner/go.go, goInTree): go list, go test -list unless the pattern names the tests, go env
// GOCACHE before a fuzz run, and go test.
func goChecks(test GoTest, fuzz string) []time.Duration {
	bounds := []time.Duration{GoMetadataBound}
	pattern := test.Run
	if fuzz != "" {
		pattern = "^" + test.Fuzz + "$"
	}
	if !LiteralGoRun.MatchString(pattern) {
		bounds = append(bounds, checker.Timeout)
	}
	if fuzz == "" {
		return append(bounds, checker.Timeout)
	}
	return append(bounds, GoMetadataBound, checker.Timeout+parseBound(fuzz))
}

// A patched Go tree applies the patch and asks git for its removal summary before checking it.
func goFaultChecks(test GoTest, build []time.Duration) []time.Duration {
	return append(append([]time.Duration{FaultPatchBound, FaultPatchBound}, build...), goChecks(test, "")...)
}

func searchKindOf(p Property) string {
	if p.Temporal {
		return "temporal"
	}
	return p.Kind
}

// quint schedules a Quint model's run (runner/run.go, quintChecks): typecheck first and alone, then
// test, inductive, simulate, exhaustive with its families, go-tests and the planted faults side by
// side on the one pool.
func (s *schedule) quint(m Model, depth string, d Depth, runs func(string) bool, props []Property) {
	m.Properties = props
	var searched []Property
	for _, p := range props {
		if p.GoTest == "" {
			searched = append(searched, p)
		}
	}
	var stageList []string
	for _, stage := range []string{"typecheck", "test", "inductive", "simulate", "exhaustive", "go-tests"} {
		if runs(stage) {
			stageList = append(stageList, stage)
		}
	}
	simOn := len(searched) != 0 && d.Simulate != nil && runs("simulate")
	tlcOn := len(searched) != 0 && d.Exhaustive != nil && runs("exhaustive")
	var proved []Property
	for _, p := range searched {
		if p.Stage == "inductive" {
			proved = append(proved, p)
		}
	}
	// A run of --stage exhaustive also runs the inductive baseline, the base of its TLC searches.
	indOn := d.Inductive != nil && len(proved) != 0 && (runs("inductive") || runs("exhaustive"))
	goOn := runs("go-tests") && slices.ContainsFunc(props, func(p Property) bool { return p.GoTest != "" })

	simBound := checker.Timeout
	if d.Simulate != nil && d.Simulate.SimulateTimeout != 0 {
		simBound = d.Simulate.SimulateTimeout
	}
	workers, tlcHeap := 1, 1.0
	var tlcBound func(kind, own string) time.Duration
	if d.Exhaustive != nil {
		workers, _ = strconv.Atoi(cmp.Or(d.Exhaustive.Workers.String(), "1"))
		tlcHeap = gib(cmp.Or(d.Exhaustive.Heap, "1G"))
		tlcBound = func(kind, own string) time.Duration {
			return parseBound(cmp.Or(own, d.Exhaustive.Timeouts[kind], DefaultTLCTimeout))
		}
	}
	tlcHeap += TLCOverheadGiB

	simulated, exhausted, goTested := s.latch("stage:simulate"), s.latch("stage:exhaustive"), s.latch("stage:go-tests")
	starts := [quintLanes]func(){
		func() { s.testLane(m, depth, runs) },
		func() {
			if indOn {
				s.inductiveLane(m, d, runs("inductive") && d.Inductive.Faults, proved)
			}
		},
		func() {
			if simOn {
				s.simulateLane(m, d, searched, simBound, simulated)
			} else {
				s.open(simulated)
			}
		},
		func() {
			if tlcOn {
				s.exhaustiveLane(m, d, stageList, searched, simOn, workers, tlcHeap, tlcBound, exhausted)
			} else {
				s.open(exhausted)
			}
			if runs("exhaustive") && runsFamilies(m, depth, props) {
				famWorkers, famHeap := workers, tlcHeap
				if !tlcOn {
					famWorkers, famHeap = 1, 1+TLCOverheadGiB
				}
				s.await([]*latch{exhausted}, func() { s.families(m, famWorkers, famHeap) })
			}
		},
		func() {
			if goOn {
				s.goLane(m, props, goTested)
			} else {
				s.open(goTested)
			}
		},
	}
	lanes := func() {
		for _, start := range starts {
			start()
		}
		faultWorkers := 1
		if tlcOn {
			faultWorkers = workers
		}
		s.faultLane(m, d, runs, faults{
			sim: simOn, tlc: tlcOn, ind: indOn, goTests: goOn, workers: faultWorkers, tlcHeap: tlcHeap,
			simBound: simBound, tlcBound: tlcBound,
		})
	}
	if !runs("typecheck") {
		lanes()
		return
	}
	files := []string{filepath.Clean(m.Quint.Main)}
	for _, main := range []string{stageMain(d.Simulate), stageMain(d.Exhaustive), inductiveMain(d.Inductive), faultsMain(d.Faults)} {
		if file := filepath.Clean(main); main != "" && !slices.Contains(files, file) {
			files = append(files, file)
		}
	}
	bounds := make([]time.Duration, len(files))
	for i := range bounds {
		bounds[i] = checker.Timeout
	}
	s.series(bounds, lanes)
}

func stageMain(b *Search) string {
	if b == nil {
		return ""
	}
	return b.Main
}

func inductiveMain(i *Inductive) string {
	if i == nil {
		return ""
	}
	return i.Main
}

func faultsMain(f *FaultModule) string {
	if f == nil {
		return ""
	}
	return f.Main
}

// testLane runs each test file once on the pool, then each test-stage fault, which reruns its runs
// in every test file: a file that declares none of them runs nothing, so this is the bound.
func (s *schedule) testLane(m Model, depth string, runs func(string) bool) {
	if !runs("test") {
		return
	}
	var files []string
	for _, file := range m.Quint.Tests {
		files = append(files, filepath.Join(m.Dir, file))
	}
	for _, in := range m.Inputs {
		if in.Use == "quint-test" && InputAt(in.Depth, depth) {
			files = append(files, filepath.Clean(in.Path))
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)
	if len(files) == 0 {
		return
	}
	faults := m.TestStageFaults(depth)
	reruns := make([]time.Duration, 1+len(m.Quint.Tests))
	reruns[0] = FaultPatchBound
	for i := 1; i < len(reruns); i++ {
		reruns[i] = checker.Timeout
	}
	tested := s.countdown(len(files), func() {
		p := s.newPool(1, len(faults))
		for range faults {
			p.add(func(done func()) { s.series(reruns, done) })
		}
	})
	p := s.newPool(1, len(files))
	for range files {
		p.add(func(done func()) {
			s.check(1, checker.Timeout, 0, func() {
				done()
				tested()
			})
		})
	}
}

// inductiveLane runs the inductive checks one at a time, each with a server of its own: the
// baseline, then, where rows is set, one row for each fault of an inductive hold in manifest order.
func (s *schedule) inductiveLane(m Model, d Depth, rows bool, proved []Property) {
	bound, serverHeap := parseBound(d.Inductive.Timeout), gib(d.Inductive.Heap)
	var faultRows []time.Duration
	if rows {
		for _, f := range m.Faults {
			if slices.ContainsFunc(proved, func(p Property) bool { return p.Name == f.Violates }) {
				faultRows = append(faultRows, bound)
			}
		}
	}
	verify := func(limit time.Duration, done func()) {
		id := len(s.plan.nodes)
		s.check(1, limit, serverHeap, done)
		s.plan.nodes[id].inductive = true
	}
	var next func(rest []time.Duration)
	next = func(rest []time.Duration) {
		if len(rest) != 0 {
			s.check(1, FaultPatchBound, 0, func() {
				verify(rest[0], func() { next(rest[1:]) })
			})
		}
	}
	verify(bound, func() {
		s.open(s.latch("inductive"))
		next(faultRows)
	})
}

// simulateLane runs the simulate stage's calls on the pool (runner/search_batch.go, baseline): the
// fault module's first, then one for the holds together, one for the witnesses together, and one
// for each other property.
func (s *schedule) simulateLane(m Model, d Depth, searched []Property, bound time.Duration, ended *latch) {
	var calls [][]string
	if d.Faults != nil && slices.ContainsFunc(m.Faults, func(f Fault) bool {
		i := slices.IndexFunc(searched, func(p Property) bool { return p.Name == f.Violates })
		return i >= 0 && SimulatesFault(searched[i], f)
	}) {
		calls = append(calls, nil)
	}
	var holds, witnesses []string
	var singles [][]string
	for _, p := range searched {
		switch {
		case !p.ChecksStage("simulate"):
		case p.Kind == "hold" && !p.Temporal:
			holds = append(holds, p.Name)
		case searchKindOf(p) == "witness":
			witnesses = append(witnesses, p.Name)
		default:
			singles = append(singles, []string{p.Name})
		}
	}
	for _, group := range [][]string{holds, witnesses} {
		if len(group) != 0 {
			calls = append(calls, group)
		}
	}
	calls = append(calls, singles...)
	end := s.countdown(len(calls), func() {
		s.openAll("simulate:")
		s.open(ended)
	})
	p := s.newPool(1, len(calls))
	for _, decides := range calls {
		for _, name := range decides {
			s.latch("simulate:" + name)
		}
		p.add(func(done func()) {
			s.check(1, bound, 0, func() {
				for _, name := range decides {
					s.open(s.latch("simulate:" + name))
				}
				done()
				end()
			})
		})
	}
}

// exhaustiveLane runs the TLC checks on the pool, each after its entry's one transpile: one run for
// the holds together, and one for each other property; a check that a simulated trace in the same
// entry can decide enters once its simulated row is in, and, every search missing, still runs.
func (s *schedule) exhaustiveLane(m Model, d Depth, stageList []string, searched []Property, simOn bool, workers int, tlcHeap float64, bound func(kind, own string) time.Duration, ended *latch) {
	type tlcCheck struct {
		entry, kind, own string
		decides          []string
		after            *latch
	}
	var checks, waiting []tlcCheck
	entry := func(p Property) string {
		e := d.Exhaustive.Entry(m.Quint, "exhaustive", p)
		return "base:" + e.Main + ":" + e.Module
	}
	for _, p := range searched {
		if !p.ChecksStage("exhaustive") || p.Kind != "hold" || p.Temporal {
			continue
		}
		if len(checks) == 0 {
			checks = append(checks, tlcCheck{entry: entry(p), kind: "hold"})
		}
		checks[0].decides = append(checks[0].decides, p.Name)
	}
	for _, p := range searched {
		if !p.ChecksStage("exhaustive") || p.Kind == "hold" && !p.Temporal {
			continue
		}
		c := tlcCheck{entry: entry(p), kind: searchKindOf(p), own: p.Timeout, decides: []string{p.Name}}
		if simOn && p.Stage == "" && p.Kind != "hold" && SimulationBacked(m.Quint, d, stageList, p) {
			c.after = s.latch("simulate:" + p.Name)
			waiting = append(waiting, c)
			continue
		}
		checks = append(checks, c)
	}
	end := s.countdown(len(checks)+len(waiting), func() {
		s.openAll("exhaustive:")
		s.open(ended)
	})
	p := s.newPool(workers, len(checks)+len(waiting))
	task := func(c tlcCheck) func(done func()) {
		for _, name := range c.decides {
			s.latch("exhaustive:" + name)
		}
		return func(done func()) {
			s.transpile(c.entry, bound("transpile", ""), func() {
				s.check(workers, bound(c.kind, c.own), tlcHeap, func() {
					for _, name := range c.decides {
						s.open(s.latch("exhaustive:" + name))
					}
					done()
					end()
				})
			})
		}
	}
	for _, c := range checks {
		p.add(task(c))
	}
	for _, c := range waiting {
		run := task(c)
		s.await([]*latch{c.after}, func() { p.add(run) })
	}
}

func runsFamilies(m Model, depth string, props []Property) bool {
	return depth == "deep" && slices.ContainsFunc(m.Inputs, func(in Input) bool { return in.Family != "" && in.Depth == depth }) &&
		slices.ContainsFunc(props, func(p Property) bool { return p.ChecksStage("exhaustive") && p.Kind == "hold" && !p.Temporal })
}

// families runs each family after the exhaustive checks, one at a time (runner/family.go). One
// bound covers a shard's generator, its transpile and its TLC run, so the run takes it all.
func (s *schedule) families(m Model, workers int, tlcHeap float64) {
	var inputs []Input
	for _, in := range m.Inputs {
		if in.Family != "" {
			inputs = append(inputs, in)
		}
	}
	var next func(rest []Input)
	next = func(rest []Input) {
		if len(rest) == 0 {
			return
		}
		s.transpile("family:"+rest[0].Family, 0, func() {
			s.check(workers, parseBound(rest[0].Timeout), tlcHeap, func() { next(rest[1:]) })
		})
	}
	next(inputs)
}

// goLane runs each selected Go test on the pool, its commands one after another.
func (s *schedule) goLane(m Model, props []Property, ended *latch) {
	var tests []GoTest
	for _, test := range m.GoTests {
		if slices.ContainsFunc(props, func(p Property) bool { return p.GoTest == test.Name }) {
			tests = append(tests, test)
		}
	}
	end := s.countdown(len(tests), func() { s.open(ended) })
	p := s.newPool(1, len(tests))
	for _, test := range tests {
		p.add(func(done func()) {
			s.series(goChecks(test, ""), func() {
				done()
				end()
			})
		})
	}
}

// faults are what the fault lane reads of the other stages: which run, the TLC workers and heap,
// and the search bounds.
type faults struct {
	sim, tlc, ind, goTests bool
	workers                int
	tlcHeap                float64
	simBound               time.Duration
	tlcBound               func(kind, own string) time.Duration
}

// faultLane runs each planted fault once the rows it reads are in, on a pool as wide as --jobs holds
// TLC runs (runner/fault.go): a search fault's simulate search, then its own tree's transpile and
// its TLC search, holding its worker throughout; a Go fault's test once the Go stage ends. With one
// slot, the faults start once both search stages have ended, the Go faults last.
func (s *schedule) faultLane(m Model, d Depth, runs func(string) bool, o faults) {
	type shape struct {
		simulate, exhaustive bool
		tlc                  time.Duration
	}
	type task struct {
		ready []*latch
		run   func(done func())
		shape shape
	}
	var tasks, later []task
	for _, f := range m.Faults {
		i := slices.IndexFunc(m.Properties, func(p Property) bool { return p.Name == f.Violates })
		if i < 0 {
			continue
		}
		p := m.Properties[i]
		if p.GoTest != "" {
			if !o.goTests {
				continue
			}
			test := m.GoTests[slices.IndexFunc(m.GoTests, func(t GoTest) bool { return t.Name == p.GoTest })]
			later = append(later, task{ready: []*latch{s.latch("stage:go-tests")}, run: func(done func()) {
				s.series(goFaultChecks(test, nil), done)
			}})
			continue
		}
		if f.InTest() || d.Faults != nil && o.sim && FaultModuleDecides(p, f) {
			continue
		}
		gate := f.Stage
		if p.Stage != "inductive" {
			gate = cmp.Or(f.Stage, p.Stage)
		}
		if gate != "" && !runs(gate) {
			continue
		}
		simulates, searches := o.sim && SearchesFault(p, f, "simulate"), o.tlc && SearchesFault(p, f, "exhaustive")
		if !simulates && !searches {
			continue
		}
		var ready []*latch
		switch {
		case p.Stage == "inductive":
			if o.ind {
				ready = append(ready, s.latch("inductive"))
			}
		default:
			if o.sim && p.ChecksStage("simulate") {
				ready = append(ready, s.latch("simulate:"+p.Name))
			}
			if o.tlc && p.ChecksStage("exhaustive") {
				ready = append(ready, s.latch("exhaustive:"+p.Name))
			}
		}
		var timeLimit time.Duration
		if searches {
			timeLimit = o.tlcBound("fault", f.Timeout)
		}
		tasks = append(tasks, task{ready: ready, shape: shape{simulates, searches, timeLimit}, run: func(done func()) {
			tlc := func() {
				if !searches {
					done()
					return
				}
				s.transpile("fault:"+f.Name, o.tlcBound("transpile", ""), func() {
					s.check(o.workers, timeLimit, o.tlcHeap, done)
				})
			}
			s.check(1, FaultPatchBound, 0, func() {
				if simulates {
					s.check(1, o.simBound, 0, tlc)
				} else {
					tlc()
				}
			})
		}})
	}
	all := append(tasks, later...)
	if len(all) == 0 {
		return
	}
	p := s.newPool(o.workers, len(all))
	if s.jobs <= 1 {
		s.await([]*latch{s.latch("stage:simulate"), s.latch("stage:exhaustive")}, func() {
			for _, t := range all {
				p.add(func(done func()) { s.await(t.ready, func() { t.run(done) }) })
			}
		})
		return
	}
	// Search faults wait on distinct goroutines, even when they read the same
	// rows. Distinct command chains can therefore enter their worker pool in
	// either order. Identical chains with the same prerequisites publish
	// nothing that another task reads, so they are interchangeable.
	type notification struct {
		ready []*latch
		shape shape
		node  int
	}
	var notifications []notification
	for _, t := range tasks {
		i := slices.IndexFunc(notifications, func(n notification) bool {
			return n.shape == t.shape && slices.Equal(n.ready, t.ready)
		})
		if i < 0 {
			s.await(t.ready, func() {
				notifications = append(notifications, notification{t.ready, t.shape, s.plan.add(orderNode{})})
			})
			i = len(notifications) - 1
		}
		s.plan.then([]int{notifications[i].node}, func() { p.add(t.run) })
	}
	// Go faults share goTested, but it can close part way through a pool scan.
	// Give each fault a separate notification so the search can admit either first.
	for _, t := range later {
		s.await(t.ready, func() {
			gate := s.plan.add(orderNode{})
			s.plan.then([]int{gate}, func() { p.add(t.run) })
		})
	}
}

// lean schedules a Lean model's run (runner/run.go, leanChecks): the build and its axioms, then the
// Go tests on the pool, then the fuzz targets one at a time, then the faults on the pool.
func (s *schedule) lean(m Model, depth string, d Depth, runs func(string) bool, props []Property) {
	goSelected := slices.ContainsFunc(props, func(p Property) bool { return p.GoTest != "" })
	goTests := goSelected && runs("go-tests")
	axioms := runs("axioms") && slices.ContainsFunc(props, func(p Property) bool { return p.Theorem != "" })
	fuzz := ""
	if goSelected && runs("fuzz") {
		fuzz = d.Fuzz
	}
	named := func(test GoTest) bool {
		return slices.ContainsFunc(props, func(p Property) bool { return p.GoTest == test.Name })
	}
	// A Cgo model's Go check first reads go env CGO_ENABLED (runner/tree.go, linkLeanBuild).
	leanGoChecks := func(test GoTest, fuzz string) []time.Duration {
		if m.Lean.Cgo {
			return append([]time.Duration{checker.Timeout}, goChecks(test, fuzz)...)
		}
		return goChecks(test, fuzz)
	}
	var fuzzed []GoTest
	for _, test := range m.GoTests {
		if test.Fuzz != "" && fuzz != "" && named(test) {
			fuzzed = append(fuzzed, test)
		}
	}
	built := runs("build") || axioms || goTests || len(fuzzed) != 0
	var build []time.Duration
	if built {
		build = append(build, LeanBuildBound)
		if axioms {
			build = append(build, checker.Timeout)
		}
	}
	var faultChecks [][]time.Duration
	for _, f := range m.Faults {
		i := slices.IndexFunc(props, func(p Property) bool { return p.Name == f.Violates })
		switch {
		case i < 0:
		case props[i].Theorem != "" && axioms:
			faultChecks = append(faultChecks, []time.Duration{FaultPatchBound, WarmLeanBuildBound, checker.Timeout})
		case props[i].GoTest != "" && goTests:
			var checks []time.Duration
			if built && patchTouches(m, f.Patch, depth) {
				checks = append(checks, FaultPatchBound, WarmLeanBuildBound)
			}
			if m.Lean.Cgo {
				checks = append(checks, checker.Timeout)
			}
			test := m.GoTests[slices.IndexFunc(m.GoTests, func(t GoTest) bool { return t.Name == props[i].GoTest })]
			faultChecks = append(faultChecks, goFaultChecks(test, checks))
		}
	}
	faulted := func() {
		p := s.newPool(1, len(faultChecks))
		for _, checks := range faultChecks {
			p.add(func(done func()) { s.series(checks, done) })
		}
	}
	fuzzing := func() {
		var bounds []time.Duration
		for _, test := range fuzzed {
			bounds = append(bounds, leanGoChecks(test, fuzz)...)
		}
		s.series(bounds, faulted)
	}
	testing := func() {
		var tests []GoTest
		if goTests {
			for _, test := range m.GoTests {
				if named(test) {
					tests = append(tests, test)
				}
			}
		}
		tested := s.countdown(len(tests), fuzzing)
		p := s.newPool(1, len(tests))
		for _, test := range tests {
			p.add(func(done func()) {
				s.series(leanGoChecks(test, ""), func() {
					done()
					tested()
				})
			})
		}
	}
	s.series(build, testing)
}

// patchTouches reports whether a fault's patch changes a path under the model's directory or a
// lean-source input of depth, or its link target, so its Go check rebuilds the Lean executable in a
// copy of its own, which takes one more patch (runner/fault.go, goFault); a patch it cannot read
// counts as one that does.
func patchTouches(m Model, patch, depth string) bool {
	if m.root == "" {
		return true
	}
	paths, err := PatchPaths(filepath.Join(m.root, patch))
	if err != nil {
		return true
	}
	var inputs []string
	for _, input := range m.Inputs {
		if input.Use == "lean-source" && InputAt(input.Depth, depth) {
			inputs = append(inputs, filepath.Clean(input.Path))
		}
	}
	inputs = append(inputs, m.LinkTargets(inputs)...)
	for p := range paths {
		if Within(m.Dir, p) || slices.Contains(inputs, p) {
			return true
		}
	}
	return false
}
