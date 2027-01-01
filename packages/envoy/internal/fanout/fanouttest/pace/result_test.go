package pace

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var measuredArrangement = fanouttest.Arrangement{Name: "measured", Sets: 1, Span: 2 * time.Minute, Paced: true, Bars: fanouttest.CopyBars}

func boundRun(a fanouttest.Arrangement) Result {
	r := Result{Arrangement: a, Limits: boundLimits(), Servers: Servers{SyncAlways: true, Minutes: []fanouttest.MinuteUse{{Container: 0.5, Machine: 0.2}, {Container: 0.6, Machine: 0.2}}, Wait: fanouttest.StreamEntries{Entries: 90, Messages: 500, Seconds: 1}}}
	for slice := range 8 {
		r.Run.Slices = append(r.Run.Slices, fanouttest.SliceRun{Slice: slice, Done: true})
		r.Judged.Slices = append(r.Judged.Slices, fanouttest.SliceJudged{Slice: slice})
	}
	r.Servers.Leads = &LeadRecord{Server: "n1", Play: ledBy("n1"), Window: ledBy("n1"), End: ledBy("n1")}
	for range 3 {
		r.Servers.Disks = append(r.Servers.Disks, fanouttest.DiskTimes{Syncs: fanouttest.SyncTimes{Syncs: 1200}})
	}
	return r
}

func ledBy(server string) *fanouttest.Leads {
	return &fanouttest.Leads{Streams: map[string]fanouttest.Lead{bus.Stream: {Leader: server}, native.MailboxStream: {Leader: server}}}
}

func onTwoSets(r *Result) {
	log := &Servers{OfLog: true, SyncAlways: true, Apart: r.Servers.Apart, Wait: r.Servers.Wait, Disks: slices.Clone(r.Servers.Disks), Members: make([]fanouttest.MemberAbout, 3)}
	of := func(stream, leader string) *fanouttest.Leads {
		return &fanouttest.Leads{On: []string{stream}, Streams: map[string]fanouttest.Lead{stream: {Leader: leader}}}
	}
	log.Leads = &LeadRecord{Play: of(bus.Stream, "log-n2"), Window: of(bus.Stream, "log-n2"), End: of(bus.Stream, "log-n2")}
	r.Servers.Leads = &LeadRecord{Server: "n1", Play: of(native.MailboxStream, "n1"), Window: of(native.MailboxStream, "n1"), End: of(native.MailboxStream, "n1")}
	for i := range log.Members {
		r.Limits.Cores["nats "+log.name(i)], r.Limits.Procs["nats "+log.name(i)] = "0-7", fanouttest.Procs{GOMAXPROCS: 8, Visible: 8}
	}
	r.LogServers = log
}

func TestSettleCountsTheLogsOwnServers(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(*Result)
		want  string
		names string
	}{
		{"two sets that kept every bar", func(*Result) {}, Passed, ""},
		{"a log's server that does not sync each write", func(r *Result) { r.LogServers.SyncAlways = false }, NoResult, "that the log's servers sync each write"},
		{"a log whose leader does not wait", func(r *Result) { r.LogServers.Wait.Entries = 0 }, NoResult, "that the log's servers' leaders wait"},
		{"a log's server without its cores", func(r *Result) { delete(r.Limits.Cores, "nats log-n3") }, NoResult, "nats log-n3"},
		{"a log's server that ended", func(r *Result) { r.LogServers.Ended = []string{"log-n2: exit status 1"} }, Missed, "log-n2: exit status 1"},
		{"messages stored late with room", func(r *Result) { r.Judged.LoggedLate = "the log stored 9 of 100 messages late" }, NoResult, "the log stored 9"},
		{"messages stored late with room, for the second time in the window", func(r *Result) {
			r.Judged.LoggedLate, r.Repeated = "the log stored 9 of 100 messages late", true
		}, NoResult, "the log stored 9"},
		{"messages stored late with room, and a bar missed from when the log stored them", func(r *Result) {
			r.Judged.LoggedLate, r.Judged.Failures = "the log stored 9 of 100 messages late", []string{"slice 1 was late"}
		}, Missed, "slice 1 was late"},
		{"messages stored late with room, and a bar missed only from when they were ready to be sent", func(r *Result) {
			r.Judged.LoggedLate, r.Judged.FailuresFromSent = "the log stored 9 of 100 messages late", []string{"slice 1 was late"}
		}, NoResult, "the log stored 9"},
		{"a lead of the log that moved", func(r *Result) {
			r.LogServers.Leads.End = &fanouttest.Leads{On: []string{bus.Stream}, Streams: map[string]fanouttest.Lead{bus.Stream: {Leader: "log-n1"}}}
		}, Passed, ""},
		{"a lead of the mailboxes that moved", func(r *Result) {
			r.Servers.Leads.End = &fanouttest.Leads{On: []string{native.MailboxStream}, Streams: map[string]fanouttest.Lead{native.MailboxStream: {Leader: "n2"}}}
		}, NoResult, "during the play the lead of"},
		{"a log's disk that nobody watched in the window", func(r *Result) { r.LogServers.Disks[2] = fanouttest.DiskTimes{} }, NoResult, "what log-n3's disk did in the window"},
		{"a log whose leader nobody read after the play", func(r *Result) { r.LogServers.Leads.End = nil }, NoResult, "who led the log's stream after the replica's end"},
		{"a log's machine without its CPU in a minute", func(r *Result) {
			r.Servers.Apart, r.LogServers.Apart, r.Servers.Clocks = true, true, make([]fanouttest.ClockReading, 1)
			r.LogServers.Members, r.LogServers.MemberMinutes = r.LogServers.Members[:1], [][]fanouttest.MinuteUse{{{}}}
		}, NoResult, "the machine of log-n1's CPU in 1 of the window's 2 minutes"},
	} {
		r := boundRun(measuredArrangement)
		onTwoSets(&r)
		c.spoil(&r)
		err := r.Settle(runProcesses)
		if said := strings.Join(slices.Concat(r.NoResult, r.Failures), "; "); r.Outcome != c.want || (err == nil) != (c.want == Passed) || !strings.Contains(said, c.names) {
			t.Errorf("%s: outcome %q with error %v for %q, want %q for %q", c.name, r.Outcome, err, said, c.want, c.names)
		}
	}
}

