package refstest

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// EmptyOldPartTables empties the tables that held the parts and the earlier words of comments and questions before
// text_editions did, so that a read after it fails where it still asks one of them. Where q is a transaction, the
// triggers that wait for its commit run first, since they fill text_editions. A truncate runs no trigger of a row, so
// text_editions keeps its rows.
func EmptyOldPartTables(t testing.TB, q execer) {
	t.Helper()
	run(t, q, "empty the old tables of the parts",
		runTriggers,
		`alter table post_body_history disable trigger text_editions_follow_once`,
		`delete from post_body_history`,
		`alter table post_body_history enable always trigger text_editions_follow_once`,
		`truncate comment_blocks, comment_block_state, comment_block_texts, ask_blocks, ask_block_state, ask_block_texts`,
		waitForCommit)
}

// FollowNow runs the triggers that fill text_editions at a commit, for a test that reads what its open transaction wrote.
func FollowNow(t testing.TB, q execer) {
	t.Helper()
	run(t, q, "fill text_editions before the commit", runTriggers, waitForCommit)
}

const (
	runTriggers   = `set constraints all immediate`
	waitForCommit = `set constraints all deferred`
)

// SeedEditions gives text_editions what a fixture wrote into comment_blocks and ask_blocks by hand, which no trigger
// follows: the present edition of each item whose parts differ from those there, and a lost first edition with the parts
// that the item holds no more and no edition had. A part of a comment has its words where the body holds its excerpt, and
// the parts of a question have theirs where the question has words for each of them.
// It is one query, so one transaction, in which no trigger writes those editions back to the old tables.
func SeedEditions(t testing.TB, q execer) {
	t.Helper()
	statements := []string{runTriggers, `select set_config('dispatch.copy_mirrors', 'on', true)`}
	statements = append(statements, seedEditions(`comment`, `text_edition_sum(item.body)`, `, part_from, part_to`,
		`, array_agg(null::integer), array_agg(null::integer)`, `,
			coalesce(array_agg(case when strpos(item.body, b.excerpt) > 0 then strpos(item.body, b.excerpt) - 1 end order by b.position) filter (where b.position is not null), '{}'),
			coalesce(array_agg(case when strpos(item.body, b.excerpt) > 0 then strpos(item.body, b.excerpt) - 1 + length(b.excerpt) end order by b.position) filter (where b.position is not null), '{}')`)...)
	statements = append(statements, seedEditions(`ask`, `text_edition_sum(array_to_string(text_edition_ask_sums(text_edition_ask_words(item.question, item.options, item.answer),
			array_agg(b.type order by b.position) filter (where b.position is not null), item.answer ->> 'user'), E'\n', 'a part without words'))`, ``, ``, ``)...)
	statements = append(statements, `select set_config('dispatch.copy_mirrors', '', true)`, waitForCommit)
	run(t, q, "give the fixture's comments and questions their editions", strings.Join(statements, ";"))
}

func seedEditions(kind, sum, placeColumns, noPlaces, places string) []string {
	const columns = `, place, number, at, words_in, part_ids, part_types, part_made, part_changed`
	item, blocks := kind+`_id`, kind+`_blocks`
	lost := `b.position is null and not exists (select from text_editions e where e.` + item + ` = b.` + item + ` and b.block_id = any(e.part_ids))`
	return []string{`
		delete from text_editions e where e.words_in = 'item' and exists (select from ` + blocks + ` b where b.` + item + ` = e.` + item + `)
			and e.part_ids is distinct from (select coalesce(array_agg(b.block_id order by b.position) filter (where b.position is not null), '{}')
				from ` + blocks + ` b where b.` + item + ` = e.` + item + `)`, `
		update text_editions e set place = e.place + 1, number = e.number + 1
			where e.` + item + ` in (select b.` + item + ` from ` + blocks + ` b where ` + lost + `)`, `
		insert into text_editions (` + item + columns + placeColumns + `)
			select b.` + item + `, 1, 1, min(b.changed_at), 'lost', array_agg(b.block_id order by b.block_id), array_agg(b.type order by b.block_id),
				array_agg(1), array_agg(1)` + noPlaces + `
			from ` + blocks + ` b where ` + lost + ` group by b.` + item, `
		insert into text_editions (` + item + columns + `, text_sha256, next_part` + placeColumns + `)
			select item.id, earlier.place + 1, greatest(max(b.changed_revision), earlier.number + 1), coalesce(max(greatest(b.changed_at, b.removed_at)), now()), 'item',
				coalesce(array_agg(b.block_id order by b.position) filter (where b.position is not null), '{}'),
				coalesce(array_agg(b.type order by b.position) filter (where b.position is not null), '{}'),
				coalesce(array_agg(b.changed_revision order by b.position) filter (where b.position is not null), '{}'),
				coalesce(array_agg(b.changed_revision order by b.position) filter (where b.position is not null), '{}'), ` + sum + `, count(*) + 1` + places + `
			from ` + blocks + ` b join ` + kind + `s item on item.id = b.` + item + `
			cross join lateral (select coalesce(max(e.place), 0) as place, coalesce(max(e.number), 0) as number from text_editions e where e.` + item + ` = item.id) earlier
			where not exists (select from text_editions e where e.` + item + ` = item.id and e.words_in = 'item')
			group by item.id, earlier.place, earlier.number`}
}

func run(t testing.TB, q execer, what string, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := q.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %s: %v", what, statement, err)
		}
	}
}

// EditionsToSearch gives text_editions rows to search: the check of indexes cannot make up one that holds the conditions of
// that table.
const EditionsToSearch = `
	insert into projects (key, name, default_assignee) values ('EDS', 'Editions', 'alice');
	insert into issues (key, project_key, number, title, created_by, rank) select 'EDS-' || n, 'EDS', n, 'Editions ' || n, '{"kind":"user","id":"alice"}', 'U' || n || 'U' from generate_series(1, 120) n;
	with said as (insert into comments (issue_key, author, body) select 'EDS-' || n % 120 + 1, '{"kind":"user","id":"alice"}', 'Word ' || n || '.' from generate_series(1, 500) n returning id, body)
	insert into text_editions (comment_id, place, number, at, words_in, part_ids, part_types, part_made, part_changed, part_from, part_to, text_sha256, next_part)
		select id, 1, 1, now(), 'item', '{b1}', '{p}', '{1}', '{1}', '{0}', array[length(body)], text_edition_sum(body), 2 from said;
	with asked as (insert into asks (issue_key, author, question) select 'EDS-' || n % 120 + 1, '{"kind":"user","id":"alice"}', 'Word ' || n || '?' from generate_series(1, 500) n returning id, question, options, answer)
	insert into text_editions (ask_id, place, number, at, words_in, part_ids, part_types, part_made, part_changed, text_sha256, next_part)
		select id, 1, 1, now(), 'item', '{b1}', '{question}', '{1}', '{1}', text_edition_sum(array_to_string(
			text_edition_ask_sums(text_edition_ask_words(question, options, answer), '{question}', null), E'\n', 'a part without words')), 2 from asked`
