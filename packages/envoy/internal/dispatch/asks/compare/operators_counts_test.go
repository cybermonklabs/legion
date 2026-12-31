package compare

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestTheOperatorsCountsAreRight(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", "docs", "site", "src", "content", "docs", "dispatch", "server", "ask-comparison.md"))
	if err != nil {
		t.Fatal(err)
	}
	queries := regexp.MustCompile("(?s)```sql\n(.*?)```").FindAllStringSubmatch(string(page), -1)
	if len(queries) != 2 {
		t.Fatalf("the page holds %d queries, want the count and the draw", len(queries))
	}
	w := newWorld(t)
	w.exec(`
		insert into ask_comparisons (id, created_at, project_key, issue_key, session, outcome, question, finished_at)
		select id::uuid, now() - ago::interval, 'DEMO', 'DEMO-41', session, 'refused', 'A question', now() - ago::interval + took::interval
		from (values
			('00000001-0000-4000-8000-000000000000', '5 hours', 'one', '5 seconds'),
			('00000002-0000-4000-8000-000000000000', '4 hours', 'one', '5 seconds'),
			('00000003-0000-4000-8000-000000000000', '3 hours', 'one', '5 seconds'),
			('00000004-0000-4000-8000-000000000000', '3 hours', 'late', '5 seconds'),
			('00000005-0000-4000-8000-000000000000', '15 days', 'one', '5 seconds'),
			('00000006-0000-4000-8000-000000000000', '2 hours', 'both', '5 seconds'),
			('00000007-0000-4000-8000-000000000000', '119 minutes 54 seconds', 'both', '12 seconds')
		) refusals (id, ago, session, took);
		insert into ask_comparisons (id, created_at, project_key, issue_key, session, outcome, refusal_id, refusal_unknown, finished_at)
		select gen_random_uuid(), now() - ago::interval, 'DEMO', 'DEMO-41', session, 'forced', refusal::uuid, unknown, now() - ago::interval
		from (values
			('00000001-0000-4000-8000-000000000000', '280 minutes', 'one', false),
			('00000001-0000-4000-8000-000000000000', '270 minutes', 'one', false),
			('00000002-0000-4000-8000-000000000000', '230 minutes', 'one', false),
			(null, '170 minutes', 'one', false),
			(null, '170 minutes', 'another', false),
			(null, '110 minutes', 'late', false),
			(null, '175 minutes', 'late', true),
			(null, '119 minutes 52 seconds', 'both', false),
			('00000007-0000-4000-8000-000000000000', '119 minutes 40 seconds', 'both', false)
		) forces (refusal, ago, session, unknown);
		insert into ask_comparisons (id, created_at, project_key, issue_key, session, outcome, reason, finished_at)
		select gen_random_uuid(), now(), 'DEMO', 'DEMO-41', 'one', 'not_made', reason, now()
		from unnest(array['time', 'unread', 'search', 'model', 'start', 'private', 'off', 'off']) reason;
		insert into ask_comparisons (id, created_at, project_key, issue_key, session) values (gen_random_uuid(), now(), 'DEMO', 'DEMO-41', 'one')`)

	type key struct{ outcome, reason string }
	type counts struct{ comparisons, forced int }
	got := map[key]counts{}
	counted, err := w.database.Pool.Query(t.Context(), queries[0][1])
	if err != nil {
		t.Fatal(err)
	}
	var outcome, reason *string
	var c counts
	if _, err := pgx.ForEachRow(counted, []any{&outcome, &reason, &c.comparisons, &c.forced}, func() error {
		var k key
		if outcome != nil {
			k.outcome = *outcome
		}
		if reason != nil {
			k.reason = *reason
		}
		got[k] = c
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[key]counts{
		{}: {1, 0}, {"refused", ""}: {6, 5}, {"forced", ""}: {9, 0},
		{"not_made", "time"}: {1, 0}, {"not_made", "unread"}: {1, 0}, {"not_made", "search"}: {1, 0}, {"not_made", "model"}: {1, 0},
		{"not_made", "start"}: {1, 0}, {"not_made", "private"}: {1, 0}, {"not_made", "off"}: {2, 0},
	}
	if !maps.Equal(got, want) {
		t.Errorf("the count gives %v, want %v", got, want)
	}

	drawn := func() int {
		t.Helper()
		rows, err := w.database.Pool.Query(t.Context(), queries[1][1])
		if err != nil {
			t.Fatal(err)
		}
		refusals, err := pgx.CollectRows(rows, pgx.RowToMap)
		if err != nil {
			t.Fatal(err)
		}
		return len(refusals)
	}
	if count := drawn(); count != 6 {
		t.Errorf("the draw gives %d refusals, want the 6 of the last 14 days", count)
	}
	w.exec(`
		insert into ask_comparisons (id, created_at, project_key, issue_key, session, outcome, question, finished_at)
		select gen_random_uuid(), now(), 'OTHER', 'OTHER-1', 'one', 'refused', 'A question', now() from generate_series(1, 50)`)
	if count := drawn(); count != 40 {
		t.Errorf("the draw gives %d of 56 refusals, want 40", count)
	}
	w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'OTHER'`)
	if count := drawn(); count != 6 {
		t.Errorf("the draw gives %d refusals beside those of a private project, want 6", count)
	}
}
