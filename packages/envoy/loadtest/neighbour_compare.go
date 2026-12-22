package main

import (
	"context"
	"fmt"
	"math"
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

// neighbourReadingsQuery reads every database's statements, so a window's share of the instance's
// statement time is of every database, Dispatch's included. The I/O columns are Postgres 17's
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
// numbered after the statement's own, so a script's text and its stored text share only this.
func neighbourStatementShape(text string) string {
	return neighbourShapeToken.ReplaceAllString(strings.Join(strings.Fields(text), " "), "?")
}

// neighbourDriven is what the driver did for one script of one group: the text it sent, its rate,
// the arrivals its schedule fired, the calls that returned and failed and those the in-flight bound
// dropped.
type neighbourDriven struct {
	Group      string
	Script     string
	Text       string
	RatePerS   float64
	Fired      int64
	Done       int64
	Errors     int64
	Dropped    int64
	FirstError string
}

// neighbourGroupDrive is one group as the drive ran it: its database's size at the window's start,
// the read script's hot range and lookups, each script's calibration and what the driver did with
// each script.
type neighbourGroupDrive struct {
	Group       neighbourGroup
	SeededBytes int64
	HotRows     int64
	HotBytes    int64
	Lookups     int64
	Calibration []neighbourCalibration
	Scripts     []neighbourDriven
}

// neighbourFile is neighbour.json: for each group, its targets from the profile, the calibration
// of the two scripts on the run's instance, the rates that meet both targets, and what the window
// made of them on its test-owned database (pg_stat_statements): its CPU (execution − I/O time) and
// its block accesses by source beside the targets. loadgen neighbour-cpu reads the run's instance
// for the same from outside, in the issue pod.
type neighbourFile struct {
	Day         string    `json:"day"`
	Hour        int       `json:"hour"`
	Multiple    float64   `json:"multiple"`
	WindowStart time.Time `json:"window_start"`
	WindowEnd   time.Time `json:"window_end"`
	WindowS     float64   `json:"window_s"`
	// Partial says the server evicted statements between the two reads, so some lost their
	// start figures.
	Partial  bool                 `json:"partial"`
	IOTiming bool                 `json:"io_timing"`
	Instance neighbourInstanceRun `json:"instance"`
	Groups   []neighbourGroupRun  `json:"groups"`
	Excluded []neighbourExcluded  `json:"excluded"`
}

// neighbourInstanceRun is every database of the run's instance over the window: execution time,
// and statement time (execution less block I/O), per second, and each database's share of both.
type neighbourInstanceRun struct {
	ExecMsPerSecond      float64                  `json:"exec_ms_per_s"`
	StatementMsPerSecond float64                  `json:"statement_ms_per_s"`
	Databases            []neighbourInstanceDBRun `json:"databases"`
}

// neighbourInstanceDBRun is one database's part of the instance's time.
type neighbourInstanceDBRun struct {
	Name                 string  `json:"name"`
	ExecMsPerSecond      float64 `json:"exec_ms_per_s"`
	StatementMsPerSecond float64 `json:"statement_ms_per_s"`
	ExecShare            float64 `json:"exec_share"`
	StatementShare       float64 `json:"statement_share"`
}

// neighbourGroupRun is one group over the window.
type neighbourGroupRun struct {
	Name         string `json:"name"`
	TestDatabase string `json:"test_database"`
	// TargetBytes is the group's size from the profile, and SeededBytes its database's size at the
	// window's start. HotRows and HotBytes are the read script's hot range, the table's first rows,
	// and Lookups the keys each of its calls looks up there.
	TargetBytes int64                  `json:"target_bytes"`
	SeededBytes int64                  `json:"seeded_bytes"`
	HotRows     int64                  `json:"hot_rows"`
	HotBytes    int64                  `json:"hot_bytes"`
	Lookups     int64                  `json:"lookups"`
	Calibration []neighbourCalibration `json:"calibration"`
	Scripts     []neighbourScriptRun   `json:"scripts"`
	// Achieved is every statement of the test-owned database over the window.
	Achieved               neighbourAchieved  `json:"achieved"`
	CPU                    neighbourCPURun    `json:"cpu"`
	Blocks                 neighbourBlocksRun `json:"blocks"`
	InstanceExecShare      float64            `json:"instance_exec_share"`
	InstanceStatementShare float64            `json:"instance_statement_share"`
}

// neighbourAchieved is what pg_stat_statements counted over the window, per second.
type neighbourAchieved struct {
	CallsPerSecond       float64 `json:"calls_per_s"`
	ExecMsPerSecond      float64 `json:"exec_ms_per_s"`
	IOMsPerSecond        float64 `json:"io_ms_per_s"`
	StatementMsPerSecond float64 `json:"statement_ms_per_s"`
	BlocksHitPerS        float64 `json:"blocks_hit_per_s"`
	BlocksReadPerS       float64 `json:"blocks_read_per_s"`
}

// add counts r into a, per second over a window of s seconds.
func (a *neighbourAchieved) add(r neighbourStatReading, s float64) {
	a.CallsPerSecond += float64(r.Calls) / s
	a.ExecMsPerSecond += r.ExecMs / s
	a.IOMsPerSecond += r.IOMs / s
	a.StatementMsPerSecond += max(0, r.ExecMs-r.IOMs) / s
	a.BlocksHitPerS += float64(r.BlocksHit) / s
	a.BlocksReadPerS += float64(r.BlocksRead) / s
}

// neighbourCPURun is a group's CPU targets beside its achieved CPU: its database's execution less
// I/O time a second.
type neighbourCPURun struct {
	Target           neighbourCPUTarget `json:"target"`
	Busiest          neighbourCPUTarget `json:"busiest"`
	AchievedCPUSPerS float64            `json:"achieved_cpu_s_per_s"`
	OfTarget         float64            `json:"of_target"`
	OfBusiest        float64            `json:"of_busiest"`
}

// neighbourScriptRun is one script of a group over the window: its rate beside what the driver and
// pg_stat_statements counted.
type neighbourScriptRun struct {
	Script             string  `json:"script"`
	Text               string  `json:"text"`
	RatePerS           float64 `json:"rate_per_s"`
	Fired              int64   `json:"fired"`
	Done               int64   `json:"done"`
	Errors             int64   `json:"errors"`
	Dropped            int64   `json:"dropped"`
	FirstError         string  `json:"first_error,omitempty"`
	Matched            bool    `json:"matched"`
	AchievedCallsPerS  float64 `json:"achieved_calls_per_s"`
	AchievedCPUMsPerS  float64 `json:"achieved_cpu_ms_per_s"`
	AchievedBlocksPerS float64 `json:"achieved_blocks_per_s"`
}

// neighbourBlocksRun is a group's block target beside block accesses by source: shared blocks
// read, from disk, and hit, in the buffer cache. OfTarget is the accesses over the target, and
// Within says they lie within its tolerance.
type neighbourBlocksRun struct {
	neighbourBlockTarget
	AchievedDiskPerS        float64 `json:"achieved_disk_per_s"`
	AchievedBufferCachePerS float64 `json:"achieved_buffer_cache_per_s"`
	AchievedTotalPerS       float64 `json:"achieved_total_per_s"`
	OfTarget                float64 `json:"of_target"`
	Within                  bool    `json:"within"`
}

// blocksRun is target beside achieved accesses a second from disk and the buffer cache.
func blocksRun(target neighbourBlockTarget, disk, bufferCache float64) neighbourBlocksRun {
	r := neighbourBlocksRun{neighbourBlockTarget: target, AchievedDiskPerS: disk, AchievedBufferCachePerS: bufferCache, AchievedTotalPerS: disk + bufferCache}
	if target.TargetTotalPerS > 0 {
		r.OfTarget = r.AchievedTotalPerS / target.TargetTotalPerS
		r.Within = math.Abs(r.OfTarget-1) <= target.Tolerance
	}
	return r
}

// ratio is part over whole, 0 where whole is not above 0.
func ratio(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return part / whole
}

// neighbourCompare is neighbour.json from the profile, each group's drive, the two readings around
// the window and track_io_timing.
func neighbourCompare(p neighbourProfile, groups []neighbourGroupDrive, start, end neighbourReadings, ioTiming bool) neighbourFile {
	s := end.At.Sub(start.At).Seconds()
	f := neighbourFile{Day: p.Day, Hour: p.Hour, Multiple: p.Multiple, WindowStart: start.At, WindowEnd: end.At, WindowS: s,
		Partial: end.Dealloc > start.Dealloc, IOTiming: ioTiming, Excluded: p.Excluded}
	delta := neighbourWindowDelta(start, end)

	perDB := map[string]*neighbourAchieved{}
	var order []string
	for _, r := range delta {
		if perDB[r.Database] == nil {
			perDB[r.Database] = &neighbourAchieved{}
			order = append(order, r.Database)
		}
		perDB[r.Database].add(r, s)
	}
	for _, name := range order {
		f.Instance.ExecMsPerSecond += perDB[name].ExecMsPerSecond
		f.Instance.StatementMsPerSecond += perDB[name].StatementMsPerSecond
	}
	for _, name := range order {
		a := perDB[name]
		f.Instance.Databases = append(f.Instance.Databases, neighbourInstanceDBRun{Name: name,
			ExecMsPerSecond: a.ExecMsPerSecond, StatementMsPerSecond: a.StatementMsPerSecond,
			ExecShare: ratio(a.ExecMsPerSecond, f.Instance.ExecMsPerSecond), StatementShare: ratio(a.StatementMsPerSecond, f.Instance.StatementMsPerSecond)})
	}

	for _, gd := range groups {
		g := gd.Group
		test := neighbourTestDatabase(g.Name)
		run := neighbourGroupRun{Name: g.Name, TestDatabase: test, TargetBytes: g.Bytes, SeededBytes: gd.SeededBytes,
			HotRows: gd.HotRows, HotBytes: gd.HotBytes, Lookups: gd.Lookups, Calibration: gd.Calibration}
		if a := perDB[test]; a != nil {
			run.Achieved = *a
		}
		achievedCPU := run.Achieved.StatementMsPerSecond / 1e3
		run.CPU = neighbourCPURun{Target: g.Target, Busiest: g.Busiest, AchievedCPUSPerS: achievedCPU,
			OfTarget: ratio(achievedCPU, g.Target.TargetCPUSPerS), OfBusiest: ratio(achievedCPU, g.Busiest.TargetCPUSPerS)}
		run.Blocks = blocksRun(g.Blocks, run.Achieved.BlocksReadPerS, run.Achieved.BlocksHitPerS)
		run.InstanceExecShare = ratio(run.Achieved.ExecMsPerSecond, f.Instance.ExecMsPerSecond)
		run.InstanceStatementShare = ratio(run.Achieved.StatementMsPerSecond, f.Instance.StatementMsPerSecond)
		for _, d := range gd.Scripts {
			sr := neighbourScriptRun{Script: d.Script, Text: d.Text, RatePerS: d.RatePerS, Fired: d.Fired, Done: d.Done,
				Errors: d.Errors, Dropped: d.Dropped, FirstError: d.FirstError}
			if got, ok := neighbourStatementDelta(delta, test, d.Text); ok {
				sr.Matched = true
				sr.AchievedCallsPerS = float64(got.Calls) / s
				sr.AchievedCPUMsPerS = max(0, got.ExecMs-got.IOMs) / s
				sr.AchievedBlocksPerS = float64(got.BlocksHit+got.BlocksRead) / s
			}
			run.Scripts = append(run.Scripts, sr)
		}
		f.Groups = append(f.Groups, run)
	}
	return f
}
