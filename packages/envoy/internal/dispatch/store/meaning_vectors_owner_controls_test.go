package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func TestMeaningVectorEachOwnerProjectTrigger(t *testing.T) {
	t.Parallel()
	const artifact = "11111111-1111-4111-8111-111111111111"
	const comment = "22222222-2222-4222-8222-222222222222"
	const message = "33333333-3333-4333-8333-333333333333"
	const ask = "44444444-4444-4444-8444-444444444444"
	cases := []struct{ name, table, trigger, kind, id, where, move, restore string }{
		{"issue", "issues", "meaning_vectors_issue_changed", "issue", "LABL-1", `key='LABL-1'`, `project_key='MVTO'`, `project_key='LABL'`},
		{"document", "artifacts", "meaning_vectors_artifact_changed", "document_block", artifact + "#b1", `id='` + artifact + `'::uuid`, `project_key='MVTO'`, `project_key='LABL'`},
		{"comment", "comments", "meaning_vectors_comment_changed", "comment_block", "comment/" + comment + "#b1", `id='` + comment + `'::uuid`, `issue_key='MVTO-99'`, `issue_key='LABL-1'`},
		{"message", "messages", "meaning_vectors_message_changed", "message_block", "message/" + message + "#b1", `id='` + message + `'::uuid`, `issue_key='MVTO-99'`, `issue_key='LABL-1'`},
		{"ask", "asks", "meaning_vectors_ask_changed", "ask_part", "ask/" + ask + "#b1", `id='` + ask + `'::uuid`, `issue_key='MVTO-99'`, `issue_key='LABL-1'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			keylesstest.DropConstraints(t, db.Pool)
			ctx := context.Background()
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			exec(`insert into projects(key,name,default_assignee) values('MVTO','Destination','alice@example.test')`)
			exec(`insert into issues(key,project_key,number,title,created_by,rank) values('MVTO-99','MVTO',99,'Destination','{"kind":"user","id":"alice"}','00000099')`)
			exec(`insert into artifacts(id,project_key,slug,name,kind,created_by) values($1::uuid,'LABL','doc','Doc','doc','{"kind":"user","id":"alice"}')`, artifact)
			exec(`insert into comments(id,issue_key,author,body) values($1::uuid,'LABL-1','{"kind":"user","id":"alice"}','comment')`, comment)
			exec(`insert into messages(id,issue_key,author,body) values($1::uuid,'LABL-1','{"kind":"user","id":"alice"}','message')`, message)
			exec(`insert into asks(id,issue_key,author,question) values($1::uuid,'LABL-1','{"kind":"user","id":"alice"}','question')`, ask)
			exec(`insert into embeddings(kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values($1,$2,'test','h','h',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'model',now())`, tc.kind, tc.id)
			exec(`update ` + tc.table + ` set ` + tc.move + ` where ` + tc.where)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
				t.Fatal(err)
			}
			var project string
			if err := db.Pool.QueryRow(ctx, `select project_key from meaning_vectors where kind=$1 and id=$2`, tc.kind, tc.id).Scan(&project); err != nil || project != "MVTO" {
				t.Fatalf("after owner move: project=%q error=%v", project, err)
			}
			exec(`alter table ` + tc.table + ` disable trigger ` + tc.trigger)
			if tc.table != "issues" {
				exec(`alter table ` + tc.table + ` disable trigger zz_row_security_propagate`)
			}
			exec(`update ` + tc.table + ` set ` + tc.restore + ` where ` + tc.where)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
				t.Fatal(err)
			}
			if err := db.Pool.QueryRow(ctx, `select project_key from meaning_vectors where kind=$1 and id=$2`, tc.kind, tc.id).Scan(&project); err != nil || project != "MVTO" {
				t.Fatalf("disabled trigger control: project=%q error=%v", project, err)
			}
		})
	}
}
