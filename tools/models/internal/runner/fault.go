package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type faultCheck struct {
	row  report.Row
	used report.Usage
}

type faultTask func(context.Context) []faultCheck
type faultTasks map[string]faultTask

func oneCheck(ctx context.Context, check func(context.Context) []report.Row) []faultCheck {
	rows, used := measure(ctx, check)
	checks := make([]faultCheck, 0, len(rows))
	for _, row := range rows {
		checks = append(checks, faultCheck{row, used})
	}
	return checks
}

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

func (s *session) recordFaultChecks(m manifest.Model) func(int, []faultCheck, report.Usage) {
	return func(_ int, checks []faultCheck, _ report.Usage) {
		for _, c := range checks {
			c.used.Go = c.row.Go
			s.time(m.ID, c.row.Stage+" fault "+c.row.Fault, c.row.Bounds, c.row.Elapsed, c.used)
			s.record(c.row)
		}
	}
}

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
	if m.Kind == "lean" {
		inputs := s.inputs(m, "lean-source")
		active := append(inputs, m.LinkTargets(inputs)...)
		for _, input := range m.Inputs {
			if input.Use != "lean-source" || manifest.InputAt(input.Depth, s.options.Depth) {
				continue
			}
			name := filepath.Clean(input.Path)
			paths := []string{name}
			for _, path := range append(paths, m.LinkTargets(paths)...) {
				if _, patched := opts.patched[path]; patched && !slices.Contains(active, path) {
					return "", fmt.Errorf("fault changes inactive Lean source %s at depth %s", path, s.options.Depth)
				}
			}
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

func (s *session) quintFault(ctx context.Context, m manifest.Model, p manifest.Property, f manifest.Fault, searches []faultSearch, backed bool) []faultCheck {
	if len(searches) == 0 {
		v := verdict.Verdict{Status: verdict.NotRun, Detail: "fault requires exhaustive"}
		if p.Stage == "inductive" {
			v.Detail = "fault requires simulate or exhaustive"
		}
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
			tree, err = s.faultTree(ctx, m, f, treeOptions{})
			if err != nil {
				if limitDetail(ctx, "") != "" {
					break
				}
				row := q.row(p.Name, "fault", f.Timeout, verdict.Verdict{})
				row.Fault = f.Name
				return unmetered(faultTreeError(ctx, row, err)...)
			}
			defer s.removeTree(tree)
			break
		}
	}
	follows := len(searches) == 2
	var checks []faultCheck
	for _, q := range searches {
		if interruptErr(ctx) != nil {
			break
		}
		var row report.Row
		var used report.Usage
		switch {
		case limitDetail(ctx, "") != "":
			row = q.row(p.Name, "fault", f.Timeout, noResult(limitDetail(ctx, "")))
			row.Fault = f.Name
		case q.unavailable() || q.base.Status == verdict.Pass:
			row, used = measure(ctx, func(ctx context.Context) report.Row {
				return q.one(ctx, tree, p, "fault", f, !q.tlc() && f.Stage != "simulate")
			})
		case !q.tlc() && follows && q.base.Status == verdict.Deferred:
			continue
		case q.base.Status == verdict.NotRun && !q.base.Searched:
			row = q.row(p.Name, "fault", f.Timeout, q.base)
			row.Fault = f.Name
		default:
			row = q.row(p.Name, "fault", f.Timeout, noResult(unpatched))
			row.Fault = f.Name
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
	out, build, _, env, err := s.leanBuild(ctx, m, dir, manifest.WarmLeanBuildBound)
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
		reverted := s.capture(ctx, checker.Command{Args: []string{"git", "apply", "-R", "-p1", filepath.Join(s.Root, f.Patch)}, Dir: tree, Env: s.env, Timeout: manifest.FaultPatchBound})
		if reverted.Problem != "" || reverted.Incomplete() || reverted.Code != 0 {
			return faultError(row, "could not put the unpatched sources back before the axioms check: "+manifest.OneLine(reverted.Problem+reverted.Text))
		}
		axioms := s.leanAxioms(ctx, m, tree, env)
		row.Verdict, row.Elapsed = verdict.Fault(verdict.Axioms(axioms, p.Theorem)), checker.Elapsed(out, axioms)
	}
	return []report.Row{row}
}

func (s *session) goFault(ctx context.Context, m manifest.Model, f manifest.Fault, test manifest.GoTest, exe, warm string, depth manifest.Depth, row report.Row) []report.Row {
	if s.declared != nil {
		return s.declaredGoFault(ctx, m, f, test, depth, row)
	}
	row.Fault, row.Elapsed, row.Go = f.Name, nil, nil
	if detail := limitDetail(ctx, ""); detail != "" {
		row.Seed = ""
		return faultError(row, detail)
	}
	if row.Verdict.Status != verdict.Pass {
		return faultError(row, unpatched)
	}
	declared, err := s.declaredGoTest(m, test)
	if err != nil {
		return faultError(row, err.Error())
	}
	if m.Kind == "quint" && declared != nil && declared.Faults[f.Name] != "" {
		ran, err := s.runDeclaredGoTest(ctx, m, test, exe, depth, row, declared, declared.Faults[f.Name], "")
		if err != nil {
			return faultError(row, err.Error())
		}
		ran.Verdict = verdict.Fault(ran.Verdict)
		return []report.Row{ran}
	}
	patched, err := manifest.PatchPaths(filepath.Join(s.Root, f.Patch))
	if err != nil {
		return faultError(row, err.Error())
	}
	rebuild := exe != "" && m.RebuildsLean(s.options.Depth, patched)
	tree, err := s.faultTree(ctx, m, f, treeOptions{test: &test, patched: patched})
	if err != nil {
		return faultTreeError(ctx, row, err)
	}
	defer os.RemoveAll(tree)
	var buildOut checker.Output
	if rebuild {
		leanTree, err := s.faultTree(ctx, m, f, treeOptions{lean: true, warm: warm, patched: patched})
		if err != nil {
			return faultTreeError(ctx, row, err)
		}
		defer os.RemoveAll(leanTree)
		var build verdict.BuildResult
		buildOut, build, exe, _, err = s.leanBuild(ctx, m, filepath.Join(leanTree, m.Dir), manifest.WarmLeanBuildBound)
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
