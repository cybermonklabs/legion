package store

import (
	"context"
	"testing"
)

func TestMeaningVectorMoveIsHiddenUntilRepair(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "queued repair", true: "disabled owner trigger control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := context.Background()
			execFixture(t, ctx, db, "create destination", `insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
			execFixture(t, ctx, db, "seed source", `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
			execFixture(t, ctx, db, "clear fixture queue", `delete from meaning_vectors_owner_repairs`)
			if control {
				execFixture(t, ctx, db, "disable owner trigger", `alter table issues disable trigger meaning_vectors_issue_changed`)
			}
			execFixture(t, ctx, db, "move owner", `update issues set project_key='MVTO' where key='LABL-1'`)
			var oldRaw, oldVisible, newRows int
			if err := db.Pool.QueryRow(ctx, `select count(*) filter(where project_key='LABL'),
				count(*) filter(where project_key='LABL' and `+ownerInPartition+`),
				count(*) filter(where project_key='MVTO') from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&oldRaw, &oldVisible, &newRows); err != nil {
				t.Fatal(err)
			}
			if oldRaw != 1 || oldVisible != 0 || newRows != 0 {
				t.Fatalf("before repair: old raw=%d old visible=%d new=%d; want 1,0,0", oldRaw, oldVisible, newRows)
			}
			count, err := RepairMeaningVectorOwners(ctx, db.Pool, 20)
			if err != nil {
				t.Fatal(err)
			}
			if control {
				if count != 0 {
					t.Fatalf("disabled trigger queued %d repairs", count)
				}
			} else if count != 1 {
				t.Fatalf("one owner move repaired %d entries", count)
			}
			if err := db.Pool.QueryRow(ctx, `select count(*) filter(where project_key='LABL'),count(*) filter(where project_key='MVTO')
				from meaning_vectors where kind='issue' and id='LABL-1'`).Scan(&oldRaw, &newRows); err != nil {
				t.Fatal(err)
			}
			if control && (oldRaw != 1 || newRows != 0) || !control && (oldRaw != 0 || newRows != 1) {
				t.Fatalf("control=%t after repair: old=%d new=%d", control, oldRaw, newRows)
			}
		})
	}
}

const ownerInPartition = `exists (select 1 from public.meaning_vectors_owner(meaning_vectors.kind, meaning_vectors.id) o
	where o.project_key = meaning_vectors.project_key)`

func TestMeaningVectorSourceBeforeOwnerIsRepaired(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "source then owner", true: "disabled insert trigger control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			execFixture(t, ctx, db, "insert source without owner", `insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values('issue','LABL-2','Second',encode(sha256(convert_to('Second','UTF8')),'hex'),
				encode(sha256(convert_to('Second','UTF8')),'hex'),('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`)
			var queued int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-2'`).Scan(&queued); err != nil || queued != 1 {
				t.Fatalf("source miss queued=%d error=%v; want one", queued, err)
			}
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 {
				t.Fatalf("repair before owner exists: count=%d error=%v", n, err)
			}
			if control {
				execFixture(t, ctx, db, "disable owner insert trigger", `alter table issues disable trigger meaning_vectors_issue_insert`)
			}
			execFixture(t, ctx, db, "insert owner", `insert into issues(key,project_key,number,title,created_by,rank)
				values('LABL-2','LABL',2,'Second','{"kind":"user","id":"alice"}','00000002')`)
			if n, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil || n != 1 && !control || n != 0 && control {
				t.Fatalf("repair after owner arrives: control=%t count=%d error=%v", control, n, err)
			}
			var count int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key='LABL' and kind='issue' and id='LABL-2'`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			want := 1
			if control {
				want = 0
			}
			if count != want {
				t.Fatalf("control=%t vectors=%d want=%d", control, count, want)
			}
		})
	}
}

const itemProjects = `select concat_ws(' | ',
	coalesce((select concat(subject_project, ' labelled ', coalesce(project_key, 'none')) from search_items where kind = $3 and id = $4), 'no row'),
	(select coalesce(subject_project, 'none') from embeddings where kind = $1 and id = $2),
	coalesce((select string_agg(concat(project_key, ' in ', tableoid::regclass, case when ` + ownerInPartition + ` then '' else ', hidden' end), '; ')
		from meaning_vectors where kind = $1 and id = $2), 'no copy'))`
