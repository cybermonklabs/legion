package deliveryrank

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each read observes stored links and statuses anew; a done middle cuts the whole chain above it.
func TestLoadAcrossExplanationTransitions(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('AA', 'A', 'alice'), ('BB', 'B', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank) values
		  ('AA-1', 'AA', 1, 'H', '{"kind":"user","id":"alice"}', 'a'),
		  ('AA-2', 'AA', 2, 'M', '{"kind":"user","id":"alice"}', 'x'),
		  ('BB-1', 'BB', 1, 'N', '{"kind":"user","id":"alice"}', 'z'),
		  ('BB-2', 'BB', 2, 'U', '{"kind":"user","id":"alice"}', 'm');
		insert into issue_links (issue_key, kind, target_key) values
		  ('AA-1', 'blocked_by', 'AA-2'), ('AA-2', 'blocked_by', 'BB-1');
	`)
	keys := []string{"BB-1", "BB-2", "AA-2", "AA-1"}
	readable := Readable{projects: []string{"AA", "BB"}}
	inherited := wantAcross(
		OrderEntry{Issue: "AA-1"},
		OrderEntry{Issue: "AA-2", Inherits: true, RankSource: "AA-1",
			RankChain: []RankLink{{"AA-1", "AA-2"}}, RankInputs: []string{"AA-1"}},
		OrderEntry{Issue: "BB-1", Inherits: true, RankSource: "AA-1",
			RankChain: []RankLink{{"AA-1", "AA-2"}, {"AA-2", "BB-1"}}, RankInputs: []string{"AA-1", "AA-2"}},
		OrderEntry{Issue: "BB-2"},
	)
	read := func(want Across) {
		t.Helper()
		loaded, err := LoadAcross(t.Context(), snapshot(t, db), keys, readable)
		if err != nil {
			t.Fatal(err)
		}
		if got := BuildAcross(keys, loaded); !reflect.DeepEqual(got, want) {
			t.Fatalf("answer = %+v, want %+v", got, want)
		}
	}
	read(inherited)
	seed(t, db, `delete from issue_links where issue_key = 'AA-2' and kind = 'blocked_by' and target_key = 'BB-1'`)
	read(wantAcross(
		OrderEntry{Issue: "AA-1"},
		OrderEntry{Issue: "AA-2", Inherits: true, RankSource: "AA-1",
			RankChain: []RankLink{{"AA-1", "AA-2"}}, RankInputs: []string{"AA-1"}},
		OrderEntry{Issue: "BB-2"}, OrderEntry{Issue: "BB-1"},
	))
	seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ('AA-2', 'blocked_by', 'BB-1')`)
	read(inherited)
	// Establish a snapshot before the close; both its active inputs and boundary stay unchanged.
	tx := snapshot(t, db)
	before, err := LoadAcross(t.Context(), tx, keys, readable)
	if err != nil {
		t.Fatal(err)
	}
	seed(t, db, `update issues set status = 'done', closed_at = now() where key = 'AA-2'`)
	read(wantAcross(OrderEntry{Issue: "AA-1"}, OrderEntry{Issue: "BB-2"}, OrderEntry{Issue: "AA-2"},
		OrderEntry{Issue: "BB-1", DoneBoundary: []string{"AA-2"}}))
	same, err := LoadAcross(t.Context(), tx, keys, readable)
	if err != nil || !reflect.DeepEqual(BuildAcross(keys, same), BuildAcross(keys, before)) {
		t.Fatalf("same snapshot = %+v, error = %v, want %+v", BuildAcross(keys, same), err, inherited)
	}
	seed(t, db, `update issues set status = 'todo', closed_at = null where key = 'AA-2'`)
	read(inherited)
}

