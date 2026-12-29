package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// oldCatalog holds a row of each stamped table with its keys, in the order in which the key fill takes the tables.
type oldCatalog struct {
	database *Store
	tables   []string
	unkey    map[string]string
}

func openOldCatalog(t *testing.T) oldCatalog {
	t.Helper()
	catalog := oldCatalog{database: openTestStore(t), unkey: map[string]string{}}
	seedContentProjects(t, catalog.database)
	stamped := stampedTables()
	seedContentCatalog(t, catalog.database, stamped)
	if err := catalog.database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	for _, fill := range rowSecurityKeyFills() {
		if !slices.Contains(stamped, fill.table) || slices.Contains(catalog.tables, fill.table) {
			continue
		}
		catalog.tables = append(catalog.tables, fill.table)
		_, stripped := rowSecurityStoredProtection(t, catalog.database, fill.table)
		if len(stripped) != 0 {
			catalog.unkey[fill.table] = `update public.` + fill.table + ` set ` + strings.Join(stripped, ` = null, `) + ` = null`
		}
		if guard := keyFillFixtureOf(keyFill{table: fill.table, progress: fill.table, over: fill.table}, 1).guard; guard != "" {
			changeRow(t, catalog.database, `alter table public.`+fill.table+` disable trigger `+guard)
		}
	}
	return catalog
}

// sources are the tables that rows of name take keys from. The projects stay, since every row of the catalog names one.
func (c oldCatalog) sources(name string) []string {
	var sources []string
	for _, table := range c.tables {
		if table != name && table != "projects" && slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool { return edge.Table == table }) {
			sources = append(sources, table)
		}
	}
	return sources
}

type catalogRows struct {
	keys             string
	complete, closed bool
}

