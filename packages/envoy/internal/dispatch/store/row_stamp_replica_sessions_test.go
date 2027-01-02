//go:build testhooks

package store

import (
	"context"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

var writtenTable = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|merge\s+into)\s+(?:only\s+)?(?:public\.)?"?(\w+)"?`)

// The release that makes the index can serve before it stands, since a background job builds it on a large table.
const withoutThePlacementIndex = "drop index workflow_tuples_one_step_placement"

func tablesWrittenBy(bodies map[string]string, function string, read map[string]bool) map[string]bool {
	written := map[string]bool{}
	if read[function] {
		return written
	}
	read[function] = true
	for _, match := range writtenTable.FindAllStringSubmatch(bodies[function], -1) {
		written[match[1]] = true
	}
	for _, match := range calledFunction.FindAllStringSubmatch(bodies[function], -1) {
		maps.Copy(written, tablesWrittenBy(bodies, match[1], read))
	}
	return written
}

func stampsThatMissAWrite(t *testing.T, tx pgx.Tx) (missing []string, tables []string) {
	t.Helper()
	type function struct{ Name, Body string }
	rows, err := tx.Query(t.Context(), `select proname::text, prosrc from pg_proc where pronamespace = 'public'::regnamespace`)
	if err != nil {
		t.Fatal(err)
	}
	functions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[function])
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{}
	for _, held := range functions {
		bodies[held.Name] += held.Body + "\n"
	}
	type trigger struct {
		Table, Name, Function string
		Always                bool
	}
	rows, err = tx.Query(t.Context(), `select c.relname::text, t.tgname::text, p.proname::text, t.tgenabled = 'A'
		from pg_trigger t join pg_class c on c.oid = t.tgrelid join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal and c.relnamespace = 'public'::regnamespace order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[trigger])
	if err != nil {
		t.Fatal(err)
	}
	written := map[string]bool{}
	for _, fired := range triggers {
		if fired.Always {
			maps.Copy(written, tablesWrittenBy(bodies, fired.Function, map[string]bool{}))
		}
	}
	stamped := map[string]bool{}
	for _, stamp := range triggers {
		if !strings.HasPrefix(stamp.Name, "zz_row_security_stamp") || !written[stamp.Table] {
			continue
		}
		stamped[stamp.Table] = true
		if !stamp.Always {
			missing = append(missing, stamp.Table+"."+stamp.Name)
		}
	}
	return missing, slices.Sorted(maps.Keys(stamped))
}

func TestAStampFiresInEachSessionWhereATriggerWritesItsTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	tx := readerTx(t, database)
	missing, tables := stampsThatMissAWrite(t, tx)
	if len(missing) != 0 {
		t.Errorf("the triggers of other tables write these tables in a replica session too, where their stamps do not fire: %v", missing)
	}
	if want := "workflow_step_order"; !slices.Contains(tables, want) {
		t.Fatalf("the tables that such a trigger writes are %v, want %s among them", tables, want)
	}
	for _, table := range tables {
		readerSQL(t, tx, "alter table "+table+" enable trigger zz_row_security_stamp")
	}
	control, _ := stampsThatMissAWrite(t, tx)
	var want []string
	for _, table := range tables {
		want = append(want, table+".zz_row_security_stamp")
	}
	if !slices.Equal(control, want) {
		t.Errorf("control: with the stamps that fire in no replica session the check names %v, want %v", control, want)
	}
}

func TestAStepWrittenInAReplicaSessionBelongsToItsProject(t *testing.T) {
	t.Parallel()
	database := openWithStepsOfAPrivateIssue(t)
	for _, test := range []struct{ name, change, want string }{
		{"as migrated", "select 1", "PRIV"},
		{"control: with a stamp that fires in no replica session", "alter table workflow_step_order enable trigger zz_row_security_stamp", "none"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := readerTx(t, database)
			readerSQL(t, tx, test.change)
			readerSQL(t, tx, "set local session_replication_role = replica")
			for _, write := range []struct {
				statement string
				args      []any
			}{{makeStep, []any{"applied-step", "build"}}, {placeStep, []any{"applied-step", "PRIV-1"}}} {
				if _, err := tx.Exec(t.Context(), write.statement, write.args...); err != nil {
					t.Fatalf("%s: %v", write.statement, err)
				}
			}
			var got string
			if err := tx.QueryRow(t.Context(), `select coalesce(project_key, 'none') from workflow_step_order where id = 'applied-step'`).Scan(&got); err != nil || got != test.want {
				t.Errorf("the step belongs to %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

func TestTwoWritersAtOncePlaceAStepUnderOneIssue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		level   pgx.TxIsoLevel
		unmade  bool
		prepare string
		refusal string
		placed  string
	}{
		{name: "the second keeps its snapshot", level: pgx.RepeatableRead, refusal: pgerrcode.UniqueViolation, placed: "PUB-1"},
		{name: "the step is not committed yet", level: pgx.ReadCommitted, unmade: true, refusal: pgerrcode.UniqueViolation, placed: "PUB-1"},
		{name: "control: the second keeps its snapshot, without the index", level: pgx.RepeatableRead, prepare: withoutThePlacementIndex, placed: "PRIV-1,PUB-1"},
		{name: "control: the step is not committed yet, without the index", level: pgx.ReadCommitted, unmade: true, prepare: withoutThePlacementIndex, placed: "PRIV-1,PUB-1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := openTestStore(t)
			seedIssuePolicy(t, database)
			if test.prepare != "" {
				changeRow(t, database, test.prepare)
			}
			if !test.unmade {
				contentExec(t, database, makeStep, "one-step", "build")
			}
			second := beginWithSnapshot(t, database, test.level)
			first := beginWithSnapshot(t, database, pgx.ReadCommitted)
			if test.unmade {
				if _, err := first.Exec(ctx, makeStep, "one-step", "build"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := first.Exec(ctx, placeStep, "one-step", "PUB-1"); err != nil {
				t.Fatal(err)
			}
			answered := started(func() error {
				_, err := second.Exec(ctx, placeStep, "one-step", "PRIV-1")
				return err
			})
			var err error
			if waits := test.refusal != "" || !test.unmade; waits {
				requireBlockedBy(t, database, first, second, answered)
				if err := first.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				err = testwait.Receive(t, "the second placement after the first commits", answered)
			} else {
				err = testwait.Receive(t, "the second placement beside the first", answered)
				if err := first.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if !endedWith(err, test.refusal) {
				t.Fatalf("the second placement ends with %v, want %q", err, test.refusal)
			}
			if err == nil {
				if err := second.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			contentWant(t, database, `select string_agg(to_id, ',' order by to_id) from workflow_tuples
				where from_kind = 'step' and from_id = 'one-step' and kind = 'part_of' and asserted`, test.placed)
		})
	}
}

func TestTheStampMigrationTakesARolesRightToSyncAStep(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, "grant execute on function workflow_sync_step(text) to dispatch_app, dispatch_reader with grant option")
	text, err := migrationFiles.ReadFile("migrations/20270102000000_row_stamps_in_replica_sessions.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	const othersWhoMayCall = `select count(*)::text from pg_proc p cross join lateral aclexplode(p.proacl) held
		where p.oid = 'public.workflow_sync_step(text)'::regprocedure and held.grantee <> p.proowner`
	contentWant(t, database, othersWhoMayCall, "2")
	execScript(t, t.Context(), database, "give the stamps and the rights", string(text))
	contentWant(t, database, othersWhoMayCall, "0")
}
