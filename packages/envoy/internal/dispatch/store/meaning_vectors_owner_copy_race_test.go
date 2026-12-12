package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorProjectMoveRepairsConcurrentCopy(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "first copy", true: "re-embed"}[replacement], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			if _, err := db.Pool.Exec(ctx, `insert into projects (key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`); err != nil {
				t.Fatal(err)
			}
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			insert := `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`
			if replacement {
				if _, err := db.Pool.Exec(ctx, insert); err != nil {
					t.Fatal(err)
				}
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			owner, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Rollback(context.Background())
			var writerPID, ownerPID int
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if err := owner.QueryRow(ctx, `select pg_backend_pid()`).Scan(&ownerPID); err != nil {
				t.Fatal(err)
			}
			if replacement {
				_, err = writer.Exec(ctx, `update embeddings set embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector, model='new' where kind='issue' and id='LABL-1'`)
			} else {
				_, err = writer.Exec(ctx, insert)
			}
			if err != nil {
				t.Fatal(err)
			}
			moved := make(chan error, 1)
			go func() {
				_, err := owner.Exec(ctx, `update issues set project_key='MVTO' where key='LABL-1'`)
				moved <- err
			}()
			moveReceived := false
			defer func() {
				if !moveReceived {
					_ = writer.Rollback(context.Background())
					<-moved
				}
			}()
			if replacement {
				testwait.Eventually(t, "move to wait for the replaced vector", func() bool {
					var blocked bool
					return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, ownerPID).Scan(&blocked) == nil && blocked
				})
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				moveErr := testwait.Receive(t, "project move", moved)
				moveReceived = true
				if moveErr != nil {
					t.Fatal(moveErr)
				}
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				moveErr := testwait.Receive(t, "project move while copy is uncommitted", moved)
				moveReceived = true
				if moveErr != nil {
					t.Fatal(moveErr)
				}
				if err := owner.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				// The copy's older transaction prevents repair, even though the move committed.
				if _, err := db.RepairMeaningVectorOwners(ctx, 20); err != nil {
					t.Fatal(err)
				}
				if _, err := db.RepairMeaningVectorOwners(ctx, 20); err != nil {
					t.Fatal(err)
				}
				var pending int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-1'`).Scan(&pending); err != nil || pending == 0 {
					t.Fatalf("older copy: pending=%d error=%v", pending, err)
				}
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			var rawOld, safeOld int
			if err := db.Pool.QueryRow(ctx, `select count(*), count(*) filter (where public.meaning_vectors_owner_matches_project(kind,id,project_key))
				from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`).Scan(&rawOld, &safeOld); err != nil {
				t.Fatal(err)
			}
			if rawOld != 1 || safeOld != 0 {
				t.Fatalf("before repair: raw old rows=%d, checked old rows=%d; want 1,0", rawOld, safeOld)
			}
			// Without the repair call the raw wrong-partition row above remains.
			if _, err := db.RepairMeaningVectorOwners(ctx, 20); err != nil {
				t.Fatal(err)
			}
			if _, err := db.RepairMeaningVectorOwners(ctx, 20); err != nil {
				t.Fatal(err)
			}
			var oldRows, newRows, safeNew int
			if err := db.Pool.QueryRow(ctx, `select count(*) filter(where project_key='LABL'), count(*) filter(where project_key='MVTO'),
				count(*) filter(where project_key='MVTO' and public.meaning_vectors_owner_matches_project(kind,id,project_key))
				from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&oldRows, &newRows, &safeNew); err != nil {
				t.Fatal(err)
			}
			if oldRows != 0 || newRows != 1 || safeNew != 1 {
				t.Fatalf("after repair: old=%d new=%d checked=%d; want 0,1,1", oldRows, newRows, safeNew)
			}
		})
	}
}

// An issue's title update enqueues its embedding while holding the issue row.
func TestMeaningVectorOwnerLockDoesNotDeadlockIssueEdit(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now())`); err != nil {
		t.Fatal(err)
	}
	owner, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(context.Background())
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	var ownerPID, writerPID int
	if err := owner.QueryRow(ctx, `select pg_backend_pid()`).Scan(&ownerPID); err != nil {
		t.Fatal(err)
	}
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `select 1 from issues where key='LABL-1' for update`); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, `update embeddings set model='second' where kind='issue' and id='LABL-1'`)
		written <- err
	}()
	writeReceived, editStarted, editReceived := false, false, false
	var edited chan error
	defer func() {
		if !writeReceived {
			_ = owner.Rollback(context.Background())
			<-written
		}
		if editStarted && !editReceived {
			_ = writer.Rollback(context.Background())
			<-edited
		}
	}()
	var writeErr error
	testwait.Eventually(t, "embedding write to finish without waiting on the issue", func() bool {
		select {
		case writeErr = <-written:
			writeReceived = true
			return true
		default:
		}
		var blocked bool
		if db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, ownerPID, writerPID).Scan(&blocked) == nil && blocked {
			t.Fatal("embedding write waits on the issue row, which can deadlock an issue edit")
		}
		return false
	})
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	edited = make(chan error, 1)
	go func() {
		_, err := owner.Exec(ctx, `update issues set title='changed title' where key='LABL-1'`)
		edited <- err
	}()
	editStarted = true
	testwait.Eventually(t, "issue edit to wait for the embedding writer", func() bool {
		var blocked bool
		return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, writerPID, ownerPID).Scan(&blocked) == nil && blocked
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	editErr := testwait.Receive(t, "issue edit to finish", edited)
	editReceived = true
	if editErr != nil {
		t.Fatal(editErr)
	}
	if err := owner.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
