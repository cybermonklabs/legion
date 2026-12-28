package textversions

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const fileSession = "session-0123456789abcdef"

func storeConversationFile(t *testing.T, database *store.Store) string {
	t.Helper()
	var file string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text`, fileSession).Scan(&file); err != nil {
		t.Fatalf("store a file of the conversation of %s: %v", fileSession, err)
	}
	return file
}

// A post on a file an agent's conversation holds, written before such a post was refused, names
// no project, since the file is in none, and so do its edit, the answer to an ask and a reply to a
// comment. The present search lists it to the parties of the conversation's session, and the
// search at a past time reads its keyword versions under the same rule, so the fill writes them
// with no project, as a version of the file's post, and goes on to the events after it: a normal
// ask written after it has its versions too.
func TestAFillWritesThePostsOfAConversationsFileAndGoesOn(t *testing.T) {
	t.Parallel()
	posts := map[string]struct{ text, write, whole string }{
		kindAsk: {"Which photo goes on the cover?", `
			with asked as (
				insert into asks (artifact_id, author, question)
				select a.id, jsonb_build_object('kind', 'session', 'id', a.session_id), $2
				from artifacts a where a.id = $1::uuid
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'ask.opened', author, to_jsonb(asked), true, now() from asked
			returning payload->>'id', id`, `select question || ' ' || ask_search_suffix(options, answer) from asks where id = $1::uuid`},
		kindComment: {"The second photo is sharper.", `
			with commented as (
				insert into comments (artifact_id, author, body)
				values ($1::uuid, '{"kind":"user","id":"alice"}', $2)
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'comment.created', author, to_jsonb(commented), true, now() from commented
			returning payload->>'id', id`, `select body from comments where id = $1::uuid`},
	}
	for _, row := range []struct {
		name, kind, change, text string
	}{
		{name: "an ask on the file", kind: kindAsk},
		{"the edit of an ask on the file", kindAsk, `
			with edited as (
				update asks set question = $2, edited_at = now() where id = $1::uuid
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 2, 'ask.edited', author, to_jsonb(edited), true, now() from edited
			returning payload->>'id', id`, "Which photo goes on the back cover?"},
		{"the answer to an ask on the file", kindAsk, `
			with answered as (
				update asks set state = 'answered', answer = jsonb_build_object('text', $2::text, 'user', 'alice', 'at', now())
				where id = $1::uuid
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 2, 'ask.answered', '{"kind":"user","id":"alice"}', to_jsonb(answered), true, now() from answered
			returning payload->>'id', id`, "The second, it is sharper."},
		{name: "a comment on the file", kind: kindComment},
		{"the edit of a comment on the file", kindComment, `
			with edited as (
				update comments set body = $2, edited_at = now() where id = $1::uuid
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 2, 'comment.edited', author, to_jsonb(edited), true, now() from edited
			returning payload->>'id', id`, "The second photo is sharper and brighter."},
		{"a reply to a comment on the file", kindComment, `
			with replied as (
				insert into comments (artifact_id, author, body, reply_to)
				select artifact_id, '{"kind":"user","id":"bob"}', $2, id from comments where id = $1::uuid
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 2, 'comment.answered', author, to_jsonb(replied), true, now() from replied
			returning payload->>'id', id`, "Agreed: the second goes on the cover."},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedProject(t, database)
			broker := events.NewBroker()
			before := textversionstest.WriteIssue(t, database, broker, 1)
			written := posts[row.kind]
			var post string
			var event int64
			if err := database.Pool.QueryRow(t.Context(), written.write, storeConversationFile(t, database), written.text).Scan(&post, &event); err != nil {
				t.Fatalf("store the %s on the file and its event: %v", row.kind, err)
			}
			text, own := written.text, textversionstest.OneEach(event)
			if row.change != "" {
				if err := database.Pool.QueryRow(t.Context(), row.change, post, row.text).Scan(&post, &event); err != nil {
					t.Fatalf("store %s and its event: %v", row.name, err)
				}
				text, own = row.text, append(own, textversionstest.OneEach(event)...)
			}
			after := textversionstest.WriteIssue(t, database, broker, 2)

			if err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
				t.Fatalf("the fill answered %v; want the version of %s and the versions of every event after it written", err, row.name)
			}
			textversionstest.RequireOnlyRowsOf(t, database, slices.Concat(before, own, after))
			var issueKey *string
			var project, body string
			if err := database.Pool.QueryRow(t.Context(), `
				select issue_key, project_key, body from search_text_versions where kind = $1 and id = $2 and event_id = $3`,
				row.kind, post, event).Scan(&issueKey, &project, &body); err != nil {
				t.Fatalf("read the version of %s: %v", row.name, err)
			}
			var whole string
			if err := database.Pool.QueryRow(t.Context(), written.whole, post).Scan(&whole); err != nil || !strings.Contains(whole, text) {
				t.Fatalf("read the whole text of %s, as its own row holds it: %q (%v); want one that holds %q", row.name, whole, err, text)
			}
			if issueKey != nil || project != "" || body != whole {
				t.Fatalf("the version of %s names issue %v and project %q with body %q; want no issue, no project and the body %q",
					row.name, issueKey, project, body, whole)
			}
			normal := textversionstest.Project + "-2"
			var asks int
			if err := database.Pool.QueryRow(t.Context(), `
				select count(*) from search_text_versions where kind = 'ask' and issue_key = $1`, normal).Scan(&asks); err != nil {
				t.Fatalf("count the versions of the ask of %s: %v", normal, err)
			}
			if asks != 3 {
				t.Fatalf("the ask of %s, written after %s, has %d versions; want its 3", normal, row.name, asks)
			}
			if got := readCursorRow(t, database).eventID; got != after[len(after)-1].ID {
				t.Fatalf("the cursor is at event %d; want %d, the last event", got, after[len(after)-1].ID)
			}
		})
	}
}

// A fill of a later rules version reads again the deletion of a comment on a file of an agent's
// conversation, which the rules of version 1 passed over, and writes its version with no project.
func TestAReReadWritesTheDeletionOfAConversationsFileComment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	textversionstest.WriteIssue(t, database, broker, 1)
	var comment string
	if err := database.Pool.QueryRow(ctx, `
		with commented as (
			insert into comments (artifact_id, author, body)
			values ($1::uuid, '{"kind":"user","id":"alice"}', 'The second photo is sharper.')
			returning *
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
		select artifact_id, 1, 'comment.created', author, to_jsonb(commented), true, now() from commented
		returning payload->>'id'`, storeConversationFile(t, database)).Scan(&comment); err != nil {
		t.Fatalf("store a comment on the file and its event: %v", err)
	}
	var deleted int64
	if err := database.Pool.QueryRow(ctx, `
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
		select artifact_id, 2, 'comment.deleted', author, jsonb_build_object('id', id), true, now()
		from comments where id = $1::uuid
		returning id`, comment).Scan(&deleted); err != nil {
		t.Fatalf("store the comment's deletion: %v", err)
	}
	textversionstest.WriteIssue(t, database, broker, 2)

	older := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	older.rules = &rulesVersion1
	if err := older.toHorizon(ctx); err != nil {
		t.Fatalf("a fill of rules version 1 answered %v; want the comment's creation written", err)
	}
	if rows := textversionstest.RowsOf(t, database, deleted); rows != 0 {
		t.Fatalf("a fill of rules version 1 wrote %d rows of the deletion, so the check of the re-read cannot fail", rows)
	}
	if err := testFiller(database, events.NewHorizon(database.Pool), io.Discard).toHorizon(ctx); err != nil {
		t.Fatalf("a fill of this build after rules version 1's answered %v; want the comment's deletion read again and written", err)
	}
	if got := readCursorRow(t, database).rules; got != RulesVersion {
		t.Fatalf("the cursor row holds rules version %d, want %d", got, RulesVersion)
	}
	var issueKey *string
	var project, body string
	if err := database.Pool.QueryRow(ctx, `
		select issue_key, project_key, body from search_text_versions where kind = 'comment' and id = $1 and event_id = $2`,
		comment, deleted).Scan(&issueKey, &project, &body); err != nil {
		t.Fatalf("read the version of the comment's deletion: %v", err)
	}
	if issueKey != nil || project != "" || body != "" {
		t.Fatalf("the version of the comment's deletion names issue %v and project %q with body %q; want no issue, no project and the empty body", issueKey, project, body)
	}
}

// The fill stops at an event whose version would name no project, unless it is the version of an
// ask or a comment of no issue on a file of an agent's conversation: the rules name it an event
// whose payload they cannot read. So an ask's event that names neither a project nor such a file
// stops it, since the rules cannot tell whose its text is; so does an event on such a file that
// names an issue, an issue's own or a comment's, since an issue is always in a project.
func TestAFillStopsAtAnEventWhoseTextHasNoProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, eventType, write string
		onFile                 bool
	}{
		{"an ask's event that names no owner", "ask.opened", `
			insert into events (seq, type, actor, payload, notify, published_at)
			values (1, 'ask.opened', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('id', gen_random_uuid(), 'question', 'Which photo goes on the cover?'), true, now())
			returning id`, false},
		{"an issue's event on a conversation's file", "issue.created", `
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			values ($1::uuid, 1, 'issue.created', '{"kind":"user","id":"alice"}',
			        jsonb_build_object('key', 'ACME-9', 'title', 'Choose the cover photo'), true, now())
			returning id`, true},
		{"a comment on a conversation's file whose event names an issue", "comment.created", `
			with commented as (
				insert into comments (artifact_id, author, body)
				values ($1::uuid, '{"kind":"user","id":"alice"}', 'The second photo is sharper.')
				returning *
			)
			insert into events (artifact_id, seq, type, actor, payload, notify, published_at)
			select artifact_id, 1, 'comment.created', author, to_jsonb(commented) || '{"issue_key":"ACME-9"}', true, now()
			from commented
			returning id`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedProject(t, database)
			broker := events.NewBroker()
			before := textversionstest.WriteIssue(t, database, broker, 1)
			var args []any
			if row.onFile {
				args = append(args, storeConversationFile(t, database))
			}
			var unreadable int64
			if err := database.Pool.QueryRow(t.Context(), row.write, args...).Scan(&unreadable); err != nil {
				t.Fatalf("store %s: %v", row.name, err)
			}
			after := textversionstest.WriteIssue(t, database, broker, 2)

			err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm)
			named := fmt.Sprintf("event %d (%s)", unreadable, row.eventType)
			if !errors.Is(err, errUnreadablePayload) || !strings.Contains(err.Error(), named) || !strings.Contains(err.Error(), "the event names no project") {
				t.Fatalf("the fill answered %v; want the rules' unreadable payload, naming %s and saying the event names no project", err, named)
			}
			textversionstest.RequireOnlyRowsOf(t, database, before)
			if got := readCursorRow(t, database).eventID; got != before[len(before)-1].ID {
				t.Fatalf("the cursor is at event %d; want %d, the event before the unreadable one", got, before[len(before)-1].ID)
			}
			if rows := textversionstest.RowsOf(t, database, after[0].ID); rows != 0 {
				t.Fatalf("an event after the unreadable one has %d rows", rows)
			}
		})
	}
}
