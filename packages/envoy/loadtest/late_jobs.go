package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// leasedPassMessage is the server's line at the end of each pass of a leased loop.
const leasedPassMessage = "dispatch duty: leased pass ran"

// lateJobLeases are the loops whose passes delete the rows of delivery_changes, fold those of embeddings_write_counts
// and compact the documents of doc_compaction_owed: the jobs that find old work on a copy.
var lateJobLeases = []string{"delivery-reconcile", "suggestion-outcomes", "document-compaction"}

const (
	lateJobsBeforeFile = "late-jobs-before.json"
	lateJobsStartFile  = "late-jobs-start.json"
	lateJobsEndFile    = "late-jobs-end.json"
	lateJobsTimeout    = time.Minute
	lateJobsSeparator  = "\nunion all\n"
)

// lateJobsSQL is whole for psql, and countLateJobs divides it at each "union all" into one statement a job.
//
//go:embed late-jobs.sql
var lateJobsSQL string

// lateJobNotes says of a job why its number at the hour's edges is no old work that was left.
var lateJobNotes = map[string]string{
	"dpop_proofs":               lateJobOfTheRun,
	"check_states_owed":         lateJobOfTheRun,
	"document_edit_notices":     lateJobOfTheRun,
	"doc_settlements_pending":   lateJobOfTheRun,
	"issue_continuations":       lateJobOfTheRun,
	"doc_compaction_owed":       "its whole list: it has no due time, and the run adds to it",
	"kept_delivery_expiries":    lateJobKeepsRows,
	"merge_window_label_writes": lateJobKeepsRows,
}

const (
	lateJobOfTheRun  = "the run itself adds to it"
	lateJobKeepsRows = "no work left: the job keeps some old rows, which the query counts"
)

type lateJob struct {
	Job  string `json:"job"`
	Due  int64  `json:"due"`
	Rows int64  `json:"rows"`
}

// lateJobsCount is how much of the work that a server does because time has passed was due at a moment.
type lateJobsCount struct {
	At      time.Time         `json:"at"`
	Jobs    []lateJob         `json:"jobs"`
	LeftOut map[string]string `json:"left_out,omitempty"`
	Unread  string            `json:"unread,omitempty"`
}

type lateJobsHour struct {
	Before *lateJobsCount `json:"before,omitempty"`
	Start  *lateJobsCount `json:"start,omitempty"`
	End    *lateJobsCount `json:"end,omitempty"`
}

// countLateJobs asks for each job by itself, so that a table or a column that this server's version does not have
// leaves out that job alone.
func countLateJobs(ctx context.Context, conn *pgx.Conn) (lateJobsCount, error) {
	c := lateJobsCount{At: time.Now().UTC(), Jobs: []lateJob{}, LeftOut: map[string]string{}}
	query, _, _ := strings.Cut(lateJobsSQL, "\norder by ")
	for part := range strings.SplitSeq(query, lateJobsSeparator) {
		var j lateJob
		err := conn.QueryRow(ctx, part).Scan(&j.Job, &j.Due, &j.Rows)
		if refused, ok := errors.AsType[*pgconn.PgError](err); ok && ctx.Err() == nil {
			_, name, _ := strings.Cut(part, "'")
			name, _, _ = strings.Cut(name, "'")
			c.LeftOut[name] = refused.Message
			continue
		}
		if err != nil {
			return c, fmt.Errorf("count the overdue background work: %w", err)
		}
		c.Jobs = append(c.Jobs, j)
	}
	return c, nil
}

func lateJobsAt(url string) *lateJobsCount {
	ctx, cancel := context.WithTimeout(context.Background(), lateJobsTimeout)
	defer cancel()
	at := time.Now().UTC()
	db, err := openPGStats(ctx, url)
	if err != nil {
		return &lateJobsCount{At: at, Unread: err.Error()}
	}
	defer db.close()
	c, err := db.lateJobs(ctx)
	if err != nil {
		c.Unread = err.Error()
	}
	return &c
}

