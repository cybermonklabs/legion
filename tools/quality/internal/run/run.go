// Package run selects each tool by the classes of a change's files, runs it on the base side and
// the head side, and turns what it read into one row of the report.
package run

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// Env is what every tool of one report reads.
type Env struct {
	Repo       string
	HeadRoot   string
	BaseRoot   string
	Base, Head string
	Temp       string
	Cache      string
	Deadline   time.Duration
	// Deadlines is the deadline of each tool it names, in place of Deadline.
	Deadlines map[string]time.Duration

	// Classes is the census class of each of paths at side ("base" or "head"), read for the whole
	// batch in one git process; a path git cannot classify has no class (""). Every reader of a
	// class asks it for a batch, so a change of n files costs a process per side, not n.
	Classes func(side string, paths []string) (map[string]string, error)
	// ConfigSource is the path of a copy of the configuration file name: the base's, else the
	// head's, with headCopy true; err names a file neither side holds. Execute asks it for each
	// of a tool's Configs before Plan, to fill Row.ConfigNew and to fail the row on err.
	ConfigSource func(name string) (path string, headCopy bool, err error)
}

// Config is the path ConfigSource gives name. A tool asks it only for its own Configs, whose
// error Execute has already turned into a FAILED row before the tool's Plan.
func (e Env) Config(name string) (string, error) {
	p, _, err := e.ConfigSource(name)
	return p, err
}

// Side is one side of the change as a tool reads it. A tool uses Root as it is: as a docker
// mount, or as the root that its tool's absolute paths are read against.
type Side struct {
	Name  string
	Root  string
	Files []string
}

// Plan is what both sides of a tool read.
type Plan struct {
	Pin   string
	Units []string
	Whole bool
	// Unread are the changed files the tool cannot read, which make its row PARTIAL.
	Unread []string
	// Settled are the changed files the plan read and found nothing to analyse in, such as a
	// go.mod whose change moves nothing the linter's analysis depends on. A side of settled files
	// alone reads no input and is no failure: the tool answered for them.
	Settled []string
}

// Result is what a tool read and found on one side.
type Result struct {
	Version  string
	Inputs   int // files, packages, programs or modules the tool read on this side
	Findings []diag.Finding
	Unread   []string
}

// Unreadable is the error a tool's Run returns when the tool could not read its input.
type Unreadable struct{ Reason string }

func (u *Unreadable) Error() string { return u.Reason }

// Tool is one linter of the report. Its Name is one of census.ToolNames, and
// census.ClassesOf(Name()) are the classes whose changed files select it.
type Tool interface {
	Name() string
	// Triggers lists base names (path.Match patterns) whose change selects the tool and sets Plan.Whole.
	Triggers() []string
	Configs() []string
	Plan(ctx context.Context, env Env, base, head []string, whole bool) (Plan, error)
	Run(ctx context.Context, env Env, side Side, plan Plan) (Result, error) // a side with no input is never called
}

// Row is one tool's line of the report.
type Row struct {
	Tool, Version string
	Status        string
	Reason        string
	Inputs        [2]int // base, head
	Delta         diag.Delta
	Dropped       int
	ConfigNew     []string
	Deleted       []string
	Unread        []string
	Elapsed       time.Duration
}

// The statuses of a Row. PARTIAL is a tool that ran and read some of the change but not all of
// it: its counts are what it read, Unread names the rest, and it is not clean. The report writes
// no skipped row, since a selected tool its job limits keep from running is FAILED; a stored
// report that package runs reads can still hold one.
const (
	StatusRan           = "ran"
	StatusPartial       = "PARTIAL"
	StatusNotApplicable = "not applicable"
	StatusSkipped       = "skipped"
	StatusFailed        = "FAILED"
)

// CleanupAfterContext is the longest a tool's Run may spend, once its context has ended, on
// cleanup it must finish before it returns. A tool that cleans up after its context ends bounds
// that cleanup by this constant.
const CleanupAfterContext = time.Minute

// abandonAfter is how long within waits, once the caller's context has ended (the report's own
// deadline), for a call that has not returned, before it reports the call failed without it. The
// report must still write its files inside its harness's bound, so this wait stays short.
var abandonAfter = 10 * time.Second

