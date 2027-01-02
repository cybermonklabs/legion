package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	searchReadFile          = "search-read.json"
	expectSearchReadFlag    = "--expect-search-read"
	campaignSearchReadLimit = 2 * time.Hour

	searchReadCompleteField = "complete"
	searchReadLeftOutField  = "left_out"
	searchReadNoRoom        = ", no room in memory"
	searchReadGrowthBytes   = 256 << 20
	searchReadSlowS         = 15

	searchReadSlowestBytesPerS = 40e6
)

var searchReadOfWords = regexp.MustCompile(`(^|[;,] )(table|index by words)(:|,|$)`)

const searchReadRelationsSQL = `select w.name, pg_relation_size(w.oid), pg_size_bytes(current_setting('effective_cache_size'))
  from pg_class t
 cross join lateral (
   select i.indexrelid, 1, 'index of the long texts'::text from pg_index i where i.indrelid = t.reltoastrelid
   union all
   select to_regclass('public.search_items_search')::oid, 2, 'index by words'
   union all
   select t.oid, 3, 'table'
   union all
   select t.reltoastrelid, 4, 'long texts'
 ) w(oid, step, name)
 where t.oid = to_regclass('public.search_items') and w.oid <> 0
 order by w.step`

type searchReadRelation struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

type searchRead struct {
	Expected            bool       `json:"expected"`
	Line                string     `json:"line,omitempty"`
	LimitS              float64    `json:"limit_s,omitempty"`
	DatabaseStartedAt   *time.Time `json:"database_started_at,omitempty"`
	ReadAt              *time.Time `json:"read_at,omitempty"`
	Pod                 string     `json:"pod,omitempty"`
	Said                string     `json:"said,omitempty"`
	SinceDatabaseStartS *float64   `json:"since_database_start_s,omitempty"`
	WaitedS             *float64   `json:"waited_s,omitempty"`

	Relations     []searchReadRelation `json:"relations,omitempty"`
	CacheBytes    int64                `json:"effective_cache_size_bytes,omitempty"`
	ExpectedBytes *int64               `json:"expected_bytes,omitempty"`
	Bytes         *int64               `json:"bytes,omitempty"`
	LeftOut       string               `json:"left_out,omitempty"`
	Refused       string               `json:"refused,omitempty"`
}

type searchReadCount struct {
	Count     int `json:"count"`
	OverLimit int `json:"over_limit"`
}

type searchesByRead struct {
	LimitS    float64          `json:"limit_s"`
	UntilRead searchReadCount  `json:"until_read"`
	AfterRead *searchReadCount `json:"after_read,omitempty"`
}

func (r *searchRead) judge() {
	fields, _ := serverLineFields(r.Said)
	r.ExpectedBytes, r.Bytes, r.LeftOut, r.Refused = nil, nil, fields[searchReadLeftOutField], ""
	if n, err := strconv.ParseInt(fields["bytes"], 10, 64); err == nil {
		r.Bytes = &n
	}
	if complete, said := fields[searchReadCompleteField]; said {
		if complete != "true" && slices.ContainsFunc(strings.Split(r.LeftOut, "; "), func(part string) bool { return !strings.HasSuffix(part, searchReadNoRoom) }) {
			r.Refused = "it left out more than what has no room in memory: " + r.Said
		}
		return
	}
	var held, expected int64
	for _, relation := range r.Relations {
		held += relation.Bytes
		if held <= r.CacheBytes {
			expected = held
		}
	}
	growth := min(searchReadGrowthBytes, expected/10)
	r.ExpectedBytes = &expected
	switch {
	case r.Bytes == nil:
		r.Refused = "its line gives neither " + searchReadCompleteField + " nor bytes"
	case *r.Bytes < expected-growth:
		r.Refused = fmt.Sprintf("it read %d bytes of the %d that its relations hold and effective_cache_size, %d bytes, has room for",
			*r.Bytes, expected, r.CacheBytes)
	default:
		var upTo int64
		var left []string
		for _, relation := range r.Relations {
			if upTo += relation.Bytes; upTo > *r.Bytes+growth {
				left = append(left, relation.Name)
			}
		}
		r.LeftOut = strings.Join(left, ", ")
	}
}

func (r *searchRead) sinceStart() {
	if r.DatabaseStartedAt != nil && r.ReadAt != nil {
		r.SinceDatabaseStartS = new(r.ReadAt.Sub(*r.DatabaseStartedAt).Seconds())
	}
}

func (r *searchRead) text() string {
	const read = "the pages of search_items into the database machine's memory"
	switch {
	case !r.Expected:
		return "no server was expected to read " + read + ", so nothing was waited for"
	case r.DatabaseStartedAt == nil:
		return "the time to read " + read + " is unknown: no reading gives the database's start"
	case r.ReadAt == nil:
		return "no server had read " + read + " when the step's servers stopped, by their logs"
	}
	after := r.ReadAt.Sub(*r.DatabaseStartedAt)
	s := fmt.Sprintf("%s had read %s %.0f s after the database's start (%.1f min)", r.Pod, read, after.Seconds(), after.Minutes()) + r.saidText()
	if r.ExpectedBytes != nil {
		s += fmt.Sprintf(", of %d bytes expected", *r.ExpectedBytes)
	}
	if r.WaitedS != nil {
		s += fmt.Sprintf(" (the load waited %.0f s for it)", *r.WaitedS)
	}
	switch {
	case r.Refused != "":
		s += "; that read does not count: " + r.Refused
	case r.LeftOut != "" && r.ExpectedBytes != nil:
		s += fmt.Sprintf("; effective_cache_size, %d bytes, has no room for all of its relations; not read whole: %s", r.CacheBytes, r.LeftOut)
	}
	return s
}

