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

// neighbourFile is neighbour.json: what the load sent in each minute of the measured hour beside
// its schedule, which the decision reads (ScheduleLowestMinuteShare under neighbourMinuteSentFloor
// voids the run), the groups' targets, which loadgen neighbour-cpu reads the run's instance
// against, and each database beside production's figures: its source, its relations' sizes, its
// factor and its CPU and block targets in each minute, each statement's calls and mean time in
// each minute at the multiple beside what the run made of it, and each write operation's
// statements and tuples in each minute at the multiple beside the run's.
// WritesOnly says the drive ran each database's writes alone, the calibration's first run, whose
// work the profile's factor leaves out.
type neighbourFile struct {
	ProfileSHA256 string    `json:"profile_sha256"`
	Hour          time.Time `json:"hour"`
	Multiple      float64   `json:"multiple"`
	WritesOnly    bool      `json:"writes_only"`
	DriveStart    time.Time `json:"drive_start"`
	DriveEnd      time.Time `json:"drive_end"`
	// WindowStart is the measured hour's start, minute 0 of the replayed hour.
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	// Warmup is the warm-up the measured hour started after: -warmup, or under -warmup-end-file
	// the look that found the file.
	Warmup warmupRecord `json:"warmup"`
	// ScheduleLowestMinuteShare is the lowest share of a measured minute's schedule the load sent
	// (each call that returned without an error), and ScheduleSentShare the hour's.
	ScheduleLowestMinuteShare float64                   `json:"schedule_lowest_minute_share"`
	ScheduleSentShare         float64                   `json:"schedule_sent_share"`
	ScheduleMinutes           []neighbourScheduleMinute `json:"schedule_minutes"`
	IOTiming                  bool                      `json:"io_timing"`
	// ServerStatements says pg_stat_statements was read at each minute's edge, which gives the
	// server's own calls and time beside the driver's; ServerNote says why not.
	ServerStatements bool                   `json:"server_statements"`
	ServerNote       string                 `json:"server_note,omitempty"`
	Groups           []neighbourGroup       `json:"groups"`
	Sources          []neighbourSourceShare `json:"sources"`
	Databases        []neighbourDatabaseRun `json:"databases"`
}

// neighbourScheduleMinute is one measured minute: the calls the schedule held for it across every
// database, and those that returned, failed and that the in-flight bound dropped.
type neighbourScheduleMinute struct {
	Minute    int     `json:"minute"`
	Scheduled int64   `json:"scheduled"`
	Sent      int64   `json:"sent"`
	Errors    int64   `json:"errors"`
	Dropped   int64   `json:"dropped"`
	SentShare float64 `json:"sent_share"`
}

// neighbourDatabaseRun is one database as the run carried it, beside production's figures.
type neighbourDatabaseRun struct {
	Name         string `json:"name"`
	TestDatabase string `json:"test_database"`
	Group        string `json:"group"`
	// Source is its mix's source, SourceWhy why, and OwnMixWorkShare the share of its work its own
	// statements cover.
	Source          string   `json:"source"`
	SourceWhy       string   `json:"source_why"`
	OwnMixWorkShare float64  `json:"own_mix_work_share"`
	Gaps            []string `json:"gaps,omitempty"`
	// Factor is its mix's factor in each minute, none for a database with no mix.
	Factor *neighbourMinutes `json:"factor,omitempty"`
	// CPUTarget is its CPU target in each minute, CPU seconds a second, and DiskTarget and
	// BufferCacheTarget its block targets a second, each at the multiple.
	CPUTarget         neighbourMinutes `json:"cpu_target_s_per_s"`
	DiskTarget        neighbourMinutes `json:"disk_target_per_s"`
	BufferCacheTarget neighbourMinutes `json:"buffer_cache_target_per_s"`
	// ProductionBytes is the sum of its relations' measured sizes, RunBytes its test database's
	// size as the drive found it.
	ProductionBytes int64                   `json:"production_bytes"`
	RunBytes        int64                   `json:"run_bytes"`
	Relations       []neighbourRelationRun  `json:"relations"`
	Statements      []neighbourStatementRun `json:"statements"`
	Writes          []neighbourWriteRun     `json:"writes,omitempty"`
	// NotRun is each statement that does not run on its schema, and NotRunShare their part of the
	// database's work; WritesNotRun is each table's write the drive could not make, with its share
	// of its operation.
	NotRun       []neighbourNotRun `json:"not_run,omitempty"`
	NotRunShare  float64           `json:"not_run_share"`
	WritesNotRun []neighbourNotRun `json:"writes_not_run,omitempty"`
}

