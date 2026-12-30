package textversions

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const insertVersionSQL = `
	insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
	select r.kind, r.id, 'ACME-1', 'ACME', r.seq, r.seq, timestamptz '2026-11-01 10:00:00+00' + r.minute * interval '1 minute',
	       'version ' || r.seq, 'event', to_tsvector('english', 'version ' || r.seq)
	  from unnest($1::text[], $2::text[], $3::integer[], $4::integer[]) as r (kind, id, seq, minute)`

func insertVersion(ctx context.Context, q textversionstest.Execer, kind, id string, seq, minute int) error {
	_, err := q.Exec(ctx, insertVersionSQL, []string{kind}, []string{id}, []int{seq}, []int{minute})
	return err
}

func storeWithoutEnds(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	var kinds, ids []string
	var seqs, minutes []int
	for item := range 60 {
		for seq := range 1 + item%7 {
			kinds = append(kinds, []string{"ask", "comment", "issue", "message"}[item%4])
			ids = append(ids, string(rune('a'+item/26))+string(rune('a'+item%26)))
			seqs = append(seqs, seq+1)
			minutes = append(minutes, (item*31+seq*47)%240)
		}
	}
	for _, statement := range []string{
		`alter table search_text_versions disable trigger search_text_versions_inserted`,
		insertVersionSQL,
		`alter table search_text_versions enable trigger search_text_versions_inserted`,
		`insert into search_text_versions_fill (id, event_id, reach, rules, ends_written) values (1, 0, '2026-11-02', 2, false)`,
	} {
		var args []any
		if statement == insertVersionSQL {
			args = []any{kinds, ids, seqs, minutes}
		}
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("store the versions as the release before did (%s): %v", statement, err)
		}
	}
	if textversionstest.WrongEnds(t, database) == 0 {
		t.Fatal("every version has its end already, so the pass has nothing to write")
	}
	return database
}

func requireBothFormsAlike(t *testing.T, database *store.Store, wantMissing bool) {
	t.Helper()
	for minute := -1; minute <= 241; minute += 11 {
		at := time.Date(2026, 11, 1, 10, minute, 0, 0, time.UTC)
		versions, err := database.TextVersionsAt(t.Context(), at, store.RoleStatementTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if versions.EndsMissing != wantMissing {
			t.Fatalf("at %s the relation has EndsMissing %t, want %t", at, versions.EndsMissing, wantMissing)
		}
		read := func(v store.TextVersions) string {
			var held string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(v.kind || v.id || v.event_seq, ' ' order by v.kind, v.id, v.event_seq), '')
				from `+v.SQL()+` v`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		}
		if got, want := read(versions), read(store.TextVersions{Cut: at, EndsMissing: true}); got != want {
			t.Errorf("at %s the relation gives %s, and the look for a later version %s", at, got, want)
		}
	}
}

func TestTheFillWritesTheEndsOfTheVersionsStoredBefore(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	fill := testFiller(database, nil, io.Discard)
	fill.maxEndsItems, fill.maxEndsVersions = 9, 25
	batch := func(after itemKey) endsResult {
		t.Helper()
		result, err := fill.endsBatch(t.Context(), after)
		if err != nil || result.reset {
			t.Fatalf("a batch after %v did %+v, %v", after, result, err)
		}
		requireBothFormsAlike(t, database, !result.done)
		return result
	}

	first := batch(itemKey{})
	second := batch(first.last)
	if first.rows == 0 || second.rows == 0 || second.done {
		t.Fatalf("the first two batches did %+v and %+v; want rows written in both, and items left", first, second)
	}
	for _, late := range []struct {
		item        itemKey
		seq, minute int
	}{
		{first.last, 90, 5}, {second.last, 91, 239}, {itemKey{"message", "zz"}, 92, 100}, {itemKey{"message", "zz"}, 93, 50},
	} {
		if err := insertVersion(t.Context(), database.Pool, late.item.Kind, late.item.ID, late.seq, late.minute); err != nil {
			t.Fatal(err)
		}
	}

	again := batch(itemKey{})
	if again.rows != 0 {
		t.Errorf("a pass that starts again wrote %d rows of items that had their ends", again.rows)
	}
	batches := 0
	for result := again; !result.done; batches++ {
		result = batch(result.last)
	}
	if batches < 3 {
		t.Errorf("the rest took %d batches; want the batches to end at their bounds", batches)
	}
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end once the pass is over", wrong)
	}
	if after := batch(itemKey{}); after.items != 0 || !after.done {
		t.Errorf("a pass over a table with its ends did %+v; want it done with no item read", after)
	}
}

func TestTheFillsLoopWritesTheEndsOnce(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	fill := startFill(t, database, nil, true)
	fill.AwaitLine(t, wroteEndsMessage)
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end once the fill has logged that it wrote them", wrong)
	}
	requireBothFormsAlike(t, database, false)
}

func TestTwoWritersOfOneItemLeaveOneVersionOpen(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	fill := testFiller(database, nil, io.Discard)
	if result, err := fill.endsBatch(t.Context(), itemKey{}); err != nil || !result.done {
		t.Fatalf("write the ends of the stored versions: %+v, %v", result, err)
	}
	open := func(id string) (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions where id = $1 and ended_at = 'infinity'`, id).
			Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	write := func(tx pgx.Tx, id string, seq int, locks bool) error {
		if locks {
			if _, err := fill.lockCursor(t.Context(), tx); err != nil {
				return err
			}
		}
		return insertVersion(t.Context(), tx, "comment", id, seq, seq)
	}
	for _, row := range []struct {
		id    string
		locks bool
		want  int
	}{{"under the cursor's lock", true, 1}, {"without the lock", false, 2}} {
		if err := insertVersion(t.Context(), database.Pool, "comment", row.id, 1, 1); err != nil {
			t.Fatal(err)
		}
		one, _ := textversionstest.BeginTransaction(t, database)
		two, _ := textversionstest.BeginTransaction(t, database)
		if err := write(one, row.id, 2, row.locks); err != nil {
			t.Fatal(err)
		}
		second := make(chan error, 1)
		go func() { second <- write(two, row.id, 3, row.locks) }()
		testwait.Eventually(t, "the second writer to wait for the first", func() bool {
			var waits bool
			err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity
				where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waits)
			return err == nil && waits
		})
		if err := one.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-second; err != nil {
			t.Fatal(err)
		}
		if err := two.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := open(row.id); got != row.want {
			t.Errorf("two writers %s leave %d versions open, want %d", row.id, got, row.want)
		}
	}
}

func TestTheWriteOfAnEndStaysInItsPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const writeVersions = `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', $1 || item, 'ACME-1', 'ACME', item * 10 + $2::integer, $2::integer, timestamptz '2026-11-01 10:00:00+00' + $2::integer * interval '1 minute',
		       text.body, 'event', to_tsvector('english', text.body)
		  from generate_series(1, 400, $3::integer) item,
		       lateral (select string_agg('word' || item * 7 + place, ' ') as body from generate_series(1, 30) place) text`
	const edits, everyItem, oneItemAPage = 20, 1, 20
	for _, table := range []struct {
		name, setting string
		stay          bool
	}{
		{"as migrated", `select 1`, true},
		{"with full pages", `alter table search_text_versions set (fillfactor = 100)`, false},
	} {
		if _, err := database.Pool.Exec(t.Context(), table.setting); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), writeVersions, table.name, 1, everyItem); err != nil {
			t.Fatal(err)
		}
		tx, _ := textversionstest.BeginTransaction(t, database)
		updates := func() (all, inPage int) {
			if err := tx.QueryRow(t.Context(), `select pg_stat_get_xact_tuples_updated(t), pg_stat_get_xact_tuples_hot_updated(t)
				from (select 'search_text_versions'::regclass::oid as t) versions`).Scan(&all, &inPage); err != nil {
				t.Fatal(err)
			}
			return all, inPage
		}
		allBefore, inPageBefore := updates()
		if _, err := tx.Exec(t.Context(), writeVersions, table.name, 2, oneItemAPage); err != nil {
			t.Fatal(err)
		}
		ended, stayed := updates()
		ended, stayed = ended-allBefore, stayed-inPageBefore
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ended != edits || (stayed == ended) != table.stay {
			t.Errorf("%s, %d of %d ends were written in the page of their version, want all: %t", table.name, stayed, ended, table.stay)
		}
	}
}
