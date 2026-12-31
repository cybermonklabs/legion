package storetest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// compareShownMost bounds the differing lines CompareSnapshotServers prints for each side.
const compareShownMost = 100

// CompareSnapshotServers reads the databases of two servers, each named by its socket directory, and
// fails where they differ. It is the compare command of a postgres_snapshot builder whose action
// checks its archive (check = True, bazel/postgres/pg_snapshot_check.sh): the archive restored as a
// test's service restores it, against a second build on the settings the snapshot build runs at
// (pg_snapshot.sh's: its fixed clock, autovacuum off). It reads every database but postgres and the
// two templates PostgreSQL makes, so Open's template and each Snapshot template
// (snapshotDatabaseFacts). A server with no such database, or whose databases hold no table or no
// planner statistic, fails it too, since an equality of nothing proves nothing. Open's template
// alone, a migrated schema that nothing analyzed, holds no statistic.
func CompareSnapshotServers(socketA, socketB string) error {
	ctx := context.Background()
	type side struct {
		facts []string
		err   error
	}
	sides := make([]side, 2)
	done := make(chan struct{})
	for index, socket := range []string{socketA, socketB} {
		go func() {
			defer func() { done <- struct{}{} }()
			sides[index].facts, sides[index].err = snapshotServerFacts(ctx, socket)
		}()
	}
	<-done
	<-done
	for index, socket := range []string{socketA, socketB} {
		if sides[index].err != nil {
			return fmt.Errorf("read the server of %s: %w", socket, sides[index].err)
		}
	}
	onlyA, onlyB := sortedDifference(sides[0].facts, sides[1].facts), sortedDifference(sides[1].facts, sides[0].facts)
	if len(onlyA) > 0 || len(onlyB) > 0 {
		for _, only := range []struct {
			socket string
			lines  []string
		}{{socketA, onlyA}, {socketB, onlyB}} {
			fmt.Printf("compare: %d line(s) only on %s\n", len(only.lines), only.socket)
			for _, line := range only.lines[:min(len(only.lines), compareShownMost)] {
				fmt.Printf("  %s\n", line)
			}
		}
		return fmt.Errorf("the servers of %s and %s differ in %d and %d of %d and %d lines", socketA, socketB, len(onlyA), len(onlyB), len(sides[0].facts), len(sides[1].facts))
	}
	counts := map[string]int{}
	for _, fact := range sides[0].facts {
		counts[strings.SplitN(fact, "\t", 2)[0]]++
	}
	if counts["rows"] == 0 || counts["statistic"] == 0 {
		return fmt.Errorf("the servers of %s and %s hold %d table(s) and %d column statistic(s), so their equality would prove nothing", socketA, socketB, counts["rows"], counts["statistic"])
	}
	fmt.Printf("compare: %s and %s agree on %d lines: %d database(s), %d table(s) by rows, %d relation(s) by pages, tuples and visible pages, %d column statistic(s) whole and %d of sampled tables by presence, %d extended statistic(s), %d sequence(s)\n",
		socketA, socketB, len(sides[0].facts), counts["database"], counts["rows"], counts["class"], counts["statistic"], counts["sampled"], counts["extended"], counts["sequence"])
	return nil
}

// sortedDifference answers the lines of a that b lacks, both sorted.
func sortedDifference(a, b []string) []string {
	var only []string
	for _, line := range a {
		if _, found := slices.BinarySearch(b, line); !found {
			only = append(only, line)
		}
	}
	return only
}

// snapshotServerFacts answers the sorted facts of each database on the server of socket.
func snapshotServerFacts(ctx context.Context, socket string) ([]string, error) {
	conn, err := pgx.Connect(ctx, snapshotSocketURL(socket, "postgres"))
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `
		select datname, coalesce(shobj_description(oid, 'pg_database'), ''), datallowconn
		from pg_database
		where datname not in ('postgres', 'template0', 'template1')
		order by datname`)
	if err != nil {
		return nil, fmt.Errorf("list the databases: %w", err)
	}
	type database struct {
		name, comment string
		open          bool
	}
	databases, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (database, error) {
		var d database
		return d, row.Scan(&d.name, &d.comment, &d.open)
	})
	if err != nil {
		return nil, fmt.Errorf("list the databases: %w", err)
	}
	if len(databases) == 0 {
		return nil, fmt.Errorf("the server holds no database but postgres, template0 and template1")
	}
	var facts []string
	for _, d := range databases {
		facts = append(facts, fmt.Sprintf("database\t%s\tcomment %q, open to connections %t", d.name, d.comment, d.open))
		// A template is closed to connections. The server is the check's own copy, which nothing archives.
		if !d.open {
			if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{d.name}.Sanitize()+" with allow_connections true"); err != nil {
				return nil, fmt.Errorf("open %s to read it: %w", d.name, err)
			}
		}
		databaseFacts, err := snapshotDatabaseFacts(ctx, socket, d.name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", d.name, err)
		}
		facts = append(facts, databaseFacts...)
	}
	slices.Sort(facts)
	return facts, nil
}

