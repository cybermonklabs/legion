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

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// Record is what a run did, before any rule judges it: its settings and use in Result, and the raw
// times. Beside the staged day, it can be judged again by another build's rules.
type Record struct {
	Result Result                  `json:"result"`
	Loaded *fanouttest.Loaded      `json:"loaded"`
	Known  map[string]int64        `json:"known"`
	Stored []fanouttest.StoredCopy `json:"stored"`
	// Read says that Stored is all that the mailboxes held.
	Read bool `json:"read"`
	// LogRead says that the times of the log in Result.Run go on to the last message that it held when a run
	// that was stopped had ended.
	LogRead bool `json:"log_read,omitempty"`

	window *fanouttest.Window
}

const recordName = "record.json.gz"

// Write writes the record to record.json.gz in dir.
func (rec *Record) Write(dir string) error {
	var err error
	return errors.Join(writePacked(filepath.Join(dir, recordName), func(w io.Writer) { err = json.NewEncoder(w).Encode(rec) }), err)
}

// OpenRecord reads the record at path, and its window from the staged day at replay. It judges by this
// build's bars of the arrangement, and refuses a record whose load this build would make otherwise.
func OpenRecord(path, replay string) (*Record, error) {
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
	now, err := fanouttest.ArrangementOf(rec.Result.Arrangement.Name)
	if err != nil {
		return nil, err
	}
	if rec.Result.Arrangement.Short {
		now = now.Cut(rec.Result.Arrangement.Span)
	}
	loadOf := func(a fanouttest.Arrangement) fanouttest.Arrangement {
		a.Bars, a.ReadBar, a.JudgeQuiet = "", 0, false
		return a
	}
	if then := rec.Result.Arrangement; loadOf(then) != loadOf(now) {
		return nil, fmt.Errorf("the record %s is of %+v, and this build's %s is %+v", path, then, now.Name, now)
	}
	now.JudgeQuiet = rec.Result.Arrangement.JudgeQuiet
	rec.Result.Arrangement = now
	rec.window, err = readWindow(replay, now)
	return rec, err
}

func (s *Servers) clocksApart() time.Duration {
	if !s.Apart {
		return 0
	}
	return fanouttest.ClocksApart(s.Clocks)
}

func (s *Servers) lacksClocks() bool { return s.Apart && len(s.Clocks) == 0 }

// Clocks says how far the clocks of the run's machines can have differed, for a reader who should know it
// before any share of late copies. It is empty for a run on one machine.
func (rec *Record) Clocks() string {
	s := rec.Result.Servers
	s.ClocksApart = s.clocksApart().Seconds()
	return s.clocksLine()
}

