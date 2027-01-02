package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copyTitleMinLength   = 24
	copyTitleSampleSize  = 200
	copyTitleEventScan   = 100000
	copyTitleConnections = 4
	copyTitleLegion      = `^Legion \S+ · \S+$`
	copyScratchSchema    = "loadtest_copy"
	copyTitleSampleTable = copyScratchSchema + ".title_sample"
	copyTitleSeedSkip    = "seed copy: the sample is empty, as dispatch-seed writes only Legion titles and no cwd"
)

var copyTitleAcceptEntry = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*){1,2}$`)

type copyTitleCheckResult struct {
	Skipped     string          `json:"skipped,omitempty"`
	Titles      int             `json:"titles"`
	Directories int             `json:"directories"`
	Tables      int             `json:"tables"`
	Columns     int             `json:"columns"`
	Seconds     float64         `json:"seconds"`
	Held        []copyTitleHeld `json:"held"`
	Accepted    []copyTitleHeld `json:"accepted"`
}

type copyTitleHeld struct {
	Column string `json:"column"`
	Rows   int64  `json:"rows"`
}

type copyTitleSample struct {
	titles, directories []string
}

type copyTitleCheck struct {
	progress copyProgress
	rec      *copyRecord
	logger   *log.Logger
	sample   copyTitleSample
	result   *copyTitleCheckResult
}

func parseTitleCheckAccept(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var columns []string
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if !copyTitleAcceptEntry.MatchString(entry) {
			return nil, fmt.Errorf("-title-check-accept %q holds %q, which is no table.column or schema.table.column: the flag accepts only columns named as the title check names them", raw, entry)
		}
		columns = append(columns, entry)
	}
	return columns, nil
}

func startCopyTitleCheck(ctx context.Context, pool *store.Pool, progress copyProgress, rec *copyRecord, logger *log.Logger) (*copyTitleCheck, error) {
	c := &copyTitleCheck{progress: progress, rec: rec, logger: logger}
	recorded, err := c.read(ctx)
	if err != nil {
		return nil, err
	}
	if recorded != nil {
		rec.TitleCheck = recorded
		if recorded.Skipped != "" {
			logger.Printf("title check: skipped, as recorded: %s", recorded.Skipped)
			return nil, nil
		}
		logger.Printf("title check: resuming from its recorded count of %d columns of %d tables over %d session titles and %d origin directories; the copy counts nothing again",
			recorded.Columns, recorded.Tables, recorded.Titles, recorded.Directories)
		c.result = recorded
		return c, nil
	}
	if c.sample, err = savedCopyTitles(ctx, pool); err != nil {
		return nil, err
	}
	if len(c.sample.values()) > 0 {
		logger.Printf("title check: going on with the %d session titles and %d origin directories that an earlier run sampled", len(c.sample.titles), len(c.sample.directories))
		return c, nil
	}
	started := time.Now()
	sample, err := sampleCopyTitles(ctx, pool)
	if err != nil {
		return nil, err
	}
	logger.Printf("title check: sampled %d session titles and %d origin directories in %.3f s, of %d characters or more and not x's alone, from the origins of the newest %d events' actors and session_titles, leaving out Legion's role titles; the values stay in the table %s until the count is recorded",
		len(sample.titles), len(sample.directories), time.Since(started).Seconds(), copyTitleMinLength, copyTitleEventScan, copyTitleSampleTable)
	if len(sample.titles)+len(sample.directories) > 0 {
		c.sample = sample
		return c, sample.save(ctx, pool)
	}
	if rec.Source.Kind != copySourceSeed {
		kind := rec.Source.Kind
		if kind == "" {
			kind = "naming no kind"
		}
		return nil, fmt.Errorf("title check: the check could not run on this copy (source %s): its database holds no session title or origin directory of %d characters or more that is not x's alone, so no sample is left to count, as when an earlier run masked every one and lost its sample; no -title-check-accept passes it: copy the dump again from its start",
			kind, copyTitleMinLength)
	}
	result := &copyTitleCheckResult{Skipped: copyTitleSeedSkip}
	if err := c.record(ctx, pool, result); err != nil {
		return nil, err
	}
	rec.TitleCheck = result
	logger.Printf("title check: skipped: %s", copyTitleSeedSkip)
	return nil, nil
}

func (c *copyTitleCheck) run(ctx context.Context, pool *store.Pool, accept []string) error {
	if c == nil {
		return nil
	}
	if c.result == nil {
		count, err := countCopyTitles(ctx, pool, c.sample.values(), c.logger)
		if err != nil {
			return fmt.Errorf("title check: %w", err)
		}
		c.result = &copyTitleCheckResult{Titles: len(c.sample.titles), Directories: len(c.sample.directories), Tables: count.Tables,
			Columns: count.Columns, Seconds: count.Seconds, Held: count.Held, Accepted: []copyTitleHeld{}}
		c.sample = copyTitleSample{}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := c.record(ctx, tx, c.result); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "drop table if exists "+copyTitleSampleTable)
			return err
		}); err != nil {
			return err
		}
	}
	result := c.result
	accepted := map[string]bool{}
	for _, held := range result.Accepted {
		accepted[held.Column] = true
	}
	for _, column := range accept {
		accepted[column] = true
	}
	ok, refused := []copyTitleHeld{}, 0
	var parts []string
	for _, held := range result.Held {
		state := "not accepted"
		if accepted[held.Column] {
			ok = append(ok, held)
			state = "accepted"
		} else {
			refused++
		}
		parts = append(parts, fmt.Sprintf("%s %s (%s)", held.Column, plural(int(held.Rows), "row"), state))
	}
	for _, column := range accept {
		if !slices.ContainsFunc(result.Held, func(h copyTitleHeld) bool { return h.Column == column }) {
			c.logger.Printf("title check: -title-check-accept names %s, which holds no sampled value", column)
		}
	}
	if !slices.Equal(ok, result.Accepted) {
		result.Accepted = ok
		if err := c.record(ctx, pool, result); err != nil {
			return err
		}
	}
	c.rec.TitleCheck = result
	if len(result.Held) == 0 {
		c.logger.Printf("title check: no column holds a sampled session title or origin directory; the copy goes on")
		return nil
	}
	verb := "hold"
	if len(result.Held) == 1 {
		verb = "holds"
	}
	line := fmt.Sprintf("%s %s rows with a session title or origin directory sampled before the masking: %s",
		plural(len(result.Held), "column"), verb, strings.Join(parts, ", "))
	if refused > 0 {
		c.logger.Printf("title check: %s", line)
		return fmt.Errorf("title check: %s. The copy stops here, before a dump or a replica of it: read each column, and resume the copy with -title-check-accept naming each one that holds a person's own public text", line)
	}
	c.logger.Printf("title check: %s; each is accepted, so the copy goes on", line)
	return nil
}

func (c *copyTitleCheck) read(ctx context.Context) (*copyTitleCheckResult, error) {
	var raw []byte
	err := c.progress.pool.QueryRow(ctx, `select record from public.loadtest_copy_progress
		where copy_id = $1 and step = $2 and table_name = '' and replica = 0`, c.progress.copyID, copyStepTitleCheck).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the title check's record: %w", err)
	}
	var result copyTitleCheckResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("decode the title check's record: %w", err)
	}
	return &result, nil
}

func (c *copyTitleCheck) record(ctx context.Context, q copyExecer, result *copyTitleCheckResult) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return c.progress.markRaw(ctx, q, copyStepTitleCheck, "", 0, raw)
}

const (
	copyTitleSampleTitlesSQL = `select v from (
		select v, max(at) as at from (
			select e.actor -> 'origin' ->> 'session_title' as v, e.created_at as at
			from (select actor, created_at from events order by id desc limit $1) e
			union all
			select title, titled_at from session_titles
		) s
		where char_length(v) >= $2 and translate(v, 'x' || chr(10), '') <> '' and v !~ $4
		group by v
	) d order by at desc, v limit $3`
	copyTitleSampleDirectoriesSQL = `select v from (
		select e.actor -> 'origin' ->> 'cwd' as v, max(e.created_at) as at
		from (select actor, created_at from events order by id desc limit $1) e
		group by 1
	) d where char_length(v) >= $2 and translate(v, 'x' || chr(10), '') <> ''
	order by at desc, v limit $3`
)

func sampleCopyTitles(ctx context.Context, pool *store.Pool) (copyTitleSample, error) {
	var sample copyTitleSample
	for _, read := range []struct {
		what string
		sql  string
		args []any
		into *[]string
	}{
		{"session titles", copyTitleSampleTitlesSQL, []any{copyTitleEventScan, copyTitleMinLength, copyTitleSampleSize, copyTitleLegion}, &sample.titles},
		{"origin directories", copyTitleSampleDirectoriesSQL, []any{copyTitleEventScan, copyTitleMinLength, copyTitleSampleSize}, &sample.directories},
	} {
		rows, err := pool.Query(ctx, read.sql, read.args...)
		if err != nil {
			return copyTitleSample{}, fmt.Errorf("title check: sample the %s: %w", read.what, err)
		}
		values, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return copyTitleSample{}, fmt.Errorf("title check: sample the %s: %w", read.what, err)
		}
		*read.into = values
	}
	return sample, nil
}

// save keeps the sample in the database: a run that goes on after the masking has nothing left to sample.
func (s copyTitleSample) save(ctx context.Context, pool *store.Pool) error {
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "create schema if not exists "+copyScratchSchema); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "create table "+copyTitleSampleTable+" (titles text[], directories text[])"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into "+copyTitleSampleTable+" values ($1, $2)", s.titles, s.directories)
		return err
	}); err != nil {
		return fmt.Errorf("title check: keep the sample: %w", err)
	}
	return nil
}

func savedCopyTitles(ctx context.Context, pool *store.Pool) (copyTitleSample, error) {
	var s copyTitleSample
	var saved bool
	err := pool.QueryRow(ctx, "select to_regclass($1) is not null", copyTitleSampleTable).Scan(&saved)
	if err == nil && saved {
		err = pool.QueryRow(ctx, "select titles, directories from "+copyTitleSampleTable).Scan(&s.titles, &s.directories)
	}
	if err != nil {
		return s, fmt.Errorf("title check: read the sample of an earlier run: %w", err)
	}
	return s, nil
}

func (s copyTitleSample) values() []string {
	values := append(slices.Clone(s.titles), s.directories...)
	slices.Sort(values)
	return slices.Compact(values)
}

type copyTitleCount struct {
	Tables, Columns int
	Seconds         float64
	Held            []copyTitleHeld
}

type copyTitleTable struct {
	schema, name string
	columns      []string
	exprs        []string
}

func (t copyTitleTable) qualified(column string) string {
	if t.schema == "public" {
		return t.name + "." + column
	}
	return t.schema + "." + t.name + "." + column
}

// copyTitleColumnsSQL asks for each table's size once, since every call reads the state of each of the
// table's files.
const copyTitleColumnsSQL = `select n.nspname::text, c.relname::text, a.attname::text,
		case
			when bt.typname = 'bytea' then 'bytea'
			when bt.typname in ('json', 'jsonb') then 'json'
			when bt.typcategory = 'S' then 'text'
			when bt.typcategory = 'A' and (et.typcategory = 'S' or et.typname in ('json', 'jsonb')) then 'array'
		end
	from (select oid, relname, relnamespace, pg_total_relation_size(oid) as size from pg_class where relkind = 'r') c
	join pg_namespace n on n.oid = c.relnamespace
	join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
	join pg_type ty on ty.oid = a.atttypid
	join pg_type bt on bt.oid = case when ty.typtype = 'd' then ty.typbasetype else ty.oid end
	left join pg_type et on et.oid = bt.typelem
	where n.nspname not in ('pg_catalog', 'information_schema', $1) and n.nspname not like 'pg\_%'
	order by c.size desc, n.nspname, c.relname, a.attnum`

func copyTitleTables(ctx context.Context, pool *store.Pool) ([]copyTitleTable, error) {
	rows, err := pool.Query(ctx, copyTitleColumnsSQL, copyScratchSchema)
	if err != nil {
		return nil, fmt.Errorf("list the text and JSON columns: %w", err)
	}
	var tables []copyTitleTable
	var schema, table, column string
	var kind *string
	if _, err := pgx.ForEachRow(rows, []any{&schema, &table, &column, &kind}, func() error {
		if kind == nil {
			return nil
		}
		col := "t." + quoteIdent(column)
		expr := col + "::text"
		switch *kind {
		case "bytea":
			expr = col
		case "array":
			expr = "array_to_string(" + col + "::text[], E'\\n')"
		}
		if n := len(tables); n == 0 || tables[n-1].schema != schema || tables[n-1].name != table {
			tables = append(tables, copyTitleTable{schema: schema, name: table})
		}
		last := &tables[len(tables)-1]
		last.columns = append(last.columns, column)
		last.exprs = append(last.exprs, expr)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list the text and JSON columns: %w", err)
	}
	return tables, nil
}

func countCopyTitles(ctx context.Context, pool *store.Pool, values []string, logger *log.Logger) (copyTitleCount, error) {
	started := time.Now()
	tables, err := copyTitleTables(ctx, pool)
	if err != nil {
		return copyTitleCount{}, err
	}
	matcher := newCopyTitleMatcher(values)
	var mu sync.Mutex
	var count copyTitleCount
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(copyTitleConnections)
	for _, table := range tables {
		g.Go(func() error {
			tableStarted := time.Now()
			held, rows, err := scanCopyTitleTable(gctx, pool, table, matcher)
			if err != nil {
				return fmt.Errorf("count the rows of %s.%s: %w", table.schema, table.name, err)
			}
			logger.Printf("title check: counted %s.%s, %d columns over %d rows, in %.3f s", table.schema, table.name, len(table.columns), rows, time.Since(tableStarted).Seconds())
			mu.Lock()
			defer mu.Unlock()
			count.Tables++
			count.Columns += len(table.columns)
			for i, n := range held {
				if n > 0 {
					count.Held = append(count.Held, copyTitleHeld{Column: table.qualified(table.columns[i]), Rows: n})
				}
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return copyTitleCount{}, err
	}
	slices.SortFunc(count.Held, func(a, b copyTitleHeld) int { return strings.Compare(a.Column, b.Column) })
	if count.Held == nil {
		count.Held = []copyTitleHeld{}
	}
	count.Seconds = time.Since(started).Seconds()
	logger.Printf("title check: counted %d columns of %d tables in %.3f s on %d connections; left out the schema %s, which holds the sample itself and which the copy drops before it ends",
		count.Columns, count.Tables, count.Seconds, copyTitleConnections, copyScratchSchema)
	return count, nil
}

func scanCopyTitleTable(ctx context.Context, pool *store.Pool, table copyTitleTable, matcher *copyTitleMatcher) ([]int64, int64, error) {
	rows, err := pool.Query(ctx, "select "+strings.Join(table.exprs, ", ")+" from only "+quoteIdent(table.schema)+"."+quoteIdent(table.name)+" t")
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	held := make([]int64, len(table.columns))
	var n int64
	for rows.Next() {
		n++
		for i, raw := range rows.RawValues() {
			if matcher.holds(raw) {
				held[i]++
			}
		}
	}
	return held, n, rows.Err()
}

const copyTitleHashBase = 1099511628211

type copyTitleMatcher struct {
	window int
	power  uint64
	bits   []uint64
	forms  map[uint64][][]byte
}

func newCopyTitleMatcher(values []string) *copyTitleMatcher {
	var forms [][]byte
	for _, value := range values {
		for _, form := range copyTitleForms(value) {
			if len(form) > 0 && !slices.ContainsFunc(forms, func(f []byte) bool { return bytes.Equal(f, form) }) {
				forms = append(forms, form)
			}
		}
	}
	m := &copyTitleMatcher{window: copyTitleMinLength, bits: make([]uint64, 1<<14), forms: map[uint64][][]byte{}}
	for _, form := range forms {
		m.window = min(m.window, len(form))
	}
	if len(forms) == 0 {
		return m
	}
	m.power = 1
	for range m.window - 1 {
		m.power *= copyTitleHashBase
	}
	for _, form := range forms {
		folded := bytes.Map(foldASCII, form)
		h := m.hash(folded[:m.window])
		m.bits[(h>>6)&(1<<14-1)] |= 1 << (h & 63)
		m.forms[h] = append(m.forms[h], folded)
	}
	return m
}

func copyTitleForms(value string) [][]byte {
	html, err := json.Marshal(value)
	if err != nil {
		return [][]byte{[]byte(value)}
	}
	var plain bytes.Buffer
	encoder := json.NewEncoder(&plain)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return [][]byte{[]byte(value)}
	}
	return [][]byte{[]byte(value), bytes.Trim(bytes.TrimSpace(plain.Bytes()), `"`), bytes.Trim(html, `"`)}
}

func foldASCII(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}

func foldByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + 'a' - 'A'
	}
	return b
}

func (m *copyTitleMatcher) hash(b []byte) uint64 {
	var h uint64
	for _, c := range b {
		h = h*copyTitleHashBase + uint64(c)
	}
	return h
}

func (m *copyTitleMatcher) holds(text []byte) bool {
	w := m.window
	if len(m.forms) == 0 || len(text) < w {
		return false
	}
	var h uint64
	for _, c := range text[:w] {
		h = h*copyTitleHashBase + uint64(foldByte(c))
	}
	for end := w; ; end++ {
		if m.bits[(h>>6)&(1<<14-1)]&(1<<(h&63)) != 0 && m.formAt(h, text[end-w:]) {
			return true
		}
		if end == len(text) {
			return false
		}
		h = (h-uint64(foldByte(text[end-w]))*m.power)*copyTitleHashBase + uint64(foldByte(text[end]))
	}
}

func (m *copyTitleMatcher) formAt(h uint64, text []byte) bool {
	for _, form := range m.forms[h] {
		if len(text) >= len(form) && equalFoldASCII(text[:len(form)], form) {
			return true
		}
	}
	return false
}

func equalFoldASCII(text, folded []byte) bool {
	for i, c := range text {
		if foldByte(c) != folded[i] {
			return false
		}
	}
	return true
}

func checkCopyScratchGone(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) error {
	var held bool
	var tables []string
	if err := q.QueryRow(ctx, `select n.oid is not null,
			coalesce((select array_agg(c.relname::text order by c.relname) from pg_class c where c.relnamespace = n.oid and c.relkind in ('r', 'p', 'v', 'm', 'f')), '{}')
		from (select 1) one left join pg_namespace n on n.nspname = $1`, copyScratchSchema).Scan(&held, &tables); err != nil {
		return fmt.Errorf("look for the copy's schema %s: %w", copyScratchSchema, err)
	}
	if !held {
		return nil
	}
	holding := "no table"
	if len(tables) > 0 {
		holding = strings.Join(tables, ", ")
	}
	return fmt.Errorf("the copy's schema %s is still there, holding %s: it holds the multiply's snapshots of rows, which the title check leaves out of its count, and the copy's rebuild drops it, so the copy refuses to go on to load while it is there",
		copyScratchSchema, holding)
}
