package runner

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A faultCheck is one row of a planted fault with what the check that gave it used. One fault can
// give two rows, the simulator's and TLC's, and each check is metered on its own, from its start.
type faultCheck struct {
	row  report.Row
	used report.Usage
}

type faultTask func(context.Context) []faultCheck
type faultTasks map[string]faultTask

// oneCheck runs a fault task that is a single check under a meter of its own, from its start.
func oneCheck(ctx context.Context, check func(context.Context) []report.Row) []faultCheck {
	rows, used := measure(ctx, check)
	checks := make([]faultCheck, 0, len(rows))
	for _, row := range rows {
		checks = append(checks, faultCheck{row, used})
	}
	return checks
}

// unmetered gives rows that no check produced, so they carry no usage.
func unmetered(rows ...report.Row) []faultCheck {
	checks := make([]faultCheck, 0, len(rows))
	for _, row := range rows {
		checks = append(checks, faultCheck{row: row})
	}
	return checks
}

func unfinishedChecks(checks []faultCheck) bool {
	return len(checks) == 0 || slices.ContainsFunc(checks, func(c faultCheck) bool { return c.row.Verdict.Status == verdict.NoResult })
}

func faultConcurrency(jobs, workers, tasks int) int {
	return min(tasks, max(1, jobs/workers))
}

// runFaultsWhenReady checks the planted faults that have a task, each once ready closes for it,
// and records them in manifest order.
func (s *session) runFaultsWhenReady(ctx context.Context, m manifest.Model, tasks faultTasks, ready map[string]<-chan struct{}, workers int) {
	var ordered []faultTask
	var when []<-chan struct{}
	for _, f := range m.Faults {
		if task := tasks[f.Name]; task != nil {
			ordered, when = append(ordered, task), append(when, ready[f.Name])
		}
	}
	runCheckPoolWhenReady(ctx, s.options.Jobs, workers, when, nil, func(ctx context.Context, i int) []faultCheck {
		return ordered[i](ctx)
	}, unfinishedChecks, s.recordFaultChecks(m))
}

// recordFaultChecks records a fault's rows, each with its own usage; the pool's spans the whole
// task, its waits and tree included.
func (s *session) recordFaultChecks(m manifest.Model) func(int, []faultCheck, report.Usage) {
	return func(_ int, checks []faultCheck, _ report.Usage) {
		for _, c := range checks {
			c.used.Go = c.row.Go
			s.time(m.ID, c.row.Stage+" fault "+c.row.Fault, c.row.Bounds, c.row.Elapsed, c.used)
			s.record(c.row)
		}
	}
}

// runFaults checks the planted faults that have a task, and records them in manifest order. It
// starts the faults waits names after every other, so a fault that waits for a baseline holds no
// pool worker another fault could have run in.
func (s *session) runFaults(ctx context.Context, m manifest.Model, tasks faultTasks, workers int, waits map[string]bool) {
	ordered := make([]faultTask, 0, len(tasks))
	var ready, later []int
	for _, f := range m.Faults {
		if task := tasks[f.Name]; task != nil {
			if waits[f.Name] {
				later = append(later, len(ordered))
			} else {
				ready = append(ready, len(ordered))
			}
			ordered = append(ordered, task)
		}
	}
	if len(ordered) == 0 {
		return
	}
	runCheckPoolInOrder(ctx, s.options.Jobs, workers, len(ordered), append(ready, later...), func(ctx context.Context, i int) []faultCheck {
		return ordered[i](ctx)
	}, unfinishedChecks, s.recordFaultChecks(m))
}

func (s *session) faultTree(ctx context.Context, m manifest.Model, f manifest.Fault, opts treeOptions) (string, error) {
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	if opts.patched == nil {
		var err error
		opts.patched, err = manifest.PatchPaths(filepath.Join(s.Root, f.Patch))
		if err != nil {
			return "", err
		}
	}
	if refusal := manifest.AbsoluteLinkRefusal(s.Root, opts.patched); refusal != "" {
		return "", errors.New("fault patch " + refusal)
	}
	opts.fault = f.Patch
	return s.tree(ctx, m, opts)
}

func faultError(row report.Row, detail string) []report.Row {
	row.Verdict, row.Elapsed = noResult(manifest.OneLine(detail)), nil
	return []report.Row{row}
}

func faultTreeError(ctx context.Context, row report.Row, err error) []report.Row {
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Seed = ""
		return faultError(row, detail)
	}
	if ctx.Err() != nil {
		return faultError(row, "interrupted")
	}
	return faultError(row, err.Error())
}

const unpatched = "unpatched property did not pass"

type faultSearch struct {
	*search
	base verdict.Verdict
}

