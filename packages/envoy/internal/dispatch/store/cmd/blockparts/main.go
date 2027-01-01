// Command blockparts migrates one empty database as coldmigration does and says which file, and
// which statement of the baseline, hit or read how many shared-buffer blocks.
package main

import (
	"context"
	"encoding/csv"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type nested struct{}

type event struct {
	sql      string
	versions []int
	blocks   int64
}

type statement struct {
	pgmigrate.Part
	blocks, shared int64
}

type meter struct {
	admin      *pgx.Conn
	database   string
	recorded   []int
	events     []event
	flush      bool
	statements []statement
	late       map[string]int64
	reading    int64
	start      int64
	runner     []statement
	tail       func(sql string) error
	failed     error
}

type running struct{}

func (m *meter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(nested{}) != nil {
		return ctx
	}
	if strings.HasPrefix(data.SQL, `insert into "schema_migrations" (version`) {
		for _, arg := range data.Args {
			if version, ok := arg.(int); ok {
				m.recorded = append(m.recorded, version)
			}
		}
	}
	return context.WithValue(ctx, running{}, data.SQL)
}

func (m *meter) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(nested{}) != nil || m.failed != nil {
		return
	}
	sql, _ := ctx.Value(running{}).(string)
	head := strings.ToLower(strings.TrimSpace(sql))
	if head == "commit" {
		m.tail = nil
	}
	if m.tail != nil {
		if m.failed = m.tail(sql); m.failed != nil {
			return
		}
	}
	if !m.flush {
		return
	}
	if head != "commit" && !strings.HasPrefix(head, "vacuum") || data.Err != nil {
		return
	}
	if _, err := conn.Exec(context.WithValue(ctx, nested{}, true), "select pg_stat_force_next_flush()", pgx.QueryExecModeSimpleProtocol); err != nil {
		m.failed = err
		return
	}
	m.mark(ctx, sql)
}

func (m *meter) mark(ctx context.Context, sql string) {
	var blocks int64
	if err := m.admin.QueryRow(ctx, "select blks_hit + blks_read from pg_stat_database where datname = $1", m.database).Scan(&blocks); err != nil {
		m.failed = err
		return
	}
	m.events = append(m.events, event{sql: sql, versions: m.recorded, blocks: blocks})
	m.recorded = nil
}

const counters = `select coalesce(sum(pg_stat_get_xact_blocks_fetched(o)) filter (where not s), 0)::bigint,
	coalesce(sum(pg_stat_get_xact_blocks_fetched(o)) filter (where s), 0)::bigint
	from unnest($1::oid[], $2::bool[]) as r(o, s)`

type relations struct {
	oids   []uint32
	shared []bool
}

func (m *meter) baseline(ctx context.Context, conn *pgx.Conn, sql string) error {
	parts, err := pgmigrate.Parts(sql)
	if err != nil {
		return err
	}
	quiet := context.WithValue(ctx, nested{}, true)
	read := func(list relations) (own, shared int64, err error) {
		err = conn.QueryRow(quiet, counters, list.oids, list.shared).Scan(&own, &shared)
		return own, shared, err
	}
	var all relations
	known := map[uint32]bool{}
	refresh := func() (relations, error) {
		var fresh relations
		rows, err := conn.Query(quiet, "select oid, relisshared from pg_class where relkind in ('r', 'i', 't', 'm', 'S')")
		if err != nil {
			return fresh, err
		}
		for rows.Next() {
			var oid uint32
			var shared bool
			if err := rows.Scan(&oid, &shared); err != nil {
				return fresh, err
			}
			if !known[oid] {
				known[oid] = true
				fresh.oids, fresh.shared = append(fresh.oids, oid), append(fresh.shared, shared)
			}
		}
		all.oids, all.shared = append(all.oids, fresh.oids...), append(all.shared, fresh.shared...)
		return fresh, rows.Err()
	}
	if _, err := refresh(); err != nil {
		return err
	}
	m.start, _, err = read(all)
	if err != nil {
		return err
	}
	own, shared, err := read(all)
	if err != nil {
		return err
	}
	for i, part := range parts {
		if _, err := conn.Exec(quiet, part.SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
			return fmt.Errorf("statement %d: %w", i+1, err)
		}
		afterOwn, afterShared, err := read(all)
		if err != nil {
			return err
		}
		m.statements = append(m.statements, statement{Part: part, blocks: afterOwn - own, shared: afterShared - shared})
		var late int64
		if i+1 == len(parts) || parts[i+1].Kind != part.Kind {
			fresh, err := refresh()
			if err != nil {
				return err
			}
			if late, _, err = read(fresh); err != nil {
				return err
			}
			m.late[part.Kind] += late
		}
		if own, shared, err = read(all); err != nil {
			return err
		}
		m.reading += own - afterOwn - late
	}
	m.tail = func(sql string) error {
		afterOwn, afterShared, err := read(all)
		if err != nil {
			return err
		}
		m.runner = append(m.runner, statement{Part: pgmigrate.Part{Kind: "the runner", Sub: "after the baseline's text", SQL: sql}, blocks: afterOwn - own, shared: afterShared - shared})
		own, shared, err = read(all)
		m.reading += own - afterOwn
		return err
	}
	return nil
}

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "blockparts:", err)
		os.Exit(2)
	}
}