// sideAbandonAfter is how long within waits, once a side's own deadline has passed while the
// caller's context still runs, for a call that has not returned. It is long enough for a Run that
// returns on its context after its cleanup (CleanupAfterContext) to reach within with its own
// error and its tails.
var sideAbandonAfter = CleanupAfterContext + 15*time.Second

// Execute runs one tool over a change, in order. (1) Select; with no file and no trigger, the row
// is "not applicable" and names the classes and triggers that would select the tool. (2) Each of
// the tool's Configs through env.ConfigSource, then Plan under the tool's deadline, which names
// the pin. (3) Run on each side that holds input (files, plan units or a whole-tree plan) under
// the tool's deadline: the head in env.HeadRoot, the base in env.BaseRoot or, where that is "" and
// the tool reads only its files, in <env.Temp>/<tool>-base holding the base's copy of each. (4)
// Drop each finding on a path whose class at its side is not one of the tool's, and count it. (5)
// Fill each empty anchor from the side's file. (6) Compare the sides through the change's renames.
// Each failure is a FAILED row with its reason, and Execute stops at the first. The tool's
// deadline is env.Deadlines[t.Name()] where that names the tool, else env.Deadline, and one of 0
// is DefaultDeadline. The Plan or a side that the deadline or ctx ends is FAILED with ctx's cause
// once ctx has ended by the time within answers, whichever ended it (context.WithTimeoutCause
// names the report's deadline), and FAILED "did not end within <deadline>" when only its own
// deadline ended it. Either reason goes on with the error that the Plan or the Run returned, where
// that error says more than the context's own (within).
func Execute(ctx context.Context, t Tool, env Env, changes []gitx.Change) Row {
	start := time.Now()
	row := execute(ctx, t, env, changes)
	row.Elapsed = time.Since(start)
	return row
}

func execute(ctx context.Context, t Tool, env Env, changes []gitx.Change) Row {
	row := Row{Tool: t.Name()}
	failed := func(reason string) Row {
		row.Status, row.Reason, row.Delta = StatusFailed, reason, diag.Delta{}
		return row
	}
	// cause is err, or the report's own cause once ctx has ended: a read the report's context
	// stopped (a git process it killed) fails with that context's error, which names no cause.
	cause := func(err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}
	baseFiles, headFiles, whole, err := Select(t, env, changes)
	if err != nil {
		return failed(cause(err).Error())
	}
	if len(baseFiles) == 0 && len(headFiles) == 0 && !whole {
		row.Status, row.Reason = StatusNotApplicable, notSelected(t)
		return row
	}
	row.Deleted = deleted(changes, baseFiles)
	for _, name := range t.Configs() {
		_, headCopy, err := env.ConfigSource(name)
		if err != nil {
			return failed(cause(err).Error())
		}
		if headCopy {
			row.ConfigNew = append(row.ConfigNew, name)
		}
	}
	deadline, ok := env.Deadlines[t.Name()]
	if !ok {
		deadline = env.Deadline
	}
	if deadline <= 0 {
		deadline = DefaultDeadline
	}
	plan, err := within(ctx, deadline, func(ctx context.Context) (Plan, error) {
		return t.Plan(ctx, env, baseFiles, headFiles, whole)
	})
	if err != nil {
		return failed("plan: " + reason(err))
	}
	if plan.Pin == "" {
		return failed("plan: no pin")
	}
	pin := plan.Pin
	row.Version = pin
	var found [2][]diag.Finding
	unread := slices.Clone(plan.Unread)
	for i, side := range []Side{{Name: "base", Files: baseFiles}, {Name: "head", Files: headFiles}} {
		if len(side.Files) == 0 && len(plan.Units) == 0 && !plan.Whole && !whole {
			continue
		}
		if side.Root, err = root(ctx, env, t.Name(), side, plan, whole); err != nil {
			return failed(side.Name + ": " + cause(err).Error())
		}
		res, err := within(ctx, deadline, func(ctx context.Context) (Result, error) {
			return t.Run(ctx, env, side, plan)
		})
		if err != nil {
			return failed(side.Name + ": " + reason(err))
		}
		if res.Version != pin {
			return failed(fmt.Sprintf("%s: version %q is not the pin %q", side.Name, res.Version, pin))
		}
		var pending []string
		for _, f := range side.Files {
			if !slices.Contains(plan.Settled, f) {
				pending = append(pending, f)
			}
		}
		if res.Inputs == 0 && len(pending) > 0 {
			reason := fmt.Sprintf("%s: read 0 inputs, with %d changed files of its classes", side.Name, len(side.Files))
			var notRead []string
			for _, f := range side.Files {
				if slices.Contains(plan.Unread, f) || slices.Contains(res.Unread, f) {
					notRead = append(notRead, f)
				}
			}
			if len(notRead) > 0 {
				reason += "; it reads none of " + strings.Join(notRead, ", ")
			}
			return failed(reason)
		}
		row.Inputs[i] = res.Inputs
		kept, err := keep(env, t.Name(), side.Name, res.Findings)
		if err != nil {
			return failed(side.Name + ": " + cause(err).Error())
		}
		row.Dropped += len(res.Findings) - len(kept)
		if err := anchor(side.Root, kept); err != nil {
			return failed(side.Name + ": " + err.Error())
		}
		found[i] = kept
		unread = append(unread, res.Unread...)
	}
	row.Status = StatusRan
	if len(unread) > 0 {
		row.Status = StatusPartial
		row.Unread = slices.Compact(slices.Sorted(slices.Values(unread)))
	}
	lines, err := lineMap(ctx, env, changes, found)
	if err != nil {
		return failed("line map: " + cause(err).Error())
	}
	row.Delta = diag.CompareLines(found[0], found[1], renames(changes), lines)
	return row
}

