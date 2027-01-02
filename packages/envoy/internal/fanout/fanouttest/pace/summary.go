package pace

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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
		if j.Returns != nil && !a.Short {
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
		switch {
		case unknown != "":
			line("FROM THE LOG TO THE HOST: NO RESULT, since %s", unknown)
		case r.Arrangement.Short:
			line("FROM THE LOG TO THE HOST: %d copies to %d sessions that were there can be judged. A short play shows none of their times", t.Copies, t.Sessions)
		default:
			line("FROM THE LOG TO THE HOST: %d of %d copies, %.2f%%, were at their host within %s of when the log stored their messages (median %.3f s, p99 %.3f s, most %.3f s, without the %d that never came), for %d sessions that were there", t.Copies-t.Late, t.Copies, 100*(1-t.Share()), fanouttest.CopyWithin, t.Median, t.P99, t.Most, t.Never, t.Sessions)
		}
		line("  not in it: %d copies whose session was not signed in, had no list yet, or ended within %s, and %d whose session still got mail from before its sign-in", t.NotThere, fanouttest.CopyWithin, t.Behind)
	}
	if b := j.Returns; b != nil {
		switch {
		case unknown != "":
			line("AFTER THE RETURN: NO RESULT, since %s", unknown)
		case r.Arrangement.Short:
			line("AFTER THE RETURN: %d sessions for which mail waited came back and can be judged. A short play shows none of their times", b.Sessions)
		default:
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
	j, by := r.Judged, "the log and the mailboxes alone"
	if j.HostTimes != nil || j.Returns != nil {
		by = "the log, the mailboxes and the driver's record"
	}
	line("PLAYED BESIDE SERVICES THAT RAN ALREADY, and judged by %s. NOT MEASURED: %s", by, strings.Join(r.NotMeasured, "; "))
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
		if l.Waited > 0 {
			line("mail on a session's own names from before its first entry, which waited in the log for it: %d copies are owed, and no time from the log counts them", l.Waited)
		}
		if t := j.WaitedTimes; t != nil && t.Copies > 0 {
			line("  from when the log stored that entry to when the mailbox stored the copy, without a bar: %d copies, median %.3f s, p99 %.3f s, longest %.3f s, that of %d for %s", t.Copies, t.Median, t.P99, t.Most, t.LogSeq, t.Session)
		}
		if t := j.WaitedTimes; t != nil && t.Unknown > 0 {
			line("  how long %d of them took cannot be told, since the record lacks when the log stored their session's first entry", t.Unknown)
		}
		if f := j.KnownFault; f.Copies+f.Gaps > 0 {
			line("KNOWN FAULT OF FAN-OUT, no miss for now: %d copies and %d gaps for mail on a new session's topics or to its subagents, from before its first entry. Nobody is owed them", f.Copies, f.Gaps)
			for _, example := range f.Examples {
				line("  %s", example)
			}
		}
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
