package main

// loadgen window-statement: the window statement's calls and mean time over one comparison step,
// which the comparison reports at the base and at the head, a report and not a gate. The window
// statement is refs.windowsStatement's write of an owner's windows, on both builds the one
// statement whose text holds "insert into embedding_window_states"; run-step.sh's statement
// collector keeps every statement that holds it under kept.window of pg-statements.json (loadgen
// pg-statements -keep), however far down the slowest it ranks.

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
	// windowStatementKeep is the -keep name run-step.sh gives the window statement.
	windowStatementKeep = "window"
)

// pgStatementsRefused is a step's pg-statements-refused.json, which run-step.sh writes when its
// statement collector refused at its start (exit 3, pgStatementsRefusal): the exit status and the
// first line of the collector's output, which names the refusal.
type pgStatementsRefused struct {
	ExitStatus int    `json:"exit_status"`
	FirstLine  string `json:"first_line"`
}

// windowStatementReport is a step's window-statement.json. Where Measured -- the collector ran and
// its reset of the statistics worked, so its counters are this step's own -- Calls and TotalMs are
// the sums over the kept rows and MeanMs is the total over the calls (null with no call). Otherwise
// all three are null and Reason says why: the stack had no pg_stat_statements (Extension false),
// or the reset failed and the counters can hold calls from before the step.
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

// windowStatementOf reads the window statement of the comparison step in dir. A comparison step
// whose collector wrote neither its file nor a refusal is an error: the collector failed or never
// ran, and a report of no calls would read as a step whose window statement never ran.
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
		fmt.Fprintln(fs.Output(), "usage: loadgen window-statement -step <step dir>")
		fmt.Fprintln(fs.Output(), "Writes "+windowStatementFileName+": the calls, total and mean time of the statements")
		fmt.Fprintln(fs.Output(), pgStatementsFileName+" keeps under kept."+windowStatementKeep+", or why the step has none.")
		fs.PrintDefaults()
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
