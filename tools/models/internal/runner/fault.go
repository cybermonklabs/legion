package runner

import (
	"cmp"
	"context"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type faultTask func(context.Context) []report.Row
type faultTasks map[string]faultTask

func faultConcurrency(jobs, workers, tasks int) int {
	return min(tasks, max(1, jobs/workers))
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
	runCheckPoolInOrder(ctx, s.options.Jobs, workers, len(ordered), append(ready, later...), func(ctx context.Context, i int) []report.Row {
		return ordered[i](ctx)
	}, unfinishedRows, func(_ int, rows []report.Row, used report.Usage) {
		for _, row := range rows {
			used.Go = row.Go
			s.time(m.ID, row.Stage+" fault "+row.Fault, row.Bounds, row.Elapsed, used)
			s.record(row)
		}
	})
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

func (s *session) quintFault(ctx context.Context, m manifest.Model, p manifest.Property, f manifest.Fault, searches []faultSearch, backed bool) []report.Row {
	if len(searches) == 0 {
		v := verdict.Verdict{Status: verdict.NotRun, Detail: "fault requires exhaustive"}
		if detail := limitDetail(ctx, ""); detail != "" {
			v = noResult(detail)
		}
		return []report.Row{{Model: m.ID, Property: p.Name, Fault: f.Name, Stage: "exhaustive", Backend: report.Pipeline,
			Verdict: v}}
	}
	var tree string
	for _, q := range searches {
		if !q.unavailable() && q.base.Status == verdict.Pass && limitDetail(ctx, "") == "" {
			var err error
			tree, err = s.faultTree(ctx, m, f, treeOptions{})
			if err != nil {
				if limitDetail(ctx, "") != "" {
					break // Emit every unfinished stage below.
				}
				row := q.row(p.Name, "fault", f.Timeout, verdict.Verdict{})
				row.Fault = f.Name
				return faultTreeError(ctx, row, err)
			}
			defer s.removeTree(tree)
			break
		}
	}
	follows := len(searches) == 2
	var rows []report.Row
	for _, q := range searches {
		if interruptErr(ctx) != nil {
			break
		}
		var row report.Row
		switch {
		case limitDetail(ctx, "") != "":
			row = q.row(p.Name, "fault", f.Timeout, noResult(limitDetail(ctx, "")))
			row.Fault = f.Name
		case q.unavailable() || q.base.Status == verdict.Pass:
			row = q.one(ctx, tree, p, "fault", f, !q.tlc() && f.Stage != "simulate")
		case !q.tlc() && follows && q.base.Status == verdict.Deferred:
			continue
		default:
			row = q.row(p.Name, "fault", f.Timeout, noResult(unpatched))
			row.Fault = f.Name
		}
		if follows && !q.tlc() {
			row = deferSample(row)
		}
		rows = append(rows, row)
		if !q.tlc() && backed && row.Verdict.Status == verdict.Pass {
			break
		}
	}
	return rows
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
