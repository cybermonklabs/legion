// Package run selects each tool by the classes of a change's files, runs it on the base side and
// the head side, and turns what it read into one row of the report.
package run

import (
	"context"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
)

// Env is what every tool of one report reads.
type Env struct {
	Repo, BaseRoot, HeadRoot string                         // HeadRoot == Repo; BaseRoot is the base worktree, "" when the report made none
	Base, Head               string                         // commit SHAs
	Temp, Cache              string                         // a per-run directory; QUALITY_CACHE, else $RUNNER_TEMP/quality-cache, else $XDG_CACHE_HOME/legion-quality
	Config                   func(name string) string       // the path of the base's copy of a configuration file, else the head's
	ClassOf                  func(side, path string) string // census class at that side ("base" or "head")
	Deadline                 time.Duration                  // 6 * time.Minute, per tool and side
}

// Side is one side of the change as a tool reads it.
type Side struct {
	Name  string   // "base" or "head"
	Root  string   // a tree holding at least Files at their repository paths
	Files []string // this side's changed files of the tool's classes, repository-relative
}

// Plan is what both sides of a tool read.
type Plan struct {
	Units []string // what both sides read: package directories, tsconfig paths; nil for a per-file tool
	Whole bool     // a trigger file changed
}

// Result is what a tool read and found on one side.
type Result struct {
	Version  string
	Inputs   int // files, packages, programs or modules the tool read on this side
	Findings []diag.Finding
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
	Status        string // "ran", "not applicable", "skipped", "FAILED"
	Reason        string
	Inputs        [2]int // base, head
	Delta         diag.Delta
	Dropped       int      // findings on a path outside the tool's classes
	ConfigNew     []string // configuration files the base lacks, read from the head
	Deleted       []string // changed paths the head deletes; the summary marks a Fixed finding on one "(file deleted)"
	Elapsed       time.Duration
}

// The statuses of a Row.
const (
	StatusRan           = "ran"
	StatusNotApplicable = "not applicable"
	StatusSkipped       = "skipped"
	StatusFailed        = "FAILED"
)
