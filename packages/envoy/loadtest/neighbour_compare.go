package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const neighbourFileName = "neighbour.json"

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

type neighbourReadings struct {
	At      time.Time
	Dealloc int64
	Rows    []neighbourStatReading
}

const neighbourReadingsQuery = `select d.datname, s.queryid, sum(s.calls)::bigint, sum(s.total_exec_time)::float8,
	sum(s.shared_blk_read_time + s.shared_blk_write_time + s.local_blk_read_time + s.local_blk_write_time
		+ s.temp_blk_read_time + s.temp_blk_write_time)::float8,
	sum(s.rows)::bigint, sum(s.shared_blks_hit)::bigint, sum(s.shared_blks_read)::bigint, min(s.query)
from pg_stat_statements s join pg_database d on d.oid = s.dbid
where s.queryid is not null
group by d.datname, s.queryid`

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

type neighbourKey struct {
	database string
	queryID  int64
}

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

type neighbourShapeKey struct{ database, shape string }

// neighbourShapes keeps each text's shape: a window's readings hold the same thousands of texts each minute.
type neighbourShapes map[string]string

func (x neighbourShapes) of(text string) string {
	shape, ok := x[text]
	if !ok {
		shape = neighbourStatementShape(text)
		x[text] = shape
	}
	return shape
}

// statementsBetween is what the server counted between two readings, by database and statement.
func (x neighbourShapes) statementsBetween(start, end neighbourReadings) map[neighbourShapeKey]neighbourStatReading {
	out := map[neighbourShapeKey]neighbourStatReading{}
	for _, r := range neighbourWindowDelta(start, end) {
		k := neighbourShapeKey{r.Database, x.of(r.Query)}
		sum := out[k]
		sum.Calls += r.Calls
		sum.ExecMs += r.ExecMs
		sum.BlocksHit += r.BlocksHit
		sum.BlocksRead += r.BlocksRead
		out[k] = sum
	}
	return out
}

var (
	neighbourShapeToken = regexp.MustCompile(`(?i)\$\d*|'(?:[^']|'')*'|\b\d+(?:\.\d+)?\b|\b(?:true|false|null)\b`)
	neighbourShapeList  = regexp.MustCompile(`\?(?:\s*,\s*\?)+|\?\s*/\*, \.\.\. \*/`)
)

// neighbourStatementShape is text with each parameter and constant as one mark, and each list of
// them too: Query Insights and pg_stat_statements make a parameter of each constant, and
// pg_stat_statements writes a list of constants as its first.
func neighbourStatementShape(text string) string {
	marked := neighbourShapeToken.ReplaceAllString(text, "?")
	return strings.Join(strings.Fields(neighbourShapeList.ReplaceAllString(marked, "?")), " ")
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
	Setting                   *neighbourSetting         `json:"setting,omitempty"`
	SQLProxy                  bool                      `json:"sql_proxy,omitempty"`
	Only                      []string                  `json:"only,omitempty"`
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
	// SendingSessions is the mean number of sessions that wait for their client to take their rows
	// (ClientWrite), null in a minute with no count, and ServerSpeed the fixed computation timed before the
	// load and under it.
	SendingSessions []*float64             `json:"sending_sessions,omitempty"`
	ServerSpeed     []neighbourSpeedMinute `json:"server_speed,omitempty"`
	LoadNote        string                 `json:"load_note,omitempty"`
	Groups          []neighbourGroup       `json:"groups"`
	Sources         []neighbourSourceShare `json:"sources"`
	Databases       []neighbourDatabaseRun `json:"databases"`
}

func neighbourWindowMinutes(first, n int) int {
	if n == 0 {
		return 60 - first
	}
	return n
}

