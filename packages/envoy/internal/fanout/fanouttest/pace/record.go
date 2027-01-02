package pace

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/route"
)

// Record is what a run did, before any rule judges it: its settings and use in Result, and the raw
// times. Beside the staged day, it can be judged again by another build's rules, also once the streams are gone.
// Lists are the entries by which the read service wrote the day's list changes.
type Record struct {
	Result  Result                  `json:"result"`
	Loaded  *fanouttest.Loaded      `json:"loaded"`
	Known   map[string]int64        `json:"known"`
	Stored  []fanouttest.StoredCopy `json:"stored"`
	Lists   []fanouttest.StoredList `json:"lists,omitempty"`
	Read    bool                    `json:"read"`
	LogRead bool                    `json:"log_read,omitempty"`

	window *fanouttest.Window
	hosts  *fanouttest.Hosts
	stop   *fanouttest.ServerStop
}

// ReadHosts takes the records of the load driver in dirs, one for each of its shares, by which Judge then tells
// each session's rights, and what its host got and when. Only a play beside services has such a driver.
func (rec *Record) ReadHosts(dirs []string) (err error) {
	if !rec.Result.StoresOnly {
		return errors.New("the record is that of a run with the harness's own replica, whose sessions no load driver plays")
	}
	rec.hosts, err = fanouttest.ReadHosts(dirs)
	return err
}

func (rec *Record) findLists(decoder route.ListDecoder) (err error) {
	if len(rec.Lists) != 0 {
		_, err = rec.window.FindLists(rec.Loaded, decoder, rec.Lists)
	}
	return err
}

// NoteStop takes which server was stopped during the load, when, and when it was back, as
// "<name>,<RFC 3339>,<RFC 3339>", for Judge to tell how many copies were late after it. A stop outside the load is
// refused, since it would show none.
func (rec *Record) NoteStop(told string) error {
	parts := strings.Split(told, ",")
	if len(parts) != 3 || parts[0] == "" {
		return fmt.Errorf("%q is no server's stop: want its name, when it was stopped and when it was back, with a comma between them", told)
	}
	at, atErr := time.Parse(time.RFC3339, parts[1])
	back, backErr := time.Parse(time.RFC3339, parts[2])
	if err := errors.Join(atErr, backErr); err != nil {
		return fmt.Errorf("the stop of %s: %w", parts[0], err)
	}
	switch l := rec.Loaded; {
	case !back.After(at):
		return fmt.Errorf("the stop of %s: it was back at %s, which is not after %s", parts[0], parts[2], parts[1])
	case l == nil || at.Before(l.Began) || at.After(l.Ended):
		return fmt.Errorf("the stop of %s: no load was played at %s", parts[0], parts[1])
	}
	rec.stop = &fanouttest.ServerStop{Server: parts[0], At: at, Back: back}
	return nil
}

const recordName = "record.json.gz"

// Write writes the record to record.json.gz in dir.
func (rec *Record) Write(dir string) error {
	var err error
	return errors.Join(writePacked(filepath.Join(dir, recordName), func(w io.Writer) { err = json.NewEncoder(w).Encode(rec) }), err)
}