// patchedTree is fault f's one patched tree, made on the first call, which every check of the
// fault runs in, and remove, which removes it with the TLA+ transpiled from it.
func (s *session) patchedTree(ctx context.Context, m manifest.Model, f manifest.Fault) (tree func() (string, error), remove func()) {
	var made bool
	var dir string
	var err error
	return func() (string, error) {
		if !made {
			made = true
			dir, err = s.faultTree(ctx, m, f, treeOptions{})
		}
		return dir, err
	}, func() { s.removeTree(dir) }
}

// A faultStart begins a fault's TLC check before the baselines the fault reads are decided: it
// makes the fault's patched tree and transpiles the check's entry there, on one slot, in line as a
// transpile, under the check's own meter. The fault's task still starts once its baselines are
// decided, and so does its TLC run; the task waits for the start having given its turn of the
// faults' pool back (idle), and its TLC check's time, CPU and span begin with the transpile, which so
// counts once, in the check's row.
type faultStart struct {
	s     *session
	model manifest.Model
	fault manifest.Fault
	q     *search // The fault's TLC check, from its property's entry.
	done  chan struct{}

	// run sets these before it closes done.
	tree   func() (string, error)
	remove func()
	meter  *meter
	began  time.Time
	out    checker.Output // The transpile's.
}

// run makes the fault's tree and transpiles the TLC check's entry in it. The tree is the fault's,
// not the check's, as it is for a fault that begins no sooner, so the check's meter starts after
// it. A tree it cannot make is the task's to report, which reads the same error from the tree.
func (fs *faultStart) run(ctx context.Context) {
	defer close(fs.done)
	tree, remove := fs.s.patchedTree(ctx, fs.model, fs.fault)
	fs.tree, fs.remove = tree, sync.OnceFunc(remove)
	dir, err := tree()
	ctx, fs.meter = metered(ctx)
	fs.began = time.Now()
	if err != nil {
		return
	}
	cwd := filepath.Join(dir, fs.model.Dir)
	_, fs.out, _ = fs.s.transpiled(ctx, fs.q, cwd, filepath.Join(cwd, fs.q.file), fs.q.module, fs.q.transpileBound())
	addTranspile(ctx, fs.out.Elapsed)
}

// measure runs the rest of the fault's TLC check under the meter its start began: the row gives
// the transpile's time beside its own, and the usage runs from the start. Without a start it
// measures the check alone, from now.
func (fs *faultStart) measure(ctx context.Context, check func(context.Context) report.Row) (report.Row, report.Usage) {
	if fs == nil {
		return measure(ctx, check)
	}
	row := check(context.WithValue(ctx, meterKey{}, fs.meter))
	row.Elapsed = checker.Elapsed(fs.out, checker.Output{Elapsed: row.Elapsed})
	return row, fs.meter.usage(since(fs.began))
}

// charge gives the row of a TLC check that ran no TLC the transpile its start ran. Without a
// start the check ran nothing, and its row carries no usage.
func (fs *faultStart) charge(ctx context.Context, row report.Row) (report.Row, report.Usage) {
	if fs == nil {
		return row, report.Usage{}
	}
	return fs.measure(ctx, func(context.Context) report.Row { return row })
}

// quintFault checks fault f's primary detection, its property p, in the stages searches names,
// in f's patched tree. start, where set, began the TLC check before the baselines were decided.
func (s *session) quintFault(ctx context.Context, m manifest.Model, p manifest.Property, f manifest.Fault, searches []faultSearch, backed bool, patched func() (string, error), start *faultStart) []faultCheck {
	if len(searches) == 0 {
		v := verdict.Verdict{Status: verdict.NotRun, Detail: "fault requires exhaustive"}
		if detail := limitDetail(ctx, ""); detail != "" {
			v = noResult(detail)
		}
		return unmetered(report.Row{Model: m.ID, Property: p.Name, Fault: f.Name, Stage: "exhaustive", Backend: report.Pipeline,
			Verdict: v})
	}
	var tree string
	for _, q := range searches {
		if !q.unavailable() && q.base.Status == verdict.Pass && limitDetail(ctx, "") == "" {
			var err error
			tree, err = patched()
			if err != nil {
				if limitDetail(ctx, "") != "" {
					break // Emit every unfinished stage below.
				}
				row := q.row(p.Name, "fault", q.ownTimeout(p, f), verdict.Verdict{})
				row.Fault = f.Name
				return unmetered(faultTreeError(ctx, row, err)...)
			}
			break
		}
	}
	follows := len(searches) == 2
	var checks []faultCheck
	for _, q := range searches {
		if interruptErr(ctx) != nil {
			break
		}
		began := start
		if !q.tlc() {
			began = nil
		}
		var row report.Row
		var used report.Usage
		switch {
		case limitDetail(ctx, "") != "":
			row = q.row(p.Name, "fault", q.ownTimeout(p, f), noResult(limitDetail(ctx, "")))
			row.Fault = f.Name
			row, used = began.charge(ctx, row)
		case q.unavailable() || q.base.Status == verdict.Pass:
			row, used = began.measure(ctx, func(ctx context.Context) report.Row {
				return q.one(ctx, tree, p, "fault", f, !q.tlc() && f.Stage != "simulate")
			})
		case !q.tlc() && follows && q.base.Status == verdict.Deferred:
			continue
		default:
			// A baseline the run left to the row's next Job leaves the fault to it too.
			detail, ok := s.leftToNextJob(q.base)
			if !ok {
				detail = unpatched
			}
			row = q.row(p.Name, "fault", q.ownTimeout(p, f), noResult(detail))
			row.Fault = f.Name
			row, used = began.charge(ctx, row)
		}
		if follows && !q.tlc() {
			row = deferSample(row)
		}
		checks = append(checks, faultCheck{row, used})
		if !q.tlc() && backed && row.Verdict.Status == verdict.Pass {
			break
		}
	}
	return checks
}

