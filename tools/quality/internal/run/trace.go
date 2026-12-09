package run

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// The trace is one log line per record, `quality: trace <kind> <key>=<value>...`, on the standard
// error, which .github/scripts/harness-pool.sh keeps as the pooled report's log and stamps line by
// line. Each stage of Execute (the plan, and each side's run) writes stage-start and stage-end;
// each child a tool starts through its command helper (tools/quality/internal/tools/exec.go)
// inside a stage writes command-start and command-end, which share its op; and each such command
// still running when its stage ends, as one within abandons, is named in a command-unfinished
// record. Nothing else is traced: not the git processes of gitx, inside a stage or not; not a
// command the helper starts outside a stage; not the base copy Execute makes before a side's stage
// (root); and not the report's own reads and worktrees before Execute.
//
// The log is kept where anyone can download it, so a record holds only fixed labels, numbers,
// booleans and the repository path of the TypeScript program or Go module a command reads: never a
// command's arguments, environment or output, an error's or a context cause's text, or a
// directory, which can be an absolute temporary path.
//
// The ctx_* fields each state one context: ctx_report the context Execute was given (in `quality
// report`, the report's --deadline and the deadline --job-timeout leaves it), ctx_stage the
// stage's own (within's deadline), and ctx_command the one the command was started under, which
// ends the child when it ends: the stage's, or a context made from it such as tsc's last clean,
// which the stage's deadline does not end. Each is open, deadline or canceled. A context ends when
// its parent does, so ctx_stage is deadline wherever ctx_report is. Each record reads the contexts
// at the moment it is written, not at the moment the work ended: a stage-end that within writes
// after waiting for a call that did not return can find the report's deadline passed though the
// stage's own deadline ended the work. Which deadline came first is stage-end's elapsed_ms against
// stage-start's deadline_ms and report_left_ms. A kill from outside the process, as the pool's
// 15-minute bound and the job's own timeout send, ends no context and writes no record: what it
// cut short is each start whose end the log does not hold.

// Work is what the trace names a tool's command by, which each call of the command helper gives:
// Step, a fixed label of the adapter's step, and the TypeScript program (its tsconfig's repository
// path) or the Go module (its directory's repository path) the step reads, where it reads one.
type Work struct {
	Step    string
	Program string
	Module  string
}

type stageKey struct{}

// commandOps numbers the traced commands of this process, so that each command's records pair up.
var commandOps atomic.Uint64

// stageTrace is the trace of one stage of Execute: its plan, or its run on one side. It keeps the
// commands started in the stage that have not ended, which its end names.
type stageTrace struct {
	tool, stage string
	// roots are the roots of the two sides' trees, by which tree names a command's directory;
	// none is written.
	roots []treeRoot
	// report is the context Execute was given, and own the stage's, which within gives the call.
	report, own context.Context
	start       time.Time

	mu      sync.Mutex
	running map[uint64]*CommandTrace
}

// treeRoot is the root of one side's tree, as the stage was given it or with its symbolic links
// resolved.
type treeRoot struct{ side, dir string }

// newStageTrace is the trace of the stage stage ("plan", "base" or "head") of tool, whose base
// side reads sideRoot: env.BaseRoot, or the base's copy of the tool's files. It keeps each side's
// root as given and then, where it resolves to another path, with its symbolic links resolved: a
// tool can start a command in the resolved tree, as golangciInventory starts go list. A root that
// does not resolve is kept as given alone.
func newStageTrace(tool, stage string, env Env, sideRoot string) *stageTrace {
	base := env.BaseRoot
	if stage == "base" {
		base = sideRoot
	}
	given := []treeRoot{{"base", base}, {"head", env.HeadRoot}}
	s := &stageTrace{tool: tool, stage: stage, roots: given, running: map[uint64]*CommandTrace{}}
	for _, r := range given {
		if r.dir == "" {
			continue
		}
		if real, err := filepath.EvalSymlinks(r.dir); err == nil && real != r.dir {
			s.roots = append(s.roots, treeRoot{r.side, real})
		}
	}
	return s
}

// begin writes stage-start: the stage's deadline, and how long the report's context has left
// where it has a deadline.
func (s *stageTrace) begin(report, own context.Context, deadline time.Duration) {
	s.report, s.own, s.start = report, own, time.Now()
	left := ""
	if d, ok := report.Deadline(); ok {
		left = fmt.Sprintf(" report_left_ms=%d", max(time.Until(d), 0).Milliseconds())
	}
	log.Printf("quality: trace stage-start tool=%s stage=%s deadline_ms=%d%s", s.tool, s.stage, deadline.Milliseconds(), left)
}

