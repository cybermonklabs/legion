package manifest

import (
	"bytes"
	"cmp"
	"container/heap"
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
// break at each. An empty leg is the whole depth. The estimator tries several legal queue orders,
// with every checker taking its full bound and every search missing. It is not a proven maximum:
// a different order or a check ending early can reorder later grants.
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
	if peak > checkerHeapLimit(r) {
		terms = append(terms, fmt.Sprintf("the memory term: %s of %d GiB (a peak heap of %s and 1 for the simulators and Go)",
			figure(peak+1), r.MemoryGiB-1, figure(peak)))
	}
	result := FitResult{Jobs: jobs, WorstMinutes: worst, HeapGiB: peak, Fits: len(terms) == 0}
	if !result.Fits {
		result.Reason = fmt.Sprintf("at --jobs %d, %s", jobs, strings.Join(terms, ", and "))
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
	high      time.Duration
	peakHeap  float64
	peakSlots int
}

func spanOf(m Model, depth string, stages []string, props []Property, jobs int, transpileHeap float64) span {
	return spanWithTranspiler(m, depth, stages, props, jobs, transpileHeap, m.Depths[depth].Exhaustive.NeedsIsolatedTLC() && (stages == nil || slices.Contains(stages, "exhaustive")))
}

func spanWithTranspiler(m Model, depth string, stages []string, props []Property, jobs int, transpileHeap float64, isolateJava bool) span {
	orders := [][]int{nil}
	if m.Kind != "lean" {
		orders = permutations(quintLanes)
	}
	var sp span
	for _, order := range orders {
		for _, faultsLast := range []bool{false, true} {
			if faultsLast && (m.Kind == "lean" || jobs <= 1 || len(m.Faults) == 0) {
				break
			}
			s := newSchedule(jobs, transpileHeap)
			s.isolateJava, s.order, s.faultsLast = isolateJava, order, faultsLast
			s.run(m, depth, stages, props)
			sp.high, sp.peakHeap, sp.peakSlots = max(sp.high, s.end), max(sp.peakHeap, s.peakHeap), max(sp.peakSlots, s.peakSlots)
		}
	}
	return sp
}

// permutations lists every order of 0 to n-1.
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{{}}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for i := 0; i <= len(p); i++ {
			out = append(out, append(append(slices.Clone(p[:i]), n-1), p[i:]...))
		}
	}
	return out
}

// A schedule is one discrete-event run of the runner's scheduling rules. Eligible requests use
// one FIFO CPU queue (runner/slots.go), and each stage has its own worker pool (runner/pool.go).
// The schedule counts every live JVM, including the transpiler for each entry (runner/tlc.go).
type schedule struct {
	jobs          int
	order         []int // The order of the quintLanes' first requests.
	faultsLast    bool
	now, end      time.Duration
	events        events
	seq           int
	used          int
	waiters       []slotWaiter
	peakSlots     int
	heapGiB       float64
	peakHeap      float64
	transpileHeap float64
	isolateJava   bool
	java          bool
	serverUp      bool
	transpiles    map[string]*latch
	latches       map[string]*latch
}

type slotWaiter struct {
	n     int
	java  bool
	start func()
}

type event struct {
	at         time.Duration
	seq        int
	faultReady bool
	do         func()
}

type events []event

func (e events) Len() int { return len(e) }
func (e events) Less(i, j int) bool {
	if e[i].at != e[j].at {
		return e[i].at < e[j].at
	}
	if e[i].faultReady != e[j].faultReady {
		return !e[i].faultReady
	}
	return e[i].seq < e[j].seq
}
func (e events) Swap(i, j int) { e[i], e[j] = e[j], e[i] }
func (e *events) Push(x any)   { *e = append(*e, x.(event)) }
func (e *events) Pop() any {
	old := *e
	last := old[len(old)-1]
	*e = old[:len(old)-1]
	return last
}

// A latch opens once, and then runs what waits for it: a row a stage decided, the end of a stage,
// or a tree's transpile.
type latch struct {
	open    bool
	waiters []func()
}

func newSchedule(jobs int, transpileHeap float64) *schedule {
	return &schedule{jobs: max(1, jobs), transpileHeap: transpileHeap, transpiles: map[string]*latch{}, latches: map[string]*latch{}}
}

func (s *schedule) after(d time.Duration, do func()) {
	s.seq++
	heap.Push(&s.events, event{at: s.now + d, seq: s.seq, do: do})
}

func (s *schedule) acquire(n int, java bool, start func()) {
	n = min(max(1, n), s.jobs)
	if s.jobs-s.used >= n && (!java || !s.java) && len(s.waiters) == 0 {
		s.take(n, java, start)
		return
	}
	s.waiters = append(s.waiters, slotWaiter{n, java, start})
	s.grant()
}

