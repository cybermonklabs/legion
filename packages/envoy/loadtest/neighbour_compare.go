package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// neighbourFileName is the step file loadgen neighbour-drive writes.
const neighbourFileName = "neighbour.json"

// neighbourStatReading is one statement of one database as pg_stat_statements holds it at one
// moment, its rows summed over users and levels. IOMs is the time its block reads and writes took
// (shared, local and temporary), which the server counts only with track_io_timing on.
type neighbourStatReading struct {
	Database   string
	QueryID    int64
	Calls      int64
	ExecMs     float64
	IOMs       float64
	Rows       int64
	BlocksHit  int64
	BlocksRead int64
	Query      string
}

// neighbourReadings is one read of every database's pg_stat_statements rows, and the server's
// count of evictions then.
type neighbourReadings struct {
	At      time.Time
	Dealloc int64
	Rows    []neighbourStatReading
}

// neighbourReadingsQuery reads every database's statements. The I/O columns are Postgres 17's
// names.
const neighbourReadingsQuery = `select d.datname, s.queryid, sum(s.calls)::bigint, sum(s.total_exec_time)::float8,
	sum(s.shared_blk_read_time + s.shared_blk_write_time + s.local_blk_read_time + s.local_blk_write_time
		+ s.temp_blk_read_time + s.temp_blk_write_time)::float8,
	sum(s.rows)::bigint, sum(s.shared_blks_hit)::bigint, sum(s.shared_blks_read)::bigint, min(s.query)
from pg_stat_statements s join pg_database d on d.oid = s.dbid
where s.queryid is not null
group by d.datname, s.queryid`

