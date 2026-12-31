//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMeasurement2TheListingAtProductionsCounts(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, query, args...); err != nil {
			t.Fatalf("%.120s: %v", query, err)
		}
	}
	scale := func(name string, production int) int { return m2Number(name, production) }
	artifacts := scale("M2_LIST_ARTIFACTS", 507_371)
	documents := scale("M2_LIST_DOCUMENTS", artifacts*163_571/507_371)
	comments, messages, asks := scale("M2_LIST_COMMENTS", 1_165_272), scale("M2_LIST_MESSAGES", 57_230), scale("M2_LIST_ASKS", 22_863)
	exec(`insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice') on conflict do nothing`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'X' || lpad(n::text, 5, '0') from generate_series(10, 1009) n on conflict do nothing`)
	begun := time.Now()
	filled := func(statement string, args ...any) {
		t.Helper()
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: `begin; set local session_replication_role = replica; set local statement_timeout = 0`})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%.120s: %v", statement, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	filled(`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		select 'CORE-' || (10 + n % 1000), 'CORE', 'listed-' || n, 'listed-' || n || '.md', case when n <= $2::int then 'doc' else 'image' end, false, '{"kind":"user","id":"alice"}' from generate_series(1, $1::int) n`, artifacts, documents)
	filled(`insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version)
		select id, 1, repeat('A stored paragraph of a version. ', 60), '[]', 1 from artifacts
		where slug like 'listed-%' and substr(slug, 8)::int <= $1::int`, documents)
	filled(`insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		select id, 1, 'x', 'image/png', 1, repeat('0', 64), '[]' from artifacts
		where slug like 'listed-%' and substr(slug, 8)::int > $1::int`, documents)
	const body = `repeat('window writer holds the lock until commit ', 12)`
	filled(`insert into comments (issue_key, author, body) select 'CORE-' || (10 + n % 1000), '{"kind":"user","id":"alice"}', `+body+` from generate_series(1, $1::int) n`, comments)
	filled(`insert into messages (issue_key, author, body) select 'CORE-' || (10 + n % 1000), '{"kind":"user","id":"alice"}', `+body+` from generate_series(1, $1::int) n`, messages)
	filled(`insert into asks (issue_key, author, question, options) select 'CORE-' || (10 + n % 1000), '{"kind":"session","id":"asker"}', `+body+`, '[{"label":"eu"}]' from generate_series(1, $1::int) n`, asks)
	for _, table := range []string{"artifacts", "artifact_versions", "comments", "messages", "asks"} {
		exec(`vacuum analyze ` + table)
	}
	t.Logf("LIST fixture in %s: %d artifacts of which %d documents, %d comments, %d messages, %d asks", time.Since(begun).Round(time.Second), artifacts, documents, comments, messages, asks)

	exec(`update embedding_window_membership_repair set writers_drained_at = null, seed_kind = 0, after_id = null, completed_at = null where id`)
	exec(`delete from embedding_window_membership_owed`)
	exec(`update embedding_window_membership_repair set writers_drained_at = now() where id`)
	size, kind := 1, 0
	var held []time.Duration
	var largest int
	listing := time.Now()
	for {
		batch, err := refs.SeedWindowMembershipBatch(ctx, database.Pool, size)
		if err != nil {
			t.Fatal(err)
		}
		held, largest = append(held, batch.Held), max(largest, batch.Read)
		if batch.NewKind {
			slices.Sort(held)
			t.Logf("LIST %s: %d pages, the largest of %d rows; a page held its transaction %s in the middle, %s in 99 of 100, %s at most",
				refs.WindowMembershipRepairKinds[kind], len(held), largest, held[len(held)/2], held[len(held)*99/100], held[len(held)-1])
			held, largest = nil, 0
			kind++
		}
		if batch.Seeded || batch.Done {
			break
		}
		size = store.NextTimedBatch(size, windowMembershipSeedBatchMost, batch.Held, store.BM25CountsFillBatchTarget, batch.NewKind)
	}
	var owed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_window_membership_owed`).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	t.Logf("LIST whole listing %s; %d owners listed, %d expected", time.Since(listing).Round(time.Millisecond), owed, documents+comments+messages+asks)
	if owed != documents+comments+messages+asks {
		t.Errorf("LIST listed %d owners", owed)
	}

	timed := func(name string) {
		t.Helper()
		for round := range 3 {
			begun := time.Now()
			for _, kind := range refs.WindowMembershipRepairKinds {
				if _, err := refs.WindowMembershipOwners(ctx, database.Pool, kind, "", blockIndexItemBatch); err != nil {
					t.Fatal(err)
				}
			}
			reads := time.Since(begun)
			begun = time.Now()
			done, err := refs.CompleteWindowMembership(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("LIST %s, round %d: the four reads of the next owners %s, the completion check %s, complete %t", name, round, reads, time.Since(begun), done)
		}
	}
	timed("all listed")
	exec(`alter table embedding_window_membership_owed set (autovacuum_enabled = false)`)
	exec(`delete from embedding_window_membership_owed where id <> (select max(id::text)::uuid from embedding_window_membership_owed)`)
	holder, err := database.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: `begin isolation level repeatable read`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select count(*) from projects`); err != nil {
		t.Fatal(err)
	}
	timed("one left among the dead rows of all")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`delete from embedding_window_membership_owed`)
	timed("none left, before any vacuum")
}
