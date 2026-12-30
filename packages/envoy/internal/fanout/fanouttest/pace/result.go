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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	// ShortPlay is a run of a load that was cut short, whatever it shows.
	ShortPlay = "short play"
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
	Ended string `json:"ended,omitempty"`
	// NotPlayed says that the run ended before it started a server.
	NotPlayed bool `json:"not_played,omitempty"`
	// Node is the machine of the loader and the replica, where the run was told it, and MachineType its type.
	Node        string `json:"node,omitempty"`
	MachineType string `json:"machine_type,omitempty"`
	// DiskWrites are the figures that stand beside the busiest second of each server's disk.
	DiskWrites []DiskWrites `json:"disk_writes,omitempty"`
	// ServerCores are how many cores each server may use, and ServerCoresHigh how many of them in one second
	// the summary points out; 0 of either where the run was told none.
	ServerCores     float64 `json:"server_cores,omitempty"`
	ServerCoresHigh float64 `json:"server_cores_high,omitempty"`
	// Program is the program of a run whose replica is the same one.
	Program  fanouttest.File       `json:"program,omitzero"`
	Replay   fanouttest.File       `json:"replay"`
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

// DiskWrites is how many writes a second a disk can do, and what the figure is of.
type DiskWrites struct {
	PerSecond int    `json:"per_second"`
	Name      string `json:"name"`
}

// Excluded is a patch a measured run applies to its scratch commit, with the reason it does.
type Excluded struct {
	Patch  string `json:"patch"`
	Reason string `json:"reason"`
}

// PlaceCores are the cores that one process's container and its machine took on average.
type PlaceCores struct {
	Container float64 `json:"container"`
	Machine   float64 `json:"machine"`
}

// Servers are the rig's three members: what each reports of itself, the settings a run needs, and what
// they, the loader and their machines took from the first message on.
type Servers struct {
	Versions []string `json:"versions"`
	// Members are the program and the machine of each, and Apart says that one is on another machine than
	// the loader and the replica.
	Members    []fanouttest.MemberAbout   `json:"members"`
	Apart      bool                       `json:"apart"`
	SyncAlways bool                       `json:"sync_always"`
	Wait       fanouttest.StreamEntries   `json:"wait"`
	Mailboxes  string                     `json:"mailboxes"`
	Entries    []fanouttest.StreamEntries `json:"entries"`
	// Ended are the members that ended by themselves during the run.
	Ended []string `json:"ended,omitempty"`
	// Starts is when each said before the load that it had started, and Restarted are those that gave
	// another time after the replica's end, where StartsRead says that they were asked.
	Starts     []time.Time `json:"starts"`
	StartsRead bool        `json:"starts_read"`
	Restarted  []string    `json:"restarted,omitempty"`
	// Clocks are the readings of the servers' clocks against the loader's, and ClocksApart how many seconds
	// two of the machines' clocks can have differed by.
	Clocks      []fanouttest.ClockReading `json:"clocks"`
	ClocksApart float64                   `json:"clocks_apart"`
	// Use is what the loader and then each server took of its machine, and Cores the same in the window.
	Use   []fanouttest.PlaceUse `json:"use"`
	Cores []PlaceCores          `json:"cores"`
	// Minutes are the CPU of the loader's machine in each minute of the window, and MemberMinutes that of
	// each server's, where it is another.
	Minutes       []fanouttest.MinuteUse   `json:"minutes"`
	MemberMinutes [][]fanouttest.MinuteUse `json:"member_minutes,omitempty"`
	// Steady is what the servers' disks had to show before the servers started, and Before what they showed.
	Steady fanouttest.Steady         `json:"steady,omitzero"`
	Before []fanouttest.SteadyWindow `json:"before,omitempty"`
	// DiskUse are the raw readings of each server's disk, Disks what it did in the window, and AllDisks what
	// all of them did together.
	DiskUse  []fanouttest.DiskUse   `json:"disk_use,omitempty"`
	Disks    []fanouttest.DiskTimes `json:"disks"`
	AllDisks fanouttest.DiskTimes   `json:"all_disks"`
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
	// Refused and Repeated are how many of the messages the log refused, and took for ones it had, and
	// Failed how it failed the load, or empty.
	Refused  int64  `json:"refused"`
	Repeated int64  `json:"repeated"`
	Failed   string `json:"failed,omitempty"`
}