// Judge judges the record, writes summary.txt, result.json and the tables of the times to dir, and gives
// the summary. The error is Settle's, or that of a file.
func (rec *Record) Judge(processes []string, dir string) (string, error) {
	r := rec.Result
	var copies []fanouttest.JudgedCopy
	apart := r.Servers.clocksApart()
	r.Servers.ClocksApart = apart.Seconds()
	if rec.Read {
		terms := fanouttest.Terms{Apart: apart, NoClocks: r.Servers.lacksClocks(), OneLeader: r.Servers.Leads.oneLeader(), LogRead: rec.LogRead}
		if r.Signal != nil {
			terms.ByHand = r.Signal.At
		}
		r.Judged, copies = fanouttest.Judge(rec.window, rec.Loaded, r.Run, rec.Stored, rec.Known, terms)
	}
	if r.Arrangement.Short {
		r.Judged = fanouttest.Judged{Copies: r.Judged.Copies, Lead: r.Judged.Lead, Lost: r.Judged.Lost, EndedBefore: r.Judged.EndedBefore, Messages: r.Judged.Messages, Logged: fanouttest.Lateness{Copies: r.Judged.Logged.Copies}}
	}
	if rec.Loaded != nil {
		from, to := r.Run.Started, r.Run.Started.Add(time.Duration(r.Run.Seconds*float64(time.Second)))
		if r.Arrangement.Paced {
			from = rec.Loaded.Began.Add(r.Arrangement.Lead)
			to = from.Add(r.Arrangement.Span)
		}
		r.Servers.over(from, to, r.Arrangement.Paced)
		if r.Limits.Use != nil {
			ran := to
			if until := r.Limits.Use.Until(); until.Before(to) {
				ran = until
			}
			r.Limits.Minutes = r.Limits.Use.Minutes(from, ran)
			r.Limits.WindowCores, _ = r.Limits.Use.CoresOver(from, ran)
		}
		if err := r.Servers.writeSeconds(dir, from); err != nil {
			return "", err
		}
	}
	if l := r.Servers.Leads; l != nil && l.Play != nil {
		leads := *l
		leads.ReadersAtEnd = fanouttest.ReadersAtEnd(*l.Play, r.Run, r.Servers.restarted)
		r.Servers.Leads = &leads
	}
	if r.Filling != nil {
		r.Filling = r.Filling.CountOldBlocks(rec.window, r.Servers.Leads.mailboxLeader())
	}
	settled := r.Settle(processes)
	if rec.Read {
		if err := writeTimes(dir, rec.window, rec.Loaded, r.Run, copies); err != nil {
			return "", err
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
	r.Servers.Use, r.Servers.DiskUse = slices.Clone(r.Servers.Use), nil
	for i := range r.Servers.Use {
		r.Servers.Use[i].Machine.Marks, r.Servers.Use[i].Process.Reads = nil, nil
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

// over measures the machines and the servers' disks from from to to.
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

// ownDisks are the servers' disks, of which one that several servers write to counts once.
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

// writeSeconds writes disks.tsv.gz: for each second of the servers' disks, from their start on, how many
// writes all of them made, and what each did. from is when the window began.
func (s *Servers) writeSeconds(dir string, from time.Time) error {
	return writePacked(filepath.Join(dir, "disks.tsv.gz"), func(out io.Writer) {
		fmt.Fprint(out, "until\tseconds_after_the_windows_start\twrites_of_all")
		for i := range s.DiskUse {
			for _, column := range []string{"writes", "flushes", "reads", "written_bytes", "write_ms", "sync_median_ms", "sync_most_ms"} {
				fmt.Fprintf(out, "\tn%d_%s", i+1, column)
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

// writeTimes writes copies.tsv.gz, one line for each stored copy of a message of the load, and
// messages.tsv.gz, one line for each message in each set: when the loader sent it, when the log stored
// it and, for a load that keeps the day's pace, when each slice had it. The times of the latter are in
// nanoseconds after the start of the replica's run, and empty where the record has none.
func writeTimes(dir string, w *fanouttest.Window, l *fanouttest.Loaded, run fanouttest.ReplicaRun, copies []fanouttest.JudgedCopy) error {
	flag := func(on bool) int {
		if on {
			return 1
		}
		return 0
	}
	err := writePacked(filepath.Join(dir, "copies.tsv.gz"), func(w io.Writer) {
		fmt.Fprintln(w, "session\tslice\tmailbox_seq\tlog_seq\tmessage_stored_ns\tcopy_stored_ns\tlead\tflooded\tleft_out\tomitted\theld\tbehind_quiet_when_stored\tbehind_quiet_when_had\tsent_ns\tanswered_ns\tquiet\tready_ns")
		for _, c := range copies {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", c.Session, c.Slice, c.Seq, c.LogSeq, c.LogTime, c.StoredAt, flag(c.Lead), flag(c.Flooded), flag(c.LeftOut), flag(c.Omitted), flag(c.Held), flag(c.BehindQuiet[slices.Index(fanouttest.BehindReadings[:], fanouttest.WhenStored)]), flag(c.BehindQuiet[slices.Index(fanouttest.BehindReadings[:], fanouttest.WhenHad)]), c.WrittenAt, c.AnsweredAt, flag(c.Quiet), c.ReadyAt)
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
		for i, first := range l.Seqs {
			for set := range w.Arrangement.Sets {
				seq := first + uint64(set)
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