func run(ctx context.Context) (err error) {
	serverURL := flag.String("database-url", "", "the server")
	out := flag.String("out", "", "the directory for the CSV files")
	flush := flag.Bool("files", true, "read the count after each commit")
	each := flag.Bool("statements", true, "send the baseline statement by statement and read the counters after each")
	flag.Parse()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		return err
	}
	names := map[int]string{}
	for _, m := range set {
		names[m.Version] = m.Name
	}
	baseline, _ := pgmigrate.NewestBaseline(set)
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
	m := &meter{admin: admin, database: scratch.Name, late: map[string]int64{}, flush: *flush}
	store.MeasureTracer = m
	if *each {
		pgmigrate.OnBaseline = m.baseline
	}
	database, err := store.Open(ctx, scratch.URL())
	if err != nil {
		return err
	}
	err = database.Migrate(ctx)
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
	m.mark(ctx, "end")
	total := m.events[len(m.events)-1].blocks
	fmt.Printf("total,%d\n", total)
	if *flush {
		if err := m.writeFiles(*out, names, baseline.Version); err != nil {
			return err
		}
	}
	if *each {
		return m.writeStatements(*out, baseline.SQL)
	}
	return nil
}

func (m *meter) writeFiles(dir string, names map[int]string, baseline int) error {
	rows := [][]string{{"order", "version", "part", "blocks"}}
	add := func(version int, part string, blocks int64) {
		v := ""
		if version > 0 {
			v = strconv.Itoa(version)
		}
		rows = append(rows, []string{strconv.Itoa(len(rows)), v, part, strconv.FormatInt(blocks, 10)})
	}
	var before, pending int64
	for _, e := range m.events {
		blocks := e.blocks - before
		before = e.blocks
		switch {
		case e.sql == "end":
			add(0, "after the last file", pending+blocks)
		case strings.HasPrefix(strings.ToLower(e.sql), "vacuum"):
			add(0, e.sql, pending+blocks)
			pending = 0
		case slices.Contains(e.versions, baseline):
			add(0, "before the baseline's transaction commits: the version table and the search settings", pending)
			add(baseline, names[baseline], blocks)
			pending = 0
		case len(e.versions) > 0:
			for _, v := range e.versions {
				add(v, names[v], pending+blocks)
				pending, blocks = 0, 0
			}
		default:
			pending += blocks
		}
	}
	return write(filepath.Join(dir, "files.csv"), rows)
}

func (m *meter) writeStatements(dir, file string) error {
	rows := [][]string{{"order", "line", "kind", "form", "blocks", "shared_blocks_not_in_the_count", "statement"}}
	var sum, late, shared, ran int64
	kinds := map[string][3]int64{}
	line, at := 1, 0
	for i, s := range append(slices.Clone(m.statements), m.runner...) {
		place := ""
		if found := strings.Index(file[at:], s.Text); s.Text != "" && found >= 0 {
			line += strings.Count(file[at:at+found], "\n")
			at += found
			place = strconv.Itoa(line)
		}
		text := strings.Join(strings.Fields(pgmigrate.WithoutComments(s.SQL)), " ")
		if len(text) > 160 {
			text = text[:160]
		}
		rows = append(rows, []string{strconv.Itoa(i + 1), place, s.Kind, s.Sub, strconv.FormatInt(s.blocks, 10), strconv.FormatInt(s.shared, 10), text})
		if i >= len(m.statements) {
			ran += s.blocks
			continue
		}
		k := kinds[s.Kind]
		kinds[s.Kind] = [3]int64{k[0] + 1, k[1] + s.blocks, k[2] + s.shared}
		sum += s.blocks
		shared += s.shared
	}
	if err := write(filepath.Join(dir, "statements.csv"), rows); err != nil {
		return err
	}
	kindRows := [][]string{{"kind", "statements", "blocks_in_known_relations", "blocks_in_relations_it_made", "blocks", "shared_blocks_not_in_the_count"}}
	for kind, k := range kinds {
		kindRows = append(kindRows, []string{kind, strconv.FormatInt(k[0], 10), strconv.FormatInt(k[1], 10), strconv.FormatInt(m.late[kind], 10), strconv.FormatInt(k[1]+m.late[kind], 10), strconv.FormatInt(k[2], 10)})
		late += m.late[kind]
	}
	slices.SortFunc(kindRows[1:], func(a, b []string) int {
		x, _ := strconv.ParseInt(a[4], 10, 64)
		y, _ := strconv.ParseInt(b[4], 10, 64)
		return int(y - x)
	})
	fmt.Printf("statements,%d\nstatement blocks,%d\nblocks in relations made,%d\nthe runner after the text,%d\nthe transaction before the text and the first reading,%d\nreading,%d\nshared,%d\n", len(m.statements), sum, late, ran, m.start, m.reading, shared)
	return write(filepath.Join(dir, "kinds.csv"), kindRows)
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
