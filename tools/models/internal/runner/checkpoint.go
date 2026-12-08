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
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// Checkpoints is where a row's checks continue across build Jobs (run --checkpoint-dir): a
// directory the row's Job mounts from the build bucket, one for each row and commit. Each TLC run
// of the row checkpoints into its local metadir every Every minutes, and each checkpoint TLC
// completes is copied here while TLC is stopped. A later run of the same row and commit recovers
// the checkpoint of the same check (-recover); a check of any kind that ended in an earlier Job is
// read from here and not run again; a check that is not a TLC run, which cannot continue from a
// checkpoint, starts only where the Job's own time has room for its whole bound; and a check's
// runs in all the row's Jobs share its one bound.
type Checkpoints struct {
	Dir                       string
	Model, Depth, Row, Commit string
	Every                     int           // Minutes between TLC's checkpoints (-checkpoint).
	Deadline                  time.Time     // The Job's end; zero lets each check run to its bound.
	Beat, Slice               time.Duration // Ledger renewal interval and prepaid runtime.

	ledgerWrite func(string, any) error // Tests can stall or refuse ledger writes.

	mu      sync.Mutex
	longest time.Duration     // The longest copy of a checkpoint so far.
	grew    chan struct{}     // Closed when longest grows.
	digests map[string]string // Each scratch tree's digest, read before its first check.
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
	return &Checkpoints{Dir: dir, Model: model, Depth: depth, Row: row, Commit: commit, Every: every, Deadline: deadline,
		Beat: ledgerBeat, Slice: ledgerSlice, grew: make(chan struct{})}, nil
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

func (j jobTime) Error() string { return "reached the build Job's own time" + j.tail() }

// tail names the row's continuation: what each check that the run leaves to the next Job says.
func (c *Checkpoints) tail() string {
	return fmt.Sprintf("; row %s continues in its next Job, from its TLC checkpoints in %s (job %s --depth %s --row %s --commit %s)",
		c.Row, c.Dir, c.Model, c.Depth, c.Row, c.Commit)
}

// left is the detail of a check that cannot continue from a checkpoint, whose bound passes what
// is left of the Job's own time, so it does not start and waits for the next Job; or "".
func (c *Checkpoints) left(bound time.Duration) string {
	if c.Deadline.IsZero() {
		return ""
	}
	at, _ := c.ownTime()
	if rest := time.Until(at); rest < bound {
		return fmt.Sprintf("left for the next Job: its %gs bound passes the %ds left of the build Job's own time", bound.Seconds(), int64(max(0, rest)/time.Second)) + c.tail()
	}
	return ""
}

// leftToNextJob reports the detail of a check the run left to the row's next Job, whose detail a
// check that stands on it takes as its own: it has no result for the same reason.
func (s *session) leftToNextJob(v verdict.Verdict) (string, bool) {
	ck := s.options.Checkpoints
	if ck == nil || v.Status != verdict.NoResult || !strings.HasSuffix(v.Detail, ck.tail()) {
		return "", false
	}
	return v.Detail, true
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

// checkRecord is the output of a check that ended in an earlier Job: a TLC run's, a simulation's
// with its seed, or an Apalache check's with the result it wrote.
type checkRecord struct {
	checker.Output
	Seed   string
	Result []byte
}

// digest names the contents of a scratch tree, read before its first check: each file's path and
// bytes, and each link's target. Two trees with one digest give each check the same input.
func (c *Checkpoints) digest(tree string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if d, ok := c.digests[tree]; ok {
		return d, nil
	}
	sum := sha256.New()
	err := filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(tree, path)
		fmt.Fprintf(sum, "%s\x00%d\x00", rel, entry.Type())
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			sum.Write([]byte(target))
			return err
		}
		data, err := os.ReadFile(path)
		sum.Write(data)
		sum.Write([]byte{0})
		return err
	})
	if err != nil {
		return "", err
	}
	if c.digests == nil {
		c.digests = map[string]string{}
	}
	c.digests[tree] = hex.EncodeToString(sum.Sum(nil))
	return c.digests[tree], nil
}