func TestAPassOfTheOneSetNeedsItsOldBlocksRead(t *testing.T) {
	a := measuredArrangement
	a.OldBlocks = true
	for _, c := range []struct {
		name     string
		filling  *fanouttest.FillRecord
		failures []string
		want     string
		names    string
	}{
		{"half of the blocks", &fanouttest.FillRecord{OldBlocks: 40, OldBlocksRead: new(20)}, nil, Passed, ""},
		{"fewer than half", &fanouttest.FillRecord{OldBlocks: 40, OldBlocksRead: new(19)}, nil, NoResult, "19 of the 40 old blocks"},
		{"fewer than half, and a missed bar", &fanouttest.FillRecord{OldBlocks: 40, OldBlocksRead: new(19)}, []string{"slice 1 was late"}, Missed, "slice 1 was late"},
		{"no block that a quiet copy needs", &fanouttest.FillRecord{OldBlocksRead: new(0)}, nil, NoResult, "0 of the 0 old blocks"},
		{"blocks that nobody read", &fanouttest.FillRecord{OldBlocks: 40}, nil, NoResult, "how many of the old blocks"},
		{"empty mailboxes", nil, nil, NoResult, "how many of the old blocks"},
	} {
		r := boundRun(a)
		r.Filling, r.Judged.Failures = c.filling, c.failures
		err := r.Settle(runProcesses)
		if said := strings.Join(slices.Concat(r.NoResult, r.Failures), "; "); r.Outcome != c.want || (err == nil) != (c.want == Passed) || !strings.Contains(said, c.names) {
			t.Errorf("%s: outcome %q with error %v for %q, want %q for %q", c.name, r.Outcome, err, said, c.want, c.names)
		}
	}
}

func TestABuildWithoutTheLeadersWaitIsTakenOnlyWhereTheRunAllowsIt(t *testing.T) {
	lacks, other := fmt.Errorf("%w: 500 messages made 400 entries", fanouttest.ErrNoLeaderWait), errors.New("no answer")
	for _, c := range []struct {
		name    string
		allowed bool
		refused error
		want    string
	}{
		{"a build that waits", false, nil, ""},
		{"a build without the wait", false, lacks, "500 messages made 400 entries"},
		{"a build without the wait, which the run allows", true, lacks, ""},
		{"a build that waits, in a run that was told that it does not", true, nil, "leaders do not wait, and they do"},
		{"servers that could not be asked, in a run that allows it", true, other, "no answer"},
	} {
		s := Servers{Lacks: Lacks{LeaderWait: c.allowed}}
		if err := s.judgeWait(c.refused); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
	r := boundRun(measuredArrangement)
	r.Servers.Lacks = Lacks{LeaderWait: true, NewestNumbers: true}
	if err := r.Settle(runProcesses); err != nil {
		t.Errorf("a run on such a build that met every bar: %v, want a pass", err)
	}
	const says = "the build of n1 to n3 has no wait of the leader between two entries and keeps no newest numbers in memory, which this run was told to allow\n"
	if summary := Summarize(r); !strings.Contains(summary, says) {
		t.Errorf("the summary lacks %q:\n%s", says, summary)
	}
	record, err := json.Marshal(r.Servers)
	if err != nil || !strings.Contains(string(record), `"lacks":{"leader_wait":true,"newest_numbers":true}`) {
		t.Errorf("the record does not say what the build lacks: %s, %v", record, err)
	}
}

func TestARunWithSlowedServersHasToShowThemSlowThreeTimes(t *testing.T) {
	of := func(medians ...float64) (times []fanouttest.SyncTimes) {
		for _, median := range medians {
			times = append(times, fanouttest.SyncTimes{Syncs: 1200, Median: median})
		}
		return times
	}
	for _, c := range []struct {
		name  string
		spoil func(*Servers)
		names string
	}{
		{"both followers slow each time", func(*Servers) {}, ""},
		{"one of them fast before the first message", func(s *Servers) { s.Slowed.Before = of(0.005, 0.001, 0.0038) }, "the synced writes of n3 took at least 3.9ms before the first message"},
		{"one of them fast in the window", func(s *Servers) { s.Disks[0].Syncs.Median = 0.0038 }, "the synced writes of n1 took at least 3.9ms in the window"},
		{"both fast after the window", func(s *Servers) { s.Slowed.After = of(0.001, 0.001, 0.001) }, "the synced writes of n1 and n3 took at least 3.9ms after the window"},
		{"disks that nobody timed after the window", func(s *Servers) { s.Slowed.After = nil }, "the synced writes of n1 and n3 took at least 3.9ms after the window"},
	} {
		r := boundRun(measuredArrangement)
		r.Servers.Slowed = &Slowed{Servers: []string{"n1", "n3"}, By: 3900 * time.Microsecond, From: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC), Before: of(0.005, 0.001, 0.0039), After: of(0.005, 0.001, 0.005)}
		r.Servers.Disks = make([]fanouttest.DiskTimes, 3)
		for i, times := range of(0.005, 0.001, 0.005) {
			r.Servers.Disks[i].Syncs = times
		}
		c.spoil(&r.Servers)
		err := r.Settle(runProcesses)
		if said := strings.Join(r.NoResult, "; "); (err == nil) != (c.names == "") || (r.Outcome == Passed) != (c.names == "") || !strings.Contains(said, c.names) {
			t.Errorf("%s: outcome %q with %v for %q, want %q", c.name, r.Outcome, err, said, c.names)
		}
		if summary := Summarize(r); !strings.Contains(summary, "SLOWED ON PURPOSE: n1 and n3, whose synced writes each waited 3.9ms before they started, from 12:00:00 until the run's end\n") {
			t.Errorf("%s: the summary does not say which servers were slowed:\n%s", c.name, summary)
		}
	}
	never := boundRun(measuredArrangement)
	never.Servers.Slowed = &Slowed{Servers: []string{"n1"}, By: time.Millisecond}
	if summary := Summarize(never); strings.Contains(summary, "SLOWED") || !strings.Contains(summary, "n1: to be slowed by 1ms, which never began\n") {
		t.Errorf("the summary of a run that slowed no server:\n%s", summary)
	}
}

