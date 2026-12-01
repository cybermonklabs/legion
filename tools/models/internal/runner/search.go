package runner

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	// backed, on a simulation that TLC follows, says whether a simulated trace decides a property.
	backed func(manifest.Property) bool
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
	q.bounds = b
	q.backend = fmt.Sprintf("TLC (Apalache %s, quint %s)", apalache, s.env["QUINT_VERSION"])
	q.limits = fmt.Sprintf("workers=%s heap=%s", b.Workers, b.Heap)
	return q, nil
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
// transpiled TLA+ file in the exhaustive stage. An exhaustive check's timeout bounds its TLC run;
// the transpile its entry shares has shared, a bound of the entry and not of the check that
// happens to run it, and its time is charged to that check alone.
func (q *search) capture(ctx context.Context, cwd, file, module string, c check, timeout string, shared time.Duration) (checker.Output, string) {
	if ctx.Err() != nil {
		return checker.Output{Code: -1, Problem: limitDetail(ctx, "interrupted")}, ""
	}
	if q.tlc() {
		m, transpile, err := q.session.transpiled(ctx, q, cwd, file, module, shared)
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
	out := q.session.capture(ctx, checker.Command{Args: args, Dir: cwd, Env: q.env, Timeout: checker.Timeout})
	if limitBeforeStart(ctx, out) {
		seed = ""
	}
	return out, seed
}

func (q *search) run(ctx context.Context, tree string, c check, kind, own string) (checker.Output, string) {
	dir := filepath.Join(tree, q.model.Dir)
	return q.capture(ctx, dir, filepath.Join(dir, q.file), q.module, c, q.timeout(kind, own), q.entryBound(kind, own))
}

func parseBound(timeout string) time.Duration {
	bound, _ := time.ParseDuration(timeout) // The manifest validates every bound it holds.
	return bound
}

// entryBound is the bound of the transpile the checks of one entry share: the largest bound among
// the checks this run makes on it, so which check reaches the transpile first decides none of
// them. A fault patches a tree of its own, whose entry no other check reads, so its own bound is
// the bound of its transpile.
func (q *search) entryBound(kind, own string) time.Duration {
	bound := parseBound(q.timeout(kind, own))
	if kind == "fault" {
		return bound
	}
	for _, p := range q.model.Properties {
		if p.GoTest != "" || !p.ChecksAt(q.options.Depth) || !p.ChecksStage(q.stage) {
			continue
		}
		if entry := q.bounds.Entry(q.model.Quint, q.stage, p); entry.Main != q.file || entry.Module != q.module {
			continue
		}
		bound = max(bound, parseBound(q.timeout(searchKind(p), p.Timeout)))
		if p.Kind == "hold" && !p.Temporal {
			bound = max(bound, parseBound(q.timeout("hold", ""))) // The one run of the combined holds.
		}
	}
	return bound
}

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
	return verdict.Verdict{Status: verdict.NotRun, Detail: buildjob.Instructions(q.model.ID, q.options.Depth)}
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
// same entry can decide it.
type searchStages struct {
	model                 selection.Model
	props                 []manifest.Property
	sim, tlc              *search
	tree                  string
	backed                func(manifest.Property) bool
	simulated, exhaustive map[string]report.Row
	simulatedDone         chan struct{}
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
	st := &searchStages{model: m, props: props, sim: sim, tlc: tlc, simulatedDone: make(chan struct{}), backed: backed}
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

// decidedInSimulation reports a simulated pass that needs no exhaustive result.
func (st *searchStages) decidedInSimulation(p manifest.Property) bool {
	row, ok := st.simulated[p.Name]
	return ok && row.Verdict.Status == verdict.Pass && !row.AwaitingTLC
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
	defer close(st.simulatedDone)
	if st.sim == nil {
		return nil
	}
	checks := slices.DeleteFunc(slices.Clone(st.props), func(p manifest.Property) bool { return !p.ChecksStage("simulate") })
	st.simulated = on(st.sim, c).baseline(ctx, st.tree, checks, st.tlc != nil, nil)
	return interruptErr(ctx)
}

func (st *searchStages) exhaustiveStage(ctx context.Context, c *session) error {
	if st.tlc == nil {
		for _, p := range st.props {
			if err := interruptErr(ctx); err != nil {
				return err
			}
			if p.Temporal {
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
	needs := func(p manifest.Property) func() bool {
		if !st.simulationDecides(p) {
			return nil
		}
		return func() bool {
			<-st.simulatedDone
			return !st.decidedInSimulation(p)
		}
	}
	st.exhaustive = on(st.tlc, c).baseline(ctx, st.tree, checks, false, needs)
	return interruptErr(ctx)
}

// faults gives each planted fault of the searched properties its task, once both stages ended.
func (st *searchStages) faults(s *session, tasks faultTasks) {
	if st.tlc != nil {
		for _, p := range st.props {
			if st.simulationDecides(p) && p.ChecksStage("exhaustive") && st.decidedInSimulation(p) {
				st.exhaustive[p.Name] = st.simulated[p.Name]
			}
		}
	}
	for _, f := range st.model.Faults {
		i := slices.IndexFunc(st.props, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			continue
		}
		p := st.props[i]
		if stage := cmp.Or(f.Stage, p.Stage); stage != "" && !slices.Contains(st.model.Stages, stage) {
			continue // The run's --stage leaves out the one stage this fault runs in.
		}
		var eligible []faultSearch
		if st.sim != nil && p.ChecksStage("simulate") && f.Stage != "exhaustive" && p.Kind != "witness" {
			eligible = append(eligible, faultSearch{st.sim.forProperty(p), st.simulated[p.Name].Verdict})
		}
		if st.tlc != nil && p.ChecksStage("exhaustive") && f.Stage != "simulate" {
			eligible = append(eligible, faultSearch{st.tlc.forProperty(p), st.exhaustive[p.Name].Verdict})
		}
		tasks[f.Name] = func(ctx context.Context) []report.Row {
			return s.quintFault(ctx, st.model.Model, p, f, eligible, st.backed(p))
		}
	}
}
