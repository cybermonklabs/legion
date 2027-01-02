//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestWhatBecameOfAHiddenCommentIsForItsReaders: a row that says who took a comment, under which key it was sent or who put
// its thread away tells of the comment, and so does an event of an agent that took it or gave it back. The post of a hidden
// conversation and the comment on a hidden issue have such rows, and an outsider reads none of them. A public issue's comment
// is the measure: the outsider reads its rows. A third project keeps the member of the private one from reading everything.
func TestWhatBecameOfAHiddenCommentIsForItsReaders(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	writer := Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values ('DIROTHER', 'direct other', 'alice', 'private', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('DIRPRIV-1', 'DIRPRIV', 1, 'hidden', '00000000000000000001', '{"kind":"user","id":"carol"}'), ('DIRPUB-1', 'DIRPUB', 1, 'open', '00000000000000000002', '{"kind":"user","id":"carol"}')`)
	onIssue := func(key string) (id string) {
		t.Helper()
		if err := request.QueryRow(WithViewer(t.Context(), writer), `insert into comments (issue_key, author, body) values ($1, $2::jsonb, 'Words.') returning id::text`, key, carolWrites).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	insider, outsider := Viewer{Person: "dave", Open: true, Sees: everyDirectProject}, Viewer{Person: "erin", Open: true, Sees: publicProjectAlone}
	for _, comment := range []struct {
		name, id string
		hidden   bool
	}{
		{"a post to a hidden agent", agentPost{author: carolWrites, session: agentOfPrivate, body: "Words."}.store(t, request, &writer), true},
		{"a comment on a hidden issue", onIssue("DIRPRIV-1"), true},
		{"a comment on a public issue", onIssue("DIRPUB-1"), false},
	} {
		for _, row := range []struct{ what, insert, table, where string }{
			{"who took it", `insert into comment_acceptances (comment_id) values ($1::uuid)`, "comment_acceptances", "comment_id = $1::uuid"},
			{"its key", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1::uuid, 'sent under')`, "comment_send_request_keys", "comment_id = $1::uuid"},
			{"who put it away", `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1::uuid, 'carol', now())`, "user_agent_comment_thread_dismissed", "comment_id = $1::uuid"},
			{"the event of its taking", `insert into events (issue_key, type, actor, payload, notify, seq) select issue_key, 'comment.accepted', '{"kind":"session","id":"direct-private"}',
				jsonb_build_object('comment_id', $1::text, 'attempt', 1, 'target', 'session:direct-private'), false, 1 from comments where id = $1::uuid`, "events", "type = 'comment.accepted' and payload ->> 'comment_id' = $1::text"},
			{"the event of its return", `insert into events (issue_key, type, actor, payload, notify, seq) select issue_key, 'comment.withdrawn', '{"kind":"session","id":"direct-private"}',
				jsonb_build_object('comment_id', $1::text, 'attempt', 1, 'target', 'session:direct-private'), false, 2 from comments where id = $1::uuid`, "events", "type = 'comment.withdrawn' and payload ->> 'comment_id' = $1::text"},
		} {
			changeRow(t, database, row.insert, comment.id)
			if !readsRow(t, request, insider, row.table, row.where, comment.id) {
				t.Errorf("%s: a member of the private project does not read %s", comment.name, row.what)
			}
			if reads := readsRow(t, request, outsider, row.table, row.where, comment.id); reads == comment.hidden {
				t.Errorf("%s: an outsider reads %s %t, want %t", comment.name, row.what, reads, !comment.hidden)
			}
		}
	}
}