func TestLoadAcrossAllInputsAndBoundaries(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility) values
		  ('AA', 'A', 'alice', 'public'), ('BB', 'B', 'alice', 'public'), ('HH', 'Hidden', 'alice', 'private');
	`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank, status, closed_at) values
		  ('AA-1', 'AA', 1, 'source', '{"kind":"user","id":"alice"}', 'a', 'todo', null),
		  ('AA-2', 'AA', 2, 'first path by key, lower own rank', '{"kind":"user","id":"alice"}', 'y', 'todo', null),
		  ('AA-3', 'AA', 3, 'second path, higher own rank', '{"kind":"user","id":"alice"}', 'x', 'todo', null),
		  ('AA-4', 'AA', 4, 'non-winning lender', '{"kind":"user","id":"alice"}', 'zz', 'todo', null),
		  ('AA-5', 'AA', 5, 'shared done boundary', '{"kind":"user","id":"alice"}', 'zzz', 'done', now()),
		  ('AA-6', 'AA', 6, 'behind the done boundary', '{"kind":"user","id":"alice"}', 'zzzz', 'done', now()),
		  ('BB-1', 'BB', 1, 'requested key', '{"kind":"user","id":"alice"}', 'z', 'todo', null),
		  ('HH-1', 'HH', 1, 'private done boundary', '{"kind":"user","id":"alice"}', '0', 'done', now());
		insert into issue_links (issue_key, kind, target_key) values
		  ('AA-1', 'blocked_by', 'AA-2'), ('AA-1', 'blocked_by', 'AA-3'),
		  ('AA-3', 'blocked_by', 'BB-1'), ('AA-2', 'blocked_by', 'BB-1'),
		  ('AA-4', 'blocked_by', 'BB-1'), ('AA-5', 'blocked_by', 'AA-2'),
		  ('AA-5', 'blocked_by', 'AA-3'), ('AA-6', 'blocked_by', 'AA-5'),
		  ('HH-1', 'blocked_by', 'BB-1');
	`)
	keys := []string{"BB-1"}
	entry := OrderEntry{Issue: "BB-1", Inherits: true, RankSource: "AA-1",
		RankChain:  []RankLink{{"AA-1", "AA-2"}, {"AA-2", "BB-1"}},
		RankInputs: []string{"AA-1", "AA-2", "AA-3", "AA-4"}, DoneBoundary: []string{"AA-5"}}
	read := func(readable Readable, want OrderEntry) Across {
		t.Helper()
		loaded, err := LoadAcross(t.Context(), snapshot(t, db), keys, readable)
		if err != nil {
			t.Fatal(err)
		}
		got := BuildAcross(keys, loaded)
		if expected := wantAcross(want); !reflect.DeepEqual(got, expected) {
			t.Fatalf("answer = %+v, want %+v", got, expected)
		}
		return got
	}
	readable := Readable{projects: []string{"AA", "BB"}}
	readsHH := Readable{projects: []string{"AA", "BB", "HH"}}
	hidden := read(readable, entry)
	authorized := entry
	authorized.DoneBoundary = []string{"AA-5", "HH-1"}
	read(readsHH, authorized)
	read(everyProject, authorized)
	// A private done issue contributes nothing at all, exactly as if its stored link were absent.
	seed(t, db, `delete from issue_links where issue_key = 'HH-1' and kind = 'blocked_by' and target_key = 'BB-1'`)
	if absent := read(readable, entry); !reflect.DeepEqual(hidden, absent) {
		t.Fatalf("hidden done dependent = %+v, absent = %+v", hidden, absent)
	}
	seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ('HH-1', 'blocked_by', 'BB-1')`)
	// The readable set decides access, including when the excluded project is public.
	seed(t, db, `update projects set visibility = 'public' where key = 'HH'`)
	read(readable, entry)
	read(readsHH, authorized)
	seed(t, db, `update projects set visibility = 'private' where key = 'HH'`)
	read(readable, entry)
	// Reopening a non-winning boundary still adds it as an input and exposes the next boundary.
	seed(t, db, `update issues set status = 'todo', closed_at = null where key = 'AA-5'`)
	entry.RankInputs = []string{"AA-1", "AA-2", "AA-3", "AA-4", "AA-5"}
	entry.DoneBoundary = []string{"AA-6"}
	read(readable, entry)
	// Reinserting the diamond in the opposite order changes neither the rank nor its path.
	seed(t, db, `
		delete from issue_links where target_key = 'BB-1' and issue_key = any('{AA-2,AA-3}');
		insert into issue_links (issue_key, kind, target_key) values
		  ('AA-2', 'blocked_by', 'BB-1'), ('AA-3', 'blocked_by', 'BB-1');
	`)
	read(readable, entry)
	// Inputs describe possible rank changes even when the requested issue's own rank wins.
	seed(t, db, `update issues set rank = '0' where key = 'BB-1'`)
	entry.Inherits, entry.RankSource, entry.RankChain = false, "", nil
	read(readable, entry)
}
