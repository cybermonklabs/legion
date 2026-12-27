package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writesCleanupDatabase(t *testing.T) (*continuationWrites, *pgx.Conn) {
	t.Helper()
	db := storetest.Open(t)
	w := &continuationWrites{
		dsn: db.Pool.Config().ConnString(), out: t.TempDir(), project: "P01", count: 1,
		slot:    "zz_writes_cleanup_" + strconv.FormatInt(time.Now().UnixNano(), 16),
		summary: writesSummary{Status: "complete"},
	}
	admin := writesTestConnect(t, w.dsn)
	w.conn = writesTestConnect(t, w.dsn)
	t.Cleanup(func() {
		_ = w.conn.PgConn().Conn().Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, `select pg_drop_replication_slot(slot_name) from pg_replication_slots
			where slot_name = $1 and active_pid is null`, w.slot)
		if err != nil {
			t.Errorf("remove the test's abandoned slot: %v", err)
		}
	})
	return w, admin
}

func writesTestConnect(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(testwait.Context(t), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = conn.Close(ctx)
		_ = conn.PgConn().Conn().Close()
	})
	return conn
}

func writesTestExec(t *testing.T, conn *pgx.Conn, statement string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func writesSlotServer(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var level string
	if err := conn.QueryRow(testwait.Context(t), "show wal_level").Scan(&level); err != nil {
		t.Fatal(err)
	}
	if level == "minimal" {
		testdb.SkipOutsideCI(t, "temporary-slot behavior needs a PostgreSQL server with wal_level=replica and max_replication_slots > 0")
	}
	writesTestExec(t, conn, "create extension if not exists pg_walinspect")
}

func writesSeedCleanupIssues(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	writesTestExec(t, conn, `insert into people (email) values ('person-0');
		insert into projects (key, name, default_assignee) values ('P01', 'P01', 'person-0');
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'P01-' || n, 'P01', n, 'Issue ' || n, 'todo', '{"kind":"user","id":"person-0"}', 'r' || n
		from generate_series(1, 100) n`)
}

func writesSideOptions(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	var options []string
	if err := conn.QueryRow(testwait.Context(t), "select reloptions from pg_class where oid = 'public.issue_list_times'::regclass").Scan(&options); err != nil {
		t.Fatal(err)
	}
	return options
}

func writesEnabledTriggers(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var enabled int
	if err := conn.QueryRow(testwait.Context(t), `select count(*) from pg_trigger
		where tgrelid = 'public.issues'::regclass and tgenabled = 'O'
		and tgname in ('issues_issue_list_times_insert', 'issues_issue_list_times_update')`).Scan(&enabled); err != nil {
		t.Fatal(err)
	}
	return enabled
}

func writesAssertSlotGone(t *testing.T, conn *pgx.Conn, slot string) {
	t.Helper()
	testwait.Until(t, "the temporary WAL slot to disappear with its owning connection", func() (int, bool) {
		var slots int
		if err := conn.QueryRow(testwait.Context(t), "select count(*) from pg_replication_slots where slot_name = $1", slot).Scan(&slots); err != nil {
			t.Fatal(err)
		}
		return slots, slots == 0
	})
}

func TestContinuationWritesTemporarySlotEndsWithOwner(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesSlotServer(t, admin)
	if err := w.setup(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), "of the open issues of P01, none is todo or backlog") {
		t.Fatalf("setup on an empty project: %v", err)
	}
	var temporary bool
	var owner int32
	if err := admin.QueryRow(testwait.Context(t), "select temporary, active_pid from pg_replication_slots where slot_name = $1", w.slot).Scan(&temporary, &owner); err != nil {
		t.Fatal(err)
	}
	if !temporary || owner != int32(w.conn.PgConn().PID()) {
		t.Errorf("WAL slot temporary=%t, owner=%d; want a temporary slot owned by backend %d", temporary, owner, w.conn.PgConn().PID())
	}
	if err := w.conn.PgConn().Conn().Close(); err != nil {
		t.Fatal(err)
	}
	writesAssertSlotGone(t, admin, w.slot)
}