// Replica is the replica's container: its image, the limits Docker gave it, how it ended, and
// the time it had and took. Of one Beside the run's container the run knows only the end.
type Replica struct {
	Beside        bool    `json:"beside,omitempty"`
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

// HotShare is the share of its CPU above which a minute of a run's machine can have slowed the servers.
const HotShare = 0.8

// ClocksWithin is the most that two of a run's machines' clocks can differ by for a bar that compares them.
const ClocksWithin = 100 * time.Millisecond

// Settle sets r's failures, its outcome and what it must show, and is nil where it shows that: a pass,
// or for a fault's measured run a miss.
//
// A record that lacks a setting of the servers, the replica's bound or a process's cores gives no
// result whatever else it shows, since the run then measured something else. Every other reason counts
// only where nothing was missed. A replica or a server that failed by itself is a miss, and so is a lost
// copy. The other bars do not count with a loader that was not on time, or with clocks further apart than
// ClocksWithin.
//
// Where the log stored the messages late on a machine that had room in each minute of the window, the
// bars count from when the loader sent them. A run that meets them so is run once more.
func (r *Result) Settle(processes []string) error {
	r.NoResult, r.Failures, r.Again = JudgeLimits(r.Limits, processes), nil, ""
	none := func(format string, args ...any) { r.NoResult = append(r.NoResult, fmt.Sprintf(format, args...)) }
	miss := func(format string, args ...any) { r.Failures = append(r.Failures, fmt.Sprintf(format, args...)) }
	if !r.Servers.SyncAlways {
		none("the record does not show that the servers sync each write")
	}
	if r.measured() && r.Servers.Wait.Entries == 0 {
		none("the record does not show that the servers' leaders wait")
	}

	toItsEnd := r.Ended == "" && r.Run.Stopped == ""
	hot, where, hadRoom := r.room()
	clocks := ""
	switch {
	case r.Servers.ClocksApart > ClocksWithin.Seconds():
		clocks = fmt.Sprintf("the machines' clocks can have differed by %.0f ms, over %s", 1e3*r.Servers.ClocksApart, ClocksWithin)
	case r.Servers.Apart && len(r.Servers.Clocks) == 0:
		clocks = "the record lacks how far the machines' clocks differed"
	}
	if r.Replica.ExitCode == NoWord {
		miss("the replica ended without a word: it was killed, or it crashed")
	} else if r.Replica.ExitCode != 0 || r.Replica.OOMKilled {
		miss("the replica exited %d (killed for its memory: %v)", r.Replica.ExitCode, r.Replica.OOMKilled)
	}
	for _, server := range r.Servers.Ended {
		miss("a server ended during the run: %s", server)
	}
	if r.Load.Failed != "" {
		miss("%s", r.Load.Failed)
	}
	r.Failures = append(r.Failures, r.Judged.Lost...)
	switch {
	case r.Judged.SentLate != "" || clocks != "":
	case r.Judged.LoggedLate != "" && hadRoom:
		r.Failures = append(r.Failures, r.Judged.FailuresFromSent...)
		if len(r.Failures) == 0 && toItsEnd {
			r.Again = r.Judged.LoggedLate + ", the machine had room in each minute, and every bar is met from when they were sent"
			if r.Repeated {
				miss("%s, for the second time in this window", r.Again)
			}
		}
	default:
		r.Failures = append(r.Failures, r.Judged.Failures...)
	}
	if len(r.Failures) == 0 {
		if r.Judged.SentLate != "" {
			none("%s", r.Judged.SentLate)
		}
		if clocks != "" {
			none("%s", clocks)
		}
		for _, m := range r.machines() {
			if lacking := r.minutes() - len(m.minutes); toItsEnd && lacking > 0 {
				none("the record lacks %s's CPU in %d of the window's %d minutes", m.name, lacking, r.minutes())
			}
		}
		if j := r.Judged; toItsEnd && r.minutes() > 0 && j.Logged.Copies < j.Messages {
			none("the record lacks when the log stored %d of the window's %d messages", j.Messages-j.Logged.Copies, j.Messages)
		}
		if r.Judged.LoggedLate != "" && hot != nil {
			none("%s, and %s's CPU was at %.0f%% in the minute from %s", r.Judged.LoggedLate, where, 100*max(hot.Container, hot.Machine), hot.From.Format(time.RFC3339))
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
	if r.Arrangement.Short {
		r.Outcome, r.Expected = ShortPlay, ShortPlay
		return errors.New(strings.Join(slices.Concat([]string{"a short play is no trial and no run, and never a pass"}, r.NoResult, r.Failures), "\n"))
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

// minutes is how many minutes of the machine's CPU the record of a judged window holds.
func (r *Result) minutes() int {
	if !r.Arrangement.Paced || r.Arrangement.Bars == fanouttest.NoBars {
		return 0
	}
	return int((r.Arrangement.Span + time.Minute - 1) / time.Minute)
}

type machineMinutes struct {
	name    string
	minutes []fanouttest.MinuteUse
}

// machines are the run's machines with the minutes of their CPU: the loader's, and each server's where the
// servers are apart from it.
func (r *Result) machines() []machineMinutes {
	machines := []machineMinutes{{"the machine", r.Servers.Minutes}}
	if r.Servers.Apart {
		for i := range r.Servers.Members {
			m := machineMinutes{name: fmt.Sprintf("the machine of n%d", i+1)}
			if i < len(r.Servers.MemberMinutes) {
				m.minutes = r.Servers.MemberMinutes[i]
			}
			machines = append(machines, m)
		}
	}
	return machines
}

// room is the first minute in which the CPU of one of the machines was above HotShare, and which machine
// it was, or nil, and whether the record shows that it was in none: of a run that was stopped, in none
// until then.
func (r *Result) room() (hot *fanouttest.MinuteUse, where string, had bool) {
	had = true
	for _, machine := range r.machines() {
		for i, m := range machine.minutes {
			if max(m.Container, m.Machine) > HotShare {
				return &machine.minutes[i], machine.name, false
			}
		}
		whole := len(machine.minutes) >= r.minutes() || r.Ended != "" || r.Run.Stopped != ""
		had = had && whole && len(machine.minutes) > 0
	}
	return nil, "", had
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
	if clocks := r.Servers.clocksLine(); clocks != "" {
		line("%s", clocks)
	}
	if a.Short {
		line("SHORT PLAY of %s: NO TRIAL AND NO RUN. It judges nothing and never passes. It shows only that a run with these arguments starts, and that its record can be read.", a.Span)
	}
	line("pace %s (expected: %s): %s, %d sets, quiet copies judged %v, fault %s, %s to %s of the day", strings.ToUpper(r.Outcome), r.Expected, a.Name, a.Sets, a.JudgeQuiet, fault, r.From.Format(time.RFC3339), r.End.Format(time.RFC3339))
	if a.Bars == fanouttest.BurstBars && j.FloodedMarked == 0 && !a.Short {
		line("NO FLOODED SESSION WAS MARKED BEHIND")
	}
	for _, o := range j.Slices {
		if a.Bars != fanouttest.RateBars && o.LeftOut.P99 > 10 {
			line("QUIET COPIES of slice %d: p99 %.1f s, over 10 s", o.Slice, o.LeftOut.P99)
		}
	}
	if high := r.highServers(); high != "" {
		line("A SERVER ABOVE %g CORES IN ITS BUSIEST SECOND: %s", r.ServerCoresHigh, high)
	}
	if most := busiest(r.Limits.Minutes); most != nil {
		if most.Container > 0.6 {
			line("REPLICA ABOVE 60%% OF ITS CPU")
		}
		line("replica's CPU: at most %.1f%% of its limit, in the minute from %s of %d minutes", 100*most.Container, most.From.Format("15:04:05"), len(r.Limits.Minutes))
	}
	if r.minutes() > 0 && !a.Short {
		_, _, had := r.room()
		line("room on the machines: %v (%.2f%% of the messages stored over %s after they were sent, CPU by the minute below)", had && j.LoggedLate == "", 100*j.Logged.Share(), fanouttest.LoggedWithin)
	}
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
	for _, name := range slices.Sorted(maps.Keys(r.Limits.Cores)) {
		p := r.Limits.Procs[name]
		line("cores of %s: %s, GOMAXPROCS %d, %d visible", name, r.Limits.Cores[name], p.GOMAXPROCS, p.Visible)
	}
	if r.Program.SHA256 != "" {
		line("program: %s, sha256 %s", r.Program.Path, r.Program.SHA256)
	}
	if p := r.Limits.Program; p.SHA256 != "" {
		line("program of the replica: %s, sha256 %s", p.Path, p.SHA256)
	}
	r.machinesSummary(line)
	if r.Replica.Beside {
		line("replica: in a container beside this one, exit %d, %.1f s of %.0f s given, %d copies to quiet sessions at a time", r.Replica.ExitCode, r.Replica.WallSeconds, r.Replica.GiveUpSeconds, r.QuietOpen)
	} else {
		line("replica: %s, %d nano-CPUs, %d bytes (swap %d), network %s, exit %d, killed for its memory %v, %.1f s of %.0f s given, %d copies to quiet sessions at a time",
			r.Replica.Image, r.Replica.NanoCPUs, r.Replica.Memory, r.Replica.MemorySwap, r.Replica.NetworkMode, r.Replica.ExitCode, r.Replica.OOMKilled, r.Replica.WallSeconds, r.Replica.GiveUpSeconds, r.QuietOpen)
	}
	line("at the replica's start it knew %d rows in %s, and the newest copy of %d sessions", r.Run.StandingRows, native.FanoutBucket, r.Run.StandingCopies)
	line("load: %d messages (%d before the window), %d list entries (log %d to %d), %d grown past their size, in %.1f s; replay %s, %d bytes, sha256 %s",
		r.Load.Messages, r.Load.LeadMessages, r.Load.Lists, r.Load.FirstSeq, r.Load.LastSeq, r.Load.Grown, r.Load.Seconds, r.Replay.Path, r.Replay.Bytes, r.Replay.SHA256)
	line("load: %d messages refused, %d taken for ones the log had", r.Load.Refused, r.Load.Repeated)
	if a.Paced && !a.Short {
		line("pace: by its own doing the loader sent over %s late %d of %d (p99 %.3f s, most %.3f s)", fanouttest.SentWithin, j.SentOwn.Late, j.SentOwn.Copies, j.SentOwn.P99, j.SentOwn.Most)
		line("pace: with its blocked publish calls, sent over %s late %d of %d (p99 %.3f s, most %.3f s); stored over %s after that %d of %d, %.2f%% (p99 %.3f s, most %.3f s)", fanouttest.SentWithin, j.Sent.Late, j.Sent.Copies, j.Sent.P99, j.Sent.Most,
			fanouttest.LoggedWithin, j.Logged.Late, j.Logged.Copies, 100*j.Logged.Share(), j.Logged.P99, j.Logged.Most)
	}
	s := r.Servers
	line("servers: %s; sync always %v; a leader made %d entries of %d messages in %.2f s; mailboxes %s at the start", strings.Join(slices.Compact(slices.Clone(s.Versions)), ", "), s.SyncAlways, s.Wait.Entries, s.Wait.Messages, s.Wait.Seconds, s.Mailboxes)
	for _, e := range s.Entries {
		line("  %-24s %9.1f messages/s (peak %8.1f), %6.1f entries/s (peak %6.1f)", e.Stream, float64(e.Messages)/max(e.Seconds, 1e-6), e.PeakMessagesPerSecond, float64(e.Entries)/max(e.Seconds, 1e-6), e.PeakEntriesPerSecond)
	}
	r.useSummary(line)
	r.disksSummary(line)
	line("copies: %d owed, %d stored, %d missing, %d too late, %d doubled, %d out of order, %d not owed; before the window %d owed, %d stored; %.1f a second",
		j.Copies.Owed, j.Copies.Stored, j.Copies.Missing, j.Copies.TooLate, j.Copies.Doubled, j.Copies.OutOfOrder, j.Copies.Unowed, j.Lead.Owed, j.Lead.Stored, j.CopiesPerSecond)
	if !a.Short {
		line("writes of copies: answered after a median of %.1f ms, p99 %.1f ms, most %.1f ms, over %d", 1e3*j.Writes.Median, 1e3*j.Writes.P99, 1e3*j.Writes.Most, j.Writes.Copies)
		line("first copies to a session: the server refused %d of %d", j.FirstRefused, j.FirstCopies)
		line("writes of rows: answered after a median of %.1f ms, p99 %.1f ms, most %.1f ms, over %d", 1e3*j.RowWrites.Median, 1e3*j.RowWrites.P99, 1e3*j.RowWrites.Most, j.RowWrites.Copies)
		if s.Apart {
			copies, reads := int64(0), int64(0)
			for _, o := range j.Slices {
				copies, reads = copies+o.Judged.ByClock, reads+o.Reads.ByClock
			}
			line("late only because the clocks' difference counts against the run: %d judged copies, %d reads", copies, reads)
		}
	}
	for _, example := range append(slices.Clone(j.Copies.Examples), j.Lead.Examples...) {
		line("  %s", example)
	}
	kept := int64(0)
	for _, s := range r.Run.Slices {
		kept = max(kept, s.KeptPeakBytes)
	}
	line("copies waiting in memory: at most %d MiB of %d", kept>>20, int64(fanouttest.KeptBytes)>>20)
	line("%s", unansweredSummary(r.Run.Slices))
	if a.Short {
		return b.String() + reasons(r)
	}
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
		line("  judged %d sessions, %s; left out %s, %d of them only for the events left out; both %s; the program held %d as quiet, %d of them judged", o.Judged.Sessions, late(o.Judged), late(o.LeftOut), o.Omitted, late(o.Whole), o.Held, o.HeldJudged)
		for _, apart := range o.Apart {
			line("  of the judged, those that stood behind a quiet copy %s: %s; the others: %s, of %d of them the record cannot tell it; their late ones waited longest for the slice to read %d, for the copy to be sent %d, for its write %d", apart.Reading, late(apart.BehindQuiet), late(apart.Others), apart.Unknown, apart.Waits.Read, apart.Waits.Line, apart.Waits.Write)
		}
		line("  flooded %s; %.2f copies/s against %.2f on the day, %d in the busiest minute", late(o.Flooded), o.CopiesPerSecond, o.RealCopiesPerSecond, o.BusiestMinute)
		line("  done %v in %.1f s, read %d, %d copies (%d not stored), %d rows (%d refused, %d unanswered, %d settled), %d places, %d forged, dropped %v, %d behind, %d sessions marked, paused %.1f s %s",
			run.Done, run.Seconds, run.Read, run.Copies, run.CopyErrors, run.Rows, run.RowRefusals, run.RowUnknown, run.RowSettles, run.Places, run.Forged, run.Dropped, run.Behind, len(run.MarkedBehind), run.PausedSeconds, run.Err)
		for _, session := range slices.SortedFunc(maps.Keys(run.KeptBy), func(a, b string) int { return cmp.Compare(run.KeptBy[b], run.KeptBy[a]) })[:min(5, len(run.KeptBy))] {
			line("  memory held %d MiB for %s", run.KeptBy[session]>>20, session)
		}
	}
	for _, reading := range fanouttest.BehindReadings {
		var over []string
		for _, o := range j.Slices {
			for _, apart := range o.Apart {
				if apart.Reading == reading && apart.Others.Share() > fanouttest.LateShare {
					over = append(over, strconv.Itoa(o.Slice))
				}
			}
		}
		line("for information: without the copies that stood behind a quiet one %s, %d slices are over %.0f%%: %s", reading, len(over), 100*fanouttest.LateShare, strings.Join(over, ", "))
	}
	for _, n := range j.Named {
		line("session %s of slice %d: flooded %v, marked %d times, %s, median %.2f s", n.Session, n.Slice, n.Flooded, n.Marked, late(n.Lateness), n.Median)
	}
	return b.String() + reasons(r)
}

func (r *Result) machinesSummary(line func(string, ...any)) {
	s := r.Servers
	if r.Node != "" {
		line("machine of the loader and the replica: %s, %s", r.MachineType, r.Node)
	}
	machines := map[string]bool{}
	for i, m := range s.Members {
		machines[m.Machine] = true
		from := ""
		if m.Archive.SHA256 != "" {
			from = fmt.Sprintf(" from the archive %s, sha256 %s", m.Archive.Path, m.Archive.SHA256)
		}
		version := "not started"
		if i < len(s.Versions) {
			version = s.Versions[i]
		}
		line("n%d: %s %s, %s, its program's sha256 %s%s", i+1, m.MachineType, m.Node, version, m.Program.SHA256, from)
	}
	if len(s.Members) > 0 {
		line("the servers run on %d machines, apart from the loader's: %v", len(machines), s.Apart)
	}
	switch {
	case len(s.Restarted) > 0:
		line("A SERVER RESTARTED BETWEEN ITS START AND THE END OF THE RUN: %s", strings.Join(s.Restarted, ", "))
	case s.StartsRead:
		line("no server restarted between its start and the end of the run")
	case len(s.Starts) > 0:
		line("the servers could not be asked whether one restarted")
	}
}

func (s *Servers) clocksLine() string {
	if !s.Apart || len(s.Clocks) == 0 {
		return ""
	}
	return fmt.Sprintf("D, by which two of the machines' clocks can have differed: %.2f ms at most, over %d readings. It counts against each time that two machines made; above %s no result comes of such a time.", 1e3*s.ClocksApart, len(s.Clocks), ClocksWithin)
}

func (r *Result) highServers() string {
	var high []string
	for i, use := range r.Servers.Use {
		if i > 0 && r.ServerCoresHigh > 0 && use.Process.PeakCores > r.ServerCoresHigh {
			high = append(high, fmt.Sprintf("%s %.2f", use.Process.Process, use.Process.PeakCores))
		}
	}
	return strings.Join(high, ", ")
}

func (r *Result) useSummary(line func(string, ...any)) {
	s := r.Servers
	if len(s.Use) > 1 && r.ServerCores > 0 {
		var each []string
		for _, use := range s.Use[1:] {
			each = append(each, fmt.Sprintf("%s %.2f", use.Process.Process, use.Process.PeakCores))
		}
		line("servers' CPU in the busiest second of each: %s, of the %g cores that each may use", strings.Join(each, ", "), r.ServerCores)
	}
	for _, use := range s.Use {
		u := use.Process
		line("  %-24s %5.2f cores (peak %5.2f), %7.2f MB/s written (peak %7.2f), %d MiB resident", u.Process, u.Cores, u.PeakCores, u.WrittenPerSecond/1e6, u.PeakWrittenASecond/1e6, u.PeakResidentBytes>>20)
	}
	for i, use := range s.Use {
		if i > 0 && !s.Apart {
			break
		}
		m, name := use.Machine, use.Process.Process
		line("  container of %-11s %5.2f cores (peak %5.2f) under cpu.max %s on %d cores; its machine %.1f of %d cores busy (peak %.1f)", name, m.Cores, m.PeakCores, m.CPUMax, m.Usable, m.NodeBusy, m.NodeCores, m.PeakNodeBusy)
		if i < len(s.Cores) {
			c, replica, of := s.Cores[i], 0.0, "it"
			if i == 0 && r.Replica.Beside && r.Limits.Use != nil {
				replica, of = r.Limits.WindowCores, "it and the replica"
			}
			line("    in the window: the machine %.2f cores, of which %s took %.2f and everything else %.2f", c.Machine, of, c.Container+replica, c.Machine-c.Container-replica)
		}
	}
	for _, machine := range r.machines() {
		for _, minute := range machine.minutes {
			line("  minute from %s: container at %.1f%% of its CPU, %s at %.1f%%", minute.From.Format("15:04:05"), 100*minute.Container, machine.name, 100*minute.Machine)
		}
	}
}

func (r *Result) disksSummary(line func(string, ...any)) {
	s := r.Servers
	for _, w := range s.Before {
		var each []string
		for _, d := range w.Disks {
			each = append(each, fmt.Sprintf("median %.2f ms, p99 %.2f ms over %d", 1e3*d.Median, 1e3*d.P99, d.Syncs))
		}
		line("before the servers started, %s from %s: a synced write of 4 KiB took %s; wanted a p99 of at most %s at %d a second on each; the clocks can have differed by %.2f ms, wanted at most %s", s.Steady.Window, w.From.Format("15:04:05"), strings.Join(each, " | "), s.Steady.P99, s.Steady.PerSecond, 1e3*w.ClocksApart, s.Steady.Clocks)
	}
	beside := func(d fanouttest.DiskTimes) string {
		var each []string
		for _, limit := range r.DiskWrites {
			each = append(each, fmt.Sprintf("%.0f%% of %d (%s)", 100*d.Writes.Most/float64(limit.PerSecond), limit.PerSecond, limit.Name))
		}
		return strings.Join(each, ", ")
	}
	for i, d := range s.Disks {
		line("disk of n%d in the window: %s, device %q", i+1, d.Disk, d.Device)
		line("  write and sync of 4 KiB: median %.2f ms, p99 %.2f ms, most %.2f ms over %d", 1e3*d.Syncs.Median, 1e3*d.Syncs.P99, 1e3*d.Syncs.Most, d.Syncs.Syncs)
		line("  %s; a write took %.2f ms", diskRates(d), 1e3*d.WriteSeconds)
		if len(r.DiskWrites) > 0 {
			line("  its busiest second of writes is %s", beside(d))
		}
	}
	if len(s.Disks) > 0 {
		line("all of the servers' disks together: %s", diskRates(s.AllDisks))
	}
}

func diskRates(d fanouttest.DiskTimes) string {
	return fmt.Sprintf("%.0f writes/s (busiest second %.0f), %.0f flushes/s (%.0f), %.0f reads/s (%.0f), %.2f MB/s written (%.2f)",
		d.Writes.Mean, d.Writes.Most, d.Flushes.Mean, d.Flushes.Most, d.Reads.Mean, d.Reads.Most, d.Written.Mean/1e6, d.Written.Most/1e6)
}

func unansweredSummary(runs []fanouttest.SliceRun) string {
	counts, reads, longest := map[unanswered.Kind]int{}, int64(0), int64(0)
	for _, s := range runs {
		reads += s.OwnerReads
		for _, n := range s.Notes {
			counts[n.Kind]++
			if n.Kind == unanswered.Waited {
				longest = max(longest, n.Took)
			}
		}
	}
	return fmt.Sprintf("requests without an answer: %d waits, the longest %.2f s; %d requests ended at their limit; %d new starts of a log reader, %d unknown errors; %d reads of an owner's key after a refusal or a wait",
		counts[unanswered.Waited], float64(longest)/1e9, counts[unanswered.Limit], counts[unanswered.Restarted], counts[unanswered.Unknown], reads)
}

func reasons(r Result) string {
	var b strings.Builder
	if r.Again != "" {
		fmt.Fprintf(&b, "once more: %s\n", r.Again)
	}
	for _, reason := range r.NoResult {
		fmt.Fprintf(&b, "no result: %s\n", reason)
	}
	for _, f := range r.Failures {
		fmt.Fprintf(&b, "missed: %s\n", f)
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
