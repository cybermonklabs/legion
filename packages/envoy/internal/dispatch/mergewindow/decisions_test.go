package mergewindow

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestPeerReadJournalFillsOnlyTheExactHeadAndCarriesTransitions(t *testing.T) {
	t.Parallel()
	const repo = "o/r"
	before := time.Unix(1_700_000_000, 0).UTC()
	bound := before.Add(GitHubReadBound)
	old := decision{number: 1, head: "A", verdict: journalFree, holders: []HeadRef{}}
	pending := decision{number: 1, head: "B", verdict: journalUnread, mergeable: MergeableYes, holders: []HeadRef{}, peerReadUntil: bound}
	recovered := decision{number: 1, head: "B", verdict: journalHeld, mergeable: MergeableYes, holders: []HeadRef{{Number: 2, Head: "peer"}}}
	type source struct{ head, kind string }
	type row struct {
		Head, Kind, Verdict, Mergeable string
		Holders                        int
		Changed, Deadline              bool
	}
	for _, tc := range []struct {
		name          string
		prior, next   decision
		priorAt, now  time.Time
		sources       []source
		fillUnchanged bool
		want          []row
	}{
		{"coalesced pushes", old, pending, before, before.Add(time.Second),
			[]source{{"A", "push"}, {"B", "push"}, {"", "check_run"}}, false,
			[]row{{"A", "push", "", "", 0, false, false}, {"B", "push", "unread", MergeableYes, 0, true, true}, {"", "check_run", "", "", 0, false, false}}},
		{"unchanged input fill", pending, pending, before, before.Add(time.Second),
			[]source{{"A", "push"}, {"B", "check_run"}, {"", "check_run"}}, true,
			[]row{{"A", "push", "", "", 0, false, false}, {"B", "check_run", "unread", MergeableYes, 0, false, true}, {"", "check_run", "", "", 0, false, false}}},
		{"expiry with a pending same-head event", pending, pending, before, bound,
			[]source{{"A", "push"}, {"B", "check_run"}}, false,
			[]row{{"A", "push", "", "", 0, false, false}, {"B", "check_run", "unread", MergeableYes, 0, true, true}}},
		{"entry with only a stale source event", old, pending, before, before.Add(time.Second),
			[]source{{"A", "push"}}, false,
			[]row{{"A", "push", "", "", 0, false, false}, {"B", "peer_read_decision", "unread", MergeableYes, 0, true, true}}},
		{"recovery with no subject event", pending, recovered, before, before.Add(time.Second),
			nil, false, []row{{"B", "peer_read_decision", "held", MergeableYes, 1, true, false}}},
		{"same expired decision again", pending, pending, bound, bound.Add(time.Second),
			[]source{{"B", "check_run"}}, false, []row{{"B", "check_run", "unread", MergeableYes, 0, false, true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			lease, err := storetest.Open(t).Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			e := &Evaluator{}
			if err := e.decide(ctx, lease, repo, "prior", []decision{tc.prior}, nil, tc.priorAt, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := lease.Exec(ctx, `delete from merge_window_events where repo=$1`, repo); err != nil {
				t.Fatal(err)
			}
			for _, event := range tc.sources {
				if _, err := lease.Exec(ctx, `insert into merge_window_events (repo,number,head,kind,source,event_at)
					values ($1,1,$2,$3,'github',$4)`, repo, event.head, event.kind, tc.now); err != nil {
					t.Fatal(err)
				}
			}
			ids, err := e.undecided(ctx, lease, repo)
			if err != nil || len(ids) != len(tc.sources) {
				t.Fatalf("undecided events = %v, %v; want %d", ids, err, len(tc.sources))
			}
			if tc.fillUnchanged {
				err = e.fillDecided(ctx, lease, repo, ids, tc.now)
			} else {
				err = e.decide(ctx, lease, repo, "next", []decision{tc.next}, ids, tc.now, 2)
			}
			if err != nil {
				t.Fatal(err)
			}
			rows, err := lease.Query(ctx, `select head, kind, verdict, mergeable, jsonb_array_length(holders), changed, peer_read_until, decided_at
				from merge_window_events where repo=$1 order by id`, repo)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []row
			for rows.Next() {
				var r row
				var deadline, decidedAt *time.Time
				if err := rows.Scan(&r.Head, &r.Kind, &r.Verdict, &r.Mergeable, &r.Holders, &r.Changed, &deadline, &decidedAt); err != nil {
					t.Fatal(err)
				}
				if decidedAt == nil || !decidedAt.Equal(tc.now) {
					t.Fatalf("source observation %+v lost its decision time: %v", r, decidedAt)
				}
				if deadline != nil && !deadline.Equal(bound) {
					t.Fatalf("row %+v has deadline %v instead of %v", r, deadline, bound)
				}
				r.Deadline = deadline != nil
				got = append(got, r)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("decision journal (oldest first) = %+v; want %+v", got, tc.want)
			}
		})
	}
}

func TestDecisionJournalUsesObservedConflictAtTheCurrentBase(t *testing.T) {
	t.Parallel()
	p := PullRequest{Number: 1, Head: "head", BaseRef: "main",
		GitHubReadiness: &GitHubReadiness{Head: "head", BaseRef: "main", Base: "base", Conflict: MergeableYes}}
	s := Snapshot{DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{p}}
	e := Evaluation{Heads: []HeadVerdict{{Head: p.Head, PullRequests: []PullRequestVerdict{{Number: p.Number, Kind: Free}}}}}
	checkConflict := func(want string) {
		t.Helper()
		got := decisionsOf(s, e)
		if len(got) != 1 || got[0].number != 1 || got[0].head != "head" || got[0].mergeable != want {
			t.Errorf("journal decision %+v, want #1 at head with conflict %q", got, want)
		}
	}
	checkConflict(MergeableYes)
	p.GitHubReadiness.Conflict = MergeableConflicting
	checkConflict(MergeableConflicting)
	s.BaseSHA = "new-base"
	checkConflict(MergeableUnknown)
}