// readBy counts the rows of name that a request of viewer reads, and those among them with NobodyTarget, and says whether
// a request may read the table at all.
func (c oldCatalog) readBy(t *testing.T, tx pgx.Tx, name string, viewer Viewer) (read, closed int, may bool) {
	t.Helper()
	one, err := tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = one.Rollback(t.Context()) }()
	if err := SetViewer(t.Context(), one, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := one.Exec(t.Context(), `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	var columns []string
	for _, column := range rowSecurityMetadataOf(t, name).Columns {
		columns = append(columns, "t."+column.Name)
	}
	err = one.QueryRow(t.Context(), `select count(*), count(*) filter (where jsonb_build_array(`+strings.Join(columns, ", ")+`)::text like '%"`+NobodyTarget+`"%')
		from public.`+name+` t`).Scan(&read, &closed)
	if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		return 0, 0, false
	}
	if err != nil {
		t.Fatalf("read %s as %s: %v", name, viewer.Person, err)
	}
	return read, closed, true
}

func (c oldCatalog) read(t *testing.T, q Queryer, name string) (rows catalogRows) {
	t.Helper()
	metadata := rowSecurityMetadataOf(t, name)
	var columns []string
	for _, column := range metadata.Columns {
		columns = append(columns, "t."+column.Name)
	}
	if err := q.QueryRow(t.Context(), `select coalesce(jsonb_agg(keys order by t.ctid)::text, ''),
		coalesce(bool_and((`+metadata.Complete+`) is true), false), coalesce(bool_or(keys::text like '%"`+NobodyTarget+`"%'), false)
		from public.`+name+` t, lateral jsonb_build_array(`+strings.Join(columns, ", ")+`) keys`).
		Scan(&rows.keys, &rows.complete, &rows.closed); err != nil {
		t.Fatalf("read the keys of %s: %v", name, err)
	}
	return rows
}

func withoutTriggers(ctx context.Context, tx pgx.Tx, statements ...string) error {
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	_, err := tx.Exec(ctx, `set local session_replication_role = origin`)
	return err
}

// takeAway keeps the rows of a table in kept, and saveKept saves them again as a new row is saved.
func takeAway(name string) []string {
	return []string{`create table kept.` + name + ` as select * from public.` + name, `delete from public.` + name}
}

func saveKept(ctx context.Context, tx pgx.Tx, name string) error {
	var columns string
	if err := tx.QueryRow(ctx, `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, name).Scan(&columns); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.`+name+` (`+columns+`) overriding system value select `+columns+` from kept.`+name); err != nil {
		return fmt.Errorf("save the rows of %s: %w", name, err)
	}
	_, err := tx.Exec(ctx, `drop table kept.`+name)
	return err
}

func fillAlone(ctx context.Context, tx pgx.Tx, name string) error {
	statement, err := RowSecurityClasses.fillStatement(name)
	if err != nil {
		return err
	}
	var changed int64
	return tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&changed)
}

// rolledBack runs step in a transaction that does not commit, so the next table finds the catalog as it was.
func (c oldCatalog) rolledBack(t *testing.T, step func(tx pgx.Tx) error) error {
	t.Helper()
	tx, err := c.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	return step(tx)
}

// TestNoRowIsClosedWhileItsSourceIsThere takes every key from the catalog, as every row was stored before the release, and
// then fills or saves the rows of one table before their sources have a key.
func TestNoRowIsClosedWhileItsSourceIsThere(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, `create schema kept`)
	var unkeyed []string
	for _, name := range catalog.tables {
		if statement := catalog.unkey[name]; statement != "" {
			unkeyed = append(unkeyed, statement)
		}
	}
	for _, name := range catalog.tables {
		for way, step := range map[string]func(tx pgx.Tx) error{
			"the fill": func(tx pgx.Tx) error {
				if err := withoutTriggers(t.Context(), tx, unkeyed...); err != nil {
					return err
				}
				return fillAlone(t.Context(), tx, name)
			},
			"a save": func(tx pgx.Tx) error {
				if err := withoutTriggers(t.Context(), tx, slices.Concat(unkeyed, takeAway(name))...); err != nil {
					return err
				}
				return saveKept(t.Context(), tx, name)
			},
		} {
			if err := catalog.rolledBack(t, func(tx pgx.Tx) error {
				if err := step(tx); err != nil {
					return err
				}
				if rows := catalog.read(t, tx, name); rows.closed {
					t.Errorf("%s of %s closes a row whose source is there without a key: %s", way, name, rows.keys)
				}
				return nil
			}); err != nil {
				t.Errorf("%s of %s before its sources have a key: %v", way, name, err)
			}
		}
	}

	if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, func(tx pgx.Tx) error {
		return withoutTriggers(t.Context(), tx, append(unkeyed, `delete from public.key_fills`)...)
	}); err != nil {
		t.Fatal(err)
	}
	if err := catalog.database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	requireRowSecurityExpectedKeys(t, catalog.database, catalog.tables)
	for _, name := range catalog.tables {
		if rows := catalog.read(t, catalog.database.Pool, name); rows.closed || !rows.complete {
			t.Errorf("after the whole fill the rows of %s are closed=%t and complete=%t, want them open and complete: %s", name, rows.closed, rows.complete, rows.keys)
		}
	}
	if counted, err := catalog.database.UnsourcedRows(t.Context()); err != nil || len(counted) != 0 {
		t.Errorf("the fill counts %q without their source (%v), want none", counted, err)
	}
}

// TestARowWithoutItsSourceIsClosedUntilTheSourceComes loses all sources of each table in turn. A row that names one of them
// is then complete and closed, whether the fill or a save finds it so, and has its own keys once the sources are saved. A
// row may keep its keys only where they are the ones that it had, since it then names none of the lost sources. A row that
// names an issue may stay closed when the issue comes, because no trigger passes the keys of a new issue on.
func TestARowWithoutItsSourceIsClosedUntilTheSourceComes(t *testing.T) {
	t.Parallel()
	catalog := openOldCatalog(t)
	changeRow(t, catalog.database, `create schema kept`)
	everybody := Viewer{Person: "carol", Sees: []string{"ALPHA", "BETA", "GAMMA", "SEEDA", "SEEDB"}, Open: true}
	closed := map[string]int{}
	var kept []string
	for _, name := range catalog.tables {
		sources := catalog.sources(name)
		if len(sources) == 0 {
			continue
		}
		before := catalog.read(t, catalog.database.Pool, name)
		var lost, unkeyed []string
		for _, source := range sources {
			lost = append(lost, takeAway(source)...)
		}
		if statement := catalog.unkey[name]; statement != "" {
			unkeyed = append(unkeyed, statement)
		}
		saveSources := func(tx pgx.Tx) error {
			for _, source := range sources {
				if err := saveKept(t.Context(), tx, source); err != nil {
					return err
				}
			}
			return nil
		}
		var readBefore int
		if err := catalog.rolledBack(t, func(tx pgx.Tx) error {
			readBefore, _, _ = catalog.readBy(t, tx, name, everybody)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		requireClosed := func(way string, tx pgx.Tx) {
			t.Helper()
			rows := catalog.read(t, tx, name)
			if !rows.complete || !rows.closed && rows.keys != before.keys {
				t.Errorf("%s of %s without its sources %v gives complete=%t closed=%t %s, want it complete and closed, or as it was: %s",
					way, name, sources, rows.complete, rows.closed, rows.keys, before.keys)
			}
			if !rows.closed {
				return
			}
			closed[way]++
			if read, _, may := catalog.readBy(t, tx, name, everybody); may && read != readBefore {
				t.Errorf("%s of %s without its sources: while everything is public a full member reads %d rows, want the %d from before", way, name, read, readBefore)
			}
			private, err := tx.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = private.Rollback(t.Context()) }()
			if _, err := private.Exec(t.Context(), `update projects set visibility = 'private', owner = 'carol@example.com' where key = 'SEEDB'`); err != nil {
				t.Fatal(err)
			}
			for _, viewer := range []Viewer{everybody, {Person: "dave", Sees: []string{"SEEDA"}, Open: true}, {Person: "erin", Sees: []string{"SEEDA"}}} {
				if _, shown, may := catalog.readBy(t, private, name, viewer); may && shown != 0 {
					t.Errorf("%s of %s without its sources: beside a private project %s reads %d closed rows, want none", way, name, viewer.Person, shown)
				}
			}
		}
		requireAsBefore := func(way string, q Queryer) {
			t.Helper()
			rows := catalog.read(t, q, name)
			if rows.closed && slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool { return edge.Table == "issues" && edge.Required != "" }) {
				kept = append(kept, name)
				return
			}
			if rows.closed || rows.keys != before.keys {
				t.Errorf("%s of %s once its sources %v are saved gives closed=%t %s, want %s", way, name, sources, rows.closed, rows.keys, before.keys)
			}
		}

		if err := catalog.rolledBack(t, func(tx pgx.Tx) error {
			if err := withoutTriggers(t.Context(), tx, slices.Concat(unkeyed, lost)...); err != nil {
				return err
			}
			if err := fillAlone(t.Context(), tx, name); err != nil {
				return err
			}
			requireClosed("the fill", tx)
			if err := saveSources(tx); err != nil {
				return err
			}
			requireAsBefore("the fill", tx)
			return nil
		}); err != nil {
			t.Errorf("fill %s without its sources: %v", name, err)
		}

		held := false
		if err := catalog.rolledBack(t, func(tx pgx.Tx) error {
			if err := withoutTriggers(t.Context(), tx, slices.Concat(unkeyed, lost, takeAway(name))...); err != nil {
				return err
			}
			err := saveKept(t.Context(), tx, name)
			// A trigger can refuse with the same code, but only a foreign key names a constraint.
			if refusal := ReadSQLState(err).PgError(); refusal != nil && refusal.Code == pgerrcode.ForeignKeyViolation && refusal.ConstraintName != "" {
				held = true
				return nil
			}
			if err != nil {
				return err
			}
			requireClosed("a save", tx)
			if err := saveSources(tx); err != nil {
				return err
			}
			requireAsBefore("a save in one transaction with its sources", tx)
			return nil
		}); err != nil {
			t.Errorf("save %s without its sources: %v", name, err)
		}
		if held {
			continue
		}

		for _, step := range []func(tx pgx.Tx) error{
			func(tx pgx.Tx) error {
				return withoutTriggers(t.Context(), tx, slices.Concat(unkeyed, lost, takeAway(name))...)
			},
			func(tx pgx.Tx) error { return saveKept(t.Context(), tx, name) },
			func(tx pgx.Tx) error {
				requireClosed("a save that committed", tx)
				return saveSources(tx)
			},
		} {
			if err := pgx.BeginFunc(t.Context(), catalog.database.Pool, step); err != nil {
				t.Fatalf("save %s and its sources in transactions of their own: %v", name, err)
			}
		}
		requireAsBefore("a save before its sources", catalog.database.Pool)
	}
	slices.Sort(kept)
	t.Logf("closed without their sources: %v of %d tables; still closed once the issue came: %v", closed, len(catalog.tables), slices.Compact(kept))
	if len(kept) == 0 {
		t.Error("every row that names a late issue got its keys, so the exception above and in backfills.md can go")
	}
	if closed["the fill"] == 0 || closed["a save"] == 0 {
		t.Errorf("no table has a row that is closed by the fill and one that is closed by a save: %v", closed)
	}
}

// TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark: a delivery takes the mark of its message, whose
// question is not there, and one missing question is one row to look at.
func TestTheKeyFillCountsTheRowsWithoutTheirSourceAndNoneThatTookTheirMark(t *testing.T) {
	t.Parallel()
	database, classes := openLateLinkStore(t)
	const reviewed = "6e000000-0000-4000-8000-00000000000e"
	want := map[string]int64{"messages": 1, "message_deliveries": 0}
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		for table, lost := range lostSources {
			for _, source := range lost.sources {
				if _, err := tx.Exec(t.Context(), lost.insert, source.fromKind, source.fromID, source.toKind, source.toID); err != nil {
					return fmt.Errorf("store a row of %s from %s: %w", table, source.fromID, err)
				}
				if source.marker != "" {
					want[table]++
				}
			}
		}
		if _, err := tx.Exec(t.Context(), `insert into messages (id, issue_key, author, body)
			values ($1, 'OPEN-1', '{"kind":"system","id":"dispatch-reviewer"}', 'Write question `+lostItem+` again, so that a reader understands it.')`, reviewed); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into message_deliveries (message_id, attempt, delivery, session_id, state) values ($1, 1, 'btw', 'ses-reader', 'sent')`, reviewed)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var fills []keyFill
	for _, fill := range classes.keyFills() {
		if _, counted := want[fill.table]; counted {
			fills = append(fills, fill)
		}
	}
	if err := database.fillKeys(t.Context(), discardLog, classes, fills); err != nil {
		t.Fatal(err)
	}
	var named []string
	for _, table := range slices.Sorted(maps.Keys(want)) {
		var counted int64
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(unsourced, 0) from key_fills where table_name = $1 and done_at is not null`, table).Scan(&counted); err != nil {
			t.Fatalf("read the count of %s: %v", table, err)
		}
		if counted != want[table] {
			t.Errorf("the fill counts %d rows of %s without their source, want %d", counted, table, want[table])
		}
		if want[table] != 0 {
			named = append(named, fmt.Sprintf("%d rows of %s", want[table], table))
		}
	}
	if counted, err := database.UnsourcedRows(t.Context()); err != nil || !slices.Equal(counted, named) {
		t.Errorf("the fill names %q (%v), want %q", counted, err, named)
	}
	var took bool
	if err := database.Pool.QueryRow(t.Context(), `select $2 = any(target_project_keys) from message_deliveries where message_id = $1`, reviewed, NobodyTarget).Scan(&took); err != nil || !took {
		t.Errorf("the delivery took the mark of its message: %t (%v), want true, or the count of 0 says nothing", took, err)
	}
}
