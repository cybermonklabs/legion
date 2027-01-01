package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAnInsertedEventGivesAnIssueWithNoRowItsNewestEventID(t *testing.T) {
	t.Parallel()

	seedProject := func(t *testing.T, ctx context.Context, s *Store) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `
			insert into projects (key, name, default_assignee)
			values ('PA', 'Project A', 'alice')
		`); err != nil {
			t.Fatalf("seed project: %v", err)
		}
	}

	seedIssue := func(t *testing.T, ctx context.Context, s *Store, number int) string {
		t.Helper()
		key := fmt.Sprintf("PA-%d", number)
		if _, err := s.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'PA', $2, $3, '{"kind":"user","id":"alice"}', $4)
		`, key, number, fmt.Sprintf("Issue %d", number), fmt.Sprintf("r%04d", number)); err != nil {
			t.Fatalf("seed issue %s: %v", key, err)
		}
		return key
	}

	insertEvent := func(t *testing.T, ctx context.Context, s *Store, issueKey string, seq int, id *int64) int64 {
		t.Helper()
		var got int64
		if id != nil {
			if err := s.Pool.QueryRow(ctx, `
				insert into events (id, issue_key, seq, type, actor, payload, notify)
				values ($1, $2, $3, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)
				returning id
			`, *id, issueKey, seq).Scan(&got); err != nil {
				t.Fatalf("insert event id=%d on %s: %v", *id, issueKey, err)
			}
		} else {
			if err := s.Pool.QueryRow(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, 'issue.created', '{"kind":"user","id":"alice"}', '{}', false)
				returning id
			`, issueKey, seq).Scan(&got); err != nil {
				t.Fatalf("insert event on %s: %v", issueKey, err)
			}
		}
		return got
	}

	unfillLastEventIDs := func(t *testing.T, ctx context.Context, s *Store, keys ...string) {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `
			delete from issue_last_event where key = any($1::text[])
		`, keys); err != nil {
			t.Fatalf("delete the issue_last_event rows of %v: %v", keys, err)
		}
	}

	readLastEventID := func(t *testing.T, ctx context.Context, s *Store, key string) *int64 {
		t.Helper()
		var got *int64
		if err := s.Pool.QueryRow(ctx, `select (select l.last_event_id from issue_last_event l where l.key = $1)`, key).Scan(&got); err != nil {
			t.Fatalf("read last_event_id of %s: %v", key, err)
		}
		return got
	}

	assertEveryIssueMatchesEvents := func(t *testing.T, ctx context.Context, s *Store) {
		t.Helper()
		rows, err := s.Pool.Query(ctx, `
			select i.key, l.last_event_id,
			       (select max(e.id) from events e where e.issue_key = i.key) as want_id,
			       l.key is null or l.project_key = i.project_key as project_holds
			from issues i
			left join issue_last_event l on l.key = i.key
			order by i.key
		`)
		if err != nil {
			t.Fatalf("compare issue_last_event with events: %v", err)
		}
		defer rows.Close()
		for rows.Next() {
			var key string
			var got, want *int64
			var projectHolds bool
			if err := rows.Scan(&key, &got, &want, &projectHolds); err != nil {
				t.Fatalf("scan comparison row: %v", err)
			}
			if (got == nil) != (want == nil) || (got != nil && *got != *want) {
				t.Fatalf("issue %s: last_event_id = %v, want %v", key, got, want)
			}
			if !projectHolds {
				t.Fatalf("issue %s: its row of issue_last_event names another project than the issue's", key)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate comparison rows: %v", err)
		}
	}

	t.Run("a COPY of event 90 to an issue with event 100 and no row keeps 100", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)

		k1 := seedIssue(t, ctx, s, 1)
		id100 := int64(100)
		insertEvent(t, ctx, s, k1, 1, &id100)
		unfillLastEventIDs(t, ctx, s, k1)

		if _, err := s.Pool.CopyFrom(
			ctx,
			pgx.Identifier{"events"},
			[]string{"id", "issue_key", "seq", "type", "actor", "payload", "notify"},
			pgx.CopyFromRows([][]any{
				{int64(90), k1, 2, "issue.updated", `{"kind":"user","id":"alice"}`, `{}`, false},
			}),
		); err != nil {
			t.Fatalf("COPY event 90: %v", err)
		}
		got := readLastEventID(t, ctx, s, k1)
		if got == nil || *got != 100 {
			t.Fatalf("after COPY of 90 over 100, %s last_event_id = %v, want 100", k1, got)
		}

		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("an earlier build's append reads no older event of its issue, however far the rows lie from the order of their ids, and none once the issue has its row", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1 := seedIssue(t, ctx, s, 1)
		if _, err := s.Pool.Exec(ctx, `
			insert into events (id, issue_key, seq, type, actor, payload, notify)
			select seq, $1, seq, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false
			from generate_series(1, 5000) seq order by md5(seq::text)
		`, k1); err != nil {
			t.Fatalf("seed the events of %s: %v", k1, err)
		}
		if _, err := s.Pool.Exec(ctx, `select setval('events_id_seq', 5000)`); err != nil {
			t.Fatalf("set the events sequence past the seeded ids: %v", err)
		}
		unfillLastEventIDs(t, ctx, s, k1)
		if _, err := s.Pool.Exec(ctx, `analyze events`); err != nil {
			t.Fatalf("analyze events: %v", err)
		}

		tx, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		rowsRead := func() int64 {
			t.Helper()
			var read int64
			if err := tx.QueryRow(ctx, `
				select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0) from pg_stat_xact_user_tables where relname = 'events'
			`).Scan(&read); err != nil {
				t.Fatalf("read the transaction's counts of events: %v", err)
			}
			return read
		}
		appendReads := func(seq int) int64 {
			t.Helper()
			before := rowsRead()
			if _, err := tx.Exec(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				values ($1, $2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
			`, k1, seq); err != nil {
				t.Fatalf("append event %d: %v", seq, err)
			}
			return rowsRead() - before
		}
		if read := appendReads(5001); read > 100 {
			t.Errorf("the append to the issue with no row read %d events, want at most 100 of its 5,001", read)
		}
		if read := appendReads(5002); read != 0 {
			t.Errorf("the append to the issue with its row read %d events, want none", read)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the append: %v", err)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})

	t.Run("one insert for two issues with no row keeps the newer id each has", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		s := openMigratedTestStore(t, latestVersion)
		seedProject(t, ctx, s)
		k1, k2 := seedIssue(t, ctx, s, 1), seedIssue(t, ctx, s, 2)
		id100, id50 := int64(100), int64(50)
		insertEvent(t, ctx, s, k1, 1, &id100)
		insertEvent(t, ctx, s, k2, 1, &id50)
		unfillLastEventIDs(t, ctx, s, k1, k2)

		if _, err := s.Pool.Exec(ctx, `
			insert into events (id, issue_key, seq, type, actor, payload, notify)
			values (90, $1, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false),
			       (200, $2, 2, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)
		`, k1, k2); err != nil {
			t.Fatalf("insert an event of each issue: %v", err)
		}
		assertEveryIssueMatchesEvents(t, ctx, s)
	})
}
