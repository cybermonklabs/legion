package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorDeletionEventsAvoidCrossProjectDeadlock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "append-only events", true: "shared-counter control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			exec := func(sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key,name,default_assignee) values ('OTHR','Other','alice@example.test')`)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			exec(`insert into meaning_vectors (project_key,kind,id,owner_id,author_kind,model,embedding)
				select p,'issue',p || '-' || n,p || '-' || n,'user','test',
				       ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
				from unnest(array['LABL','OTHR']) p cross join generate_series(1,2) n`)
			if control {
				exec(`create table test_shared_counters (project_key text primary key, n int not null); insert into test_shared_counters values ('LABL',0),('OTHR',0)`)
			}
			a, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Rollback(context.Background())
			b, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Rollback(context.Background())
			if _, err := a.Exec(ctx, `set local deadlock_timeout='100ms'`); err != nil {
				t.Fatal(err)
			}
			if _, err := b.Exec(ctx, `set local deadlock_timeout='100ms'`); err != nil {
				t.Fatal(err)
			}
			if control {
				if _, err := a.Exec(ctx, `update test_shared_counters set n=n+1 where project_key='LABL'`); err != nil {
					t.Fatal(err)
				}
				if _, err := b.Exec(ctx, `update test_shared_counters set n=n+1 where project_key='OTHR'`); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := a.Exec(ctx, `delete from meaning_vectors where project_key='LABL' and id='LABL-1'`); err != nil {
					t.Fatal(err)
				}
				if _, err := b.Exec(ctx, `delete from meaning_vectors where project_key='OTHR' and id='OTHR-1'`); err != nil {
					t.Fatal(err)
				}
			}
			aDone, bDone := make(chan error, 1), make(chan error, 1)
			go func() {
				query := `delete from meaning_vectors where project_key='OTHR' and id='OTHR-2'`
				if control {
					query = `update test_shared_counters set n=n+1 where project_key='OTHR'`
				}
				_, err := a.Exec(ctx, query)
				if err == nil {
					err = a.Commit(ctx)
				} else {
					_ = a.Rollback(context.Background())
				}
				aDone <- err
			}()
			go func() {
				query := `delete from meaning_vectors where project_key='LABL' and id='LABL-2'`
				if control {
					query = `update test_shared_counters set n=n+1 where project_key='LABL'`
				}
				_, err := b.Exec(ctx, query)
				if err == nil {
					err = b.Commit(ctx)
				} else {
					_ = b.Rollback(context.Background())
				}
				bDone <- err
			}()
			aErr, bErr := <-aDone, <-bDone
			if control {
				var pgErr *pgconn.PgError
				deadlocked := (errors.As(aErr, &pgErr) && pgErr.Code == "40P01") || (errors.As(bErr, &pgErr) && pgErr.Code == "40P01")
				if !deadlocked {
					t.Fatalf("control did not deadlock: a=%v b=%v", aErr, bErr)
				}
				return
			}
			if aErr != nil || bErr != nil {
				t.Fatalf("opposite-order writers: a=%v b=%v", aErr, bErr)
			}
			var events int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_deletions`).Scan(&events); err != nil || events != 4 {
				t.Fatalf("committed deletion events=%d error=%v, want 4", events, err)
			}
		})
	}
}
