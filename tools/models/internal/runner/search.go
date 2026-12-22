package runner

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type search struct {
	*session
	model                                manifest.Model
	bounds                               manifest.Search
	file, module, stage, backend, limits string
	args                                 []string
	workers                              int
	faultModule                          *faultModule
	// backed, on a simulation that TLC follows, says whether a simulated trace decides a property.
	backed func(manifest.Property) bool
	// decided, where set, hears each property's final row as the stage decides it, or nil where
	// the stage settled it without a row of its own.
	decided func(name string, row *report.Row)
	// inductive, on a simulation, are the selected inductive holds its witness run checks again.
	inductive []manifest.Property
}

func (s *session) apalacheVersion(ctx context.Context) (string, error) {
	if s.apalache == "" {
		out := s.Capture(ctx, checker.Command{Args: []string{"bash", "-c", `source "$1"; ci_tools_field apalache version`, "ci-tools", filepath.Join(s.Root, ".github/scripts/ci-tools.sh")}, Dir: s.Root, Env: s.env})
		if out.Problem != "" {
			return "", fmt.Errorf("%s", out.Problem)
		}
		if out.Incomplete() || out.Code != 0 || strings.TrimSpace(out.Text) == "" {
			return "", fmt.Errorf("cannot read apalache.version from %s", manifest.ToolRows)
		}
		s.apalache = strings.TrimSpace(out.Text)
	}
	return s.apalache, nil
}

func (s *session) newSearch(ctx context.Context, m manifest.Model, stage string, b manifest.Search) (*search, error) {
	entry := b.Entry(m.Quint, stage, manifest.Property{Kind: "hold"})
	q := &search{session: s, model: m, bounds: b, stage: stage, file: entry.Main, module: entry.Module}
	if !q.tlc() {
		q.backend = s.rustBackend()
		q.limits = fmt.Sprintf("samples=%s steps=%s threads=1", b.Samples, b.Steps)
		if b.Timeout != "" {
			q.limits += " timeout=" + b.Timeout
		}
		q.args = q.simulateArgs()
		return q, nil
	}
	apalache, err := s.apalacheVersion(ctx)
	if err != nil {
		return nil, err
	}
	if b.Workers == "" {
		b.Workers = "1"
	}
	// Workers is a validated positive integer. Atoi saturates on overflow,
	// which still limits the checker pool to one worker.
	q.workers, _ = strconv.Atoi(b.Workers.String())
	if b.Heap == "" {
		b.Heap = "1G"
	}
	q.bounds = b
	q.backend = fmt.Sprintf("TLC (Apalache %s, quint %s)", apalache, s.env["QUINT_VERSION"])
	q.limits = fmt.Sprintf("workers=%s heap=%s", b.Workers, b.Heap)
	return q, nil
}

func (q *search) simulateArgs() []string {
	return []string{q.env["QUINT"], "run", "--backend=rust", "--n-threads=1",
		"--max-samples=" + q.bounds.Samples.String(), "--max-steps=" + q.bounds.Steps.String()}
}

func (q *search) tlc() bool         { return q.stage == "exhaustive" }
func (q *search) unavailable() bool { return q.tlc() && !q.java }

// timeout is the bound of one run: the bound it names for itself, else its kind's.
func (q *search) timeout(kind, own string) string {
	if own != "" {
		return own
	}
	if timeout := q.bounds.Timeouts[kind]; timeout != "" {
		return timeout
	}
	return manifest.DefaultTLCTimeout
}

func (q *search) row(prop, kind, own string, v verdict.Verdict) report.Row {
	limits := q.limits
	if q.tlc() {
		limits += " timeout=" + q.timeout(kind, own)
	}
	return report.Row{Model: q.model.ID, Property: prop, Stage: q.stage, Verdict: v, Backend: q.backend, Bounds: limits + " main=" + q.file + " module=" + q.module}
}

