package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func seedAVectorOfEachKind(t *testing.T, ctx context.Context, db *Store) map[string]string {
	t.Helper()
	const artifact = "11111111-1111-4111-8111-111111111111"
	const comment = "22222222-2222-4222-8222-222222222222"
	const message = "33333333-3333-4333-8333-333333333333"
	const ask = "44444444-4444-4444-8444-444444444444"
	execFixture(t, ctx, db, "make the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, artifact)
	execFixture(t, ctx, db, "make the comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Comment')`, comment, artifact)
	execFixture(t, ctx, db, "make the message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, message)
	execFixture(t, ctx, db, "make the ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Question?')`, ask, artifact)
	for _, row := range []struct{ kind, id string }{
		{"issue", "LABL-1"},
		{"document_block", artifact + "#b1"},
		{"comment_block", "comment/" + comment + "#b1"},
		{"message_block", "message/" + message + "#b1"},
		{"ask_part", "ask/" + ask + "#b1"},
	} {
		execFixture(t, ctx, db, "embed the "+row.kind, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ($1, $2, 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())
			on conflict (kind, id) do update set embedded_hash = excluded.embedded_hash, embedding = excluded.embedding, model = excluded.model, embedded_at = excluded.embedded_at`, row.kind, row.id)
	}
	return map[string]string{"issue": "LABL-1", "document_block": artifact, "comment_block": comment, "message_block": message, "ask_part": ask}
}

func TestMeaningVectorOwnersAndChanges(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	const destinationArtifact = "55555555-5555-4555-8555-555555555555"
	exec(`insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
	exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'MVTO', 'dest', 'Destination', 'doc', '{"kind":"user","id":"alice"}')`, destinationArtifact)
	owners := seedAVectorOfEachKind(t, ctx, db)
	artifact, comment, message, ask := owners["document_block"], owners["comment_block"], owners["message_block"], owners["ask_part"]
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if n := count(`select count(*) from meaning_vectors where project_key = 'LABL' and author_kind = 'user' and model = 'first'`); n != 5 {
		t.Fatalf("project contains %d user windows, want 5", n)
	}
	facts.ExecItems(t, db.Pool, `update comments set artifact_id = $2::uuid, author = '{"kind":"session","id":"session-1"}' where id = $1::uuid`, comment, destinationArtifact)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if n := count(`select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1 and author_kind = 'session'`, comment); n != 1 {
		t.Fatalf("comment author change produced %d session rows", n)
	}
	exec(`update artifacts set project_key = 'MVTO' where id = $1::uuid`, artifact)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if n := count(`select count(*) from meaning_vectors where project_key = 'MVTO' and kind in ('document_block', 'comment_block', 'ask_part')`); n != 3 {
		t.Fatalf("moving the document moved %d of its three kinds", n)
	}
	exec(`update embeddings set model = 'second' where kind = 'message_block' and id = $1`, "message/"+message+"#b1")
	if n := count(`select count(*) from meaning_vectors where kind = 'message_block' and owner_id = $1 and model = 'second'`, message); n != 1 {
		t.Fatalf("message model change produced %d updated vectors", n)
	}
	exec(`alter table embeddings disable trigger meaning_vectors_update`)
	exec(`update embeddings set model = 'third' where kind = 'message_block' and id = $1`, "message/"+message+"#b1")
	if n := count(`select count(*) from meaning_vectors where kind = 'message_block' and owner_id = $1 and model = 'second'`, message); n != 1 {
		t.Fatalf("control: disabled embedding-update trigger did not leave the old model")
	}
	exec(`alter table embeddings enable trigger meaning_vectors_update`)
	exec(`update embeddings set model = 'second' where kind = 'message_block' and id = $1`, "message/"+message+"#b1")
	exec(`delete from embeddings where kind = 'ask_part' and id = $1`, "ask/"+ask+"#b1")
	if n := count(`select count(*) from meaning_vectors where kind = 'ask_part' and owner_id = $1`, ask); n != 0 {
		t.Fatalf("deleted ask embedding left %d vectors", n)
	}
	exec(`alter table embeddings disable trigger meaning_vectors_delete`)
	exec(`delete from embeddings where kind = 'message_block' and id = $1`, "message/"+message+"#b1")
	if n := count(`select count(*) from meaning_vectors where kind = 'message_block' and owner_id = $1`, message); n != 1 {
		t.Fatalf("control: disabled embedding-delete trigger did not leave the window")
	}
	exec(`alter table comments disable trigger meaning_vectors_comment_changed`)
	facts.ExecItems(t, db.Pool, `update comments set issue_key = 'LABL-1', artifact_id = null, author = '{"kind":"user","id":"alice"}' where id = $1::uuid`, comment)
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	if n := count(`select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1 and author_kind = 'session'`, comment); n != 1 {
		t.Fatalf("control: disabling the comment trigger did not leave its old author")
	}
}

func TestMeaningVectorOwnerDeleteRemovesWindows(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "normal", true: "trigger disabled"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			const id = "22222222-2222-4222-8222-222222222222"
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, id)
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('comment_block', $1, 'test', 'hash', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`, "comment/"+id+"#b1")
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
				t.Fatal(err)
			}
			if control {
				exec(`alter table comments disable trigger meaning_vectors_comment_hidden_delete`)
			}
			exec(`delete from comments where id = $1::uuid`, id)
			if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'comment_block' and owner_id = $1`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			want := 0
			if control {
				want = 1
			}
			if n != want {
				t.Fatalf("control=%t: deleted owner left %d windows, want %d", control, n, want)
			}
		})
	}
}