func TestTheSummaryShowsBothSetsApart(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Servers.Use = []fanouttest.PlaceUse{{Process: fanouttest.ProcessUse{Process: "loader"}}, {Process: fanouttest.ProcessUse{Process: "n1"}}}
	r.Servers.Versions = []string{"nats-server v2, git commit a"}
	r.Servers.Members = []fanouttest.MemberAbout{{Machine: "1", Program: fanouttest.File{SHA256: "one sum"}}}
	r.Servers.Before = []fanouttest.SteadyWindow{{Disks: make([]fanouttest.SyncTimes, 3), LogDisks: []fanouttest.SyncTimes{{Syncs: 60, Median: 0.009, P99: 0.02}}}}
	before, err := json.Marshal(r)
	if err != nil || strings.Contains(string(before), "log_servers") || strings.Contains(string(before), "of_log") {
		t.Errorf("the record of one set names two: %v", err)
	}
	onTwoSets(&r)
	r.LogServers.Versions = []string{"nats-server v2, git commit b"}
	r.LogServers.Members[0] = fanouttest.MemberAbout{Machine: "2", Program: fanouttest.File{SHA256: "another sum"}}
	r.LogServers.Use = []fanouttest.PlaceUse{{Process: fanouttest.ProcessUse{Process: "loader"}}, {Process: fanouttest.ProcessUse{Process: "log-n1", PeakCores: 4}}}
	r.LogServers.ReadBytes, r.LogServers.StartsRead, r.Servers.StartsRead = []int64{3 << 20}, true, true
	r.ServerCores, r.ServerCoresHigh = 5, 3
	_ = r.Settle(runProcesses)
	summary := Summarize(r)
	for _, want := range []string{
		"TWO SETS OF SERVERS: the log stands on log-n1 to log-n3, the mailboxes and fan-out's bucket on n1 to n3\n",
		"log-n1: ", "git commit b, its program's sha256 another sum",
		"servers: nats-server v2, git commit a; sync always true",
		"the log's servers: nats-server v2, git commit b; sync always true",
		"who led the log's stream, no server was to lead it:", "who led the streams, n1 was to lead them all:",
		"read from the disk in the window: log-n1's process 3.0 MiB",
		"A SERVER ABOVE 3 CORES IN ITS BUSIEST SECOND: log-n1 4.00\n",
		"no server restarted between its start and the end of the run",
		"disk of log-n2 in the window:", "all of the log's servers' disks together:",
		"on the log's servers, of which nothing was wanted: median 9.00 ms, p99 20.00 ms over 60",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
	if n := strings.Count(summary, "  loader "); n != 1 {
		t.Errorf("the summary shows the loader's use %d times, want once:\n%s", n, summary)
	}
}

func TestSettleGivesEachRunItsOutcome(t *testing.T) {
	const missed = "slice 0 read 120.0 messages a second, want at least 290"
	for _, c := range []struct {
		name  string
		spoil func(*Result)
		want  string
		names string
	}{
		{"a run that kept every bar", func(*Result) {}, Passed, ""},
		{"a run that missed a bar", func(r *Result) { r.Judged.Failures = []string{missed} }, Missed, missed},
		{"a replica killed for its memory", func(r *Result) { r.Replica = Replica{ExitCode: 137, OOMKilled: true} }, Missed, "137"},
		{"a replica beside the run that left no word of its end", func(r *Result) { r.Replica = Replica{Beside: true, ExitCode: NoWord} }, Missed, "killed, or it crashed"},
		{"disks that were not steady before the run", func(r *Result) { r.Ended = "the disks of the stores were not steady" }, NoResult, "not steady"},
		{"clocks too far apart", func(r *Result) { r.Servers.ClocksApart = 0.101 }, NoResult, "clocks can have differed by 101 ms"},
		{"clocks too far apart, and a bar missed by more than they can make", func(r *Result) {
			r.Servers.ClocksApart, r.Judged.Failures = 0.101, []string{missed}
		}, Missed, missed},
		{"clocks too far apart and a lost copy", func(r *Result) {
			r.Servers.ClocksApart, r.Judged.Lost = 0.101, []string{"1 of 400 copies were not stored"}
		}, Missed, "1 of 400"},
		{"clocks as far apart as they can be, and a missed bar", func(r *Result) {
			r.Servers.ClocksApart, r.Judged.Failures = 0.1, []string{missed}
		}, Missed, missed},
		{"servers apart without a reading of their clocks", func(r *Result) {
			r.Servers.Apart, r.Servers.Members, r.Servers.MemberMinutes = true, make([]fanouttest.MemberAbout, 1), [][]fanouttest.MinuteUse{r.Servers.Minutes}
		}, NoResult, "how far the machines' clocks differed"},
		{"a lead that moved during the play", func(r *Result) { r.Servers.Leads.End = ledBy("n2") }, NoResult, "during the play the lead of"},
		{"a lead that moved during the play, and a bar missed with it", func(r *Result) {
			r.Servers.Leads.End, r.Judged.Failures = ledBy("n2"), []string{missed}
		}, Missed, missed},
		{"a lead that moved in a run that placed none", func(r *Result) { r.Servers.Leads.Server, r.Servers.Leads.End = "", ledBy("n2") }, Passed, ""},
		{"leads that nobody read before the first message", func(r *Result) { r.Servers.Leads.Play = nil }, NoResult, "who led the streams before the first message"},
		{"leads that nobody read at the window's start", func(r *Result) { r.Servers.Leads.Window = nil }, NoResult, "who led the streams at the window's start"},
		{"leads that nobody read after the play", func(r *Result) { r.Servers.Leads.End = nil }, NoResult, "who led the streams after the replica's end"},
		{"a record without the leads, and a missed bar", func(r *Result) {
			r.Servers.Leads, r.Judged.Failures = nil, []string{missed}
		}, Missed, missed},
		{"a disk that nobody watched in the window", func(r *Result) { r.Servers.Disks[1] = fanouttest.DiskTimes{} }, NoResult, "what n2's disk did in the window"},
		{"a record without the disks", func(r *Result) { r.Servers.Disks = nil }, NoResult, "what the servers' disks did in the window"},
		{"messages stored late, and one server's machine without room", func(r *Result) {
			r.Judged.LoggedLate, r.Servers.Apart, r.Servers.Clocks = "the log stored 9 of 100 messages late", true, make([]fanouttest.ClockReading, 1)
			r.Servers.Members, r.Servers.MemberMinutes = make([]fanouttest.MemberAbout, 2), [][]fanouttest.MinuteUse{r.Servers.Minutes, {{}, {Machine: 0.9}}}
		}, OnceMore, "the log stored 9"},
		{"a server's machine without its CPU in a minute", func(r *Result) {
			r.Servers.Apart, r.Servers.Clocks = true, make([]fanouttest.ClockReading, 1)
			r.Servers.Members, r.Servers.MemberMinutes = make([]fanouttest.MemberAbout, 2), [][]fanouttest.MinuteUse{r.Servers.Minutes, {{}}}
		}, NoResult, "the machine of n2's CPU in 1 of the window's 2 minutes"},
		{"a loader that was late and a lost copy", func(r *Result) {
			r.Judged.SentLate, r.Judged.Lost = "the loader sent 9 of 100 messages late", []string{"1 of 400 copies were not stored"}
		}, Missed, "1 of 400"},
		{"a log that refused a message", func(r *Result) {
			r.Load.Failed, r.Run.Stopped = "the log failed the load: it refused a message", "the log failed the load"
		}, Missed, "it refused"},
		{"a loader that was late and a missed bar", func(r *Result) {
			r.Judged.SentLate, r.Judged.Failures = "the loader sent 9 of 100 messages late", []string{missed}
		}, NoResult, "the loader sent 9"},
		{"messages stored late on a machine with room", func(r *Result) { r.Judged.LoggedLate = "the log stored 9 of 100 messages late" }, OnceMore, "the log stored 9"},
		{"the same for the second time in the window", func(r *Result) {
			r.Judged.LoggedLate, r.Repeated = "the log stored 9 of 100 messages late", true
		}, Missed, "second time"},
		{"messages stored late with room, and a bar missed from when they were ready to be sent", func(r *Result) {
			r.Judged.LoggedLate, r.Judged.FailuresFromSent = "the log stored 9 of 100 messages late", []string{missed}
		}, Missed, missed},
		{"messages stored late with room in a run that was stopped", func(r *Result) {
			r.Judged.LoggedLate, r.Run.Stopped = "the log stored 9 of 100 messages late", "the machine went away"
		}, NoResult, "the machine went away"},
		{"the same for the second time in the window", func(r *Result) {
			r.Judged.LoggedLate, r.Run.Stopped, r.Repeated = "the log stored 9 of 100 messages late", "the machine went away", true
		}, Missed, "second time"},
		{"a run that a signal stopped before it missed anything", func(r *Result) {
			r.Signal = &Signal{Name: "terminated"}
			r.Run.Stopped, r.Run.Seconds = r.Signal.Error(), 40
		}, NoResult, "stopped by hand, by the signal \"terminated\""},
		{"a run that a signal stopped after it missed a bar", func(r *Result) {
			r.Signal, r.Judged.Failures = &Signal{Name: "terminated"}, []string{missed}
			r.Run.Stopped, r.Run.Seconds = r.Signal.Error(), 40
		}, Missed, missed},
		{"a run that a signal stopped, whose replica left no record", func(r *Result) {
			r.Signal = &Signal{Name: "terminated"}
			r.Run.Stopped = r.Signal.Error()
		}, NoResult, "left no record of what it read"},
		{"a bar missed only from when the messages were ready to be sent, with none stored late", func(r *Result) { r.Judged.FailuresFromSent = []string{missed} }, Passed, ""},
		{"messages stored late on a machine without room", func(r *Result) {
			r.Judged.LoggedLate, r.Servers.Minutes[1].Container = "the log stored 9 of 100 messages late", 0.81
		}, NoResult, "81%"},
		{"a missed bar and messages stored late without room", func(r *Result) {
			r.Judged.LoggedLate, r.Servers.Minutes[1].Machine = "the log stored 9 of 100 messages late", 0.81
			r.Judged.Failures = []string{missed}
		}, Missed, missed},
		{"a burst whose record lacks when a slice had its messages", func(r *Result) {
			r.Arrangement.Bars = fanouttest.BurstBars
			for i := range r.Run.Slices {
				r.Run.Slices[i].Reads = []int64{1}
			}
			r.Run.Slices[3].Reads = nil
		}, NoResult, "when slice 3 had the window's messages"},
		{"a record without the machine's CPU in a minute", func(r *Result) { r.Servers.Minutes = r.Servers.Minutes[:1] }, NoResult, "the machine's CPU in 1 of the window's 2 minutes"},
		{"a missed bar in a record without the machine's CPU in a minute", func(r *Result) {
			r.Servers.Minutes, r.Judged.Failures = r.Servers.Minutes[:1], []string{missed}
		}, Missed, missed},
		{"messages stored late in a record without the machine's CPU in a minute", func(r *Result) {
			r.Servers.Minutes, r.Judged.LoggedLate = r.Servers.Minutes[:1], "the log stored 9 of 100 messages late"
		}, NoResult, "the machine's CPU in 1 of the window's 2 minutes"},
		{"a server that ended by itself", func(r *Result) {
			r.Servers.Ended, r.Run.Stopped = []string{"n2: exit status 1"}, "the log gave no answer"
		}, Missed, "n2: exit status 1"},
		{"a server that ended by itself, and with it the watch of what it took", func(r *Result) {
			r.Servers.Ended, r.Ended = []string{"n2: exit status 1"}, "read what n2 uses: no such process"
		}, Missed, "n2: exit status 1"},
		{"a run that was stopped", func(r *Result) { r.Run.Stopped, r.Limits.After, r.Servers.Minutes = "the machine went away", nil, nil }, NoResult, "the machine went away"},
		{"a run that was stopped after it missed a bar", func(r *Result) {
			r.Run.Stopped, r.Judged.Failures, r.Limits.After = "the machine went away", []string{missed}, nil
		}, Missed, missed},
		{"a run that ended before it was judged", func(r *Result) { r.Ended = "the rig is gone" }, NoResult, "the rig is gone"},
		{"a missed bar with no bound of memory in the record", func(r *Result) { r.Limits.Before.MemoryMax = "max"; r.Judged.Failures = []string{missed} }, NoResult, "memory.max"},
		{"a record without a server's GOMAXPROCS", func(r *Result) { delete(r.Limits.Procs, runProcesses[1]) }, NoResult, "GOMAXPROCS"},
		{"a record without the servers' sync", func(r *Result) { r.Servers.SyncAlways = false }, NoResult, "sync each write"},
		{"a record without the leader's wait", func(r *Result) { r.Servers.Wait = fanouttest.StreamEntries{} }, NoResult, "leaders wait"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := boundRun(measuredArrangement)
			c.spoil(&r)
			err := r.Settle(runProcesses)
			if r.Outcome != c.want || (err == nil) != (c.want == Passed) {
				t.Fatalf("outcome %q with error %v, want %q", r.Outcome, err, c.want)
			}
			if err != nil && !strings.Contains(err.Error(), c.names) {
				t.Fatalf("the error %v does not name %q", err, c.names)
			}
		})
	}
}