// capture runs one check: `quint run` in the simulate stage, and TLC on the entry's one
// transpiled TLA+ file in the exhaustive stage. An exhaustive check's timeout bounds its TLC run.
// The transpile the entry's checks share has transpileBound, a bound of its own, so which check
// reaches it first decides nothing; its time is charged to the check that ran it.
func (q *search) capture(ctx context.Context, cwd, file, module string, c check, timeout string, shared time.Duration) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	if q.tlc() {
		m, transpile, err := q.session.transpiled(ctx, q, cwd, file, module, shared)
		addTranspile(ctx, transpile.Elapsed)
		if err != nil {
			return checker.Output{Code: -1, Problem: limitDetail(ctx, manifest.OneLine(err.Error())), Elapsed: transpile.Elapsed}, ""
		}
		out := q.runTLC(ctx, m, module, c.tlc, parseBound(timeout))
		out.Elapsed = checker.Elapsed(transpile, out) // The check that transpiled the entry also ran that command.
		return out, ""
	}
	seed := q.simulationSeed(q.bounds.Seed)
	args := append(slices.Clone(q.args), "--seed="+seed, "--verbosity=3", file)
	if module != "" {
		args = append(args, "--main", module)
	}
	args = append(args, c.flags...)
	out := q.session.capture(ctx, checker.Command{Args: args, Dir: cwd, Env: q.env, Timeout: q.runTimeout()})
	if limitBeforeStart(ctx, out) {
		seed = ""
	}
	return out, seed
}

func (q *search) run(ctx context.Context, tree string, c check, kind, own string) (checker.Output, string) {
	dir := filepath.Join(tree, q.model.Dir)
	return q.capture(ctx, dir, filepath.Join(dir, q.file), q.module, c, q.timeout(kind, own), q.transpileBound())
}

func parseBound(timeout string) time.Duration {
	bound, _ := time.ParseDuration(timeout) // The manifest validates every bound it holds.
	return bound
}

// runTimeout bounds one `quint run`: the depth's simulate.timeout, where the manifest sets one.
func (q *search) runTimeout() time.Duration {
	if q.bounds.Timeout != "" {
		return parseBound(q.bounds.Timeout)
	}
	return checker.Timeout
}

// transpileBound is the bound of one entry's transpile: the `transpile` bound of the stage, which
// defaults to the stage's timeout. It belongs to the entry, not to the check that happens to run
// it, so the order the checks reach it in decides none of their verdicts.
func (q *search) transpileBound() time.Duration { return parseBound(q.timeout("transpile", "")) }

func (q *search) forProperty(p manifest.Property) *search {
	entry := q.bounds.Entry(q.model.Quint, q.stage, p)
	if q.file == entry.Main && q.module == entry.Module {
		return q
	}
	effective := *q
	effective.file, effective.module = entry.Main, entry.Module
	return &effective
}

func searchKind(p manifest.Property) string {
	if p.Temporal {
		return "temporal"
	}
	return p.Kind
}

func flagsFor(p manifest.Property) []string {
	switch searchKind(p) {
	case "witness":
		return []string{"--no-invariant", "--observation=" + p.Name}
	case "temporal":
		return []string{"--no-invariant", "--temporal=" + p.Name}
	}
	return []string{"--invariant=" + p.Name}
}

func sampledMiss(detail string) verdict.Verdict {
	return verdict.Verdict{Status: verdict.NotRun, Detail: detail, Searched: true}
}

func deferSample(row report.Row) report.Row {
	if row.Verdict.Status == verdict.NotRun && row.Verdict.Searched {
		row.Verdict.Status = verdict.Deferred
		row.Verdict.Detail += "; TLC decides"
	}
	return row
}

func (q *search) javaRequired() verdict.Verdict {
	if selection.HasFamilyAt(q.model, q.options.Depth) {
		return familyJavaRequired()
	}
	return verdict.Verdict{Status: verdict.NotRun, Detail: buildjob.Instructions(q.model.ID, q.options.Depth, "exhaustive")}
}

