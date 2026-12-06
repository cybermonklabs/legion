package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// Checkpoints is where a row's TLC runs continue across build Jobs (run --checkpoint-dir): a
// directory the row's Job mounts from the build bucket, one for each row and commit. Each TLC run
// of the row checkpoints into its local metadir every Every minutes, and each checkpoint TLC
// completes is copied here while TLC is stopped. A later run of the same row and commit recovers
// the checkpoint of the same check (-recover); a check that ended in an earlier Job is read from
// here and not run again; and a check's runs in all the row's Jobs share its one bound.
type Checkpoints struct {
	Dir                       string
	Model, Depth, Row, Commit string
	Every                     int       // Minutes between TLC's checkpoints (-checkpoint).
	Deadline                  time.Time // The Job's end; zero lets each check run to its bound.

	mu      sync.Mutex
	longest time.Duration // The longest copy of a checkpoint so far.
	grew    chan struct{} // Closed when longest grows.
}

// rowRecord names the one row and commit whose checks a checkpoint directory holds.
type rowRecord struct{ Model, Depth, Row, Commit string }

// OpenCheckpoints records in dir the row whose checks it holds, or refuses a dir that holds
// another row's or commit's, whose checks a run of this row must not recover.
func OpenCheckpoints(dir, model, depth, row, commit string, every int, deadline time.Time) (*Checkpoints, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	want, path := rowRecord{model, depth, row, commit}, filepath.Join(dir, "row.json")
	var have rowRecord
	switch err := readJSON(path, &have); {
	case errors.Is(err, fs.ErrNotExist):
		if err := writeJSON(path, want); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, fmt.Errorf("%s: %w", path, err)
	case have != want:
		return nil, fmt.Errorf("%s holds the checkpoints of row %s of %s at %s at commit %s, not of row %s of %s at %s at commit %s",
			dir, have.Row, have.Model, have.Depth, have.Commit, row, model, depth, commit)
	}
	return &Checkpoints{Dir: dir, Model: model, Depth: depth, Row: row, Commit: commit, Every: every, Deadline: deadline, grew: make(chan struct{})}, nil
}

// wrapUp is what the run keeps of the Job after its own time, for what it writes after its checks.
const wrapUp = time.Minute

// ownTime is when the run stops its checks: the Job's end less twice the longest copy of a
// checkpoint so far, so that a copy that begins just before it still ends inside the Job, and
// less wrapUp.
func (c *Checkpoints) ownTime() (time.Time, <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Deadline.Add(-2*c.longest - wrapUp), c.grew
}

func (c *Checkpoints) copied(took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if took > c.longest {
		c.longest = took
		close(c.grew)
		c.grew = make(chan struct{})
	}
}

// jobTime is the cause of a run stopped at its Job's own time: each check it stopped, and each it
// had not started, continues in the row's next Job.
type jobTime struct{ *Checkpoints }

func (j jobTime) Error() string {
	return fmt.Sprintf("reached the build Job's own time; row %s continues in its next Job, from its TLC checkpoints in %s (job %s --depth %s --row %s --commit %s)",
		j.Row, j.Dir, j.Model, j.Depth, j.Row, j.Commit)
}

// stopAt stops the run at its own time, which a longer copy moves earlier.
func (c *Checkpoints) stopAt(ctx context.Context, stop context.CancelCauseFunc) {
	for {
		at, grew := c.ownTime()
		timer := time.NewTimer(time.Until(at))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-grew:
			timer.Stop()
		case <-timer.C:
			stop(jobTime{c})
			return
		}
	}
}

// checkRecord is the output of a TLC run that ended in an earlier Job.
type checkRecord struct {
	Text, Problem string
	Code          int
	Elapsed, CPU  *time.Duration
	Timeout       time.Duration
}

// checkpointRecord is a check's latest checkpoint: the generation directory and TLC's run
// directory in it that hold the checkpoint, none before TLC completed one, the time its runs in
// earlier Jobs took, and TLC's distinct states at the checkpoint.
type checkpointRecord struct {
	Generation int
	Run        string
	Spent      time.Duration
	States     *uint64
}

var (
	tlcCheckpointStart = regexp.MustCompile(`^Checkpointing of run (.+)$`)
	tlcCheckpointEnd   = regexp.MustCompile(`^Checkpointing completed at \(`)
	tlcRecovered       = regexp.MustCompile(`^Recovery completed\. [0-9]+ states examined\. [0-9]+ states on queue\.`)
	tlcDistinct        = regexp.MustCompile(`([0-9]+(?:,[0-9]{3})*) distinct states found`)
)

// checkKey names one TLC check: the transpiled module it extends, its operator and its config,
// so a run of another text, operator or config never recovers its checkpoint.
func checkKey(module []byte, c tlcCheck, cfg string) string {
	sum := sha256.New()
	for _, part := range [][]byte{module, []byte(c.op + " == " + c.expr), []byte(cfg)} {
		sum.Write(part)
		sum.Write([]byte{0})
	}
	return hex.EncodeToString(sum.Sum(nil))[:32]
}

