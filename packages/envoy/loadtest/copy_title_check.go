package main

import (
	"bytes"
	"cmp"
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
	stored, err := storedCopyTitleSample(ctx, pool)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		logger.Printf("title check: going on with the sample of %d session titles and %d origin directories that an earlier try stored in %s before the shift", len(stored.titles), len(stored.directories), copyTitleSampleTable)
		c.sample = *stored
		return c, nil
	}
	refused := func(why string) error {
		return fmt.Errorf("title check: the check could not run on this copy (source %s): %s; no -title-check-accept passes it: copy the dump again from its start", cmp.Or(rec.Source.Kind, "naming no kind"), why)
	}
	for _, table := range []string{"events", "session_titles"} {
		shifted, err := progress.done(ctx, copyStepShift, table, 0)
		if err != nil {
			return nil, err
		}
		if shifted {
			return nil, refused(fmt.Sprintf("the shift has scrubbed %s, and %s holds no sample from before it", table, copyTitleSampleTable))
		}
	}
	started := time.Now()
	sample, err := sampleCopyTitles(ctx, pool)
	if err != nil {
		return nil, err
	}
	logger.Printf("title check: sampled %d session titles and %d origin directories in %.3f s, of %d characters or more and not x's alone, from the origins of the newest %d events' actors and session_titles, leaving out Legion's role titles; %s holds the values until the check is recorded",
		len(sample.titles), len(sample.directories), time.Since(started).Seconds(), copyTitleMinLength, copyTitleEventScan, copyTitleSampleTable)
	if len(sample.titles)+len(sample.directories) > 0 {
		if err := storeCopyTitleSample(ctx, pool, sample); err != nil {
			return nil, err
		}
		c.sample = sample
		return c, nil
	}
	if rec.Source.Kind != copySourceSeed {
		return nil, refused(fmt.Sprintf("its database holds no session title or origin directory of %d characters or more that is not x's alone, so there is no sample to count", copyTitleMinLength))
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
		if err := c.recordCount(ctx, pool); err != nil {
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
	line := fmt.Sprintf("%s %s rows with a session title or origin directory sampled before the shift: %s",
		plural(len(result.Held), "column"), verb, strings.Join(parts, ", "))
	if refused > 0 {
		c.logger.Printf("title check: %s", line)
		return fmt.Errorf("title check: %s. The copy stops before its replicas, so no load starts: read each column, and resume the copy with -title-check-accept naming each one that holds a person's own public text", line)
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

func (c *copyTitleCheck) recordCount(ctx context.Context, pool *store.Pool) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := c.record(ctx, tx, c.result); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "drop table "+copyTitleSampleTable); err != nil {
			return fmt.Errorf("title check: drop the stored sample: %w", err)
		}
		return nil
	})
}

func storeCopyTitleSample(ctx context.Context, pool *store.Pool, sample copyTitleSample) error {
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "create table "+copyTitleSampleTable+" (kind text not null, value text not null)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into loadtest_copy.title_sample select 'title', unnest($1::text[]) union all select 'directory', unnest($2::text[])", sample.titles, sample.directories)
		return err
	}); err != nil {
		return fmt.Errorf("title check: store the sample in %s: %w", copyTitleSampleTable, err)
	}
	return nil
}

func storedCopyTitleSample(ctx context.Context, pool *store.Pool) (*copyTitleSample, error) {
	var held bool
	if err := pool.QueryRow(ctx, "select to_regclass($1) is not null", copyTitleSampleTable).Scan(&held); err != nil {
		return nil, fmt.Errorf("title check: look for %s: %w", copyTitleSampleTable, err)
	}
	if !held {
		return nil, nil
	}
	var sample copyTitleSample
	if err := pool.QueryRow(ctx, `select coalesce(array_agg(value) filter (where kind = 'title'), '{}'), coalesce(array_agg(value) filter (where kind = 'directory'), '{}') from `+copyTitleSampleTable).
		Scan(&sample.titles, &sample.directories); err != nil {
		return nil, fmt.Errorf("title check: read the sample in %s: %w", copyTitleSampleTable, err)
	}
	return &sample, nil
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

const copyTitleColumnsSQL = `select n.nspname::text, c.relname::text, a.attname::text,
		case
			when bt.typname = 'bytea' then 'bytea'
			when bt.typname in ('json', 'jsonb') then 'json'
			when bt.typcategory = 'S' then 'text'
			when bt.typcategory = 'A' and (et.typcategory = 'S' or et.typname in ('json', 'jsonb')) then 'array'
		end
	from pg_class c
	join pg_namespace n on n.oid = c.relnamespace
	join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
	join pg_type ty on ty.oid = a.atttypid
	join pg_type bt on bt.oid = case when ty.typtype = 'd' then ty.typbasetype else ty.oid end
	left join pg_type et on et.oid = bt.typelem
	where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema', $1) and n.nspname not like 'pg\_%'
	order by pg_total_relation_size(c.oid) desc, n.nspname, c.relname, a.attnum`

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
	logger.Printf("title check: counted %d columns of %d tables in %.3f s on %d connections; left out the schema %s, which holds the multiply's snapshots of rows from before the shift and which the rebuild drops before the copy ends",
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
	return fmt.Errorf("the copy's schema %s is still there, holding %s: it holds the multiply's snapshots of rows from before the shift, which the title check leaves out of its count, and the copy's rebuild drops it, so the copy refuses to go on to load while it is there",
		copyScratchSchema, holding)
}