// lineMap is where the change puts each base line of the files of the Shared findings, which
// diag.CompareLines follows through the change (git diff's hunks, gitx.Hunks): nil, which reads
// each line as unmoved, where no finding is Shared, so no diff runs for a tool whose anchors each
// name one thing.
func lineMap(ctx context.Context, env Env, changes []gitx.Change, found [2][]diag.Finding) (diag.LineMap, error) {
	oldOf := map[string]string{}
	for _, c := range changes {
		if c.Status == 'R' {
			oldOf[c.Path] = c.OldPath
		}
	}
	head := renames(changes)
	paths := map[string]bool{}
	for i, side := range found {
		for _, f := range side {
			if !f.Shared {
				continue
			}
			p := f.Path
			if to, ok := head[p]; ok && i == 0 {
				p = to
			}
			paths[p] = true
			if old, ok := oldOf[p]; ok {
				paths[old] = true
			}
		}
	}
	if len(paths) == 0 {
		return nil, nil
	}
	hunks, err := gitx.Hunks(ctx, env.Repo, env.Base, env.Head, slices.Sorted(maps.Keys(paths)))
	if err != nil {
		return nil, err
	}
	return func(path string, line int) (int, bool) { return gitx.MapLine(hunks[path], line) }, nil
}

// within runs call under a deadline of its own. The error of a call that the deadline or the
// caller's context ends is the caller's context's cause once that context has ended by the time
// within answers, whichever ended the call, and "did not end within <deadline>" when only the
// call's own deadline ended it. Once the deadline has passed, within waits up to sideAbandonAfter
// for the call to return; once the caller's context has ended, before or during that wait, it
// waits up to abandonAfter from then. A call that has not returned by the first of these is left
// behind. Where the call returns in that wait an error whose text is not the context's own error
// or cause (a tool's command names itself, its directory and its standard error), the error goes
// on with that text, as in "did not end within <deadline>: <the call's error>".
func within[T any](ctx context.Context, deadline time.Duration, call func(context.Context) (T, error)) (T, error) {
	callCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		value, err := call(callCtx)
		done <- answer{value, err}
	}()
	var a answer
	select {
	case a = <-done:
		if a.err == nil || callCtx.Err() == nil {
			return a.value, a.err
		}
	case <-callCtx.Done():
		side := time.NewTimer(sideAbandonAfter)
		defer side.Stop()
		select {
		case a = <-done:
		case <-side.C:
		case <-ctx.Done():
			caller := time.NewTimer(abandonAfter)
			defer caller.Stop()
			select {
			case a = <-done:
			case <-side.C:
			case <-caller.C:
			}
		}
	}
	var zero T
	var failure error
	if ctx.Err() != nil {
		failure = context.Cause(ctx)
	} else {
		failure = fmt.Errorf("did not end within %v", deadline)
	}
	if a.err == nil {
		return zero, failure
	}
	said := reason(a.err)
	if said == callCtx.Err().Error() || said == context.Cause(callCtx).Error() {
		return zero, failure
	}
	return zero, fmt.Errorf("%w: %s", failure, said)
}