func checkNeighbourWindow(first, n int) error {
	switch {
	case first < 0 || first >= 60:
		return fmt.Errorf("-start-minute %d is not a minute of the hour", first)
	case n < 0:
		return fmt.Errorf("-minutes must be 0 or more, not %d", n)
	case n > 60-first:
		return fmt.Errorf("-start-minute %d and -minutes %d run past the replayed hour's last minute, 59", first, n)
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
	Name               string                  `json:"name"`
	TestDatabase       string                  `json:"test_database"`
	Group              string                  `json:"group"`
	Source             string                  `json:"source"`
	SourceWhy          string                  `json:"source_why"`
	OwnMixWorkShare    float64                 `json:"own_mix_work_share"`
	StatBlocks         *neighbourStatBlocks    `json:"stat_blocks,omitempty"`
	Gaps               []string                `json:"gaps,omitempty"`
	Factor             *neighbourMinutes       `json:"factor,omitempty"`
	CallsTarget        neighbourMinutes        `json:"calls_target"`
	TransactionsTarget neighbourMinutes        `json:"transactions_target"`
	WorkTarget         neighbourMinutes        `json:"work_target_s_per_s"`
	CPUTarget          neighbourMinutes        `json:"cpu_target_s_per_s"`
	DiskTarget         neighbourMinutes        `json:"disk_target_per_s"`
	BufferCacheTarget  neighbourMinutes        `json:"buffer_cache_target_per_s"`
	ProductionBytes    int64                   `json:"production_bytes"`
	RunBytes           int64                   `json:"run_bytes"`
	Relations          []neighbourRelationRun  `json:"relations"`
	Statements         []neighbourStatementRun `json:"statements"`
	Writes             []neighbourWriteRun     `json:"writes,omitempty"`
	NotRun             []neighbourNotRun       `json:"not_run,omitempty"`
	NotRunShare        float64                 `json:"not_run_share"`
	WritesNotRun       []neighbourNotRun       `json:"writes_not_run,omitempty"`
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
	Name            string  `json:"name"`
	Kind            string  `json:"kind"`
	ProductionBytes int64   `json:"production_bytes"`
	RunBytes        *int64  `json:"run_bytes"`
	Rows            int64   `json:"rows,omitempty"`
	Churn           float64 `json:"churn,omitempty"`
}

// neighbourStatementRun counts calls. Where the calls run inside transactions, Scheduled, Sent, Errors
// and Dropped hold each start and end too, and Transactions how many transactions the calls sent made, a
// read alone one of its own. Those four and RunMeanMs hold both forms of a read that the profile has
// serialize: the plain calls, which are production's own, and the added ones above them, which the server
// runs whole and sends no row of. The Server figures are the plain calls' alone, as pg_stat_statements
// counts no read inside an explain; the Added ones come from each explain's answer, by the minute each was
// sent in. AddedMeanMs holds AddedIOMeanMs, as pg_stat_statements' time does, and not AddedPlanMeanMs, nor
// AddedBlocks AddedPlanBlocks: Postgres plans an added read at each call, and a plain one only at a
// connection's first few. AddedIOMeanMs is known only where the file's IOTiming is true. AddedBytes rounds
// each read up to a whole kilobyte, as the answer does. The Warmup figures are for a statement whose calls
// fall in no measured minute.
type neighbourStatementRun struct {
	Hash                string            `json:"hash"`
	Text                string            `json:"text"`
	Origin              string            `json:"origin"`
	Serialize           bool              `json:"serialize,omitempty"`
	Share               float64           `json:"share"`
	Params              []neighbourParam  `json:"params"`
	ListValues          int               `json:"list_values,omitempty"`
	ProductionBlocks    float64           `json:"production_mean_blocks,omitempty"`
	ProbedBlocks        float64           `json:"probed_mean_blocks,omitempty"`
	ProductionRows      float64           `json:"production_mean_rows,omitempty"`
	ProbedRows          float64           `json:"probed_mean_rows,omitempty"`
	ProfileCalls        neighbourMinutes  `json:"profile_calls"`
	ProductionMeanMs    neighbourMinutes  `json:"production_mean_ms"`
	Scheduled           [60]int64         `json:"scheduled"`
	SyntheticStatements [60]int64         `json:"synthetic_statements"`
	Sent                [60]int64         `json:"sent"`
	Transactions        *[60]int64        `json:"transactions,omitempty"`
	Errors              [60]int64         `json:"errors"`
	Dropped             [60]int64         `json:"dropped"`
	RunMeanMs           neighbourMinutes  `json:"run_mean_ms"`
	ServerCalls         *neighbourMinutes `json:"server_calls,omitempty"`
	ServerMeanMs        *neighbourMinutes `json:"server_mean_ms,omitempty"`
	ServerMeanBlocks    float64           `json:"server_mean_blocks,omitempty"`
	ServerBlocks        *neighbourMinutes `json:"server_blocks,omitempty"`
	ProductionTuples    *neighbourMinutes `json:"production_tuples,omitempty"`
	Tuples              *[60]int64        `json:"tuples,omitempty"`
	TuplesWritten       *[60]int64        `json:"tuples_written,omitempty"`
	FirstError          string            `json:"first_error,omitempty"`

	AddedCalls            neighbourMinutes `json:"added_calls,omitzero"`
	AddedMeanMs           neighbourMinutes `json:"added_mean_ms,omitzero"`
	AddedIOMeanMs         neighbourMinutes `json:"added_io_mean_ms,omitzero"`
	AddedPlanMeanMs       neighbourMinutes `json:"added_plan_mean_ms,omitzero"`
	AddedMeanBlocks       float64          `json:"added_mean_blocks,omitempty"`
	AddedBlocks           neighbourMinutes `json:"added_blocks,omitzero"`
	AddedPlanBlocks       neighbourMinutes `json:"added_plan_blocks,omitzero"`
	AddedRows             neighbourMinutes `json:"added_rows,omitzero"`
	AddedBytes            neighbourMinutes `json:"added_bytes,omitzero"`
	WarmupCalls           float64          `json:"warmup_calls,omitempty"`
	WarmupMeanMs          float64          `json:"warmup_mean_ms,omitempty"`
	WarmupAddedCalls      float64          `json:"warmup_added_calls,omitempty"`
	WarmupAddedMeanMs     float64          `json:"warmup_added_mean_ms,omitempty"`
	WarmupAddedIOMeanMs   float64          `json:"warmup_added_io_mean_ms,omitempty"`
	WarmupAddedPlanMeanMs float64          `json:"warmup_added_plan_mean_ms,omitempty"`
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

const neighbourWriteFloor = 0.95

func serverMinutes(dbs []neighbourDatabaseRun, readings []neighbourReadings, first int) {
	shapes := neighbourShapes{}
	var minutes []map[neighbourShapeKey]neighbourStatReading
	for i := 0; i+1 < len(readings) && first+i < 60; i++ {
		minutes = append(minutes, shapes.statementsBetween(readings[i], readings[i+1]))
	}
	for i := range dbs {
		d := &dbs[i]
		for j := range d.Statements {
			s := &d.Statements[j]
			var calls, mean, blocks neighbourMinutes
			key := neighbourShapeKey{d.TestDatabase, shapes.of(s.Text)}
			for i, counted := range minutes {
				m := first + i
				if got := counted[key]; got.Calls > 0 {
					calls[m] = float64(got.Calls)
					mean[m] = got.ExecMs / float64(got.Calls)
					blocks[m] = float64(got.BlocksHit + got.BlocksRead)
				}
			}
			s.ServerCalls, s.ServerMeanMs, s.ServerBlocks, s.ServerMeanBlocks = &calls, &mean, &blocks, ratio(blocks.sum(), calls.sum())
		}
	}
}
