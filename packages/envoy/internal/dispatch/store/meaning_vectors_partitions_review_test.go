package store

import (
	"context"
	"testing"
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
