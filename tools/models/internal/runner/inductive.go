package runner

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/buildjob"
	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// inductive is a depth's inductive stage: `quint verify --inductive-invariant` checks that the
// invariant holds in every initial state, that every step from a state where it holds keeps it, and
// that it implies each listed hold (quint/src/verify.ts:269-331 at v0.35.0), so each hold holds in
// every reachable state. One check on the baseline tree decides the holds, and one on each planted
// fault's patched tree shows whether the check notices the fault.
//
// Each check starts an Apalache server of its own, at the stage's heap, only once it holds its
// slot of the --jobs pool, and stops it when it ends; the stage runs its checks one at a time. So at
// most one inductive heap is in use at once, apart from the run's transpile server.
type inductive struct {
	model           manifest.Model
	bounds          manifest.Inductive
	file, module    string
	holds           []manifest.Property // The selected holds the stage decides, in manifest order.
	faults          []manifest.Fault    // The faults it checks on their patched trees, in manifest order.
	backend, limits string
	saved           string // Where it saves each check's output, once it has saved one.
}

// newInductive prepares the stage where the run checks a selected inductive hold at this depth:
// with every row where it selects the stage, and the baseline alone where it selects exhaustive,
// as the base of the hold's faults' TLC searches.
func (s *session) newInductive(ctx context.Context, m selection.Model, d manifest.Depth, props []manifest.Property) (*inductive, error) {
	if d.Inductive == nil || !m.RunsInductive(s.options.Depth) {
		return nil, nil
	}
	ind := &inductive{model: m.Model, bounds: *d.Inductive}
	for _, p := range props {
		if p.ChecksStage("inductive") {
			ind.holds = append(ind.holds, p)
		}
	}
	if slices.Contains(m.Stages, "inductive") && d.Inductive.Faults {
		for _, f := range m.Faults {
			if slices.ContainsFunc(ind.holds, func(p manifest.Property) bool { return p.Name == f.Violates }) {
				ind.faults = append(ind.faults, f)
			}
		}
	}
	apalache, err := s.apalacheVersion(ctx)
	if err != nil {
		return nil, err
	}
	entry := d.Inductive.Entry(m.Quint)
	ind.file, ind.module = entry.Main, entry.Module
	ind.backend = fmt.Sprintf("Apalache %s (quint %s)", apalache, s.env["QUINT_VERSION"])
	ind.limits = fmt.Sprintf("invariant=%s heap=%s timeout=%s", ind.bounds.Invariant, ind.bounds.Heap, ind.bounds.Timeout)
	return ind, nil
}

func (ind *inductive) checks(f manifest.Fault) bool {
	return slices.ContainsFunc(ind.faults, func(g manifest.Fault) bool { return g.Name == f.Name })
}

func (ind *inductive) row(property, fault string, v verdict.Verdict) report.Row {
	return report.Row{Model: ind.model.ID, Property: property, Fault: fault, Stage: "inductive", Verdict: v, Backend: ind.backend,
		Bounds: ind.limits + " main=" + ind.file + " module=" + ind.module}
}

func (ind *inductive) javaRequired(s *session) verdict.Verdict {
	return verdict.Verdict{Status: verdict.NotRun, Detail: buildjob.Instructions(ind.model.ID, s.options.Depth, "inductive")}
}

// inductiveStage runs the stage's checks one at a time: the baseline, which decides each hold as
// soon as it ends, then each fault's check, in manifest order. Ctrl-C records only the checks that
// finished before it.
func (st *searchStages) inductiveStage(ctx context.Context, c *session) error {
	defer st.base.finish("inductive")
	ind := st.ind
	if ind == nil {
		return nil
	}
	base := ind.baseline(ctx, c, st.tree)
	for _, row := range base {
		c.record(row)
		st.base.decide("inductive", row.Property, &row)
	}
	for _, f := range ind.faults {
		if err := interruptErr(ctx); err != nil {
			return err
		}
		i := slices.IndexFunc(base, func(row report.Row) bool { return row.Property == f.Violates })
		ind.fault(ctx, c, f, base[i].Verdict)
	}
	return interruptErr(ctx)
}

// baseline checks the unpatched model and gives each hold's row, or none where an interrupt cut
// the check short.
func (ind *inductive) baseline(ctx context.Context, s *session, tree string) []report.Row {
	rows := make([]report.Row, 0, len(ind.holds))
	if !s.java {
		for _, p := range ind.holds {
			rows = append(rows, ind.row(p.Name, "", ind.javaRequired(s)))
		}
		return rows
	}
	out, used := measure(ctx, func(ctx context.Context) checker.Output { return ind.check(ctx, s, tree) })
	if interruptErr(ctx) != nil && out.Incomplete() {
		return nil
	}
	s.time(ind.model.ID, "inductive", ind.limits, out.Elapsed, used)
	verdicts := verdict.Inductive(out, ind.bounds.Invariant, names(ind.holds))
	saved := ind.save(s, "baseline", out)
	for _, p := range ind.holds {
		v := verdicts[p.Name]
		if v.Status == verdict.Fail {
			v.Detail += saved
		}
		row := ind.row(p.Name, "", v)
		row.Elapsed = out.Elapsed
		rows = append(rows, row)
	}
	return rows
}

