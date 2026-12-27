package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// formedComment is one stored comment's key form, with what decides it and what its creating event
// says of it.
type formedComment struct {
	ID        string
	Form      string
	Ownerless bool
	Moved     bool
	EventForm []string
}

// formedComments is every stored comment but those of except, by id. A form that is null reads
// "none", as one an event leaves out does.
func formedComments(t *testing.T, database *store.Store, except []string) []formedComment {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.id::text as id, coalesce(c.send_key_form, 'none') as form,
		       c.issue_key is null and c.artifact_id is null as ownerless, c.moved as moved,
		       array(select coalesce(e.payload->>'send_key_form', 'none') from events e
		             where e.type in ('comment.created', 'comment.answered') and e.payload->>'id' = c.id::text order by e.id) as event_form
		from comments c where c.id <> all($1::uuid[]) order by c.id`, except)
	if err != nil {
		t.Fatalf("read the stored comments' forms: %v", err)
	}
	comments, err := pgx.CollectRows(rows, pgx.RowToStructByName[formedComment])
	if err != nil {
		t.Fatalf("read the stored comments' forms: %v", err)
	}
	return comments
}

func idsOf(comments []formedComment) []string {
	ids := make([]string, len(comments))
	for index, comment := range comments {
		ids[index] = comment.ID
	}
	return ids
}

// TestEachReleaseOneWriterRecordsItsKeyForm: every comment a writer of release 1 stores
// (postWriters, which holds every route that writes a post) records the form its sends go under:
// the message form on a post with no issue and no document, on one a message route wrote and on
// one in a moved thread, and the comment form on every other; and a comment of an issue or a
// document names that form in its creating event. A Define side question stores no comment.
func TestEachReleaseOneWriterRecordsItsKeyForm(t *testing.T) {
	t.Parallel()
	requireEveryPostRouteDriven(t)
	rig := newReleaseOneRig(t)
	rig.startRelay(t)
	for _, writer := range postWriters {
		t.Run(writer.name(), func(t *testing.T) {
			before := idsOf(formedComments(t, rig.database, []string{}))
			writer.drive(t, rig)
			added := formedComments(t, rig.database, before)
			if writer.pattern == "the Define side question" && len(added) != 0 {
				t.Errorf("the Define side question stored %+v, want no comment", added)
			}
			for _, comment := range added {
				want := model.SendKeyFormComment
				if comment.Ownerless || comment.Moved || strings.Contains(writer.pattern, "/messages") {
					want = model.SendKeyFormMessage
				}
				if comment.Form != want {
					t.Errorf("%s stored %+v, want the %s form", writer.name(), comment, want)
				}
				if !comment.Ownerless && !comment.Moved && !slices.Equal(comment.EventForm, []string{want}) {
					t.Errorf("%s stored %+v, want one creating event that names the %s form", writer.name(), comment, want)
				}
			}
		})
	}
	comments := "/api/v1/issues/" + rig.issue + "/comments"
	for _, reply := range []struct{ name, root, want string }{
		{"in a moved thread", rig.movedPost(t, storetest.ShapeIssueMessage), model.SendKeyFormMessage},
		{"in a thread a message route began", rig.untargetedMessage(t), model.SendKeyFormComment},
	} {
		t.Run("a comment route's reply "+reply.name, func(t *testing.T) {
			before := idsOf(formedComments(t, rig.database, []string{}))
			written := decodeBody[model.Comment](t, rig.answered(t, "the reply", rig.alice(t, http.MethodPost, comments,
				map[string]any{"body": inventoryBody("A reply " + reply.name), "reply_to": reply.root})))
			added := formedComments(t, rig.database, before)
			if len(added) != 1 || added[0].Form != reply.want || !slices.Equal(added[0].EventForm, []string{reply.want}) {
				t.Errorf("the reply stored %+v, want one comment and one creating event of the %s form", added, reply.want)
			}
			read := decodeBody[struct {
				Comment model.Comment `json:"comment"`
			}](t, rig.answered(t, "the reply's read", rig.alice(t, http.MethodGet, "/api/v1/comments/"+written.ID, nil))).Comment
			for what, comment := range map[string]model.Comment{"the write's answer": written, "the read": read} {
				if comment.SendKeyForm == nil || *comment.SendKeyForm != reply.want {
					t.Errorf("%s names form %v, want %s", what, comment.SendKeyForm, reply.want)
				}
			}
		})
	}
	t.Run("the comment form on a comment with no owner", func(t *testing.T) {
		_, err := rig.database.Pool.Exec(context.Background(), `
			insert into comments (author, body, direct_session_id, send_key_form)
			values ('{"kind":"user","id":"alice"}', 'A direct post.', 's-alpha', 'comment')`)
		var refused *pgconn.PgError
		if !errors.As(err, &refused) || refused.ConstraintName != "comments_send_key_form_check" {
			t.Errorf("a direct post that names the comment form answers %v, want comments_send_key_form_check to refuse it", err)
		}
	})
}

// sendKeyFormMigration adds comments.send_key_form.
const sendKeyFormMigration = 20261227165958

// TestTheMigrationGivesNoFormToAnEarlierComment: a comment written before the migration that adds
// comments.send_key_form has no form after it, and its row is not rewritten, while the base's
// insert after it, which names no form, takes the comment form.
func TestTheMigrationGivesNoFormToAnEarlierComment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openMovedPostsBase(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('FORM', 'Key forms', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('FORM-1', 'FORM', 1, 'An issue', '{"kind":"user","id":"alice"}', 'U0001')`); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	comment := func(what string) string {
		id := uuid.NewString()
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, issue_key, author, body) values ($1, 'FORM-1', '{"kind":"user","id":"alice"}', $2)`, id, what); err != nil {
			t.Fatalf("write %s: %v", what, err)
		}
		return id
	}
	rowVersion := func(id string) string {
		var version string
		if err := database.Pool.QueryRow(ctx, `select xmin::text || ' ' || ctid::text from comments where id = $1`, id).Scan(&version); err != nil {
			t.Fatalf("read the row version of %s: %v", id, err)
		}
		return version
	}
	earlier := comment("a comment before the migration")
	before := rowVersion(earlier)
	if err := database.MigrateThrough(ctx, sendKeyFormMigration); err != nil {
		t.Fatalf("migrate through %d: %v", sendKeyFormMigration, err)
	}
	later := comment("a comment after the migration")
	if after := rowVersion(earlier); after != before {
		t.Errorf("the migration rewrote the earlier comment: row version %s, want %s", after, before)
	}
	for id, want := range map[string]string{earlier: "none", later: model.SendKeyFormComment} {
		var form string
		if err := database.Pool.QueryRow(ctx, `select coalesce(send_key_form, 'none') from comments where id = $1`, id).Scan(&form); err != nil {
			t.Fatalf("read the form of %s: %v", id, err)
		}
		if form != want {
			t.Errorf("comment %s has form %s, want %s", id, form, want)
		}
	}
}
