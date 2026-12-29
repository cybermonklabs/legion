package pace

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// The modes of a run: the smoke loads the day's first minute and asks only that every slice passes
// it under the bound; the day loads all of it and judges the replica's pace.
const (
	SmokeMode = "smoke"
	DayMode   = "day"
)

// What a run must show: a pass, or for a fault's whole day a miss of the pace under the bound.
const (
	ExpectPass = "pass"
	ExpectFail = "fail"
)

// Result is the record of one pace run.
type Result struct {
	Mode     string                `json:"mode"`
	Args     []string              `json:"args"`
	Commit   string                `json:"commit,omitempty"`
	Fault    string                `json:"fault,omitempty"`
	Excluded []Excluded            `json:"excluded"`
	Server   string                `json:"nats_server"`
	Replay   Replay                `json:"replay"`
	From     time.Time             `json:"from"`
	End      time.Time             `json:"end"`
	Load     Load                  `json:"load"`
	Replica  Replica               `json:"replica"`
	Limits   Limits                `json:"limits"`
	Run      fanouttest.ReplicaRun `json:"run"`
	Windows  []fanouttest.Window   `json:"windows"`
	Judged   fanouttest.Judged     `json:"judged"`
	Failures []string              `json:"failures"`
	Expected string                `json:"expected"`
	Pass     bool                  `json:"pass"`
}

// Excluded is a patch a measured run applies to its scratch commit, with the reason it does.
type Excluded struct {
	Patch  string `json:"patch"`
	Reason string `json:"reason"`
}

// Replay is the staged day the run read.
type Replay struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Load is what the run wrote into the rig's log.
type Load struct {
	Messages int64   `json:"messages"`
	Lists    int64   `json:"lists"`
	Grown    int64   `json:"grown"`
	FirstSeq uint64  `json:"first_seq"`
	LastSeq  uint64  `json:"last_seq"`
	Seconds  float64 `json:"seconds"`
}

// Replica is the replica's container: its image, the limits Docker gave it, how it ended, and
// the time it had and took.
type Replica struct {
	Image         string  `json:"image"`
	NanoCPUs      int64   `json:"nano_cpus"`
	Memory        int64   `json:"memory"`
	MemorySwap    int64   `json:"memory_swap"`
	NetworkMode   string  `json:"network_mode"`
	ExitCode      int     `json:"exit_code"`
	OOMKilled     bool    `json:"oom_killed"`
	GiveUpSeconds float64 `json:"give_up_seconds"`
	WallSeconds   float64 `json:"wall_seconds"`
}

// Settle sets r's failures, what it must show and whether it passed, and is nil where it shows
// that: a pass, or for a fault's whole day a miss of the pace by a replica that ended under the
// bound. A failure of the bound, of the replica's end or of a slice's run counts in every mode; the
// pace bars count only for the whole day.
func (r *Result) Settle(processes []string) error {
	r.Failures = JudgeLimits(r.Limits, processes)
	if r.Replica.ExitCode != 0 || r.Replica.OOMKilled {
		r.Failures = append(r.Failures, fmt.Sprintf("the replica exited %d (killed for its memory: %v)", r.Replica.ExitCode, r.Replica.OOMKilled))
	}
	held := len(r.Failures) == 0
	if len(r.Run.Slices) == 0 {
		r.Failures = append(r.Failures, "the replica recorded no slice")
	}
	if r.Mode == DayMode {
		r.Failures = append(r.Failures, r.Judged.Failures...)
	} else {
		for _, s := range r.Run.Slices {
			if !s.Done || s.Err != "" {
				r.Failures = append(r.Failures, fmt.Sprintf("slice %d did not pass the loaded span in %.0f s: %s", s.Slice, s.Seconds, s.Err))
			}
		}
	}
	r.Pass = len(r.Failures) == 0
	r.Expected = ExpectPass
	if r.Fault != "" && r.Mode == DayMode {
		r.Expected = ExpectFail
		switch {
		case !held:
			return fmt.Errorf("the run under fault %s did not end under the bound, so its miss measures nothing: %s", r.Fault, strings.Join(r.Failures, "; "))
		case len(r.Judged.Failures) == 0:
			return fmt.Errorf("the run under fault %s kept the pace: a fault's day must miss it", r.Fault)
		}
		return nil
	}
	if !r.Pass {
		return errors.New(strings.Join(r.Failures, "\n"))
	}
	return nil
}

// Applied reports whether the tree that read reads holds patch: each line the patch adds is a line
// of the file it adds it to, read by its path from the repository's root.
func Applied(patch []byte, read func(path string) ([]byte, error)) (bool, error) {
	added := map[string][]string{}
	var order []string
	file := ""
	for line := range strings.Lines(string(patch)) {
		line = strings.TrimSuffix(line, "\n")
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = strings.TrimPrefix(strings.TrimPrefix(line, "+++ "), "b/")
			order = append(order, file)
		case strings.HasPrefix(line, "+") && file != "":
			added[file] = append(added[file], line[1:])
		}
	}
	if len(added) == 0 {
		return false, errors.New("the patch adds no line")
	}
	for _, path := range order {
		data, err := read(path)
		if err != nil {
			return false, fmt.Errorf("read %s, which the patch changes: %w", path, err)
		}
		lines := strings.Split(string(data), "\n")
		for _, want := range added[path] {
			if !slices.Contains(lines, want) {
				return false, nil
			}
		}
	}
	return true, nil
}