// OpenRecord reads the record at path, and its window from the staged day at replay, which has to be the file that
// was played. It judges by this build's rules: by its bars of the arrangement, and by where it finds the day's list
// changes, and each session's first entry, among the entries that the record holds, which lists reads. Without these
// the record keeps the places that its own build found. It refuses a record whose load this build would make
// otherwise, or would not play beside services.
func OpenRecord(path, replay string, lists route.ListDecoder) (*Record, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	packed, err := gzip.NewReader(bufio.NewReaderSize(file, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("unpack the record %s: %w", path, err)
	}
	rec := &Record{}
	if err := json.NewDecoder(packed).Decode(rec); err != nil {
		return nil, fmt.Errorf("read the record %s: %w", path, err)
	}
	if l := rec.Loaded; l != nil && l.Shared != rec.Result.StoresOnly {
		return nil, fmt.Errorf("the record %s says both that it was played beside services and that it was not", path)
	}
	played := rec.Result.Replay
	if given, err := fanouttest.HashFile(replay); err != nil {
		return nil, err
	} else if given.SHA256 != played.SHA256 {
		return nil, fmt.Errorf("the record %s was made with a staged day of the sha256 %q, and that of %s is %s", path, played.SHA256, replay, given.SHA256)
	}
	now, err := fanouttest.ArrangementOf(rec.Result.Arrangement.Name)
	if err != nil {
		return nil, err
	}
	if rec.Result.Arrangement.Short {
		now = now.Cut(rec.Result.Arrangement.Span)
	}
	loadOf := func(a fanouttest.Arrangement) fanouttest.Arrangement {
		a.Bars, a.ReadBar, a.JudgeQuiet, a.OldBlocks, a.NoTimeBar = "", 0, false, false, ""
		return a
	}
	if then := rec.Result.Arrangement; loadOf(then) != loadOf(now) {
		return nil, fmt.Errorf("the record %s is of %+v, and this build's %s is %+v", path, then, now.Name, now)
	}
	if rec.Result.StoresOnly {
		if err := RequirePlayable(now); err != nil {
			return nil, fmt.Errorf("the record %s is of a play beside services: %w", path, err)
		}
	}
	now.JudgeQuiet = now.JudgeQuiet || rec.Result.Arrangement.JudgeQuiet
	rec.Result.Arrangement = now
	if rec.window, err = readWindow(replay, now); err != nil {
		return nil, err
	}
	return rec, rec.findLists(lists)
}

func (rec *Record) clocks(s *Servers) (apart time.Duration) {
	if !s.Apart {
		s.ClocksApart, s.ClocksGap = 0, 0
		return 0
	}
	apart = fanouttest.ClocksApart(s.Clocks)
	if s.ClocksApart = apart.Seconds(); rec.Loaded != nil {
		s.ClocksGap = s.clocksGap(rec.Loaded.Began, rec.Loaded.Ended).Seconds()
	}
	return apart
}

// Clocks says how far the clocks of the run's machines can have differed, for a reader who should know it
// before any share of late copies. It is empty for a run on one machine.
func (rec *Record) Clocks() string {
	s := rec.Result.Servers
	rec.clocks(&s)
	return s.clocksLine()
}

// Judge judges the record, writes summary.txt, result.json and the tables of the times to dir, and gives
// the summary. The error is Settle's, or that of a file.
func (rec *Record) Judge(processes []string, dir string) (string, error) {
	r := rec.Result
	if r.LogServers != nil {
		own := *r.LogServers
		r.LogServers = &own
	}
	var copies []fanouttest.JudgedCopy
	apart := rec.clocks(&r.Servers)
	if rec.Read {
		terms := fanouttest.Terms{Apart: apart, NoClocks: r.Servers.lacksClocks() != "", OneLeader: r.Servers.Leads.oneLeader(), LogRead: rec.LogRead, Hosts: rec.hosts, Stop: rec.stop}
		if r.Signal != nil {
			terms.ByHand = r.Signal.At
		}
		r.Judged, copies = fanouttest.Judge(rec.window, rec.Loaded, r.Run, rec.Stored, rec.Known, terms)
	}
	if r.Arrangement.Short {
		if stop := r.Judged.Stop; stop != nil {
			r.Judged.Stop = &fanouttest.ServerStop{Server: stop.Server, At: stop.At, Back: stop.Back}
		}
		if t := r.Judged.HostTimes; t != nil {
			r.Judged.HostTimes = &fanouttest.HostTimes{Lateness: fanouttest.Lateness{Sessions: t.Sessions, Copies: t.Copies}, Never: t.Never, NotThere: t.NotThere, Behind: t.Behind}
		}
		if b := r.Judged.Returns; b != nil {
			r.Judged.Returns = &fanouttest.Returns{Sessions: b.Sessions, Never: b.Never, NotBack: b.NotBack, NotAway: b.NotAway, Early: b.Early}
		}
		r.Judged = fanouttest.Judged{Copies: r.Judged.Copies, Lead: r.Judged.Lead, Lost: r.Judged.Lost, EndedBefore: r.Judged.EndedBefore, OfOthers: r.Judged.OfOthers, Away: r.Judged.Away, Lists: r.Judged.Lists, KnownFault: r.Judged.KnownFault, Hosts: r.Judged.Hosts, HostTimes: r.Judged.HostTimes, Returns: r.Judged.Returns, Stop: r.Judged.Stop, Messages: r.Judged.Messages, Sent: fanouttest.Lateness{Copies: r.Judged.Sent.Copies}, Logged: fanouttest.Lateness{Copies: r.Judged.Logged.Copies}}
	}
	if rec.Loaded != nil && !r.StoresOnly {
		from, to := r.Run.Started, r.Run.Started.Add(time.Duration(r.Run.Seconds*float64(time.Second)))
		if r.Arrangement.Paced {
			from = rec.Loaded.Began.Add(r.Arrangement.Lead)
			to = from.Add(r.Arrangement.Span)
		}
		for _, s := range r.sets() {
			s.over(from, to, r.Arrangement.Paced)
			if err := s.writeSeconds(dir, from); err != nil {
				return "", err
			}
		}
		if r.Limits.Use != nil {
			ran := to
			if until := r.Limits.Use.Until(); until.Before(to) {
				ran = until
			}
			r.Limits.Minutes = r.Limits.Use.Minutes(from, ran)
			r.Limits.WindowCores, _ = r.Limits.Use.CoresOver(from, ran)
		}
	}
	for _, s := range r.sets() {
		if l := s.Leads; l != nil && l.Play != nil && l.Play.Has(bus.Stream) {
			leads := *l
			leads.ReadersAtEnd = fanouttest.ReadersAtEnd(*l.Play, r.Run, s.restarted)
			s.Leads = &leads
		}
	}
	if r.Filling != nil {
		r.Filling = r.Filling.CountOldBlocks(rec.window, r.Servers.Leads.mailboxLeader())
	}
	settled := r.Settle(processes)
	if rec.Read {
		if err := writeTimes(dir, rec.window, rec.Loaded, r.Run, copies); err != nil {
			return "", err
		}
		if rec.hosts != nil {
			if err := writeUnreached(dir, copies); err != nil {
				return "", err
			}
		}
	}
	r.withoutRaw()
	summary, err := Write(r, dir)
	return summary, errors.Join(settled, err)
}

func (s Servers) restarted(server string) bool {
	return slices.ContainsFunc(slices.Concat(s.Restarted, s.Ended), func(of string) bool { return strings.HasPrefix(of, server) })
}

func (r *Result) withoutRaw() {
	r.Run.LogTimes, r.Run.Writes, r.Run.RowWrites, r.Run.Slices = nil, nil, nil, slices.Clone(r.Run.Slices)
	for _, s := range r.sets() {
		s.Use, s.DiskUse = slices.Clone(s.Use), nil
		for i := range s.Use {
			s.Use[i].Machine.Marks, s.Use[i].Process.Reads = nil, nil
		}
	}
	for i := range r.Run.Slices {
		r.Run.Slices[i].Reads, r.Run.Slices[i].Passed = nil, nil
	}
	if r.Filling != nil {
		filling := *r.Filling
		filling.Newest, filling.Firsts = nil, nil
		if filling.After != nil {
			after := *filling.After
			after.Bytes, after.Cached = nil, nil
			filling.After = &after
		}
		r.Filling = &filling
	}
	if r.Limits.Use != nil {
		use := *r.Limits.Use
		use.Marks = nil
		r.Limits.Use = &use
	}
}

func (s *Servers) over(from, to time.Time, paced bool) {
	s.Cores, s.Minutes, s.MemberMinutes, s.Disks, s.ReadBytes = nil, nil, nil, nil, nil
	for i, use := range s.Use {
		var cores PlaceCores
		cores.Container, cores.Machine = use.Machine.CoresOver(from, to)
		s.Cores = append(s.Cores, cores)
		if read, ok := use.Process.ReadOver(from, to); ok && i > 0 {
			s.ReadBytes = append(s.ReadBytes, read)
		}
		if !paced {
			continue
		}
		minutes := use.Machine.Minutes(from, to)
		if i == 0 {
			s.Minutes = minutes
		} else if s.Apart {
			s.MemberMinutes = append(s.MemberMinutes, minutes)
		}
	}
	for _, disk := range s.DiskUse {
		s.Disks = append(s.Disks, disk.Over(from, to))
	}
	s.AllDisks = fanouttest.Together(s.ownDisks()).Over(from, to)
}

func (s *Servers) ownDisks() []fanouttest.DiskUse {
	var own []fanouttest.DiskUse
	seen := map[string]bool{}
	for i, disk := range s.DiskUse {
		if at := s.Members[i].Machine + " " + disk.Device; !seen[at] {
			seen[at] = true
			own = append(own, disk)
		}
	}
	return own
}

func (s *Servers) writeSeconds(dir string, from time.Time) error {
	name := "disks.tsv.gz"
	if s.OfLog {
		name = "log-disks.tsv.gz"
	}
	return writePacked(filepath.Join(dir, name), func(out io.Writer) {
		fmt.Fprint(out, "until\tseconds_after_the_windows_start\twrites_of_all")
		for i := range s.DiskUse {
			for _, column := range []string{"writes", "flushes", "reads", "written_bytes", "write_ms", "sync_median_ms", "sync_most_ms"} {
				fmt.Fprintf(out, "\t%s_%s", s.name(i), column)
			}
		}
		fmt.Fprintln(out)
		all := fanouttest.Together(s.ownDisks())
		for i := 1; i < len(all.Marks); i++ {
			began, ended := all.Marks[i-1].At, all.Marks[i].At
			first, last := began.Add(-100*time.Millisecond), ended.Add(100*time.Millisecond)
			fmt.Fprintf(out, "%s\t%.1f\t%.0f", ended.UTC().Format("2006-01-02T15:04:05.000Z"), ended.Sub(from).Seconds(), all.Over(first, last).Writes.Mean)
			for _, disk := range s.DiskUse {
				did := disk.Over(first, last)
				fmt.Fprintf(out, "\t%.0f\t%.0f\t%.0f\t%.0f\t%.3f\t%.3f\t%.3f", did.Writes.Mean, did.Flushes.Mean, did.Reads.Mean, did.Written.Mean, 1e3*did.WriteSeconds, 1e3*did.Syncs.Median, 1e3*did.Syncs.Most)
			}
			fmt.Fprintln(out)
		}
	})
}

func writeTimes(dir string, w *fanouttest.Window, l *fanouttest.Loaded, run fanouttest.ReplicaRun, copies []fanouttest.JudgedCopy) error {
	flag := func(on bool) int {
		if on {
			return 1
		}
		return 0
	}
	err := writePacked(filepath.Join(dir, "copies.tsv.gz"), func(w io.Writer) {
		fmt.Fprintln(w, "session\tslice\tmailbox_seq\tlog_seq\tmessage_stored_ns\tcopy_stored_ns\tlead\tflooded\tleft_out\tomitted\theld\tbehind_quiet_when_stored\tbehind_quiet_when_had\tsent_ns\tanswered_ns\tquiet\tready_ns\thost_ns\twaited")
		for _, c := range copies {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", c.Session, c.Slice, c.Seq, c.LogSeq, c.LogTime, c.StoredAt, flag(c.Lead), flag(c.Flooded), flag(c.LeftOut), flag(c.Omitted), flag(c.Held), flag(c.BehindQuiet[slices.Index(fanouttest.BehindReadings[:], fanouttest.WhenStored)]), flag(c.BehindQuiet[slices.Index(fanouttest.BehindReadings[:], fanouttest.WhenHad)]), c.WrittenAt, c.AnsweredAt, flag(c.Quiet), c.ReadyAt, c.HostAt, flag(c.Waited))
		}
	})
	if err != nil {
		return err
	}
	return writePacked(filepath.Join(dir, "messages.tsv.gz"), func(out io.Writer) {
		fmt.Fprintf(out, "log_seq\tset\tsent_ns_after_%d\tstored_ns", run.Started.UnixNano())
		for _, s := range run.Slices {
			fmt.Fprintf(out, "\tslice_%d_had_ns", s.Slice)
		}
		fmt.Fprintln(out)
		began := l.Began.Sub(run.Started).Nanoseconds()
		l.EachSeq(w.Arrangement.Sets, func(i, set int, seq uint64) {
			fmt.Fprintf(out, "%d\t%d\t", seq, set)
			if i < len(l.Sent) {
				fmt.Fprint(out, began+l.Sent[i])
			}
			at := int(seq - run.TimesFrom)
			cell(out, run.LogTimes, at)
			for _, s := range run.Slices {
				cell(out, s.Reads, at)
			}
			fmt.Fprintln(out)
		})
	})
}

func writeUnreached(dir string, copies []fanouttest.JudgedCopy) error {
	return writePacked(filepath.Join(dir, "unreached.tsv.gz"), func(out io.Writer) {
		fmt.Fprintln(out, "session\tslice\tmailbox_seq\tlog_seq\tcopy_stored_ns\tgone")
		for _, c := range copies {
			if c.HostAt == 0 {
				fmt.Fprintf(out, "%s\t%d\t%d\t%d\t%d\t%t\n", c.Session, c.Slice, c.Seq, c.LogSeq, c.StoredAt, c.Gone)
			}
		}
	})
}

func cell(out io.Writer, times []int64, at int) {
	fmt.Fprint(out, "\t")
	if at >= 0 && at < len(times) {
		fmt.Fprint(out, times[at])
	}
}

func writePacked(path string, rows func(io.Writer)) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	packed := gzip.NewWriter(file)
	table := bufio.NewWriterSize(packed, 1<<20)
	rows(table)
	return errors.Join(table.Flush(), packed.Close(), file.Close())
}