// recordLateJobs fails no run: the hour's other readings do not depend on this count.
func recordLateJobs(path, url string, lg *log.Logger) {
	c := lateJobsAt(url)
	lg.Printf("overdue background work for %s: %s (error: %v)", filepath.Base(path), c.text(), writeIndentedJSON(path, c))
}

// readStepLateJobs gives a count that does not read as one that was not made, with why: no line of the judge reads it.
func readStepLateJobs(step string) *lateJobsHour {
	read := func(file string) *lateJobsCount {
		c, found, err := readStepFile[lateJobsCount](filepath.Join(step, file), "overdue work", "a count of overdue work", true)
		switch {
		case err != nil:
			return &lateJobsCount{Unread: err.Error()}
		case !found:
			return nil
		}
		return &c
	}
	h := lateJobsHour{Before: read(lateJobsBeforeFile), Start: read(lateJobsStartFile), End: read(lateJobsEndFile)}
	if h == (lateJobsHour{}) {
		return nil
	}
	return &h
}

func (c *lateJobsCount) text() string {
	switch {
	case c == nil:
		return "not counted"
	case c.Unread != "":
		return "not counted: " + c.Unread
	}
	var due []string
	for _, j := range c.Jobs {
		if j.Due == 0 {
			continue
		}
		s := fmt.Sprintf("%s %d", j.Job, j.Due)
		if note := lateJobNotes[j.Job]; note != "" {
			s += " (" + note + ")"
		}
		due = append(due, s)
	}
	s := "none"
	if len(due) > 0 {
		s = strings.Join(due, "; ")
	}
	for _, name := range sortedKeys(c.LeftOut) {
		s += fmt.Sprintf("; %s left out (%s)", name, c.LeftOut[name])
	}
	return s
}

const lateJobsMean = "The rows that were due for the jobs that the server starts because time has passed, such as the delete of old rows. " +
	"A job that had work left at the hour's start took processor time in the hour. This moves no verdict."

func renderLateJobsMarkdown(b *strings.Builder, h *lateJobsHour) {
	if h == nil {
		return
	}
	fmt.Fprintf(b, "\n## Overdue background work\n\n%s\n\n", lateJobsMean)
	for _, edge := range []struct {
		when  string
		count *lateJobsCount
	}{{"before the servers started", h.Before}, {"at the hour's start", h.Start}, {"at the hour's end", h.End}} {
		when := edge.when
		if edge.count != nil {
			when += ", " + clockTime(edge.count.At)
		}
		fmt.Fprintf(b, "- %s: %s\n", when, edge.count.text())
	}
}

func writeShapeLateJobs(b *strings.Builder, sum shapesSummary) {
	fmt.Fprintf(b, "\n## Overdue background work in each measured hour\n\n%s\n\n", lateJobsMean)
	b.WriteString("| Shape | Run | Before the servers started | At the hour's start | At the hour's end |\n| --- | --- | --- | --- | --- |\n")
	row := func(name string, r shapeRun) {
		if h := r.LateJobs; h != nil {
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s |\n", name, r.Dir, h.Before.text(), h.Start.text(), h.End.text())
		}
	}
	for _, s := range sum.Shapes {
		for _, r := range s.Runs {
			row(s.Name, r)
		}
	}
	for _, c := range sum.Controls {
		row(c.Name, c.shapeRun)
	}
}

func runLateJobs(args []string) error { return lateJobsCommand(args, os.Stdout) }

func lateJobsCommand(args []string, out io.Writer) error {
	fs := newCommandFlagSet("late-jobs", "-dsn-file <file>",
		"Counts, on one of Dispatch's databases, the rows that are due for each job that a server starts because time has\n"+
			"passed, and prints them as JSON ("+lateJobsBeforeFile+"): at, jobs (job, due and rows, the whole table) and\n"+
			"left_out (each job whose statement the database refused, with its message: it lacks a table or a column).")
	dsnFile := fs.String("dsn-file", "", "file holding the login as a Postgres DSN that names Dispatch's database (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	dsn, err := readNeighbourDSN(*dsnFile)
	if err != nil {
		return err
	}
	c := lateJobsAt(dsn)
	if c.Unread != "" {
		return errors.New(c.Unread)
	}
	return json.NewEncoder(out).Encode(c)
}