// continued runs one TLC check of the row within limit, the check's bound in all the row's Jobs:
// it reads the output of a check that ended in an earlier Job, recovers the check's latest
// checkpoint, and otherwise starts it. Each checkpoint TLC completes is copied to the store while
// TLC is stopped. A run the Job's own time or an interrupt stops keeps its checkpoint and the time
// it took; one that ends records its output.
func (q *search) continued(ctx context.Context, ck *Checkpoints, m *tlaModule, module string, c tlcCheck, cfg string, args []string, meta, main string, limit time.Duration) checker.Output {
	fail := func(err error) checker.Output {
		return checker.Output{Code: -1, Problem: manifest.OneLine(err.Error())}
	}
	text, err := os.ReadFile(filepath.Join(m.dir, module+".tla"))
	if err != nil {
		return fail(err)
	}
	dir := filepath.Join(ck.Dir, "checks", checkKey(text, c, cfg))
	var done checkRecord
	switch err := readJSON(filepath.Join(dir, "done.json"), &done); {
	case err == nil:
		q.note("%s of %s ended in an earlier Job of row %s; its output is read from %s", c.op, module, ck.Row, dir)
		return checker.Output{Text: done.Text, Problem: done.Problem, Code: done.Code, Elapsed: done.Elapsed, CPU: done.CPU, Timeout: done.Timeout}
	case !errors.Is(err, fs.ErrNotExist):
		return fail(err)
	}
	var state checkpointRecord
	if err := readJSON(filepath.Join(dir, "checkpoint.json"), &state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	finish := func(out checker.Output) checker.Output {
		record := checkRecord{Text: out.Text, Problem: out.Problem, Code: out.Code, Elapsed: out.Elapsed, CPU: out.CPU, Timeout: out.Timeout}
		if err := writeJSON(filepath.Join(dir, "done.json"), record); err != nil {
			q.note("cannot record the output of %s in %s: %v", c.op, dir, err)
		}
		return out
	}
	remaining := limit - state.Spent
	if remaining <= 0 {
		spent := state.Spent
		return finish(checker.Output{Code: -1, Problem: checker.TimedOutAfter(limit), Timeout: limit, Elapsed: &spent})
	}
	args = append(args, "-checkpoint", strconv.Itoa(ck.Every))
	if state.Run != "" {
		local := filepath.Join(meta, state.Run)
		if err := os.CopyFS(local, os.DirFS(filepath.Join(dir, generation(state.Generation), state.Run))); err != nil {
			return fail(fmt.Errorf("recover the checkpoint of %s from %s: %w", c.op, dir, err))
		}
		states := "unknown"
		if state.States != nil {
			states = strconv.FormatUint(*state.States, 10)
		}
		q.note("%s of %s recovers its checkpoint of %s distinct states from %s", c.op, module, states, dir)
		args = append(args, "-recover", local)
	}
	args = append(args, "-metadir", meta, main)
	spent := state.Spent // The check's time in the row's earlier Jobs.
	var run string       // TLC's run directory under meta, as its checkpoint names it.
	var states *uint64
	started := time.Now()
	watch := func(line string, pause func() func()) {
		if match := tlcDistinct.FindStringSubmatch(line); match != nil {
			if n, err := strconv.ParseUint(strings.ReplaceAll(match[1], ",", ""), 10, 64); err == nil {
				states = &n
			}
		}
		if match := tlcCheckpointStart.FindStringSubmatch(line); match != nil {
			run = filepath.Base(strings.TrimSpace(match[1]))
		}
		if tlcRecovered.MatchString(line) {
			q.note("%s of %s: TLC: %s", c.op, module, line)
		}
		if !tlcCheckpointEnd.MatchString(line) || run == "" {
			return
		}
		resume := pause()
		copying := time.Now()
		next := checkpointRecord{Generation: state.Generation + 1, Run: run, Spent: spent + time.Since(started), States: states}
		err := publish(dir, filepath.Join(meta, run), next, state.Generation)
		resume()
		took := time.Since(copying)
		ck.copied(took)
		if err != nil {
			q.note("cannot copy the checkpoint of %s to %s: %v", c.op, dir, err)
			return
		}
		q.note("%s of %s: copied TLC's checkpoint %d to %s in %.1fs", c.op, module, next.Generation, dir, took.Seconds())
		state = next
	}
	out := q.session.captureSlots(ctx, checker.Command{Args: args, Dir: m.dir, Env: q.env, Timeout: remaining, Watch: watch}, q.workers)
	if out.Elapsed != nil {
		total := spent + *out.Elapsed
		out.Elapsed = &total
		state.Spent = total
	}
	if out.TimedOut() { // The bound of every run of the check, not of this Job's part.
		out.Problem, out.Timeout = checker.TimedOutAfter(limit), limit
	}
	if ctx.Err() != nil {
		if err := writeJSON(filepath.Join(dir, "checkpoint.json"), state); err != nil {
			q.note("cannot record the time %s took in %s: %v", c.op, dir, err)
		}
		return out
	}
	return finish(out)
}

func generation(n int) string { return "g" + strconv.Itoa(n) }

// publish copies TLC's run directory src, stopped after a checkpoint it completed, into the
// check's next generation, then names that generation in checkpoint.json, then removes the
// generation before it. A Job that ends inside it leaves the generation checkpoint.json names
// whole: an object store writes each file whole, and the record is written last.
func publish(dir, src string, next checkpointRecord, previous int) error {
	target := filepath.Join(dir, generation(next.Generation))
	if err := os.RemoveAll(target); err != nil { // What a Job that ended inside a copy left.
		return err
	}
	if err := os.CopyFS(filepath.Join(target, next.Run), os.DirFS(src)); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(dir, "checkpoint.json"), next); err != nil {
		return err
	}
	if previous != 0 {
		return os.RemoveAll(filepath.Join(dir, generation(previous)))
	}
	return nil
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

// writeJSON writes value to a file beside path and renames it over path, so a reader finds the
// old record or the new one.
func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", data, 0o644); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// note writes one line about the run to standard error.
func (s *session) note(format string, args ...any) {
	if s.Stderr != nil {
		fmt.Fprintf(s.Stderr, "models: "+format+"\n", args...)
	}
}