func (s *schedule) take(n int, java bool, start func()) {
	s.used += n
	s.java = s.java || java
	s.peakSlots = max(s.peakSlots, s.used)
	s.after(0, start)
}

func (s *schedule) release(n int, java bool) {
	s.used -= min(max(1, n), s.jobs)
	if java {
		s.java = false
	}
	s.grant()
}

func (s *schedule) grant() {
	for i := 0; i < len(s.waiters); {
		w := s.waiters[i]
		if w.java && s.java {
			i++
			continue
		}
		if s.jobs-s.used < w.n {
			break
		}
		s.waiters = slices.Delete(s.waiters, i, i+1)
		s.take(w.n, w.java, w.start)
	}
}

func (s *schedule) addHeap(gib float64) {
	s.heapGiB += gib
	s.peakHeap = max(s.peakHeap, s.heapGiB)
}

// check runs a checker on n slots for its whole bound, with a JVM of gib GiB while it runs.
func (s *schedule) check(n int, bound time.Duration, gib float64, done func()) {
	java := gib != 0 && s.isolateJava
	s.acquire(n, java, func() {
		s.addHeap(gib)
		s.after(bound, func() {
			s.end = max(s.end, s.now)
			s.addHeap(-gib)
			s.release(n, java)
			done()
		})
	})
}

// series runs the checks one after another, each on one slot for its bound.
func (s *schedule) series(bounds []time.Duration, done func()) {
	if len(bounds) == 0 {
		s.after(0, done)
		return
	}
	s.check(1, bounds[0], 0, func() { s.series(bounds[1:], done) })
}

// transpile transpiles the tree's entry key once, on one slot for its bound; the checks that reach
// it while it runs wait for it, and later ones find it done.
func (s *schedule) transpile(key string, bound time.Duration, done func()) {
	if l, ok := s.transpiles[key]; ok {
		s.await([]*latch{l}, done)
		return
	}
	l := &latch{waiters: []func(){done}}
	s.transpiles[key] = l
	s.acquire(1, s.isolateJava, func() {
		if !s.serverUp {
			s.serverUp = true
			s.addHeap(s.transpileHeap)
		}
		s.after(bound, func() {
			s.end = max(s.end, s.now)
			if s.isolateJava {
				s.addHeap(-s.transpileHeap)
				s.serverUp = false
			}
			s.release(1, s.isolateJava)
			s.open(l)
		})
	})
}

func (s *schedule) latch(name string) *latch {
	l, ok := s.latches[name]
	if !ok {
		l = &latch{}
		s.latches[name] = l
	}
	return l
}

func (s *schedule) open(l *latch) {
	if l.open {
		return
	}
	l.open = true
	for _, w := range l.waiters {
		s.after(0, w)
	}
	l.waiters = nil
}

// openAll opens every latch whose name starts with prefix: a stage that ends has decided every row.
func (s *schedule) openAll(prefix string) {
	for name, l := range s.latches {
		if strings.HasPrefix(name, prefix) {
			s.open(l)
		}
	}
}

func (s *schedule) await(ls []*latch, then func()) {
	waiting := 0
	for _, l := range ls {
		if !l.open {
			waiting++
		}
	}
	if waiting == 0 {
		s.after(0, then)
		return
	}
	for _, l := range ls {
		if !l.open {
			l.waiters = append(l.waiters, func() {
				if waiting--; waiting == 0 {
					then()
				}
			})
		}
	}
}

// countdown calls then once it has been called n times, or at once where n is 0.
func (s *schedule) countdown(n int, then func()) func() {
	if n == 0 {
		s.after(0, then)
	}
	return func() {
		if n--; n == 0 {
			then()
		}
	}
}

// A pool runs tasks on width workers, in the order they are added (runner/pool.go).
type pool struct {
	free  int
	queue []func(done func())
}

func (p *pool) add(task func(done func())) {
	p.queue = append(p.queue, task)
	p.pump()
}

func (p *pool) pump() {
	for p.free > 0 && len(p.queue) != 0 {
		task := p.queue[0]
		p.queue = p.queue[1:]
		p.free--
		task(func() {
			p.free++
			p.pump()
		})
	}
}

// width is the runner's pool width for tasks on --jobs jobs, each wanting workers slots at once
// (runner/fault.go, faultConcurrency).
func width(jobs, workers, tasks int) int { return min(tasks, max(1, jobs/max(1, workers))) }

