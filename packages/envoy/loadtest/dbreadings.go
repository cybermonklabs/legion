package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

const dbReadingsFileName = "db-readings.json"

const (
	dbReadingEdgeStart = "start"
	dbReadingEdgeEnd   = "end"
)

const (
	dbReadingOK       = "ok"
	dbReadingNotRun   = "not_run"
	dbReadingTimedOut = "timed_out"
	dbReadingFailed   = "failed"
	dbReadingMissing  = "missing"
)

const (
	dbReadingLimitMax     = 120 * time.Second
	dbReadingStatementMax = 64 << 10
	dbReadingParamsMax    = 3
	dbReadingRowsMax      = 1000
	dbReadingRowsBytesMax = 256 << 10
	dbReadingFewRows      = 5
	dbReadingFewBytes     = 2048
)

var dbReadingName = regexp.MustCompile(`^[a-z0-9-]+$`)

var dbReadingParamOIDs = []uint32{pgtype.TimestamptzOID, pgtype.TimestamptzOID, pgtype.Int8OID}

const dbReadingParamsText = "$1 the window's start and $2 its end (the start at the start edge), timestamptz, and $3 the start edge's pg_current_snapshot() xmax, bigint"

type dbReading struct {
	name   string
	edges  []string
	limit  time.Duration
	sql    string
	sha256 string
}

type dbReadingFlags []dbReading

func (r *dbReadingFlags) String() string { return "" }

func (r *dbReadingFlags) Set(value string) error {
	spec, file, found := strings.Cut(value, "=")
	parts := strings.Split(spec, ":")
	if !found || file == "" || len(parts) != 3 {
		return errors.New("it is not NAME:EDGES:LIMIT=FILE")
	}
	name, edges, limitText := parts[0], parts[1], parts[2]
	if !dbReadingName.MatchString(name) {
		return fmt.Errorf("the name %q is not of a-z, 0-9 and '-'", name)
	}
	if slices.ContainsFunc(*r, func(given dbReading) bool { return given.name == name }) {
		return fmt.Errorf("the name %s is given twice", name)
	}
	reading := dbReading{name: name}
	switch edges {
	case dbReadingEdgeStart, dbReadingEdgeEnd:
		reading.edges = []string{edges}
	case dbReadingEdgeStart + "," + dbReadingEdgeEnd:
		reading.edges = []string{dbReadingEdgeStart, dbReadingEdgeEnd}
	default:
		return fmt.Errorf("%s's edges %q are not start, end or start,end", name, edges)
	}
	limit, err := time.ParseDuration(limitText)
	if err != nil || limit < time.Millisecond || limit > dbReadingLimitMax {
		return fmt.Errorf("%s's limit %q is not a Go duration from 1ms to %s", name, limitText, dbReadingLimitMax)
	}
	reading.limit = limit
	b, err := os.ReadFile(file)
	switch {
	case err != nil:
		return fmt.Errorf("%s's statement: %w", name, err)
	case len(b) > dbReadingStatementMax:
		return fmt.Errorf("%s's statement %s is %d bytes, over %d", name, file, len(b), dbReadingStatementMax)
	case strings.TrimSpace(string(b)) == "":
		return fmt.Errorf("%s's file %s holds no statement", name, file)
	}
	sum := sha256.Sum256(b)
	reading.sql, reading.sha256 = string(b), hex.EncodeToString(sum[:])
	*r = append(*r, reading)
	return nil
}

type dbReadingsFile struct {
	WindowStart    *time.Time        `json:"window_start"`
	WindowEnd      *time.Time        `json:"window_end"`
	StartXmax      *int64            `json:"start_xmax"`
	StartXmaxError string            `json:"start_xmax_error,omitempty"`
	Readings       []dbReadingRecord `json:"readings"`
}

type dbReadingRecord struct {
	Name    string            `json:"name"`
	Edges   []string          `json:"edges"`
	Limit   string            `json:"limit"`
	SHA256  string            `json:"sha256"`
	Results []dbReadingResult `json:"results"`
}

