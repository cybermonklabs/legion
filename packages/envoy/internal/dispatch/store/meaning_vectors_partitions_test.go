package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
)

func TestMeaningVectorProjectRecreateAfterReset(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(statement string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
	exec(`create table if not exists public.meaning_vectors_p_mvreset partition of public.meaning_vectors for values in ('MVRESET')`)
	exec(`truncate public.projects cascade`)
	exec(`insert into projects (key,name,default_assignee) values ('MVRESET','Reset','alice@example.test')`)
}

func TestMeaningVectorProjectCreateTakesNoParentLock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "production", true: "old DDL lock control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			if control {
				if _, err := db.Pool.Exec(ctx, `create function public.test_project_parent_lock() returns trigger language plpgsql as $$ begin lock table public.meaning_vectors in access exclusive mode; return new; end $$; create trigger test_project_parent_lock after insert on public.projects for each row execute function public.test_project_parent_lock()`); err != nil {
					t.Fatal(err)
				}
			}
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVLOCK','Lock','alice@example.test')`); err != nil {
				t.Fatal(err)
			}
			var held bool
			if err := tx.QueryRow(ctx, `select exists(select 1 from pg_locks where pid=pg_backend_pid() and relation='public.meaning_vectors'::regclass and granted)`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != control {
				t.Fatalf("control=%t: project creation holds a meaning_vectors lock=%t", control, held)
			}
		})
	}
}

func TestMeaningVectorPartitionMovesDefaultRowsAndIsIdempotent(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVMOVE','Move','alice@example.test');
		insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
		values ('MVMOVE','issue','MVMOVE-1','MVMOVE-1','user','test',
		  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.Pool.QueryRow(ctx, `select tableoid::regclass::text from meaning_vectors where project_key='MVMOVE'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != "meaning_vectors_default" {
		t.Fatalf("control: before the maintenance pass the row is in %s, want default", before)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("second maintenance pass is not idempotent: %v", err)
	}
	var after string
	var count int
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text), count(*) from meaning_vectors where project_key='MVMOVE'`).Scan(&after, &count); err != nil {
		t.Fatal(err)
	}
	if after != "meaning_vectors_p_mvmove" || count != 1 {
		t.Fatalf("after maintenance partition=%s rows=%d", after, count)
	}
	var cleanupDisabled bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(reloptions @> array['vacuum_index_cleanup=off'], false)
		from pg_class where oid='meaning_vectors_p_mvmove'::regclass`).Scan(&cleanupDisabled); err != nil || cleanupDisabled {
		t.Fatalf("new partition disables index cleanup=%t, error=%v; maintenance owns the setting", cleanupDisabled, err)
	}
}

func TestMeaningVectorPartitionsTakeTheProtectionOfTheirTable(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := t.Context()
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('MVOLD', 'Old', 'alice@example.test'), ('MVNEW', 'New', 'alice@example.test')`)
	changeRow(t, db, `create table public.meaning_vectors_p_mvold (like public.meaning_vectors including all)`)
	changeRow(t, db, `alter table public.meaning_vectors attach partition public.meaning_vectors_p_mvold for values in ('MVOLD')`)
	changeRow(t, db, `create table public.meaning_vectors_p_mvgone (like public.meaning_vectors including all)`)
	changeRow(t, db, `alter table public.meaning_vectors attach partition public.meaning_vectors_p_mvgone for values in ('MVGONE')`)
	changeRow(t, db, `alter table public.meaning_vectors_p_mvgone enable row level security`)
	changeRow(t, db, `create policy dispatch_other_roles on public.meaning_vectors_p_mvgone using (true)`)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "meaning_vectors")
	if err != nil {
		t.Fatal(err)
	}
	faults := func(table string) []string {
		t.Helper()
		var found []string
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			differences, err := contentPolicyDifferences(ctx, tx, table, metadata.Policies)
			if err != nil {
				return err
			}
			found = differences
			var secured bool
			if err := tx.QueryRow(ctx, `select c.relrowsecurity from pg_class c where c.oid = $1::regclass`, "public."+table).Scan(&secured); err != nil {
				return err
			}
			if !secured {
				found = append(found, table+" has no row security")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, table := range []string{"meaning_vectors_p_mvold", "meaning_vectors_p_mvgone"} {
		if len(faults(table)) == 0 {
			t.Fatalf("control: %s, made as an earlier release makes it, already has the protection of its table", table)
		}
	}
	for pass := range 2 {
		if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"meaning_vectors_p_mvold", "meaning_vectors_p_mvgone", "meaning_vectors_p_mvnew"} {
			for _, fault := range faults(table) {
				t.Errorf("after pass %d: %s", pass+1, fault)
			}
		}
	}
}

