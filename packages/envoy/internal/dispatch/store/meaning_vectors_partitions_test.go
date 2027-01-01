package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	var repeat, bits bool
	if err := db.Pool.QueryRow(ctx, `select text_repeat, document_bits is not null from meaning_vectors_p_mvmove where kind = 'document_block'`).Scan(&repeat, &bits); err != nil || !repeat || bits {
		t.Fatalf("the moved repeat holds text_repeat %t and bits %t (%v), want the mark and no bits", repeat, bits, err)
	}
}

func TestMeaningVectorPartitionsTakeTheProtectionOfTheirTable(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := t.Context()
	closeTheLaterTables(t, db, "meaning_vectors", "meaning_vectors_default")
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

// TestEveryMeaningVectorPartitionCleansItsGraphsInEachVacuum: the partition pass gives a partition
// that stood before it, the default one among them, and one it makes vacuum_index_cleanup = on,
// without which a vacuum may leave dead entries in the partition's graphs. A partition another
// session holds locked waits for the next pass.
func TestEveryMeaningVectorPartitionCleansItsGraphsInEachVacuum(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	cleaned := func() []string {
		t.Helper()
		var names []string
		if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(c.relname::text), '{}') from pg_inherits i
			join pg_class c on c.oid = i.inhrelid
			where i.inhparent = 'public.meaning_vectors'::regclass and c.reloptions @> array['vacuum_index_cleanup=on']`).Scan(&names); err != nil {
			t.Fatalf("read the partitions' options: %v", err)
		}
		return names
	}
	const standing, held, later = "meaning_vectors_default", "meaning_vectors_p_before", "meaning_vectors_p_after"
	if got := cleaned(); !slices.Equal(got, []string{standing}) {
		t.Fatalf("a fresh database's partitions %q clean their graphs, want its one partition %s, so that a first boot alters none", got, standing)
	}
	for _, partition := range cleaned() {
		execFixture(t, ctx, db, "take the option off a partition", `alter table public.`+partition+` reset (vacuum_index_cleanup)`)
	}
	execFixture(t, ctx, db, "make a partition of the release before", `create table public.`+held+`
		partition of public.meaning_vectors for values in ('BEFORE')`)
	execFixture(t, ctx, db, "make a later project", `insert into projects (key, name, default_assignee) values ('AFTER', 'After', 'alice')`)
	if got := cleaned(); len(got) != 0 {
		t.Fatalf("control: before the pass %q clean their graphs, want none", got)
	}

	vacuum, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = vacuum.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := vacuum.Exec(ctx, `lock table public.`+held+` in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	pass := func(when string, want ...string) {
		t.Helper()
		if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatalf("run the partition pass %s: %v", when, err)
		}
		got := cleaned()
		for _, partition := range []string{standing, held, later} {
			if slices.Contains(got, partition) != slices.Contains(want, partition) {
				t.Errorf("%s the pass left %q cleaning their graphs in each vacuum, want %q of the three", when, got, want)
				return
			}
		}
	}
	pass("while a vacuum's lock holds one partition", standing, later)
	if err := vacuum.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pass("once the lock is free", standing, held, later)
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

func TestMeaningVectorPartitionFailureDoesNotStopLaterAttachOrBuild(t *testing.T) {
	t.Parallel()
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
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatalf("per-project attach errors must not abort maintenance: %v", err)
	}
	var attached bool
	if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_inherits
		where inhparent='public.meaning_vectors'::regclass
		and inhrelid='public.meaning_vectors_p_mvzz'::regclass)`).Scan(&attached); err != nil || !attached {
		t.Fatalf("later project attached=%t, error=%v", attached, err)
	}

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
