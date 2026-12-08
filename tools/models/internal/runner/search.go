package runner

import (
	"cmp"
	"context"
	"encoding/json"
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
	// stageHeap is the stage's own JVM heap, which a property without a heap of its own runs at.
	stageHeap   string
	args        []string
	workers     int
	faultModule *faultModule
	// init and step are the initializer and step action the entry's checks start from and take,
	// and call, on an exhaustive check that Apalache runs, is its property's own Quint call.
	init, step string
	call       manifest.Invocation
	// backed, on a simulation that TLC follows, says whether a simulated trace decides a property.
	backed func(manifest.Property) bool
	// decided, where set, hears each property's final row as the stage decides it, or nil where
	// the stage settled it without a row of its own.
	decided func(name string, row *report.Row)
	// induction, on the exhaustive stage, gives a hold with induction proofs, in place of its TLC
	// search, the wait for its proofs' rows and the row it then computes from them; nil elsewhere.
	induction func(manifest.Property) (wait <-chan struct{}, row func(context.Context) report.Row)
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
	q := &search{session: s, model: m, bounds: b, stage: stage, file: entry.Main, module: entry.Module, init: entry.Init, step: entry.Step}
	if !q.tlc() {
		q.backend = s.rustBackend()
		q.limits = fmt.Sprintf("samples=%s steps=%s threads=1", b.Samples, b.Steps)
		if b.Timeout != "" {
			q.limits += " timeout=" + b.Timeout
		}
		q.args = []string{s.env["QUINT"], "run", "--backend=rust", "--n-threads=1", "--max-samples=" + b.Samples.String(), "--max-steps=" + b.Steps.String()}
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
	q.bounds, q.stageHeap = b, b.Heap
	q.backend = fmt.Sprintf("TLC (Apalache %s, quint %s)", apalache, s.env["QUINT_VERSION"])
	q.limits = tlcLimits(b.Workers, b.Heap)
	return q, nil
}

func tlcLimits(workers json.Number, heap string) string {
	return fmt.Sprintf("workers=%s heap=%s", workers, heap)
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
	bounds := limits + " main=" + q.file + " module=" + q.module
	if q.init != manifest.DefaultInit || q.step != manifest.DefaultStep || q.call.Bounded() {
		bounds += " init=" + q.init + " step=" + q.step
	}
	return report.Row{Model: q.model.ID, Property: prop, Stage: q.stage, Verdict: v, Backend: q.backend, Bounds: bounds}
}

// capture runs one check: `quint run` in the simulate stage, and TLC on the entry's one
// transpiled TLA+ file in the exhaustive stage. An exhaustive check's timeout bounds its TLC run.
// The transpile the entry's checks share has transpileBound, a bound of its own, so which check
// reaches it first decides nothing; its time is charged to the check that ran it, which goes on
// to its TLC run in the transpile's slot.
func (q *search) capture(ctx context.Context, cwd, file, module string, c check, timeout string, shared time.Duration) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	if q.tlc() {
		m, transpile, held, err := q.session.transpiledHeld(ctx, q, cwd, file, module, shared)
		addTranspile(ctx, transpile.Elapsed)
		if err != nil {
			return checker.Output{Code: -1, Problem: limitDetail(ctx, manifest.OneLine(err.Error())), Elapsed: transpile.Elapsed}, ""
		}
		out := q.runTLC(ctx, m, module, c.tlc, parseBound(timeout), held)
		out.Elapsed = checker.Elapsed(transpile, out) // The check that transpiled the entry also ran that command.
		return out, ""
	}
	release, out := q.session.holdSlots(ctx, 1)
	if release == nil {
		return out, ""
	}
	defer release()
	return q.simulationHeld(ctx, cwd, file, module, c, manifest.SimulateBound(q.bounds.Timeout))
}

// simulationHeld runs one simulation in a slot its caller holds, within the unused bound.
func (q *search) simulationHeld(ctx context.Context, cwd, file, module string, c check, bound time.Duration) (checker.Output, string) {
	seed := q.simulationSeed(q.bounds.Seed)
	args := append(slices.Clone(q.args), "--seed="+seed, "--verbosity=3", file)
	if module != "" {
		args = append(args, "--main", module)
	}
	args = append(args, c.flags...)
	out := q.session.captureHeld(ctx, checker.Command{Args: args, Dir: cwd, Env: q.env, Timeout: bound})
	if limitBeforeStart(ctx, out) {
		seed = ""
	}
	return out, seed
}

