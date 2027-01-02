package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestSeedFinishCountsTheSearchWordsTheWalkOwes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
insert into projects (key, name, default_assignee) values ('WRDA', 'A', 'alice'), ('WRDB', 'B', 'alice'), ('WRDC', 'C', 'alice');
insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search) values
  ('issue', '1', 'WRDA', now(), 'issue', '1', 'x', to_tsvector('simple', 'alpha beta beta')),
  ('issue', '2', 'WRDA', now(), 'issue', '2', 'x', to_tsvector('simple', 'beta')),
  ('issue', '3', 'WRDA', now(), 'issue', '3', '', ''::tsvector),
  ('issue', '4', 'WRDB', now(), 'issue', '4', 'x', to_tsvector('simple', 'alpha')),
  ('issue', '5', null, now(), 'issue', '5', 'x', to_tsvector('simple', 'alpha'));
delete from search_word_counts;
delete from search_word_projects;
insert into search_word_projects (project_key, items, listed, cursor_kind, cursor_id) values ('WRDA', 1, true, 'issue', '1'), ('WRDB', 9, false, '', ''), ('WRDC', 4, true, '', '');
insert into search_word_counts values ('WRDA', 'alpha', 1), ('WRDA', 'gone', 3), ('WRDB', 'kept', 9)`); err != nil {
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
	} {
		var got string
		if err := conn.QueryRow(ctx, query).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v, want %q", query, got, err, want)
		}
	}
}
