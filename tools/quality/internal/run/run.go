// Package run selects each tool by the classes of a change's files, runs it on the base side and
// the head side, and turns what it read into one row of the report.
package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

// Env is what every tool of one report reads.
type Env struct {
	Repo, BaseRoot, HeadRoot string                         // HeadRoot == Repo; BaseRoot is the base worktree, "" when the report made none
	Base, Head               string                         // commit SHAs
	Temp, Cache              string                         // a per-run directory; QUALITY_CACHE, else $RUNNER_TEMP/quality-cache, else $XDG_CACHE_HOME/legion-quality
	Config                   func(name string) string       // the path of the base's copy of a configuration file, else the head's
	ClassOf                  func(side, path string) string // census class at that side ("base" or "head")
	Deadline                 time.Duration                  // 6 * time.Minute, per tool and side

	// ConfigSource is Config with where it found name: headCopy is true when the base holds no
	// copy, so both sides read the head's, and err names a file neither side holds. Execute asks
	// it for each of a tool's Configs before Plan, to fill Row.ConfigNew. nil in an Env a test
	// builds by hand, where Execute takes each configuration as the base's.
	ConfigSource func(name string) (path string, headCopy bool, err error)
	// Classes is ClassOf for many paths of one side in one git process, after which ClassOf
	// answers each of them from memory. Select and Execute ask it rather than ClassOf, so a change
	// of n files costs a process per side, not n. nil in an Env a test builds by hand, where they
	// ask ClassOf for each path.
	Classes func(side string, paths []string) (map[string]string, error)
}

// Side is one side of the change as a tool reads it.
type Side struct {
	Name  string   // "base" or "head"
	Root  string   // a tree holding at least Files at their repository paths
	Files []string // this side's changed files of the tool's classes, repository-relative
}

// Plan is what both sides of a tool read.
type Plan struct {
	Units  []string // what both sides read: package directories, tsconfig paths; nil for a per-file tool
	Whole  bool     // a trigger file changed
	Unread []string // changed files no unit holds, so the tool reads them on neither side
}

// Result is what a tool read and found on one side.
type Result struct {
	Version  string
	Inputs   int // files, packages, programs or modules the tool read on this side
	Findings []diag.Finding
	Unread   []string // changed files of this side the tool ran past without reading
}

// Unreadable is the error a tool's Run returns when the tool could not read its input.
type Unreadable struct{ Reason string }

func (u *Unreadable) Error() string { return u.Reason }

// Tool is one linter of the report.
type Tool interface {
	Name() string
	Pin() string       // the version Result.Version must equal; Execute asks it only after Plan
	Classes() []string // census classes whose changed files select the tool
	// Triggers lists base names (path.Match patterns) whose change selects the tool and sets Plan.Whole.
	Triggers() []string
	Configs() []string // repository-relative configuration files read from the base
	Plan(ctx context.Context, env Env, base, head []string, whole bool) (Plan, error)
	Run(ctx context.Context, env Env, side Side, plan Plan) (Result, error) // a side with no input is never called
}

// Row is one tool's line of the report.
type Row struct {
	Tool, Version string
	Status        string // "ran", "PARTIAL", "not applicable", "skipped", "FAILED"
	Reason        string
	Inputs        [2]int // base, head
	Delta         diag.Delta
	Dropped       int      // findings on a path outside the tool's classes
	ConfigNew     []string // configuration files the base lacks, read from the head
	Deleted       []string // changed paths the head deletes; the summary marks a Fixed finding on one "(file deleted)"
	Unread        []string // for PARTIAL: the changed files the tool did not read, sorted
	Elapsed       time.Duration
}

// The statuses of a Row. PARTIAL is a tool that ran and read some of the change but not all of
// it: its counts are what it read, Unread names the rest, and it is not clean.
const (
	StatusRan           = "ran"
	StatusPartial       = "PARTIAL"
	StatusNotApplicable = "not applicable"
	StatusSkipped       = "skipped"
	StatusFailed        = "FAILED"
)

// abandonAfter is how long Execute waits, once a side's deadline has passed, for a Run that does
// not return on its context, before it reports the side FAILED without it.
var abandonAfter = 10 * time.Second

