package store

import (
	"context"
	"testing"
)

// TestAWriteThatHidesAnOwnerMarksItsPartitionDirty holds every write that hides an owner from the
// readers of its project's partition of meaning_vectors to writing a dirty row of that project in
// its own transaction (migration 20261215200438), with a repair_through that covers the owner
// repair the write queued, so the partition is walked by no search until a pass has VACUUMed it
// after that repair; and holds the repair to removing the hidden copy. Each case's control runs the
// same write with the trigger that writes the dirty row disabled, which writes none.
func TestAWriteThatHidesAnOwnerMarksItsPartitionDirty(t *testing.T) {
	t.Parallel()
	const (
		document = "51515151-5151-4515-8515-515151515151"
		comment  = "52525252-5252-4525-8525-525252525252"
		message  = "53535353-5353-4535-8535-535353535353"
		ask      = "54545454-5454-4545-8545-545454545454"
	)
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	cases := []struct {
		name     string
		kind, id string
		table    string
		trigger  string
		write    string
	}{
		{"an issue moved to another project", "comment_block", "comment/" + comment + "#b1", "issues", "meaning_vectors_issue_hidden",
			`update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`},
		{"a comment moved to another project's issue", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden",
			`update comments set issue_key = 'MVTO-1' where id = '` + comment + `'`},
		{"a comment soft-deleted", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden",
			`update comments set deleted_at = now() where id = '` + comment + `'`},
		{"a comment deleted", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden_delete",
			`delete from comments where id = '` + comment + `'`},
		{"a message soft-deleted", "message_block", "message/" + message + "#b1", "messages", "meaning_vectors_message_hidden",
			`update messages set deleted_at = now() where id = '` + message + `'`},
		{"an ask moved to another project's issue", "ask_part", "ask/" + ask + "#q", "asks", "meaning_vectors_ask_hidden",
			`update asks set issue_key = 'MVTO-1' where id = '` + ask + `'`},
		{"an ask deleted", "ask_part", "ask/" + ask + "#q", "asks", "meaning_vectors_ask_hidden_delete",
			`delete from asks where id = '` + ask + `'`},
		{"a document moved to another project", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden",
			`update artifacts set project_key = 'MVTO' where id = '` + document + `'`},
		{"a document that is no longer one", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden",
			`update artifacts set kind = 'file' where id = '` + document + `'`},
		{"a document deleted", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden_delete",
			`delete from artifacts where id = '` + document + `'`},
		{"a document marked deleted", "document_block", document + "#b1", "artifact_deletions", "meaning_vectors_document_marked",
			`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + document + `', now(), '{"kind":"user","id":"alice"}')`},
	}
	for _, tc := range cases {
		for _, control := range []bool{false, true} {
			name := tc.name
			if control {
				name += ", control: " + tc.trigger + " disabled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := context.Background()
				exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
				exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
				exec("seed the destination's issue", `insert into issues (key, project_key, number, title, created_by, rank)
					values ('MVTO-1', 'MVTO', 1, 'Destination', '{"kind":"user","id":"alice"}', '00000001')`)
				exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
				exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
				exec("seed the message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, message)
				exec("seed the ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, ask)
				exec("embed the source", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ($1, $2, 'text', 'h', 'h', `+vector+`, 'model', now())`, tc.kind, tc.id)
				copies := func() int {
					t.Helper()
					var n int
					if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = $1 and id = $2`,
						tc.kind, tc.id).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				if n := copies(); n != 1 {
					t.Fatalf("before the write LABL holds %d copies of %s %s, want 1", n, tc.kind, tc.id)
				}
				exec("clear the fixture's repairs and dirty rows", `delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty`)
				if control {
					exec("disable "+tc.trigger, `alter table `+tc.table+` disable trigger `+tc.trigger)
				}
				exec(tc.name, tc.write)
				var dirty int
				var covered bool
				if err := db.Pool.QueryRow(ctx, `select count(*),
					coalesce(bool_or(d.repair_through >= (select max(q.id) from meaning_vectors_owner_repairs q)), false)
					from meaning_vectors_dirty d where d.project_key = 'LABL'`).Scan(&dirty, &covered); err != nil {
					t.Fatal(err)
				}
				switch {
				case control && dirty != 0:
					t.Errorf("with %s disabled the write left %d dirty rows of LABL, want none", tc.trigger, dirty)
				case !control && (dirty == 0 || !covered):
					t.Errorf("the write left %d dirty rows of LABL, covering its queued repair: %t; want one that covers it", dirty, covered)
				}
				if control {
					return
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
					t.Fatal(err)
				}
				if n := copies(); n != 0 {
					t.Errorf("after the write's repair LABL holds %d copies of %s %s, want none", n, tc.kind, tc.id)
				}
			})
		}
	}
}

// TestAClearedMarkCopiesTheDocumentAgain holds a document's cleared deleted mark to queueing its
// repair, which copies its window into its partition again. The control is the document while
// marked: its repair removed its copy.
func TestAClearedMarkCopiesTheDocumentAgain(t *testing.T) {
	t.Parallel()
	const document = "55555555-5151-4515-8515-515151515151"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec("embed the document", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b1', 'text', 'h', 'h', `+vector+`, 'model', now())`, document)
	copies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'document_block' and id = $1 || '#b1'`,
			document).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repair := func() {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
			t.Fatal(err)
		}
	}
	exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, document)
	repair()
	if n := copies(); n != 0 {
		t.Fatalf("control: after its mark's repair the marked document holds %d copies, want none", n)
	}
	exec("clear the mark", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, document)
	repair()
	if n := copies(); n != 1 {
		t.Errorf("after the mark's clear and its repair the document holds %d copies, want 1", n)
	}
}
