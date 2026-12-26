package main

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
	upkeepAppliedLog      = "dispatch.log"
	upkeepAppliedMessage  = `msg="` + upkeep.AppliedMessage + `"`
)

type upkeepAppliedReport struct {
	Log                     string `json:"log"`
	Batches                 int64  `json:"batches"`
	IssueTextMarks          int64  `json:"issue_text_marks"`
	SupersededMarks         int64  `json:"superseded_marks"`
	SupersededMarkdownBytes int64  `json:"superseded_markdown_bytes"`
}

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
		if err := writeFlagUsage(fs,
			"usage: loadgen upkeep-applied -step <step dir>\n"+
				"Writes "+upkeepAppliedFileName+": the batches, issue text marks, superseded marks and their\n"+
				"markdown bytes of the step's "+strconv.Quote(upkeep.AppliedMessage)+" lines.\n"); err != nil {
			fmt.Fprintf(os.Stderr, "loadgen upkeep-applied: write usage: %v\n", err)
			os.Exit(1)
		}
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
	report, err := sumUpkeepApplied(f)
	if closeErr := f.Close(); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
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