type dbReadingResult struct {
	Edge       string            `json:"edge"`
	At         time.Time         `json:"at"`
	DurationMs float64           `json:"duration_ms"`
	State      string            `json:"state"`
	SQLState   string            `json:"sqlstate,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Columns    []string          `json:"columns"`
	Rows       []json.RawMessage `json:"rows"`
	Truncated  bool              `json:"truncated"`
}

type dbReadingsRun struct {
	conn     *pgx.Conn
	readings []dbReading
	file     dbReadingsFile
}

func newDBReadingsRun(conn *pgx.Conn, readings []dbReading) *dbReadingsRun {
	run := &dbReadingsRun{conn: conn, readings: readings, file: dbReadingsFile{Readings: make([]dbReadingRecord, len(readings))}}
	for i, r := range readings {
		run.file.Readings[i] = dbReadingRecord{Name: r.name, Edges: r.edges, Limit: r.limit.String(), SHA256: r.sha256, Results: []dbReadingResult{}}
	}
	return run
}

func (d *dbReadingsRun) check(ctx context.Context) error {
	for _, r := range d.readings {
		sd, err := d.conn.PgConn().Prepare(ctx, "", r.sql, dbReadingParamOIDs)
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.IndeterminateDatatype:
			return fmt.Errorf("-reading %s: its statement has a parameter past $3 (%s); a reading takes %s", r.name, pgErr.Message, dbReadingParamsText)
		case errors.As(err, &pgErr):
		case err != nil:
			return fmt.Errorf("-reading %s: describing its statement: %w", r.name, err)
		case len(sd.ParamOIDs) > dbReadingParamsMax:
			return fmt.Errorf("-reading %s: its statement declares %d parameters; a reading takes %s", r.name, len(sd.ParamOIDs), dbReadingParamsText)
		}
	}
	return nil
}

func (d *dbReadingsRun) begin(edge string, at time.Time) (wait func()) {
	if d == nil {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.atEdge(edge, at)
	}()
	return func() { <-done }
}

func (d *dbReadingsRun) atEdge(edge string, at time.Time) {
	if edge == dbReadingEdgeStart {
		d.file.WindowStart = &at
		ctx, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
		var xmax int64
		if err := d.conn.QueryRow(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text::bigint`).Scan(&xmax); err != nil {
			d.file.StartXmaxError = err.Error()
		} else {
			d.file.StartXmax = &xmax
		}
		cancel()
	} else {
		d.file.WindowEnd = &at
	}
	for i, r := range d.readings {
		if !slices.Contains(r.edges, edge) {
			continue
		}
		var res dbReadingResult
		if d.file.StartXmax == nil {
			res = dbReadingResult{Edge: edge, At: time.Now().UTC(), State: dbReadingFailed, Columns: []string{}, Rows: []json.RawMessage{},
				Reason: "the start edge read no xmax for $3: " + d.file.StartXmaxError}
		} else {
			res = readDBReading(d.conn, r, edge, d.params(edge, at))
		}
		d.file.Readings[i].Results = append(d.file.Readings[i].Results, res)
	}
}

func (d *dbReadingsRun) params(edge string, at time.Time) [][]byte {
	end := *d.file.WindowStart
	if edge == dbReadingEdgeEnd {
		end = at
	}
	return [][]byte{
		[]byte(d.file.WindowStart.UTC().Format(time.RFC3339Nano)),
		[]byte(end.UTC().Format(time.RFC3339Nano)),
		strconv.AppendInt(nil, *d.file.StartXmax, 10),
	}
}

func (d *dbReadingsRun) write(path string) error {
	if d == nil || d.file.WindowStart == nil {
		return nil
	}
	return writeIndentedJSON(path, d.file)
}