func TestLateStoringBesideAnotherReasonForNoResultIsNotedAsTheFirstTime(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Judged.LoggedLate, r.Run.Stopped = "the log stored 9 of 100 messages late", "the machine went away"
	if err := r.Settle(runProcesses); err == nil || r.Outcome != NoResult || !strings.Contains(r.Again, "the log stored 9") {
		t.Fatalf("late storing in a run that was stopped: %q, noted %q; want no result, and the first time noted", r.Outcome, r.Again)
	}
	r = boundRun(measuredArrangement)
	r.Judged.LoggedLate, r.Judged.FailuresFromSent = "the log stored 9 of 100 messages late", []string{"slice 0 missed"}
	if err := r.Settle(runProcesses); err == nil || r.Outcome != Missed || r.Again != "" {
		t.Fatalf("late storing beside a missed bar: %q, noted %q; want a miss alone", r.Outcome, r.Again)
	}
}

func TestOneLeaderIsTheLogsAndTheMailboxesUntilTheEnd(t *testing.T) {
	apart := ledBy("n1")
	apart.Streams[bus.Stream] = fanouttest.Lead{Leader: "n2"}
	for _, c := range []struct {
		name  string
		leads *LeadRecord
		want  bool
	}{
		{"one server for both", &LeadRecord{Play: ledBy("n1"), End: ledBy("n1")}, true},
		{"a server for each", &LeadRecord{Play: apart, End: apart}, false},
		{"a lead that moved", &LeadRecord{Play: ledBy("n1"), End: ledBy("n2")}, false},
		{"no reading at the end", &LeadRecord{Play: ledBy("n1")}, false},
		{"no reading at all", nil, false},
	} {
		if got := c.leads.oneLeader(); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAControlRunShowsWhatItsFillingDoesAndNeverMissesABar(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(*Result)
		want  string
		names string
	}{
		{"slow answers and every block read", func(*Result) {}, ControlShown, ""},
		{"half of the blocks read", func(r *Result) { *r.Filling.OldBlocksRead = 20 }, ControlShown, ""},
		{"a missed bar", func(r *Result) { r.Judged.Failures = []string{"slice 0 missed"} }, ControlShown, ""},
		{"messages stored late on a machine with room", func(r *Result) { r.Judged.LoggedLate = "the log stored 9 of 100 messages late" }, ControlShown, ""},
		{"fast answers", func(r *Result) { r.Judged.Quiet.Answer.Median = 0.0315 }, RepairFilling, "31.5 ms at the median, want at least 31.6"},
		{"fewer than half of the blocks read", func(r *Result) { *r.Filling.OldBlocksRead = 19 }, RepairFilling, "19 of the 40 old blocks"},
		{"a lost copy", func(r *Result) { r.Judged.Lost = []string{"1 of 400 copies were not stored"} }, ArchitectsDecide, "1 of 400"},
		{"a lost copy and fast answers of a late loader", func(r *Result) {
			r.Judged.Lost, r.Judged.SentLate, r.Judged.Quiet.Answer.Median = []string{"1 of 400 copies were not stored"}, "the loader sent 9 of 100 messages late", 0.001
		}, ArchitectsDecide, "1 of 400"},
		{"a late loader and fast answers", func(r *Result) {
			r.Judged.SentLate, r.Judged.Quiet.Answer.Median = "the loader sent 9 of 100 messages late", 0.001
		}, ControlAgain, "the loader sent 9"},
		{"a run that ended early", func(r *Result) { r.Run.Stopped = "the machine went away" }, ControlAgain, "the machine went away"},
		{"a replica that was killed", func(r *Result) { r.Replica.OOMKilled = true }, ControlAgain, "killed for its memory"},
		{"clocks too far apart", func(r *Result) { r.Servers.ClocksApart = 0.101 }, ControlAgain, "101 ms"},
		{"a lead that moved", func(r *Result) { r.Servers.Leads.End = ledBy("n2") }, ControlAgain, "during the play the lead of"},
		{"a record without the bound", func(r *Result) { r.Limits.Before.MemoryMax = "max" }, ControlAgain, "memory.max"},
		{"a record without the blocks that were read", func(r *Result) { r.Filling.OldBlocksRead = nil }, ControlAgain, "how many of the old blocks"},
		{"a record without the quiet copies' answers", func(r *Result) { r.Judged.Quiet = fanouttest.QuietCopies{} }, ControlAgain, "how long the answer to a quiet copy took"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, read := boundRun(measuredArrangement), 40
			r.Control, r.Filling = true, &fanouttest.FillRecord{OldBlocks: 40, OldBlocksRead: &read}
			r.Judged.Quiet.Answer = fanouttest.Lateness{Copies: 80, Median: 0.0316}
			c.spoil(&r)
			err := r.Settle(runProcesses)
			if r.Outcome != c.want || (err == nil) != (c.want == ControlShown) || r.Again != "" {
				t.Fatalf("outcome %q with error %v, noted %q; want %q and nothing noted", r.Outcome, err, r.Again, c.want)
			}
			if err != nil && !strings.Contains(err.Error(), c.names) {
				t.Fatalf("the error %v does not name %q", err, c.names)
			}
		})
	}
}

