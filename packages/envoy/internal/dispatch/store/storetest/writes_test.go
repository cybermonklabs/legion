package storetest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testdbcost"
)

// writesTemplateKey is the key of the template TestADroppedCloneRecordsEveryKindOfWrite makes
// through OpenFrom: one table that holds one row, and one sequence.
const writesTemplateKey = "the writes' template (TestADroppedCloneRecordsEveryKindOfWrite)"

// writesTemplate is what writesTemplateKey's migrate makes.
var writesTemplate = []string{
	"create table kinds (id int primary key, note text)",
	"insert into kinds (id, note) values (1, 'one')",
	"create sequence kinds_sequence",
}

// writeKinds is each kind of write a test can make in its database: the one statement
// TestADroppedCloneRecordsEveryKindOfWrite plants in a clone of its own, and the attribute of that
// clone's drop span that must read above zero for it. The untouched clone takes no statement, and
// each of writeAttrs must read zero for it.
var writeKinds = []struct{ name, statement, attr string }{
	{"insert", "insert into kinds (id, note) values (2, 'two')", "tuples_inserted"},
	{"update", "update kinds set note = 'changed' where id = 1", "tuples_updated"},
	{"delete", "delete from kinds where id = 1", "tuples_deleted"},
	{"create table", "create table made_here (id int)", "tuples_inserted"},
	{"nextval", "select nextval('kinds_sequence')", "sequence_blocks"},
	{"untouched", "", ""},
}

// writeAttrs is every attribute testdb.ReadWrites records on a drop span that has read.
var writeAttrs = []string{"tuples_inserted", "tuples_updated", "tuples_deleted", "sequence_blocks", "backends_left"}

// migrateWrites makes writesTemplate in the database databaseURL names, on a connection it closes
// before it returns, so the template is left with none.
func migrateWrites(databaseURL string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("connect to the template: %w", err)
	}
	defer conn.Close(context.Background())
	for _, statement := range writesTemplate {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// The drop of a test's database records what the database took in writes (testdb.ReadWrites, in
// goDrop), and that read sees every kind of write a test can make: six clones of one template,
// each given one kind (an insert, an update, a delete, a table created, a nextval) or none, through
// OpenFrom and the background drop its cleanup starts. Each kind reads above zero in its counter,
// the untouched clone reads zero in all of them, and no clone's drop found a backend still
// attached. Each clone's store is closed when its test ends, before its drop (clone).
func TestADroppedCloneRecordsEveryKindOfWrite(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	ready(t)
	dir := testdbcost.Divert(t)
	clones := make([]string, len(writeKinds))
	for i, kind := range writeKinds {
		t.Run(kind.name, func(t *testing.T) {
			database := OpenFrom(t, writesTemplateKey, migrateWrites)
			clones[i] = database.Pool.Config().ConnConfig.Database
			if kind.statement == "" {
				return
			}
			if _, err := database.Pool.Exec(context.Background(), kind.statement); err != nil {
				t.Fatalf("plant the %s in %s: %v", kind.name, clones[i], err)
			}
		})
	}
	// Each subtest's cleanups closed its store and started its database's drop; Run waits for the
	// drops at the binary's end, and this test waits for them here.
	shared.drops.Wait()
	lines := spanLines(t, dir)
	for i, kind := range writeKinds {
		_, attrs, ok := spanOf(lines, "drop", "storetest.dropThenForce", clones[i])
		if !ok {
			t.Errorf("no drop span of the %s clone %s among the %d lines written", kind.name, clones[i], len(lines))
			continue
		}
		t.Logf("the %s clone's drop span: %v", kind.name, attrs)
		if writes, found := attrs["writes"]; found {
			t.Errorf("the %s clone's drop did not read its writes: %v", kind.name, writes)
		}
		if attrs["backends_left"] != float64(0) {
			t.Errorf("the %s clone's drop span names backends_left = %v, want 0: a backend of the clone had not ended", kind.name, attrs["backends_left"])
		}
		if kind.attr == "" {
			for _, name := range writeAttrs {
				if attrs[name] != float64(0) {
					t.Errorf("the untouched clone's drop span names %s = %v, want 0", name, attrs[name])
				}
			}
			continue
		}
		if value, _ := attrs[kind.attr].(float64); value <= 0 {
			t.Errorf("the %s clone's drop span names %s = %v, want above 0: the read misses the %s", kind.name, kind.attr, attrs[kind.attr], kind.name)
		}
	}
}
