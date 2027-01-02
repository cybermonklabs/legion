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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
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

// What a control run ended as (Result.Control). It has no bar, and never misses one.
const (
	// ControlShown is one that shows that the filled stores make a quiet copy read an old block.
	ControlShown = "control shown"
	// RepairFilling is one whose quiet copies were too fast, or whose mailboxes' leader read too few blocks.
	RepairFilling = "repair the filling"
	// ControlAgain is one that is made again with the same filling.
	ControlAgain = "control again"
	// ArchitectsDecide is one that lost, doubled or misplaced a copy.
	ArchitectsDecide = "the architects decide"
)

// ControlMedian is the least median of the answers to a control run's quiet copies: twice that of the same
// window on empty stores with a slow leader.
const ControlMedian = 31600 * time.Microsecond

// Result is the record of one pace run. LogServers are the log's own servers, if it had some: Servers are then
// those of the mailboxes and of fan-out's bucket, and hold what the run has once, such as the clocks.
//
// StoresOnly is a play beside services that ran already (Play). It has no replica and no servers of its own, and
// NotMeasured names what it cannot say for that reason.
type Result struct {
	Args            []string               `json:"args"`
	Commit          string                 `json:"commit,omitempty"`
	Arrangement     fanouttest.Arrangement `json:"arrangement"`
	QuietOpen       int                    `json:"quiet_open"`
	Repeated        bool                   `json:"repeated"`
	Control         bool                   `json:"control,omitempty"`
	Signal          *Signal                `json:"signal,omitempty"`
	Ended           string                 `json:"ended,omitempty"`
	NotPlayed       bool                   `json:"not_played,omitempty"`
	StoresOnly      bool                   `json:"stores_only,omitempty"`
	NotMeasured     []string               `json:"not_measured,omitempty"`
	Node            string                 `json:"node,omitempty"`
	MachineType     string                 `json:"machine_type,omitempty"`
	DiskWrites      []DiskWrites           `json:"disk_writes,omitempty"`
	ServerCores     float64                `json:"server_cores,omitempty"`
	ServerCoresHigh float64                `json:"server_cores_high,omitempty"`
	Program         fanouttest.File        `json:"program,omitzero"`
	Replay          fanouttest.File        `json:"replay"`
	From            time.Time              `json:"from"`
	End             time.Time              `json:"end"`
	Servers         Servers                `json:"servers"`
	LogServers      *Servers               `json:"log_servers,omitempty"`
	Filling         *fanouttest.FillRecord `json:"filling,omitempty"`
	Load            Load                   `json:"load"`
	Replica         Replica                `json:"replica,omitzero"`
	Limits          Limits                 `json:"limits,omitzero"`
	Run             fanouttest.ReplicaRun  `json:"run"`
	Judged          fanouttest.Judged      `json:"judged"`
	Failures        []string               `json:"failures"`
	NoResult        []string               `json:"no_result"`
	Again           string                 `json:"again,omitempty"`
	Expected        string                 `json:"expected"`
	Outcome         string                 `json:"outcome"`
}

// DiskWrites is how many writes a second a disk can do, and what the figure is of.
type DiskWrites struct {
	PerSecond int    `json:"per_second"`
	Name      string `json:"name"`
}

// PlaceCores are the cores that one process's container and its machine took on average.
type PlaceCores struct {
	Container float64 `json:"container"`
	Machine   float64 `json:"machine"`
}