// CheckSnapshotCopy compares the complete dumps of two independently filled templates on the
// snapshot action's private server. It closes the checked template and drops the fresh copy before
// the server is archived. On an error the build stops without archiving the server.
func CheckSnapshotCopy(socket, pgDump, checked, fresh string) error {
	if pgDump == "" || checked == fresh || !strings.HasPrefix(checked, snapshotPrefix) || !strings.HasPrefix(fresh, snapshotPrefix) {
		return fmt.Errorf("check two distinct snapshot templates (%q and %q) with the declared pg_dump", checked, fresh)
	}
	ctx, cancel := context.WithTimeout(context.Background(), snapshotFillBound)
	defer cancel()
	conn, err := pgx.Connect(ctx, snapshotSocketURL(socket, "postgres"))
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())

	// By default pg_dump generates a different psql restrict key on every run. Share one random
	// key between the two runs so every byte of their dumps can be compared.
	key := rand.Text()
	dumps := make([]*os.File, 0, 2)
	for _, name := range []string{checked, fresh} {
		if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{name}.Sanitize()+" with allow_connections true"); err != nil {
			return fmt.Errorf("open snapshot template %s to dump it: %w", name, err)
		}
		dump, err := os.CreateTemp(socket, "snapshot-dump-")
		if err != nil {
			return err
		}
		defer os.Remove(dump.Name())
		defer dump.Close()
		cmd := exec.CommandContext(ctx, pgDump, "--no-password", "--restrict-key="+key,
			"--dbname="+snapshotSocketURL(socket, name))
		cmd.Stdout, cmd.Stderr = dump, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("dump snapshot template %s: %w", name, err)
		}
		if _, err := dump.Seek(0, io.SeekStart); err != nil {
			return err
		}
		dumps = append(dumps, dump)
	}
	size, err := equalSnapshotDumps(dumps[0], dumps[1])
	if err != nil {
		reportDumpDifference(dumps[0], dumps[1])
		return fmt.Errorf("compare snapshot template %s with fresh setup %s: %w", checked, fresh, err)
	}
	if _, err := conn.Exec(ctx, "alter database "+pgx.Identifier{checked}.Sanitize()+" with allow_connections false"); err != nil {
		return fmt.Errorf("close checked snapshot template %s: %w", checked, err)
	}
	if _, err := conn.Exec(ctx, "drop database "+pgx.Identifier{fresh}.Sanitize()); err != nil {
		return fmt.Errorf("drop the fresh snapshot comparison copy %s: %w", fresh, err)
	}
	fmt.Printf("snapshot dump check: %s and its fresh setup agree on all %d bytes\n", checked, size)
	return nil
}

func equalSnapshotDumps(first, second io.Reader) (int64, error) {
	var a, b [64 * 1024]byte
	var offset int64
	for {
		n, errA := io.ReadFull(first, a[:])
		m, errB := io.ReadFull(second, b[:])
		for _, err := range []error{errA, errB} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return 0, err
			}
		}
		if !bytes.Equal(a[:n], b[:m]) {
			return 0, fmt.Errorf("the dumps differ in the block starting at byte %d", offset)
		}
		offset += int64(n)
		if errA != nil || errB != nil {
			if offset == 0 {
				return 0, fmt.Errorf("the dumps are both empty")
			}
			return offset, nil
		}
	}
}

func snapshotSocketURL(socket, database string) string {
	return (&url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/" + database,
		RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode(),
	}).String()
}

