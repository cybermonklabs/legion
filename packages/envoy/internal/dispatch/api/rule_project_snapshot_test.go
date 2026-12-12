package api

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ruleProjectTableSnapshot struct {
	name    string
	columns []string
	file    string
	rows    int64
}

type ruleProjectSequenceSnapshot struct {
	name   string
	last   int64
	called bool
}

type ruleProjectSnapshot struct {
	tables    []ruleProjectTableSnapshot
	sequences []ruleProjectSequenceSnapshot
}

func ruleProjectCapture(t *testing.T, source, target *store.Store, directory string) *ruleProjectSnapshot {
	t.Helper()
	rows, err := target.Pool.Query(t.Context(), `select c.relname::text,array_agg(a.attname::text order by a.attnum)
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		join pg_attribute a on a.attrelid=c.oid and a.attnum>0 and not a.attisdropped and a.attgenerated=''
		where n.nspname='public' and c.relkind in ('r','p') and not c.relispartition
		group by c.relname order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []ruleProjectTableSnapshot
	for rows.Next() {
		var table ruleProjectTableSnapshot
		if err := rows.Scan(&table.name, &table.columns); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(tables) == 0 {
		t.Fatal("the target template has no production tables to snapshot")
	}
	tx, err := source.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	var writing, reading bool
	if err := tx.QueryRow(t.Context(), `select m.writing,r.reading from public.rule_project_earlier_mark m,public.rule_project_reading r`).Scan(&writing, &reading); err != nil {
		t.Fatal(err)
	}
	if !writing || !reading {
		t.Fatalf("cannot snapshot corpus with copies inactive: writing=%t reading=%t", writing, reading)
	}
	var disabled int
	if err := tx.QueryRow(t.Context(), `select count(*) from pg_trigger t join pg_class c on c.oid=t.tgrelid join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and not t.tgisinternal and t.tgenabled='D'`).Scan(&disabled); err != nil {
		t.Fatal(err)
	}
	if disabled != 0 {
		t.Fatalf("cannot snapshot corpus with %d disabled user trigger(s)", disabled)
	}
	snapshot := &ruleProjectSnapshot{tables: tables}
	for index := range snapshot.tables {
		table := &snapshot.tables[index]
		file, err := os.Create(filepath.Join(directory, table.name+".copy"))
		if err != nil {
			t.Fatal(err)
		}
		table.file = file.Name()
		var columns []string
		for _, column := range table.columns {
			columns = append(columns, pgx.Identifier{column}.Sanitize())
		}
		statement := "copy (select " + strings.Join(columns, ",") + " from public." + pgx.Identifier{table.name}.Sanitize() + ") to stdout (format binary)"
		tag, copyErr := tx.Conn().PgConn().CopyTo(t.Context(), file, statement)
		closeErr := file.Close()
		if copyErr != nil {
			t.Fatalf("snapshot %s: %v", table.name, copyErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		table.rows = tag.RowsAffected()
	}
	sequenceRows, err := tx.Query(t.Context(), `select c.relname::text from pg_class c join pg_namespace n on n.oid=c.relnamespace where n.nspname='public' and c.relkind='S' order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	sequences, err := pgx.CollectRows(sequenceRows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range sequences {
		sequence := ruleProjectSequenceSnapshot{name: name}
		if err := tx.QueryRow(t.Context(), "select last_value,is_called from public."+pgx.Identifier{name}.Sanitize()).Scan(&sequence.last, &sequence.called); err != nil {
			t.Fatal(err)
		}
		snapshot.sequences = append(snapshot.sequences, sequence)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func (snapshot *ruleProjectSnapshot) restore(ctx context.Context, target *store.Store) error {
	type foreignKey struct{ table, name, definition string }
	type trigger struct{ table, name, state string }
	tx, err := target.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	readForeignKeys := func() ([]foreignKey, error) {
		foreignRows, err := tx.Query(ctx, `select c.relname::text,k.conname::text,pg_get_constraintdef(k.oid)
			from pg_constraint k join pg_class c on c.oid=k.conrelid join pg_namespace n on n.oid=c.relnamespace
			where n.nspname='public' and k.contype='f' and k.conparentid=0 order by c.relname,k.conname`)
		if err != nil {
			return nil, err
		}
		var list []foreignKey
		for foreignRows.Next() {
			var key foreignKey
			if err := foreignRows.Scan(&key.table, &key.name, &key.definition); err != nil {
				foreignRows.Close()
				return nil, err
			}
			list = append(list, key)
		}
		err = foreignRows.Err()
		foreignRows.Close()
		return list, err
	}
	readTriggers := func() ([]trigger, error) {
		triggerRows, err := tx.Query(ctx, `select c.relname::text,t.tgname::text,t.tgenabled::text
			from pg_trigger t join pg_class c on c.oid=t.tgrelid join pg_namespace n on n.oid=c.relnamespace
			where n.nspname='public' and not t.tgisinternal and t.tgparentid=0 order by c.relname,t.tgname`)
		if err != nil {
			return nil, err
		}
		var list []trigger
		for triggerRows.Next() {
			var held trigger
			if err := triggerRows.Scan(&held.table, &held.name, &held.state); err != nil {
				triggerRows.Close()
				return nil, err
			}
			list = append(list, held)
		}
		err = triggerRows.Err()
		triggerRows.Close()
		return list, err
	}
	foreignKeys, err := readForeignKeys()
	if err != nil {
		return err
	}
	triggers, err := readTriggers()
	if err != nil {
		return err
	}
	var names []string
	for _, table := range snapshot.tables {
		name := "public." + pgx.Identifier{table.name}.Sanitize()
		names = append(names, name)
		if _, err := tx.Exec(ctx, "alter table "+name+" disable trigger user"); err != nil {
			return err
		}
	}
	for _, key := range foreignKeys {
		if _, err := tx.Exec(ctx, "alter table public."+pgx.Identifier{key.table}.Sanitize()+" drop constraint "+pgx.Identifier{key.name}.Sanitize()); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, "truncate table "+strings.Join(names, ",")); err != nil {
		return err
	}
	for _, table := range snapshot.tables {
		file, err := os.Open(table.file)
		if err != nil {
			return err
		}
		var columns []string
		for _, column := range table.columns {
			columns = append(columns, pgx.Identifier{column}.Sanitize())
		}
		statement := "copy public." + pgx.Identifier{table.name}.Sanitize() + " (" + strings.Join(columns, ",") + ") from stdin (format binary)"
		tag, copyErr := tx.Conn().PgConn().CopyFrom(ctx, file, statement)
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("restore %s: %w", table.name, copyErr)
		}
		if closeErr != nil {
			return closeErr
		}
		if tag.RowsAffected() != table.rows {
			return fmt.Errorf("snapshot of %s held %d rows; restore wrote %d", table.name, table.rows, tag.RowsAffected())
		}
	}
	for _, key := range foreignKeys {
		if _, err := tx.Exec(ctx, "alter table public."+pgx.Identifier{key.table}.Sanitize()+" add constraint "+pgx.Identifier{key.name}.Sanitize()+" "+key.definition); err != nil {
			return err
		}
		var definition string
		if err := tx.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint where conrelid=$1::regclass and conname=$2`, "public."+key.table, key.name).Scan(&definition); err != nil {
			return err
		}
		if definition != key.definition {
			return fmt.Errorf("restoring %s.%s changed its foreign-key definition", key.table, key.name)
		}
	}
	for _, held := range triggers {
		action := "disable"
		switch held.state {
		case "O":
			action = "enable"
		case "R":
			action = "enable replica"
		case "A":
			action = "enable always"
		case "D":
		default:
			return fmt.Errorf("unknown trigger state %q", held.state)
		}
		if _, err := tx.Exec(ctx, "alter table public."+pgx.Identifier{held.table}.Sanitize()+" "+action+" trigger "+pgx.Identifier{held.name}.Sanitize()); err != nil {
			return err
		}
	}
	for _, sequence := range snapshot.sequences {
		if _, err := tx.Exec(ctx, `select setval($1::regclass,$2,$3)`, "public."+sequence.name, sequence.last, sequence.called); err != nil {
			return err
		}
	}
	afterForeignKeys, err := readForeignKeys()
	if err != nil {
		return err
	}
	if !slices.Equal(afterForeignKeys, foreignKeys) {
		return fmt.Errorf("restoring foreign keys left %d constraints, want %d", len(afterForeignKeys), len(foreignKeys))
	}
	afterTriggers, err := readTriggers()
	if err != nil {
		return err
	}
	if !slices.Equal(afterTriggers, triggers) {
		return fmt.Errorf("restoring triggers left mismatched trigger states")
	}
	var writing, reading bool
	if err := tx.QueryRow(ctx, `select m.writing,r.reading from public.rule_project_earlier_mark m,public.rule_project_reading r`).Scan(&writing, &reading); err != nil {
		return err
	}
	if !writing || !reading {
		return fmt.Errorf("restored template left copies inactive: writing=%t reading=%t", writing, reading)
	}
	return tx.Commit(ctx)
}
