package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// DatabaseDump is every table of schema public of one database, read in one snapshot, and the
// window of database clock in which the test that wrote it ran: a comparison of two runs of the
// same test binds a value the run generated to its own window (cmd/dispatch's tree comparison).
type DatabaseDump struct {
	WindowStart time.Time                `json:"window_start"`
	WindowEnd   time.Time                `json:"window_end"`
	Tables      map[string]DatabaseTable `json:"tables"`
}

// DatabaseTable is one table: its kind (pg_class.relkind), the table it is a partition of, its
// primary key, its columns' schema, and its rows as row_to_json wrote them, in primary key order (a
// keyless table's by their text). A partitioned table holds no row: its partitions hold them.
type DatabaseTable struct {
	Kind        string                    `json:"kind"`
	PartitionOf string                    `json:"partition_of,omitempty"`
	PrimaryKey  []string                  `json:"primary_key"`
	Columns     map[string]DatabaseColumn `json:"columns"`
	Rows        []json.RawMessage         `json:"rows"`
}

// DatabaseColumn is a column's type, its default and identity, which say what mints its values,
// and the column its foreign key names, as table.column.
type DatabaseColumn struct {
	Type       string `json:"type"`
	Default    string `json:"default"`
	Identity   string `json:"identity"`
	References string `json:"references,omitempty"`
}

type databaseDumpPool interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

// ReadDatabaseDump uses one snapshot so a transaction cannot appear in only some of its tables.
func ReadDatabaseDump(ctx context.Context, pool databaseDumpPool, startedAt time.Time) (DatabaseDump, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return DatabaseDump{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	dump := DatabaseDump{WindowStart: startedAt, Tables: map[string]DatabaseTable{}}
	if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&dump.WindowEnd); err != nil {
		return DatabaseDump{}, err
	}
	listed, err := tx.Query(ctx, `select c.relname::text,c.relkind::text,
		coalesce((select p.relname::text from pg_inherits i join pg_class p on p.oid=i.inhparent where i.inhrelid=c.oid),'')
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where n.nspname='public' and c.relkind in ('r','p') order by c.relname`)
	if err != nil {
		return DatabaseDump{}, err
	}
	type relation struct{ Name, Kind, Parent string }
	tables, err := pgx.CollectRows(listed, pgx.RowToStructByPos[relation])
	if err != nil {
		return DatabaseDump{}, err
	}
	for _, rel := range tables {
		table := DatabaseTable{Kind: rel.Kind, PartitionOf: rel.Parent, PrimaryKey: []string{}, Columns: map[string]DatabaseColumn{}, Rows: []json.RawMessage{}}
		keys, err := tx.Query(ctx, `select a.attname::text from pg_index i
			join pg_attribute a on a.attrelid=i.indrelid and a.attnum=any(i.indkey)
			where i.indrelid=(quote_ident('public')||'.'||quote_ident($1::text))::regclass and i.indisprimary
			order by array_position(i.indkey,a.attnum)`, rel.Name)
		if err != nil {
			return DatabaseDump{}, fmt.Errorf("table %s primary key: %w", rel.Name, err)
		}
		if table.PrimaryKey, err = pgx.CollectRows(keys, pgx.RowTo[string]); err != nil {
			return DatabaseDump{}, err
		}
		columns, err := tx.Query(ctx, `select a.attname::text,format_type(a.atttypid,a.atttypmod),
			coalesce(pg_get_expr(d.adbin,d.adrelid),''),a.attidentity::text,
			coalesce((select rc.relname||'.'||ra.attname from pg_constraint c
				join pg_class rc on rc.oid=c.confrelid
				join pg_attribute ra on ra.attrelid=c.confrelid and ra.attnum=c.confkey[array_position(c.conkey,a.attnum)]
				where c.conrelid=a.attrelid and c.contype='f' and a.attnum=any(c.conkey) limit 1),'')
			from pg_attribute a left join pg_attrdef d on d.adrelid=a.attrelid and d.adnum=a.attnum
			where a.attrelid=(quote_ident('public')||'.'||quote_ident($1::text))::regclass and a.attnum>0 and not a.attisdropped order by a.attnum`, rel.Name)
		if err != nil {
			return DatabaseDump{}, fmt.Errorf("table %s columns: %w", rel.Name, err)
		}
		var name string
		var column DatabaseColumn
		_, err = pgx.ForEachRow(columns, []any{&name, &column.Type, &column.Default, &column.Identity, &column.References}, func() error {
			table.Columns[name] = column
			return nil
		})
		if err != nil {
			return DatabaseDump{}, err
		}
		order := "row_to_json(r)::text"
		if len(table.PrimaryKey) != 0 {
			parts := make([]string, len(table.PrimaryKey))
			for i, key := range table.PrimaryKey {
				parts[i] = pgx.Identifier{"r", key}.Sanitize()
			}
			order = strings.Join(parts, ",")
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`select row_to_json(r)::text from only %s r order by %s`, pgx.Identifier{"public", rel.Name}.Sanitize(), order))
		if err != nil {
			return DatabaseDump{}, fmt.Errorf("table %s rows: %w", rel.Name, err)
		}
		var row string
		if _, err := pgx.ForEachRow(rows, []any{&row}, func() error {
			table.Rows = append(table.Rows, json.RawMessage(row))
			return nil
		}); err != nil {
			return DatabaseDump{}, err
		}
		dump.Tables[rel.Name] = table
	}
	return dump, nil
}

func WriteDatabaseDump(ctx context.Context, pool databaseDumpPool, path string, startedAt time.Time) error {
	dump, err := ReadDatabaseDump(ctx, pool, startedAt)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(dump)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0600)
}

// DumpDatabaseOnCleanup writes, where IDENTIFIER_TREE_DUMP_DIR names a directory, the dump of
// pool's database to <dir>/<t's name>.tables.json when t ends, its window starting now. The tree
// comparison of an owner test reads the file its run on B's tree and its run on H's wrote.
func DumpDatabaseOnCleanup(t *testing.T, pool databaseDumpPool) {
	t.Helper()
	dir := os.Getenv("IDENTIFIER_TREE_DUMP_DIR")
	if dir == "" {
		return
	}
	tx, err := pool.BeginTx(t.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	var started time.Time
	err = tx.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&started)
	_ = tx.Rollback(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filepath.FromSlash(t.Name())+".tables.json")
	t.Cleanup(func() {
		if err := WriteDatabaseDump(context.Background(), pool, path, started); err != nil {
			t.Errorf("write whole-database dump %s: %v", path, err)
		}
	})
}