// reason is a failure's text for the row: an Unreadable's own reason, else the error's text.
func reason(err error) string {
	var u *Unreadable
	if errors.As(err, &u) {
		return u.Reason
	}
	return err.Error()
}

// root is the directory a side reads: the head's work tree; the base worktree; or, with no base
// worktree, for a tool that reads only its files, a directory of env.Temp holding the base's copy
// of each.
func root(ctx context.Context, env Env, tool string, side Side, plan Plan, whole bool) (string, error) {
	switch {
	case side.Name == "head":
		return env.HeadRoot, nil
	case env.BaseRoot != "":
		return env.BaseRoot, nil
	case len(plan.Units) > 0 || plan.Whole || whole:
		return "", errors.New("no base worktree")
	}
	if env.Temp == "" {
		return "", errors.New("no temporary directory for the base's files")
	}
	for _, p := range side.Files {
		if !inRepo(p) {
			return "", fmt.Errorf("%q is not a path inside the repository", p)
		}
	}
	dir := filepath.Join(env.Temp, tool+"-base")
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	blobs, err := gitx.Blobs(ctx, env.Repo, env.Base, side.Files)
	if err != nil {
		return "", err
	}
	for _, p := range side.Files {
		content, ok := blobs[p]
		if !ok {
			return "", fmt.Errorf("the base holds no file %s", p)
		}
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(full, content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// keep is the findings whose path is a repository path whose class at side is one of the tool's.
func keep(env Env, tool, side string, findings []diag.Finding) ([]diag.Finding, error) {
	var paths []string
	for _, f := range findings {
		if inRepo(f.Path) {
			paths = append(paths, f.Path)
		}
	}
	classes, err := env.Classes(side, paths)
	if err != nil {
		return nil, err
	}
	ofTool := census.ClassesOf(tool)
	kept := make([]diag.Finding, 0, len(findings))
	for _, f := range findings {
		if inRepo(f.Path) && slices.Contains(ofTool, classes[f.Path]) {
			kept = append(kept, f)
		}
	}
	return kept, nil
}

// inRepo reports whether p is a clean, relative slash path inside the repository: one git
// check-attr can classify, and the only kind a finding of the tool's classes can name.
func inRepo(p string) bool {
	return p != "." && path.Clean(p) == p && filepath.IsLocal(filepath.FromSlash(p))
}

// anchor fills the empty Anchor of each finding that names a line, from the side's copy of its
// file, reading each file once.
func anchor(root string, findings []diag.Finding) error {
	files := make(map[string][]byte)
	for i := range findings {
		f := &findings[i]
		if f.Anchor != "" || f.Line <= 0 {
			continue
		}
		content, ok := files[f.Path]
		if !ok {
			var err error
			if content, err = os.ReadFile(filepath.Join(root, filepath.FromSlash(f.Path))); err != nil {
				return fmt.Errorf("the anchor of %s:%d: %w", f.Path, f.Line, err)
			}
			files[f.Path] = content
		}
		f.Anchor = diag.AnchorIn(content, f.Line)
	}
	return nil
}

func renames(changes []gitx.Change) map[string]string {
	out := make(map[string]string)
	for _, c := range changes {
		if c.Status == 'R' {
			out[c.OldPath] = c.Path
		}
	}
	return out
}

// deleted is the base files of the tool that the change deletes.
func deleted(changes []gitx.Change, baseFiles []string) []string {
	ofTool := make(map[string]bool, len(baseFiles))
	for _, p := range baseFiles {
		ofTool[p] = true
	}
	var out []string
	for _, c := range changes {
		if c.Status == 'D' && ofTool[c.Path] {
			out = append(out, c.Path)
		}
	}
	return out
}

// notSelected is the reason of a "not applicable" row: the classes, and the triggers, that would
// have selected the tool.
func notSelected(t Tool) string {
	classes := census.ClassesOf(t.Name())
	noun := "classes"
	if len(classes) == 1 {
		noun = "class"
	}
	text := fmt.Sprintf("no changed file of the %s %s", noun, strings.Join(classes, ", "))
	if triggers := t.Triggers(); len(triggers) > 0 {
		text += ", and no changed file named " + strings.Join(triggers[:len(triggers)-1], ", ")
		if len(triggers) > 1 {
			text += " or "
		}
		text += triggers[len(triggers)-1]
	}
	return text
}
