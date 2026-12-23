package deliveryrank

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestReadableByUsesTheExactVisibleProjects(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		projects []string
		want     []bool
	}{
		{"empty", nil, []bool{false, false, false}},
		{"exact set", []string{"CORE", "PRIV"}, []bool{true, true, false}},
	} {
		t.Run(test.name, func(t *testing.T) {
			readable := ReadableBy(test.projects)
			for i, project := range []string{"CORE", "PRIV", "PUB"} {
				if got := readable.Covers(project); got != test.want[i] {
					t.Errorf("Covers(%s) = %t, want %t", project, got, test.want[i])
				}
			}
		})
	}
}

// TestLoad reads a chain of CORE whose link to the done CORE-4 ends it, and two CORE issues that
// an issue of another project, public and private, is blocked by. Each read takes its inputs only
// from the projects its Readable names. The priorities would order the line the other way round;
// they do not order it.
func TestLoad(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility, last_seq) values
		  ('CORE', 'Core', 'alice', 'public', 50), ('PUB', 'Public', 'alice', 'public', 60),
		  ('PRIV', 'Private', 'alice', 'private', 70);
		insert into issues (key, project_key, number, title, created_by, rank, priority, status, closed_at, last_seq) values
		  ('CORE-1', 'CORE', 1, 'prerequisite', '{"kind":"user","id":"alice"}', 'k', 0, 'todo', null, 11),
		  ('CORE-2', 'CORE', 2, 'middle', '{"kind":"user","id":"alice"}', 'j', null, 'todo', null, 12),
		  ('CORE-3', 'CORE', 3, 'highest unfinished dependent', '{"kind":"user","id":"alice"}', 'c', null, 'todo', null, 13),
		  ('CORE-4', 'CORE', 4, 'done dependent', '{"kind":"user","id":"alice"}', 'b', null, 'done', now(), 14),
		  ('CORE-5', 'CORE', 5, 'beyond the done dependent', '{"kind":"user","id":"alice"}', 'a', null, 'todo', null, 15),
		  ('CORE-6', 'CORE', 6, 'prerequisite of a public issue', '{"kind":"user","id":"alice"}', 'p', 3, 'todo', null, 16),
		  ('CORE-7', 'CORE', 7, 'prerequisite of a private issue', '{"kind":"user","id":"alice"}', 'q', 0, 'todo', null, 17),
		  ('PUB-1', 'PUB', 1, 'public dependent', '{"kind":"user","id":"alice"}', 'd', null, 'todo', null, 31),
		  ('PRIV-1', 'PRIV', 1, 'private dependent', '{"kind":"user","id":"alice"}', 'e', null, 'todo', null, 41);
		insert into issue_links (issue_key, kind, target_key) values
		  ('CORE-2', 'blocked_by', 'CORE-1'), ('CORE-3', 'blocked_by', 'CORE-2'),
		  ('CORE-4', 'blocked_by', 'CORE-3'), ('CORE-5', 'blocked_by', 'CORE-4'),
		  ('PUB-1', 'blocked_by', 'CORE-6'), ('PRIV-1', 'blocked_by', 'CORE-7');
	`)
	every := Readable{projects: []string{"CORE", "PRIV", "PUB"}}
	public := Readable{projects: []string{"CORE", "PUB"}}
	for _, tc := range []struct {
		name, key, source string
		readable          Readable
		readSet           ReadSet
	}{
		{"two unfinished links, stops at done", "CORE-1", "CORE-3", public,
			ReadSet{map[string]int64{"CORE-1": 11, "CORE-2": 12, "CORE-3": 13}, map[string]int64{"CORE": 50}}},
		{"public dependent of another project", "CORE-6", "PUB-1", public,
			ReadSet{map[string]int64{"CORE-6": 16, "PUB-1": 31}, map[string]int64{"CORE": 50, "PUB": 60}}},
		{"a private dependent the caller cannot read lends no rank", "CORE-7", "CORE-7", public,
			ReadSet{map[string]int64{"CORE-7": 17}, map[string]int64{"CORE": 50}}},
		{"a public dependent the caller cannot read lends no rank", "CORE-6", "CORE-6", Readable{projects: []string{"CORE"}},
			ReadSet{map[string]int64{"CORE-6": 16}, map[string]int64{"CORE": 50}}},
		{"a private dependent the caller reads lends its rank", "CORE-7", "PRIV-1", every,
			ReadSet{map[string]int64{"CORE-7": 17, "PRIV-1": 41}, map[string]int64{"CORE": 50, "PRIV": 70}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			starting := []string{tc.key}
			loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, tc.readable)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
			}
			got := loaded.ranked[tc.key]
			if got.Own.Issue != tc.key || got.Effective.Issue != tc.source {
				t.Fatalf("%s ranks %+v, want its own rank and the effective rank of %s", tc.key, got, tc.source)
			}
			// Only PRIV is private here, and the load marks each rank of it so, whoever reads.
			if got.Own.Private || got.Effective.Private != strings.HasPrefix(tc.source, "PRIV-") {
				t.Fatalf("%s ranks %+v, want only a rank of PRIV marked private", tc.key, got)
			}
			answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
			if !reflect.DeepEqual(answer.Bands, []BandEntries{{All, []string{}, starting}}) {
				t.Fatalf("got bands %v, want the one band all", answer.Bands)
			}
			if !maps.Equal(answer.ReadSet.Issues, tc.readSet.Issues) || !maps.Equal(answer.ReadSet.Projects, tc.readSet.Projects) {
				t.Fatalf("read set = %+v, want %+v", answer.ReadSet, tc.readSet)
			}
		})
	}
	t.Run("a project the caller cannot read answers as one that does not exist", func(t *testing.T) {
		tx := snapshot(t, db)
		hidden, err := Load(t.Context(), tx, "PRIV", nil, []string{"PRIV-1"}, nil, public)
		if err != nil {
			t.Fatal(err)
		}
		missing, err := Load(t.Context(), tx, "NONE", nil, []string{"NONE-1"}, nil, public)
		if err != nil {
			t.Fatal(err)
		}
		if hidden.Unread == nil || hidden.Unread.Code != RankInputMissing || !reflect.DeepEqual(hidden, missing) {
			t.Fatalf("unreadable project: %+v; missing project: %+v; want one %s answer", hidden, missing, RankInputMissing)
		}
	})
	t.Run("priority does not order the line", func(t *testing.T) {
		// CORE-7 is P0 and CORE-6 P3. CORE-6 inherits PUB-1's place d, above the place e that
		// CORE-7 inherits from PRIV-1.
		starting, holding := []string{"CORE-7", "CORE-6"}, []string{"CORE-7"}
		loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, holding, every)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
		}
		answer := BuildAnswer("CORE", nil, starting, holding, []string{"CORE-6"}, loaded)
		want := []BandEntries{{All, []string{}, []string{"CORE-6", "CORE-7"}}}
		if !reflect.DeepEqual(answer.Bands, want) || answer.First != "CORE-6" ||
			!reflect.DeepEqual(answer.Holders, []Holder{{Issue: "CORE-7", BelowFirst: true}}) {
			t.Fatalf("answer %+v, want bands %+v and the P0 holder below CORE-6", answer, want)
		}
	})
	t.Run("wrong project and absent key", func(t *testing.T) {
		returned, starting := []string{"PUB-1", "CORE-1"}, []string{"CORE-999"}
		loaded, err := Load(t.Context(), snapshot(t, db), "CORE", returned, starting, nil, public)
		if err != nil {
			t.Fatal(err)
		}
		answer := BuildAnswer("CORE", returned, starting, nil, nil, loaded)
		assertUnread(t, answer, RankInputMissing)
		if want := "one or more requested issues were not found in the requested project"; answer.Unread.Reason != want {
			t.Fatalf("unread reason = %q, want %q", answer.Unread.Reason, want)
		}
	})
	t.Run("closure counts unique issues and refuses above limit", func(t *testing.T) {
		seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ('CORE-3', 'blocked_by', 'CORE-1')`)
		holding := []string{"CORE-1"}
		tx := snapshot(t, db)
		atLimit, err := load(t.Context(), tx, "CORE", nil, nil, holding, public, 2)
		if err != nil || atLimit.Unread != nil {
			t.Fatalf("two closure issues through three links: unread = %+v, error = %v", atLimit.Unread, err)
		}
		pastLimit, err := load(t.Context(), tx, "CORE", nil, nil, holding, public, 1)
		if err != nil {
			t.Fatal(err)
		}
		assertUnread(t, BuildAnswer("CORE", nil, nil, holding, nil, pastLimit), RankBound)
	})
}

