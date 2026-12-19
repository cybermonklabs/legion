package deliveryrank

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestLoadAcrossAnswersTheStoredStackLendingOfReadableLayers reads the stack lending the merge
// window completed for AA-1: AA-2's layer #2 of o/r lends to #1, HH-1's layer #3 of o/r
// lends to #8, and BB-1's layer #5 of o/q lends to #4. HH is private and BB is public.
// AA-2 also lends to AA-4, which no read asks for, and nothing lends to AA-3. A read
// answers the lending to its keys alone, and only where it reads both layers' projects.
func TestLoadAcrossAnswersTheStoredStackLendingOfReadableLayers(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility, last_seq) values
		  ('AA', 'A', 'alice', 'public', 1), ('BB', 'B', 'alice', 'public', 1), ('HH', 'Hidden', 'alice', 'private', 800004123);
		insert into issues (key, project_key, number, title, created_by, rank, status, created_at, last_seq) values
		  ('AA-1', 'AA', 1, 'lower layer', '{"kind":"user","id":"alice"}', 'm', 'todo', '2026-12-01T09:00:00Z', 1),
		  ('AA-2', 'AA', 2, 'upper layer', '{"kind":"user","id":"alice"}', 'b', 'todo', '2026-12-01T09:00:00Z', 1),
		  ('AA-3', 'AA', 3, 'lent nothing', '{"kind":"user","id":"alice"}', 'n', 'todo', '2026-12-01T09:00:00Z', 1),
		  ('AA-4', 'AA', 4, 'not asked for', '{"kind":"user","id":"alice"}', 'o', 'todo', '2026-12-01T09:00:00Z', 1),
		  ('BB-1', 'BB', 1, 'upper layer of another project', '{"kind":"user","id":"alice"}', 'c', 'todo', '2026-12-01T09:00:00Z', 1),
		  ('HH-1', 'HH', 1, 'Hidden upper layer', '{"kind":"user","id":"alice"}', 'a', 'todo', '2026-12-01T09:00:00Z', 800005123);
		insert into merge_window_stack_lending
		  (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		  ('o/r', 1, 'AA-1', 2, 'AA-2', 7, 'main', '2026-12-08T15:00:00+02:00'),
		  ('o/r', 1, 'AA-1', 3, 'HH-1', 7, 'main', '2026-12-08T15:00:00+02:00'),
		  ('o/r', 1, 'AA-1', 9, 'AA-2', 8, 'main', '2026-12-08T15:00:00+02:00'),
		  ('o/r', 8, 'AA-1', 3, 'HH-1', 7, 'main', '2026-12-08T15:00:00+02:00'),
		  ('o/q', 4, 'AA-1', 5, 'BB-1', 9, 'trunk', '2026-12-08T13:30:00Z'),
		  ('o/r', 6, 'AA-4', 2, 'AA-2', 8, 'main', '2026-12-08T15:00:00+02:00');
	`)
	pass, other := time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC), time.Date(2026, 12, 8, 13, 30, 0, 0, time.UTC)
	fromAA2 := StackLending{Issue: "AA-1", PullRequest: PullRequestRef{Repository: "o/r", Number: 1},
		Lender: "AA-2", LenderPullRequest: PullRequestRef{Repository: "o/r", Number: 2},
		Stack: StackRef{Repository: "o/r", Number: 7, Trunk: "main"}, PassAt: pass}
	fromHH1 := StackLending{Issue: "AA-1", PullRequest: PullRequestRef{Repository: "o/r", Number: 8},
		Lender: "HH-1", LenderPullRequest: PullRequestRef{Repository: "o/r", Number: 3},
		Stack: StackRef{Repository: "o/r", Number: 7, Trunk: "main"}, PassAt: pass}
	fromBB1 := StackLending{Issue: "AA-1", PullRequest: PullRequestRef{Repository: "o/q", Number: 4},
		Lender: "BB-1", LenderPullRequest: PullRequestRef{Repository: "o/q", Number: 5},
		Stack: StackRef{Repository: "o/q", Number: 9, Trunk: "trunk"}, PassAt: other}
	fromHidden := fromHH1
	fromHidden.PullRequest.Number = 1
	public := Readable{projects: []string{"AA", "BB"}}
	for _, tc := range []struct {
		name     string
		keys     []string
		readable Readable
		want     []StackLending
	}{
		{"a reader of the public projects reads their layers' lending", []string{"AA-3", "AA-1"}, public, []StackLending{fromBB1, fromAA2}},
		{"a reader of the private project chooses its higher-ranked candidate", []string{"AA-1"}, Readable{projects: []string{"AA", "BB", "HH"}}, []StackLending{fromBB1, fromHidden, fromHH1}},
		{"a reader of every project chooses the highest-ranked candidates", []string{"AA-1", "AA-3"}, everyProject, []StackLending{fromBB1, fromHidden, fromHH1}},
		{"a public project outside the readable set lends nothing the read shows", []string{"AA-1"}, Readable{projects: []string{"AA"}}, []StackLending{fromAA2}},
		{"a key nothing lends to reads an empty lending", []string{"AA-3"}, everyProject, []StackLending{}},
		{"no key reads an empty lending", []string{}, everyProject, []StackLending{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := LoadAcross(t.Context(), snapshot(t, db), tc.keys, tc.readable)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("LoadAcross: unread = %+v, error = %v", loaded.Unread, err)
			}
			got := BuildAcross(tc.keys, loaded)
			if got.StackLending == nil || !reflect.DeepEqual(got.StackLending, tc.want) {
				t.Fatalf("stack lending = %#v, want %#v", got.StackLending, tc.want)
			}
			for _, lending := range got.StackLending {
				if lending.PassAt.Location() != time.UTC {
					t.Fatalf("pass_at %s is not in UTC", lending.PassAt)
				}
			}
			if len(got.Order) != len(tc.keys) {
				t.Fatalf("order = %+v, want one entry for each of %v", got.Order, tc.keys)
			}
		})
	}
	t.Run("nothing of a layer the caller cannot read is in the load or the answer", func(t *testing.T) {
		keys := []string{"AA-1"}
		loaded, err := LoadAcross(t.Context(), snapshot(t, db), keys, public)
		if err != nil || loaded.Unread != nil {
			t.Fatalf("LoadAcross: unread = %+v, error = %v", loaded.Unread, err)
		}
		encoded, err := json.Marshal(BuildAcross(keys, loaded))
		if err != nil {
			t.Fatal(err)
		}
		held := fmt.Sprintf("%+v", loaded)
		for _, hidden := range []string{"HH", "800004123", "800005123", "AA-4"} {
			if strings.Contains(string(encoded), hidden) || strings.Contains(held, hidden) {
				t.Fatalf("the answer %s or the load %s names %s", encoded, held, hidden)
			}
		}
	})
	t.Run("a requested hidden lower layer leaves no lending in the load", func(t *testing.T) {
		seed(t, db, `
			insert into merge_window_stack_lending
			  (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
			values ('o/r', 9, 'HH-1', 2, 'AA-2', 7, 'main', '2026-12-08T13:00:00Z')
		`)
		got, refusal, err := readStackLending(t.Context(), snapshot(t, db), []string{"HH-1"}, public, MaxClosure)
		if err != nil || refusal != nil || got == nil || len(got) != 0 {
			t.Fatalf("hidden lower layer: lending = %+v, unread = %+v, error = %v, want []", got, refusal, err)
		}
	})
	t.Run("removing a hidden candidate preserves the readable lender", func(t *testing.T) {
		keys := []string{"AA-1"}
		before, err := LoadAcross(t.Context(), snapshot(t, db), keys, public)
		if err != nil || before.Unread != nil {
			t.Fatalf("before removal: %+v, %v", before.Unread, err)
		}
		seed(t, db, `delete from merge_window_stack_lending where repo = 'o/r' and lower_pr = 1 and lender_issue = 'HH-1'`)
		after, err := LoadAcross(t.Context(), snapshot(t, db), keys, public)
		if err != nil || !reflect.DeepEqual(BuildAcross(keys, before), BuildAcross(keys, after)) {
			t.Fatalf("a hidden candidate changed visible lending: before %+v, after %+v, error %v", before, after, err)
		}
	})
	t.Run("an unread answer holds no stack lending", func(t *testing.T) {
		keys := []string{"AA-1", "HH-1"}
		loaded, err := LoadAcross(t.Context(), snapshot(t, db), keys, public)
		if err != nil || loaded.Unread == nil || loaded.Unread.Code != RankInputMissing {
			t.Fatalf("LoadAcross: unread = %+v, error = %v, want %s", loaded.Unread, err, RankInputMissing)
		}
		if got := BuildAcross(keys, loaded); got.Order != nil || got.StackLending != nil || got.Unread != loaded.Unread {
			t.Fatalf("BuildAcross = %+v, want only the unread result", got)
		}
	})
}

// Candidate ranks are resolved separately from the requested issues' explanation graph, with
// exactly the caller's readable inputs, even when a hidden dependant lends through a readable
// intermediate issue.
func TestLoadAcrossChoosesStackLendersByTheCallersReadableRank(t *testing.T) {
	db := storetest.Open(t)
	seed(t, db, `
		insert into projects (key, name, default_assignee, visibility) values
		  ('AA', 'A', 'alice', 'public'), ('HH', 'Hidden', 'alice', 'private');
		insert into issues (key, project_key, number, title, created_by, rank, status) values
		  ('AA-1', 'AA', 1, 'lower', '{"kind":"user","id":"alice"}', 'z', 'todo'),
		  ('AA-2', 'AA', 2, 'U1 place 30', '{"kind":"user","id":"alice"}', 'd', 'todo'),
		  ('AA-3', 'AA', 3, 'U2 place 20', '{"kind":"user","id":"alice"}', 'c', 'todo'),
		  ('AA-4', 'AA', 4, 'readable intermediate', '{"kind":"user","id":"alice"}', 'e', 'todo'),
		  ('HH-1', 'HH', 1, 'H place 1', '{"kind":"user","id":"alice"}', 'a', 'todo');
		insert into issue_links (issue_key, kind, target_key) values
		  ('HH-1', 'blocked_by', 'AA-4'), ('AA-4', 'blocked_by', 'AA-2');
		insert into merge_window_stack_lending
		  (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
		  ('o/r', 1, 'AA-1', 2, 'AA-2', 7, 'main', '2026-12-08T13:00:00Z'),
		  ('o/r', 1, 'AA-1', 3, 'AA-3', 7, 'main', '2026-12-08T13:00:00Z');
	`)
	for _, tc := range []struct {
		name     string
		readable Readable
		lender   string
		number   int
	}{
		{"hidden rank cannot choose U1", Readable{projects: []string{"AA"}}, "AA-3", 3},
		{"a reader of H chooses U1", everyProject, "AA-2", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := LoadAcross(t.Context(), snapshot(t, db), []string{"AA-1"}, tc.readable)
			if err != nil || loaded.Unread != nil {
				t.Fatalf("LoadAcross: unread = %+v, error = %v", loaded.Unread, err)
			}
			want := wantAcross(OrderEntry{Issue: "AA-1"})
			want.StackLending = []StackLending{{Issue: "AA-1", PullRequest: PullRequestRef{Repository: "o/r", Number: 1},
				Lender: tc.lender, LenderPullRequest: PullRequestRef{Repository: "o/r", Number: tc.number},
				Stack:  StackRef{Repository: "o/r", Number: 7, Trunk: "main"},
				PassAt: time.Date(2026, 12, 8, 13, 0, 0, 0, time.UTC)}}
			if got := BuildAcross([]string{"AA-1"}, loaded); !reflect.DeepEqual(got, want) {
				t.Fatalf("caller-relative stack lending = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("candidate ranks use the same repeatable-read snapshot", func(t *testing.T) {
		tx := snapshot(t, db)
		before, err := LoadAcross(t.Context(), tx, []string{"AA-1"}, everyProject)
		if err != nil || before.Unread != nil {
			t.Fatalf("first load: %+v, %v", before.Unread, err)
		}
		seed(t, db, `delete from issue_links where issue_key = 'HH-1'`)
		after, err := LoadAcross(t.Context(), tx, []string{"AA-1"}, everyProject)
		if err != nil || !reflect.DeepEqual(BuildAcross([]string{"AA-1"}, before), BuildAcross([]string{"AA-1"}, after)) {
			t.Fatalf("one snapshot changed its lender: before %+v, after %+v, error %v", before, after, err)
		}
		fresh, err := LoadAcross(t.Context(), snapshot(t, db), []string{"AA-1"}, everyProject)
		if err != nil || fresh.Unread != nil || len(fresh.stackLending) != 1 || fresh.stackLending[0].Lender != "AA-3" {
			t.Fatalf("fresh snapshot did not choose U2 after H's link was removed: %+v, %v", fresh, err)
		}
	})
}

func TestLoadAcrossRefusesUnreadStackLenderRanks(t *testing.T) {
	for _, tc := range []struct {
		name, links, reason string
		limit               int
	}{
		{"cycle", `('AA-2', 'blocked_by', 'AA-4'), ('AA-4', 'blocked_by', 'AA-2')`, cycleReason, MaxClosure},
		{"closure bound", `('AA-3', 'blocked_by', 'AA-4'), ('AA-4', 'blocked_by', 'AA-2')`, closureBoundReason, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			seed(t, db, `
				insert into projects (key, name, default_assignee) values ('AA', 'A', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank, status)
				select 'AA-' || n, 'AA', n, 'layer', '{"kind":"user","id":"alice"}', n::text, 'todo'
				from generate_series(1, 4) n;
				insert into issue_links (issue_key, kind, target_key) values `+tc.links+`;
				insert into merge_window_stack_lending
				  (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at) values
				  ('o/r', 1, 'AA-1', 2, 'AA-2', 7, 'main', '2026-12-08T13:00:00Z'),
				  ('o/r', 1, 'AA-1', 3, 'AA-3', 7, 'main', '2026-12-08T13:00:00Z');
			`)
			loaded, err := loadAcross(t.Context(), snapshot(t, db), []string{"AA-1"}, everyProject, tc.limit)
			if err != nil || loaded.Unread == nil || loaded.Unread.Code != RankBound || loaded.Unread.Reason != tc.reason {
				t.Fatalf("candidate rank: unread = %+v, error = %v, want %s", loaded.Unread, err, tc.reason)
			}
			answer := BuildAcross([]string{"AA-1"}, loaded)
			if answer.Order != nil || answer.StackLending != nil || answer.Unread != loaded.Unread {
				t.Fatalf("an unread candidate produced a partial choice: %+v", answer)
			}
		})
	}
}
