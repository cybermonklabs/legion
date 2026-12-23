package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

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
	// A partition outlives resetDatabase's truncation, regardless of who created it.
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
		insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding,text_repeat)
		values ('MVMOVE','issue','MVMOVE-1','MVMOVE-1','user','test',
		  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536), false),
		  ('MVMOVE','document_block','d0000000-0000-4000-8000-000000000001#b2','d0000000-0000-4000-8000-000000000001','user','test',
		  ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536), true)`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := db.Pool.QueryRow(ctx, `select min(tableoid::regclass::text) from meaning_vectors where project_key='MVMOVE'`).Scan(&before); err != nil {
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
	if after != "meaning_vectors_p_mvmove" || count != 2 {
		t.Fatalf("after maintenance partition=%s rows=%d", after, count)
	}
	// The move keeps a window's repeat mark, so its bits stay null and its graph leaves it out.
	var repeat, bits bool
	if err := db.Pool.QueryRow(ctx, `select text_repeat, document_bits is not null from meaning_vectors_p_mvmove where kind = 'document_block'`).Scan(&repeat, &bits); err != nil || !repeat || bits {
		t.Fatalf("the moved repeat holds text_repeat %t and bits %t (%v), want the mark and no bits", repeat, bits, err)
	}
	var cleanupDisabled bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(reloptions @> array['vacuum_index_cleanup=off'], false)
		from pg_class where oid='meaning_vectors_p_mvmove'::regclass`).Scan(&cleanupDisabled); err != nil || cleanupDisabled {
		t.Fatalf("new partition disables index cleanup=%t, error=%v; maintenance owns the setting", cleanupDisabled, err)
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
	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if err != nil {
		t.Fatalf("an orphan partition stopped builds: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, MeaningGraphName("meaning_vectors_p_labl", "issue")).Scan(&ready); err != nil || !ready {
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

	built, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{})
	if err != nil {
		t.Fatalf("partition errors stopped index build: %v", err)
	}
	var ready bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_index
		where indexrelid=to_regclass('public.' || $1)
		and indisvalid and indisready and indislive)`, MeaningGraphName("meaning_vectors_p_mvzz", "issue")).Scan(&ready); err != nil || !ready {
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