// snapshotRelations names each relation of the database's own schemas, and each TOAST table and TOAST
// index by the table it serves, since their own names hold an object id that two builds need not share.
const snapshotRelations = `
	with own as (
		select c.oid, c.relkind, c.reltoastrelid, n.nspname || '.' || c.relname as name
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname not in ('pg_catalog', 'information_schema')
			and n.nspname !~ '^pg_(toast|temp_|toast_temp_)'
	)
	select oid, relkind, name from own
	union all
	select t.oid, t.relkind, own.name || ' (TOAST)' from own join pg_class t on t.oid = own.reltoastrelid
	union all
	select i.indexrelid, 'i', own.name || ' (TOAST index)' from own join pg_index i on i.indrelid = own.reltoastrelid`

// snapshotSampled selects each table that ANALYZE samples: one with more rows or pages than the 300
// rows per unit of its largest statistics target that ANALYZE reads (std_typanalyze). ANALYZE picks
// those rows at random, so two builds of the same rows differ in its statistics; for an index, its
// table's sample counts.
const snapshotSampled = `
	select c.oid from pg_class c
	where greatest(c.reltuples, c.relpages) > 300 * greatest(
		(select max(coalesce(nullif(a.attstattarget, -1), current_setting('default_statistics_target')::int))
			from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped),
		(select max(coalesce(nullif(e.stxstattarget, -1), current_setting('default_statistics_target')::int))
			from pg_statistic_ext e where e.stxrelid = c.oid))`

// snapshotDatabaseFacts answers database's facts: each table's row count and the md5 of its rows in primary-key
// order (in the order of their text where it has no primary key); each relation's pages, tuples and
// all-visible pages; each column statistic (pg_statistic) and extended statistic the planner reads,
// whole where ANALYZE read every row and only that it exists where ANALYZE sampled the table
// (snapshotSampled); and each sequence's position. Each is a line of kind, object and value.
func snapshotDatabaseFacts(ctx context.Context, socket, name string) ([]string, error) {
	conn, err := pgx.Connect(ctx, snapshotSocketURL(socket, name))
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	// The text of a row or a statistic depends on these, so both sides read with the same.
	for _, setting := range []string{
		"set timezone = 'UTC'", "set datestyle = 'ISO, YMD'", "set intervalstyle = 'postgres'",
		"set extra_float_digits = 3", "set bytea_output = 'hex'", "set statement_timeout = 0",
	} {
		if _, err := conn.Exec(ctx, setting); err != nil {
			return nil, err
		}
	}
	var facts []string
	collect := func(kind, query string, args ...any) error {
		rows, err := conn.Query(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("read the %s lines: %w", kind, err)
		}
		lines, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			var object, value string
			err := row.Scan(&object, &value)
			return kind + "\t" + name + "\t" + object + "\t" + value, err
		})
		if err != nil {
			return fmt.Errorf("read the %s lines: %w", kind, err)
		}
		facts = append(facts, lines...)
		return nil
	}
	if err := collect("class", `
		select r.name, format('kind %s, pages %s, tuples %s, all-visible pages %s', r.relkind, c.relpages, c.reltuples, c.relallvisible)
		from (`+snapshotRelations+`) r join pg_class c on c.oid = r.oid`); err != nil {
		return nil, err
	}
	if err := collect("statistic", `
		select r.name || '.' || a.attname || case when s.stainherit then ' (inherited)' else '' end,
			concat_ws('; ', 'null fraction ' || s.stanullfrac, 'width ' || s.stawidth, 'distinct ' || s.stadistinct,
				format('kinds %s %s %s %s %s', s.stakind1, s.stakind2, s.stakind3, s.stakind4, s.stakind5),
				'numbers ' || concat_ws(' | ', coalesce(s.stanumbers1::text, '-'), coalesce(s.stanumbers2::text, '-'),
					coalesce(s.stanumbers3::text, '-'), coalesce(s.stanumbers4::text, '-'), coalesce(s.stanumbers5::text, '-')),
				'values ' || concat_ws(' | ', coalesce(s.stavalues1::text, '-'), coalesce(s.stavalues2::text, '-'),
					coalesce(s.stavalues3::text, '-'), coalesce(s.stavalues4::text, '-'), coalesce(s.stavalues5::text, '-')))
		from pg_statistic s
		join (`+snapshotRelations+`) r on r.oid = s.starelid
		join pg_attribute a on a.attrelid = s.starelid and a.attnum = s.staattnum
		left join pg_index i on i.indexrelid = s.starelid
		where coalesce(i.indrelid, s.starelid) not in (`+snapshotSampled+`)`); err != nil {
		return nil, err
	}
	if err := collect("sampled", `
		select r.name || '.' || a.attname || case when s.stainherit then ' (inherited)' else '' end, 'analyzed from a sample'
		from pg_statistic s
		join (`+snapshotRelations+`) r on r.oid = s.starelid
		join pg_attribute a on a.attrelid = s.starelid and a.attnum = s.staattnum
		left join pg_index i on i.indexrelid = s.starelid
		where coalesce(i.indrelid, s.starelid) in (`+snapshotSampled+`)`); err != nil {
		return nil, err
	}
	if err := collect("extended", `
		select n.nspname || '.' || e.stxname || case when d.stxdinherit then ' (inherited)' else '' end,
			case when e.stxrelid in (`+snapshotSampled+`) then 'analyzed from a sample' else
			concat_ws('; ', 'ndistinct ' || coalesce(d.stxdndistinct::text, '-'), 'dependencies ' || coalesce(d.stxddependencies::text, '-'),
				'mcv ' || coalesce(d.stxdmcv::text, '-'), 'expressions ' || coalesce(d.stxdexpr::text, '-')) end
		from pg_statistic_ext e join pg_namespace n on n.oid = e.stxnamespace
		join pg_statistic_ext_data d on d.stxoid = e.oid`); err != nil {
		return nil, err
	}
	if err := collect("sequence", `
		select schemaname || '.' || sequencename, coalesce(last_value::text, 'never read') from pg_sequences`); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, `
		select r.oid, r.name,
			coalesce((select string_agg(quote_ident(a.attname), ', ' order by k.position)
				from pg_index i
				cross join lateral unnest(i.indkey) with ordinality as k(attnum, position)
				join pg_attribute a on a.attrelid = i.indrelid and a.attnum = k.attnum
				where i.indrelid = r.oid and i.indisprimary), '')
		from (`+snapshotRelations+`) r
		where r.relkind in ('r', 'm')
		order by r.name`)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	type table struct {
		oid        uint32
		name, keys string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (table, error) {
		var t table
		return t, row.Scan(&t.oid, &t.name, &t.keys)
	})
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	for _, t := range tables {
		order := "t::text"
		if t.keys != "" {
			order = t.keys
		}
		var value string
		if err := conn.QueryRow(ctx, fmt.Sprintf(
			`select format('%%s rows, md5 %%s', count(*), coalesce(md5(string_agg(md5(t::text), '' order by %s)), '-')) from %s t`,
			order, quotedSnapshotRelation(t.name)),
		).Scan(&value); err != nil {
			return nil, fmt.Errorf("read the rows of %s: %w", t.name, err)
		}
		facts = append(facts, "rows\t"+name+"\t"+t.name+"\t"+value)
	}
	return facts, nil
}