// TestLoadAcross reads issues of the projects AA, BB and CC and of the private project HH. In the
// one board order AA-1 sits between BB-1 and BB-2. AA-2 and BB-3 share one board rank string, and
// BB-3 was made first, though AA-2's key sorts first. BB-4, at the top, is blocked by AA-3, which is
// blocked by CC-1, which is blocked by AA-4, three links down. BB-5 is blocked by the done AA-5,
// which is blocked by CC-2. HH-1, above BB-1, is blocked by BB-7, below AA-1. BB-8, near the top, is
// blocked by HH-2, which is blocked by AA-6, below AA-1.
func TestLoadAcross(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility, last_seq) values
		  ('AA', 'A', 'alice', 'public', 1), ('BB', 'B', 'alice', 'public', 2), ('CC', 'C', 'alice', 'public', 3),
		  ('HH', 'Hidden', 'alice', 'private', 800004123);
		insert into issues (key, project_key, number, title, created_by, rank, status, closed_at, created_at, last_seq) values
		  ('AA-1', 'AA', 1, 'a1', '{"kind":"user","id":"alice"}', 'm', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('BB-1', 'BB', 1, 'b1', '{"kind":"user","id":"alice"}', 'f', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('BB-2', 'BB', 2, 'b2', '{"kind":"user","id":"alice"}', 't', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('AA-2', 'AA', 2, 'a2', '{"kind":"user","id":"alice"}', 'q', 'todo', null, '2026-12-01T09:05:00Z', 1),
		  ('BB-3', 'BB', 3, 'b3', '{"kind":"user","id":"alice"}', 'q', 'todo', null, '2026-12-01T09:01:00Z', 1),
		  ('BB-4', 'BB', 4, 'top', '{"kind":"user","id":"alice"}', 'a', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('AA-3', 'AA', 3, 'one link down', '{"kind":"user","id":"alice"}', 'x', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('CC-1', 'CC', 1, 'two links down', '{"kind":"user","id":"alice"}', 'y', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('AA-4', 'AA', 4, 'three links down', '{"kind":"user","id":"alice"}', 'z', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('BB-5', 'BB', 5, 'top of a broken chain', '{"kind":"user","id":"alice"}', 'b', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('AA-5', 'AA', 5, 'done link end', '{"kind":"user","id":"alice"}', 'v', 'done', now(), '2026-12-01T09:00:00Z', 1),
		  ('CC-2', 'CC', 2, 'beyond the done link end', '{"kind":"user","id":"alice"}', 'w', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('BB-7', 'BB', 7, 'prerequisite of a hidden issue', '{"kind":"user","id":"alice"}', 'u', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('HH-1', 'HH', 1, 'Hidden dependent', '{"kind":"user","id":"alice"}', 'c', 'todo', null, '2026-12-01T09:00:00Z', 800005123),
		  ('BB-8', 'BB', 8, 'top of a chain through a hidden issue', '{"kind":"user","id":"alice"}', 'd', 'todo', null, '2026-12-01T09:00:00Z', 1),
		  ('HH-2', 'HH', 2, 'Hidden middle', '{"kind":"user","id":"alice"}', 'n', 'todo', null, '2026-12-01T09:00:00Z', 800006123),
		  ('AA-6', 'AA', 6, 'foot of a chain through a hidden issue', '{"kind":"user","id":"alice"}', 'r', 'todo', null, '2026-12-01T09:00:00Z', 1);
		insert into issue_links (issue_key, kind, target_key) values
		  ('BB-4', 'blocked_by', 'AA-3'), ('AA-3', 'blocked_by', 'CC-1'), ('CC-1', 'blocked_by', 'AA-4'),
		  ('BB-5', 'blocked_by', 'AA-5'), ('AA-5', 'blocked_by', 'CC-2'), ('HH-1', 'blocked_by', 'BB-7'),
		  ('BB-8', 'blocked_by', 'HH-2'), ('HH-2', 'blocked_by', 'AA-6');
	`)
	public := Readable{projects: []string{"AA", "BB", "CC"}}
	readsHH := Readable{projects: []string{"AA", "BB", "CC", "HH"}}
	for _, tc := range []struct {
		name     string
		keys     []string
		readable Readable
		want     Across
	}{
		{"one order across projects", []string{"AA-1", "BB-2", "BB-1"}, public,
			wantAcross(OrderEntry{Issue: "BB-1"}, OrderEntry{Issue: "AA-1"}, OrderEntry{Issue: "BB-2"})},
		{"one board rank string, earlier creation first whatever the keys", []string{"AA-2", "BB-3"}, public,
			wantAcross(OrderEntry{Issue: "BB-3"}, OrderEntry{Issue: "AA-2"})},
		{"three links down inherits the top's rank across projects", []string{"BB-1", "AA-4", "CC-1"}, public,
			wantAcross(
				OrderEntry{Issue: "CC-1", Inherits: true, RankSource: "BB-4",
					RankChain: []RankLink{{"BB-4", "AA-3"}, {"AA-3", "CC-1"}}, RankInputs: []string{"AA-3", "BB-4"}},
				OrderEntry{Issue: "AA-4", Inherits: true, RankSource: "BB-4",
					RankChain: []RankLink{{"BB-4", "AA-3"}, {"AA-3", "CC-1"}, {"CC-1", "AA-4"}}, RankInputs: []string{"AA-3", "BB-4", "CC-1"}},
				OrderEntry{Issue: "BB-1"})},
		{"a done link end breaks inheritance", []string{"CC-2", "AA-1"}, public,
			wantAcross(OrderEntry{Issue: "AA-1"}, OrderEntry{Issue: "CC-2", DoneBoundary: []string{"AA-5"}})},
		{"a dependent the caller cannot read lends no rank", []string{"AA-1", "BB-7", "BB-1"}, public,
			wantAcross(OrderEntry{Issue: "BB-1"}, OrderEntry{Issue: "AA-1"}, OrderEntry{Issue: "BB-7"})},
		{"a dependent the caller reads lends its rank and its name", []string{"AA-1", "BB-7", "BB-1"}, readsHH,
			wantAcross(OrderEntry{Issue: "BB-7", Inherits: true, RankSource: "HH-1",
				RankChain: []RankLink{{"HH-1", "BB-7"}}, RankInputs: []string{"HH-1"}}, OrderEntry{Issue: "BB-1"}, OrderEntry{Issue: "AA-1"})},
		{"a reader of every project reads the private dependent", []string{"AA-1", "BB-7", "BB-1"}, everyProject,
			wantAcross(OrderEntry{Issue: "BB-7", Inherits: true, RankSource: "HH-1",
				RankChain: []RankLink{{"HH-1", "BB-7"}}, RankInputs: []string{"HH-1"}}, OrderEntry{Issue: "BB-1"}, OrderEntry{Issue: "AA-1"})},
		{"a chain through an issue the caller cannot read lends nothing past it", []string{"AA-6", "AA-1"}, public,
			wantAcross(OrderEntry{Issue: "AA-1"}, OrderEntry{Issue: "AA-6"})},
		{"a chain through an issue the caller reads lends the top's rank", []string{"AA-6", "AA-1"}, readsHH,
			wantAcross(OrderEntry{Issue: "AA-6", Inherits: true, RankSource: "BB-8",
				RankChain: []RankLink{{"BB-8", "HH-2"}, {"HH-2", "AA-6"}}, RankInputs: []string{"BB-8", "HH-2"}}, OrderEntry{Issue: "AA-1"})},
		{"a private issue the caller reads is read", []string{"HH-1", "BB-1"}, readsHH,
			wantAcross(OrderEntry{Issue: "HH-1"}, OrderEntry{Issue: "BB-1"})},
		{"a chain through a public project outside the readable set lends nothing", []string{"AA-4", "BB-1"}, Readable{projects: []string{"AA", "BB"}},
			wantAcross(OrderEntry{Issue: "BB-1"}, OrderEntry{Issue: "AA-4"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := LoadAcross(t.Context(), snapshot(t, db), tc.keys, tc.readable)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("LoadAcross: unread = %+v, error = %v", loaded.Unread, err)
			}
			if got := BuildAcross(tc.keys, loaded); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BuildAcross = %+v, want %+v", got, tc.want)
			}
		})
	}
	t.Run("nothing of an issue the caller cannot read is in the load or the answer", func(t *testing.T) {
		keys := []string{"BB-7", "AA-6"}
		loaded, err := LoadAcross(t.Context(), snapshot(t, db), keys, public)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("LoadAcross: unread = %+v, error = %v", loaded.Unread, err)
		}
		encoded, err := json.Marshal(BuildAcross(keys, loaded))
		if err != nil {
			t.Fatal(err)
		}
		held := fmt.Sprintf("%+v", loaded)
		for _, hidden := range []string{"HH", "800004123", "800005123", "800006123"} {
			if strings.Contains(string(encoded), hidden) || strings.Contains(held, hidden) {
				t.Fatalf("the answer %s or the load %s names %s", encoded, held, hidden)
			}
		}
	})
	t.Run("an issue the caller cannot read answers as one that does not exist", func(t *testing.T) {
		tx := snapshot(t, db)
		hidden, err := LoadAcross(t.Context(), tx, []string{"AA-1", "HH-1"}, public)
		if err != nil {
			t.Fatal(err)
		}
		missing, err := LoadAcross(t.Context(), tx, []string{"AA-1", "NONE-1"}, public)
		if err != nil {
			t.Fatal(err)
		}
		if hidden.Unread == nil || hidden.Unread.Code != RankInputMissing || !reflect.DeepEqual(hidden, missing) {
			t.Fatalf("hidden key: %+v; missing key: %+v; want one %s answer", hidden, missing, RankInputMissing)
		}
		if strings.Contains(hidden.Unread.Reason, "HH") || strings.Contains(hidden.Unread.Reason, "NONE") {
			t.Fatalf("the refusal names a key: %q", hidden.Unread.Reason)
		}
	})
	t.Run("the closure is bounded as the per-project read's", func(t *testing.T) {
		tx := snapshot(t, db)
		if atLimit, err := loadAcross(t.Context(), tx, []string{"AA-4"}, public, 3); err != nil || atLimit.Unread != nil {
			t.Fatalf("three dependents at a limit of three: unread = %+v, error = %v", atLimit.Unread, err)
		}
		pastLimit, err := loadAcross(t.Context(), tx, []string{"AA-4"}, public, 2)
		if err != nil || pastLimit.Unread == nil || pastLimit.Unread.Code != RankBound {
			t.Fatalf("three dependents at a limit of two: unread = %+v, error = %v, want %s", pastLimit.Unread, err, RankBound)
		}
		if got := BuildAcross([]string{"AA-4"}, pastLimit); got.Order != nil || got.Unread != pastLimit.Unread {
			t.Fatalf("BuildAcross = %+v, want only the unread result", got)
		}
	})
}

// TestLoadEach reads the rank of each key on its own. PP-1, at the top, is blocked by QQ-1, which
// is blocked by PP-2, so both inherit PP-1's rank across projects. The done QQ-2, high on the
// board, is blocked by PP-3 and lends it nothing. QQ-3 and PP-4 block each other: a cycle, which
// Dispatch's writes refuse but a row can still hold. HH-1 is of the private project HH.
func TestLoadEach(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility) values
		  ('PP', 'P', 'alice', 'public'), ('QQ', 'Q', 'alice', 'public'), ('HH', 'Hidden', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank, status, closed_at) values
		  ('PP-1', 'PP', 1, 'top', '{"kind":"user","id":"alice"}', 'b', 'todo', null),
		  ('QQ-1', 'QQ', 1, 'one link down', '{"kind":"user","id":"alice"}', 'x', 'todo', null),
		  ('PP-2', 'PP', 2, 'two links down', '{"kind":"user","id":"alice"}', 'y', 'todo', null),
		  ('QQ-2', 'QQ', 2, 'done dependent', '{"kind":"user","id":"alice"}', 'a', 'done', now()),
		  ('PP-3', 'PP', 3, 'prerequisite of a done issue', '{"kind":"user","id":"alice"}', 'm', 'todo', null),
		  ('QQ-3', 'QQ', 3, 'cycle', '{"kind":"user","id":"alice"}', 'c', 'todo', null),
		  ('PP-4', 'PP', 4, 'cycle', '{"kind":"user","id":"alice"}', 'd', 'todo', null),
		  ('HH-1', 'HH', 1, 'hidden', '{"kind":"user","id":"alice"}', 'e', 'todo', null);
		insert into issue_links (issue_key, kind, target_key) values
		  ('PP-1', 'blocked_by', 'QQ-1'), ('QQ-1', 'blocked_by', 'PP-2'), ('QQ-2', 'blocked_by', 'PP-3'),
		  ('QQ-3', 'blocked_by', 'PP-4'), ('PP-4', 'blocked_by', 'QQ-3'), ('HH-1', 'blocked_by', 'PP-3');
	`)
	// requireRanks fails the test unless each holds exactly the keys of sources, each at its own
	// rank and the effective rank of its source, and exactly the unread keys of codes.
	requireRanks := func(t *testing.T, each Each, sources, codes map[string]string) {
		t.Helper()
		if len(each.Ranked) != len(sources) || len(each.Unread) != len(codes) {
			t.Fatalf("ranked %+v, unread %+v; want ranks of %v and unread %v", each.Ranked, each.Unread, sources, codes)
		}
		for key, source := range sources {
			if got, ok := each.Ranked[key]; !ok || got.Own.Issue != key || got.Effective.Issue != source {
				t.Fatalf("%s ranks %+v; want its own rank and the effective rank of %s", key, got, source)
			}
		}
		for key, code := range codes {
			if got, ok := each.Unread[key]; !ok || got.Code != code || got.Reason == "" || strings.Contains(got.Reason, key) {
				t.Fatalf("%s unread %+v; want %s with a reason that names no key", key, got, code)
			}
		}
	}
	t.Run("each key answers on its own", func(t *testing.T) {
		each, err := LoadEach(t.Context(), snapshot(t, db), []string{"QQ-1", "PP-2", "PP-3", "QQ-3", "NONE-1", "HH-1"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, each, map[string]string{"QQ-1": "PP-1", "PP-2": "PP-1", "PP-3": "HH-1"},
			map[string]string{"QQ-3": RankBound, "NONE-1": RankInputMissing, "HH-1": RankInputMissing})
		if got := each.Unread["QQ-3"].Reason; got != cycleReason {
			t.Fatalf("QQ-3's reason = %q, want the cycle", got)
		}
	})
	t.Run("a covered private issue is read", func(t *testing.T) {
		each, err := LoadEach(t.Context(), snapshot(t, db), []string{"HH-1"}, func(project string, private bool) bool { return project == "HH" })
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, each, map[string]string{"HH-1": "HH-1"}, nil)
	})
	t.Run("a closure past the bound leaves only its own key unread", func(t *testing.T) {
		// Together the two keys' closure holds QQ-1 and PP-1; PP-2's own closure holds both, and
		// QQ-1's only PP-1.
		tx := snapshot(t, db)
		keys := []string{"PP-2", "QQ-1"}
		atLimit, err := loadEach(t.Context(), tx, keys, nil, 2)
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, atLimit, map[string]string{"PP-2": "PP-1", "QQ-1": "PP-1"}, nil)
		pastLimit, err := loadEach(t.Context(), tx, keys, nil, 1)
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, pastLimit, map[string]string{"QQ-1": "PP-1"}, map[string]string{"PP-2": RankBound})
		if got := pastLimit.Unread["PP-2"].Reason; got != closureBoundReason {
			t.Fatalf("PP-2's reason = %q, want the closure's bound", got)
		}
	})
	t.Run("too many keys is a caller error", func(t *testing.T) {
		if _, err := LoadEach(t.Context(), nil, make([]string, MaxCandidates+1), nil); !errors.Is(err, ErrTooManyCandidates) {
			t.Fatalf("LoadEach: error = %v, want caller error", err)
		}
	})
}

// TestLoadLongDependencyPathsAndCycles reads a chain of 40 links, whose last dependent is the
// highest issue, and the same chain closed into a cycle.
func TestLoadLongDependencyPathsAndCycles(t *testing.T) {
	const links = 40
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Chain ' || n, '{"kind":"user","id":"alice"}', lpad((1000 - n)::text, 8, '0')
		from generate_series(1, $1::int + 1) n
	`, links)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'CORE-' || (n + 1), 'blocked_by', 'CORE-' || n
		from generate_series(1, $1::int) n
	`, links)
	starting := []string{"CORE-1"}
	loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, Readable{projects: []string{"CORE"}})
	if err != nil {
		t.Fatal(err)
	}
	answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
	if answer.Unread != nil || len(answer.ReadSet.Issues) != links+1 || loaded.ranked["CORE-1"].Effective.Issue != "CORE-41" {
		t.Fatalf("unread = %+v, issue count = %d, rank %+v; want a decision with %d issues and the rank of CORE-41",
			answer.Unread, len(answer.ReadSet.Issues), loaded.ranked["CORE-1"], links+1)
	}
	across, err := LoadAcross(t.Context(), snapshot(t, db), starting, Readable{projects: []string{"CORE"}})
	if err != nil {
		t.Fatal(err)
	}
	want := OrderEntry{Issue: "CORE-1", Inherits: true, RankSource: "CORE-41"}
	for n := links + 1; n > 1; n-- {
		key := fmt.Sprintf("CORE-%d", n)
		want.RankChain = append(want.RankChain, RankLink{Issue: key, BlockedBy: fmt.Sprintf("CORE-%d", n-1)})
		want.RankInputs = append(want.RankInputs, key)
	}
	slices.Sort(want.RankInputs)
	if got, expected := BuildAcross(starting, across), wantAcross(want); !reflect.DeepEqual(got, expected) {
		t.Fatalf("long-chain answer = %+v, want %+v", got, expected)
	}

	seed(t, db, `insert into issue_links (issue_key, kind, target_key) values ('CORE-1', 'blocked_by', 'CORE-41')`)
	loaded, err = Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, Readable{projects: []string{"CORE"}})
	if err != nil {
		t.Fatal(err)
	}
	answer = BuildAnswer("CORE", nil, starting, nil, nil, loaded)
	assertUnread(t, answer, RankBound)
	if strings.Contains(answer.Unread.Reason, "CORE-") {
		t.Fatalf("the cycle refusal names an input: %q", answer.Unread.Reason)
	}
	across, err = LoadAcross(t.Context(), snapshot(t, db), starting, Readable{projects: []string{"CORE"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := BuildAcross(starting, across); got.Unread == nil || got.Unread.Code != RankBound || got.Order != nil {
		t.Fatalf("cycle answer = %+v, want only unread %s", got, RankBound)
	}
}

func TestLoadDependencyChainBeyondClosureLimit(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Chain ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
	`, MaxClosure+2)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'CORE-' || (n + 1), 'blocked_by', 'CORE-' || n
		from generate_series(1, $1::int) n
	`, MaxClosure+1)
	// Autovacuum gives a production table its statistics. Without them the planner reads the
	// recursive closure of this chain with a plan that runs past the role's default
	// statement_timeout, which the read under test keeps.
	if err := testdb.ExecSetupMaintenance(t.Context(), db.Pool, `analyze issues, issue_links`); err != nil {
		t.Fatalf("analyze the chain: %v", err)
	}

	starting := []string{"CORE-1"}
	loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, nil, Readable{projects: []string{"CORE"}})
	if err != nil {
		t.Fatal(err)
	}
	answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
	assertUnread(t, answer, RankBound)
	if got := answer.Unread.Reason; got != "the dependency closure exceeds the delivery rank issue limit" {
		t.Fatalf("closure refusal reason = %q, want the issue limit reason", got)
	}
}

func TestLoadCandidateLimit(t *testing.T) {
	t.Run("combined count is checked before the database read", func(t *testing.T) {
		loaded, err := Load(t.Context(), nil, "CORE", make([]string, MaxCandidates), nil, []string{"CORE-1"}, Readable{})
		if !errors.Is(err, ErrTooManyCandidates) || loaded.Unread != nil {
			t.Fatalf("Load: unread = %+v, error = %v, want caller error", loaded.Unread, err)
		}
	})
	t.Run("an order across projects is checked before the database read", func(t *testing.T) {
		loaded, err := LoadAcross(t.Context(), nil, make([]string, MaxCandidates+1), Readable{})
		if !errors.Is(err, ErrTooManyCandidates) || loaded.Unread != nil {
			t.Fatalf("LoadAcross: unread = %+v, error = %v, want caller error", loaded.Unread, err)
		}
	})
}

func assertUnread(t *testing.T, answer Answer, code string) {
	t.Helper()
	if answer.Unread == nil || answer.Unread.Code != code || answer.Unread.Reason == "" ||
		answer.Bands != nil || answer.First != "" || answer.Holders != nil || answer.ReadSet.Issues != nil || answer.ReadSet.Projects != nil {
		t.Fatalf("answer = %+v, unread = %+v, want only unread %q", answer, answer.Unread, code)
	}
}

// seed writes a fixture of the rank tests in a transaction of its own with the statement_timeout
// off (storetest.WithoutStatementTimeout): TestLoadDependencyChainBeyondClosureLimit's chain is a
// write of a size no production statement makes, which the role's 30 s default can cut on a loaded
// runner, while the code under test keeps the default.
func seed(t *testing.T, db *store.Store, statement string, args ...any) {
	t.Helper()
	if err := storetest.WithoutStatementTimeout(t.Context(), db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), statement, args...)
		return err
	}); err != nil {
		t.Fatalf("seed rank fixture: %v", err)
	}
}

func snapshot(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

// walkFixture is the walk's projects and issues: REV-1 waits under its parent REV-3, and REV-5,
// above REV-2 on the board, waits on REV-2, lending its rank to it.
const walkFixture = `insert into projects (key, name, default_assignee) values ('REV', 'Revision', 'alice'), ('OTH', 'Other', 'alice');
	insert into project_rank_orders (project_key, rank_order) values ('REV', 'priority_first');
	insert into issues (key, project_key, number, title, created_by, rank, priority, status) values
	  ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'b', null, 'todo'),
	  ('REV-2', 'REV', 2, 'other candidate', '{"kind":"user","id":"alice"}', 'c', 2, 'todo'),
	  ('REV-3', 'REV', 3, 'parent', '{"kind":"user","id":"alice"}', 'd', 1, 'todo'),
	  ('REV-4', 'REV', 4, 'another parent', '{"kind":"user","id":"alice"}', 'e', 3, 'todo'),
	  ('REV-5', 'REV', 5, 'dependent lender', '{"kind":"user","id":"alice"}', 'a5', 0, 'todo'),
	  ('OTH-1', 'OTH', 1, 'dependent elsewhere', '{"kind":"user","id":"alice"}', 'a', 0, 'todo');
	update issues set parent_key = 'REV-3' where key = 'REV-1';
	insert into issue_links (issue_key, kind, target_key) values ('REV-5', 'blocked_by', 'REV-2')`

// walkRankColumns walks every column of the tables the load reads: the issues, the projects and
// the rank setting (TestEveryRankInputAdvancesItsRevision). It changes each column on a fixture
// and loads the decision's inputs before and after. A change that moves what the load orders by
// must advance the revision of the issue or the project it changed. A blocked_by link added and
// removed, from each of its two issues, must advance its dependent's. The walk must see rank,
// status and visibility move the inputs, so a walk that changes nothing fails. Priority, parent_key
// and the rank setting move no input of this release, which orders by board rank alone, and still
// advance the revision of what they changed (keptRevisionInputs).
func walkRankColumns(t *testing.T, db *store.Store) {
	seed(t, db, walkFixture)
	ctx := t.Context()
	// Each table's row the walk changes, and the revision key that row's change must advance.
	where := map[string]string{"issues": "key = 'REV-1'", "projects": "key = 'REV'", "project_rank_orders": "project_key = 'REV'"}
	owner := map[string]string{"issues": "issue REV-1", "projects": "project REV", "project_rank_orders": "project REV"}
	type change struct{ set, where, owner string }
	// A change the load must see, or one its constraints accept: a value the fixture reads, and
	// columns its constraints tie together changed together.
	claim := change{set: `claimed_by = '{"kind":"user","id":"bob"}', claimed_at = now()`}
	tasks := change{set: "tasks_done = 1, tasks_total = 2, tasks_version = 1"}
	changes := map[string]change{
		"issues.parent_key": {set: "parent_key = 'REV-4'"}, "issues.priority": {set: "priority = 0"}, "issues.rank": {set: "rank = 'a0'"},
		// A blocker's status moves the inputs: a finished blocker takes no rank from its dependents.
		"issues.status": {set: "status = 'done'", where: "key = 'REV-2'", owner: "issue REV-2"},
		"issues.number": {set: "number = 1000"}, "issues.created_by": {set: `created_by = '{"kind":"user","id":"bob"}'`},
		"issues.search":     {set: "search = to_tsvector('simple', 'walk')"},
		"issues.claimed_by": claim, "issues.claimed_at": claim,
		"issues.tasks_done": tasks, "issues.tasks_total": tasks, "issues.tasks_version": tasks,
		"projects.visibility": {set: "visibility = 'private'"}, "projects.gated_steps": {set: "gated_steps = array['spec']"},
		"projects.slack_channels":        {set: "slack_channels = array['C0ABCDEF1']"},
		"project_rank_orders.rank_order": {set: "rank_order = 'board_rank_alone'"},
	}
	// A column the walk cannot change on its own, with the reason.
	unchangeable := map[string]string{
		"issues.key":                      "the issue's identity; a new key is another issue",
		"issues.project_key":              "moving an issue between projects is not a write Dispatch makes",
		"issues.created_at":               "the issue's create sets it, and no Dispatch write changes it",
		"projects.key":                    "the project's identity",
		"project_rank_orders.project_key": "the setting's identity",
	}
	read := func(tx pgx.Tx) (Loaded, map[string]int64) {
		t.Helper()
		return readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
	}
	only := func(key string) []string { return []string{key} }
	moved := map[string]bool{}
	for _, column := range rankTableColumns(t, db) {
		name := column.table + "." + column.name
		if _, skip := unchangeable[name]; skip || column.generated {
			continue
		}
		chosen, found := changes[name]
		if !found {
			var value string
			value, found = changeOf(column)
			chosen = change{set: pgx.Identifier{column.name}.Sanitize() + " = " + value}
		}
		if !found {
			t.Errorf("the walk has no change for %s of type %s: give it one, or a reason it cannot change", name, column.kind)
			continue
		}
		if chosen.where == "" {
			chosen.where, chosen.owner = where[column.table], owner[column.table]
		}
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, "update "+column.table+" set "+chosen.set+" where "+chosen.where); err != nil {
				t.Errorf("change %s: %v", name, err)
				return
			}
			after, afterRevisions := read(tx)
			if reflect.DeepEqual(before, after) {
				advanced := advancedKeys(beforeRevisions, afterRevisions)
				if _, kept := keptRevisionInputs[name]; kept {
					if !slices.Equal(advanced, only(chosen.owner)) {
						t.Errorf("a change of %s, which the release before the one board order ranks by, advanced the revisions of %v; want the revision of %s alone",
							name, advanced, chosen.owner)
					}
					return
				}
				// A change that moves no input must not make a current decision stale.
				if len(advanced) != 0 {
					t.Errorf("a change of %s moved none of the load's inputs and advanced the revisions of %v", name, advanced)
				}
				return
			}
			moved[name] = true
			if advanced := advancedKeys(beforeRevisions, afterRevisions); !slices.Equal(advanced, only(chosen.owner)) {
				t.Errorf("a change of %s moved the load's inputs and advanced the revisions of %v; want the revision of %s alone",
					name, advanced, chosen.owner)
			}
		}()
	}
	for _, name := range []string{"issues.rank", "issues.status", "projects.visibility"} {
		if !moved[name] {
			t.Errorf("the walk did not see %s move the load's inputs", name)
		}
	}
	// The subject, at b, lends its rank to REV-4, at e; OTH-1, at a, lends its rank to the subject.
	for _, link := range []struct{ dependent, blocker string }{{"REV-1", "REV-4"}, {"OTH-1", "REV-1"}} {
		name := link.dependent + " blocked_by " + link.blocker
		func() {
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			before, beforeRevisions := read(tx)
			if _, err := tx.Exec(ctx, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, link.dependent, link.blocker); err != nil {
				t.Fatalf("add %s: %v", name, err)
			}
			added, addedRevisions := read(tx)
			dependent := "issue " + link.dependent
			if advanced := advancedKeys(beforeRevisions, addedRevisions); reflect.DeepEqual(before, added) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("adding %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(before, added), advanced, dependent)
			}
			if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = $2`, link.dependent, link.blocker); err != nil {
				t.Fatalf("remove %s: %v", name, err)
			}
			removed, removedRevisions := read(tx)
			if advanced := advancedKeys(addedRevisions, removedRevisions); reflect.DeepEqual(added, removed) || !slices.Equal(advanced, only(dependent)) {
				t.Errorf("removing %s: inputs moved %t, the revisions of %v advanced; want both, the revision of the dependent %s alone",
					name, !reflect.DeepEqual(added, removed), advanced, dependent)
			}
		}()
	}
}

// walkStatuses moves REV-2, which the load reads and which blocks REV-5, which it also reads,
// through the statuses Dispatch writes, one after another (TestEveryRankInputAdvancesItsRevision).
// The load reads of a status only whether it is done (readClosure, the prerequisites, the
// lenders): a move between two unfinished statuses moves no input and advances no revision, and a
// move into or out of done moves the inputs, since a finished blocker takes no rank from its
// dependents, and advances REV-2's revision alone.
func walkStatuses(t *testing.T, db *store.Store) {
	seed(t, db, walkFixture)
	ctx := t.Context()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	for _, step := range []struct {
		status string
		moves  bool
	}{{"in_progress", false}, {"needs_review", false}, {"done", true}, {"todo", true}} {
		before, beforeRevisions := readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
		if _, err := tx.Exec(ctx, `update issues set status = $1 where key = 'REV-2'`, step.status); err != nil {
			t.Fatalf("set REV-2 %s: %v", step.status, err)
		}
		after, afterRevisions := readRankInputs(t, tx, "REV", []string{"REV-1", "REV-2", "REV-4"})
		moved, advanced := !reflect.DeepEqual(before, after), advancedKeys(beforeRevisions, afterRevisions)
		if step.moves && (!moved || !slices.Equal(advanced, []string{"issue REV-2"})) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want both, the revision of issue REV-2 alone",
				step.status, moved, advanced)
		}
		if !step.moves && (moved || len(advanced) != 0) {
			t.Errorf("REV-2 to %s: inputs moved %t, the revisions of %v advanced; want neither", step.status, moved, advanced)
		}
	}
}

// readRankInputs is the load's inputs for starting in project, with the read set and the
// revisions the answer carries cleared, and the revision of every issue and every project.
func readRankInputs(t *testing.T, tx pgx.Tx, project string, starting []string) (Loaded, map[string]int64) {
	t.Helper()
	ctx := t.Context()
	loaded, err := Load(ctx, tx, project, nil, starting, nil, everyProject)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	revisions := map[string]int64{}
	rows, err := tx.Query(ctx, `select 'issue ' || issue_key, revision from delivery_rank_issue_revisions
		union all select 'project ' || project_key, revision from delivery_rank_project_revisions`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		var revision int64
		if err := rows.Scan(&key, &revision); err != nil {
			t.Fatal(err)
		}
		revisions[key] = revision
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	loaded.readSet, loaded.revisions = ReadSet{}, ReadSet{}
	return loaded, revisions
}

// advancedKeys is every key, "issue <key>" or "project <key>", whose revision is greater in after
// than in before, sorted: a change must advance the revision of the issue or project it changed
// (of its dependent for a link change) and of no other, and a change that moves no input none.
func advancedKeys(before, after map[string]int64) []string {
	var advanced []string
	for key, revision := range after {
		if revision > before[key] {
			advanced = append(advanced, key)
		}
	}
	slices.Sort(advanced)
	return advanced
}

// keptRevisionInputs is each column whose change advances the revision of what it changed though
// it moves no input of this release: the release before the one board order ranks by it, and its
// processes serve beside this release until the delivery-rank cutover, so the triggers of
// migrations 20261212070505 and 20261212070554 keep advancing on it.
var keptRevisionInputs = map[string]struct{}{
	"issues.priority": {}, "issues.parent_key": {}, "project_rank_orders.rank_order": {},
}

type rankTableColumn struct {
	table, name, kind string
	generated         bool
}

// rankTableColumns is every column information_schema names for the tables the load reads.
func rankTableColumns(t *testing.T, db *store.Store) []rankTableColumn {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select table_name, column_name, udt_name, is_generated = 'ALWAYS'
		from information_schema.columns
		where table_schema = current_schema() and table_name in ('issues', 'projects', 'project_rank_orders')
		order by table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rankTableColumn, error) {
		var column rankTableColumn
		err := row.Scan(&column.table, &column.name, &column.kind, &column.generated)
		return column, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("information_schema named no column of the rank tables")
	}
	return columns
}

// changeOf is a change of a column by its type alone.
func changeOf(column rankTableColumn) (string, bool) {
	name := pgx.Identifier{column.name}.Sanitize()
	switch column.kind {
	case "text", "varchar", "bpchar":
		return "coalesce(" + name + ", '') || 'z'", true
	case "int2", "int4", "int8", "numeric":
		return "coalesce(" + name + ", 0) + 1", true
	case "bool":
		return "not coalesce(" + name + ", false)", true
	case "timestamptz", "timestamp":
		return "coalesce(" + name + ", now()) + interval '1 day'", true
	case "date":
		return "coalesce(" + name + ", current_date) + 1", true
	case "_text":
		return "array_append(coalesce(" + name + ", '{}'::text[]), 'walk')", true
	case "uuid":
		return "gen_random_uuid()", true
	}
	return "", false
}

// Under the one board order an ancestor's priority is no rank input: a subject with no priority
// of its own under a parent and a grandparent with priorities reads neither of them, and the
// decision carries the subject's revision alone. A priority change on the chain still advances the
// revision of the issue it changed, for the release before the one board order, which ranks by it,
// and moves neither the subject's rank nor any revision the decision carries; nor does a title.
func TestAnAncestorsPriorityIsNoRankInput(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('REV', 'Revision', 'alice')`)
	seed(t, db, `insert into issues (key, project_key, number, title, created_by, rank, priority)
		values ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', null),
		       ('REV-2', 'REV', 2, 'parent', '{"kind":"user","id":"alice"}', 'b', null),
		       ('REV-3', 'REV', 3, 'grandparent', '{"kind":"user","id":"alice"}', 'c', 2)`)
	seed(t, db, `update issues set parent_key = 'REV-2' where key = 'REV-1';
		update issues set parent_key = 'REV-3' where key = 'REV-2'`)
	read := func() Loaded {
		t.Helper()
		loaded, err := Load(t.Context(), snapshot(t, db), "REV", nil, []string{"REV-1"}, nil, Readable{projects: []string{"REV"}})
		if err != nil || loaded.Unread != nil {
			t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
		}
		return loaded
	}
	before := read()
	if got := slices.Sorted(maps.Keys(before.revisions.Issues)); !slices.Equal(got, []string{"REV-1"}) {
		t.Fatalf("the decision carries the revisions of %v, want REV-1's alone: %+v", got, before.revisions)
	}
	for _, change := range []string{
		`update issues set priority = 0 where key = 'REV-3'`,
		`update issues set priority = 1 where key = 'REV-2'`,
		`update issues set title = 'subject renamed' where key = 'REV-1'`,
	} {
		seed(t, db, change)
		after := read()
		if !reflect.DeepEqual(after.ranked, before.ranked) || !maps.Equal(after.revisions.Issues, before.revisions.Issues) {
			t.Fatalf("after %q: rank %+v and revisions %+v, were %+v and %+v; want both unchanged",
				change, after.ranked, after.revisions, before.ranked, before.revisions)
		}
	}
	var advanced int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from delivery_rank_issue_revisions
		where issue_key in ('REV-2', 'REV-3') and revision > 0`).Scan(&advanced); err != nil || advanced != 2 {
		t.Fatalf("revisions advanced on the chain = %d, %v; want REV-2's and REV-3's, for the release before", advanced, err)
	}
}

// A readable, unfinished issue of another project that waits on the subject is read as its
// dependent. The decision keys its revision by issue, and each project's by project.
func TestADecisionKeysRevisionsByIssueAndProject(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('INF', 'Infra', 'alice'), ('OTH', 'Other', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, priority) values
		  ('INF-1', 'INF', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', 2),
		  ('OTH-1', 'OTH', 1, 'dependent', '{"kind":"user","id":"alice"}', 'a', 0);
		insert into issue_links (issue_key, kind, target_key) values ('OTH-1', 'blocked_by', 'INF-1')`)
	read := func() ReadSet {
		t.Helper()
		loaded, err := Load(t.Context(), snapshot(t, db), "INF", nil, []string{"INF-1"}, nil, Readable{projects: []string{"INF", "OTH"}})
		if err != nil || loaded.Unread != nil {
			t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
		}
		return loaded.revisions
	}
	before := read()
	if _, ok := before.Issues["OTH-1"]; !ok {
		t.Fatalf("the decision carries no revision of the dependent OTH-1: %+v", before)
	}
	for _, project := range []string{"INF", "OTH"} {
		if _, ok := before.Projects[project]; !ok {
			t.Fatalf("the decision carries no revision of project %s: %+v", project, before)
		}
	}
	seed(t, db, `update projects set visibility = 'private' where key = 'OTH'`)
	if after := read(); after.Projects["OTH"] <= before.Projects["OTH"] || after.Projects["INF"] != before.Projects["INF"] {
		t.Fatalf("OTH's visibility change: project revisions %+v, were %+v; want OTH's alone advanced", after.Projects, before.Projects)
	}
}