// forget drops a removed tree's digest: a later tree at its path holds a text of its own.
func (c *Checkpoints) forget(tree string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.digests, tree)
}

// whole records and replays a check that cannot resume mid-run. It holds the checker's slots
// before checking the Job's remaining time. An interrupted attempt restarts whole in a later
// Job, but its time still counts against the check's one bound.
func (q *search) whole(ctx context.Context, ck *Checkpoints, tree, check string, bound time.Duration, run func(context.Context, time.Duration) (checker.Output, string, []byte)) (checker.Output, string, []byte) {
	fail := func(err error) (checker.Output, string, []byte) {
		return checker.Output{Code: -1, Problem: manifest.OneLine(err.Error())}, "", nil
	}
	digest, err := ck.digest(tree)
	if err != nil {
		return fail(err)
	}
	sum := sha256.Sum256([]byte(digest + "\x00" + check))
	dir := filepath.Join(ck.Dir, "checks", hex.EncodeToString(sum[:])[:32])
	var done checkRecord
	switch err := readJSON(filepath.Join(dir, "done.json"), &done); {
	case err == nil:
		q.note("%s ended in an earlier Job of row %s; its output is read from %s", check, ck.Row, dir)
		return done.Output, done.Seed, done.Result
	case !errors.Is(err, fs.ErrNotExist):
		return fail(err)
	}
	var state checkpointRecord
	if err := readJSON(filepath.Join(dir, "checkpoint.json"), &state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	ledger, err := readLedger(dir, state.Spent, bound)
	if err != nil {
		return fail(fmt.Errorf("read ledger %s: %w%s", dir, err, ck.tail()))
	}
	finish := func(out checker.Output, seed string, result []byte) (checker.Output, string, []byte) {
		record := checkRecord{Output: out, Seed: seed, Result: result}
		if err := writeJSON(filepath.Join(dir, "done.json"), record); err != nil {
			q.note("cannot record the output of %s in %s: %v", check, dir, err)
		}
		return out, seed, result
	}
	remaining := bound - ledger.charged
	if remaining <= 0 {
		return finish(checker.Output{Code: -1, Problem: ledger.detail(ck, checker.TimedOutAfter(bound)), Timeout: bound, Elapsed: &ledger.measured}, "", nil)
	}
	hold := func() (func(), checker.Output) { return q.holdSlots(ctx, 1) }
	if q.call.Bounded() {
		hold = func() (func(), checker.Output) { return q.holdAllSlots(ctx) }
	}
	release, out := hold()
	if release == nil {
		return out, "", nil
	}
	defer release()
	if left := ck.left(remaining); left != "" {
		return checker.Output{Code: -1, Problem: ledger.detail(ck, left)}, "", nil
	}
	attempt, child, err := ledger.open(ctx, ck, bound)
	if err != nil {
		return fail(fmt.Errorf("open ledger %s: %w%s", ledger.dir, err, ck.tail()))
	}
	defer attempt.abandon()
	var seed string
	var result []byte
	if child.Err() == nil {
		out, seed, result = run(child, remaining)
	} else {
		out = checker.Output{Code: -1, Problem: limitDetail(child, checker.Interrupted)}
	}
	out, err = attempt.close(out)
	if err != nil {
		q.note("cannot close ledger %s: %v", ledger.dir, err)
	}
	if ctx.Err() != nil || strings.HasSuffix(out.Problem, ck.tail()) {
		return out, seed, result
	}
	if out.Elapsed == nil {
		return out, seed, result // It did not start.
	}
	return finish(out, seed, result)
}

// checkpointRecord names a TLC checkpoint and its distinct-state count. Spent is
// read only to import a legacy store's unverified time into the ledger.
type checkpointRecord struct {
	Generation int
	Run        string
	Spent      time.Duration `json:",omitempty"`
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
// it took; one that ends records its output and then removes its checkpoint. held is as runTLC's.
func (q *search) continued(ctx context.Context, ck *Checkpoints, m *tlaModule, module string, c tlcCheck, cfg string, args []string, meta, main string, limit time.Duration, held func()) checker.Output {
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
		return done.Output
	case !errors.Is(err, fs.ErrNotExist):
		return fail(err)
	}
	var state checkpointRecord
	if err := readJSON(filepath.Join(dir, "checkpoint.json"), &state); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	ledger, err := readLedger(dir, state.Spent, limit)
	if err != nil {
		return fail(fmt.Errorf("read ledger %s: %w%s", dir, err, ck.tail()))
	}
	state.Spent = 0 // New checkpoint records carry no accounting balance.
	finish := func(out checker.Output) checker.Output {
		record := checkRecord{Output: out}
		if err := writeJSON(filepath.Join(dir, "done.json"), record); err != nil {
			q.note("cannot record the output of %s in %s: %v", c.op, dir, err)
			return out // A later Job runs the check again, and recovers its checkpoint.
		}
		// A check that has ended keeps no checkpoint: a later Job of the row reads only its
		// done.json. A removal that fails leaves the result as it is.
		if err := removeGenerations(dir); err != nil {
			q.note("cannot remove the checkpoint of %s from %s: %v", c.op, dir, err)
		}
		return out
	}
	remaining := limit - ledger.charged
	if remaining <= 0 {
		return finish(checker.Output{Code: -1, Problem: ledger.detail(ck, checker.TimedOutAfter(limit)), Timeout: limit, Elapsed: &ledger.measured})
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
	var run string // TLC's run directory under meta, as its checkpoint names it.
	var states *uint64
	awaitProgress := false // Only the next line can supply this checkpoint's Progress count.
	watch := func(line string, pause func() func()) {
		if match := tlcDistinct.FindStringSubmatch(line); match != nil {
			if n, err := strconv.ParseUint(strings.ReplaceAll(match[1], ",", ""), 10, 64); err == nil {
				states = &n
			}
		}
		if match := tlcCheckpointStart.FindStringSubmatch(line); match != nil {
			run = filepath.Base(strings.TrimSpace(match[1]))
		}
		if awaitProgress {
			awaitProgress = false
			if strings.HasPrefix(line, "Progress(") && tlcDistinct.MatchString(line) {
				state.States = states
				if err := writeJSON(filepath.Join(dir, "checkpoint.json"), state); err != nil {
					q.note("cannot record the state count of %s in %s: %v", c.op, dir, err)
				}
			}
		}
		if tlcRecovered.MatchString(line) {
			q.note("%s of %s: TLC: %s", c.op, module, line)
		}
		if !tlcCheckpointEnd.MatchString(line) || run == "" {
			return
		}
		resume := pause()
		copying := time.Now()
		next := checkpointRecord{Generation: state.Generation + 1, Run: run, States: states}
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
		awaitProgress = true
	}
	release, out := q.holdSlotsFor(ctx, q.workers, slotTLC, held)
	if release == nil {
		return out
	}
	defer release()
	attempt, child, err := ledger.open(ctx, ck, limit)
	if err != nil {
		return fail(fmt.Errorf("open ledger %s: %w%s", ledger.dir, err, ck.tail()))
	}
	defer attempt.abandon()
	if child.Err() == nil {
		out = q.session.captureHeld(child, checker.Command{Args: args, Dir: m.dir, Env: q.env, Timeout: remaining, Watch: watch})
	} else {
		out = checker.Output{Code: -1, Problem: limitDetail(child, checker.Interrupted)}
	}
	out, err = attempt.close(out)
	if err != nil {
		q.note("cannot close ledger %s: %v", ledger.dir, err)
	}
	if ctx.Err() != nil || strings.HasSuffix(out.Problem, ck.tail()) {
		return out
	}
	return finish(out)
}

func generation(n int) string { return "g" + strconv.Itoa(n) }

// removeGenerations removes every checkpoint generation of a check's directory: the one
// checkpoint.json names, and any a Job left that ended inside a copy. It keeps done.json and
// checkpoint.json.
func removeGenerations(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if n, err := strconv.Atoi(strings.TrimPrefix(entry.Name(), "g")); err == nil && entry.IsDir() && entry.Name() == generation(n) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, entry.Name())))
		}
	}
	return errors.Join(errs...)
}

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
