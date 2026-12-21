package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// turnOnRecordRow is the native removal step's turn-on record as its table holds it.
type turnOnRecordRow struct {
	TurnedOnAt  time.Time
	BuildCommit string
	SettingSeen string
}

// same reports whether r and other hold one record: one instant, one commit and one setting.
func (r turnOnRecordRow) same(other turnOnRecordRow) bool {
	return r.TurnedOnAt.Equal(other.TurnedOnAt) && r.BuildCommit == other.BuildCommit && r.SettingSeen == other.SettingSeen
}

// The turn-on record keeps the native removal step on: once it is written, the database refuses
// its update, its delete and a truncate of its table with check_violation naming the table, and
// leaves it as it was, and the key refuses a second row. A person's approved turn-off drops the
// record's row trigger, deletes the record and creates the trigger again from its definition, all
// in one transaction; after it the table is empty, and a record written again is refused the same
// three writes.
func TestTheTurnOnRecordRefusesAnUpdateADeleteAndATruncate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openTestStore(t)

	first := writeTurnOnRecordRow(t, database, "0123456789abcdef0123456789abcdef01234567")
	requireTurnOnRecordKept(t, database, first)
	if _, err := database.Pool.Exec(ctx, `insert into native_removal_latch (build_commit, setting_seen) values ('second', 'on')`); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("a second turn-on record: %v, want a unique violation of the table's key", err)
	}
	if got := readTurnOnRecordRow(t, database); got == nil || !got.same(first) {
		t.Fatalf("after the second insert the record reads %+v, want %+v", got, first)
	}

	turnOff, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the turn-off: %v", err)
	}
	defer func() { _ = turnOff.Rollback(ctx) }()
	var definition string
	if err := turnOff.QueryRow(ctx, `select pg_get_triggerdef(oid) from pg_trigger
		where tgrelid = 'native_removal_latch'::regclass and tgname = 'native_removal_latch_kept'`).Scan(&definition); err != nil {
		t.Fatalf("read the row trigger's definition: %v", err)
	}
	for _, statement := range []string{
		`drop trigger native_removal_latch_kept on native_removal_latch`,
		`delete from native_removal_latch`,
		definition,
	} {
		if _, err := turnOff.Exec(ctx, statement); err != nil {
			t.Fatalf("turn-off: %s: %v", statement, err)
		}
	}
	if err := turnOff.Commit(ctx); err != nil {
		t.Fatalf("commit the turn-off: %v", err)
	}
	if got := readTurnOnRecordRow(t, database); got != nil {
		t.Fatalf("after the turn-off the table holds %+v, want no record", got)
	}

	second := writeTurnOnRecordRow(t, database, "fedcba9876543210fedcba9876543210fedcba98")
	requireTurnOnRecordKept(t, database, second)
}

// writeTurnOnRecordRow writes the turn-on record, as the turn-on's write does, and answers it as
// the table then holds it.
func writeTurnOnRecordRow(t *testing.T, database *Store, commit string) turnOnRecordRow {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into native_removal_latch (build_commit, setting_seen) values ($1, 'on')`, commit); err != nil {
		t.Fatalf("write the turn-on record: %v", err)
	}
	written := readTurnOnRecordRow(t, database)
	if written == nil || written.BuildCommit != commit || written.SettingSeen != "on" || written.TurnedOnAt.IsZero() {
		t.Fatalf("the written record reads %+v, want commit %s, the setting on and a time", written, commit)
	}
	return *written
}

// readTurnOnRecordRow answers the table's one row, or nil when it holds none.
func readTurnOnRecordRow(t *testing.T, database *Store) *turnOnRecordRow {
	t.Helper()
	var row turnOnRecordRow
	err := database.Pool.QueryRow(context.Background(),
		`select turned_on_at, build_commit, setting_seen from native_removal_latch`).Scan(&row.TurnedOnAt, &row.BuildCommit, &row.SettingSeen)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the turn-on record: %v", err)
	}
	return &row
}

// requireTurnOnRecordKept requires an update of the record, its delete and a truncate of its table
// each to be refused with check_violation naming the table, and the record to read as want after
// each.
func requireTurnOnRecordKept(t *testing.T, database *Store, want turnOnRecordRow) {
	t.Helper()
	for _, statement := range []string{
		`update native_removal_latch set build_commit = 'changed', turned_on_at = now() - interval '1 day'`,
		`delete from native_removal_latch`,
		`truncate native_removal_latch`,
	} {
		_, err := database.Pool.Exec(context.Background(), statement)
		state := ReadSQLState(err)
		if !state.Is(pgerrcode.CheckViolation) || !strings.Contains(state.PgError().Message, "native_removal_latch") {
			t.Fatalf("%s: %v, want check_violation naming native_removal_latch", statement, err)
		}
		if got := readTurnOnRecordRow(t, database); got == nil || !got.same(want) {
			t.Fatalf("after %s the record reads %+v, want %+v", statement, got, want)
		}
	}
}
