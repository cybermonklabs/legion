package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestSeedFinishCountsTheSearchWordsTheWalkOwes: a listed project ends with the count of each word
// over all its rows, whatever a walk or a trigger had counted of it before, and off the list; a
// project off the list keeps its counts, wrong ones too, since the triggers hold those. The two
// tables are written here as the server's migration 20261219040000 makes them, which this branch
// lacks. A copy's pending file texts go and the read ones stay.
func TestSeedFinishCountsTheSearchWordsTheWalkOwes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
create table public.search_word_counts (project_key text not null, word text not null, items integer not null check (items >= 0), primary key (project_key, word));
create table public.search_word_projects (project_key text primary key, items integer not null default 0, listed boolean not null default false,
  cursor_kind text not null default '', cursor_id text not null default '', relists integer not null default 0, relisted_word text);
create table public.loadtest_copy_progress (copy_id text);
insert into projects (key, name, default_assignee) values ('WRDA', 'A', 'alice'), ('WRDB', 'B', 'alice'), ('WRDC', 'C', 'alice');
insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search) values
  ('issue', '1', 'WRDA', now(), 'issue', '1', 'x', to_tsvector('simple', 'alpha beta beta')),
  ('issue', '2', 'WRDA', now(), 'issue', '2', 'x', to_tsvector('simple', 'beta')),
  ('issue', '3', 'WRDA', now(), 'issue', '3', '', ''::tsvector),
  ('issue', '4', 'WRDB', now(), 'issue', '4', 'x', to_tsvector('simple', 'alpha')),
  ('issue', '5', null, now(), 'issue', '5', 'x', to_tsvector('simple', 'alpha'));
insert into search_word_projects (project_key, items, listed, cursor_kind, cursor_id) values ('WRDA', 1, true, 'issue', '1'), ('WRDB', 9, false, '', ''), ('WRDC', 4, true, '', '');
insert into search_word_counts values ('WRDA', 'alpha', 1), ('WRDA', 'gone', 3), ('WRDB', 'kept', 9);
insert into artifacts (id, project_key, slug, name, kind, created_by) select gen_random_uuid(), 'WRDA', 'f' || i, 'f' || i, 'file', '{"kind":"user","login":"alice"}' from generate_series(1, 2) i;
insert into file_text (artifact_id, number, state, text) select id, 1, case slug when 'f1' then 'pending' else 'text' end, case slug when 'f1' then null else 'read' end from artifacts where kind = 'file'`); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var logged logtest.Buffer
	f, _ := fakeFinisher(10*time.Second, &logged)
	if err := f.fillSearchWords(ctx, conn); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		`select string_agg(project_key || ' ' || word || ' ' || items, ', ' order by project_key, word) from search_word_counts`: "WRDA alpha 1, WRDA beta 2, WRDB kept 9",
		`select string_agg(project_key || ' ' || items || ' ' || listed, ', ' order by project_key) from search_word_projects`:   "WRDA 2 false, WRDB 9 false, WRDC 0 false",
		`select string_agg(state, ', ' order by state) from file_text`:                                                           "text",
	} {
		var got string
		if err := conn.QueryRow(ctx, query).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", query, got, err, want)
		}
	}
}