// fault checks the invariant on a fault's patched tree, once its hold's unpatched row passed: the
// fault is caught when the check fails in any phase, and escaped when it passes.
func (ind *inductive) fault(ctx context.Context, s *session, f manifest.Fault, base verdict.Verdict) {
	row := ind.row(f.Violates, f.Name, verdict.Verdict{})
	var used report.Usage
	switch {
	case !s.java:
		row.Verdict = ind.javaRequired(s)
	case limitDetail(ctx, "") != "":
		row.Verdict = noResult(limitDetail(ctx, ""))
	case base.Status != verdict.Pass:
		row.Verdict = noResult(unpatched)
	default:
		row, used = measure(ctx, func(ctx context.Context) report.Row {
			tree, err := s.faultTree(ctx, ind.model, f, treeOptions{})
			if err != nil {
				return faultTreeError(ctx, row, err)[0]
			}
			defer os.RemoveAll(tree)
			out := ind.check(ctx, s, tree)
			row.Elapsed = out.Elapsed
			verdicts := verdict.Inductive(out, ind.bounds.Invariant, names(ind.holds))
			saved := ind.save(s, f.Name, out)
			failed := slices.IndexFunc(ind.holds, func(p manifest.Property) bool { return verdicts[p.Name].Status == verdict.Fail })
			switch {
			case verdicts[f.Violates].Status == verdict.Fail:
				row.Verdict = verdict.Verdict{Status: verdict.Pass, Detail: "caught: " + verdicts[f.Violates].Detail}
			case failed >= 0:
				row.Verdict = verdict.Verdict{Status: verdict.Pass, Detail: "caught: " + verdicts[ind.holds[failed].Name].Detail}
			case verdicts[f.Violates].Status == verdict.Pass:
				row.Verdict = verdict.Verdict{Status: verdict.Fail, Detail: "the inductive check did not notice the fault" + saved}
			default:
				row.Verdict = verdicts[f.Violates]
			}
			return row
		})
		if interruptErr(ctx) != nil && row.Verdict.Status == verdict.NoResult {
			return
		}
	}
	s.time(ind.model.ID, "inductive fault "+f.Name, ind.limits, row.Elapsed, used)
	s.record(row)
}

func names(props []manifest.Property) []string {
	out := make([]string, len(props))
	for i, p := range props {
		out[i] = p.Name
	}
	return out
}

func (ind *inductive) check(ctx context.Context, s *session, tree string) checker.Output {
	flags := append([]string{"--inductive-invariant", ind.bounds.Invariant, "--invariants"}, names(ind.holds)...)
	return ind.verify(ctx, s, tree, flags)
}

// verify runs one check within the inductive bound. It starts its own Apalache server once the
// check holds a slot; both the server startup and Quint's command use the same deadline.
func (ind *inductive) verify(ctx context.Context, s *session, tree string, flags []string) checker.Output {
	release, out := s.holdSlots(ctx, 1, true)
	if release == nil {
		return out
	}
	defer release()
	limit := parseBound(ind.bounds.Timeout)
	deadline := time.Now().Add(limit)
	work, err := os.MkdirTemp(s.work, "apalache-") // The launcher writes tmp/ and _apalache-out/ here.
	if err != nil {
		return checker.Output{Code: -1, Problem: err.Error()}
	}
	defer os.RemoveAll(work)
	start := s.StartServer
	if start == nil {
		start = startApalache
	}
	env := maps.Clone(s.env)
	env["JVM_ARGS"] = strings.TrimSpace(env["JVM_ARGS"] + " -Xmx" + ind.bounds.Heap + " -Xss16m " + statisticsOptInDomain)
	launcher := filepath.Join(s.env["QUINT_HOME"], "apalache-dist-"+s.apalache, "apalache", "bin", "apalache-mc")
	waited, cancel := context.WithDeadline(ctx, deadline)
	proc, err := start(waited, checker.Command{Args: []string{launcher, "server", "--port=0"}, Dir: work, Env: env}, 0)
	late := waited.Err() != nil
	cancel()
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return checker.Output{Code: -1, Problem: limitDetail(ctx, checker.Interrupted)}
		case late:
			return checker.Output{Code: -1, Problem: fmt.Sprintf("no Apalache server accepted a connection within the inductive bound of %gs: %s", limit.Seconds(), err), Timeout: limit}
		}
		return checker.Output{Code: -1, Problem: "the Apalache server started with --port=0: " + err.Error()}
	}
	defer func() { addCPU(ctx, proc.Stop()) }()
	if proc.Port() <= 0 {
		return checker.Output{Code: -1, Problem: fmt.Sprintf("the Apalache server (pid %d, started with --port=0) reported no assigned port", proc.Pid())}
	}
	dir := filepath.Join(tree, ind.model.Dir)
	args := append([]string{s.env["QUINT"], "verify", filepath.Join(dir, ind.file), "--main", ind.module}, flags...)
	args = append(args, "--apalache-version", s.apalache, fmt.Sprintf("--server-endpoint=%s:%d", serverHost, proc.Port()), "--verbosity=3")
	out = s.captureHeld(ctx, checker.Command{Args: args, Dir: dir, Env: s.env, Timeout: limit, Deadline: deadline})
	if out.Problem == "" && out.Code != 0 && proc.Exited() {
		out.Problem = fmt.Sprintf("%s exited (%s): %s", serverName(proc), proc.Exit(), proc.Tail())
	}
	return out
}