// end writes stage-end, and command-unfinished for each command of the stage still running: one
// whose call within abandoned.
func (s *stageTrace) end(failed, abandoned bool) {
	log.Printf("quality: trace stage-end tool=%s stage=%s elapsed_ms=%d failed=%t abandoned=%t ctx_stage=%s ctx_report=%s",
		s.tool, s.stage, time.Since(s.start).Milliseconds(), failed, abandoned, ctxState(s.own.Err()), ctxState(s.report.Err()))
	s.mu.Lock()
	running := slices.SortedFunc(maps.Values(s.running), func(a, b *CommandTrace) int { return cmp.Compare(a.op, b.op) })
	s.mu.Unlock()
	for _, c := range running {
		log.Printf("quality: trace command-unfinished %s running_ms=%d", c.fields, time.Since(c.start).Milliseconds())
	}
}

// tree names the side whose tree holds dir, "base" or "head", or "other" for any other directory,
// such as the cache or the report's temporary directory. dir is matched against each root as
// given before any with its links resolved, and is never resolved itself.
func (s *stageTrace) tree(dir string) string {
	for _, r := range s.roots {
		if r.dir == "" {
			continue
		}
		if rel, err := filepath.Rel(r.dir, dir); err == nil && filepath.IsLocal(rel) {
			return r.side
		}
	}
	return "other"
}

// ctxState is how a context stands, given its Err: open, or ended by its deadline or by a cancel.
// Its cause is never written: a caller's cause can hold any text.
func ctxState(err error) string {
	switch {
	case err == nil:
		return "open"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	default:
		return "canceled"
	}
}

// CommandTrace is the trace of one command a tool started in a stage of Execute.
type CommandTrace struct {
	op    uint64
	stage *stageTrace
	// fields are the op and the fields that name the command's work, which every record of the
	// command opens with.
	fields string
	start  time.Time
}

// CommandEnd is how a traced command ended, as the command helper read it once its child had
// ended.
type CommandEnd struct {
	// Started is whether the child started.
	Started bool
	// Exit is the child's exit status, and -1 where it did not exit: a signal ended it, or it did
	// not start.
	Exit int
	// Signal is the number of the signal that ended the child, and 0 where none did.
	Signal int
	// ContextErr is the Err of the command's context, read once when its child had ended: the
	// same reading the command's own result is decided by.
	ContextErr error
}

// TraceCommand writes command-start for a command about to start in dir under ctx, and returns
// its trace, whose End writes command-end. The records name the command by its tool and stage, by
// work and by the side whose tree holds dir, never by dir. A command started outside a stage of
// Execute, as the replay's ShellCheck is, is no part of the report: it has no trace, and
// TraceCommand returns nil, whose End writes nothing.
func TraceCommand(ctx context.Context, work Work, dir string) *CommandTrace {
	stage, _ := ctx.Value(stageKey{}).(*stageTrace)
	if stage == nil {
		return nil
	}
	op := commandOps.Add(1)
	fields := fmt.Sprintf("op=%d tool=%s stage=%s step=%s tree=%s", op, stage.tool, stage.stage, work.Step, stage.tree(dir))
	// A program or module path is quoted, so that no character of it can end its field or its line.
	if work.Program != "" {
		fields += " program=" + strconv.Quote(work.Program)
	}
	if work.Module != "" {
		fields += " module=" + strconv.Quote(work.Module)
	}
	c := &CommandTrace{op: op, stage: stage, fields: fields, start: time.Now()}
	stage.mu.Lock()
	stage.running[op] = c
	stage.mu.Unlock()
	log.Printf("quality: trace command-start %s", fields)
	return c
}

// End writes command-end: how long the command ran, how its child ended, whether it finished (its
// child exited with a status of its own while its context was open: a command whose context had
// ended is unfinished, whatever its child did), and how each context stood: the command's as end
// gives it, the stage's and the report's as they stand now.
func (c *CommandTrace) End(end CommandEnd) {
	if c == nil {
		return
	}
	c.stage.mu.Lock()
	delete(c.stage.running, c.op)
	c.stage.mu.Unlock()
	log.Printf("quality: trace command-end %s elapsed_ms=%d started=%t exit=%d signal=%d finished=%t ctx_command=%s ctx_stage=%s ctx_report=%s",
		c.fields, time.Since(c.start).Milliseconds(), end.Started, end.Exit, end.Signal, end.Exit >= 0 && end.ContextErr == nil,
		ctxState(end.ContextErr), ctxState(c.stage.own.Err()), ctxState(c.stage.report.Err()))
}
