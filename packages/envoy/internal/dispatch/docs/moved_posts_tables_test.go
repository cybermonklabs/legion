//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/tablecopytest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
		steps := tablecopytest.Of(t, database.Pool, name, func() tablecopytest.Job { return database.NewTableCopyJob(name, copied, log, clock.Real(), 0) })
		if err := steps.Run(t.Context()); err != nil {
			t.Fatalf("the job of %s: %v", name, err)
		}
		read("the comparison of "+name, []string{"true"}, `select (compared_at is not null)::text from table_copies where copy = $1`, name)
		read("what stands open in "+name, nil, `select concat_ws(' ', kind, id, why, detail) from table_copy_open where copy = $1`, name)
	}
	links("after the jobs")
	for id, want := range map[string][]string{
		edited:  {"1 - here 1 The first wording.", "2 - here 2 The second wording.", "3 1 item 0"},
		deleted: {"1 - here 1 Words that somebody deleted.", "2 1 item 0"},
		reply:   {"1 1 item 0"},
		direct:  {"1 1 item 0"},
		unread:  {"1 - here 1 Words before these.", "2 1 item 0"},
	} {
		read("the editions of "+strings.TrimLeft(id, "0-"), want, editions, id)
	}
}

// TestTheNewTablesFollowEveryMovedMessage: each shape of a message becomes a comment and stands as it is, is edited, or is
// deleted. At each of these points the rows that the triggers wrote, the ones that the jobs write over them, and the ones
// that the jobs write into empty tables are equal to the old tables. A job changes no row of the triggers, except that it
// leaves the lists of parts of a deleted comment empty: its parts have no text any more.
func TestTheNewTablesFollowEveryMovedMessage(t *testing.T) {
	t.Parallel()
	ctx, database := t.Context(), openMovedPostsBase(t)
	var standing, edited, deleted, editedThenDeleted []string
	for round, group := range []*[]string{&standing, &edited, &deleted, &editedThenDeleted} {
		for _, ids := range storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
			IssueKey: movedIssue, Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
		}) {
			*group = append(*group, ids...)
		}
		stale, unread := movedID(10+round), movedID(20+round)
		correct := func(id, words string) {
			movedExec(t, database.Pool, `
				insert into post_body_history (message_id, body, edited_by, edited_at) select id, body, author, now() from messages where id = $1`, id)
			movedExec(t, database.Pool, `update messages set body = $2, edited_at = now() where id = $1`, id, words)
		}
		writeIndexedBaseMessage(t, database, stale, "The words that were indexed.\n\nA part that stays.")
		correct(stale, "Words that nothing indexed.\n\nA part that stays.")
		writeBaseMessage(t, database, unread, "The first words, which nothing indexed.")
		correct(unread, "Words that nothing indexed.")
		*group = append(*group, stale, unread)
	}
	movedExec(t, database.Pool, `update search_upkeep_state set marking = true, activated_at = now() where id`)
	migrateMovedPosts(t, database)

	service, log := blockIndexProcess(t, database, ""), slog.New(slog.DiscardHandler)
	rows := func(query string) []string {
		t.Helper()
		found, err := database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		read, err := pgx.CollectRows(found, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return read
	}
	compare := func(when string) {
		t.Helper()
		movedExec(t, database.Pool, `update table_copies set compared_at = null`)
		for name, copied := range map[string]store.TableCopier{refs.TextLinksCopy: refs.NewTextLinks(log), refs.TextEditionsCopy: &refs.TextEditions{}} {
			steps := tablecopytest.Of(t, database.Pool, name, func() tablecopytest.Job {
				return database.NewTableCopyJob(name, copied, log, clock.Real(), time.Nanosecond)
			})
			if err := steps.Run(ctx); err != nil {
				t.Fatalf("%s: the job of %s: %v", when, name, err)
			}
		}
		if open := rows(`select concat_ws(' ', copy, kind, id, why, detail) from table_copy_open order by 1`); len(open) > 0 {
			t.Errorf("%s, these stand open: %q", when, open)
		}
		if unequal := rows(`select copy from table_copies where copy in ('text_links', 'text_editions') and compared_at is null`); len(unequal) > 0 {
			t.Errorf("%s, the comparison of %v is not clean", when, unequal)
		}
		if missing := rows(`
			select c.id::text from comments c where c.moved and not exists (select from text_editions e where e.comment_id = c.id and e.words_in = 'item')`); len(missing) > 0 {
			t.Errorf("%s, %d comments have no present edition: %v", when, len(missing), missing)
		}
	}
	const editions = `
		select concat_ws(' ', e.comment_id, e.place, e.number, e.at, e.words_in, e.text_sha256, e.correction_id,
			case when c.deleted_at is null then concat_ws(' ', e.part_ids, e.part_made, e.part_changed, e.part_from, e.part_to) end)
		from text_editions e join comments c on c.id = e.comment_id order by e.comment_id, e.place`
	settle := func(when string) {
		t.Helper()
		if _, err := DrainCopiedBlockTexts(ctx, database.Pool); err != nil {
			t.Fatalf("drain the block texts that the copy queued: %v", err)
		}
		for range 20 {
			if reconcileRefsForms(t, service); len(rows(`select id::text from refs_forms_owed where kind = 'comment'`)) == 0 {
				break
			}
		}
		compare(when)
		before := rows(editions)
		const fillAgain = `update table_copies set place = '{}', copied_at = null where copy in ('text_links', 'text_editions')`
		movedExec(t, database.Pool, fillAgain)
		compare(when + " and a second fill")
		for index, row := range rows(editions) {
			if index >= len(before) || row != before[index] {
				t.Errorf("%s, a second fill writes\n\t%s\nwhere the table had\n\t%s", when, row, before[min(index, len(before)-1)])
				break
			}
		}
		movedExec(t, database.Pool, `truncate text_links, text_editions`)
		movedExec(t, database.Pool, fillAgain)
		compare(when + " and a fill of empty tables")
	}
	save := func(ids []string, write func(tx pgx.Tx, id, body string, at time.Time) error) {
		t.Helper()
		for _, id := range ids {
			inMovedTransaction(t, database, func(ctx context.Context, tx pgx.Tx) error {
				at := time.Now().Truncate(time.Microsecond)
				var body string
				err := tx.QueryRow(ctx, `
					insert into post_body_history (comment_id, body, edited_by, edited_at)
					select id, body, '{"kind":"user","id":"alice"}', $2 from comments where id = $1 and deleted_at is null returning body`, id, at).Scan(&body)
				if errors.Is(err, pgx.ErrNoRows) {
					return nil
				}
				if err != nil {
					return err
				}
				return write(tx, id, body, at)
			})
		}
	}
	reword := func(change func(body string) string) func(pgx.Tx, string, string, time.Time) error {
		return func(tx pgx.Tx, id, body string, at time.Time) error {
			body = change(body)
			if _, err := tx.Exec(ctx, `update comments set body = $2, edited_at = $3 where id = $1`, id, body, at); err != nil {
				return err
			}
			_, err := refs.IndexItem(ctx, tx, refs.ItemComment, id, body, testOrigins, at, text.ExtractAt(body, testOrigins), nil)
			return err
		}
	}
	remove := func(tx pgx.Tx, id, _ string, _ time.Time) error { return deleteMovedComment(ctx, tx, id) }

	settle("after the copy")
	save(append(slices.Clone(edited), editedThenDeleted...), reword(func(body string) string { return body + "\n\nAn added part." }))
	save(deleted, remove)
	settle("after an edit or a delete")
	save(edited, reword(func(body string) string { return "Now " + strings.Replace(body, "added", "added and changed", 1) }))
	save(editedThenDeleted, remove)
	settle("after a second edit or a delete")
}