func (s *session) leanFault(ctx context.Context, m manifest.Model, p manifest.Property, f manifest.Fault, warm, backend string, passed bool) []report.Row {
	row := report.Row{Model: m.ID, Property: p.Name, Fault: f.Name, Stage: "axioms", Backend: backend, Bounds: "none"}
	if !passed || limitDetail(ctx, "") != "" {
		return faultError(row, limitDetail(ctx, unpatched))
	}
	tree, err := s.faultTree(ctx, m, f, treeOptions{lean: true, axioms: true, warm: warm})
	if err != nil {
		return faultTreeError(ctx, row, err)
	}
	defer os.RemoveAll(tree)
	dir := filepath.Join(tree, m.Dir)
	out, build, _, env, err := s.leanBuild(ctx, m, dir)
	if interruptErr(ctx) != nil {
		return nil
	}
	if err != nil {
		return faultError(row, err.Error())
	}
	if build.Status != verdict.Pass {
		v := verdict.TheoremBuild(out, build, p.Theorem)
		row.Stage, row.Verdict, row.Elapsed = "build", verdict.Fault(v), out.Elapsed
	} else {
		axioms := s.leanAxioms(ctx, m, tree, env)
		row.Verdict, row.Elapsed = verdict.Fault(verdict.Axioms(axioms, p.Theorem)), checker.Elapsed(out, axioms)
	}
	return []report.Row{row}
}

func (s *session) goFault(ctx context.Context, m manifest.Model, f manifest.Fault, test manifest.GoTest, exe, warm string, depth manifest.Depth, row report.Row) []report.Row {
	row.Fault, row.Elapsed, row.Go = f.Name, nil, nil
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Seed = ""
		return faultError(row, detail)
	}
	if row.Verdict.Status != verdict.Pass {
		return faultError(row, unpatched)
	}
	patched, err := manifest.PatchPaths(filepath.Join(s.Root, f.Patch))
	if err != nil {
		return faultError(row, err.Error())
	}
	rebuild := false
	if exe != "" {
		for p := range patched {
			if manifest.Within(m.Dir, p) {
				rebuild = true
				break
			}
		}
	}
	if !rebuild {
		warm = ""
	}
	tree, err := s.faultTree(ctx, m, f, treeOptions{test: &test, warm: warm, patched: patched})
	if err != nil {
		return faultTreeError(ctx, row, err)
	}
	defer os.RemoveAll(tree)
	var buildOut checker.Output
	if rebuild {
		var build verdict.BuildResult
		buildOut, build, exe, _, err = s.leanBuild(ctx, m, filepath.Join(tree, m.Dir))
		if interruptErr(ctx) != nil {
			return nil
		}
		if err != nil {
			return faultError(row, err.Error())
		}
		if build.Status != verdict.Pass {
			row.Verdict, row.Elapsed = verdict.Verdict{Status: verdict.NoResult, Detail: cmp.Or(buildOut.Problem, "faulted Lean build did not pass"), Trace: build.Trace}, buildOut.Elapsed
			if limitDetail(ctx, "") != "" {
				row.Seed = ""
			}
			return []report.Row{row}
		}
	}
	row, err = s.goInTree(ctx, m, test, exe, tree, depth, row, test.Run, "")
	if err != nil {
		return faultError(row, err.Error())
	}
	row.Verdict = verdict.Fault(row.Verdict)
	row.Elapsed = checker.Elapsed(buildOut, checker.Output{Elapsed: row.Elapsed})
	return []report.Row{row}
}