func TestSettleTakesASmokeOfServersThatDoNotWait(t *testing.T) {
	r := boundRun(fanouttest.Arrangement{Name: fanouttest.Smoke, Sets: 1})
	r.Servers.Wait = fanouttest.StreamEntries{}
	if err := r.Settle(runProcesses); err != nil || r.Outcome != Passed {
		t.Fatalf("a smoke on servers whose leaders do not wait: %q, %v; want a pass", r.Outcome, err)
	}
}

func TestSummarizeGivesTheOutcomeTheBoundAndEachReason(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Judged.Failures = []string{"slice 0 read 120.0 messages a second, want at least 290"}
	_ = r.Settle(runProcesses)
	summary := Summarize(r)
	for _, want := range []string{"pace MISS (expected: pass)", "cpu.max 200000 100000", "memory.max 8589934592", "1.50 cores", "missed: slice 0 read 120.0 messages a second, want at least 290"} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
}

func TestTheSummaryShowsTheDisksOfTheWindowBesideTheMachinesLimit(t *testing.T) {
	r := boundRun(measuredArrangement)
	r.Node, r.MachineType, r.Replica.Beside = "node-7", "c3d-standard-8", true
	r.DiskWrites = []DiskWrites{{PerSecond: 4590, Name: "the smaller machine"}, {PerSecond: 9180, Name: "measured"}}
	r.Servers.Versions = []string{"nats-server v2, git commit a", "nats-server v2, git commit b", "nats-server v2, git commit c"}
	began := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	from, to := began.Add(r.Arrangement.Lead), began.Add(r.Arrangement.Lead+r.Arrangement.Span)
	r.Servers.Apart, r.Servers.Restarted = true, []string{"n2 at noon"}
	r.Servers.Clocks = []fanouttest.ClockReading{{At: began, Ahead: []float64{0.001, -0.002, 0}, Unknown: []float64{0.0005, 0.0005, 0.0005}}}
	r.Limits.Use = &fanouttest.MachineUse{CPUMax: "200000 100000", Usable: 2, NodeCores: 16}
	for i, name := range []string{"loader", "n1", "n2", "n3"} {
		r.Servers.Use = append(r.Servers.Use, fanouttest.PlaceUse{Process: fanouttest.ProcessUse{Process: name}, Machine: fanouttest.MachineUse{CPUMax: "max 100000", NodeCores: 16, Usable: 16}})
		if i > 0 {
			r.Servers.Members = append(r.Servers.Members, fanouttest.MemberAbout{Machine: "machine of " + name, Node: "node-" + name, MachineType: "c3d-highmem-8", Program: fanouttest.File{SHA256: "sum of " + name}})
			r.Servers.DiskUse = append(r.Servers.DiskUse, fanouttest.DiskUse{Disk: "/data, ext4 on /dev/sdb", Device: "sdb"})
		}
	}
	r.ServerCores, r.ServerCoresHigh, r.Servers.Use[3].Process.PeakCores = 5, 3, 3.5
	writes := int64(0)
	for at := from.Add(-10 * time.Second); !at.After(to.Add(10 * time.Second)); at = at.Add(time.Second) {
		seconds := at.Sub(from).Seconds()
		switch {
		case at.Before(from) || at.After(to):
			writes += 90000
		case at.Equal(from.Add(time.Minute)):
			writes += 2295
		default:
			writes += 100
		}
		for i := range r.Servers.DiskUse {
			disk := &r.Servers.DiskUse[i]
			disk.Marks = append(disk.Marks, fanouttest.DiskMark{At: at, DiskCounts: fanouttest.DiskCounts{Writes: writes * int64(1+i)}})
			disk.Syncs = append(disk.Syncs, fanouttest.TimedSync{At: at, Seconds: 0.0016})
		}
		for i := range r.Servers.Use {
			machine := &r.Servers.Use[i].Machine
			machine.Marks = append(machine.Marks, fanouttest.MachineMark{At: at, Container: seconds, Node: 5 * seconds})
		}
		if done := to.Add(-3 * time.Second); !at.After(done) {
			r.Limits.Use.Marks = append(r.Limits.Use.Marks, fanouttest.MachineMark{At: at, Container: 0.5 * seconds})
		}
	}
	dir := t.TempDir()
	rec := &Record{Result: r, Loaded: &fanouttest.Loaded{Began: began}}
	rec.window = &fanouttest.Window{Arrangement: r.Arrangement}
	summary, _ := rec.Judge(runProcesses, dir)
	for _, want := range []string{
		"machine of the loader and the replica: c3d-standard-8, node-7",
		"n2: c3d-highmem-8 node-n2, nats-server v2, git commit b, its program's sha256 sum of n2",
		"the servers run on 3 machines, apart from the loader's: true",
		"A SERVER ABOVE 3 CORES IN ITS BUSIEST SECOND: n3 3.50\n",
		"servers' CPU in the busiest second of each: n1 0.00, n2 0.00, n3 3.50, of the 5 cores that each may use",
		"A SERVER RESTARTED BETWEEN ITS START AND THE END OF THE RUN: n2 at noon",
		"the machine 5.00 cores, of which it and the replica took 1.50 and everything else 3.50",
		"the machine 5.00 cores, of which it took 1.00 and everything else 4.00",
		"the machine of n3 at 31.2%",
		"replica's CPU: at most 25.0% of its limit, in the minute from 12:0", " of 2 minutes",
		`disk of n1 in the window: /data, ext4 on /dev/sdb, device "sdb"`,
		"median 1.60 ms, p99 1.60 ms, most 1.60 ms over 121",
		"its busiest second of writes is 50% of 4590 (the smaller machine), 25% of 9180 (measured)",
		"its busiest second of writes is 100% of 4590 (the smaller machine), 50% of 9180 (measured)",
		"all of the servers' disks together: 710 writes/s (busiest second 13770)",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the summary lacks %q:\n%s", want, summary)
		}
	}
	if clocks := rec.Clocks(); !strings.HasPrefix(clocks, "D, by which two of the machines' clocks can have differed: 4.00 ms at most, over 1 readings") || !strings.HasPrefix(summary, clocks+"\n") {
		t.Errorf("the clocks: %q, want 4 ms at the top of the summary:\n%s", clocks, summary)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back Result
	if err := json.Unmarshal(data, &back); err != nil || back.Servers.AllDisks.Writes.Most != 6*2295 || len(back.Servers.DiskUse)+len(back.Servers.Use[1].Machine.Marks) != 0 || len(rec.Result.Servers.DiskUse) != 3 || len(rec.Result.Servers.Use[1].Machine.Marks) == 0 {
		t.Fatalf("result.json: %+v, %v; want the busiest second, and the raw readings in the record alone", back.Servers.AllDisks, err)
	}
	table := unpacked(t, filepath.Join(dir, "disks.tsv.gz"))
	if lines := strings.Split(strings.TrimSpace(table), "\n"); len(lines) != 141 || !strings.HasPrefix(lines[70], "2026-12-30T12:01:00.000Z\t60.0\t13770\t2295\t") {
		t.Fatalf("the seconds of the disks: %d lines, of which one is %q; want 141 with the busiest second in its place", len(lines), lines[min(70, len(lines)-1)])
	}
}