// readNeighbourReadings reads every database's pg_stat_statements rows and the eviction count on
// conn, whose database must hold the extension.
func readNeighbourReadings(ctx context.Context, conn *pgx.Conn) (neighbourReadings, error) {
	r := neighbourReadings{At: time.Now()}
	if err := conn.QueryRow(ctx, "select dealloc from pg_stat_statements_info").Scan(&r.Dealloc); err != nil {
		return r, fmt.Errorf("read pg_stat_statements_info on the -dsn-file database, which must hold the %s extension: %w", pgStatementsExtension, err)
	}
	rows, err := conn.Query(ctx, neighbourReadingsQuery)
	if err != nil {
		return r, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	var row neighbourStatReading
	_, err = pgx.ForEachRow(rows, []any{&row.Database, &row.QueryID, &row.Calls, &row.ExecMs, &row.IOMs, &row.Rows, &row.BlocksHit, &row.BlocksRead, &row.Query}, func() error {
		r.Rows = append(r.Rows, row)
		return nil
	})
	if err != nil {
		return r, fmt.Errorf("read pg_stat_statements: %w", err)
	}
	return r, nil
}

// neighbourKey is one statement of one database in a reading.
type neighbourKey struct {
	database string
	queryID  int64
}

// neighbourWindowDelta is each statement's increase between two readings, by database and
// queryid. A statement only the end holds is new and counts from zero; one whose calls fell was
// reset and counts its end figures whole; one only the start holds was evicted and is left out.
func neighbourWindowDelta(start, end neighbourReadings) []neighbourStatReading {
	before := map[neighbourKey]neighbourStatReading{}
	for _, r := range start.Rows {
		before[neighbourKey{r.Database, r.QueryID}] = r
	}
	var out []neighbourStatReading
	for _, r := range end.Rows {
		b, ok := before[neighbourKey{r.Database, r.QueryID}]
		if ok && r.Calls >= b.Calls {
			r.Calls -= b.Calls
			r.ExecMs -= b.ExecMs
			r.IOMs -= b.IOMs
			r.Rows -= b.Rows
			r.BlocksHit -= b.BlocksHit
			r.BlocksRead -= b.BlocksRead
		}
		if r.Calls > 0 || r.ExecMs > 0 {
			out = append(out, r)
		}
	}
	return out
}

// neighbourStatementDelta sums the increase of every statement of database whose text has text's
// shape (neighbourStatementShape).
func neighbourStatementDelta(delta []neighbourStatReading, database, text string) (neighbourStatReading, bool) {
	want := neighbourStatementShape(text)
	sum := neighbourStatReading{Database: database, Query: text}
	found := false
	for _, r := range delta {
		if r.Database == database && neighbourStatementShape(r.Query) == want {
			found = true
			sum.Calls += r.Calls
			sum.ExecMs += r.ExecMs
			sum.IOMs += r.IOMs
			sum.Rows += r.Rows
			sum.BlocksHit += r.BlocksHit
			sum.BlocksRead += r.BlocksRead
		}
	}
	return sum, found
}

// neighbourShapeToken is a parameter or a number literal of a statement's text.
var neighbourShapeToken = regexp.MustCompile(`\$\d+|\b\d+(?:\.\d+)?\b`)

// neighbourStatementShape is text with each run of white space one space and each parameter and
// number literal "?": pg_stat_statements stores each constant of a statement as a parameter
// numbered after the statement's own, so a sent text and its stored text share only this.
func neighbourStatementShape(text string) string {
	return neighbourShapeToken.ReplaceAllString(strings.Join(strings.Fields(text), " "), "?")
}

func ratio(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole
}

func truncText(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[:n] + "…"
}

type neighbourFile struct {
	ProfileSHA256             string                    `json:"profile_sha256"`
	Hour                      time.Time                 `json:"hour"`
	Multiple                  float64                   `json:"multiple"`
	WritesOnly                bool                      `json:"writes_only"`
	DriveStart                time.Time                 `json:"drive_start"`
	DriveEnd                  time.Time                 `json:"drive_end"`
	WindowStart               time.Time                 `json:"window_start"`
	WindowEnd                 time.Time                 `json:"window_end"`
	StartMinute               int                       `json:"start_minute"`
	Minutes                   int                       `json:"minutes"`
	Warmup                    warmupRecord              `json:"warmup"`
	ScheduleLowestMinuteShare float64                   `json:"schedule_lowest_minute_share"`
	ScheduleSentShare         float64                   `json:"schedule_sent_share"`
	ScheduleMinutes           []neighbourScheduleMinute `json:"schedule_minutes"`
	IOTiming                  bool                      `json:"io_timing"`
	ServerStatements          bool                      `json:"server_statements"`
	ServerNote                string                    `json:"server_note,omitempty"`
	Groups                    []neighbourGroup          `json:"groups"`
	Sources                   []neighbourSourceShare    `json:"sources"`
	Databases                 []neighbourDatabaseRun    `json:"databases"`
}

func neighbourWindowMinutes(first, n int) int {
	if n == 0 {
		return 60 - first
	}
	return n
}

func checkNeighbourWindow(first, n int, writesOnly bool) error {
	switch {
	case first < 0 || first >= 60:
		return fmt.Errorf("-start-minute %d is not a minute of the hour", first)
	case n < 0:
		return fmt.Errorf("-minutes must be 0 or more, not %d", n)
	case n > 60-first:
		return fmt.Errorf("-start-minute %d and -minutes %d run past the replayed hour's last minute, 59", first, n)
	case writesOnly && (first != 0 || neighbourWindowMinutes(first, n) != 60):
		return fmt.Errorf("-writes-only requires the whole hour, not minutes %d to %d", first, first+neighbourWindowMinutes(first, n)-1)
	}
	return nil
}

func neighbourWindowSpan(first, n int) string {
	if first == 0 && neighbourWindowMinutes(first, n) == 60 {
		return "the hour"
	}
	return fmt.Sprintf("minutes %d to %d", first, first+neighbourWindowMinutes(first, n)-1)
}

type neighbourScheduleMinute struct {
	Minute    int     `json:"minute"`
	Scheduled int64   `json:"scheduled"`
	Sent      int64   `json:"sent"`
	Errors    int64   `json:"errors"`
	Dropped   int64   `json:"dropped"`
	SentShare float64 `json:"sent_share"`
}

type neighbourDatabaseRun struct {
	Name              string                  `json:"name"`
	TestDatabase      string                  `json:"test_database"`
	Group             string                  `json:"group"`
	Source            string                  `json:"source"`
	SourceWhy         string                  `json:"source_why"`
	OwnMixWorkShare   float64                 `json:"own_mix_work_share"`
	Gaps              []string                `json:"gaps,omitempty"`
	Factor            *neighbourMinutes       `json:"factor,omitempty"`
	CPUTarget         neighbourMinutes        `json:"cpu_target_s_per_s"`
	DiskTarget        neighbourMinutes        `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes        `json:"buffer_cache_target_per_s"`
	ProductionBytes   int64                   `json:"production_bytes"`
	RunBytes          int64                   `json:"run_bytes"`
	Relations         []neighbourRelationRun  `json:"relations"`
	Statements        []neighbourStatementRun `json:"statements"`
	Writes            []neighbourWriteRun     `json:"writes,omitempty"`
	NotRun            []neighbourNotRun       `json:"not_run,omitempty"`
	NotRunShare       float64                 `json:"not_run_share"`
	WritesNotRun      []neighbourNotRun       `json:"writes_not_run,omitempty"`
}

type neighbourWriteRun struct {
	Operation            string           `json:"operation"`
	ProductionStatements neighbourMinutes `json:"production_statements"`
	ProductionTuples     neighbourMinutes `json:"production_tuples"`
	SyntheticStatements  [60]int64        `json:"synthetic_statements"`
	Sent                 [60]int64        `json:"sent"`
	TuplesWritten        [60]int64        `json:"tuples_written"`
}

func (d *neighbourDatabaseRun) countWrite(op string, s neighbourStatementRun) {
	for i := range d.Writes {
		w := &d.Writes[i]
		if w.Operation != op {
			continue
		}
		for m := range w.Sent {
			w.Sent[m] += s.Sent[m]
			if s.TuplesWritten != nil {
				w.TuplesWritten[m] += s.TuplesWritten[m]
			}
		}
	}
}

type neighbourRelationRun struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	ProductionBytes int64  `json:"production_bytes"`
	RunBytes        *int64 `json:"run_bytes"`
}

type neighbourStatementRun struct {
	Hash                string            `json:"hash"`
	Text                string            `json:"text"`
	Origin              string            `json:"origin"`
	Share               float64           `json:"share"`
	Params              []neighbourParam  `json:"params"`
	ProductionCalls     neighbourMinutes  `json:"production_calls"`
	ProductionMeanMs    neighbourMinutes  `json:"production_mean_ms"`
	Scheduled           [60]int64         `json:"scheduled"`
	SyntheticStatements [60]int64         `json:"synthetic_statements"`
	Sent                [60]int64         `json:"sent"`
	Errors              [60]int64         `json:"errors"`
	Dropped             [60]int64         `json:"dropped"`
	RunMeanMs           neighbourMinutes  `json:"run_mean_ms"`
	ServerCalls         *neighbourMinutes `json:"server_calls,omitempty"`
	ServerMeanMs        *neighbourMinutes `json:"server_mean_ms,omitempty"`
	ProductionTuples    *neighbourMinutes `json:"production_tuples,omitempty"`
	Tuples              *[60]int64        `json:"tuples,omitempty"`
	TuplesWritten       *[60]int64        `json:"tuples_written,omitempty"`
	FirstError          string            `json:"first_error,omitempty"`
}

type neighbourNotRun struct {
	Hash  string  `json:"hash"`
	Text  string  `json:"text"`
	Error string  `json:"error"`
	Share float64 `json:"share"`
}

func productionMeanMs(s neighbourStatement) neighbourMinutes {
	var out neighbourMinutes
	for m := range out {
		out[m] = s.MeanExecMs
		if s.MeasuredCalls != nil && s.MeasuredExecMs != nil && s.MeasuredCalls[m] > 0 {
			out[m] = s.MeasuredExecMs[m] / s.MeasuredCalls[m]
		}
	}
	return out
}

func scheduleMinutes(dbs []neighbourDatabaseRun, first, n int) ([]neighbourScheduleMinute, float64, float64) {
	out := make([]neighbourScheduleMinute, neighbourWindowMinutes(first, n))
	var scheduled, sent int64
	for i := range out {
		m := first + i
		out[i].Minute = m
		for _, d := range dbs {
			for _, s := range d.Statements {
				out[i].Scheduled += s.Scheduled[m]
				out[i].Sent += s.Sent[m]
				out[i].Errors += s.Errors[m]
				out[i].Dropped += s.Dropped[m]
			}
		}
		out[i].SentShare = 1
		if out[i].Scheduled > 0 {
			out[i].SentShare = float64(out[i].Sent) / float64(out[i].Scheduled)
		}
		scheduled += out[i].Scheduled
		sent += out[i].Sent
	}
	lowest := 1.0
	for _, m := range out {
		lowest = min(lowest, m.SentShare)
	}
	hour := 1.0
	if scheduled > 0 {
		hour = float64(sent) / float64(scheduled)
	}
	return out, lowest, hour
}

func serverMinutes(dbs []neighbourDatabaseRun, readings []neighbourReadings, first int) {
	for i := range dbs {
		d := &dbs[i]
		for j := range d.Statements {
			s := &d.Statements[j]
			var calls, mean neighbourMinutes
			for i := 0; i+1 < len(readings) && first+i < 60; i++ {
				m := first + i
				got, ok := neighbourStatementDelta(neighbourWindowDelta(readings[i], readings[i+1]), d.TestDatabase, s.Text)
				if ok && got.Calls > 0 {
					calls[m] = float64(got.Calls)
					mean[m] = got.ExecMs / float64(got.Calls)
				}
			}
			s.ServerCalls, s.ServerMeanMs = &calls, &mean
		}
	}
}