// Execute runs one tool over a change, in order. (1) Select; with no file and no trigger, the row
// is "not applicable" and names the classes and triggers that would select the tool. (2) Each of
// the tool's Configs through env.ConfigSource, then Plan under env.Deadline, then Pin. (3) Run on
// each side that holds input (files, plan units or a whole-tree plan) under env.Deadline: the head
// in env.HeadRoot, the base in env.BaseRoot or, where that is "" and the tool reads only its
// files, in <env.Temp>/<tool>-base holding the base's copy of each. (4) Drop each finding on a
// path whose class at its side is not one of the tool's, and count it. (5) Fill each empty anchor
// from the side's file. (6) Compare the sides through the change's renames. Each failure is a
// FAILED row with its reason, and Execute stops at the first. env.Deadline of 0 is
// DefaultDeadline; a side the deadline ends is FAILED "did not end within <deadline>", and one
// that ctx ends is FAILED with ctx's cause (context.WithTimeoutCause names the report's deadline).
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
	baseFiles, headFiles, whole, err := Select(t, env, changes)
	if err != nil {
		return failed(err.Error())
	}
	if len(baseFiles) == 0 && len(headFiles) == 0 && !whole {
		row.Status, row.Reason = StatusNotApplicable, notSelected(t)
		return row
	}
	row.Deleted = deleted(changes, baseFiles)
	if env.ConfigSource != nil {
		for _, name := range t.Configs() {
			_, headCopy, err := env.ConfigSource(name)
			if err != nil {
				return failed(err.Error())
			}
			if headCopy {
				row.ConfigNew = append(row.ConfigNew, name)
			}
		}
	}
	deadline := env.Deadline
	if deadline <= 0 {
		deadline = DefaultDeadline
	}
	plan, err := within(ctx, deadline, func(ctx context.Context) (Plan, error) {
		return t.Plan(ctx, env, baseFiles, headFiles, whole)
	})
	if err != nil {
		return failed("plan: " + reason(err))
	}
	pin := t.Pin()
	row.Version = pin
	var found [2][]diag.Finding
	unread := slices.Clone(plan.Unread)
	for i, side := range []Side{{Name: "base", Files: baseFiles}, {Name: "head", Files: headFiles}} {
		if len(side.Files) == 0 && len(plan.Units) == 0 && !plan.Whole && !whole {
			continue
		}
		if side.Root, err = root(env, t.Name(), side, plan, whole); err != nil {
			return failed(side.Name + ": " + err.Error())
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
		if res.Inputs == 0 && len(side.Files) > 0 {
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
		kept, err := keep(env, t, side.Name, res.Findings)
		if err != nil {
			return failed(side.Name + ": " + err.Error())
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
	row.Delta = diag.Compare(found[0], found[1], renames(changes))
	return row
}

// within runs call under a deadline of its own. A call the deadline ends is the error "did not end
// within <deadline>"; one the caller's context ends is that context's cause; and one that does not
// return on its context is left behind abandonAfter after the context ended.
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
	select {
	case a := <-done:
		if a.err == nil || callCtx.Err() == nil {
			return a.value, a.err
		}
	case <-callCtx.Done():
		select {
		case <-done:
		case <-time.After(abandonAfter):
		}
	}
	var zero T
	if ctx.Err() != nil {
		return zero, context.Cause(ctx)
	}
	return zero, fmt.Errorf("did not end within %v", deadline)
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
func root(env Env, tool string, side Side, plan Plan, whole bool) (string, error) {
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
	blobs, err := gitx.Blobs(env.Repo, env.Base, side.Files)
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
func keep(env Env, t Tool, side string, findings []diag.Finding) ([]diag.Finding, error) {
	var paths []string
	for _, f := range findings {
		if inRepo(f.Path) {
			paths = append(paths, f.Path)
		}
	}
	classes, err := classesAt(env, side, paths)
	if err != nil {
		return nil, err
	}
	kept := make([]diag.Finding, 0, len(findings))
	for _, f := range findings {
		if inRepo(f.Path) && slices.Contains(t.Classes(), classes[f.Path]) {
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
	classes := t.Classes()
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
