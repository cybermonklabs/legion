//go:build testhooks

package store

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAMoveGivesAnItemItsNewProjectInEachSearchTable moves a document, a comment, a question and a message by a statement
// of their own, since no write of Dispatch moves them, and a file of an agent's conversation, with the posts on it, by a
// new version. From the commit on, search_items and embeddings name the new project. The copy of a vector stands under
// the old project, where the test of its owner hides it, until the owner repair moves it. A conversation's file and its
// posts have no copy at any time. The switch of a project to private writes none of the three tables: each row goes on
// naming the project, and the partition pass then moves the copies to the default partition.
func TestAMoveGivesAnItemItsNewProjectInEachSearchTable(t *testing.T) {
	t.Parallel()
	const (
		document    = "9e000000-0000-4000-8000-000000000001"
		comment     = "9e000000-0000-4000-8000-000000000002"
		ask         = "9e000000-0000-4000-8000-000000000003"
		message     = "9e000000-0000-4000-8000-000000000004"
		file        = "9e000000-0000-4000-8000-000000000005"
		fileComment = "9e000000-0000-4000-8000-000000000006"
		fileAsk     = "9e000000-0000-4000-8000-000000000007"
		carol       = `{"kind":"user","id":"carol"}`
		carolOfLABL = `{"kind":"user","id":"carol","project":"LABL"}`
		daveOfMVTO  = `{"kind":"user","id":"dave","project":"MVTO"}`
		version     = `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, 'words', jsonb_build_array($3::jsonb))`
	)
	items := []struct {
		kind, window, searched, id string
		inConversation             bool
	}{
		{"document_block", document + "#b1", "document", document, false},
		{"comment_block", "comment/" + comment + "#b1", "comment", comment, false},
		{"ask_part", "ask/" + ask + "#b1", "ask", ask, false},
		{"message_block", "message/" + message + "#b1", "message", message, false},
		{"document_block", file + "#b1", "document", file, true},
		{"comment_block", "comment/" + fileComment + "#b1", "comment", fileComment, true},
		{"ask_part", "ask/" + fileAsk + "#b1", "ask", fileAsk, true},
	}
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	beginKeyFills(t, db)
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
	changeRow(t, db, `insert into issues (key, project_key, number, title, created_by, rank) values ('MVTO-1', 'MVTO', 1, 'Destination', $1, '00000001')`, carol)
	partition := func() {
		t.Helper()
		if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	partition()
	changeRow(t, db, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1, 'LABL', 'doc', 'Document', 'doc', $2)`, document, carol)
	changeRow(t, db, version, document, 1, carol)
	changeRow(t, db, `insert into comments (id, issue_key, author, body) values ($1, 'LABL-1', $2, 'words')`, comment, carol)
	changeRow(t, db, `insert into asks (id, issue_key, author, question) values ($1, 'LABL-1', $2, 'words?')`, ask, carol)
	changeRow(t, db, `insert into messages (id, issue_key, author, body) values ($1, 'LABL-1', $2, 'words')`, message, carol)
	changeRow(t, db, `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1, 'conversation', 'words', 'words.md', 'doc', $2)`, file, carolOfLABL)
	changeRow(t, db, version, file, 1, carolOfLABL)
	changeRow(t, db, `insert into comments (id, artifact_id, author, body) values ($1, $2, $3, 'words')`, fileComment, file, carol)
	changeRow(t, db, `insert into asks (id, artifact_id, author, question) values ($1, $2, $3, 'words?')`, fileAsk, file, carol)
	for _, item := range items {
		changeRow(t, db, `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ($1, $2, 'words', 'hash', 'hash', `+readableCopiesVector+`, 'model', now())`, item.kind, item.window)
	}
	search := func() {
		t.Helper()
		if _, err := db.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
			t.Fatal(err)
		}
	}
	require := func(stage, project, label, copied string) {
		t.Helper()
		for _, item := range items {
			want := fmt.Sprintf("%s labelled %s | %s | %s", project, label, project, copied)
			switch {
			case item.inConversation && item.id == file:
				want = fmt.Sprintf("no row | %s | no copy", project)
			case item.searched == "message":
				want = fmt.Sprintf("no row | %s | %s", project, copied)
			case item.inConversation:
				want = fmt.Sprintf("%s labelled none | %s | no copy", project, project)
			}
			var held string
			if err := db.Pool.QueryRow(ctx, itemProjects, item.kind, item.window, item.searched, item.id).Scan(&held); err != nil || held != want {
				t.Errorf("%s: search_items | embeddings | meaning_vectors hold the %s %s as %q (%v), want %q", stage, item.searched, item.id, held, err, want)
			}
		}
		requireRowSecurityExpectedKeys(t, db, []string{"artifacts", "asks", "comments", "embeddings", "messages", "search_items"})
	}
	search()
	changeRow(t, db, `delete from meaning_vectors_owner_repairs`)
	require("as written", "LABL", "LABL", "LABL in meaning_vectors_p_labl")

	changeRow(t, db, `update artifacts set project_key = 'MVTO' where id = $1`, document)
	facts.ExecItems(t, db.Pool, `update comments set issue_key = 'MVTO-1' where id = $1`, comment)
	facts.ExecItems(t, db.Pool, `update asks set issue_key = 'MVTO-1' where id = $1`, ask)
	changeRow(t, db, `update messages set issue_key = 'MVTO-1' where id = $1`, message)
	changeRow(t, db, version, file, 2, daveOfMVTO)
	require("after the moves", "MVTO", "LABL", "LABL in meaning_vectors_p_labl, hidden")
	search()
	require("after the search worker", "MVTO", "MVTO", "LABL in meaning_vectors_p_labl, hidden")
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
		t.Fatal(err)
	}
	require("after the owner repair", "MVTO", "MVTO", "MVTO in meaning_vectors_p_mvto")

	places := func() string {
		t.Helper()
		var rows string
		if err := db.Pool.QueryRow(ctx, `select concat_ws(' | ', (select string_agg(ctid::text, ' ' order by kind, id) from search_items),
			(select string_agg(ctid::text, ' ' order by kind, id) from embeddings), (select string_agg(ctid::text, ' ' order by kind, id) from meaning_vectors))`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := places()
	changeRow(t, db, `update projects set visibility = 'private' where key = 'MVTO'`)
	if after := places(); after != before {
		t.Errorf("the switch to private moved the rows of the three tables from %s to %s, want none written", before, after)
	}
	require("after the switch to private", "MVTO", "MVTO", "MVTO in meaning_vectors_p_mvto")
	partition()
	require("after the partition pass", "MVTO", "MVTO", "MVTO in meaning_vectors_default")
}
