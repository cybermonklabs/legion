package main

// loadgen upkeep-applied: the sums of one step's applied lines (upkeep.AppliedMessage), the line
// the search upkeep worker logs for each batch it commits (internal/dispatch/upkeep, batch.go).
// The comparison reports them for the head, a report and not a gate: of the batches' issue_text
// marks, those a later mark of the same issue followed within the batch, and the bytes of
// markdown the worker read for them. A base build has no such worker, so its step reports no
// batch.

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const (
	upkeepAppliedFileName = "upkeep-applied.json"
	// upkeepAppliedLog is the step's Dispatch log, which the report reads.
	upkeepAppliedLog = "dispatch.log"
	// upkeepAppliedMessage is the worker's line as Dispatch's text logger writes it: the message
	// holds spaces, so the logger quotes it.
	upkeepAppliedMessage = `msg="` + upkeep.AppliedMessage + `"`
)

// upkeepAppliedReport is a step's upkeep-applied.json: the count of applied lines in the step's
// Log, and the sums of their fields of the same names.
type upkeepAppliedReport struct {
	Log                     string `json:"log"`
	Batches                 int64  `json:"batches"`
	IssueTextMarks          int64  `json:"issue_text_marks"`
	SupersededMarks         int64  `json:"superseded_marks"`
	SupersededMarkdownBytes int64  `json:"superseded_markdown_bytes"`
}

// sumUpkeepApplied sums the applied lines of a Dispatch log. Dispatch logs in logfmt, and no value
// of this line holds a space, so a field is what is left and right of the first "=" of each word.
// A line that lacks a summed field, or holds one that is no whole number, is an error: a sum
// without it would read as a batch that superseded nothing.
func sumUpkeepApplied(log io.Reader) (upkeepAppliedReport, error) {
	var report upkeepAppliedReport
	sums := []struct {
		field string
		sum   *int64
	}{
		{"issue_text_marks", &report.IssueTextMarks},
		{"superseded_marks", &report.SupersededMarks},
		{"superseded_markdown_bytes", &report.SupersededMarkdownBytes},
	}
	sc := bufio.NewScanner(log)
	sc.Buffer(make([]byte, 0, 1<<16), 64<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(upkeepAppliedMessage)) {
			continue
		}
		for _, s := range sums {
			value, ok := logfmtField(line, s.field)
			v, err := strconv.ParseInt(string(value), 10, 64)
			if !ok || err != nil {
				return report, fmt.Errorf("line %d holds no whole %s: %s", n, s.field, line)
			}
			*s.sum += v
		}
		report.Batches++
	}
	return report, sc.Err()
}

// logfmtField is the value of field in a logfmt line whose values hold no space.
func logfmtField(line []byte, field string) ([]byte, bool) {
	for word := range bytes.FieldsSeq(line) {
		if key, value, ok := bytes.Cut(word, []byte("=")); ok && string(key) == field {
			return value, true
		}
	}
	return nil, false
}

func runUpkeepApplied(args []string) error {
	fs := flag.NewFlagSet("upkeep-applied", flag.ExitOnError)
	step := fs.String("step", "", "the step's directory, whose dispatch.log is read (required)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen upkeep-applied -step <step dir>")
		fmt.Fprintln(fs.Output(), "Writes "+upkeepAppliedFileName+": the batches, issue text marks, superseded marks and their")
		fmt.Fprintln(fs.Output(), "markdown bytes of the step's \"dispatch upkeep: applied\" lines.")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *step == "" {
		return errors.New("upkeep-applied needs -step and no argument")
	}
	path := filepath.Join(*step, upkeepAppliedLog)
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	report, err := sumUpkeepApplied(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	report.Log = upkeepAppliedLog
	out := filepath.Join(*step, upkeepAppliedFileName)
	if err := writePGJSON(out, report); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "loadgen upkeep-applied: wrote %s: %d batches, %d superseded of %d issue text marks, %d markdown bytes read for them\n",
		out, report.Batches, report.SupersededMarks, report.IssueTextMarks, report.SupersededMarkdownBytes)
	return nil
}