func readDBReading(conn *pgx.Conn, r dbReading, edge string, params [][]byte) (res dbReadingResult) {
	res = dbReadingResult{Edge: edge, At: time.Now().UTC(), Columns: []string{}, Rows: []json.RawMessage{}}
	began := time.Now()
	defer func() { res.DurationMs = float64(time.Since(began).Microseconds()) / 1000 }()
	ctx, cancel := context.WithTimeout(context.Background(), r.limit+pgReadTimeout)
	defer cancel()
	if _, err := conn.Exec(ctx, `begin transaction read only`); err != nil {
		res.fail(err)
		return res
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.Background(), pgReadTimeout)
		defer cancel()
		_, _ = conn.Exec(rollback, `rollback`)
	}()
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set local statement_timeout = %d`, r.limit.Milliseconds())); err != nil {
		res.fail(err)
		return res
	}
	sd, err := conn.PgConn().Prepare(ctx, "", r.sql, dbReadingParamOIDs)
	if err != nil {
		res.fail(err)
		return res
	}
	for _, f := range sd.Fields {
		res.Columns = append(res.Columns, f.Name)
	}
	rows := conn.PgConn().ExecPrepared(ctx, "", params, nil, nil)
	size := 0
	for rows.NextRow() {
		if res.Truncated {
			continue
		}
		row := dbReadingRowJSON(sd.Fields, rows.Values())
		if len(res.Rows) == dbReadingRowsMax || size+len(row) > dbReadingRowsBytesMax {
			res.Truncated = true
			continue
		}
		res.Rows = append(res.Rows, row)
		size += len(row)
	}
	if _, err := rows.Close(); err != nil {
		res.Rows, res.Truncated = []json.RawMessage{}, false
		res.fail(err)
		return res
	}
	res.State = dbReadingOK
	return res
}

func (res *dbReadingResult) fail(err error) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		res.State, res.Reason = dbReadingFailed, err.Error()
		return
	}
	res.SQLState, res.Reason = pgErr.Code, pgErr.Message
	switch pgErr.Code {
	case pgerrcode.UndefinedTable, pgerrcode.UndefinedColumn:
		res.State = dbReadingNotRun
	case pgerrcode.QueryCanceled:
		res.State = dbReadingTimedOut
	default:
		res.State = dbReadingFailed
	}
}

var dbReadingJSONOIDs = []uint32{pgtype.Int2OID, pgtype.Int4OID, pgtype.Int8OID, pgtype.OIDOID, pgtype.Float4OID, pgtype.Float8OID, pgtype.NumericOID, pgtype.JSONOID, pgtype.JSONBOID}

func dbReadingRowJSON(fields []pgconn.FieldDescription, values [][]byte) json.RawMessage {
	row := []byte{'['}
	for i, v := range values {
		if i > 0 {
			row = append(row, ',')
		}
		switch oid := fields[i].DataTypeOID; {
		case v == nil:
			row = append(row, "null"...)
		case oid == pgtype.BoolOID:
			row = strconv.AppendBool(row, string(v) == "t")
		case slices.Contains(dbReadingJSONOIDs, oid) && json.Valid(v):
			row = append(row, v...)
		default:
			row = strconv.AppendQuote(row, string(v))
		}
	}
	return append(row, ']')
}

type reportDBReadings struct {
	File     string                `json:"file"`
	FewRows  int                   `json:"few_rows"`
	FewBytes int                   `json:"few_bytes"`
	Unread   string                `json:"unread,omitempty"`
	Lines    []reportDBReadingLine `json:"lines"`
}

type reportDBReadingLine struct {
	Name       string            `json:"name"`
	Edge       string            `json:"edge"`
	At         *time.Time        `json:"at,omitempty"`
	State      string            `json:"state"`
	SQLState   string            `json:"sqlstate,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	DurationMs *float64          `json:"duration_ms,omitempty"`
	RowCount   int               `json:"row_count"`
	Truncated  bool              `json:"truncated,omitempty"`
	Columns    []string          `json:"columns,omitempty"`
	Rows       []json.RawMessage `json:"rows,omitempty"`
}