func TestTheReadLoginsRulesReachEachMeaningVectorPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := t.Context()
	changeRow(t, db, `insert into projects (key, name, default_assignee, visibility) values
		('MVOPEN', 'Open', 'alice@example.test', 'public'), ('MVHID', 'Hidden', 'alice@example.test', 'public')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	changeRow(t, db, `do $roles$ begin
		if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin nobypassrls; end if;
		if to_regrole('dispatch_dump_reader') is null then create role dispatch_dump_reader nologin nobypassrls; end if;
	exception when duplicate_object or unique_violation then null; end $roles$`)
	changeRow(t, db, `create policy later_reader on public.meaning_vectors as restrictive for select to dispatch_row_limited
		using (exists (select from public.projects p where p.key = project_key and p.visibility = 'public'))`)
	changeRow(t, db, `grant select on public.meaning_vectors to dispatch_dump_reader`)
	changeRow(t, db, `alter default privileges in schema public grant select on tables to dispatch_reader`)
	changeRow(t, db, `insert into projects (key, name, default_assignee, visibility) values
		('MVLATER', 'Later', 'alice@example.test', 'public'), ('MVLATEH', 'Later hidden', 'alice@example.test', 'public')`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	changeRow(t, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select key, 'issue', key || '-1', key || '-1', 'user', 'test', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536)
		from projects where key like 'MV%'`)
	changeRow(t, db, `update projects set visibility = 'private' where key in ('MVHID', 'MVLATEH')`)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	readerExec(t, tx, `grant dispatch_row_limited to dispatch_reader;
		grant dispatch_reader, dispatch_dump_reader to current_user with set true, inherit false;
		grant usage on schema public to dispatch_reader, dispatch_dump_reader`)
	for _, partition := range []struct {
		table, project string
		shown          bool
	}{
		{"meaning_vectors_p_mvopen", "MVOPEN", true},
		{"meaning_vectors_p_mvhid", "MVHID", false},
		{"meaning_vectors_p_mvlater", "MVLATER", true},
		{"meaning_vectors_p_mvlateh", "MVLATEH", false},
	} {
		read := `select project_key from public.` + partition.table
		readerExec(t, tx, `set local role dispatch_reader`)
		readerDenied(t, tx, read)
		readerExec(t, tx, `set local role dispatch_dump_reader`)
		readerWantStrings(t, tx, read, []string{partition.project})
		readerExec(t, tx, `reset role; grant select (project_key) on public.`+partition.table+` to dispatch_reader;
			grant select (key, visibility) on public.projects to dispatch_reader; set local role dispatch_reader`)
		var want []string
		if partition.shown {
			want = []string{partition.project}
		}
		readerWantStrings(t, tx, read, want)
		readerExec(t, tx, `reset role`)
	}
}

func TestMeaningVectorOrphanPartitionDoesNotStopOtherBuilds(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVDROP','Drop','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `delete from projects where key='MVDROP'`); err != nil {
		t.Fatal(err)
	}
	var orphan bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvdrop') is not null`).Scan(&orphan); err != nil || !orphan {
		t.Fatalf("control: orphan partition exists=%t, error=%v", orphan, err)
	}
	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("an orphan partition stopped builds: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_labl_hnsw') is not null`).Scan(&ready); err != nil || !ready {
		t.Fatalf("other project's index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

//nolint:paralleltest // it replaces the process-wide logger to check per-project errors.
func TestMeaningVectorPartitionFailureDoesNotStopLaterAttachOrBuild(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVAA','Bad','alice@example.test'), ('MVAB','Also bad','alice@example.test'),
		('MVZZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvaa (unrelated integer);
		create table public.meaning_vectors_p_mvab (unrelated integer);
		update meaning_vectors_fill set done=true, paused=false, requires_backup=false`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))

	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("per-project attach errors must not abort maintenance: %v", err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvzz'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("later project attached=%t, error=%v", attached, err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAA", "ERROR")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVAB", "ERROR")

	built, err := db.BuildMeaningVectorIndexes(ctx)
	if err != nil {
		t.Fatalf("partition errors stopped index build: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_index
		where indexrelid=to_regclass('public.meaning_vectors_p_mvzz_hnsw')
		and indisvalid and indisready and indislive)`).Scan(&ready); err != nil || !ready {
		t.Fatalf("later project index ready=%t, built=%v, error=%v", ready, built, err)
	}
}

//nolint:paralleltest // it replaces the process-wide logger to check the lock-timeout level.
func TestMeaningVectorPartitionLockTimeoutIsInformational(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVTIME1','One','alice@example.test'), ('MVTIME2','Two','alice@example.test')`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("lock timeout must not abort maintenance: %v", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME1", "INFO")
	assertMeaningVectorPartitionLog(t, logs.String(), "MVTIME2", "INFO")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvtime2'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("partition attached after lock release=%t, error=%v", attached, err)
	}
}

type cancelOnPartitionLog struct {
	logtest.Buffer
	cancel context.CancelFunc
}

func (w *cancelOnPartitionLog) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	w.cancel()
	return n, err
}

//nolint:paralleltest // it replaces the process-wide logger to cancel after the first failure.
func TestMeaningVectorPartitionCancellationStopsLaterProjects(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := context.Background()
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values
		('MVCA','Bad','alice@example.test'), ('MVCB','Also bad','alice@example.test'),
		('MVCZ','Good','alice@example.test');
		create table public.meaning_vectors_p_mvca (unrelated integer);
		create table public.meaning_vectors_p_mvcb (unrelated integer)`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	logs := &cancelOnPartitionLog{cancel: cancel}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))

	err := db.EnsureMeaningVectorPartitions(cancelled)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("maintenance after cancellation: got %v, want context.Canceled", err)
	}
	assertMeaningVectorPartitionLog(t, logs.String(), "MVCA", "ERROR")
	if strings.Contains(logs.String(), `"project":"MVCB"`) || strings.Contains(logs.String(), `"project":"MVCZ"`) {
		t.Fatalf("maintenance logged later projects after cancellation: %s", logs.String())
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.meaning_vectors_p_mvcz') is not null`).Scan(&attached); err != nil || attached {
		t.Fatalf("later partition created=%t, error=%v", attached, err)
	}
}

func assertMeaningVectorPartitionLog(t *testing.T, output, project, level string) {
	t.Helper()
	found := false
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		var record struct {
			Level   string `json:"level"`
			Project string `json:"project"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode log %q: %v", line, err)
		}
		if record.Project == project {
			if record.Level != level {
				t.Fatalf("project %s log level=%s, want %s: %s", project, record.Level, level, output)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("no log for project %s: %s", project, output)
	}
}