func unpacked(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	packed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(packed)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestOnlyAMeasuredLoadIsPlayedShort(t *testing.T) {
	a, err := Arrange("burst", true, 5*time.Second)
	if err != nil || !a.Short || !a.JudgeQuiet || a.Span != 5*time.Second || a.Lead != 5*time.Second {
		t.Fatalf("a short play of a burst: %+v, %v; want 5 s of it with its quiet copies judged", a, err)
	}
	if a, err := Arrange("burst", false, 0); err != nil || a.Short || a.JudgeQuiet {
		t.Fatalf("a burst: %+v, %v; want it whole", a, err)
	}
	for _, c := range []struct {
		name  string
		short time.Duration
	}{{"burst", -time.Second}, {fanouttest.Smoke, time.Second}, {"no such load", 0}} {
		if a, err := Arrange(c.name, false, c.short); err == nil {
			t.Errorf("%s played for %s: %+v, want an error", c.name, c.short, a)
		}
	}
}

func TestTheServersArchiveIsRefusedUnderAnotherChecksum(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "server.tar.gz")
	file, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	packed := gzip.NewWriter(file)
	entries := tar.NewWriter(packed)
	const program = "a server"
	for name, body := range map[string]string{"release/LICENSE": "text", "release/nats-server": program} {
		if err := entries.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o755, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := entries.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(entries.Close(), packed.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	is, err := fanouttest.HashFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	for _, sum := range []string{is.SHA256, ""} {
		path, err := UnpackServer(archive, sum, t.TempDir())
		if err != nil {
			t.Fatalf("the archive under the checksum %q: %v", sum, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != program {
			t.Fatalf("the unpacked server holds %q, %v; want %q", got, err, program)
		}
	}
	dir := t.TempDir()
	if path, err := UnpackServer(archive, strings.Repeat("0", 64), dir); err == nil || !strings.Contains(err.Error(), is.SHA256) {
		t.Fatalf("an archive of another checksum gave %q, %v; want an error with its own", path, err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("a refused archive left %v, %v; want nothing unpacked", left, err)
	}
}

func TestWriteKeepsTheSummaryAndTheRecordInTheOutputs(t *testing.T) {
	r := boundRun(fanouttest.Arrangement{Name: fanouttest.Smoke, Sets: 1})
	_ = r.Settle(runProcesses)
	dir := t.TempDir()
	summary, err := Write(r, dir)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	text, err := os.ReadFile(filepath.Join(dir, "summary.txt"))
	if err != nil || string(text) != summary || !strings.HasPrefix(summary, "pace PASS") {
		t.Fatalf("summary.txt %q, %v; want the summary Write gave, %q", text, err, summary)
	}
	data, err := os.ReadFile(filepath.Join(dir, "result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var back Result
	if err := json.Unmarshal(data, &back); err != nil || back.Outcome != Passed || back.Limits.Before.CPUMax != "200000 100000" {
		t.Fatalf("result.json reads back as %+v, %v; want the passed smoke with its bound", back, err)
	}
}

func TestTheSummaryCountsTheRequestsWithoutAnAnswerAlsoWhereThereWereNone(t *testing.T) {
	const none = "requests without an answer: 0 waits, the longest 0.00 s; 0 requests ended at their limit; 0 new starts of a log reader, 0 unknown errors; 0 reads of an owner's key after a refusal or a wait"
	if got := unansweredSummary(make([]fanouttest.SliceRun, 8)); got != none {
		t.Errorf("a run whose every request was answered: %q, want %q", got, none)
	}
	const some = "requests without an answer: 2 waits, the longest 3.50 s; 1 requests ended at their limit; 1 new starts of a log reader, 1 unknown errors; 5 reads of an owner's key after a refusal or a wait"
	runs := []fanouttest.SliceRun{
		{OwnerReads: 2, Notes: []fanouttest.Note{{Kind: unanswered.Limit, Took: 9e9}, {Kind: unanswered.Waited, Took: 35e8}, {Kind: unanswered.Restarted}}},
		{OwnerReads: 3, Notes: []fanouttest.Note{{Kind: unanswered.Unknown}, {Kind: unanswered.Waited, Took: 1e9}}},
	}
	if got := unansweredSummary(runs); got != some {
		t.Errorf("two slices' waits: %q, want %q", got, some)
	}
}