func readStepDBReadings(step string) *reportDBReadings {
	f, found, err := readStepFile[dbReadingsFile](filepath.Join(step, dbReadingsFileName), "database readings", "a readings file", true)
	if !found && err == nil {
		return nil
	}
	out := &reportDBReadings{File: dbReadingsFileName, FewRows: dbReadingFewRows, FewBytes: dbReadingFewBytes, Lines: []reportDBReadingLine{}}
	if err != nil {
		out.Unread = err.Error()
		return out
	}
	for _, r := range f.Readings {
		for _, edge := range r.Edges {
			i := slices.IndexFunc(r.Results, func(res dbReadingResult) bool { return res.Edge == edge })
			if i < 0 {
				out.Lines = append(out.Lines, reportDBReadingLine{Name: r.Name, Edge: edge, State: dbReadingMissing,
					Reason: "no result: pg-statements ended before it read this edge"})
				continue
			}
			res := r.Results[i]
			line := reportDBReadingLine{Name: r.Name, Edge: edge, At: &res.At, State: res.State, SQLState: res.SQLState, Reason: res.Reason,
				DurationMs: &res.DurationMs, RowCount: len(res.Rows), Truncated: res.Truncated, Columns: res.Columns}
			size := 0
			for _, row := range res.Rows {
				size += len(row)
			}
			if res.State == dbReadingOK && !res.Truncated && len(res.Rows) <= dbReadingFewRows && size <= dbReadingFewBytes {
				line.Rows = res.Rows
			}
			out.Lines = append(out.Lines, line)
		}
	}
	return out
}

func renderDBReadingsMarkdown(b *strings.Builder, r *reportDBReadings) {
	if r == nil {
		return
	}
	fmt.Fprint(b, "\n## Database readings\n\n")
	if r.Unread != "" {
		fmt.Fprintf(b, "Reported, deciding nothing: %s was not read: %s.\n", r.File, r.Unread)
		return
	}
	fmt.Fprintf(b, "Reported, deciding nothing: each named read-only statement of %s (cluster.sh --db-reading) at the window's edges, with %s. A reading's rows are given when they are few: at most %d rows in at most %d bytes of JSON.\n\n",
		r.File, dbReadingParamsText, r.FewRows, r.FewBytes)
	fmt.Fprint(b, "| Reading | Edge | At | State | Rows | Took | Detail |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	for _, l := range r.Lines {
		at, took := "—", "—"
		if l.At != nil {
			at = l.At.UTC().Format(time.RFC3339)
		}
		if l.DurationMs != nil {
			took = strconv.FormatFloat(*l.DurationMs, 'f', -1, 64) + " ms"
		}
		fmt.Fprintf(b, "| %s | %s | %s | %s | %d | %s | %s |\n", l.Name, l.Edge, at, l.State, l.RowCount, took, dbReadingDetail(l))
	}
}

func dbReadingDetail(l reportDBReadingLine) string {
	var detail string
	switch {
	case l.State != dbReadingOK && l.SQLState != "":
		detail = l.SQLState + ": " + l.Reason
	case l.State != dbReadingOK:
		detail = l.Reason
	case l.Rows == nil && l.RowCount > 0:
		detail = fmt.Sprintf("rows not given: more than %d rows or %d bytes of JSON", dbReadingFewRows, dbReadingFewBytes)
		if l.Truncated {
			detail += fmt.Sprintf("; %s keeps the first %d rows or %d KiB of them", dbReadingsFileName, dbReadingRowsMax, dbReadingRowsBytesMax>>10)
		}
	case l.RowCount == 0:
		detail = strings.Join(l.Columns, ", ") + ": no row"
	default:
		rows := make([]string, len(l.Rows))
		for i, row := range l.Rows {
			rows[i] = string(row)
		}
		detail = strings.Join(l.Columns, ", ") + ": " + strings.Join(rows, " ")
	}
	return strings.NewReplacer("|", `\|`, "\n", " ", "\r", " ").Replace(detail)
}