// writeAComment sends, takes, changes and deletes one comment of the home (an issue_key or a direct_session_id), each step as
// the role of a request.
func writeAComment(t *testing.T, request *Pool, id, home, of string) error {
	t.Helper()
	const kept = `insert into post_body_history (comment_id, body, edited_by) select id, body, author from comments where id = $1::uuid`
	for _, step := range []struct{ what, statement string }{
		{"save", `insert into comments (id, ` + home + `, author, body) values ($1::uuid, ` + QuoteLiteral(of) + `, '{"kind":"user","id":"carol"}', 'Words.')`},
		{"keep its key", `insert into comment_send_request_keys (comment_id, send_request_key) values ($1::uuid, 'sent under')`},
		{"try to deliver", `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ($1::uuid, 'session:direct-private', 1, 'btw', 'sent')`},
		{"take", `insert into comment_acceptances (comment_id) values ($1::uuid)`},
		{"put away", `insert into user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values ($1::uuid, 'carol', now())`},
		{"keep the text before the change", kept},
		{"change", `update comments set body = 'Changed.', edited_at = now() where id = $1::uuid`},
		{"keep the text before the deletion", kept},
		{"delete", `update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = author where id = $1::uuid`},
	} {
		var role string
		viewer := Viewer{Person: "carol", Open: true, Sees: everyDirectProject}
		if err := request.QueryRow(WithViewer(t.Context(), viewer), step.statement+` returning current_user::text`, id).Scan(&role); err != nil {
			return fmt.Errorf("%s: %w", step.what, err)
		}
		if role != RequestRole {
			t.Fatalf("%s ran as %s, so it shows nothing about %s", step.what, role, RequestRole)
		}
	}
	return nil
}

func deniedTo(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == pgerrcode.InsufficientPrivilege
}

// TestARequestWritesACommentBesideTheClosedTables: no request may touch the server's record of the copy, and none has to. A
// trigger that wrote it with the rights of the request would end each save. In the control one does, and with the rights of
// its owner it may.
func TestARequestWritesACommentBesideTheClosedTables(t *testing.T) {
	t.Parallel()
	database, request := openDirectPostStore(t)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('DIRPRIV-1', 'DIRPRIV', 1, 'hidden', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	requireCommentWritesBesideClosedTables(t, database, request)
}

func requireCommentWritesBesideClosedTables(t *testing.T, database *Store, request *Pool) {
	t.Helper()
	for _, table := range commentCopyTables {
		if _, stands := RowSecurityClasses[table]; !stands {
			continue
		}
		var rows int
		if err := request.QueryRow(WithViewer(t.Context(), Viewer{Person: "carol", Open: true, Sees: everyDirectProject}), `select count(*) from `+table).Scan(&rows); !deniedTo(err) {
			t.Errorf("a request reads %d rows of %s (%v), want its right denied", rows, table, err)
		}
	}
	if err := writeAComment(t, request, "d4000000-0000-4000-8000-000000000001", "issue_key", "DIRPRIV-1"); err != nil {
		t.Errorf("a comment on an issue: %v", err)
	}
	if err := writeAComment(t, request, "d4000000-0000-4000-8000-000000000002", "direct_session_id", agentOfPrivate); err != nil {
		t.Errorf("a direct post: %v", err)
	}

	changeRow(t, database, `create function note_the_copy() returns trigger language plpgsql as $$
		begin
			insert into public.moved_posts_copy (done) values (true) on conflict do nothing;
			return null;
		end $$;
		create trigger note_the_copy after update of body on comments for each row execute function note_the_copy()`)
	if err := writeAComment(t, request, "d4000000-0000-4000-8000-000000000003", "direct_session_id", agentOfPrivate); !deniedTo(err) {
		t.Errorf("control: a trigger with the rights of the request writes the closed table: %v, want its right denied", err)
	}
	changeRow(t, database, `alter function note_the_copy() security definer`)
	if err := writeAComment(t, request, "d4000000-0000-4000-8000-000000000004", "direct_session_id", agentOfPrivate); err != nil {
		t.Errorf("a trigger with the rights of its owner: %v", err)
	}
	changeRow(t, database, `drop trigger note_the_copy on comments`)
}

func readsRow(t *testing.T, request *Pool, viewer Viewer, table, where, id string) (reads bool) {
	t.Helper()
	var role string
	if err := request.QueryRow(WithViewer(t.Context(), viewer), "select current_user::text, exists (select from "+table+" where "+where+")", id).Scan(&role, &reads); err != nil || role != RequestRole {
		t.Fatalf("%+v reads %s as %q: %v", viewer, table, role, err)
	}
	return reads
}
