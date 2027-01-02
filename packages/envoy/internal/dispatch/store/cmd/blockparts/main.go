// Command blockparts migrates one empty database as coldmigration does and writes what each step of
// the run, each statement that the runner sends and each statement of the files took: in seconds,
// and where a flag asks for it in shared-buffer blocks.
package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const firstExtra = 20990101000000

type nested struct{}

type running struct{}

type sent struct {
	sql   string
	start time.Duration
	watch bool
}

type span struct {
	step             int
	source           string
	kind, sub, sql   string
	offset, length   int
	start, took      time.Duration
	blocks, shared   int64
	watchesMeanwhile int
}

type step struct {
	name   string
	ended  time.Duration
	blocks int64
}

type meter struct {
	split, flush, count bool
	admin               *pgx.Conn
	database            string
	began               time.Time

	mu      sync.Mutex
	open    int
	watches int

	conn        *pgx.Conn
	transaction *pgx.Conn
	oids        []uint32
	sharedOIDs  []bool
	newest      uint32
	own, shared int64
	reading     int64
	steps       []step
	spans       []span
	failed      error
}

func (m *meter) fail(err error) {
	if err != nil && m.failed == nil {
		m.failed = err
	}
}

func (m *meter) enter() {
	m.mu.Lock()
	m.open++
	m.watches = 0
	m.mu.Unlock()
}

func (m *meter) leave() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.open--
	return m.watches
}

func (m *meter) watchesSeen() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := m.watches
	m.watches = 0
	return seen
}

func (m *meter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nested{}) != nil || m.began.IsZero() {
		return ctx
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &sent{sql: data.SQL, watch: m.open > 0}
	if s.watch {
		m.watches++
	} else {
		m.open++
		m.watches = 0
	}
	s.start = time.Since(m.began)
	return context.WithValue(ctx, running{}, s)
}

func (m *meter) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	s, _ := ctx.Value(running{}).(*sent)
	if s == nil || s.watch || ctx.Value(nested{}) != nil {
		return
	}
	took := time.Since(m.began) - s.start
	watches := m.leave()
	text := strings.Join(strings.Fields(s.sql), " ")
	head := strings.ToLower(text)
	sp := span{step: len(m.steps), source: "runner", sql: text[:min(len(text), 90)], start: s.start, took: took, offset: -1, watchesMeanwhile: watches}
	quiet := context.WithValue(ctx, nested{}, true)
	m.conn = conn
	switch {
	case head == "begin" && m.count:
		m.transaction = conn
		_, err := m.refresh(quiet, conn)
		m.fail(err)
		for range 2 {
			m.own, m.shared, err = m.read(quiet, conn, 0)
			m.fail(err)
		}
	case head == "commit", head == "rollback":
		m.transaction = nil
	case m.transaction == conn && m.transaction != nil:
		m.fail(m.take(quiet, conn, &sp))
	}
	m.spans = append(m.spans, sp)
}

const counters = `select coalesce(sum(pg_stat_get_xact_blocks_fetched(o)) filter (where not s), 0)::bigint,
	coalesce(sum(pg_stat_get_xact_blocks_fetched(o)) filter (where s), 0)::bigint
	from unnest($1::oid[], $2::bool[]) as r(o, s)`

func (m *meter) read(quiet context.Context, conn *pgx.Conn, from int) (own, shared int64, err error) {
	err = conn.QueryRow(quiet, counters, m.oids[from:], m.sharedOIDs[from:]).Scan(&own, &shared)
	return own, shared, err
}

func (m *meter) refresh(quiet context.Context, conn *pgx.Conn) (from int, err error) {
	from = len(m.oids)
	rows, err := conn.Query(quiet, "select oid, relisshared from pg_class where oid > $1::oid and relkind in ('r', 'i', 't', 'm', 'S') order by oid", m.newest)
	if err != nil {
		return from, err
	}
	for rows.Next() {
		var oid uint32
		var shared bool
		if err := rows.Scan(&oid, &shared); err != nil {
			return from, err
		}
		m.oids, m.sharedOIDs, m.newest = append(m.oids, oid), append(m.sharedOIDs, shared), oid
	}
	return from, rows.Err()
}

func (m *meter) take(quiet context.Context, conn *pgx.Conn, sp *span) error {
	own, shared, err := m.read(quiet, conn, 0)
	if err != nil {
		return err
	}
	from, err := m.refresh(quiet, conn)
	if err != nil {
		return err
	}
	var late int64
	if from < len(m.oids) {
		if late, _, err = m.read(quiet, conn, from); err != nil {
			return err
		}
	}
	sp.blocks, sp.shared = own-m.own+late, shared-m.shared
	if m.own, m.shared, err = m.read(quiet, conn, 0); err != nil {
		return err
	}
	m.reading += m.own - own - late
	return nil
}

func (m *meter) text(ctx context.Context, conn *pgx.Conn, migration pgmigrate.Migration) error {
	quiet := context.WithValue(ctx, nested{}, true)
	m.enter()
	defer m.leave()
	parts := []pgmigrate.Part{{Kind: "the whole text", SQL: migration.SQL, Text: migration.SQL}}
	if m.split {
		var err error
		if parts, err = pgmigrate.Parts(migration.SQL); err != nil {
			return err
		}
	}
	for _, part := range parts {
		m.watchesSeen()
		start := time.Since(m.began)
		_, err := conn.Exec(quiet, part.SQL, pgx.QueryExecModeSimpleProtocol)
		took := time.Since(m.began) - start
		watches := m.watchesSeen()
		if err != nil {
			return err
		}
		sp := span{step: len(m.steps), source: "text", kind: part.Kind, sub: part.Sub, offset: part.Offset, length: len(part.Text), start: start, took: took, watchesMeanwhile: watches}
		if m.transaction == conn && m.transaction != nil {
			if err := m.take(quiet, conn, &sp); err != nil {
				return err
			}
		}
		m.spans = append(m.spans, sp)
	}
	return nil
}