// neighbourWriteRun is one write operation of a database in each minute: production's statements
// and tuples at the multiple, every table's together, the synthetic statements its tuple-only
// minutes add, the statements the run sent that returned without an error and the tuples the
// server answered they wrote.
type neighbourWriteRun struct {
	Operation            string           `json:"operation"`
	ProductionStatements neighbourMinutes `json:"production_statements"`
	ProductionTuples     neighbourMinutes `json:"production_tuples"`
	SyntheticStatements  [60]int64        `json:"synthetic_statements"`
	Sent                 [60]int64        `json:"sent"`
	TuplesWritten        [60]int64        `json:"tuples_written"`
}

// countWrite adds one table's write statement of operation op to its operation's minutes.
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

// neighbourRelationRun is one relation's measured size beside its test database's.
type neighbourRelationRun struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	ProductionBytes int64  `json:"production_bytes"`
	RunBytes        *int64 `json:"run_bytes"`
}

// neighbourStatementRun is one statement in each minute of the measured hour: production's calls
// at the multiple (the schedule) and mean time a call, beside the driver's calls sent, failed and
// dropped and their mean time, and, where pg_stat_statements was read, the server's. A write
// holds its tuples too: the schedule's at the multiple, those its returned calls asked for, and
// those the server answered it wrote.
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

// neighbourNotRun is a statement that does not run on its database's schema, with Postgres's
// reason and its share of the database's execution time.
type neighbourNotRun struct {
	Hash  string  `json:"hash"`
	Text  string  `json:"text"`
	Error string  `json:"error"`
	Share float64 `json:"share"`
}

// productionMeanMs is a statement's measured mean time a call in each minute: its own series'
// where it has calls in that minute, else the hour's.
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

// scheduleMinutes sums every statement's minutes into the schedule's, and answers the lowest
// minute's share and the hour's.
func scheduleMinutes(dbs []neighbourDatabaseRun) ([]neighbourScheduleMinute, float64, float64) {
	out := make([]neighbourScheduleMinute, 60)
	var scheduled, sent int64
	for m := range out {
		out[m].Minute = m
		for _, d := range dbs {
			for _, s := range d.Statements {
				out[m].Scheduled += s.Scheduled[m]
				out[m].Sent += s.Sent[m]
				out[m].Errors += s.Errors[m]
				out[m].Dropped += s.Dropped[m]
			}
		}
		out[m].SentShare = 1
		if out[m].Scheduled > 0 {
			out[m].SentShare = float64(out[m].Sent) / float64(out[m].Scheduled)
		}
		scheduled += out[m].Scheduled
		sent += out[m].Sent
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

// serverMinutes fills each statement's server calls and mean time in each minute from the
// readings at each minute's edge, readings[m] at minute m's start.
func serverMinutes(dbs []neighbourDatabaseRun, readings []neighbourReadings) {
	for i := range dbs {
		d := &dbs[i]
		for j := range d.Statements {
			s := &d.Statements[j]
			var calls, mean neighbourMinutes
			for m := 0; m+1 < len(readings) && m < 60; m++ {
				got, ok := neighbourStatementDelta(neighbourWindowDelta(readings[m], readings[m+1]), d.TestDatabase, s.Text)
				if ok && got.Calls > 0 {
					calls[m] = float64(got.Calls)
					mean[m] = got.ExecMs / float64(got.Calls)
				}
			}
			s.ServerCalls, s.ServerMeanMs = &calls, &mean
		}
	}
}
