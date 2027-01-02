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

	"github.com/sjawhar/envoy/dispatchwire/issues"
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
		readSet           issues.RankReadSet
	}{
		{"two unfinished links, stops at done", "CORE-1", "CORE-3", public,
			issues.RankReadSet{Issues: map[string]int64{"CORE-1": 11, "CORE-2": 12, "CORE-3": 13}, Projects: map[string]int64{"CORE": 50}}},
		{"public dependent of another project", "CORE-6", "PUB-1", public,
			issues.RankReadSet{Issues: map[string]int64{"CORE-6": 16, "PUB-1": 31}, Projects: map[string]int64{"CORE": 50, "PUB": 60}}},
		{"a private dependent the caller cannot read lends no rank", "CORE-7", "CORE-7", public,
			issues.RankReadSet{Issues: map[string]int64{"CORE-7": 17}, Projects: map[string]int64{"CORE": 50}}},
		{"a public dependent the caller cannot read lends no rank", "CORE-6", "CORE-6", Readable{projects: []string{"CORE"}},
			issues.RankReadSet{Issues: map[string]int64{"CORE-6": 16}, Projects: map[string]int64{"CORE": 50}}},
		{"a private dependent the caller reads lends its rank", "CORE-7", "PRIV-1", every,
			issues.RankReadSet{Issues: map[string]int64{"CORE-7": 17, "PRIV-1": 41}, Projects: map[string]int64{"CORE": 50, "PRIV": 70}}},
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
			if got.Own.Private || got.Effective.Private != strings.HasPrefix(tc.source, "PRIV-") {
				t.Fatalf("%s ranks %+v, want only a rank of PRIV marked private", tc.key, got)
			}
			answer := BuildAnswer("CORE", nil, starting, nil, nil, loaded)
			if !reflect.DeepEqual(answer.Bands, []issues.RankBand{{Band: All, Returned: []string{}, Starting: starting}}) {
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
		starting, holding := []string{"CORE-7", "CORE-6"}, []string{"CORE-7"}
		loaded, err := Load(t.Context(), snapshot(t, db), "CORE", nil, starting, holding, every)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("Load: unread = %+v, error = %v", loaded.Unread, err)
		}
		answer := BuildAnswer("CORE", nil, starting, holding, []string{"CORE-6"}, loaded)
		want := []issues.RankBand{{Band: All, Returned: []string{}, Starting: []string{"CORE-6", "CORE-7"}}}
		if !reflect.DeepEqual(answer.Bands, want) || answer.First != "CORE-6" ||
			!reflect.DeepEqual(answer.Holders, []issues.RankHolder{{Issue: "CORE-7", BelowFirst: true}}) {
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
	t.Run("a finished issue lends its blocker no rank", func(t *testing.T) {
		each, err := LoadEach(t.Context(), snapshot(t, db), []string{"QQ-2", "PP-3"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, each, map[string]string{"QQ-2": "QQ-2", "PP-3": "HH-1"}, nil)
	})
	t.Run("a covered private issue is read", func(t *testing.T) {
		each, err := LoadEach(t.Context(), snapshot(t, db), []string{"HH-1"}, func(project string, private bool) bool { return project == "HH" })
		if err != nil {
			t.Fatal(err)
		}
		requireRanks(t, each, map[string]string{"HH-1": "HH-1"}, nil)
	})
	t.Run("a closure past the bound leaves only its own key unread", func(t *testing.T) {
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

func TestReadOpenRanks(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility, last_seq) values
		  ('PP', 'P', 'alice', 'public', 50), ('QQ', 'Q', 'alice', 'public', 60), ('HH', 'Hidden', 'alice', 'private', 70),
		  ('MANY', 'Many', 'alice', 'public', 80), ('NONE', 'None', 'alice', 'public', 90);
		insert into issues (key, project_key, number, title, created_by, rank, status, closed_at, last_seq) values
		  ('PP-1', 'PP', 1, 'two links down', '{"kind":"user","id":"alice"}', 'y', 'todo', null, 11),
		  ('PP-2', 'PP', 2, 'one link down', '{"kind":"user","id":"alice"}', 'x', 'backlog', null, 12),
		  ('PP-3', 'PP', 3, 'top', '{"kind":"user","id":"alice"}', 'b', 'triage', null, 13),
		  ('PP-4', 'PP', 4, 'blocks a hidden issue', '{"kind":"user","id":"alice"}', 'm', 'icebox', null, 14),
		  ('PP-5', 'PP', 5, 'done', '{"kind":"user","id":"alice"}', 'a', 'done', now(), 15),
		  ('PP-6', 'PP', 6, 'cycle', '{"kind":"user","id":"alice"}', 'c', 'todo', null, 16),
		  ('QQ-1', 'QQ', 1, 'cycle', '{"kind":"user","id":"alice"}', 'd', 'todo', null, 21),
		  ('HH-1', 'HH', 1, 'hidden', '{"kind":"user","id":"alice"}', 'a', 'todo', null, 31);
		insert into issue_links (issue_key, kind, target_key) values
		  ('PP-2', 'blocked_by', 'PP-1'), ('PP-3', 'blocked_by', 'PP-2'), ('HH-1', 'blocked_by', 'PP-4'),
		  ('PP-6', 'blocked_by', 'QQ-1'), ('QQ-1', 'blocked_by', 'PP-6');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'MANY-' || n, 'MANY', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad((9000 - n)::text, 8, '0')
		from generate_series(1, 2001) n;
	`)
	outside := ReadableBy([]string{"PP", "QQ", "MANY", "NONE"})
	for _, tc := range []struct {
		name     string
		readable Readable
		limit    int
		order    []issues.PlacedIssue
		unread   []issues.UnreadIssue
		readSet  issues.RankReadSet
	}{
		{"each open issue, and no rank of a hidden one", outside, MaxClosure,
			[]issues.PlacedIssue{{Issue: "PP-3", Rank: 1}, {Issue: "PP-2", Rank: 2}, {Issue: "PP-1", Rank: 3}, {Issue: "PP-4", Rank: 4}},
			[]issues.UnreadIssue{{Issue: "PP-6", RankUnread: issues.RankUnread{Code: RankBound, Reason: cycleReason}}},
			issues.RankReadSet{Issues: map[string]int64{"PP-1": 11, "PP-2": 12, "PP-3": 13, "PP-4": 14, "PP-6": 16, "QQ-1": 21},
				Projects: map[string]int64{"PP": 50, "QQ": 60}}},
		{"a hidden issue that the caller reads lends its rank", ReadableBy([]string{"PP", "QQ", "HH"}), MaxClosure,
			[]issues.PlacedIssue{{Issue: "PP-4", Rank: 1}, {Issue: "PP-3", Rank: 2}, {Issue: "PP-2", Rank: 3}, {Issue: "PP-1", Rank: 4}},
			[]issues.UnreadIssue{{Issue: "PP-6", RankUnread: issues.RankUnread{Code: RankBound, Reason: cycleReason}}},
			issues.RankReadSet{Issues: map[string]int64{"PP-1": 11, "PP-2": 12, "PP-3": 13, "PP-4": 14, "PP-6": 16, "QQ-1": 21, "HH-1": 31},
				Projects: map[string]int64{"PP": 50, "QQ": 60, "HH": 70}}},
		{"a closure past the bound leaves only its own issue unread", outside, 1,
			[]issues.PlacedIssue{{Issue: "PP-3", Rank: 1}, {Issue: "PP-2", Rank: 2}, {Issue: "PP-4", Rank: 3}},
			[]issues.UnreadIssue{{Issue: "PP-1", RankUnread: issues.RankUnread{Code: RankBound, Reason: closureBoundReason}}, {Issue: "PP-6", RankUnread: issues.RankUnread{Code: RankBound, Reason: closureBoundReason}}},
			issues.RankReadSet{Issues: map[string]int64{"PP-2": 12, "PP-3": 13, "PP-4": 14}, Projects: map[string]int64{"PP": 50}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open, err := readOpenRanks(t.Context(), snapshot(t, db), "PP", tc.readable, tc.limit, MaxOpenRankReads)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(open.Order, tc.order) || !slices.Equal(open.Unread, tc.unread) {
				t.Errorf("the open ranks are %+v with %+v unread, want %+v with %+v", open.Order, open.Unread, tc.order, tc.unread)
			}
			if !reflect.DeepEqual(open.ReadSet, tc.readSet) {
				t.Errorf("the open ranks read %+v, want %+v", open.ReadSet, tc.readSet)
			}
		})
	}
	t.Run("more open issues than one request for ranks may name", func(t *testing.T) {
		open, err := ReadOpenRanks(t.Context(), snapshot(t, db), "MANY", outside)
		if err != nil || len(open.Order) != MaxCandidates+1 || len(open.Unread) != 0 {
			t.Fatalf("%d ranks and %d unread, error %v, want %d ranks", len(open.Order), len(open.Unread), err, MaxCandidates+1)
		}
		if first := open.Order[0]; first != (issues.PlacedIssue{Issue: "MANY-2001", Rank: 1}) {
			t.Errorf("the first is %+v, want MANY-2001", first)
		}
	})
	t.Run("a project with no open issue", func(t *testing.T) {
		open, err := ReadOpenRanks(t.Context(), snapshot(t, db), "NONE", outside)
		if err != nil || open.Order == nil || len(open.Order) != 0 || open.Unread == nil || len(open.Unread) != 0 {
			t.Fatalf("the open ranks are %+v, error %v, want two empty lists", open, err)
		}
	})
}

type closureReads struct {
	pgx.Tx
	made int
}

func (tx *closureReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "closure(key)") {
		tx.made++
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestReadOpenRanksStopsAtItsReadsAndNamesEveryOpenIssue(t *testing.T) {
	db := storetest.Open(t)
	const (
		first   = 1000
		refused = 1100
		past    = 1200
	)
	seed(t, db, `
		insert into projects (key, name, default_assignee) values ('WIDE', 'Wide', 'alice'), ('TREE', 'Tree', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'TREE-' || n, 'TREE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', n::text from generate_series(1, 2) n;
		insert into issue_links (issue_key, kind, target_key) values ('TREE-2', 'blocked_by', 'TREE-1');
	`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'WIDE-' || n, 'WIDE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series($1::int, $2::int - 1) n
	`, first, past)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'TREE-1', 'blocked_by', 'WIDE-' || n from generate_series($1::int, $2::int - 1, 2) n
	`, refused, past)
	readable := ReadableBy([]string{"WIDE", "TREE"})
	for _, tc := range []struct {
		name               string
		reads, made        int
		ordered, notRanked int
	}{
		{"every refused issue is found", 1000, 200, 150, 50},
		{"the reads end first", MaxOpenRankReads, MaxOpenRankReads, 100, 100},
		{"no read but the first", 1, 1, 0, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := &closureReads{Tx: snapshot(t, db)}
			open, err := readOpenRanks(t.Context(), tx, "WIDE", readable, 1, tc.reads)
			if err != nil {
				t.Fatal(err)
			}
			if tx.made > tc.reads || tx.made < tc.made {
				t.Errorf("%d reads were made, want at least %d and at most %d", tx.made, tc.made, tc.reads)
			}
			if len(open.Order) < tc.ordered || len(open.Unread) < tc.notRanked {
				t.Errorf("%d issues have a rank and %d have none, want at least %d and %d", len(open.Order), len(open.Unread), tc.ordered, tc.notRanked)
			}
			named := map[string]int{}
			for at, placed := range open.Order {
				named[placed.Issue]++
				if placed.Rank != at+1 || at > 0 && placed.Issue <= open.Order[at-1].Issue {
					t.Errorf("%+v stands at place %d after %+v", placed, at+1, open.Order[max(at-1, 0)])
				}
			}
			for _, unread := range open.Unread {
				named[unread.Issue]++
				if want := (issues.RankUnread{Code: RankBound, Reason: closureBoundReason}); unread.RankUnread != want {
					t.Errorf("%s is unread for %+v, want %+v", unread.Issue, unread.RankUnread, want)
				}
			}
			for n := first; n < past; n++ {
				if key := fmt.Sprintf("WIDE-%d", n); named[key] != 1 {
					t.Errorf("%s is named %d times, want once", key, named[key])
				}
			}
			if len(named) != past-first {
				t.Errorf("%d issues are named, want the %d of the project", len(named), past-first)
			}
		})
	}
}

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

func TestLoadDependencyClosureBeyondLimit(t *testing.T) {
	const dependents = 5001
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`)
	seed(t, db, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'CORE-' || n, 'CORE', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int + 1) n
	`, dependents)
	seed(t, db, `
		insert into issue_links (issue_key, kind, target_key)
		select 'CORE-' || n, 'blocked_by', 'CORE-' || (n / 2)
		from generate_series(2, $1::int + 1) n
	`, dependents)
	if err := testdb.ExecSetupMaintenance(t.Context(), db.Pool, `analyze issues, issue_links`); err != nil {
		t.Fatalf("analyze the dependency fixture: %v", err)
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

func TestADecisionKeysRevisionsByIssueAndProject(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee) values ('INF', 'Infra', 'alice'), ('OTH', 'Other', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, priority) values
		  ('INF-1', 'INF', 1, 'subject', '{"kind":"user","id":"alice"}', 'a', 2),
		  ('OTH-1', 'OTH', 1, 'dependent', '{"kind":"user","id":"alice"}', 'a', 0);
		insert into issue_links (issue_key, kind, target_key) values ('OTH-1', 'blocked_by', 'INF-1')`)
	read := func() issues.RankReadSet {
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

func TestAnInputWithNoRevisionRowReadsRevisionZero(t *testing.T) {
	db := storetest.Open(t)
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

func TestAProjectThatTheTransactionsReaderDoesNotSeeIsNotFound(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`)
	requests := storetest.Request(t, db).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	readable := ReadableBy([]string{"PUB", "PRIV"})
	if seen, err := Load(ctx, tx, "PUB", nil, nil, nil, readable); err != nil || seen.Unread != nil {
		t.Fatalf("load of a project that the reader sees: %+v, %v", seen.Unread, err)
	}
	hidden, err := Load(ctx, tx, "PRIV", nil, nil, nil, readable)
	if err != nil || hidden.Unread == nil || hidden.Unread.Code != RankInputMissing {
		t.Fatalf("load of a project that the reader does not see: %+v, %v, want %s", hidden.Unread, err, RankInputMissing)
	}
}
