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

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
)

type Env struct {
	Repo        string
	HeadRoot    string
	BaseRoot    string
	Base, Head  string
	Temp        string
	Cache       string
	Deadline    time.Duration
	Deadlines   map[string]time.Duration
	GoBuildTags []string

	Classes      func(side string, paths []string) (map[string]string, error)
	ConfigSource func(name string) (path string, headCopy bool, err error)
	Narrow       func(ctx context.Context)
}

func (e Env) Config(name string) (string, error) {
	p, _, err := e.ConfigSource(name)
	return p, err
}

type Side struct {
	Name  string
	Root  string
	Files []string
}

type Plan struct {
	Pin        string
	Units      []string
	Whole      bool
	Unread     []string
	GoVariants []GoVariant
}

type GoVariant struct {
	Tags  []string
	Units []string
}

type Coverage struct {
	Side     string
	Tags     []string
	Selected []string
	Packages []string
	Covered  []string
	Complete bool
}

type Result struct {
	Version  string
	Inputs   int
	Findings []diag.Finding
	Unread   []string
	Coverage []Coverage
}

type Unreadable struct{ Reason string }

func (u *Unreadable) Error() string { return u.Reason }

type Tool interface {
	Name() string
	Triggers() []string
	Configs() []string
	Plan(ctx context.Context, env Env, base, head []string, whole bool) (Plan, error)
	Run(ctx context.Context, env Env, side Side, plan Plan) (Result, error)
}

type Row struct {
	Tool, Version string
	Status        string
	Reason        string
	Inputs        [2]int
	Delta         diag.Delta
	Dropped       int
	ConfigNew     []string
	Deleted       []string
	Unread        []string
	Elapsed       time.Duration
	Coverage      []Coverage `json:",omitempty"`
}

const (
	StatusRan           = "ran"
	StatusPartial       = "PARTIAL"
	StatusNotApplicable = "not applicable"
	StatusSkipped       = "skipped"
	StatusFailed        = "FAILED"
)

const CleanupAfterContext = time.Minute

var abandonAfter = 10 * time.Second

var sideAbandonAfter = CleanupAfterContext + 15*time.Second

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
		row.Coverage = append(row.Coverage, res.Coverage...)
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
	row.Delta = diag.Compare(found[0], found[1], renames(changes))
	return row
}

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

func reason(err error) string {
	var u *Unreadable
	if errors.As(err, &u) {
		return u.Reason
	}
	return err.Error()
}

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

func inRepo(p string) bool {
	return p != "." && path.Clean(p) == p && filepath.IsLocal(filepath.FromSlash(p))
}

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