func (q *search) run(ctx context.Context, tree string, c check, kind, own string) (checker.Output, string) {
	dir := filepath.Join(tree, q.model.Dir)
	ck := q.options.Checkpoints
	if q.tlc() || ck == nil {
		return q.capture(ctx, dir, filepath.Join(dir, q.file), q.module, c, q.timeout(kind, own), q.transpileBound())
	}
	// A TLC run continues from its checkpoint (runTLC); a simulation restarts whole.
	check := fmt.Sprintf("the simulation %s of %s module %s, samples=%s steps=%s seed=%s", strings.Join(c.flags, " "), q.file, q.module, q.bounds.Samples, q.bounds.Steps, q.bounds.Seed)
	run := func(ctx context.Context, bound time.Duration) (checker.Output, string, []byte) {
		out, seed := q.simulationHeld(ctx, dir, filepath.Join(dir, q.file), q.module, c, bound)
		return out, seed, nil
	}
	out, seed, _ := q.whole(ctx, ck, tree, check, manifest.SimulateBound(q.bounds.Timeout), run)
	return out, seed
}

func parseBound(timeout string) time.Duration {
	bound, _ := time.ParseDuration(timeout) // The manifest validates every bound it holds.
	return bound
}

// transpileBound is the bound of one entry's transpile: the `transpile` bound of the stage, which
// defaults to the stage's timeout. It belongs to the entry, not to the check that happens to run
// it, so the order the checks reach it in decides none of their verdicts.
func (q *search) transpileBound() time.Duration { return parseBound(q.timeout("transpile", "")) }

// forProperty is the search of p's own entry: its main file, module, initializer and step; in
// exhaustive, its heap, else the stage's; and, for a check that Apalache runs, its Quint call, its
// backend and its step bound.
func (q *search) forProperty(p manifest.Property) *search {
	entry := q.bounds.Entry(q.model.Quint, q.stage, p)
	var call manifest.Invocation
	if q.byApalache(p) {
		call = p.Quint
	}
	heap := q.bounds.Heap
	if q.tlc() {
		heap = cmp.Or(p.Heap, q.stageHeap)
	}
	if q.file == entry.Main && q.module == entry.Module && q.init == entry.Init && q.step == entry.Step && q.call == call && q.bounds.Heap == heap {
		return q
	}
	effective := *q
	effective.file, effective.module, effective.init, effective.step, effective.call = entry.Main, entry.Module, entry.Init, entry.Step, call
	effective.bounds.Heap = heap
	switch {
	case call.Bounded():
		effective.backend = fmt.Sprintf("Apalache %s (quint %s)", q.apalache, q.env["QUINT_VERSION"])
		effective.limits = fmt.Sprintf("steps=%s heap=%s", call.Steps, heap)
	case q.tlc():
		effective.limits = tlcLimits(q.bounds.Workers, heap)
	}
	return &effective
}

// ownTimeout is the bound a check of p, or of its fault f, names for itself: a fault's own, else,
// for a check that Apalache runs, which has no kind's bound, its property's.
func (q *search) ownTimeout(p manifest.Property, f manifest.Fault) string {
	switch {
	case f.Name == "":
		return p.Timeout
	case q.call.Bounded():
		return cmp.Or(f.Timeout, p.Timeout)
	}
	return f.Timeout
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
	return verdict.Verdict{Status: verdict.NotRun, Detail: buildjob.Instructions(q.model.ID, q.options.Depth)}
}

func (q *search) one(ctx context.Context, tree string, p manifest.Property, kind string, f manifest.Fault, deferAbsence bool) report.Row {
	judge := func(v verdict.Verdict) verdict.Verdict { return v }
	if f.Name != "" {
		judge = verdict.Fault
	}
	return q.judged(ctx, tree, p, kind, f, deferAbsence, judge)
}

// observe checks p, the additional observation c of fault f, in f's patched tree: p's own check,
// at its own selectors and in its own stage, bounded as f's checks are, and judged as an
// observation, not as the fault's detection.
func (q *search) observe(ctx context.Context, tree string, p manifest.Property, f manifest.Fault, c manifest.Check) report.Row {
	row := q.judged(ctx, tree, p, "fault", f, false, func(v verdict.Verdict) verdict.Verdict { return verdict.Observation(v, c.CoViolation) })
	row.Observation = true
	return row
}