// Servers are the three members of a rig: what each reports of itself, the settings a run needs, and what
// they, the loader and their machines took from the first message on.
type Servers struct {
	OfLog         bool                       `json:"of_log,omitempty"`
	Slowed        *Slowed                    `json:"slowed,omitempty"`
	Lacks         Lacks                      `json:"lacks,omitzero"`
	Versions      []string                   `json:"versions"`
	Members       []fanouttest.MemberAbout   `json:"members"`
	Apart         bool                       `json:"apart"`
	SyncAlways    bool                       `json:"sync_always"`
	StoreLimit    int64                      `json:"store_limit,omitempty"`
	Wait          fanouttest.StreamEntries   `json:"wait"`
	Mailboxes     string                     `json:"mailboxes"`
	Entries       []fanouttest.StreamEntries `json:"entries"`
	Leads         *LeadRecord                `json:"leads,omitempty"`
	Ended         []string                   `json:"ended,omitempty"`
	Starts        []time.Time                `json:"starts"`
	StartsRead    bool                       `json:"starts_read"`
	Restarted     []string                   `json:"restarted,omitempty"`
	Clocks        []fanouttest.ClockReading  `json:"clocks"`
	ClocksApart   float64                    `json:"clocks_apart"`
	ClocksGap     float64                    `json:"clocks_gap"`
	Use           []fanouttest.PlaceUse      `json:"use"`
	Cores         []PlaceCores               `json:"cores"`
	ReadBytes     []int64                    `json:"read_bytes,omitempty"`
	Minutes       []fanouttest.MinuteUse     `json:"minutes"`
	MemberMinutes [][]fanouttest.MinuteUse   `json:"member_minutes,omitempty"`
	Steady        fanouttest.Steady          `json:"steady,omitzero"`
	Before        []fanouttest.SteadyWindow  `json:"before,omitempty"`
	DiskUse       []fanouttest.DiskUse       `json:"disk_use,omitempty"`
	Disks         []fanouttest.DiskTimes     `json:"disks"`
	AllDisks      fanouttest.DiskTimes       `json:"all_disks"`
}

// Lacks are the two conditions of the hub's servers that the build of a run's servers may be without, since
// the run was told so: the wait of a stream's leader between two entries of its Raft log, and each subject's
// newest number in memory, without which a write to a session that was quiet reads an old block.
type Lacks struct {
	LeaderWait    bool `json:"leader_wait,omitempty"`
	NewestNumbers bool `json:"newest_numbers,omitempty"`
}

func (l Lacks) String() string {
	var lacks []string
	if l.LeaderWait {
		lacks = append(lacks, "has no wait of the leader between two entries")
	}
	if l.NewestNumbers {
		lacks = append(lacks, "keeps no newest numbers in memory")
	}
	return strings.Join(lacks, " and ")
}

func (s *Servers) judgeWait(refused error) error {
	switch {
	case !s.Lacks.LeaderWait:
		return refused
	case errors.Is(refused, fanouttest.ErrNoLeaderWait):
		return nil
	case refused == nil:
		return fmt.Errorf("the run was told that %s' leaders do not wait, and they do: %d messages made %d entries in %.2f s", s.all(), s.Wait.Messages, s.Wait.Entries, s.Wait.Seconds)
	}
	return refused
}

func (s *Servers) name(i int) string { return fanouttest.ServerName(s.OfLog, i) }

func (s *Servers) all() string {
	if s.OfLog {
		return "the log's servers"
	}
	return "the servers"
}

func (s *Servers) streams() (theirs, all string) {
	if s.OfLog {
		return "the log's stream", "it"
	}
	return "the streams", "them all"
}

func processOf(server string) string { return "nats " + server }

func (r *Result) sets() []*Servers {
	if r.LogServers == nil {
		return []*Servers{&r.Servers}
	}
	return []*Servers{&r.Servers, r.LogServers}
}

// LeadRecord is who led a rig's streams: once the stores were made, once they were filled, before the first
// message of the load, at the window's start and after the replica's end. Server is the one that was to lead
// them all, or empty.
type LeadRecord struct {
	Server       string            `json:"server,omitempty"`
	Made         fanouttest.Leads  `json:"made"`
	Filled       *fanouttest.Leads `json:"filled,omitempty"`
	Play         *fanouttest.Leads `json:"play,omitempty"`
	Window       *fanouttest.Leads `json:"window,omitempty"`
	End          *fanouttest.Leads `json:"end,omitempty"`
	ReadersAtEnd []string          `json:"readers_at_end,omitempty"`
}