// save writes a check's output as inductive-<model>-<name>.out beside --report, or, without a
// report, in a directory of its own under the system temporary directory, and returns what a FAIL
// row's detail ends with: the path, or why the output was not saved. A check that never started
// saves nothing.
func (ind *inductive) save(s *session, name string, out checker.Output) string {
	if out.Elapsed == nil {
		return ""
	}
	if ind.saved == "" {
		dir, err := outputDir(s.options.Report)
		if err != nil {
			return "; could not save the output: " + manifest.OneLine(err.Error())
		}
		ind.saved = dir
	}
	path := filepath.Join(ind.saved, "inductive-"+ind.model.ID+"-"+name+".out")
	if err := os.WriteFile(path, []byte(out.Text), 0o666); err != nil {
		return "; could not save the output: " + manifest.OneLine(err.Error())
	}
	return "; output: " + path
}

func outputDir(report string) (string, error) {
	if report == "" {
		return os.MkdirTemp("", "legion-models-inductive-")
	}
	dir, err := filepath.Abs(filepath.Dir(report))
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return dir, nil
}

// CI discharges the three obligations separately. The depth's unsplit verifier stays
// responsible for ad-hoc and deep checks, including inductive checks of patched models.
func (s *session) ciInductiveObligation(ctx context.Context, m selection.Model, d manifest.Depth) error {
	ind, err := s.newInductive(ctx, m, d, m.Properties)
	if err != nil {
		return err
	}
	leg := m.Leg
	var init, step, steps, detail string
	var properties []string
	interpret := func(v verdict.Verdict) verdict.Verdict {
		switch {
		case v.Status == verdict.Pass:
			v.Detail = "proved: " + detail
		case v.Counterexample:
			v.Detail = "refuted: " + detail
		}
		return v
	}
	switch leg.Obligation {
	case manifest.ObligationInit:
		init, step, steps = "init", "init", "0"
		properties = []string{ind.bounds.Invariant}
		detail = ind.bounds.Invariant + " holds initially"
	case manifest.ObligationFalseInit:
		init, step, steps = "init", "init", "0"
		properties = []string{"false"}
		interpret = func(v verdict.Verdict) verdict.Verdict {
			switch {
			case v.Counterexample:
				return verdict.Verdict{Status: verdict.Pass, Detail: "caught: false fails in an initial state"}
			case v.Status == verdict.Pass:
				return verdict.Verdict{Status: verdict.Fail, Detail: "false-init control found no initial counterexample"}
			default:
				return v
			}
		}
	case manifest.ObligationPreserve:
		init, step, steps = "proofAssume", leg.Step, "1"
		properties = []string{ind.bounds.Invariant}
		detail = leg.Step + " preserves " + ind.bounds.Invariant
	case manifest.ObligationImplies:
		init, step, steps = "proofAssume", "init", "0"
		properties = names(ind.holds)
		detail = "implication from " + ind.bounds.Invariant + " to " + leg.Name + "'s holds"
	default:
		return fmt.Errorf("unknown inductive obligation %q", leg.Obligation)
	}
	ind.limits += fmt.Sprintf(" part=%s init=%s step=%s steps=%s", leg.Name, init, step, steps)
	var v verdict.Verdict
	var elapsed *time.Duration
	if !s.java {
		v = ind.javaRequired(s)
	} else {
		tree, err := s.quintTree(ctx, m.Model, treeOptions{})
		if err != nil {
			return err
		}
		defer s.removeTree(tree)
		flags := append([]string{"--init", init, "--step", step, "--max-steps", steps, "--invariants"}, properties...)
		out, used := measure(ctx, func(ctx context.Context) checker.Output { return ind.verify(ctx, s, tree, flags) })
		elapsed = out.Elapsed
		s.time(m.ID, "inductive", ind.limits, elapsed, used)
		saved := ind.save(s, leg.Name, out)
		v = interpret(verdict.InductiveObligation(out))
		if v.Status == verdict.Fail {
			v.Detail += saved
		}
	}
	if leg.Obligation != manifest.ObligationImplies || v.Status != verdict.Pass {
		row := ind.row("", "", v)
		row.Elapsed = elapsed
		s.record(row)
	} else {
		for _, p := range ind.holds {
			row := ind.row(p.Name, "", v)
			row.Verdict.Detail = "proved: " + ind.bounds.Invariant + " implies " + p.Name
			row.Elapsed = elapsed
			s.record(row)
		}
	}
	return interruptErr(ctx)
}
