package deliveryrank

import (
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func recordedFact(key, board string, minute int, status string, blockedBy ...string) Fact {
	return Fact{Own: own(key, board, minute), Status: status, BlockedBy: append([]string{}, blockedBy...)}
}

// Both readers take this same fact set. In particular, requesting the done middle together with
// the issues on both sides exercises Go's wiring as well as SQL's bounded closure predicate.
func TestRankEachMatchesLoadEach(t *testing.T) {
	t.Parallel()
	facts := map[string]Fact{
		"PP-1": recordedFact("PP-1", "b", 0, "todo", "QQ-1"),
		"QQ-1": recordedFact("QQ-1", "x", 0, "todo", "PP-2"),
		"PP-2": recordedFact("PP-2", "y", 0, "todo"),
		"QQ-2": recordedFact("QQ-2", "a", 0, "done", "PP-3"),
		"PP-3": recordedFact("PP-3", "m", 0, "todo"),
		"PP-4": recordedFact("PP-4", "c", 0, "todo", "QQ-2"),
		"HH-1": recordedFact("HH-1", "e", 0, "todo", "PP-3"),
		"PP-5": recordedFact("PP-5", "v", 0, "todo"),
		"QQ-5": recordedFact("QQ-5", "h", 5, "todo", "PP-5"),
		"QQ-6": recordedFact("QQ-6", "h", 1, "todo", "PP-5"),
		"QQ-7": recordedFact("QQ-7", "h", 1, "todo", "PP-5"),
		"PP-6": recordedFact("PP-6", "z", 0, "todo"),
		"QQ-8": recordedFact("QQ-8", "a", 0, "done", "PP-6"),
		"PP-7": recordedFact("PP-7", "b", 0, "todo", "QQ-8"),
		"QQ-3": recordedFact("QQ-3", "c", 0, "todo", "PP-8", "PP-9"),
		"PP-8": recordedFact("PP-8", "d", 0, "todo", "QQ-3"),
		"PP-9": recordedFact("PP-9", "z", 0, "todo"),
	}
	hidden := facts["HH-1"]
	hidden.Own.Private = true
	facts["HH-1"] = hidden
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility) values
		  ('PP', 'P', 'alice', 'public'), ('QQ', 'Q', 'alice', 'public'), ('HH', 'Hidden', 'alice', 'private');
	`)
	for key, fact := range facts {
		seed(t, db, `
			insert into issues (key, project_key, number, title, created_by, rank, status, closed_at, created_at)
			values ($1, $2, split_part($1, '-', 2)::int, $1, '{"kind":"user","id":"alice"}', $3, $4,
			        case when $4 = 'done' then $5::timestamptz else null end, $5)
		`, key, fact.Own.Project, fact.Own.Board, fact.Status, fact.Own.CreatedAt)
	}
	for key, fact := range facts {
		for _, prerequisite := range fact.BlockedBy {
			seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, key, prerequisite)
		}
	}
	for _, test := range []struct {
		name    string
		keys    []string
		limit   int
		visible func(string, bool) bool
		sources map[string]string
		codes   map[string]string
	}{
		{
			name: "transitive chain and fan-in choose creation then key ties across projects",
			keys: []string{"PP-2", "QQ-1", "PP-5", "QQ-5", "QQ-6", "QQ-7"}, limit: MaxClosure,
			sources: map[string]string{"PP-2": "PP-1", "QQ-1": "PP-1", "PP-5": "QQ-6", "QQ-5": "QQ-5", "QQ-6": "QQ-6", "QQ-7": "QQ-7"},
		},
		{
			name: "done dependent and done middle cut both ends even when all are requested",
			keys: []string{"PP-3", "QQ-2", "PP-4", "PP-6", "QQ-8", "PP-7"}, limit: MaxClosure,
			sources: map[string]string{"PP-3": "HH-1", "QQ-2": "QQ-2", "PP-4": "PP-4", "PP-6": "PP-6", "QQ-8": "QQ-8", "PP-7": "PP-7"},
		},
		{
			name: "private lender participates while private requested and missing keys are absent",
			keys: []string{"PP-3", "HH-1", "NONE-1"}, limit: MaxClosure,
			sources: map[string]string{"PP-3": "HH-1"},
			codes:   map[string]string{"HH-1": RankInputMissing, "NONE-1": RankInputMissing},
		},
		{
			name: "covered private requested key",
			keys: []string{"HH-1", "PP-3"}, limit: MaxClosure,
			visible: func(project string, private bool) bool { return project == "HH" },
			sources: map[string]string{"HH-1": "HH-1", "PP-3": "HH-1"},
		},
		{
			name: "cycle and every prerequisite reaching it stay unread",
			keys: []string{"QQ-3", "PP-8", "PP-9", "PP-2"}, limit: MaxClosure,
			sources: map[string]string{"PP-2": "PP-1"},
			codes:   map[string]string{"QQ-3": RankBound, "PP-8": RankBound, "PP-9": RankBound},
		},
		{
			name: "combined closure overflows but each individual closure fits",
			keys: []string{"PP-2", "QQ-1", "PP-5", "PP-3"}, limit: 3,
			sources: map[string]string{"PP-2": "PP-1", "QQ-1": "PP-1", "PP-5": "QQ-6", "PP-3": "HH-1"},
		},
		{
			name: "individual closure at bound ranks while larger closure is unread",
			keys: []string{"PP-2", "QQ-1", "PP-5", "PP-3"}, limit: 2,
			sources: map[string]string{"PP-2": "PP-1", "QQ-1": "PP-1", "PP-3": "HH-1"},
			codes:   map[string]string{"PP-5": RankBound},
		},
		{
			name: "per-key fallback preserves the shorter requested chain",
			keys: []string{"PP-2", "QQ-1", "PP-5", "PP-3"}, limit: 1,
			sources: map[string]string{"QQ-1": "PP-1", "PP-3": "HH-1"},
			codes:   map[string]string{"PP-2": RankBound, "PP-5": RankBound},
		},
		{name: "empty request", limit: MaxClosure},
	} {
		t.Run(test.name, func(t *testing.T) {
			var loaded, ranked Each
			var loadErr, rankErr error
			if test.limit == MaxClosure {
				loaded, loadErr = LoadEach(t.Context(), snapshot(t, db), test.keys, test.visible)
				ranked, rankErr = RankEach(test.keys, facts, test.visible)
			} else {
				loaded, loadErr = loadEach(t.Context(), snapshot(t, db), test.keys, test.visible, test.limit)
				ranked, rankErr = rankEach(test.keys, facts, test.visible, test.limit)
			}
			if loadErr != nil || rankErr != nil {
				t.Fatalf("LoadEach error = %v, RankEach error = %v", loadErr, rankErr)
			}
			if len(ranked.Ranked) != len(loaded.Ranked) || !maps.Equal(ranked.Unread, loaded.Unread) {
				t.Fatalf("RankEach = %+v, LoadEach = %+v", ranked, loaded)
			}
			for key, want := range loaded.Ranked {
				// PostgreSQL and the recording can represent the same instant in different locations.
				want.Own.CreatedAt = want.Own.CreatedAt.UTC()
				want.Effective.CreatedAt = want.Effective.CreatedAt.UTC()
				if got, ok := ranked.Ranked[key]; !ok || got != want {
					t.Fatalf("RankEach[%s] = %+v, LoadEach = %+v", key, got, want)
				}
			}
			requireEachSources(t, ranked, test.sources, test.codes)
		})
	}
	t.Run("candidate bound is the same caller error before reading facts", func(t *testing.T) {
		keys := make([]string, MaxCandidates+1)
		_, loadErr := LoadEach(t.Context(), nil, keys, nil)
		_, rankErr := RankEach(keys, nil, nil)
		if !errors.Is(loadErr, ErrTooManyCandidates) || !errors.Is(rankErr, ErrTooManyCandidates) {
			t.Fatalf("LoadEach error = %v, RankEach error = %v, want %v", loadErr, rankErr, ErrTooManyCandidates)
		}
	})
}

func TestRankEachPreservesUnreadInputs(t *testing.T) {
	t.Parallel()
	facts := map[string]Fact{
		"PP-1": recordedFact("PP-1", "z", 0, "todo"),
		"QQ-1": recordedFact("QQ-1", "m", 0, "todo", "PP-1"),
		"QQ-2": recordedFact("QQ-2", "a", 0, "todo", "QQ-1"),
		"PP-2": recordedFact("PP-2", "b", 0, "todo"),
		"PP-3": recordedFact("PP-3", "c", 0, "done"),
	}
	for _, test := range []struct {
		name    string
		key     string
		change  func(*Fact)
		sources map[string]string
		codes   map[string]string
	}{
		{
			name: "unread source with known links affects only its transitive prerequisites", key: "QQ-2",
			change:  func(f *Fact) { f.Unread = "source read was not recorded" },
			sources: map[string]string{"PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread, "QQ-2": RankInputUnread},
		},
		{
			name: "missing immutable creation is not a zero-time source", key: "QQ-2",
			change:  func(f *Fact) { f.Own.CreatedAt = time.Time{} },
			sources: map[string]string{"PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread, "QQ-2": RankInputUnread},
		},
		{
			name: "missing board rank is not a highest empty board string", key: "QQ-2",
			change:  func(f *Fact) { f.Own.Board = "" },
			sources: map[string]string{"PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread, "QQ-2": RankInputUnread},
		},
		{
			name: "unknown middle status cannot become an unfinished link", key: "QQ-1",
			change:  func(f *Fact) { f.Status = "" },
			sources: map[string]string{"QQ-2": "QQ-2", "PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread},
		},
		{
			name: "unknown link set can affect otherwise disconnected unfinished keys", key: "QQ-2",
			change:  func(f *Fact) { f.BlockedBy = nil },
			sources: map[string]string{"PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread, "QQ-2": RankInputUnread, "PP-2": RankInputUnread},
		},
		{
			name: "even a lower unread lender prevents a rank", key: "QQ-2",
			change:  func(f *Fact) { f.Own.Board, f.Unread = "zz", "source read was not recorded" },
			sources: map[string]string{"PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread, "QQ-1": RankInputUnread, "QQ-2": RankInputUnread},
		},
		{
			name: "a done unread source lends no uncertainty past the done boundary", key: "QQ-2",
			change:  func(f *Fact) { f.Status, f.Unread = "done", "source read was not recorded" },
			sources: map[string]string{"PP-1": "QQ-1", "QQ-1": "QQ-1", "PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"QQ-2": RankInputUnread},
		},
		{
			name: "unknown links of a done source cannot affect arbitrary prerequisites", key: "QQ-2",
			change:  func(f *Fact) { f.Status, f.BlockedBy = "done", nil },
			sources: map[string]string{"PP-1": "QQ-1", "QQ-1": "QQ-1", "PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"QQ-2": RankInputUnread},
		},
		{
			name: "missing own creation stays unknown despite a known effective source", key: "PP-1",
			change:  func(f *Fact) { f.Own.CreatedAt = time.Time{} },
			sources: map[string]string{"QQ-1": "QQ-2", "QQ-2": "QQ-2", "PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankInputUnread},
		},
		{
			name: "a stored self-link and every key reaching it remain unread", key: "QQ-2",
			change:  func(f *Fact) { f.BlockedBy = []string{"QQ-1", "QQ-2"} },
			sources: map[string]string{"PP-2": "PP-2", "PP-3": "PP-3"},
			codes:   map[string]string{"PP-1": RankBound, "QQ-1": RankBound, "QQ-2": RankBound},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			in := maps.Clone(facts)
			changed := in[test.key]
			test.change(&changed)
			in[test.key] = changed
			before := maps.Clone(in)
			for key, fact := range before {
				if fact.BlockedBy != nil {
					fact.BlockedBy = append([]string{}, fact.BlockedBy...)
					before[key] = fact
				}
			}
			keys := []string{"PP-1", "QQ-1", "QQ-2", "PP-2", "PP-3", "NONE-1"}
			got, err := RankEach(keys, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			codes := maps.Clone(test.codes)
			codes["NONE-1"] = RankInputMissing
			requireEachSources(t, got, test.sources, codes)
			if !reflect.DeepEqual(in, before) {
				t.Fatal("RankEach changed its recorded facts")
			}
		})
	}
	t.Run("mismatched fact identity is a caller error", func(t *testing.T) {
		in := maps.Clone(facts)
		wrong := in["QQ-2"]
		wrong.Own.Issue = "QQ-99"
		in["QQ-2"] = wrong
		if got, err := RankEach([]string{"PP-1"}, in, nil); err == nil || len(got.Ranked) != 0 {
			t.Fatalf("RankEach = %+v, error = %v, want a caller error and no rank", got, err)
		}
	})
}

func requireEachSources(t *testing.T, each Each, sources, codes map[string]string) {
	t.Helper()
	if len(each.Ranked) != len(sources) || len(each.Unread) != len(codes) {
		t.Fatalf("ranked %+v, unread %+v; want sources %v and unread %v", each.Ranked, each.Unread, sources, codes)
	}
	for key, source := range sources {
		if got, ok := each.Ranked[key]; !ok || got.Own.Issue != key || got.Effective.Issue != source {
			t.Fatalf("%s ranks %+v; want its own rank and effective source %s", key, got, source)
		}
	}
	for key, code := range codes {
		if got, ok := each.Unread[key]; !ok || got.Code != code || got.Reason == "" {
			t.Fatalf("%s unread %+v; want %s with a reason", key, got, code)
		}
	}
}