func (m *meter) mark(name string) {
	s := step{name: name, ended: time.Since(m.began), blocks: -1}
	if m.flush {
		ctx := context.WithValue(context.Background(), nested{}, true)
		if m.conn != nil && !m.conn.IsClosed() {
			_, err := m.conn.Exec(ctx, "select pg_stat_force_next_flush()", pgx.QueryExecModeSimpleProtocol)
			m.fail(err)
		}
		blocks, err := m.total(ctx)
		m.fail(err)
		s.blocks = blocks
	}
	m.steps = append(m.steps, s)
}

func (m *meter) total(ctx context.Context) (blocks int64, err error) {
	err = m.admin.QueryRow(ctx, "select blks_hit + blks_read from pg_stat_database where datname = $1", m.database).Scan(&blocks)
	return blocks, err
}

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "blockparts:", err)
		os.Exit(2)
	}
}

func withExtra(extra int, text string) func() ([]pgmigrate.Migration, error) {
	return func() ([]pgmigrate.Migration, error) {
		files := fstest.MapFS{}
		entries, err := fs.ReadDir(store.Migrations(), "migrations")
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := "migrations/" + entry.Name()
			data, err := fs.ReadFile(store.Migrations(), name)
			if err != nil {
				return nil, err
			}
			files[name] = &fstest.MapFile{Data: data}
		}
		for i := range extra {
			files[fmt.Sprintf("migrations/%d_extra.up.sql", firstExtra+i)] = &fstest.MapFile{Data: []byte(text)}
		}
		set, err := pgmigrate.LoadBuilt(files, "migrations")
		if err != nil {
			return nil, err
		}
		return set, pgmigrate.RecordEarlierTexts(set, pgmigrate.EarlierTexts{FirstText: true})
	}
}

func run(ctx context.Context) (err error) {
	serverURL := flag.String("database-url", "", "the server")
	out := flag.String("out", "", "the directory for the CSV files")
	label := flag.String("label", "", "the name of this pass")
	split := flag.Bool("split", false, "send each file statement by statement")
	flush := flag.Bool("files", false, "read the count of blocks after each file")
	count := flag.Bool("statements", false, "read the count of blocks after each statement in a transaction")
	extra := flag.Int("extra", -1, "add this many files after the newest one; -1 runs Migrate itself")
	text := flag.String("text", "select 1;\n", "the text of each added file")
	flag.Parse()
	admin, err := testdb.Connect(ctx, "--database-url", *serverURL)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	scratch, err := testdb.CreateScratch(ctx, *serverURL, "template1", "block_parts")
	if err != nil {
		return err
	}
	defer func() {
		if dropped := scratch.Drop(ctx, *serverURL); err == nil {
			err = dropped
		}
	}()
	m := &meter{admin: admin, database: scratch.Name, split: *split, flush: *flush, count: *count}
	store.MeasureTracer, store.MeasureMark, pgmigrate.OnText = m, m.mark, m.text
	database, err := store.Open(ctx, scratch.URL())
	if err != nil {
		return err
	}
	m.began = time.Now()
	if *extra < 0 {
		err = database.Migrate(ctx)
	} else {
		_, err = database.MigrateLoaded(ctx, withExtra(*extra, *text), pgmigrate.Through(math.MaxInt))
	}
	took := time.Since(m.began)
	store.MeasureMark = func(string) {}
	database.Pool.Close()
	if err != nil {
		return err
	}
	if m.failed != nil {
		return m.failed
	}
	for attached := 1; attached > 0; time.Sleep(100 * time.Millisecond) {
		if err := admin.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", scratch.Name).Scan(&attached); err != nil {
			return err
		}
	}
	blocks, err := m.total(ctx)
	if err != nil {
		return err
	}
	m.steps = append(m.steps, step{name: "after the last file", ended: took, blocks: blocks})
	fmt.Printf("pass %s: %.3f s, %d blocks, %d steps, %d statements, %d blocks of reading in transactions\n", *label, took.Seconds(), blocks, len(m.steps), len(m.spans), m.reading)
	return m.write(*out, *label)
}

func (m *meter) write(dir, label string) error {
	micros := func(d time.Duration) string { return strconv.FormatInt(d.Microseconds(), 10) }
	number := func(n int64) string { return strconv.FormatInt(n, 10) }
	steps := [][]string{{"step", "name", "ended_us", "blocks"}}
	for i, s := range m.steps {
		steps = append(steps, []string{strconv.Itoa(i), s.name, micros(s.ended), number(s.blocks)})
	}
	if err := write(filepath.Join(dir, label+".steps.csv"), steps); err != nil {
		return err
	}
	spans := [][]string{{"step", "source", "kind", "sub", "offset", "length", "start_us", "took_us", "blocks", "shared_blocks", "watch_reads", "sql"}}
	for _, s := range m.spans {
		spans = append(spans, []string{strconv.Itoa(s.step), s.source, s.kind, s.sub, strconv.Itoa(s.offset), strconv.Itoa(s.length), micros(s.start), micros(s.took), number(s.blocks), number(s.shared), strconv.Itoa(s.watchesMeanwhile), s.sql})
	}
	return write(filepath.Join(dir, label+".spans.csv"), spans)
}

func write(path string, rows [][]string) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	w := csv.NewWriter(file)
	if err := w.WriteAll(rows); err != nil {
		return err
	}
	return file.Close()
}
