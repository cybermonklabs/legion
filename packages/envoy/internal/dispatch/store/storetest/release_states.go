package storetest

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AsReleased puts database in the state that a release leaves, which production serves first: row security is off, no
// stored row has a key that this release adds, and the key fill waits for an operator.
func AsReleased(t testing.TB, database *store.Store) {
	t.Helper()
	changeState(t, database, `update public.row_security_switch set turned_on_at = null, seen_at = null`,
		`update public.key_fill_control set paused = true`,
		`delete from public.key_fills`)
	TakeKeysAway(t, database)
}

// AsTheKeyFillBegins puts database in the state right after an operator has started the key fill: its first table is
// marked and no row has its keys yet. Row security is on, which store.TurnRowSecurityOn refuses before the fill has
// ended, so the policies judge rows without keys.
func AsTheKeyFillBegins(t testing.TB, database *store.Store) {
	t.Helper()
	TurnRowSecurityOn(t, database)
	changeState(t, database, `update public.key_fill_control set paused = false`,
		`delete from public.key_fills`,
		`insert into public.key_fills (table_name, started_at) values ('agent_sessions', now())`)
	TakeKeysAway(t, database)
}

// AsFilled runs the key fill to its end and turns row security on.
func AsFilled(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	changeState(t, database, `update public.key_fill_control set paused = false`)
	if err := database.FillKeys(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("run the key fill to its end: %v", err)
	}
	var tables, open int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where done_at is null) from public.key_fills`).Scan(&tables, &open); err != nil {
		t.Fatalf("read how far the key fill has got: %v", err)
	}
	if tables == 0 || open != 0 {
		t.Fatalf("the key fill has %d of its %d tables left, want none", open, tables)
	}
	TurnRowSecurityOn(t, database)
}

func changeState(t testing.TB, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// TakeKeysAway empties the keys that this release adds to the rows of database, so that each stored row stands as the
// release before wrote it. No trigger runs, and nothing else changes.
func TakeKeysAway(t testing.TB, database *store.Store) {
	t.Helper()
	takeKeysAway(t, database, 1)
}

// TakeHalfTheKeysAway is TakeKeysAway for every second row of each project in each table, its first row among them.
func TakeHalfTheKeysAway(t testing.TB, database *store.Store) {
	t.Helper()
	takeKeysAway(t, database, 2)
}

func takeKeysAway(t testing.TB, database *store.Store, every int) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		tables, err := emptiedKeys(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		for _, table := range tables {
			columns := make([]string, len(table.columns))
			for index, column := range table.columns {
				columns[index] = pgx.Identifier{column}.Sanitize()
			}
			relation, held := pgx.Identifier{"public", table.name}.Sanitize(), "num_nonnulls("+strings.Join(columns, ", ")+") > 0"
			batch.Queue("update "+relation+" set "+strings.Join(columns, " = null, ")+" = null where (tableoid, ctid) in ("+
				"select part, place from (select tableoid as part, ctid as place, row_number() over (partition by to_jsonb(stored) ->> $1 order by ctid) as number from "+
				relation+" stored where "+held+") numbered where (number - 1) % $2 = 0)",
				store.RowSecurityClasses[table.name].KeyColumn(), every)
		}
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		t.Fatalf("take the keys of this release from the stored rows: %v", err)
	}
}

// keysHeldBefore are the key columns that can be null and that the release before has too: its rows hold them.
var keysHeldBefore = map[string]string{
	"definitions":      "project",
	"embeddings":       "project_key",
	"priority_members": "project_key",
	"word_questions":   "project",
}

type emptiedTable struct {
	name    string
	columns []string
}

func emptiedKeys(ctx context.Context, q store.Queryer) ([]emptiedTable, error) {
	var tables, columns []string
	for name, table := range store.RowSecurityClasses {
		if !table.Keyed() || table.View || table.PartitionOf != "" {
			continue
		}
		var keys []string
		for _, column := range store.RowSecurityColumns(store.RowSecurityClasses, name) {
			keys = append(keys, column.Name)
		}
		if table.HasTargets() {
			keys = append(keys, "copied_project_keys", "copied_owner_required", "copied_parties")
		}
		if table.Writer {
			keys = append(keys, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
		}
		if table.Recipient != "" {
			keys = append(keys, "recipient_person", "recipient_decided")
		}
		for _, key := range keys {
			if key != keysHeldBefore[name] && (key != table.KeyColumn() || !namesItsOwnProject(table)) {
				tables, columns = append(tables, name), append(columns, key)
			}
		}
	}
	rows, err := q.Query(ctx, `select c.relname::text, array_agg(a.attname::text order by a.attname)
		from (select distinct * from unnest($1::text[], $2::text[])) wanted(relation, attribute)
		join pg_catalog.pg_class c on c.oid = to_regclass('public.' || quote_ident(wanted.relation))
		join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attname = wanted.attribute
		where a.attnum > 0 and not a.attisdropped and not a.attnotnull and a.attgenerated = ''
		group by c.relname order by c.relname`, tables, columns)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (emptiedTable, error) {
		var table emptiedTable
		err := row.Scan(&table.name, &table.columns)
		return table, err
	})
}

func namesItsOwnProject(table store.RowSecurityTable) bool {
	if len(table.CustomKeyColumns) != 0 || table.Writer {
		return false
	}
	return len(table.Parents) == 0 || slices.ContainsFunc(table.Parents, func(parent store.RowSecurityParent) bool {
		return strings.HasSuffix(parent.On, "t."+table.KeyColumn())
	})
}