func (q *search) one(ctx context.Context, tree string, p manifest.Property, kind string, f manifest.Fault, deferAbsence bool) report.Row {
	q = q.forProperty(p)
	own := p.Timeout
	if f.Name != "" {
		own = f.Timeout
	}
	row := q.row(p.Name, kind, own, verdict.Verdict{})
	row.Fault = f.Name
	if ctx.Err() != nil {
		row.Verdict = noResult(limitDetail(ctx, "interrupted"))
		return row
	}
	if q.unavailable() {
		row.Verdict = q.javaRequired()
		return row
	}
	out, seed := q.run(ctx, tree, check{flags: flagsFor(p), tlc: tlcCheckFor(p)}, kind, own)
	v := verdict.QuintSearch(out, p, q.module, q.tlc(), deferAbsence, q.bounds.Samples)
	if v.Status == "" {
		explored := v.Exploration
		v = sampledMiss("sampling found no deciding trace")
		v.Exploration = explored
	}
	if f.Name != "" {
		v = verdict.Fault(v)
	}
	row.Verdict, row.Seed, row.Elapsed = v, seed, out.Elapsed
	return row
}

func groupedFlags(flags []string, props []manifest.Property) []string {
	for _, p := range props {
		flags = append(flags, p.Name)
	}
	return flags
}

// searchStages are the simulate and exhaustive stages of a Quint model on one scratch tree. They
// run side by side; an exhaustive check waits for simulation only where a simulated trace in the
// same entry can decide it, and then only for its own property's simulated row.
type searchStages struct {
	model    selection.Model
	props    []manifest.Property
	sim, tlc *search
	ind      *inductive
	tree     string
	backed   func(manifest.Property) bool
	// Each property's unpatched rows as each stage decides them, which a planted fault and the
	// exhaustive checks that a simulated trace can settle read.
	base *baselines
}

// baselines are each searched property's unpatched rows, published by each stage as soon as it
// decides them, so that a planted fault can start once the rows its verdict reads are known
// rather than once every check of both stages has ended. A stage that ends publishes the rest.
type baselines struct {
	mu     sync.Mutex
	rows   map[[2]string]report.Row
	done   map[[2]string]chan struct{}
	closed map[[2]string]bool
}

func newBaselines(props []manifest.Property) *baselines {
	b := &baselines{rows: map[[2]string]report.Row{}, done: map[[2]string]chan struct{}{}, closed: map[[2]string]bool{}}
	for _, p := range props {
		for _, stage := range []string{"inductive", "simulate", "exhaustive"} {
			b.done[[2]string{stage, p.Name}] = make(chan struct{})
		}
	}
	return b
}

// decide publishes a property's final row in a stage, or that the stage records none for it.
func (b *baselines) decide(stage, name string, row *report.Row) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{stage, name}
	if row != nil {
		b.rows[key] = *row
	}
	if ch, ok := b.done[key]; ok && !b.closed[key] {
		b.closed[key] = true
		close(ch)
	}
}

// finish publishes every property the stage has not decided: it ended without a row for them.
func (b *baselines) finish(stage string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, ch := range b.done {
		if key[0] == stage && !b.closed[key] {
			b.closed[key] = true
			close(ch)
		}
	}
}

func (b *baselines) row(stage, name string) report.Row {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rows[[2]string{stage, name}]
}

// decided is closed once each stage that checks p has decided it. A simulated row that settles
// the exhaustive check decides the exhaustive side too, as TLC then runs no check of p. An
// inductive hold is decided by its inductive row alone.
func (st *searchStages) decided(p manifest.Property) <-chan struct{} {
	if p.Stage == "inductive" {
		return st.base.done[[2]string{"inductive", p.Name}]
	}
	all := make(chan struct{})
	go func() {
		defer close(all)
		if st.sim != nil && p.ChecksStage("simulate") {
			<-st.base.done[[2]string{"simulate", p.Name}]
			if st.settledInSimulation(p) {
				return
			}
		}
		if st.tlc != nil && p.ChecksStage("exhaustive") {
			<-st.base.done[[2]string{"exhaustive", p.Name}]
		}
	}()
	return all
}

