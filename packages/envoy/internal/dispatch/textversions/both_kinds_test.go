package textversions

import (
	"io"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

func TestTheVersionsOfAMessageAndOfItsCommentEndAsOneItems(t *testing.T) {
	t.Parallel()
	type row struct {
		kind        string
		seq, minute int
	}
	posts := []struct {
		name             string
		stored, inserted []row
	}{
		{"a message that became a comment",
			[]row{{kindMessage, 10, 10}, {kindMessage, 20, 20}},
			[]row{{kindComment, 30, 30}, {kindComment, 40, 40}}},
		{"a message again after a rollback",
			[]row{{kindMessage, 10, 10}},
			[]row{{kindComment, 20, 20}, {kindMessage, 30, 30}, {kindComment, 40, 40}}},
		{"a comment that gets a row of a message",
			[]row{{kindComment, 10, 10}, {kindComment, 20, 20}},
			[]row{{kindMessage, 30, 30}, {kindComment, 40, 40}}},
		{"starts out of the order of the events",
			[]row{{kindMessage, 10, 40}, {kindMessage, 20, 30}, {kindMessage, 30, 50}},
			[]row{{kindComment, 40, 20}, {kindMessage, 50, 60}, {kindComment, 60, 10}, {kindComment, 25, 5}}},
		{"an event with a row of each kind",
			[]row{{kindMessage, 10, 10}, {kindMessage, 20, 20}},
			[]row{{kindComment, 20, 20}, {kindComment, 30, 30}}},
	}
	const before, amid, after = ", inserted before the first write of the ends", ", inserted between its kinds", ", inserted after it"
	database := storetest.Open(t)
	var held storedVersions
	for _, post := range posts {
		for _, when := range []string{before, amid, after} {
			for _, v := range post.stored {
				held.add(v.kind, post.name+when, v.seq, v.minute)
			}
		}
	}
	held.store(t, database)
	leaveEndsUnwritten(t, database)

	insert := func(when string) {
		t.Helper()
		for _, post := range posts {
			id := post.name + when
			for _, v := range post.inserted {
				stored := endsOf(t, database, id)
				tx, _ := textversionstest.BeginTransaction(t, database)
				_, written := rowsReadAndWritten(t, tx, "search_text_versions", func() {
					if err := insertVersion(t.Context(), tx, v.kind, id, v.seq, v.minute); err != nil {
						t.Fatal(err)
					}
				})
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if wrong := textversionstest.WrongEndsOf(t, database, id); wrong != 0 {
					t.Errorf("%s: %d versions have a wrong end after the insert of %+v", id, wrong, v)
				}
				changed := 0
				for version, end := range endsOf(t, database, id) {
					if was, ok := stored[version]; ok && was != end {
						changed++
					}
				}
				if written != changed {
					t.Errorf("%s: the insert of %+v wrote %d ends and changed %d", id, v, written, changed)
				}
			}
		}
	}
	fill := testFiller(database, nil, io.Discard)
	fill.maxEndsVersions = 1
	pass := func(atTheComments func()) {
		t.Helper()
		for place, done := pastEveryVersion, false; !done; {
			result, err := fill.endsBatch(t.Context(), place, 1)
			if err != nil || result.reset {
				t.Fatalf("a batch before %v did %+v, %v", place, result, err)
			}
			if place.Kind == kindMessage && result.last.Kind == kindComment {
				atTheComments()
			}
			place, done = result.last, result.done
		}
		if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
			t.Errorf("%d versions have a wrong end once the first write is over", wrong)
		}
	}
	insert(before)
	reachedTheComments := false
	pass(func() { reachedTheComments = true; insert(amid) })
	if !reachedTheComments {
		t.Fatal("the first write went from no message to a comment, so nothing was inserted between the two kinds")
	}
	insert(after)
	requireTheNewestStartedVersions(t, database)

	if _, err := database.Pool.Exec(t.Context(), `update search_text_versions_fill set ends_written = false`); err != nil {
		t.Fatal(err)
	}
	pass(func() {})
	requireTheNewestStartedVersions(t, database)
}

func endsOf(t *testing.T, database *store.Store, id string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select kind || '/' || event_seq, ended_at::text from search_text_versions where id = $1`, id)
	if err != nil {
		t.Fatal(err)
	}
	ends := map[string]string{}
	for rows.Next() {
		var version, end string
		if err := rows.Scan(&version, &end); err != nil {
			t.Fatal(err)
		}
		ends[version] = end
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ends
}

func requireTheNewestStartedVersions(t *testing.T, database *store.Store) {
	t.Helper()
	for minute := 0; minute <= 65; minute += 5 {
		at := time.Date(2026, 11, 1, 10, minute, 0, 0, time.UTC)
		versions, err := database.TextVersionsAt(t.Context(), at, store.RoleStatementTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if versions.EndsMissing {
			t.Fatalf("at %s the relation does not read the ends", at)
		}
		var given, missing string
		if err := database.Pool.QueryRow(t.Context(), `
			with given as (select v.id, v.event_seq from `+versions.SQL()+` v),
			     newest as (select distinct on (s.id) s.id, s.event_seq from search_text_versions s where s.started_at <= $1 order by s.id, s.event_seq desc)
			select coalesce((select string_agg(x.id || ': ' || x.event_seq, '; ') from (table given except table newest) x), ''),
			       coalesce((select string_agg(x.id || ': ' || x.event_seq, '; ') from (table newest except table given) x), '')`, at).Scan(&given, &missing); err != nil {
			t.Fatal(err)
		}
		if given != "" || missing != "" {
			t.Errorf("at minute %d the relation gives versions that a newer one had replaced (%s), and lacks the newest ones (%s)", minute, given, missing)
		}
	}
}
