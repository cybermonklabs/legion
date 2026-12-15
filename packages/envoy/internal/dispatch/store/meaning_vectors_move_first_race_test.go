package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A destination row can become visible while a re-embed waits on an older vector.
func TestMeaningVectorMoveBeforeReembedKeepsLatestVector(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "source-locked upsert", true: "old insert control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			if _, err := db.Pool.Exec(ctx, `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test');
				insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`); err != nil {
				t.Fatal(err)
			}
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if control {
				if _, err := db.Pool.Exec(ctx, `create or replace function public.meaning_vectors_sync(p_kind text,p_id text,p_label text) returns void language plpgsql as $$
				declare v_project text;
				begin
				 select o.project_key into v_project from embeddings e cross join lateral meaning_vectors_owner(e.kind,e.id) o
				  where e.kind=p_kind and e.id=p_id and e.embedding is not null and e.model is not null;
				 delete from meaning_vectors where kind=p_kind and id=p_id and project_key is distinct from v_project;
				 if v_project is null then return; end if;
				 delete from meaning_vectors v using embeddings e where v.project_key=v_project and v.kind=p_kind and v.id=p_id
				  and e.kind=p_kind and e.id=p_id and (v.model,v.embedding) is distinct from (e.model,e.embedding::halfvec(1536));
				 insert into meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
				 select o.project_key,e.kind,e.id,o.owner_id,o.author_kind,e.model,e.embedding::halfvec(1536)
				 from embeddings e cross join lateral meaning_vectors_owner(e.kind,e.id) o
				 where e.kind=p_kind and e.id=p_id and e.embedding is not null and e.model is not null
				 and not exists(select 1 from meaning_vectors v where v.project_key=o.project_key and v.kind=e.kind and v.id=e.id)
				 on conflict(project_key,kind,id) do nothing;
				end $$`); err != nil {
					t.Fatal(err)
				}
			}
			move, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer move.Rollback(context.Background())
			blocker, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer blocker.Rollback(context.Background())
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			var blockerPID, writerPID int
			if err := blocker.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blockerPID); err != nil {
				t.Fatal(err)
			}
			if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
				t.Fatal(err)
			}
			if _, err := blocker.Exec(ctx, `select 1 from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1' for update`); err != nil {
				t.Fatal(err)
			}
			if _, err := blocker.Exec(ctx, `insert into meaning_vectors(project_key,kind,id,owner_id,author_kind,model,embedding)
				select 'MVTO',kind,id,owner_id,author_kind,model,embedding from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-1'`); err != nil {
				t.Fatal(err)
			}
			if _, err := move.Exec(ctx, `update issues set project_key='MVTO' where key='LABL-1'`); err != nil {
				t.Fatal(err)
			}
			written := make(chan error, 1)
			go func() {
				_, err := writer.Exec(ctx, `update embeddings set model='second', embedded_hash=content_hash,
				embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector where kind='issue' and id='LABL-1'`)
				written <- err
			}()
			received := false
			defer func() {
				if !received {
					_ = blocker.Rollback(context.Background())
					<-written
				}
			}()
			testwait.Eventually(t, "re-embed to wait on the old vector", func() bool {
				var blocked bool
				return db.Pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`, blockerPID, writerPID).Scan(&blocked) == nil && blocked
			})
			if err := move.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := blocker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			writeErr := testwait.Receive(t, "re-embed after the move", written)
			received = true
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			assertStored := func(stage, wantModel string, wantValue float32) {
				t.Helper()
				var destination, elsewhere int
				var model string
				var vectorMatches, sourceV2 bool
				err := db.Pool.QueryRow(ctx, `select
					count(*) filter (where v.project_key='MVTO'),
					count(*) filter (where v.project_key<>'MVTO'),
					coalesce(min(v.model) filter (where v.project_key='MVTO'),''),
					coalesce(bool_and(v.embedding=('[' || array_to_string(array_fill($1::real,array[1536]),',') || ']')::halfvec(1536))
						filter (where v.project_key='MVTO'),false),
					coalesce(bool_and(e.model='second' and e.embedding=('[' || array_to_string(array_fill(0.02::real,array[1536]),',') || ']')::vector),false)
					from meaning_vectors v join embeddings e on e.kind=v.kind and e.id=v.id
					where v.kind='issue' and v.id='LABL-1'`, wantValue).
					Scan(&destination, &elsewhere, &model, &vectorMatches, &sourceV2)
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("%s: destination=%d elsewhere=%d model=%q vector_%g=%t source_v2=%t",
					stage, destination, elsewhere, model, wantValue, vectorMatches, sourceV2)
				if destination != 1 || elsewhere != 0 {
					t.Errorf("%s: destination=%d elsewhere=%d; want 1 and 0", stage, destination, elsewhere)
				}
				if model != wantModel || !vectorMatches || !sourceV2 {
					t.Errorf("%s: model=%q vector_%g=%t source_v2=%t; want model %q and both vectors matching",
						stage, model, wantValue, vectorMatches, sourceV2, wantModel)
				}
			}
			if control {
				assertStored("after re-embed with old insert", "first", 0.01)
			} else {
				assertStored("after re-embed with source upsert", "second", 0.02)
			}
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20, DefaultMeaningVectorOwnerRepairCopies); err != nil {
				t.Fatal(err)
			}
			assertStored("after repair", "second", 0.02)
		})
	}
}
