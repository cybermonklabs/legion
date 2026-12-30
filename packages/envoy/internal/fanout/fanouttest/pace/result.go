package pace

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// What a run ended as. A run gives no result where its record does not show the arrangement: it says
// nothing of the program, for or against.
const (
	Passed   = "pass"
	Missed   = "miss"
	NoResult = "no result"
	// OnceMore is a run that met every bar while the log stored the messages late on a machine with room:
	// its window is run once more.
	OnceMore = "once more"
)

// Result is the record of one pace run.
type Result struct {
	Args        []string               `json:"args"`
	Commit      string                 `json:"commit,omitempty"`
	Fault       string                 `json:"fault,omitempty"`
	Excluded    []Excluded             `json:"excluded"`
	Arrangement fanouttest.Arrangement `json:"arrangement"`
	QuietOpen   int                    `json:"quiet_open"`
	// Repeated says that an earlier run of the window ended as OnceMore.
	Repeated bool `json:"repeated"`
	// Ended is why the run ended before its stores were read, or empty.
	Ended    string                `json:"ended,omitempty"`
	Replay   Replay                `json:"replay"`
	From     time.Time             `json:"from"`
	End      time.Time             `json:"end"`
	Servers  Servers               `json:"servers"`
	Load     Load                  `json:"load"`
	Replica  Replica               `json:"replica"`
	Limits   Limits                `json:"limits"`
	Run      fanouttest.ReplicaRun `json:"run"`
	Judged   fanouttest.Judged     `json:"judged"`
	Failures []string              `json:"failures"`
	NoResult []string              `json:"no_result"`
	Again    string                `json:"again,omitempty"`
	Expected string                `json:"expected"`
	Outcome  string                `json:"outcome"`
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

// Servers are the rig's three members: what each reports of itself, the settings a run needs, and what
// they, the loader and the machine took from the first message on.
type Servers struct {
	Versions   []string                   `json:"versions"`
	SyncAlways bool                       `json:"sync_always"`
	Wait       fanouttest.StreamEntries   `json:"wait"`
	Disk       string                     `json:"disk"`
	Mailboxes  string                     `json:"mailboxes"`
	Entries    []fanouttest.StreamEntries `json:"entries"`
	// Ended are the members that ended by themselves during the run.
	Ended []string       `json:"ended,omitempty"`
	Use   fanouttest.Use `json:"use"`
	// Minutes are the machine's CPU in each minute of the window.
	Minutes []fanouttest.MinuteUse `json:"minutes"`
}

// Load is what the run wrote into the rig's log, in all of its sets.
type Load struct {
	Messages     int64   `json:"messages"`
	LeadMessages int64   `json:"lead_messages"`
	Lists        int64   `json:"lists"`
	Grown        int64   `json:"grown"`
	FirstSeq     uint64  `json:"first_seq"`
	LastSeq      uint64  `json:"last_seq"`
	Seconds      float64 `json:"seconds"`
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

func (r *Result) measured() bool { return r.Arrangement.Name != fanouttest.Smoke }

// HotShare is the share of its CPU above which a minute of the test's machine can have slowed the
// servers.
const HotShare = 0.8

// Settle sets r's failures, its outcome and what it must show, and is nil where it shows that: a pass,
// or for a fault's measured run a miss.
//
// Some reasons for no result go before a missed bar, since the run then measured something else: a
// record that lacks a setting of the servers, the replica's bound or a process's cores, and a loader that was not on time. The others count only where no bar was
// missed. A server that ended by itself is the program's own miss, as a replica that did is.
//
// Where the log stored the messages late on a machine that had room in each minute of the window, the
// bars count from when the loader sent them. A run that meets them so is run once more.
func (r *Result) Settle(processes []string) error {
	r.NoResult, r.Failures, r.Again = JudgeLimits(r.Limits, processes), nil, ""
	none := func(format string, args ...any) { r.NoResult = append(r.NoResult, fmt.Sprintf(format, args...)) }
	if !r.Servers.SyncAlways {
		none("the record does not show that the servers sync each write")
	}
	if r.measured() && r.Servers.Wait.Entries == 0 {
		none("the record does not show that the servers' leaders wait")
	}
	if r.Judged.SentLate != "" {
		none("%s", r.Judged.SentLate)
	}

	toItsEnd := r.Ended == "" && r.Run.Stopped == ""
	minutes := 0
	if r.Arrangement.Paced && r.Arrangement.Bars != fanouttest.NoBars {
		minutes = int((r.Arrangement.Span + time.Minute - 1) / time.Minute)
	}
	lacksMinutes := toItsEnd && len(r.Servers.Minutes) < minutes
	hot := slices.IndexFunc(r.Servers.Minutes, func(m fanouttest.MinuteUse) bool { return max(m.Container, m.Machine) > HotShare })
	hadRoom := len(r.Servers.Minutes) > 0 && !lacksMinutes && hot < 0

	if r.Replica.ExitCode != 0 || r.Replica.OOMKilled {
		r.Failures = append(r.Failures, fmt.Sprintf("the replica exited %d (killed for its memory: %v)", r.Replica.ExitCode, r.Replica.OOMKilled))
	}
	for _, server := range r.Servers.Ended {
		r.Failures = append(r.Failures, "a server ended during the run: "+server)
	}
	if r.Judged.LoggedLate != "" && hadRoom {
		r.Failures = append(r.Failures, r.Judged.FailuresFromSent...)
		if len(r.Failures) == 0 && toItsEnd {
			r.Again = r.Judged.LoggedLate + ", the machine had room in each minute, and every bar is met from when they were sent"
			if r.Repeated {
				r.Failures = append(r.Failures, r.Again+", for the second time in this window")
			}
		}
	} else {
		r.Failures = append(r.Failures, r.Judged.Failures...)
	}
	if len(r.Failures) == 0 {
		if lacksMinutes {
			none("the record holds the machine's CPU for %d minutes of a window of %s", len(r.Servers.Minutes), r.Arrangement.Span)
		}
		if r.Judged.LoggedLate != "" && hot >= 0 {
			m := r.Servers.Minutes[hot]
			none("%s, and the machine's CPU was at %.0f%% in the minute from %s", r.Judged.LoggedLate, 100*max(m.Container, m.Machine), m.From.Format(time.RFC3339))
		}
		if r.Run.Stopped != "" {
			none("the run was stopped: %s", r.Run.Stopped)
		}
		if r.Ended != "" {
			none("the run ended before it could be judged: %s", r.Ended)
		}
	}

	switch {
	case len(r.NoResult) > 0:
		r.Outcome = NoResult
	case len(r.Failures) > 0:
		r.Outcome = Missed
	case r.Again != "":
		r.Outcome = OnceMore
	default:
		r.Outcome = Passed
	}
	r.Expected = Passed
	if r.Fault != "" && r.measured() {
		r.Expected = Missed
	}
	if r.Outcome == r.Expected {
		return nil
	}
	reasons := append(slices.Clone(r.NoResult), r.Failures...)
	if r.Outcome == OnceMore {
		reasons = append(reasons, r.Again)
	}
	return fmt.Errorf("%s, want a %s under fault %q: %s", r.Outcome, r.Expected, r.Fault, strings.Join(reasons, "\n"))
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

func busiest(minutes []fanouttest.MinuteUse) *fanouttest.MinuteUse {
	var most *fanouttest.MinuteUse
	for i := range minutes {
		if most == nil || minutes[i].Container > most.Container {
			most = &minutes[i]
		}
	}
	return most
}

// Summarize is r in a few lines: its outcome, the bound, the load, the servers, each slice and each
// reason.
func Summarize(r Result) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	fault := "none"
	if r.Fault != "" {
		fault = r.Fault
	}
	a, j := r.Arrangement, r.Judged
	line("pace %s (expected: %s): %s, %d sets, fault %s, %s to %s of the day", strings.ToUpper(r.Outcome), r.Expected, a.Name, a.Sets, fault, r.From.Format(time.RFC3339), r.End.Format(time.RFC3339))
	if r.Commit != "" {
		line("commit %s, args %s", r.Commit, strings.Join(r.Args, " "))
	}
	for _, e := range r.Excluded {
		line("excluded: %s (%s)", e.Patch, e.Reason)
	}
	if l := r.Limits; l.Before != nil && l.After != nil {
		swap := "unread"
		if l.SwapTotal != nil {
			swap = fmt.Sprintf("%d MiB", *l.SwapTotal>>20)
		}
		line("bound: cpu.max %s, memory.max %s, memory.swap.max %q, host swap %s; %.2f cores on average, memory.peak %d MiB, throttled %d of %d periods",
			l.Before.CPUMax, l.Before.MemoryMax, l.Before.MemorySwapMax, swap, l.CoresUsed(), l.After.MemoryPeak>>20,
			l.After.CPUStat["nr_throttled"]-l.Before.CPUStat["nr_throttled"], l.After.CPUStat["nr_periods"]-l.Before.CPUStat["nr_periods"])
	}
	if most := busiest(r.Limits.Minutes); most != nil {
		line("replica's CPU: at most %.1f%% of its limit, in the minute from %s of %d minutes", 100*most.Container, most.From.Format("15:04:05"), len(r.Limits.Minutes))
	}
	for _, name := range slices.Sorted(maps.Keys(r.Limits.Cores)) {
		p := r.Limits.Procs[name]
		line("cores of %s: %s, GOMAXPROCS %d, %d visible", name, r.Limits.Cores[name], p.GOMAXPROCS, p.Visible)
	}
	line("replica: %s, %d nano-CPUs, %d bytes (swap %d), network %s, exit %d, killed for its memory %v, %.1f s of %.0f s given, %d copies to quiet sessions at a time",
		r.Replica.Image, r.Replica.NanoCPUs, r.Replica.Memory, r.Replica.MemorySwap, r.Replica.NetworkMode, r.Replica.ExitCode, r.Replica.OOMKilled, r.Replica.WallSeconds, r.Replica.GiveUpSeconds, r.QuietOpen)
	line("load: %d messages (%d before the window), %d list entries (log %d to %d), %d grown past their size, in %.1f s; replay %s, %d bytes, sha256 %s",
		r.Load.Messages, r.Load.LeadMessages, r.Load.Lists, r.Load.FirstSeq, r.Load.LastSeq, r.Load.Grown, r.Load.Seconds, r.Replay.Path, r.Replay.Bytes, r.Replay.SHA256)
	if a.Paced {
		line("pace: sent over %s late %d of %d (p99 %.3f s, most %.3f s); stored over %s after that %d of %d, %.2f%% (p99 %.3f s, most %.3f s)", fanouttest.SentWithin, j.Sent.Late, j.Sent.Copies, j.Sent.P99, j.Sent.Most,
			fanouttest.LoggedWithin, j.Logged.Late, j.Logged.Copies, 100*j.Logged.Share(), j.Logged.P99, j.Logged.Most)
	}
	s := r.Servers
	line("servers: %s; sync always %v; a leader made %d entries of %d messages in %.2f s; stores on %s, mailboxes %s at the start", strings.Join(slices.Compact(slices.Clone(s.Versions)), ", "), s.SyncAlways, s.Wait.Entries, s.Wait.Messages, s.Wait.Seconds, s.Disk, s.Mailboxes)
	for _, e := range s.Entries {
		line("  %-24s %9.1f messages/s (peak %8.1f), %6.1f entries/s (peak %6.1f)", e.Stream, float64(e.Messages)/max(e.Seconds, 1e-6), e.PeakMessagesPerSecond, float64(e.Entries)/max(e.Seconds, 1e-6), e.PeakEntriesPerSecond)
	}
	for _, u := range s.Use.Processes {
		line("  %-24s %5.2f cores (peak %5.2f), %7.2f MB/s written (peak %7.2f), %d MiB resident", u.Process, u.Cores, u.PeakCores, u.WrittenPerSecond/1e6, u.PeakWrittenASecond/1e6, u.PeakResidentBytes>>20)
	}
	m := s.Use.Machine
	line("  container                %5.2f cores (peak %5.2f) under cpu.max %s; machine %.1f of %d cores busy (peak %.1f)", m.Cores, m.PeakCores, m.CPUMax, m.NodeBusy, m.NodeCores, m.PeakNodeBusy)
	for _, minute := range s.Minutes {
		line("  minute from %s: container at %.1f%% of its CPU, machine at %.1f%%", minute.From.Format("15:04:05"), 100*minute.Container, 100*minute.Machine)
	}
	line("  write and sync of 4 KiB  median %.1f ms, p99 %.1f ms, most %.1f ms over %d", 1e3*s.Use.Syncs.Median, 1e3*s.Use.Syncs.P99, 1e3*s.Use.Syncs.Most, s.Use.Syncs.Syncs)
	line("copies: %d owed, %d stored, %d missing, %d too late, %d doubled, %d out of order, %d not owed; before the window %d owed, %d stored; %.1f a second",
		j.Copies.Owed, j.Copies.Stored, j.Copies.Missing, j.Copies.TooLate, j.Copies.Doubled, j.Copies.OutOfOrder, j.Copies.Unowed, j.Lead.Owed, j.Lead.Stored, j.CopiesPerSecond)
	for _, example := range append(slices.Clone(j.Copies.Examples), j.Lead.Examples...) {
		line("  %s", example)
	}
	kept := int64(0)
	for _, s := range r.Run.Slices {
		kept = max(kept, s.KeptPeakBytes)
	}
	line("copies waiting in memory: at most %d MiB of %d", kept>>20, int64(fanouttest.KeptBytes)>>20)
	line("sessions: %d with an event of the fault, %d of them marked behind; %d others, %d marked", j.FloodedSessions, j.FloodedMarked, j.OtherSessions, j.OthersMarked)
	late := func(l fanouttest.Lateness) string {
		return fmt.Sprintf("%d of %d late, %.2f%% (p99 %.2f s, most %.2f s)", l.Late, l.Copies, 100*l.Share(), l.P99, l.Most)
	}
	for i, o := range j.SlicesFromSent {
		if i == 0 {
			line("from when the loader sent each message:")
		}
		line("  slice %d: reads %d of %d late (p99 %.2f s, most %.2f s); judged %s; left out %s; both %s; flooded %s", o.Slice, o.Reads.Late, o.Reads.Messages, o.Reads.P99, o.Reads.Most, late(o.Judged), late(o.LeftOut), late(o.Whole), late(o.Flooded))
	}
	if len(j.Slices) > 0 {
		line("from when the log stored each message:")
	}
	for i, o := range j.Slices {
		run := r.Run.Slices[i]
		line("slice %d: read %.1f messages/s, %d of %d late (p99 %.2f s, most %.2f s); place over the window in %.1f s", o.Slice, o.Reads.PerSecond, o.Reads.Late, o.Reads.Messages, o.Reads.P99, o.Reads.Most, o.PlaceSeconds)
		line("  judged %s; left out %s, %d of them only for the events left out; both %s; the program held %d as quiet, %d of them judged", late(o.Judged), late(o.LeftOut), o.Omitted, late(o.Whole), o.Held, o.HeldJudged)
		line("  flooded %s; %.2f copies/s against %.2f on the day, %d in the busiest minute", late(o.Flooded), o.CopiesPerSecond, o.RealCopiesPerSecond, o.BusiestMinute)
		line("  done %v in %.1f s, read %d, %d copies (%d not stored), %d rows (%d refused, %d unanswered, %d settled), %d places, %d forged, dropped %v, %d behind, %d sessions marked, paused %.1f s %s",
			run.Done, run.Seconds, run.Read, run.Copies, run.CopyErrors, run.Rows, run.RowRefusals, run.RowUnknown, run.RowSettles, run.Places, run.Forged, run.Dropped, run.Behind, len(run.MarkedBehind), run.PausedSeconds, run.Err)
		for _, session := range slices.SortedFunc(maps.Keys(run.KeptBy), func(a, b string) int { return cmp.Compare(run.KeptBy[b], run.KeptBy[a]) })[:min(5, len(run.KeptBy))] {
			line("  memory held %d MiB for %s", run.KeptBy[session]>>20, session)
		}
	}
	for _, n := range j.Named {
		line("session %s of slice %d: flooded %v, marked %d times, %s, median %.2f s", n.Session, n.Slice, n.Flooded, n.Marked, late(n.Lateness), n.Median)
	}
	if r.Again != "" {
		line("once more: %s", r.Again)
	}
	for _, reason := range r.NoResult {
		line("no result: %s", reason)
	}
	for _, f := range r.Failures {
		line("missed: %s", f)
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