func TestContinuationWritesCancelledSQLRestoresOriginalAutovacuum(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesSlotServer(t, admin)
	writesSeedCleanupIssues(t, admin)
	original := "true"
	w.originalAutovacuum, w.autovacuumChanged, w.triggerAttempted = &original, true, true
	writesTestExec(t, w.conn, "select pg_create_physical_replication_slot($1, true, true)", w.slot)
	w.slotCreated = true
	writesTestExec(t, admin, `alter table public.issue_list_times set (autovacuum_enabled = false);
		alter table public.issues disable trigger issues_issue_list_times_insert;
		alter table public.issues disable trigger issues_issue_list_times_update`)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	done := make(chan error, 1)
	pid := int32(w.conn.PgConn().PID())
	go func() {
		_, err := w.conn.Exec(ctx, "select pg_sleep(60)")
		done <- err
	}()
	testwait.UntilBeforeAnswer(t, "the long measurement query to reach PostgreSQL", "the measurement query", done, func() (bool, bool) {
		var running bool
		if err := admin.QueryRow(testwait.Context(t), "select query = 'select pg_sleep(60)' and state = 'active' from pg_stat_activity where pid = $1", pid).Scan(&running); err != nil {
			t.Fatal(err)
		}
		return running, running
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled measurement query", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled measurement returned %v", err)
	}
	started := time.Now()
	w.cleanup()
	if elapsed := time.Since(started); elapsed >= 27*time.Second {
		t.Errorf("restoration after SQL cancellation took %s, outside its own bound", elapsed)
	}
	if enabled := writesEnabledTriggers(t, admin); enabled != 2 {
		t.Errorf("cancelled SQL left %d triggers enabled", enabled)
	}
	if options := writesSideOptions(t, admin); !strings.Contains(strings.Join(options, ","), "autovacuum_enabled=true") {
		t.Errorf("cancelled SQL left autovacuum changed: %v", options)
	}
	writesAssertSlotGone(t, admin, w.slot)
	for _, action := range w.summary.Cleanup {
		if !action.Success {
			t.Errorf("cancelled SQL cleanup failed: %+v", action)
		}
	}
}

// TestContinuationWritesRefusesALoginThatIsNotASuperuserBeforeAnyChange holds that the write
// phases run as a superuser alone: a login that owns the tables and holds replication, the
// checkpoint and statistics roles and every function the phases call, but is no superuser, is
// refused by that name before the slot, the side table's settings or a trigger change.
func TestContinuationWritesRefusesALoginThatIsNotASuperuserBeforeAnyChange(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesTestExec(t, admin, "create extension if not exists pg_walinspect")
	role := pgx.Identifier{w.slot}.Sanitize()
	writesTestExec(t, admin, "create role "+role+" nologin replication")
	t.Cleanup(func() {
		writesTestExec(t, admin, "reassign owned by "+role+" to current_user; drop owned by "+role+"; drop role "+role)
	})
	writesTestExec(t, admin, "alter table public.issues owner to "+role+"; alter table public.issue_list_times owner to "+role)
	writesTestExec(t, admin, "grant pg_checkpoint, pg_read_all_stats to "+role+"; grant select on public.events to "+role)
	writesTestExec(t, admin, "grant execute on function public.pg_get_wal_records_info(pg_lsn, pg_lsn), public.pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) to "+role)
	before := writesSideOptions(t, admin)
	writesTestExec(t, w.conn, "set role "+role)
	err := w.setup(testwait.Context(t))
	if err == nil || !strings.Contains(err.Error(), "superuser login") {
		t.Fatalf("a login that holds every right but is no superuser: %v, want its refusal by that name", err)
	}
	if after := writesSideOptions(t, admin); !reflect.DeepEqual(before, after) {
		t.Errorf("denied setup changed side-table options from %v to %v", before, after)
	}
	if enabled := writesEnabledTriggers(t, admin); enabled != 2 {
		t.Errorf("denied setup left %d of the two side triggers enabled", enabled)
	}
	w.cleanup()
	for _, action := range w.summary.Cleanup {
		if action.Action == "remove-own-slot" {
			t.Errorf("cleanup reported a slot it never created: %+v", action)
		}
	}
}