// judged runs one check of p and gives its row the verdict judge makes of the check's own.
func (q *search) judged(ctx context.Context, tree string, p manifest.Property, kind string, f manifest.Fault, deferAbsence bool, judge func(verdict.Verdict) verdict.Verdict) report.Row {
	q = q.forProperty(p)
	own := q.ownTimeout(p, f)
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
	var out checker.Output
	var v verdict.Verdict
	var seed string
	if q.call.Bounded() {
		var result []byte
		limit := parseBound(q.timeout(kind, own))
		if ck := q.options.Checkpoints; ck != nil {
			check := fmt.Sprintf("the Apalache check of %s in %s module %s, init=%s step=%s steps=%s", p.Name, q.file, q.module, q.init, q.step, q.call.Steps)
			out, _, result = q.whole(ctx, ck, tree, check, limit, func(ctx context.Context, remaining time.Duration) (checker.Output, string, []byte) {
				out, result := q.apalacheCheckHeld(ctx, tree, p.Name, remaining)
				return out, "", result
			})
		} else {
			out, result = q.apalacheCheck(ctx, tree, p.Name, limit)
		}
		v = verdict.Apalache(out, result, p, q.call.Steps.String())
	} else {
		out, seed = q.run(ctx, tree, check{flags: flagsFor(p), tlc: tlcCheckFor(p)}, kind, own)
		if q.tlc() {
			// runTLC's config names tlcCheckFor(p)'s one operator, no invariant beside it, and
			// TLC runs with -deadlock, so every violation it reports is p's.
			v = verdict.TLCAlone(out, p, q.module)
		} else {
			v = verdict.QuintSearch(out, p, q.module, false, deferAbsence, q.bounds.Samples)
		}
		if v.Status == "" {
			explored := v.Exploration
			v = sampledMiss("sampling found no deciding trace")
			v.Exploration = explored
		}
	}
	row.Verdict, row.Seed, row.Elapsed = judge(v), seed, out.Elapsed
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
		for _, stage := range []string{"simulate", "exhaustive"} {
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
// the exhaustive check decides the exhaustive side too, as TLC then runs no check of p.
func (st *searchStages) decided(p manifest.Property) <-chan struct{} {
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
	backed := func(p manifest.Property) bool { return manifest.SimulationBacked(m.Quint, d, m.Stages, p) }
	if sim != nil {
		sim.backed = backed
	}
	st := &searchStages{model: m, props: props, sim: sim, tlc: tlc, backed: backed, base: newBaselines(props)}
	if sim == nil && tlc == nil {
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
	q.induction = func(p manifest.Property) (<-chan struct{}, func(context.Context) report.Row) {
		return st.induction(ctx, p)
	}
	q.baseline(ctx, st.tree, checks, false, needs)
	return interruptErr(ctx)
}

// induction gives hold p, whose induction proofs stand in for its TLC search in exhaustive, the
// wait for the proofs' exhaustive rows and the row it then computes (inductionRow). The wait is
// closed once each proof the run checks has published its row, and once the run stops, as an
// interrupt can leave a proof unstarted; it is closed from the start where the run checks no
// proof of p, so p never waits for a row that no check of the run gives.
func (st *searchStages) induction(ctx context.Context, p manifest.Property) (<-chan struct{}, func(context.Context) report.Row) {
	var waits []<-chan struct{}
	for _, name := range p.Induction.Proofs() {
		if done, ok := st.base.done[[2]string{"exhaustive", name}]; ok {
			waits = append(waits, done)
		}
	}
	all := make(chan struct{})
	row := func(ctx context.Context) report.Row { return st.inductionRow(ctx, p) }
	if len(waits) == 0 {
		close(all)
		return all, row
	}
	go func() {
		defer close(all)
		for _, wait := range waits {
			select {
			case <-wait:
			case <-ctx.Done():
				return
			}
		}
	}()
	return all, row
}

// inductionRow is hold p's exhaustive row, computed from its induction proofs' rows in this run:
// a pass where the init proof, each step proof and the implication passed, and otherwise no
// result, naming the first that did not and why. It is never a failure: a proof that did not pass
// is no counterexample to p, and its own row carries its failure or missing result. A proof the
// run left to the row's next Job leaves p to it too, as its detail ends as the proof's does. The
// row runs no checker, so it leaves no record for a later Job, which computes it again from its
// own proofs' rows.
func (st *searchStages) inductionRow(ctx context.Context, p manifest.Property) report.Row {
	in := p.Induction
	row := report.Row{Model: st.model.ID, Property: p.Name, Stage: "exhaustive", Backend: report.Pipeline,
		Bounds: "induction init=" + in.Init + " steps=" + strings.Join(in.Steps, ",") + " implies=" + in.Implies}
	if st.tlc.unavailable() {
		row.Verdict = st.tlc.javaRequired()
		return row
	}
	for _, name := range in.Proofs() {
		done, ok := st.base.done[[2]string{"exhaustive", name}]
		if !ok {
			row.Verdict = noResult(limitDetail(ctx, fmt.Sprintf("the run checks %s at no stage, so %s has no induction proof to stand on", name, p.Name)))
			return row
		}
		select {
		case <-done:
		default: // The run stopped before the proof's row.
			row.Verdict = noResult(limitDetail(ctx, "interrupted"))
			return row
		}
		if v := st.base.row("exhaustive", name).Verdict; v.Status != verdict.Pass {
			row.Verdict = noResult(strings.TrimSpace(fmt.Sprintf("induction proof %s did not pass: %s %s", name, cmp.Or(v.Status, "no row"), v.Detail)))
			return row
		}
	}
	row.Verdict = verdict.Verdict{Status: verdict.Pass,
		Detail: fmt.Sprintf("holds by induction: its init proof %s, step proofs %s and implication %s passed in this run", in.Init, strings.Join(in.Steps, ", "), in.Implies)}
	return row
}

// faults gives each planted fault of the searched properties its task, and when the rows it reads
// are decided: its property's at each stage that checks it, unless the fault module decides the
// fault, and the unpatched row of each of its additional observations (faults[].checks) in the
// stage the observation names. A task reads those rows when it starts. A fault the fault module
// decides gets a task only for its observations, since its witness decides none of them.
// A check a passing simulation decided reads the simulated row in place of TLC's, as TLC ran none.
// Where early is set it also returns the start of each fault that only TLC checks (startsEarly),
// which its caller runs at once: the fault's task then runs its TLC check on that start.
func (st *searchStages) faults(s *session, tasks faultTasks, ready map[string]<-chan struct{}, early bool) []*faultStart {
	var starts []*faultStart
	for _, f := range st.model.Faults {
		i := slices.IndexFunc(st.props, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			continue
		}
		primary := st.sim == nil || !st.sim.faultModule.decides(f)
		if !primary && len(f.Checks) == 0 {
			continue
		}
		p := st.props[i]
		if stage := cmp.Or(f.Stage, p.Stage); stage != "" && !slices.Contains(st.model.Stages, stage) {
			continue
		}
		ready[f.Name] = st.faultReady(p, f, primary)
		var start *faultStart
		if early && primary && st.startsEarly(p, f) {
			start = &faultStart{s: s, model: st.model.Model, fault: f, q: st.tlc.forProperty(p), done: make(chan struct{})}
			starts = append(starts, start)
		}
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			var tree func() (string, error)
			var remove func()
			if start != nil {
				idle(ctx, start.done) // Its tree and its TLC check's transpile, begun earlier.
				tree, remove = start.tree, start.remove
			} else {
				tree, remove = s.patchedTree(ctx, st.model.Model, f)
			}
			defer remove()
			var checks []faultCheck
			if primary {
				simulated, exhaustive := st.base.row("simulate", p.Name), st.base.row("exhaustive", p.Name)
				if st.tlc != nil && p.ChecksStage("exhaustive") && st.settledInSimulation(p) {
					exhaustive = simulated
				}
				var eligible []faultSearch
				if st.sim != nil && manifest.SimulatesFault(p, f) {
					eligible = append(eligible, faultSearch{st.sim.forProperty(p), simulated.Verdict})
				}
				if st.tlc != nil && p.ChecksStage("exhaustive") && f.Stage != "simulate" {
					eligible = append(eligible, faultSearch{st.tlc.forProperty(p), exhaustive.Verdict})
				}
				checks = s.quintFault(ctx, st.model.Model, p, f, eligible, st.backed(p), tree, start)
				if len(eligible) == 0 {
					return checks // The run runs the fault in no stage, so it observes nothing for it.
				}
			}
			// A primary detection, simulated or not, settles no observation: each runs.
			for _, c := range f.Checks {
				if interruptErr(ctx) != nil {
					break
				}
				row, used := st.observation(ctx, f, c, tree)
				checks = append(checks, faultCheck{row, used})
			}
			return checks
		}
	}
	return starts
}

// startsEarly reports a fault whose primary detection only TLC checks here, as the task's eligible
// searches name them: that check runs whenever its baseline passed, so its tree and its transpile
// need not wait for the baseline. A fault the simulator also checks may be caught there, before
// TLC, and an Apalache check, or a check without Java, transpiles nothing.
func (st *searchStages) startsEarly(p manifest.Property, f manifest.Fault) bool {
	if st.tlc == nil || !p.ChecksStage("exhaustive") || f.Stage == "simulate" || st.sim != nil && manifest.SimulatesFault(p, f) {
		return false
	}
	q := st.tlc.forProperty(p)
	return !q.unavailable() && !q.call.Bounded()
}

// faultReady is closed once every row fault f reads is decided: its property p's, where the fault's
// primary detection runs here, and each observed property's unpatched row in its stage.
func (st *searchStages) faultReady(p manifest.Property, f manifest.Fault, primary bool) <-chan struct{} {
	var waits []<-chan struct{}
	if primary {
		waits = append(waits, st.decided(p))
	}
	for _, c := range f.Checks {
		if done, ok := st.base.done[[2]string{c.Stage, c.Property}]; ok {
			waits = append(waits, done)
		}
	}
	all := make(chan struct{})
	go func() {
		defer close(all)
		for _, wait := range waits {
			<-wait
		}
	}()
	return all
}

// observation checks the additional observation c of fault f in f's patched tree, once its
// property's unpatched row in c's stage has passed. A property the run does not check there, or
// whose unpatched row did not pass, gives the observation no result naming why: an observation is
// never dropped, and never valid without its baseline.
func (st *searchStages) observation(ctx context.Context, f manifest.Fault, c manifest.Check, tree func() (string, error)) (report.Row, report.Usage) {
	unread := func(detail string) (report.Row, report.Usage) {
		return report.Row{Model: st.model.ID, Property: c.Property, Fault: f.Name, Stage: c.Stage, Backend: report.Pipeline,
			Verdict: noResult(limitDetail(ctx, detail)), Observation: true}, report.Usage{}
	}
	i := slices.IndexFunc(st.props, func(p manifest.Property) bool { return p.Name == c.Property })
	if i < 0 {
		return unread(fmt.Sprintf("the run checks %s at no stage, so the fault's observation of it has no unpatched row to stand on", c.Property))
	}
	p, q := st.props[i], st.sim
	if c.Stage == "exhaustive" {
		q = st.tlc
	}
	if q == nil || !p.ChecksStage(c.Stage) {
		return unread(fmt.Sprintf("the run has no %s check of %s, so the fault's observation of it there has no unpatched row to stand on", c.Stage, p.Name))
	}
	q = q.forProperty(p)
	held := func(v verdict.Verdict) (report.Row, report.Usage) {
		row := q.row(p.Name, "fault", q.ownTimeout(p, f), v)
		row.Fault, row.Observation = f.Name, true
		return row, report.Usage{}
	}
	switch {
	case limitDetail(ctx, "") != "":
		return held(noResult(limitDetail(ctx, "")))
	case q.unavailable():
		return held(q.javaRequired())
	case st.base.row(c.Stage, p.Name).Verdict.Status != verdict.Pass:
		// A baseline the run left to the row's next Job leaves the observation to it too.
		if detail, ok := q.leftToNextJob(st.base.row(c.Stage, p.Name).Verdict); ok {
			return held(noResult(detail))
		}
		return held(noResult(fmt.Sprintf("unpatched %s did not pass in %s", p.Name, c.Stage)))
	}
	patched, err := tree()
	if err != nil {
		row, _ := held(verdict.Verdict{})
		return faultTreeError(ctx, row, err)[0], report.Usage{}
	}
	return measure(ctx, func(ctx context.Context) report.Row { return q.observe(ctx, patched, p, f, c) })
}