func (s *schedule) run(m Model, depth string, stages []string, props []Property) *schedule {
	d := m.Depths[depth]
	runs := func(stage string) bool { return stages == nil || slices.Contains(stages, stage) }
	if m.Kind == "lean" {
		s.lean(m, d, runs, props)
	} else {
		s.quint(m, depth, d, runs, props)
	}
	for s.events.Len() != 0 {
		e := heap.Pop(&s.events).(event)
		s.now = e.at
		e.do()
	}
	return s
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
		order := s.order
		if order == nil {
			order = []int{0, 1, 2, 3, 4}
		}
		for _, i := range order {
			starts[i]()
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
	reruns := make([]time.Duration, len(m.Quint.Tests))
	for i := range reruns {
		reruns[i] = checker.Timeout
	}
	tested := s.countdown(len(files), func() {
		p := &pool{free: width(s.jobs, 1, len(faults))}
		for range faults {
			p.add(func(done func()) { s.series(reruns, done) })
		}
	})
	p := &pool{free: width(s.jobs, 1, len(files))}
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
	var next func(rest []time.Duration)
	next = func(rest []time.Duration) {
		if len(rest) != 0 {
			s.check(1, rest[0], serverHeap, func() { next(rest[1:]) })
		}
	}
	s.check(1, bound, serverHeap, func() {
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
	p := &pool{free: width(s.jobs, 1, len(calls))}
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
	p := &pool{free: width(s.jobs, workers, len(checks)+len(waiting))}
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
	p := &pool{free: width(s.jobs, 1, len(tests))}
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
	type task struct {
		ready []*latch
		run   func(done func())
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
			later = append(later, task{[]*latch{s.latch("stage:go-tests")}, func(done func()) { s.series(goChecks(test, ""), done) }})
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
		tasks = append(tasks, task{ready, func(done func()) {
			tlc := func() {
				if !searches {
					done()
					return
				}
				s.transpile("fault:"+f.Name, o.tlcBound("transpile", ""), func() {
					s.check(o.workers, o.tlcBound("fault", f.Timeout), o.tlcHeap, done)
				})
			}
			if simulates {
				s.check(1, o.simBound, 0, tlc)
				return
			}
			tlc()
		}})
	}
	all := append(tasks, later...)
	if len(all) == 0 {
		return
	}
	p := &pool{free: width(s.jobs, o.workers, len(all))}
	if s.jobs <= 1 {
		s.await([]*latch{s.latch("stage:simulate"), s.latch("stage:exhaustive")}, func() {
			for _, t := range all {
				p.add(func(done func()) { s.await(t.ready, func() { t.run(done) }) })
			}
		})
		return
	}
	for _, t := range all {
		s.await(t.ready, func() {
			if !s.faultsLast {
				p.add(t.run)
				return
			}
			// In the runner, publishing a baseline row wakes the fault pool through
			// channels. The baseline pool can queue its next checks before that wakeup
			// reaches the slot queue, even at the same clock tick.
			s.seq++
			heap.Push(&s.events, event{at: s.now, seq: s.seq, faultReady: true, do: func() { p.add(t.run) }})
		})
	}
}

// lean schedules a Lean model's run (runner/run.go, leanChecks): the build and its axioms, then the
// Go tests on the pool, then the fuzz targets one at a time, then the faults on the pool.
func (s *schedule) lean(m Model, d Depth, runs func(string) bool, props []Property) {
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
			faultChecks = append(faultChecks, []time.Duration{WarmLeanBuildBound, checker.Timeout})
		case props[i].GoTest != "" && goTests:
			var checks []time.Duration
			if built && patchTouches(m, f.Patch, m.Dir) {
				checks = append(checks, WarmLeanBuildBound)
			}
			test := m.GoTests[slices.IndexFunc(m.GoTests, func(t GoTest) bool { return t.Name == props[i].GoTest })]
			faultChecks = append(faultChecks, append(checks, goChecks(test, "")...))
		}
	}
	faulted := func() {
		p := &pool{free: width(s.jobs, 1, len(faultChecks))}
		for _, checks := range faultChecks {
			p.add(func(done func()) { s.series(checks, done) })
		}
	}
	fuzzing := func() {
		var bounds []time.Duration
		for _, test := range fuzzed {
			bounds = append(bounds, goChecks(test, fuzz)...)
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
		p := &pool{free: width(s.jobs, 1, len(tests))}
		for _, test := range tests {
			p.add(func(done func()) {
				s.series(goChecks(test, ""), func() {
					done()
					tested()
				})
			})
		}
	}
	s.series(build, testing)
}

// patchTouches reports whether a fault's patch changes a path under dir, so its Go check rebuilds
// the Lean executable; a patch it cannot read counts as one that does.
func patchTouches(m Model, patch, dir string) bool {
	if m.root == "" {
		return true
	}
	paths, err := PatchPaths(filepath.Join(m.root, patch))
	if err != nil {
		return true
	}
	for p := range paths {
		if Within(dir, p) {
			return true
		}
	}
	return false
}