// The answer keeps the sequences the base answered in its read set; the revisions sit beside them.
func TestTheAnswerKeepsItsSequencesBesideTheRevisions(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee, last_seq) values ('REV', 'Revision', 'alice', 40);
		insert into issues (key, project_key, number, title, created_by, rank, priority, last_seq) values
		  ('REV-1', 'REV', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', 2, 7)`)
	seed(t, db, `update issues set rank = 'a0' where key = 'REV-1'`)
	loaded, err := Load(t.Context(), snapshot(t, db), "REV", nil, []string{"REV-1"}, nil, Readable{projects: []string{"REV"}})
	if err != nil || loaded.Unread != nil {
		t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
	}
	answer := BuildAnswer("REV", nil, []string{"REV-1"}, nil, []string{"REV-1"}, loaded)
	if answer.ReadSet.Issues["REV-1"] != 7 || answer.ReadSet.Projects["REV"] != 40 {
		t.Fatalf("read set = %+v, want the sequences 7 and 40", answer.ReadSet)
	}
	if answer.Revisions == nil || answer.Revisions.Issues["REV-1"] != 1 || answer.Revisions.Projects["REV"] != 0 {
		t.Fatalf("revisions = %+v, want REV-1 at 1 and REV at 0", answer.Revisions)
	}
}

