//go:build testhooks

package docs

import (
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheCopyOfTheMessagesFillsTheNewTables: the base wrote the messages, and the release pass makes their comments
// under the triggers of text_links and text_editions. Each comment then has the links and the wordings of its message in
// the new tables, and the jobs find both places equal.
func TestTheCopyOfTheMessagesFillsTheNewTables(t *testing.T) {
	t.Parallel()
	database := openMovedPostsBase(t)
	storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: movedIssue, Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	edited, deleted, reply, direct, unread := movedID(1), movedID(2), movedID(3), movedID(4), movedID(5)
	link := func(id, block, kind, target string) {
		movedExec(t, database.Pool, `insert into refs (from_kind, from_id, to_kind, to_id) values ('message', $1, $2, $3)`, id, kind, target)
		if block != "" {
			movedExec(t, database.Pool, `
				insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id) values ($1::uuid, $2, 'message/' || $1::uuid || '#' || $2, $3, $4)`, id, block, kind, target)
		}
	}
	correct := func(id, words, at string) {
		movedExec(t, database.Pool, `
			insert into post_body_history (message_id, body, edited_by, edited_at) values ($1, $2, '{"kind":"user","id":"alice"}', $3::timestamptz)`, id, words, at)
	}
	writeIndexedBaseMessage(t, database, edited, "Cites dispatch://MOVED-1.\n\nA second part.")
	link(edited, "b1", "issue", movedIssue)
	link(edited, "", "person", "alice")
	correct(edited, "The second wording.", "2026-12-01T10:00:02Z")
	correct(edited, "The first wording.", "2026-12-01T10:00:01Z")
	movedExec(t, database.Pool, `update messages set edited_at = '2026-12-01T10:00:02Z', created_at = '2026-12-01T10:00:00Z' where id = $1`, edited)
	writeIndexedBaseMessage(t, database, deleted, "Words that somebody deleted.")
	correct(deleted, "Words that somebody deleted.", "2026-12-01T11:00:00Z")
	movedExec(t, database.Pool, `update messages set body = '', deleted_at = '2026-12-01T11:00:00Z', deleted_by = '{"kind":"user","id":"alice"}' where id = $1`, deleted)
	indexBaseMessage(t, database, deleted, true)
	movedExec(t, database.Pool, `update message_blocks set excerpt = '' where message_id = $1`, deleted)
	writeIndexedBaseMessage(t, database, reply, "A reply that cites dispatch://MOVED-1.")
	movedExec(t, database.Pool, `update messages set in_reply_to = $2 where id = $1`, reply, edited)
	link(reply, "b1", "issue", movedIssue)
	movedExec(t, database.Pool, `insert into messages (id, target, author, body) values ($1, 'session:s-moved-one', '{"kind":"user","id":"alice"}', 'A direct message.')`, direct)
	writeBaseMessage(t, database, unread, "Words that nothing indexed.")
	correct(unread, "Words before these.", "2026-12-01T12:00:00Z")
	movedExec(t, database.Pool, `update messages set edited_at = '2026-12-01T12:00:00Z', created_at = '2026-12-01T11:59:00Z' where id = $1`, unread)

	movedExec(t, database.Pool, `update search_upkeep_state set marking = true, activated_at = now() where id`)
	migrateMovedPosts(t, database)
	read := func(what string, want []string, query string, args ...any) {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), query, args...)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q (%v), want %q", what, got, err, want)
		}
	}
	links := func(when string) {
		t.Helper()
		read("the links "+when, []string{"comment " + edited + " - person alice", "comment " + edited + " b1 issue MOVED-1", "comment " + reply + " b1 issue MOVED-1"},
			`select concat_ws(' ', from_kind, from_id, coalesce(nullif(block_id, ''), '-'), to_kind, to_id) collate "C" from text_links where from_id = any($1::uuid[]) order by 1`, []string{edited, deleted, reply, direct, unread})
	}
	links("that the triggers copied")
	if _, err := DrainCopiedBlockTexts(t.Context(), database.Pool); err != nil {
		t.Fatalf("drain the block texts that the copy queued: %v", err)
	}
	editions := `
		select trim(concat_ws(' ', e.place, coalesce(e.number::text, '-'), e.words_in,
			(select count(*) from post_body_history h where h.comment_id = e.comment_id and (h.edited_at, h.id) <= (c.edited_at, c.id)), e.words))
		from text_editions e left join post_body_history c on c.id = e.correction_id where e.comment_id = $1 order by e.place`
	for what, id := range map[string]string{"the direct message": direct, "the corrected message": unread} {
		read("the editions of "+what+", which nothing has indexed", nil, editions, id)
	}
	reconcileRefsForms(t, blockIndexProcess(t, database, ""))
	log := slog.New(slog.DiscardHandler)
	for name, copied := range map[string]store.TableCopier{refs.TextLinksCopy: refs.NewTextLinks(log), refs.TextEditionsCopy: &refs.TextEditions{}} {
		job := database.NewTableCopyJob(name, copied, log, clock.Real(), 0)
		for more := true; more; {
			var err error
			if more, err = job.Step(t.Context()); err != nil {
				t.Fatalf("the job of %s: %v", name, err)
			}
		}
		read("the comparison of "+name, []string{"true"}, `select (compared_at is not null)::text from table_copies where copy = $1`, name)
		read("what stands open in "+name, nil, `select concat_ws(' ', kind, id, why, detail) from table_copy_open where copy = $1`, name)
	}
	links("after the jobs")
	for id, want := range map[string][]string{
		edited:  {"1 - here 1 The first wording.", "2 - here 2 The second wording.", "3 1 item 0"},
		deleted: {"1 - here 1 Words that somebody deleted.", "2 1 item 0"},
		reply:   {"1 1 item 0"},
		direct:  {"1 0 item 0"},
		unread:  {"1 - lost 1", "2 1 item 0"},
	} {
		read("the editions of "+strings.TrimLeft(id, "0-"), want, editions, id)
	}
}
