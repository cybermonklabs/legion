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
	loadOf := func(a fanouttest.Arrangement) fanouttest.Arrangement {
		a.Bars, a.ReadBar = "", 0
		return a
	}
	if then := rec.Result.Arrangement; loadOf(then) != loadOf(now) {
		return nil, fmt.Errorf("the record %s is of %+v, and this build's %s is %+v", path, then, now.Name, now)
	}
	rec.Result.Arrangement = now
	rec.window, err = readWindow(replay, now)
	return rec, err
}

// Judge judges the record, writes summary.txt, result.json and the tables of the times to dir, and gives
// the summary. The error is Settle's, or that of a file.
func (rec *Record) Judge(processes []string, dir string) (string, error) {
	r := rec.Result
	var copies []fanouttest.JudgedCopy
	if rec.Read {
		r.Judged, copies = fanouttest.Judge(rec.window, rec.Loaded, r.Run, rec.Stored, rec.Known)
	}
	if rec.Loaded != nil {
		from, to := r.Run.Started, r.Run.Started.Add(time.Duration(r.Run.Seconds*float64(time.Second)))
		if r.Arrangement.Paced {
			from = rec.Loaded.Began.Add(r.Arrangement.Lead)
			to = from.Add(r.Arrangement.Span)
			r.Servers.Minutes = r.Servers.Use.Machine.Minutes(from, to)
		}
		if r.Limits.Use != nil {
			r.Limits.Minutes = r.Limits.Use.Minutes(from, to)
		}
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

func (r *Result) withoutRaw() {
	r.Run.LogTimes, r.Run.Slices, r.Servers.Use.Machine.Marks = nil, slices.Clone(r.Run.Slices), nil
	for i := range r.Run.Slices {
		r.Run.Slices[i].Reads = nil
	}
	if r.Limits.Use != nil {
		use := *r.Limits.Use
		use.Marks = nil
		r.Limits.Use = &use
	}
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
		fmt.Fprintln(w, "session\tslice\tmailbox_seq\tlog_seq\tmessage_stored_ns\tcopy_stored_ns\tlead\tflooded\tleft_out\tomitted\theld")
		for _, c := range copies {
			fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", c.Session, c.Slice, c.Seq, c.LogSeq, c.LogTime, c.StoredAt, flag(c.Lead), flag(c.Flooded), flag(c.LeftOut), flag(c.Omitted), flag(c.Held))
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