func (l *LeadRecord) mailboxLeader() string {
	if l == nil {
		return ""
	}
	at := &l.Made
	for _, later := range []*fanouttest.Leads{l.Filled, l.Play, l.Window, l.End} {
		if later != nil {
			at = later
		}
	}
	return at.Streams[native.MailboxStream].Leader
}

func (l *LeadRecord) oneLeader() bool {
	if l == nil || l.Play == nil || l.End == nil || l.End.MovedSince(*l.Play) != "" {
		return false
	}
	leader := l.Play.Streams[bus.Stream].Leader
	return leader != "" && leader == l.Play.Streams[native.MailboxStream].Leader
}

func (l *LeadRecord) moved() string {
	if l == nil || l.Server == "" || l.Play == nil || l.End == nil {
		return ""
	}
	if moved := l.End.MovedSince(*l.Play); moved != "" {
		return "during the play " + moved
	}
	return ""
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
	Refused      int64   `json:"refused"`
	Repeated     int64   `json:"repeated"`
	Failed       string  `json:"failed,omitempty"`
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

func (r *Result) measured() bool { return r.Arrangement.Name != fanouttest.Smoke && !r.StoresOnly }

// HotShare is the share of its CPU above which a minute of the loader's machine can have made the log store
// messages late.
const HotShare = 0.8

// Settle sets r's failures, its outcome and what it must show, and is nil where it shows that: a pass, and
// for a control run ControlShown. processes are those of a run whose log has no servers of its own.
//
// A record that lacks a setting of the servers, the replica's bound or a process's cores gives no
// result whatever else it shows, since the run then measured something else. A miss goes before every other
// reason for no result, but one: with a loader that was not on time the bars do not count. A replica or a
// server that failed by itself is a miss, and so is a lost copy or one that nobody is owed, also then. What
// the clocks of two machines cannot show is no miss (fanouttest.Terms).
//
// Where the log stored the messages late on a machine that had room in each minute of the window, the
// bars count from when the loader was ready to send them. A run that meets them so is run once more, and is a
// miss where that is the second time in the window. Where the log has servers of its own, the bars always count
// from when it stored a message, and storing late gives no result. So it is in a play beside services that ran
// already, of which no rule asks for anything that NotMeasured names.
func (r *Result) Settle(processes []string) error {
	if r.StoresOnly {
		r.settleStores()
		return r.settled()
	}
	if s := r.LogServers; s != nil {
		processes = slices.Clone(processes)
		for i := range s.Members {
			processes = append(processes, processOf(s.name(i)))
		}
	}
	r.NoResult, r.Failures, r.Again = JudgeLimits(r.Limits, processes), nil, ""
	none := func(format string, args ...any) { r.NoResult = append(r.NoResult, fmt.Sprintf(format, args...)) }
	miss := func(format string, args ...any) { r.Failures = append(r.Failures, fmt.Sprintf(format, args...)) }
	for _, s := range r.sets() {
		if !s.SyncAlways {
			none("the record does not show that %s sync each write", s.all())
		}
		if r.measured() && s.Wait.Entries == 0 {
			none("the record does not show that %s' leaders wait", s.all())
		}
	}

	hot, hadRoom := r.room()
	if r.Replica.ExitCode == NoWord {
		miss("the replica ended without a word: it was killed, or it crashed")
	} else if r.Replica.ExitCode != 0 || r.Replica.OOMKilled {
		miss("the replica exited %d (killed for its memory: %v)", r.Replica.ExitCode, r.Replica.OOMKilled)
	}
	for _, s := range r.sets() {
		for _, server := range s.Ended {
			miss("a server ended during the run: %s", server)
		}
	}
	if r.Load.Failed != "" {
		miss("%s", r.Load.Failed)
	}
	if r.Control {
		return r.settleControl()
	}
	r.Failures = append(r.Failures, r.Judged.Lost...)
	switch {
	case r.Judged.SentLate != "":
	case r.Judged.LoggedLate != "" && hadRoom && r.LogServers == nil:
		r.Failures = append(r.Failures, r.Judged.FailuresFromSent...)
		if len(r.Failures) == 0 {
			r.Again = r.Judged.LoggedLate + ", the machine had room in each minute, and every bar is met from when the loader was ready to send them"
			if r.Repeated {
				miss("%s, for the second time in this window", r.Again)
			}
		}
	default:
		r.Failures = append(r.Failures, r.Judged.Failures...)
	}
	if len(r.Failures) == 0 {
		r.NoResult = append(r.NoResult, r.shownNothing()...)
		if r.Judged.LoggedLate != "" && hot != nil {
			none("%s, and the machine's CPU was at %.0f%% in the minute from %s", r.Judged.LoggedLate, 100*max(hot.Container, hot.Machine), hot.From.Format(time.RFC3339))
		} else if r.Judged.LoggedLate != "" && r.LogServers != nil {
			none("%s", r.Judged.LoggedLate)
		}
	}
	return r.settled()
}

func (r *Result) settleStores() {
	j := r.Judged
	r.NoResult, r.Failures, r.Again = nil, slices.Clone(j.Lost), ""
	r.NotMeasured = []string{
		"when fan-out read a message, and so its bar of messages a second",
		"fan-out's places, its rows and what it held as quiet or marked behind",
		"how long fan-out's writes took",
		"the servers' settings, leads and disks, and the CPU of this machine",
		"the check's other bar, which whoever runs it measures: the processor time and the memory of each service, at most at 60% while one of its copies is stopped",
	}
	if r.Arrangement.NoTimeBar != "" {
		r.NotMeasured = append(r.NotMeasured, fmt.Sprintf("whether a copy was in its mailbox within %s or at any other time, since %s", fanouttest.CopyWithin, r.Arrangement.NoTimeBar))
	}
	switch {
	case r.Arrangement.Short || j.HostTimes != nil || j.Returns != nil:
	case r.Arrangement.Away:
		r.NotMeasured = append(r.NotMeasured, "when a session had all its mail after its return, since no driver's record was given")
	default:
		r.NotMeasured = append(r.NotMeasured, fmt.Sprintf("when a message was at its session's host, since no driver's record was given: the %s end at the mailbox", fanouttest.CopyWithin))
	}
	if r.Load.Failed != "" {
		r.Failures = append(r.Failures, r.Load.Failed)
	}
	if j.SentLate == "" {
		r.Failures = append(r.Failures, j.Failures...)
	}
	if len(r.Failures) > 0 {
		if r.Ended != "" {
			r.Failures = append(r.Failures, "the play ended with an error: "+r.Ended)
		}
		return
	}
	if r.NoResult = r.shownNothing(); j.LoggedLate != "" {
		r.NoResult = append(r.NoResult, j.LoggedLate)
	}
	if unknown := j.Copies.NoContext + j.Lead.NoContext; unknown > 0 {
		r.NoResult = append(r.NoResult, fmt.Sprintf("no driver's record says with which rights the sessions of %d copies signed in: judge the record again beside it", unknown))
	}
	if why := r.noHostTimes(); why != "" && !slices.Contains(r.NoResult, why) {
		r.NoResult = append(r.NoResult, why)
	}
}

func (r *Result) noHostTimes() string {
	j := r.Judged
	switch {
	case j.HostTimes == nil && j.Returns == nil:
		return ""
	case r.Servers.lacksClocks() != "":
		return r.Servers.lacksClocks()
	case j.Hosts.OtherClock:
		return fmt.Sprintf("a host had a copy %.0f ms before its mailbox stored it, and the clocks of the servers and of the machine of pace play can differ by only %.0f ms: the driver ran by another clock", -1e3*j.Hosts.Soonest, 1e3*r.Servers.ClocksApart)
	case j.HostTimes != nil && j.HostTimes.Copies == 0:
		return "by the driver's record no session was there for any of the window's copies"
	case j.Returns != nil && j.Returns.NotAway > 0:
		return fmt.Sprintf("by the driver's record the hosts of %d sessions got mail of the load, and the sessions did not come back after the play began", j.Returns.NotAway)
	case j.Returns != nil && j.Returns.Early > 0:
		return fmt.Sprintf("by the driver's record %d sessions came back before the load's end, so the times leave out the mail that the log stored after that", j.Returns.Early)
	case j.Returns != nil && j.Returns.Sessions == 0:
		return "by the driver's record no session for which mail waited came back"
	}
	return ""
}

const clocksReadWithin = time.Minute

func (s *Servers) clocksRead() (read int) {
	for _, reading := range s.Clocks {
		if reading.Ahead != nil {
			read++
		}
	}
	return read
}

func (s *Servers) clocksGap(from, to time.Time) (longest time.Duration) {
	for _, reading := range s.Clocks {
		if reading.Ahead != nil && reading.At.After(from) && reading.At.Before(to) {
			longest, from = max(longest, reading.At.Sub(from)), reading.At
		}
	}
	return max(longest, to.Sub(from))
}

func (s *Servers) lacksClocks() string {
	switch {
	case !s.Apart:
		return ""
	case s.clocksRead() == 0:
		return "the record lacks how far the machines' clocks differed"
	case s.ClocksGap > clocksReadWithin.Seconds():
		return fmt.Sprintf("for %.0f s of the load nobody read how far the machines' clocks differed, over %s", s.ClocksGap, clocksReadWithin)
	}
	return ""
}

func (r *Result) settled() error {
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
	if r.Outcome == r.Expected {
		return nil
	}
	reasons := append(slices.Clone(r.NoResult), r.Failures...)
	if r.Outcome == OnceMore {
		reasons = append(reasons, r.Again)
	}
	return fmt.Errorf("%s, want a %s: %s", r.Outcome, r.Expected, strings.Join(reasons, "\n"))
}

const noOldBlocks = "the record lacks how many of the old blocks that the quiet copies need were read"

func (r *Result) knowsOldBlocks() bool { return r.Filling != nil && r.Filling.OldBlocksRead != nil }

func (r *Result) fewOldBlocks() string {
	if read, of := *r.Filling.OldBlocksRead, r.Filling.OldBlocks; of == 0 || 2*read < of {
		return fmt.Sprintf("%d of the %d old blocks that the quiet copies need were read, want at least half", read, of)
	}
	return ""
}

func (r *Result) settleControl() error {
	r.Expected = ControlShown
	again := slices.Concat(r.NoResult, r.Failures, r.shownNothing())
	r.NoResult, r.Failures = nil, nil
	quiet, bar := r.Judged.Quiet.Answer, ControlMedian.Seconds()
	switch {
	case !r.knowsOldBlocks():
		again = append(again, noOldBlocks)
	case quiet.Copies == 0:
		again = append(again, "the record lacks how long the answer to a quiet copy took")
	}
	switch {
	case len(r.Judged.Lost) > 0:
		r.Outcome, r.Failures = ArchitectsDecide, r.Judged.Lost
	case len(again) > 0:
		r.Outcome, r.NoResult = ControlAgain, again
	default:
		r.Outcome = ControlShown
		if quiet.Median < bar {
			r.Failures = append(r.Failures, fmt.Sprintf("the answers to the quiet copies took %.1f ms at the median, want at least %.1f", 1e3*quiet.Median, 1e3*bar))
		}
		if few := r.fewOldBlocks(); few != "" {
			r.Failures = append(r.Failures, few)
		}
		if len(r.Failures) > 0 {
			r.Outcome = RepairFilling
		}
	}
	if r.Arrangement.Short {
		r.Outcome, r.Expected = ShortPlay, ShortPlay
		return errors.New("a short play is no control run")
	}
	if r.Outcome == ControlShown {
		return nil
	}
	return fmt.Errorf("%s: %s", r.Outcome, strings.Join(slices.Concat(r.NoResult, r.Failures), "\n"))
}

func (r *Result) shownNothing() []string {
	var reasons []string
	none := func(format string, args ...any) { reasons = append(reasons, fmt.Sprintf(format, args...)) }
	j, toItsEnd := r.Judged, r.Ended == "" && r.Run.Stopped == ""
	if j.SentLate != "" {
		none("%s", j.SentLate)
	}
	switch {
	case r.Servers.ClocksApart > fanouttest.ClocksWithin.Seconds():
		none("the machines' clocks can have differed by %.0f ms, over %s", 1e3*r.Servers.ClocksApart, fanouttest.ClocksWithin)
	case r.Servers.lacksClocks() != "":
		none("%s", r.Servers.lacksClocks())
	}
	if moved := r.Servers.Leads.moved(); moved != "" {
		none("%s", moved)
	}
	reasons = append(reasons, r.Servers.notShownSlow()...)
	if r.measured() {
		for _, s := range r.sets() {
			reasons = append(reasons, s.lacking()...)
		}
	}
	switch {
	case !r.Arrangement.OldBlocks || r.StoresOnly:
	case !r.knowsOldBlocks():
		none("%s", noOldBlocks)
	default:
		if few := r.fewOldBlocks(); few != "" {
			none("%s", few)
		}
	}
	for _, m := range r.machines() {
		if lacking := r.minutes() - len(m.minutes); toItsEnd && lacking > 0 {
			none("the record lacks %s's CPU in %d of the window's %d minutes", m.name, lacking, r.minutes())
		}
	}
	if toItsEnd && r.minutes() > 0 && j.Logged.Copies < j.Messages {
		none("the record lacks when the log stored %d of the window's %d messages", j.Messages-j.Logged.Copies, j.Messages)
	}
	if sent := j.Sent.Copies * int64(r.Arrangement.Sets); toItsEnd && r.minutes() > 0 && sent < j.Messages {
		none("the record lacks when the loader sent %d of the window's %d messages", j.Messages-sent, j.Messages)
	}
	for _, s := range r.Run.Slices {
		if r.Arrangement.Bars == fanouttest.BurstBars && s.Done && len(s.Reads) == 0 {
			none("the record lacks when slice %d had the window's messages", s.Slice)
		}
	}
	if r.Signal != nil && r.Run.Seconds == 0 && !r.StoresOnly {
		none("the replica left no record of what it read")
	}
	if r.Run.Stopped != "" {
		none("the run was stopped: %s", r.Run.Stopped)
	}
	if r.Ended != "" {
		none("the run ended before it could be judged: %s", r.Ended)
	}
	return reasons
}

func (s *Servers) lacking() []string {
	var lacking []string
	l := s.Leads
	if l == nil {
		l = &LeadRecord{}
	}
	streams, _ := s.streams()
	for _, at := range []struct {
		when  string
		leads *fanouttest.Leads
	}{{"before the first message", l.Play}, {"at the window's start", l.Window}, {"after the replica's end", l.End}} {
		if at.leads == nil {
			lacking = append(lacking, fmt.Sprintf("the record lacks who led %s %s", streams, at.when))
		}
	}
	if len(s.Disks) == 0 {
		lacking = append(lacking, fmt.Sprintf("the record lacks what %s' disks did in the window", s.all()))
	}
	for i, disk := range s.Disks {
		if disk.Syncs.Syncs == 0 {
			lacking = append(lacking, fmt.Sprintf("the record lacks what %s's disk did in the window", s.name(i)))
		}
	}
	return lacking
}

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

func (r *Result) machines() []machineMinutes {
	if r.StoresOnly {
		return nil
	}
	machines := []machineMinutes{{"the machine", r.Servers.Minutes}}
	for _, s := range r.sets() {
		if !s.Apart {
			continue
		}
		for i := range s.Members {
			m := machineMinutes{name: "the machine of " + s.name(i)}
			if i < len(s.MemberMinutes) {
				m.minutes = s.MemberMinutes[i]
			}
			machines = append(machines, m)
		}
	}
	return machines
}

func (r *Result) room() (hot *fanouttest.MinuteUse, had bool) {
	minutes := r.Servers.Minutes
	for i, m := range minutes {
		if max(m.Container, m.Machine) > HotShare {
			return &minutes[i], false
		}
	}
	whole := len(minutes) >= r.minutes() || r.Ended != "" || r.Run.Stopped != ""
	return nil, whole && len(minutes) > 0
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