// TestContinuationWritesRefusesAMissingPgWalinspectUnderAnInheritedBeforeBootSetting holds that
// the write phases check their capabilities strictly whatever their session arrives with: a URL
// whose options set continuation.preflight to before-boot, copy_preflight's credit for what the
// boot creates, on a database without pg_walinspect is refused by name before any change, and
// the run writes its failure record and its abort event.
func TestContinuationWritesRefusesAMissingPgWalinspectUnderAnInheritedBeforeBootSetting(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesTestExec(t, admin, "drop extension if exists pg_walinspect")
	before := writesSideOptions(t, admin)
	parsed, err := url.Parse(w.dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("options", "-c continuation.preflight=before-boot")
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	w.dsn = parsed.String()
	err = w.run(testwait.Context(t))
	want := []string{"pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) of pg_walinspect", "pg_get_wal_records_info(pg_lsn, pg_lsn) of pg_walinspect"}
	if err == nil || !strings.Contains(err.Error(), want[0]) || !strings.Contains(err.Error(), want[1]) {
		t.Fatalf("a session that arrives with continuation.preflight=before-boot on a database without pg_walinspect: %v, want its refusal naming %q", err, want)
	}
	var summary writesSummary
	raw, err := os.ReadFile(filepath.Join(w.out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Status != "failed" || !strings.Contains(summary.Error, want[0]) {
		t.Errorf("the failure record holds status %q and error %q, want failed and the refusal", summary.Status, summary.Error)
	}
	sequence, err := os.ReadFile(filepath.Join(w.out, "sequence.jsonl"))
	if err != nil || !strings.Contains(string(sequence), `"action":"abort"`) {
		t.Errorf("the run wrote no abort event: %v\n%s", err, sequence)
	}
	if after := writesSideOptions(t, admin); !reflect.DeepEqual(before, after) {
		t.Errorf("the refused run changed side-table options from %v to %v", before, after)
	}
	if enabled := writesEnabledTriggers(t, admin); enabled != 2 {
		t.Errorf("the refused run left %d of the two side triggers enabled", enabled)
	}
	if summary.OwnedReplicationSlot != "" {
		t.Errorf("the refused run made the slot %s", summary.OwnedReplicationSlot)
	}
}

func TestContinuationWritesSlotCollisionLeavesSideAndOtherSlotUnchanged(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesSlotServer(t, admin)
	writesTestExec(t, admin, "select pg_create_physical_replication_slot($1, true, true)", w.slot)
	before := writesSideOptions(t, admin)
	if err := w.setup(testwait.Context(t)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("setup with another connection's slot of the same name: %v", err)
	}
	if after := writesSideOptions(t, admin); !reflect.DeepEqual(before, after) {
		t.Errorf("failed slot creation changed side-table options from %v to %v", before, after)
	}
	w.cleanup()
	for _, action := range w.summary.Cleanup {
		if action.Action == "remove-own-slot" {
			t.Errorf("cleanup claimed ownership after slot creation failed: %+v", action)
		}
	}
	var owner int32
	if err := admin.QueryRow(testwait.Context(t), "select active_pid from pg_replication_slots where slot_name = $1", w.slot).Scan(&owner); err != nil || owner != int32(admin.PgConn().PID()) {
		t.Errorf("another connection's slot was changed: owner=%d, error=%v", owner, err)
	}
}

func writesInterruptedState(t *testing.T, w *continuationWrites, admin *pgx.Conn) {
	t.Helper()
	writesSeedCleanupIssues(t, admin)
	original := "true"
	w.originalAutovacuum, w.autovacuumChanged, w.triggerAttempted = &original, true, true
	writesTestExec(t, admin, `alter table public.issue_list_times set (autovacuum_enabled = false);
		alter table public.issues disable trigger issues_issue_list_times_insert;
		alter table public.issues disable trigger issues_issue_list_times_update;
		update public.issue_list_times set updated_at = updated_at - interval '1 day' where key = 'P01-1'`)
}

func TestContinuationWritesCleanupKeepsRestorationWhenSynchronizationFails(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesInterruptedState(t, w, admin)
	writesTestExec(t, admin, `create function public.reject_cleanup_sync() returns trigger language plpgsql as $$
		begin raise exception 'synchronization refused'; end $$;
		create trigger reject_cleanup_sync before insert or update on public.issue_list_times
		for each row execute function public.reject_cleanup_sync()`)
	w.cleanup()
	if enabled := writesEnabledTriggers(t, admin); enabled != 2 {
		t.Errorf("failed synchronization rolled back trigger restoration: %d enabled", enabled)
	}
	if options := writesSideOptions(t, admin); !strings.Contains(strings.Join(options, ","), "autovacuum_enabled=true") {
		t.Errorf("failed synchronization left autovacuum changed: %v", options)
	}
	if w.summary.Status != "failed" {
		t.Errorf("failed synchronization reported status %q", w.summary.Status)
	}
	var reported bool
	for _, action := range w.summary.Cleanup {
		if !action.Success && strings.Contains(action.Error, "synchronization refused") {
			reported = true
		}
	}
	if !reported {
		t.Errorf("cleanup did not report the refused synchronization: %+v", w.summary.Cleanup)
	}
}

func TestContinuationWritesCleanupDoesNotOverwriteConcurrentIssueUpdate(t *testing.T) {
	w, admin := writesCleanupDatabase(t)
	writesInterruptedState(t, w, admin)
	blocker := writesTestConnect(t, w.dsn)
	writer := writesTestConnect(t, w.dsn)
	writesTestExec(t, blocker, "begin; lock table public.issue_list_times in share mode")
	done := make(chan error, 1)
	go func() {
		w.cleanup()
		done <- nil
	}()
	finished := false
	t.Cleanup(func() {
		writesTestExec(t, writer, "rollback")
		writesTestExec(t, blocker, "rollback")
		if !finished {
			testwait.Receive(t, "cleanup after releasing the test's transactions", done)
		}
	})
	testwait.UntilBeforeAnswer(t, "the trigger restoration to commit", "cleanup", done, func() (int, bool) {
		enabled := writesEnabledTriggers(t, admin)
		return enabled, enabled == 2
	})
	writesTestExec(t, writer, "begin; lock table public.issues in row exclusive mode")
	writesTestExec(t, blocker, "rollback")
	testwait.UntilBeforeAnswer(t, "synchronization to wait for the concurrent issue writer", "cleanup", done, func() (bool, bool) {
		var blocked bool
		err := admin.QueryRow(testwait.Context(t), `select exists (select from pg_stat_activity a
			where a.application_name = $1 and $2::integer = any(pg_blocking_pids(a.pid)))`, w.slot, int32(writer.PgConn().PID())).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	writesTestExec(t, writer, "update public.issues set updated_at = clock_timestamp() + interval '1 hour' where key = 'P01-1'; commit")
	testwait.Receive(t, "cleanup after the concurrent issue commit", done)
	finished = true
	var synchronized bool
	if err := admin.QueryRow(testwait.Context(t), `select s.updated_at = i.updated_at and s.closed_at is not distinct from i.closed_at
		from public.issues i join public.issue_list_times s using (key) where i.key = 'P01-1'`).Scan(&synchronized); err != nil {
		t.Fatal(err)
	}
	if !synchronized || w.summary.Status != "complete" {
		t.Errorf("cleanup overwrote or failed to synchronize the committed issue: synchronized=%t, status=%s, cleanup=%+v", synchronized, w.summary.Status, w.summary.Cleanup)
	}
}

const writesSignalChildEnv = "CONTINUATION_WRITES_SIGNAL_CHILD"

func TestContinuationWritesSignalChild(t *testing.T) {
	arguments := os.Getenv(writesSignalChildEnv)
	if arguments == "" {
		t.Skip("subprocess helper")
	}
	var args []string
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		t.Fatal(err)
	}
	writesGate = walGate{Every: time.Millisecond, Span: time.Millisecond, Bound: 1e12, Limit: time.Minute}
	if err := runContinuationWrites(args); err != nil {
		t.Fatal(err)
	}
}

func TestContinuationWritesTERMRestoresBeforePodGrace(t *testing.T) {
	for _, original := range []string{"unset", "true", "false"} {
		t.Run(original, func(t *testing.T) {
			w, admin := writesCleanupDatabase(t)
			writesSlotServer(t, admin)
			writesSeedCleanupIssues(t, admin)
			if original == "unset" {
				writesTestExec(t, admin, "alter table public.issue_list_times reset (autovacuum_enabled)")
			} else {
				writesTestExec(t, admin, "alter table public.issue_list_times set (autovacuum_enabled = "+original+")")
			}
			before := writesSideOptions(t, admin)
			requests := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				select {
				case requests <- struct{}{}:
				default:
				}
				<-r.Context().Done()
			}))
			t.Cleanup(server.Close)
			pgFile := filepath.Join(t.TempDir(), "pg-url")
			if err := os.WriteFile(pgFile, []byte(w.dsn), 0o600); err != nil {
				t.Fatal(err)
			}
			out := t.TempDir()
			args, err := json.Marshal([]string{"-url", server.URL, "-pg-file", pgFile, "-project", "P01", "-count", "1", "-out", out})
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestContinuationWritesSignalChild$", "-test.timeout=50s")
			cmd.Env = append(os.Environ(), writesSignalChildEnv+"="+string(args))
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if original == "unset" {
				// A reader that died, as the Job's tee can: each write the runner makes to its output fails.
				reader, writer, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				_ = reader.Close()
				t.Cleanup(func() { _ = writer.Close() })
				cmd.Stdout = writer
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				done <- cmd.Wait()
				close(done)
			}()
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				testwait.Receive(t, "the interrupted write runner to exit", done)
				if t.Failed() {
					t.Logf("the write runner's output:\n%s", output.String())
				}
			})
			testwait.UntilBeforeAnswer(t, "the write runner's first HTTP write", "the write runner", done, func() (bool, bool) {
				select {
				case <-requests:
					return true, true
				default:
					return false, false
				}
			})
			if enabled := writesEnabledTriggers(t, admin); enabled != 0 {
				t.Fatalf("interruption did not reach the trigger-disabled write phase: %d enabled", enabled)
			}
			writesTestExec(t, admin, "update public.issue_list_times set updated_at = updated_at - interval '1 day' where key = 'P01-1'")
			started := time.Now()
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			grace := time.NewTimer(27 * time.Second)
			defer grace.Stop()
			select {
			case err = <-done:
			case <-grace.C:
				t.Fatal("the write runner did not exit with restoration within 27 s, well inside the pod's termination grace")
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("TERM returned %v, want a failed run; output:\n%s", err, output.String())
			}
			if enabled := writesEnabledTriggers(t, admin); enabled != 2 {
				t.Errorf("TERM left %d side triggers enabled", enabled)
			}
			if after := writesSideOptions(t, admin); !reflect.DeepEqual(before, after) {
				t.Errorf("TERM changed side options from %v to %v", before, after)
			}
			var synchronized bool
			if err := admin.QueryRow(testwait.Context(t), `select not exists (select from public.issues i
				left join public.issue_list_times s using (key) where s.key is null or s.updated_at is distinct from i.updated_at
				or s.closed_at is distinct from i.closed_at)`).Scan(&synchronized); err != nil || !synchronized {
				t.Errorf("TERM left stale side rows: synchronized=%t, error=%v", synchronized, err)
			}
			var summary writesSummary
			raw, err := os.ReadFile(filepath.Join(out, "summary.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &summary); err != nil {
				t.Fatal(err)
			}
			if summary.Status != "failed" || !strings.Contains(summary.Error, "terminated signal received") || strings.Contains(output.String(), "continuation-writes: done") {
				t.Errorf("TERM did not report an interrupted run: status=%s, error=%s, output:\n%s", summary.Status, summary.Error, output.String())
			}
			if summary.OwnedReplicationSlot == "" {
				t.Fatal("the interrupted write phase never retained its WAL")
			}
			writesAssertSlotGone(t, admin, summary.OwnedReplicationSlot)
			for _, action := range summary.Cleanup {
				if !action.Success {
					t.Errorf("TERM cleanup failed: %+v", action)
				}
			}
			t.Logf("TERM restored triggers, side rows and original autovacuum %s and released WAL in %s", original, time.Since(started))
		})
	}
}