// quintSearch prepares the stages, or returns nil when the run selects no property of the model.
// Where it selects properties but no stage searches them, the stages run no check and need no
// scratch tree, but they still report each selected property and route each selected fault.
func (s *session) quintSearch(ctx context.Context, m selection.Model, d manifest.Depth) (*searchStages, error) {
	var props []manifest.Property
	for _, p := range m.Properties {
		if p.GoTest == "" && p.ChecksAt(s.options.Depth) {
			props = append(props, p)
		}
	}
	if len(props) == 0 {
		return nil, nil
	}
	var sim, tlc *search
	var err error
	if d.Simulate != nil && slices.Contains(m.Stages, "simulate") {
		sim, err = s.newSearch(ctx, m.Model, "simulate", *d.Simulate)
		if err != nil {
			return nil, err
		}
		if sim.faultModule, err = s.newFaultModule(ctx, m.Model, d, props); err != nil {
			return nil, err
		}
	}
	if d.Exhaustive != nil && slices.Contains(m.Stages, "exhaustive") {
		tlc, err = s.newSearch(ctx, m.Model, "exhaustive", *d.Exhaustive)
		if err != nil {
			return nil, err
		}
	}
	ind, err := s.newInductive(ctx, m, d, props)
	if err != nil {
		return nil, err
	}
	// A sampled catch ends an inductive hold's fault, as it ends a fault of a hold the simulator and
	// TLC check in the same entry: TLC searches the fault only after a sampled miss.
	backed := func(p manifest.Property) bool {
		return p.Stage == "inductive" || manifest.SimulationBacked(m.Quint, d, m.Stages, p)
	}
	if sim != nil {
		sim.backed = backed
		sim.inductive = slices.DeleteFunc(slices.Clone(props), func(p manifest.Property) bool { return !p.ChecksStage("inductive") })
	}
	st := &searchStages{model: m, props: props, sim: sim, tlc: tlc, ind: ind, backed: backed, base: newBaselines(props)}
	if sim == nil && tlc == nil && ind == nil {
		return st, nil
	}
	if st.tree, err = s.quintTree(ctx, m.Model, treeOptions{}); err != nil {
		return nil, err
	}
	return st, nil
}

// simulationDecides reports a check that a passing simulation may decide, so TLC waits for it.
func (st *searchStages) simulationDecides(p manifest.Property) bool {
	return st.sim != nil && st.backed(p) && p.Stage == "" && p.Kind != "hold"
}

// settledInSimulation reports a check that its property's simulated row settles: a simulated pass
// that needs no exhaustive result. It reads the row the simulate stage published, so it is called
// once that row is published.
func (st *searchStages) settledInSimulation(p manifest.Property) bool {
	return st.simulationDecides(p) && passedInSimulation(st.base.row("simulate", p.Name))
}

// passedInSimulation reports a simulated row that ends its property: a pass TLC need not confirm.
func passedInSimulation(row report.Row) bool {
	return row.Verdict.Status == verdict.Pass && !row.AwaitingTLC
}

// on returns a copy of a stage's search that records into session c.
func on(q *search, c *session) *search {
	if q == nil {
		return nil
	}
	copied := *q
	copied.session = c
	return &copied
}

func (st *searchStages) simulate(ctx context.Context, c *session) error {
	defer st.base.finish("simulate")
	if st.sim == nil {
		return nil
	}
	checks := slices.DeleteFunc(slices.Clone(st.props), func(p manifest.Property) bool { return !p.ChecksStage("simulate") })
	q := on(st.sim, c)
	q.decided = func(name string, row *report.Row) { st.base.decide("simulate", name, row) }
	q.baseline(ctx, st.tree, checks, st.tlc != nil, nil)
	return interruptErr(ctx)
}

