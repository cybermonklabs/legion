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

	"github.com/sjawhar/envoy/internal/bus"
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
		"the check's other bar, which whoever runs it measures: the servers' processor time and memory, each at most at 60%",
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

// noHostTimes says why the times at the hosts give no result, and nothing where they do or where none were asked for.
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
	case j.Returns != nil && j.Returns.Sessions == 0:
		return "by the driver's record no session for which mail waited came back"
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

// Summarize is r in a few lines: its outcome, the bound, the load, the servers, each slice and each
// reason.
func Summarize(r Result) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	a, j := r.Arrangement, r.Judged
	if clocks := r.Servers.clocksLine(); clocks != "" {
		line("%s", clocks)
	}
	if a.Short {
		line("SHORT PLAY of %s: NO TRIAL AND NO RUN. It judges nothing and never passes. It shows only that a run with these arguments starts, and that its record can be read.", a.Span)
	}
	if a.NoTimeBar != "" {
		after := "nor of any other time"
		if j.Returns != nil {
			after = "only of the time that each session took after its return"
		}
		line("NO TIME BAR: this says nothing of the %s within which a copy has to come, %s, since %s. It says whether each copy came, once and under its session's rights.", fanouttest.CopyWithin, after, a.NoTimeBar)
	}
	if a.Away {
		away := r.Judged.Away
		line("THE SESSIONS ARE AWAY: each copy is owed by the lists as they stood at %s of the day, when the load begins. %d list changes of the day after it are left out. %d copies wait for the sessions at their return; the day made %d with its own lists.", away.At.Format(time.TimeOnly), away.LeftOut, away.Waiting, away.DayCopies)
	}
	line("pace %s (expected: %s): %s, %d sets, quiet copies judged %v, %s to %s of the day", strings.ToUpper(r.Outcome), r.Expected, a.Name, a.Sets, a.JudgeQuiet, r.From.Format(time.RFC3339), r.End.Format(time.RFC3339))
	if r.StoresOnly {
		r.storesSummary(line)
		return b.String() + reasons(r)
	}
	if r.Signal != nil {
		line("%s; the replica had ended %.1f s later", strings.ToUpper(r.Signal.Error()), r.Run.StoppedOutside.Sub(r.Signal.At).Seconds())
	}
	if r.Control && !a.Short {
		read := "an unknown number"
		if r.Filling != nil && r.Filling.OldBlocksRead != nil {
			read = strconv.Itoa(*r.Filling.OldBlocksRead)
		}
		line("CONTROL RUN: %d answers to quiet copies took %.1f ms at the median, want at least %.1f; %d of the copies got no answer; %s of the needed old blocks were read", j.Quiet.Answer.Copies, 1e3*j.Quiet.Answer.Median, 1e3*ControlMedian.Seconds(), j.Quiet.Unanswered, read)
	}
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
		_, had := r.room()
		line("room on the loader's machine: %v (%.2f%% of the messages stored over %s after the loader was ready to send them, CPU by the minute below)", had && j.LoggedLate == "", 100*j.Logged.Share(), fanouttest.LoggedWithin)
	}
	if r.Commit != "" {
		line("commit %s, args %s", r.Commit, strings.Join(r.Args, " "))
	}
	if l := r.Limits; l.Before != nil && l.After != nil {
		swap := "unread"
		if l.SwapTotal != nil {
			swap = fmt.Sprintf("%d MiB", *l.SwapTotal>>20)
			if used := l.After.MemorySwapPeak; used != nil && *l.SwapTotal > 0 {
				swap += fmt.Sprintf(" (at most %d bytes used)", *used)
			}
		}
		line("bound: cpu.max %s, memory.max %s, memory.swap.max %q, host swap %s; %.2f cores on average, memory.peak %d MiB, throttled %d of %d periods",
			l.Before.CPUMax, l.Before.MemoryMax, l.Before.MemorySwapMax, swap, l.CoresUsed(), l.After.MemoryPeak>>20,
			l.After.CPUStat["nr_throttled"]-l.Before.CPUStat["nr_throttled"], l.After.CPUStat["nr_periods"]-l.Before.CPUStat["nr_periods"])
	}
	for _, name := range slices.Sorted(maps.Keys(r.Limits.Cores)) {
		p := r.Limits.Procs[name]
		line("cores of %s: %s, GOMAXPROCS %d, %d visible", name, cmp.Or(r.Limits.Cores[name], "not recorded"), p.GOMAXPROCS, p.Visible)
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
	r.loadSummary(line)
	for _, s := range r.sets() {
		name, start := "servers", fmt.Sprintf("; mailboxes %s at the start", s.Mailboxes)
		if s.OfLog {
			name, start = "the log's servers", ""
		}
		line("%s: %s; sync always %v; a leader made %d entries of %d messages in %.2f s%s", name, strings.Join(slices.Compact(slices.Clone(s.Versions)), ", "), s.SyncAlways, s.Wait.Entries, s.Wait.Messages, s.Wait.Seconds, start)
		if s.StoreLimit > 0 {
			line("  each of %s to %s may store %g GiB", s.name(0), s.name(2), float64(s.StoreLimit)/(1<<30))
		}
		if lacks := s.Lacks.String(); lacks != "" {
			line("  the build of %s to %s %s, which this run was told to allow", s.name(0), s.name(2), lacks)
		}
		for _, e := range s.Entries {
			line("  %-24s %9.1f messages/s (peak %8.1f), %6.1f entries/s (peak %6.1f)", e.Stream, float64(e.Messages)/max(e.Seconds, 1e-6), e.PeakMessagesPerSecond, float64(e.Entries)/max(e.Seconds, 1e-6), e.PeakEntriesPerSecond)
		}
		s.leadsSummary(line)
	}
	fillSummary(r.Filling, line)
	for _, s := range r.sets() {
		for i, bytes := range s.ReadBytes {
			disk := int64(0)
			if i < len(s.Disks) {
				disk = s.Disks[i].ReadBytes
			}
			line("read from the disk in the window: %s's process %.1f MiB, its disk %.1f MiB", s.name(i), float64(bytes)/(1<<20), float64(disk)/(1<<20))
		}
	}
	r.useSummary(line)
	r.disksSummary(line)
	r.copiesSummary(line)
	if !a.Short {
		line("writes of copies: answered after a median of %.1f ms, p99 %.1f ms, most %.1f ms, over %d", 1e3*j.Writes.Median, 1e3*j.Writes.P99, 1e3*j.Writes.Most, j.Writes.Copies)
		if q := j.Quiet; q.Copies > 0 {
			line("copies to quiet sessions in the window: %d to %d sessions, stored after a median of %.3f s, p99 %.3f s, most %.3f s; answered %.1f ms after they were sent at the median, p99 %.1f ms", q.Copies, q.Sessions, q.Median, q.P99, q.Most, 1e3*q.Answer.Median, 1e3*q.Answer.P99)
		}
		line("first copies to a session: the server refused %d of %d", j.FirstRefused, j.FirstCopies)
		line("writes of rows: answered after a median of %.1f ms, p99 %.1f ms, most %.1f ms, over %d", 1e3*j.RowWrites.Median, 1e3*j.RowWrites.P99, 1e3*j.RowWrites.Most, j.RowWrites.Copies)
		if r.Servers.Apart {
			copies, reads := int64(0), int64(0)
			for _, o := range j.Slices {
				copies, reads = copies+o.Judged.ByClock, reads+o.Reads.ByClock
			}
			line("late only because the clocks' difference counts against the run: %d judged copies, %d reads", copies, reads)
			copies, reads = 0, 0
			for _, o := range j.Slices {
				copies, reads = copies+o.Judged.Excused, reads+o.Reads.Excused
			}
			if copies+reads > 0 {
				line("not late only because the clocks can have made the time that long: %d judged copies, %d reads", copies, reads)
			}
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
	for i, o := range j.SlicesFromSent {
		if i == 0 {
			line("from when the loader was ready to send each message:")
		}
		line("  slice %d: reads %d of %d late (p99 %.2f s, most %.2f s); judged %s; left out %s; both %s; flooded %s", o.Slice, o.Reads.Late, o.Reads.Messages, o.Reads.P99, o.Reads.Most, late(o.Judged), late(o.LeftOut), late(o.Whole), late(o.Flooded))
	}
	if len(j.Slices) > 0 {
		line("from when the log stored each message:")
	}
	for i, o := range j.Slices {
		run := r.Run.Slices[i]
		line("slice %d: read %.1f messages/s, %d of %d late (p99 %.2f s, most %.2f s); place over the window in %.1f s", o.Slice, o.Reads.PerSecond, o.Reads.Late, o.Reads.Messages, o.Reads.P99, o.Reads.Most, o.PlaceSeconds)
		if u := o.UpToStop; u != nil {
			line("  up to the stop: %d of %d judged copies late or not stored, %d of %d messages late or never had", u.CopiesLate, u.Copies, u.MessagesLate, u.Messages)
		}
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

func late(l fanouttest.Lateness) string {
	return fmt.Sprintf("%d of %d late, %.2f%% (p99 %.2f s, most %.2f s)", l.Late, l.Copies, 100*l.Share(), l.P99, l.Most)
}

func (r *Result) loadSummary(line func(string, ...any)) {
	a, j := r.Arrangement, r.Judged
	line("load: %d messages (%d before the window), %d list entries (log %d to %d), %d grown past their size, in %.1f s; replay %s, %d bytes, sha256 %s",
		r.Load.Messages, r.Load.LeadMessages, r.Load.Lists, r.Load.FirstSeq, r.Load.LastSeq, r.Load.Grown, r.Load.Seconds, r.Replay.Path, r.Replay.Bytes, r.Replay.SHA256)
	line("load: %d messages refused, %d taken for ones the log had", r.Load.Refused, r.Load.Repeated)
	if a.Paced && !a.Short {
		line("pace: by its own doing the loader sent over %s late %d of %d (p99 %.3f s, most %.3f s)", fanouttest.SentWithin, j.SentOwn.Late, j.SentOwn.Copies, j.SentOwn.P99, j.SentOwn.Most)
		line("pace: with its blocked publish calls, sent over %s late %d of %d (p99 %.3f s, most %.3f s); stored over %s after the loader was ready to send them %d of %d, %.2f%% (p99 %.3f s, most %.3f s)", fanouttest.SentWithin, j.Sent.Late, j.Sent.Copies, j.Sent.P99, j.Sent.Most,
			fanouttest.LoggedWithin, j.Logged.Late, j.Logged.Copies, 100*j.Logged.Share(), j.Logged.P99, j.Logged.Most)
	}
}

func (r *Result) copiesSummary(line func(string, ...any)) {
	j := r.Judged
	line("copies: %d owed, %d stored, %d missing, %d too late, %d doubled, %d out of order, %d not owed; before the window %d owed, %d stored; %.1f a second",
		j.Copies.Owed, j.Copies.Stored, j.Copies.Missing, j.Copies.TooLate, j.Copies.Doubled, j.Copies.OutOfOrder, j.Copies.Unowed, j.Lead.Owed, j.Lead.Stored, j.CopiesPerSecond)
	rights := fmt.Sprintf("%d under another session's rights", j.Copies.OtherContext+j.Lead.OtherContext)
	if unknown := j.Copies.NoContext + j.Lead.NoContext; unknown > 0 {
		rights += fmt.Sprintf("; under whose rights is not recorded for %d", unknown)
	}
	line("rights: of the stored copies, %s", rights)
	if other := j.Copies.OtherTime + j.Lead.OtherTime; other > 0 {
		line("A HEADER THAT DIFFERS FROM THE LOG: %d stored copies give another time for their message than the log does. Each counts from the log's", other)
	}
	line("direct mail that the day owes and this load does not, since its session ended before the load: %d messages, %d copies", j.EndedBefore.Messages, j.EndedBefore.Copies)
	for _, mail := range j.EndedBefore.Mail {
		line("  message %d of the day to %s, %d to %d in the log", mail.Message, mail.Session, mail.LogFirst, mail.LogLast)
	}
	switch s := j.Stop; {
	case s == nil && r.StoresOnly && !r.Arrangement.Away:
		line("NO SERVER'S STOP WAS GIVEN (-server-stop): this says nothing of a server that stops")
	case s == nil:
	case r.Arrangement.Short:
		line("server %s was stopped at %s and was back at %s, %.1f s later", s.Server, s.At.Format(time.RFC3339Nano), s.Back.Format(time.RFC3339Nano), s.Back.Sub(s.At).Seconds())
	default:
		line("server %s was stopped at %s and was back at %s, %.1f s later; of the copies under way in the %s after its stop, judged %s, left out %s. They count above as all others do", s.Server, s.At.Format(time.RFC3339Nano), s.Back.Format(time.RFC3339Nano), s.Back.Sub(s.At).Seconds(), fanouttest.StopCounts, late(s.Judged), late(s.LeftOut))
		if begins := r.Run.Started.Add(r.Arrangement.Lead); s.At.Before(begins) {
			line("THAT STOP WAS BEFORE THE WINDOW, which began at %s: no time of a copy from before it counts", begins.Format(time.RFC3339Nano))
		}
	}
}

func (r *Result) hostsSummary(line func(string, ...any)) {
	j, unknown := r.Judged, r.noHostTimes()
	if h := j.Hosts; h.Unreached > 0 {
		line("IN A MAILBOX AND NEVER AT THEIR HOST, by the driver's record: %d of %d copies. Of these, %d are excused, since their session had ended by the day's lists, or had left and did not come back. unreached.tsv.gz names all", h.Unreached, h.Copies, h.Gone)
	} else if h.Copies > 0 {
		line("each of %d copies reached its host, by the driver's record", h.Copies)
	}
	if t := j.HostTimes; t != nil {
		if unknown != "" {
			line("FROM THE LOG TO THE HOST: NO RESULT, since %s", unknown)
		} else {
			line("FROM THE LOG TO THE HOST: %d of %d copies, %.2f%%, were at their host within %s of when the log stored their messages (median %.3f s, p99 %.3f s, most %.3f s, without the %d that never came), for %d sessions that were there", t.Copies-t.Late, t.Copies, 100*(1-t.Share()), fanouttest.CopyWithin, t.Median, t.P99, t.Most, t.Never, t.Sessions)
		}
		line("  not in it: %d copies whose session was not signed in, or ended within %s, and %d whose session still got mail from before its sign-in", t.NotThere, fanouttest.CopyWithin, t.Behind)
	}
	if b := j.Returns; b != nil {
		if unknown != "" {
			line("AFTER THE RETURN: NO RESULT, since %s", unknown)
		} else {
			line("AFTER THE RETURN: %d of %d sessions did not have all their mail within %s of their return, or of fan-out's last copy for them where that came later (median %.1f s, longest %.1f s, without the %d that never had all)", b.Late, b.Sessions, fanouttest.ReturnWithin, b.Median, b.Most, b.Never)
			for _, example := range b.Examples {
				line("  %s", example)
			}
		}
		line("  not in it: %d sessions for which mail waited and which did not come back", b.NotBack)
	}
	if j.HostTimes != nil || j.Returns != nil {
		line("  these times begin by a server's clock and end by the driver's. They are not corrected: D counts against them. It holds for the driver only where that ran on the machine of pace play, which the record does not show")
	}
}

func (r *Result) storesSummary(line func(string, ...any)) {
	j := r.Judged
	line("PLAYED BESIDE SERVICES THAT RAN ALREADY, and judged by the log and the mailboxes alone. NOT MEASURED: %s", strings.Join(r.NotMeasured, "; "))
	if r.Signal != nil {
		line("%s", strings.ToUpper(r.Signal.Error()))
	}
	if r.Commit != "" {
		line("commit %s, args %s", r.Commit, strings.Join(r.Args, " "))
	}
	r.loadSummary(line)
	r.copiesSummary(line)
	line("copies of messages that the load did not write, of which nothing is said: %d", j.OfOthers)
	if l := j.Lists; l.Changes > 0 {
		line("the day's %d list changes count from where the read service's entries stand in the log, the latest %.3f s after its time: only for that %d copies are owed and %d are not; %d changes have no entry, and count from their time", l.Changes, l.LatestSeconds, l.Gained, l.Dropped, l.Absent)
	}
	r.hostsSummary(line)
	for _, example := range slices.Concat(j.Copies.Examples, j.Lead.Examples, j.Hosts.Examples) {
		line("  %s", example)
	}
	if r.Arrangement.Short {
		return
	}
	for _, o := range j.Slices {
		line("slice %d, from when the log stored each message: judged %d sessions, %s; left out %s; both %s; %.2f copies/s, %d in the busiest minute", o.Slice, o.Judged.Sessions, late(o.Judged), late(o.LeftOut), late(o.Whole), o.CopiesPerSecond, o.BusiestMinute)
	}
	for _, n := range j.Named {
		line("session %s of slice %d: flooded %v, %s, median %.2f s", n.Session, n.Slice, n.Flooded, late(n.Lateness), n.Median)
	}
}

func (s *Servers) leadsSummary(line func(string, ...any)) {
	l := s.Leads
	if l == nil {
		return
	}
	streams, all := s.streams()
	line("who led %s, %s was to lead %s:", streams, cmp.Or(l.Server, "no server"), all)
	for _, at := range []struct {
		when  string
		leads *fanouttest.Leads
	}{{"once they were made", &l.Made}, {"once they were filled", l.Filled}, {"before the first message", l.Play}, {"at the window's start", l.Window}, {"after the replica's end", l.End}} {
		if at.leads == nil {
			continue
		}
		var each []string
		for _, stream := range slices.Sorted(maps.Keys(at.leads.Streams)) {
			lead := at.leads.Streams[stream]
			each = append(each, fmt.Sprintf("%s %s since %s", stream, lead.Leader, lead.Since.UTC().Format("15:04:05.000")))
		}
		line("  %s, %s: %s", at.when, at.leads.At.UTC().Format("15:04:05"), strings.Join(each, ", "))
	}
	if l.Play != nil && l.Play.Has(bus.Stream) {
		var start []string
		for _, reader := range l.Play.Readers {
			start = append(start, reader.Server)
		}
		line("  the log's readers, in the order of the slices: on %s before the first message, and on %s at the replica's end", strings.Join(start, " "), strings.Join(l.ReadersAtEnd, " "))
	}
}

func (r *Result) machinesSummary(line func(string, ...any)) {
	if r.Node != "" {
		line("machine of the loader and the replica: %s, %s", r.MachineType, r.Node)
	}
	if r.LogServers != nil {
		line("TWO SETS OF SERVERS: the log stands on %s to %s, the mailboxes and fan-out's bucket on %s to %s", r.LogServers.name(0), r.LogServers.name(2), r.Servers.name(0), r.Servers.name(2))
	}
	machines, started, read := map[string]bool{}, false, true
	var restarted []string
	for _, s := range r.sets() {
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
			line("%s: %s %s, %s, its program's sha256 %s%s", s.name(i), m.MachineType, m.Node, version, m.Program.SHA256, from)
		}
		restarted = append(restarted, s.Restarted...)
		started, read = started || len(s.Starts) > 0, read && s.StartsRead
	}
	if len(machines) > 0 {
		line("the servers run on %d machines, apart from the loader's: %v", len(machines), r.Servers.Apart)
	}
	switch {
	case len(restarted) > 0:
		line("A SERVER RESTARTED BETWEEN ITS START AND THE END OF THE RUN: %s", strings.Join(restarted, ", "))
	case read:
		line("no server restarted between its start and the end of the run")
	case started:
		line("the servers could not be asked whether one restarted")
	}
}

// clocksReadWithin is how long nobody may have read the clocks during a load: what they did in a longer time is
// not known.
const clocksReadWithin = time.Minute

func (s *Servers) clocksRead() (read int) {
	for _, reading := range s.Clocks {
		if reading.Ahead != nil {
			read++
		}
	}
	return read
}

// clocksGap is the longest time of a load from from to to without a reading of the clocks that got its answer.
func (s *Servers) clocksGap(from, to time.Time) (longest time.Duration) {
	for _, reading := range s.Clocks {
		if reading.Ahead != nil && reading.At.After(from) {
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

func (s *Servers) clocksLine() string {
	if !s.Apart || s.clocksRead() == 0 {
		return ""
	}
	return fmt.Sprintf("D, by which two of the machines' clocks can have differed: %.2f ms at most, over %d readings; %d more had no answer, and the longest time of the load without one was %.1f s. It counts against each time that two machines made. Above %s it is taken off such a time, which is late only where it is so still.", 1e3*s.ClocksApart, s.clocksRead(), len(s.Clocks)-s.clocksRead(), s.ClocksGap, fanouttest.ClocksWithin)
}

func (r *Result) highServers() string {
	var high []string
	for _, s := range r.sets() {
		for i, use := range s.Use {
			if i > 0 && r.ServerCoresHigh > 0 && use.Process.PeakCores > r.ServerCoresHigh {
				high = append(high, fmt.Sprintf("%s %.2f", use.Process.Process, use.Process.PeakCores))
			}
		}
	}
	return strings.Join(high, ", ")
}

func (r *Result) useSummary(line func(string, ...any)) {
	for _, s := range r.sets() {
		r.useOf(s, line)
	}
	for _, machine := range r.machines() {
		for _, minute := range machine.minutes {
			line("  minute from %s: container at %.1f%% of its CPU, %s at %.1f%%", minute.From.Format("15:04:05"), 100*minute.Container, machine.name, 100*minute.Machine)
		}
	}
}

func (r *Result) useOf(s *Servers, line func(string, ...any)) {
	if len(s.Use) > 1 && r.ServerCores > 0 {
		var each []string
		for _, use := range s.Use[1:] {
			each = append(each, fmt.Sprintf("%s %.2f", use.Process.Process, use.Process.PeakCores))
		}
		line("servers' CPU in the busiest second of each: %s, of the %g cores that each may use", strings.Join(each, ", "), r.ServerCores)
	}
	for i, use := range s.Use {
		if i == 0 && s.OfLog {
			continue
		}
		u := use.Process
		line("  %-24s %5.2f cores (peak %5.2f), %7.2f MB/s written (peak %7.2f), %d MiB resident", u.Process, u.Cores, u.PeakCores, u.WrittenPerSecond/1e6, u.PeakWrittenASecond/1e6, u.PeakResidentBytes>>20)
	}
	for i, use := range s.Use {
		if i == 0 && s.OfLog {
			continue
		}
		if i > 0 && !s.Apart {
			break
		}
		m, name := use.Machine, use.Process.Process
		took := fmt.Sprintf("%5.2f cores (peak %5.2f)", m.Cores, m.PeakCores)
		if m.NoTime {
			took = "its CPU is not recorded,"
		}
		line("  container of %-11s %s under cpu.max %s on %d cores; its machine %.1f of %d cores busy (peak %.1f)", name, took, cmp.Or(m.CPUMax, "(not recorded)"), m.Usable, m.NodeBusy, m.NodeCores, m.PeakNodeBusy)
		if i < len(s.Cores) && !m.NoTime {
			c, replica, of := s.Cores[i], 0.0, "it"
			if i == 0 && r.Replica.Beside && r.Limits.Use != nil {
				replica, of = r.Limits.WindowCores, "it and the replica"
			}
			line("    in the window: the machine %.2f cores, of which %s took %.2f and everything else %.2f", c.Machine, of, c.Container+replica, c.Machine-c.Container-replica)
		}
	}
}

func (r *Result) disksSummary(line func(string, ...any)) {
	s := r.Servers
	s.slowedSummary(line)
	median := ""
	if s.Steady.Median > 0 {
		median = fmt.Sprintf(" and a median of at most %s", s.Steady.Median)
	}
	for _, w := range s.Before {
		line("before the servers started, %s from %s: a synced write of 4 KiB took %s; wanted a p99 of at most %s%s at %d a second on each; the clocks can have differed by %.2f ms, wanted at most %s", s.Steady.Window, w.From.Format("15:04:05"), eachDisk(w.Disks), s.Steady.P99, median, s.Steady.PerSecond, 1e3*w.ClocksApart, s.Steady.Clocks)
		if len(w.LogDisks) > 0 {
			line("  on the log's servers, of which nothing was wanted: %s", eachDisk(w.LogDisks))
		}
	}
	beside := func(d fanouttest.DiskTimes) string {
		var each []string
		for _, limit := range r.DiskWrites {
			each = append(each, fmt.Sprintf("%.0f%% of %d (%s)", 100*d.Writes.Most/float64(limit.PerSecond), limit.PerSecond, limit.Name))
		}
		return strings.Join(each, ", ")
	}
	for _, s := range r.sets() {
		for i, d := range s.Disks {
			line("disk of %s in the window: %s, device %q", s.name(i), d.Disk, d.Device)
			line("  write and sync of 4 KiB: median %.2f ms, p99 %.2f ms, most %.2f ms over %d", 1e3*d.Syncs.Median, 1e3*d.Syncs.P99, 1e3*d.Syncs.Most, d.Syncs.Syncs)
			line("  %s; a write took %.2f ms", diskRates(d), 1e3*d.WriteSeconds)
			if len(r.DiskWrites) > 0 {
				line("  its busiest second of writes is %s", beside(d))
			}
		}
		if len(s.Disks) > 0 {
			line("all of %s' disks together: %s", s.all(), diskRates(s.AllDisks))
		}
	}
}

func eachDisk(disks []fanouttest.SyncTimes) string {
	var each []string
	for _, d := range disks {
		each = append(each, fmt.Sprintf("median %.2f ms, p99 %.2f ms over %d", 1e3*d.Median, 1e3*d.P99, d.Syncs))
	}
	return strings.Join(each, " | ")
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
		fmt.Fprintf(&b, "%s: %s\n", map[bool]string{false: "missed", true: "not shown"}[r.Control], f)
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