func (r *searchRead) saidText() string {
	fields, _ := serverLineFields(r.Said)
	var said []string
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains([]string{"time", "level", "msg"}, name) {
			said = append(said, name+"="+fields[name])
		}
	}
	if len(said) == 0 {
		return ""
	}
	return ", by its line " + strings.Join(said, " ")
}

func (r *searchRead) searches(lines []requestLine, end time.Time) *searchesByRead {
	if r.DatabaseStartedAt == nil {
		return nil
	}
	counted := func(from, to time.Time) searchReadCount {
		var n searchReadCount
		for _, line := range lines {
			if inWindow(line.At, from, to) {
				n.Count++
				if line.ElapsedMS > searchReadSlowS*1000 {
					n.OverLimit++
				}
			}
		}
		return n
	}
	by := &searchesByRead{LimitS: searchReadSlowS}
	if r.ReadAt == nil {
		by.UntilRead = counted(*r.DatabaseStartedAt, end)
		return by
	}
	by.UntilRead, by.AfterRead = counted(*r.DatabaseStartedAt, *r.ReadAt), new(counted(*r.ReadAt, end))
	return by
}

func (by *searchesByRead) text() string {
	if by == nil {
		return ""
	}
	if by.AfterRead == nil {
		return fmt.Sprintf("; %d of the %d searches that ended from the database's start to the step's end took over %.0f s", by.UntilRead.OverLimit, by.UntilRead.Count, by.LimitS)
	}
	return fmt.Sprintf("; %d of the %d searches that ended until then took over %.0f s, and %d of the %d after it", by.UntilRead.OverLimit, by.UntilRead.Count, by.LimitS,
		by.AfterRead.OverLimit, by.AfterRead.Count)
}

func searchReadRestartsText(dir string) []string {
	steps, err := filepath.Glob(filepath.Join(dir, "prewarm-*.json"))
	if err != nil {
		return []string{"the restarts' reads of search_items lost: " + err.Error()}
	}
	var lines []string
	for _, path := range steps {
		if !shapePrewarmStepFile.MatchString(filepath.Base(path)) {
			continue
		}
		step := strings.TrimSuffix(filepath.Base(path), ".json")
		p, _, err := readStepFile[struct {
			SearchRead *searchRead     `json:"search_read"`
			Searches   *searchesByRead `json:"searches_by_read"`
		}](path, "prewarm step", "a prewarm-report output", false)
		switch {
		case err != nil:
			lines = append(lines, "after the restart of "+step+" the read of search_items is lost: "+err.Error())
		case p.SearchRead != nil:
			lines = append(lines, "after the restart of "+step+" "+p.SearchRead.text()+p.Searches.text()+"; its load went on without a wait")
		}
	}
	return lines
}

func searchReadInStep(step, line string, started *time.Time) (*searchRead, error) {
	r := &searchRead{Expected: true, Line: line}
	if started == nil {
		return r, nil
	}
	r.DatabaseStartedAt = new(started.UTC())
	said := " msg=" + strconv.Quote(line)
	_, err := eachStepLogLine(step, func(path, text string) {
		if !strings.Contains(text, said) {
			return
		}
		at, ok := serverLineTime([]byte(text))
		if !ok || at.Before(*started) || (r.ReadAt != nil && !at.Before(*r.ReadAt)) {
			return
		}
		r.ReadAt, r.Said, r.Pod = &at, text, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), finalLogPrefix), finalLogSuffix)
	})
	r.sinceStart()
	return r, err
}

func searchReadConn(ctx context.Context, dsnFile string) (*pgx.Conn, error) {
	dsn, err := readNeighbourDSN(dsnFile)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect to the run's database: %w", err)
	}
	return conn, nil
}

func checkSearchRead(ctx context.Context, dsnFile, in, out string) error {
	r, _, err := readStepFile[searchRead](in, "servers' read of search_items", "replay-mix's record of it", false)
	if err != nil {
		return err
	}
	conn, err := searchReadConn(ctx, dsnFile)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, searchReadRelationsSQL)
	if err != nil {
		return fmt.Errorf("read the sizes of search_items: %w", err)
	}
	r.Relations, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation searchReadRelation, err error) {
		err = row.Scan(&relation.Name, &relation.Bytes, &r.CacheBytes)
		return relation, err
	})
	if err != nil {
		return fmt.Errorf("read the sizes of search_items: %w", err)
	}
	if len(r.Relations) == 0 {
		return errors.New("the run's database holds no table search_items")
	}
	r.judge()
	return writeIndentedJSON(out, r)
}

func printDatabaseStart(ctx context.Context, out io.Writer, dsnFile string) error {
	conn, err := searchReadConn(ctx, dsnFile)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var started time.Time
	if err := conn.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&started); err != nil {
		return fmt.Errorf("read the database's start: %w", err)
	}
	_, err = fmt.Fprintln(out, started.UTC().Format(time.RFC3339Nano))
	return err
}

func (c *campaign) searchReadWait(r campaignPlannedRun) time.Duration {
	if r.Kind == shapeKindControl || argAfterFlag(c.st.Config.ReplayArgs, expectSearchReadFlag) == "" {
		return 0
	}
	return campaignSearchReadLimit
}
