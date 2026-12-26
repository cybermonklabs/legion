package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const (
	windowStatementFileName     = "window-statement.json"
	pgStatementsRefusedFileName = "pg-statements-refused.json"
	windowStatementKeep         = "window"
)

type pgStatementsRefused struct {
	ExitStatus int    `json:"exit_status"`
	FirstLine  string `json:"first_line"`
}

type windowStatementReport struct {
	Source    string   `json:"source"`
	Extension bool     `json:"extension"`
	Measured  bool     `json:"measured"`
	Rows      int      `json:"rows"`
	Calls     *int64   `json:"calls"`
	TotalMs   *float64 `json:"total_ms"`
	MeanMs    *float64 `json:"mean_ms"`
	Reason    string   `json:"reason,omitempty"`
}

func windowStatementOf(dir string) (windowStatementReport, error) {
	var refused pgStatementsRefused
	err := readJSONFile(filepath.Join(dir, pgStatementsRefusedFileName), &refused)
	switch {
	case err == nil:
		return windowStatementReport{
			Source: pgStatementsRefusedFileName,
			Reason: fmt.Sprintf("the stack had no %s: loadgen pg-statements refused at its start (exit %d): %s",
				pgStatementsExtension, refused.ExitStatus, refused.FirstLine),
		}, nil
	case !errors.Is(err, os.ErrNotExist):
		return windowStatementReport{}, err
	}
	var f pgStatementsOut
	if err := readJSONFile(filepath.Join(dir, pgStatementsFileName), &f); errors.Is(err, os.ErrNotExist) {
		return windowStatementReport{}, fmt.Errorf("%s holds neither %s nor %s: the step's statement collector failed or never ran (its output is %s)",
			dir, pgStatementsFileName, pgStatementsRefusedFileName, filepath.Join(dir, "pg-statements.log"))
	} else if err != nil {
		return windowStatementReport{}, err
	}
	rows, ok := f.Kept[windowStatementKeep]
	if !ok {
		return windowStatementReport{}, fmt.Errorf("%s keeps nothing under kept.%s: its collector ran without -keep %s=<text>",
			filepath.Join(dir, pgStatementsFileName), windowStatementKeep, windowStatementKeep)
	}
	report := windowStatementReport{Source: pgStatementsFileName, Extension: true, Rows: len(rows)}
	if !f.Reset.OK {
		report.Reason = fmt.Sprintf("the measurement is unavailable for this step: the reset of %s failed, so its counters can hold calls from before the step: %s",
			pgStatementsExtension, f.Reset.Error)
		return report, nil
	}
	report.Measured = true
	var calls int64
	var total float64
	for _, r := range rows {
		calls += r.Calls
		total += r.TotalMs
	}
	report.Calls, report.TotalMs = &calls, &total
	if calls > 0 {
		report.MeanMs = new(total / float64(calls))
	}
	return report, nil
}

func runWindowStatement(args []string) error {
	fs := flag.NewFlagSet("window-statement", flag.ExitOnError)
	step := fs.String("step", "", "the comparison step's directory (required)")
	fs.Usage = func() {
		if err := writeFlagUsage(fs,
			"usage: loadgen window-statement -step <step dir>\n"+
				"Writes "+windowStatementFileName+": the calls, total and mean time of the statements\n"+
				pgStatementsFileName+" keeps under kept."+windowStatementKeep+", or why the step has none.\n"); err != nil {
			fmt.Fprintf(os.Stderr, "loadgen window-statement: write usage: %v\n", err)
			os.Exit(1)
		}
	}
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 || *step == "" {
		return errors.New("window-statement needs -step and no argument")
	}
	report, err := windowStatementOf(*step)
	if err != nil {
		return err
	}
	path := filepath.Join(*step, windowStatementFileName)
	if err := writePGJSON(path, report); err != nil {
		return err
	}
	said := report.Reason
	if report.Measured {
		said = fmt.Sprintf("%d calls over %d kept rows", *report.Calls, report.Rows)
		if report.MeanMs != nil {
			said += fmt.Sprintf(", mean %.3f ms", *report.MeanMs)
		}
	}
	fmt.Fprintf(os.Stderr, "loadgen window-statement: wrote %s: %s\n", path, said)
	return nil
}
