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
// leaves it as it was, and the key refuses a second row. Only the turn-off command's delete passes
// the record's trigger: a delete in a transaction that holds the command's mark, while the
// turn-off record exists and every live server process reports the value off. A delete without
// the mark, a marked delete while one live process reports on or no value, or while no turn-off
// record exists, and a marked update or truncate are each refused. A marked delete with both facts
// holding empties the table with the trigger in place; after it R9's two triggers refuse nothing,
// and a record written again is refused the same three writes. The turn-offs' table refuses an
// update, a delete and a truncate.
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

	if _, err := database.Pool.Exec(ctx, `insert into native_removal_turn_off (build_commit) values ('turn-off')`); err != nil {
		t.Fatalf("write the turn-off record: %v", err)
	}
	off := insertLiveProcess(t, database, "'off'")
	insertLiveProcess(t, database, "'off'")
	requireTurnOnRecordRefuses(t, database, first, false, "a delete without the mark while both facts hold", `delete from native_removal_latch`)
	for _, setting := range []string{"'on'", "null"} {
		if _, err := database.Pool.Exec(ctx, `update server_processes set native_removal_setting = `+setting+` where instance = $1`, off); err != nil {
			t.Fatalf("report the value %s for one live process: %v", setting, err)
		}
		requireTurnOnRecordRefuses(t, database, first, true, "a marked delete while one live process reports "+setting, `delete from native_removal_latch`)
	}
	if _, err := database.Pool.Exec(ctx, `update server_processes set native_removal_setting = 'off' where instance = $1`, off); err != nil {
		t.Fatalf("report the value off for every live process: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `delete from native_removal_turn_off`); err != nil {
		t.Fatalf("remove the turn-off record: %v", err)
	}
	requireTurnOnRecordRefuses(t, database, first, true, "a marked delete with no turn-off record", `delete from native_removal_latch`)
	if _, err := database.Pool.Exec(ctx, `insert into native_removal_turn_off (build_commit) values ('turn-off')`); err != nil {
		t.Fatalf("write the turn-off record again: %v", err)
	}
	requireTurnOnRecordRefuses(t, database, first, true, "a marked update while both facts hold",
		`update native_removal_latch set build_commit = 'changed', turned_on_at = now() - interval '1 day'`)
	requireTurnOnRecordRefuses(t, database, first, true, "a marked truncate while both facts hold", `truncate native_removal_latch`)

	turnOff, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the turn-off: %v", err)
	}
	defer func() { _ = turnOff.Rollback(ctx) }()
	for _, statement := range []string{turnOffMark, `delete from native_removal_latch`} {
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
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, native_removal_protocol)
		values (gen_random_uuid(), 'older', '', '{older-key}', $1, 0)`, OwnerLockProtocol); err != nil {
		t.Fatalf("a registration below the step's protocol with no record: %v, want it admitted", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('ACME-1', 'ACME', 1, 'One', '{"kind":"user","id":"alice"}', 'U1');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('ACME-1', 1, 'subscription.removed', '{"kind":"user","id":"alice"}',
			'{"session_id":"planner","topics":["notifications.dispatch.issue.ACME-1.>"]}', false)`); err != nil {
		t.Fatalf("a subscription.removed without the step's mark with no record: %v, want it admitted", err)
	}

	second := writeTurnOnRecordRow(t, database, "fedcba9876543210fedcba9876543210fedcba98")
	requireTurnOnRecordKept(t, database, second)

	if _, err := database.Pool.Exec(ctx, `
		insert into native_removal_turn_offs (approved_by, approval, record_turned_on_at, record_commit)
		values ('a person', 'https://dispatch.example/answer', $1, $2)`, first.TurnedOnAt, first.BuildCommit); err != nil {
		t.Fatalf("append a turn-off: %v", err)
	}
	for _, statement := range []string{
		`update native_removal_turn_offs set approved_by = 'another person'`,
		`delete from native_removal_turn_offs`,
		`truncate native_removal_turn_offs`,
	} {
		_, err := database.Pool.Exec(ctx, statement)
		if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || !strings.Contains(state.PgError().Message, "native_removal_turn_offs") {
			t.Fatalf("%s: %v, want check_violation naming native_removal_turn_offs", statement, err)
		}
		var approvedBy string
		if err := database.Pool.QueryRow(ctx, `select approved_by from native_removal_turn_offs`).Scan(&approvedBy); err != nil || approvedBy != "a person" {
			t.Fatalf("after %s the turn-offs read %q (%v), want the one row as appended", statement, approvedBy, err)
		}
	}
}

// turnOffMark is the turn-off command's mark: a setting local to its transaction.
const turnOffMark = `select pg_catalog.set_config('dispatch.native_removal_turn_off', 'on', true)`

// insertLiveProcess writes a server_processes row at the native removal step's protocol that
// reports setting, an SQL literal, as a registration of this build would, and answers its
// instance. Its heartbeat is dated a day after the database's now(), so the row stays live for the
// whole test with no heartbeat to keep it so.
func insertLiveProcess(t *testing.T, database *Store, setting string) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol, native_removal_protocol,
			native_removal_setting, heartbeat_at)
		values (gen_random_uuid(), 'this-build', '', '{this-build-key}', $1, 1, `+setting+`, now() + interval '1 day')
		returning instance::text`, OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a live process reporting %s: %v", setting, err)
	}
	return instance
}

// requireTurnOnRecordRefuses requires statement, in a transaction of its own that holds the
// turn-off command's mark where marked says so, to be refused with check_violation naming
// native_removal_latch, and the record to read as want after it.
func requireTurnOnRecordRefuses(t *testing.T, database *Store, want turnOnRecordRow, marked bool, what, statement string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if marked {
		if _, err := tx.Exec(ctx, turnOffMark); err != nil {
			t.Fatalf("%s: set the mark: %v", what, err)
		}
	}
	_, err = tx.Exec(ctx, statement)
	if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || !strings.Contains(state.PgError().Message, "native_removal_latch") {
		t.Fatalf("%s: %v, want check_violation naming native_removal_latch", what, err)
	}
	_ = tx.Rollback(ctx)
	if got := readTurnOnRecordRow(t, database); got == nil || !got.same(want) {
		t.Fatalf("after %s the record reads %+v, want %+v", what, got, want)
	}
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
