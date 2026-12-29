package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

// advisoryKey is one advisory lock's key as pg_locks shows it.
type advisoryKey struct {
	classid, objid int64
	objsubid       int
}

// sqlFunctionCase runs one function of advisorystore.SQLFunctions, or a statement that fires it,
// after the statements of setup, in one transaction. entities gives each row the function takes
// the entity text that row's key hashes after its prefix.
type sqlFunctionCase struct {
	function string
	setup    []string
	run      string
	entities map[*advisorystore.Row]string
}

// TestEachSQLFunctionTakesTheKeyOfItsRows runs each migration function that
// advisorystore.SQLFunctions names on a database with every migration applied (a trigger function
// through a statement that fires it), reads from pg_locks the advisory keys its transaction then
// holds, and compares them with the key each row SQLFunctions gives that function declares
// (Row.Key) for the same entity, computed by Postgres. A function of SQLFunctions with no case
// here, or a case whose rows are not the ones SQLFunctions gives its function, fails it.
func TestEachSQLFunctionTakesTheKeyOfItsRows(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, statement := range []struct{ why, sql string }{
		{"turn off the copy of a new vector, which this setup does not ask for", `alter table embeddings disable trigger meaning_vectors_insert`},
		{"seed a vector of LABL-1", `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
			values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`},
		{"turn the copy of a new vector back on", `alter table embeddings enable trigger meaning_vectors_insert`},
	} {
		if _, err := db.Pool.Exec(ctx, statement.sql); err != nil {
			t.Fatalf("%s: %v", statement.why, err)
		}
	}
	const artifact = "00000000-0000-4000-8000-000000000001"
	ownerLock := func(row *advisorystore.Row, kind, key string) sqlFunctionCase {
		return sqlFunctionCase{
			function: "owner_lock",
			run: fmt.Sprintf(`select * from owner_lock('exclusive', %d, array['%s:%s'], 60, 60)`,
				advisorystore.OwnerLockNamespace, kind, key),
			entities: map[*advisorystore.Row]string{row: key},
		}
	}
	cases := []sqlFunctionCase{
		{
			function: "delivery_change_log",
			run:      `select delivery_change_log('settings', null, null, null, null, null)`,
			entities: map[*advisorystore.Row]string{&advisorystore.DeliveryChangeLog: ""},
		},
		{
			function: "delivery_changes_drain",
			setup:    []string{`select delivery_change_log_pending('issue_facts', null, null, null, null, null)`},
			run:      `select delivery_changes_drain(10)`,
			entities: map[*advisorystore.Row]string{&advisorystore.DeliveryChangeLog: ""},
		},
		{
			function: "meaning_vectors_sync",
			run:      `select meaning_vectors_sync('issue', 'LABL-1', null)`,
			entities: map[*advisorystore.Row]string{&advisorystore.MeaningVectorsOwner: "issue/LABL-1"},
		},
		{
			function: "meaning_vectors_embedding_delete_stmt",
			run:      `delete from embeddings where kind = 'issue' and id = 'LABL-1'`,
			entities: map[*advisorystore.Row]string{&advisorystore.MeaningVectorsOwner: "issue/LABL-1"},
		},
		{
			function: "meaning_vectors_embedding_clear_stmt",
			run:      `update embeddings set embedding = null where kind = 'issue' and id = 'LABL-1'`,
			entities: map[*advisorystore.Row]string{&advisorystore.MeaningVectorsOwner: "issue/LABL-1"},
		},
		{
			function: "meaning_vectors_fill_batch",
			setup:    []string{`update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false`},
			run:      `select written from meaning_vectors_fill_batch(10)`,
			entities: map[*advisorystore.Row]string{&advisorystore.MeaningVectorsOwner: "issue/LABL-1"},
		},
		{
			function: "owner_lock_fleet",
			run:      `select owner_lock_fleet(60, 60)`,
			entities: map[*advisorystore.Row]string{&advisorystore.OwnerLockGate: ""},
		},
		ownerLock(&advisorystore.OwnerIssue, "issue", "LABL-1"),
		ownerLock(&advisorystore.OwnerArtifact, "artifact", artifact),
		ownerLock(&advisorystore.OwnerProject, "project", "LABL"),
		{
			function: "priority_members_lock",
			run:      `select priority_members_lock()`,
			entities: map[*advisorystore.Row]string{&advisorystore.PriorityMembers: ""},
		},
		{
			function: "priority_members_lock_shared",
			run:      `select priority_members_lock_shared()`,
			entities: map[*advisorystore.Row]string{&advisorystore.PriorityMembers: ""},
		},
	}

	covered := make(map[string][]*advisorystore.Row)
	for _, c := range cases {
		covered[c.function] = append(covered[c.function], slices.Collect(maps.Keys(c.entities))...)
	}
	for _, function := range slices.Sorted(maps.Keys(advisorystore.SQLFunctions)) {
		if want, got := rowNames(advisorystore.SQLFunctions[function]), rowNames(covered[function]); !slices.Equal(want, got) {
			t.Errorf("SQLFunctions gives %s the rows %q, and this test runs it for %q: give it a case for each row", function, want, got)
		}
	}
	for function := range covered {
		if _, listed := advisorystore.SQLFunctions[function]; !listed {
			t.Errorf("this test runs %s, which SQLFunctions does not name", function)
		}
	}

	for _, c := range cases {
		name := c.function
		if len(advisorystore.SQLFunctions[c.function]) > 1 {
			name += "/" + rowNames(slices.Collect(maps.Keys(c.entities)))[0]
		}
		t.Run(name, func(t *testing.T) {
			var want []advisoryKey
			for row, entity := range c.entities {
				want = append(want, rowKeyOf(ctx, t, db, row, entity))
			}
			got := heldAdvisoryKeys(ctx, t, db, append(slices.Clone(c.setup), c.run))
			slices.SortFunc(want, compareAdvisoryKeys)
			want = slices.Compact(want)
			if !slices.Equal(got, want) {
				t.Errorf("%s holds the advisory keys %v; its rows %q give %v", c.run, got, rowNames(slices.Collect(maps.Keys(c.entities))), want)
			}
		})
	}
}