// An issue or a project whose rank inputs never changed has no row in the revision tables, and
// the decision carries it at revision 0, present beside its sequence: two candidates and their
// project, none with a row.
func TestAnInputWithNoRevisionRowReadsRevisionZero(t *testing.T) {
	db := storetest.Open(t)
	// Rows written by inserts alone: no update of a rank input runs, so no trigger advances a
	// revision.
	seed(t, db, `insert into projects (key, name, default_assignee) values ('NOR', 'No rows', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, priority) values
		  ('NOR-1', 'NOR', 1, 'one', '{"kind":"user","id":"alice"}', 'a', 1),
		  ('NOR-2', 'NOR', 2, 'two', '{"kind":"user","id":"alice"}', 'b', null)`)
	var rows int
	if err := db.Pool.QueryRow(t.Context(), `select (select count(*) from delivery_rank_issue_revisions)
		+ (select count(*) from delivery_rank_project_revisions)`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("revision rows before the read = %d, %v; want none, the case under test", rows, err)
	}
	loaded, err := Load(t.Context(), snapshot(t, db), "NOR", nil, []string{"NOR-1", "NOR-2"}, nil, Readable{projects: []string{"NOR"}})
	if err != nil || loaded.Unread != nil {
		t.Fatalf("read rank: %v, unread %+v", err, loaded.Unread)
	}
	answer := BuildAnswer("NOR", nil, []string{"NOR-1", "NOR-2"}, nil, []string{"NOR-1", "NOR-2"}, loaded)
	if answer.Revisions == nil {
		t.Fatal("the answer carries no revisions")
	}
	for _, issue := range []string{"NOR-1", "NOR-2"} {
		if revision, present := answer.Revisions.Issues[issue]; !present || revision != 0 {
			t.Errorf("revision of %s = %d, present %t; want 0, present", issue, revision, present)
		}
	}
	if revision, present := answer.Revisions.Projects["NOR"]; !present || revision != 0 {
		t.Errorf("revision of NOR = %d, present %t; want 0, present", revision, present)
	}
}
