package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestBackgroundRaisesEachLoopsOwedWorkToItsMultiple: on a Dispatch database that owes 3
// embeddings, 5 events to the keyword fill, 2 queued search items, 2 mention excerpts and a check
// states settle of 1 of its 4 issues with check states, loadgen background at the window's start
// with -multiple 1 counts those and changes nothing (the control), and with -multiple 3 raises
// each to 3 times its count by marking rows it had done owed again: 6 more embedded rows pending,
// the keyword fill's cursor 10 events back with the keyword rows and spec marks of those events
// deleted and its reach lowered, 4 more stored items queued, 4 more stored excerpts cleared, and 2
// more issues owed a settle. A loop left at its count (the outbox's unpublished events) counts the
// same at both. At the window's end it only counts.
func TestBackgroundRaisesEachLoopsOwedWorkToItsMultiple(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('BGW', 'Background fixture', 5, 'alice')`)
	rk := ""
	for n := 1; n <= 4; n++ {
		key := "BGW-" + strconv.Itoa(n)
		rk = rank.Between(rk, "")
		exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1, 'BGW', $2, $1, 'triage', '{"kind":"user","id":"alice"}'::jsonb, $3)`, key, n, rk)
		exec(`insert into check_state_sets (issue_key, repo, head_sha, event_seq) values ($1, 'acme/app', repeat('a', 40), 1)`, key)
	}
	// The issues' own triggers queue their embeddings, search items and settles; the fixture's
	// counts below are the rows it writes itself.
	exec(`delete from embeddings`)
	exec(`delete from search_items_queue`)
	exec(`delete from check_states_owed`)
	exec(`select check_states_owe('BGW-1')`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding)
		select 'comment_block', 'done-' || g, 'text ' || g, 'h' || g, 'h' || g, array_fill(0.1::real, array[1536])::vector
		from generate_series(1, 30) g`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash)
		select 'comment_block', 'owed-' || g, 'owed text ' || g, 'o' || g from generate_series(1, 3) g`)

	exec(`insert into events (seq, type, actor, payload, notify)
		select g, 'loadtest.fixture', '{}'::jsonb, '{}'::jsonb, false from generate_series(1, 50) g`)
	var ids []int64
	rows, err := database.Pool.Query(ctx, `select id from events where type = 'loadtest.fixture' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 50 {
		t.Fatalf("seeded %d events, want 50", len(ids))
	}
	var before int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where id > $1`, ids[44]).Scan(&before); err != nil || before != 5 {
		t.Fatalf("%d events above the cursor (%v), want the 5 seeded ones alone", before, err)
	}
	exec(`insert into search_text_versions_fill (id, event_id, event_at, reach, rules) values (1, $1, now(), now(), 1)
		on conflict (id) do update set event_id = excluded.event_id, event_at = excluded.event_at, reach = excluded.reach`, ids[44])
	exec(`insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', 'version-' || e.id, 'FIX', e.id, 1, now(), 'body', 'event', to_tsvector('body')
		from events e where e.id = any($1)`, ids[29:45])
	exec(`insert into search_text_versions_spec (id, event_seq, spec_vector, fill_token) values
		('version-' || $1::bigint, 1, 'row', gen_random_uuid()), ('version-' || $2::bigint, 1, 'row', gen_random_uuid())`, ids[40], ids[30])

	exec(`insert into search_items (kind, id, project_key, written_at, node_kind, node_id, text, search)
		select 'comment', 'item-' || g, 'FIX', now(), 'comment', 'node-' || g, 'item text', to_tsvector('item text')
		from generate_series(1, 20) g`)
	exec(`insert into search_items_queue (kind, item_id) values ('comment', 'item-1'), ('comment', 'item-2')`)

	exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
		select 'artifact', gen_random_uuid()::text, 'issue', 'FIX-' || g, case when g <= 2 then null else 1 end
		from generate_series(1, 12) g`)

	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(dsnPath, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(phase, multiple string) map[string]backgroundLoop {
		t.Helper()
		out := filepath.Join(dir, "background-"+phase+"-"+multiple+".json")
		if err := runBackground([]string{"-pg-file", dsnPath, "-phase", phase, "-multiple", multiple, "-out", out}); err != nil {
			t.Fatalf("loadgen background -phase %s -multiple %s: %v", phase, multiple, err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		var f backgroundFile
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		if f.Phase != phase || len(f.Loops) != len(backgroundLoops) {
			t.Fatalf("the file names phase %q and %d loops, want %q and %d", f.Phase, len(f.Loops), phase, len(backgroundLoops))
		}
		loops := map[string]backgroundLoop{}
		for _, l := range f.Loops {
			loops[l.Loop] = l
		}
		return loops
	}
	raised := map[string]int64{"embedding queue": 3, "keyword fill": 5, "search items worker": 2, "reference excerpt reconciliation": 2, "check states settler": 1}

	one := run(backgroundPhaseStart, "1")
	for loop, owed := range raised {
		if got := one[loop].Owed; got != owed {
			t.Errorf("at multiple 1, %s owes %d, want the %d the database holds (%s)", loop, got, owed, one[loop].How)
		}
	}
	outbox := one["outbox publisher"].Owed

	three := run(backgroundPhaseStart, "3")
	for loop, owed := range raised {
		if got := three[loop].Owed; got != 3*owed {
			t.Errorf("at multiple 3, %s owes %d, want 3 × %d = %d (%s)", loop, got, owed, 3*owed, three[loop].How)
		}
	}
	if got := three["outbox publisher"]; got.Owed != outbox || !strings.HasPrefix(got.How, "left at its count") {
		t.Errorf("the outbox publisher at multiple 3: %+v, want its count at multiple 1, %d, left as it was", got, outbox)
	}

	var cursor, versions, marks int64
	var reachBelow bool
	if err := database.Pool.QueryRow(ctx, `select event_id, reach <= (select created_at from events where id = $1) from search_text_versions_fill where id = 1`, ids[34]).Scan(&cursor, &reachBelow); err != nil {
		t.Fatal(err)
	}
	if cursor != ids[34] || !reachBelow {
		t.Errorf("the keyword fill's cursor stands at %d with its reach lowered %t, want event %d and lowered", cursor, reachBelow, ids[34])
	}
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from search_text_versions where event_id > $1), (select count(*) from search_text_versions_spec)`, ids[34]).Scan(&versions, &marks); err != nil {
		t.Fatal(err)
	}
	if versions != 0 || marks != 1 {
		t.Errorf("%d keyword rows above the new cursor and %d spec marks are left, want 0 and the one mark of a row below it", versions, marks)
	}

	end := run(backgroundPhaseEnd, "3")
	for loop, owed := range raised {
		if got := end[loop].Owed; got != 3*owed {
			t.Errorf("at the window's end %s owes %d, want the %d no server drained", loop, got, 3*owed)
		}
	}
}

// TestBackgroundRefusesWhatItCannotCount: a phase it does not know, a multiple below 1, and no
// database or output are refused before it connects to anything.
func TestBackgroundRefusesWhatItCannotCount(t *testing.T) {
	pgFile := credentialFileAt(t, "pg-url", "postgres://loadgen@127.0.0.1:1/dispatch\n")
	out := filepath.Join(t.TempDir(), "background.json")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-phase", "start", "-out", out}, "-pg or -pg-file is required"},
		{[]string{"-pg-file", pgFile, "-phase", "middle", "-out", out}, "-phase must be start or end"},
		{[]string{"-pg-file", pgFile, "-phase", "start", "-multiple", "0.5", "-out", out}, "-multiple must be a number of at least 1"},
		{[]string{"-pg-file", pgFile, "-phase", "start"}, "-out is required"},
	} {
		if err := runBackground(c.args); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("loadgen background %q: %v, want %q", c.args, err, c.want)
		}
	}
}