// heldAdvisoryKeys runs statements in one transaction, which it rolls back, and answers the
// advisory keys that transaction then holds, sorted.
func heldAdvisoryKeys(ctx context.Context, t *testing.T, db *Store, statements []string) []advisoryKey {
	t.Helper()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rows, err := tx.Query(ctx, `select classid::bigint, objid::bigint, objsubid::int from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory'`)
	if err != nil {
		t.Fatalf("read the transaction's advisory locks: %v", err)
	}
	defer rows.Close()
	var held []advisoryKey
	for rows.Next() {
		var key advisoryKey
		if err := rows.Scan(&key.classid, &key.objid, &key.objsubid); err != nil {
			t.Fatal(err)
		}
		held = append(held, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(held, compareAdvisoryKeys)
	return slices.Compact(held)
}

// rowKeyOf computes in Postgres the advisory key that row's Key gives entity, the text each hashed
// part of the key hashes after its prefix: a pair of int4 parts, or one bigint, which pg_locks
// shows split into its high and low 32 bits.
func rowKeyOf(ctx context.Context, t *testing.T, db *Store, row *advisorystore.Row, entity string) advisoryKey {
	t.Helper()
	var args []any
	part := func(p advisorystore.KeyPart) string {
		if p.Transform != 0 {
			t.Fatalf("%s's key transforms its input, which this test does not compute", row.Name)
		}
		var text any = p.Text
		switch p.Form {
		case advisorystore.HashInput, advisorystore.ExtendedHashInput:
			text = p.Text + entity
		case advisorystore.Literal:
			text = p.Number
		}
		args = append(args, text)
		at := "$" + strconv.Itoa(len(args))
		switch p.Form {
		case advisorystore.Literal:
			return at + "::bigint"
		case advisorystore.HashLiteral, advisorystore.HashInput:
			return "hashtext(" + at + "::text)::bigint"
		case advisorystore.ExtendedHashLiteral, advisorystore.ExtendedHashInput:
			return "hashtextextended(" + at + "::text, 0)"
		}
		t.Fatalf("%s's key has a part of form %d, which this test does not compute", row.Name, p.Form)
		return ""
	}
	var sql string
	if row.Key.Second == (advisorystore.KeyPart{}) {
		sql = "select (key >> 32) & 4294967295, key & 4294967295, 1 from (select " + part(row.Key.First) + " as key) bigint_key"
	} else {
		sql = "select " + part(row.Key.First) + " & 4294967295, " + part(row.Key.Second) + " & 4294967295, 2"
	}
	var key advisoryKey
	if err := db.Pool.QueryRow(ctx, sql, args...).Scan(&key.classid, &key.objid, &key.objsubid); err != nil {
		t.Fatalf("compute %s's key of %q: %v", row.Name, entity, err)
	}
	return key
}

func compareAdvisoryKeys(a, b advisoryKey) int {
	return cmp.Or(cmp.Compare(a.classid, b.classid), cmp.Compare(a.objid, b.objid), cmp.Compare(a.objsubid, b.objsubid))
}

func rowNames(rows []*advisorystore.Row) []string {
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		names = append(names, row.Name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}
