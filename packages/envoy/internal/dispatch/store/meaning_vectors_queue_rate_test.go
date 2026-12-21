package store

import (
	"context"
	"testing"
)

func TestMeaningVectorOwnerWritesQueueOnlyProjectChanges(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into projects(key,name,default_assignee) values ('MVTO','Destination','alice@example.test')`)
	exec(`insert into issues(key,project_key,number,title,created_by,rank)
		select 'LABL-'||n,'LABL',n,'new issue','{"kind":"user","id":"alice"}',lpad(n::text,8,'0') from generate_series(2,101) n`)
	const artifact = "11111111-1111-4111-8111-111111111111"
	const comment = "22222222-2222-4222-8222-222222222222"
	const message = "33333333-3333-4333-8333-333333333333"
	const ask = "44444444-4444-4444-8444-444444444444"
	exec(`insert into artifacts(id,project_key,slug,name,kind,created_by) values($1::uuid,'LABL','doc','Document','doc','{"kind":"user","id":"alice"}')`, artifact)
	exec(`insert into comments(id,issue_key,author,body) values($1::uuid,'LABL-2','{"kind":"user","id":"alice"}','comment')`, comment)
	exec(`insert into messages(id,issue_key,author,body) values($1::uuid,'LABL-2','{"kind":"user","id":"alice"}','message')`, message)
	exec(`insert into asks(id,issue_key,author,question) values($1::uuid,'LABL-2','{"kind":"user","id":"alice"}','question')`, ask)
	exec(`update issues set title='edited',created_by='{"kind":"user","id":"alice"}',project_key=project_key where key like 'LABL-%'`)
	exec(`update artifacts set name='Edited',project_key=project_key where id=$1::uuid`, artifact)
	exec(`update comments set body='edited',author=author where id=$1::uuid`, comment)
	exec(`update messages set body='edited',author=author where id=$1::uuid`, message)
	exec(`update asks set question='edited',author=author where id=$1::uuid`, ask)
	// A parent-link edit within one project is not a project move.
	exec(`update comments set issue_key='LABL-7' where id=$1::uuid`, comment)
	exec(`update messages set issue_key='LABL-7' where id=$1::uuid`, message)
	exec(`update asks set issue_key='LABL-7' where id=$1::uuid`, ask)
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("ordinary owner inserts and edits queued %d repairs, want none", count)
	}
	t.Logf("100 ordinary issue inserts and edits plus other owner writes queued %d repairs", count)
	// Control: an actual project change does enqueue the affected owner.
	exec(`update issues set project_key='MVTO' where key='LABL-6'`)
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='issue' and owner_id='LABL-6'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("project-move control queued %d, error=%v; want one", count, err)
	}
	// A soft deletion hides its owner, whose own trigger deletes the copies at its commit (migration
	// 20261221014944), so it queues no repair; the undelete that brings the owner back queues one.
	exec(`update comments set deleted_at=clock_timestamp() where id=$1::uuid`, comment)
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='comment_block' and owner_id=$1`, "comment/"+comment).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the soft delete queued %d, error=%v; want none", count, err)
	}
	exec(`update comments set deleted_at=null where id=$1::uuid`, comment)
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_owner_repairs where kind='comment_block' and owner_id=$1`, "comment/"+comment).Scan(&count); err != nil || count != 1 {
		t.Fatalf("undelete control queued %d, error=%v; want one", count, err)
	}
}