// Summarize is r in a few lines: its verdict, the bound, the load, the replica, each window and
// slice, and each failure.
func Summarize(r Result) string {
	var b strings.Builder
	verdict := "PASS"
	if !r.Pass {
		verdict = "FAIL"
	}
	fault := "none"
	if r.Fault != "" {
		fault = r.Fault
	}
	fmt.Fprintf(&b, "pace %s (expected: %s): %s mode, fault %s, %d slices, %s to %s of the day\n",
		verdict, r.Expected, r.Mode, fault, len(r.Run.Slices), r.From.Format(time.RFC3339), r.End.Format(time.RFC3339))
	if r.Commit != "" {
		fmt.Fprintf(&b, "commit %s, args %s\n", r.Commit, strings.Join(r.Args, " "))
	}
	for _, e := range r.Excluded {
		fmt.Fprintf(&b, "excluded: %s (%s)\n", e.Patch, e.Reason)
	}
	if l := r.Limits; l.Before != nil && l.After != nil {
		swap := "unread"
		if l.SwapTotal != nil {
			swap = fmt.Sprintf("%d MiB", *l.SwapTotal>>20)
		}
		fmt.Fprintf(&b, "bound: cpu.max %s, memory.max %s, memory.swap.max %q, host swap %s, GOMAXPROCS %d; %.2f cores on average, memory.peak %d MiB, throttled %d of %d periods\n",
			l.Before.CPUMax, l.Before.MemoryMax, l.Before.MemorySwapMax, swap, l.GOMAXPROCS, l.CoresUsed(), l.After.MemoryPeak>>20,
			l.After.CPUStat["nr_throttled"]-l.Before.CPUStat["nr_throttled"], l.After.CPUStat["nr_periods"]-l.Before.CPUStat["nr_periods"])
	}
	names := make([]string, 0, len(r.Limits.Cores))
	for name := range r.Limits.Cores {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fmt.Fprintf(&b, "cores of %s: %s\n", name, r.Limits.Cores[name])
	}
	fmt.Fprintf(&b, "replica: %s, %d nano-CPUs, %d bytes (swap %d), network %s, exit %d, killed for its memory %v, %.1f s of %.0f s given\n",
		r.Replica.Image, r.Replica.NanoCPUs, r.Replica.Memory, r.Replica.MemorySwap, r.Replica.NetworkMode, r.Replica.ExitCode, r.Replica.OOMKilled, r.Replica.WallSeconds, r.Replica.GiveUpSeconds)
	fmt.Fprintf(&b, "load: %d messages, %d list entries (log %d to %d), %d grown past their size, in %.1f s; replay %s, %d bytes, sha256 %s; %s\n",
		r.Load.Messages, r.Load.Lists, r.Load.FirstSeq, r.Load.LastSeq, r.Load.Grown, r.Load.Seconds, r.Replay.Path, r.Replay.Bytes, r.Replay.SHA256, r.Server)
	for i, w := range r.Windows {
		fmt.Fprintf(&b, "\n%s from %s, %.0f s of the day: %d messages, %d copies on the day\n", w.Name, w.From.Format(time.RFC3339), w.Seconds, w.Messages, w.RealCopies)
		line := func(name string, m fanouttest.Measured) {
			fmt.Fprintf(&b, "  %-8s %9.1f msg/s (bar %4.0f) %9.1f copies/s (bar %7.1f) in %8.1f s\n", name, m.MessagesPerSecond, m.MessagesBar, m.CopiesPerSecond, m.CopiesBar, m.Seconds)
		}
		if i < len(r.Judged.Replica) {
			line("replica", r.Judged.Replica[i])
		}
		for s, measured := range r.Judged.Slices {
			if i < len(measured) && s < len(r.Run.Slices) {
				line(fmt.Sprintf("slice %d", r.Run.Slices[s].Slice), measured[i])
			}
		}
	}
	fmt.Fprintln(&b)
	for _, s := range r.Run.Slices {
		fmt.Fprintf(&b, "slice %d: done %v in %.1f s, read %d, %d copies (%d not stored), %d rows (%d refused, %d unanswered, %d settled), %d places, %d forged, dropped %v, %d behind %s\n",
			s.Slice, s.Done, s.Seconds, s.Read, s.Copies, s.CopyErrors, s.Rows, s.RowRefusals, s.RowUnknown, s.RowSettles, s.Places, s.Forged, s.Dropped, s.Behind, s.Err)
	}
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "failed: %s\n", f)
	}
	return b.String()
}

// Write writes r's summary to summary.txt and r itself to result.json in dir, and gives the
// summary.
func Write(r Result, dir string) (string, error) {
	summary := Summarize(r)
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return summary, err
	}
	return summary, errors.Join(
		os.WriteFile(filepath.Join(dir, "summary.txt"), []byte(summary), 0o644),
		os.WriteFile(filepath.Join(dir, "result.json"), append(data, '\n'), 0o644),
	)
}