func (st *searchStages) exhaustiveStage(ctx context.Context, c *session) error {
	defer st.base.finish("exhaustive")
	if st.tlc == nil {
		for _, p := range st.props {
			if err := interruptErr(ctx); err != nil {
				return err
			}
			// A property bound to a stage the run's --stage leaves out is not part of the run.
			if p.Temporal && (p.Stage == "" || slices.Contains(st.model.Stages, p.Stage)) {
				v := verdict.Verdict{Status: verdict.NotRun, Detail: "temporal properties require exhaustive"}
				if detail := limitDetail(ctx, ""); detail != "" {
					v = noResult(detail)
				}
				c.record(report.Row{Model: st.model.ID, Property: p.Name, Stage: "exhaustive", Backend: report.Pipeline, Verdict: v})
			}
		}
		return nil
	}
	checks := slices.DeleteFunc(slices.Clone(st.props), func(p manifest.Property) bool { return !p.ChecksStage("exhaustive") })
	needs := func(p manifest.Property) (<-chan struct{}, func() bool) {
		if !st.simulationDecides(p) {
			return nil, nil
		}
		return st.base.done[[2]string{"simulate", p.Name}], func() bool { return !st.settledInSimulation(p) }
	}
	q := on(st.tlc, c)
	q.decided = func(name string, row *report.Row) { st.base.decide("exhaustive", name, row) }
	q.baseline(ctx, st.tree, checks, false, needs)
	return interruptErr(ctx)
}

// faults gives each planted fault of the searched properties that the fault module does not decide
// its task, and when the rows it reads are decided: its property's at each stage that checks it. A
// task reads those rows when it starts. A fault with tests is the test stage's (quintTestFaults).
// A check a passing simulation decided reads the simulated row in place of TLC's, as TLC ran none.
// Each search of an inductive hold's fault reads the hold's inductive row as its base; where the
// run searches such a fault in no stage, its inductive row, if it has one, is its row.
func (st *searchStages) faults(s *session, tasks faultTasks, ready map[string]<-chan struct{}) {
	for _, f := range st.model.Faults {
		i := slices.IndexFunc(st.props, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 || f.InTest() || st.sim != nil && st.sim.faultModule.decides(f) {
			continue
		}
		p := st.props[i]
		inductive := p.Stage == "inductive"
		stage := cmp.Or(f.Stage, p.Stage)
		if inductive {
			stage = f.Stage
		}
		if stage != "" && !slices.Contains(st.model.Stages, stage) || inductive && st.ind == nil {
			continue
		}
		simulates := st.sim != nil && manifest.SimulatesFault(p, f)
		searches := st.tlc != nil && manifest.SearchesFault(p, f, "exhaustive")
		if inductive && !simulates && !searches && st.ind.checks(f) {
			continue
		}
		ready[f.Name] = st.decided(p)
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			simulated, exhaustive := st.base.row("simulate", p.Name), st.base.row("exhaustive", p.Name)
			switch {
			case inductive:
				// With --jobs 1 the faults start once the search stages end, not once this row is in.
				<-st.base.done[[2]string{"inductive", p.Name}]
				simulated = st.base.row("inductive", p.Name)
				exhaustive = simulated
			case st.tlc != nil && p.ChecksStage("exhaustive") && st.settledInSimulation(p):
				exhaustive = simulated
			}
			var eligible []faultSearch
			if simulates {
				eligible = append(eligible, faultSearch{st.sim.forProperty(p), simulated.Verdict})
			}
			if searches {
				eligible = append(eligible, faultSearch{st.tlc.forProperty(p), exhaustive.Verdict})
			}
			return s.quintFault(ctx, st.model.Model, p, f, eligible, st.backed(p))
		}
	}
}
