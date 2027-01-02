package graphstore

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCommentPartiesSQLMatchesThreadParties: access.CommentPartiesSQL reads each post of a
// conversation of no issue and no document between the parties ThreadParties gives its root row:
// the root's author as AuthorOf names it (a person by their canonical login, a session by its id, a
// personal token's owner by theirs) and the session that owns the root. A root by a person, a root by
// a person whose login is written in mixed case with spaces around it, a root by a session and a root
// by a personal token's owner are read so, and so is a reply in the first and in the third, whose own
// author is someone else. SQL that read the reply's author rather than its root's fails each reply's
// row.
func TestCommentPartiesSQLMatchesThreadParties(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	type post struct {
		what, id, author, session string
		replyTo                   *string
	}
	byPerson, byMixedCase, bySession, byOwner := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	posts := []post{
		{what: "a root a person wrote", id: byPerson, author: `{"kind":"user","id":"alice@example.com"}`, session: "s-one"},
		{what: "a session's reply to the person's root", id: uuid.NewString(), author: `{"kind":"session","id":"s-two"}`, session: "s-one", replyTo: &byPerson},
		{what: "a root a person wrote under a mixed-case login", id: byMixedCase, author: `{"kind":"user","id":"  Erin@Example.COM "}`, session: "s-six"},
		{what: "a root a session wrote", id: bySession, author: `{"kind":"session","id":"s-three"}`, session: "s-four"},
		{what: "a person's reply to the session's root", id: uuid.NewString(), author: `{"kind":"user","id":"bob@other.example"}`, session: "s-four", replyTo: &bySession},
		{what: "a root a personal token's owner wrote", id: byOwner, author: `{"kind":"session","owner":" Carol@Example.com"}`, session: "s-five"},
	}
	roots := map[string]post{}
	for _, row := range posts {
		if _, err := database.Pool.Exec(ctx, `
			insert into comments (id, direct_session_id, reply_to, author, body)
			values ($1, $2, $3, $4::jsonb, 'A post of a conversation of no issue.')`,
			row.id, row.session, row.replyTo, row.author); err != nil {
			t.Fatalf("write %s: %v", row.what, err)
		}
		if row.replyTo == nil {
			roots[row.id] = row
		}
	}
	for _, row := range posts {
		root := row
		if row.replyTo != nil {
			root = roots[*row.replyTo]
		}
		var author model.Actor
		if err := json.Unmarshal([]byte(root.author), &author); err != nil {
			t.Fatalf("decode the author of %s's root: %v", row.what, err)
		}
		want := ThreadParties(author, new(PartySession(root.session)))
		var got []string
		if err := database.Pool.QueryRow(ctx, `select `+access.CommentPartiesSQL("$1::uuid"), row.id).Scan(&got); err != nil {
			t.Fatalf("read the parties of %s: %v", row.what, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("CommentPartiesSQL of %s = %q, want ThreadParties' %q", row.what, got, want)
		}
	}
}

// TestAPostNamesItsWritersSessionWhileAProjectIsBeingMadePrivate: an agent that writes as its person stands among the parties of
// what it wrote from the start of a project's preparation, before the project is private, and no longer once the preparation is
// cancelled.
func TestAPostNamesItsWritersSessionWhileAProjectIsBeingMadePrivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	post, writer := uuid.NewString(), PartySession("s-writer")
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, direct_session_id, author, body)
		values ($1, 's-one', '{"kind":"user","id":"alice@example.com","act":{"session":"s-writer"}}', 'Written for its person.')`, post); err != nil {
		t.Fatalf("write the post: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SOON', 'Soon', 'olga@example.com')`); err != nil {
		t.Fatalf("make the project: %v", err)
	}
	for revision, step := range []struct {
		state string
		names bool
	}{{"", false}, {"preparing", true}, {"cancelled", false}} {
		if step.state != "" {
			if _, err := database.Pool.Exec(ctx, `
				insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at) values ('SOON', $1, $2, 'olga@example.com', now())`,
				revision, step.state); err != nil {
				t.Fatalf("write the preparation's state %s: %v", step.state, err)
			}
		}
		var got []string
		if err := database.Pool.QueryRow(ctx, `select `+access.CommentPartiesSQL("$1::uuid"), post).Scan(&got); err != nil {
			t.Fatalf("read the parties of the post: %v", err)
		}
		if slices.Contains(got, writer) != step.names {
			t.Errorf("with the preparation %q, the post's parties are %q, want %s among them: %t", step.state, got, writer, step.names)
		}
	}
}