// quotedSnapshotRelation quotes a snapshotRelations name of a table, schema.table.
func quotedSnapshotRelation(name string) string {
	schema, table, _ := strings.Cut(name, ".")
	return pgx.Identifier{schema, table}.Sanitize()
}

// This diagnostic reads only as far as the first differing record. It logs the
// dump section, byte offset and differing field positions without printing values.
func reportDumpDifference(first, second *os.File) {
	for _, dump := range []*os.File{first, second} {
		if _, err := dump.Seek(0, io.SeekStart); err != nil {
			fmt.Fprintln(os.Stderr, "dump diagnostic:", err)
			return
		}
	}
	a, b := bufio.NewReader(first), bufio.NewReader(second)
	var offset int64
	var lineNumber int
	section := "preamble"
	for {
		x, errA := a.ReadString('\n')
		y, errB := b.ReadString('\n')
		lineNumber++
		if x != y {
			fieldsA, fieldsB := strings.Split(x, "\t"), strings.Split(y, "\t")
			var different []int
			for i := range min(len(fieldsA), len(fieldsB)) {
				if fieldsA[i] != fieldsB[i] {
					different = append(different, i+1)
				}
			}
			fmt.Fprintf(os.Stderr, "dump diagnostic: section %q, line %d, byte %d, lengths %d/%d, field counts %d/%d, differing fields %v\n",
				section, lineNumber, offset, len(x), len(y), len(fieldsA), len(fieldsB), different)
			return
		}
		if strings.HasPrefix(x, "COPY ") {
			section = strings.TrimSpace(x)
		} else if x == "\\.\n" {
			section = "after " + section
		}
		if errA != nil || errB != nil {
			fmt.Fprintf(os.Stderr, "dump diagnostic: read stopped at byte %d with %v / %v\n", offset, errA, errB)
			return
		}
		offset += int64(len(x))
	}
}
