package mergewindow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPeerReadJournalFillsOnlyTheExactHeadAndCarriesTransitions(t *testing.T) {
	t.Parallel()
	const repo = "o/r"
	before := time.Unix(1_700_000_000, 0).UTC()
	bound := before.Add(GitHubReadBound)
	old := decision{number: 1, JournalDecision: JournalDecision{Head: "A", Verdict: journalFree}, holders: []HeadRef{}}
	pending := decision{number: 1, JournalDecision: JournalDecision{Head: "B", Verdict: journalUnread, Mergeable: MergeableYes}, holders: []HeadRef{}, peerReadUntil: bound}
	recovered := decision{number: 1, JournalDecision: JournalDecision{Head: "B", Verdict: journalHeld, Mergeable: MergeableYes}, holders: []HeadRef{{Number: 2, Head: "peer"}}}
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
		if len(got) != 1 || got[0].number != 1 || got[0].Head != "head" || got[0].Mergeable != want {
			t.Errorf("journal decision %+v, want #1 at head with conflict %q", got, want)
		}
	}
	checkConflict(MergeableYes)
	p.GitHubReadiness.Conflict = MergeableConflicting
	checkConflict(MergeableConflicting)
	s.BaseSHA = "new-base"
	checkConflict(MergeableUnknown)
}

// The decision journal records the kind of the admission a pass gave a pull request at its head.
// Where the pass gave it none there, it records "none", or "repository_unread" where the pass read
// the whole repository or the merge bot's facts as unread, so a pass that admits nobody for that
// reason differs from one that admits nobody for a fact of the pull request's own. Each verdict kind
// has its own name, so a kind never reads as another, as either of those, or as the "" that Store
// reads for a row of an earlier build. The journal also records whether the window still waits for
// the conflict worker's answer for the pull request, so a pass that found the answer differs from
// one that waits for it while both leave the pull request unread. A pull request with no admission
// that the merge bot may land all the same, since git decides its conflict, reads
// "without_admission", so a later pass that does not judge it for another fact differs.
func TestDecisionJournalRecordsTheAdmissionAtTheHead(t *testing.T) {
	t.Parallel()
	p := PullRequest{Number: 1, Head: "head", BaseRef: "main"}
	e := Evaluation{Heads: []HeadVerdict{{Head: p.Head, PullRequests: []PullRequestVerdict{{Number: p.Number, Kind: Free}}}}}
	for _, row := range []struct {
		name       string
		unread     string
		bot        *BotFacts
		admissions []Admission
		want       string
	}{
		{"admitted_free", "", nil, []Admission{{Number: 1, Head: "head", Kind: Free}}, "free"},
		{"waits_for_the_cap", "", nil, []Admission{{Number: 1, Head: "head", Kind: WaitsForCap}}, "waits_for_cap"},
		{"no_admission", "", nil, nil, "none"},
		{"an_admission_at_another_head", "", nil, []Admission{{Number: 1, Head: "old-head", Kind: Free}}, "none"},
		{"another_pull_requests_admission", "", nil, []Admission{{Number: 2, Head: "head", Kind: Free}}, "none"},
		{"the_repository_unread", "the merge queue", nil, nil, "repository_unread"},
		{"the_bots_facts_unread", "", &BotFacts{Unread: "the merge bot's staging"}, nil, "repository_unread"},
		{"admitted_while_the_repository_is_unread", "the merge queue", nil, []Admission{{Number: 1, Head: "head", Kind: NotJudged}}, "not_judged"},
	} {
		s := Snapshot{DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{p}, Unread: row.unread, Bot: row.bot}
		e.Admissions = row.admissions
		got := decisionsOf(s, e)
		if len(got) != 1 || got[0].Verdict != journalFree || got[0].Admission != row.want {
			t.Errorf("%s: journal decision %+v, want #1 free with the admission %q", row.name, got, row.want)
		}
	}
	names := map[string]VerdictKind{}
	for kind := Free; kind <= WaitsForLayer; kind++ {
		name, ok := journalAdmissionKinds[kind]
		if !ok || name == "" || name == journalNotAdmitted || name == journalRepositoryUnread {
			t.Errorf("verdict kind %d has the journal name %q", kind, name)
		}
		if other, seen := names[name]; seen {
			t.Errorf("verdict kinds %d and %d share the journal name %q", other, kind, name)
		}
		names[name] = kind
	}
	unreadConflict := PullRequestVerdict{Number: 1, Kind: NotJudged, Unread: []string{conflictResultOf(1)}}
	for _, row := range []struct {
		name     string
		verdict  PullRequestVerdict
		conflict string
		kept     bool
		want     string
	}{
		{"waits only for its conflict result", unreadConflict, MergeableUnknown, false, "without_admission"},
		{"lacks another fact too", PullRequestVerdict{Number: 1, Kind: NotJudged, Unread: []string{conflictResultOf(1), "the delivery rank of #1"}}, MergeableUnknown, false, "none"},
		{"free while GitHub gives no conflict result", PullRequestVerdict{Number: 1, Kind: Free}, MergeableUnknown, false, "without_admission"},
		{"free where GitHub answers that it conflicts with nothing", PullRequestVerdict{Number: 1, Kind: Free}, MergeableYes, false, "none"},
		{"at a head that the window keeps", unreadConflict, MergeableUnknown, true, "none"},
	} {
		p := PullRequest{Number: 1, Head: "head", BaseRef: "main", GitHubReadiness: &GitHubReadiness{Head: "head", BaseRef: "main", Base: "base", Conflict: row.conflict}}
		s := Snapshot{DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{p}}
		e := Evaluation{Heads: []HeadVerdict{{Head: p.Head, Kept: row.kept, PullRequests: []PullRequestVerdict{row.verdict}}}}
		if got := JournalDecisions(s, e)[1].Admission; got != row.want {
			t.Errorf("%s: the journal records the admission %q, want %q", row.name, got, row.want)
		}
		s.Bot = &BotFacts{Unread: "the merge bot's staging"}
		if got := JournalDecisions(s, e)[1].Admission; got != "repository_unread" {
			t.Errorf("%s with the merge bot's facts unread: the journal records the admission %q, want repository_unread", row.name, got)
		}
	}
	for _, pending := range []bool{false, true} {
		s := Snapshot{DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{p}}
		e := Evaluation{Heads: []HeadVerdict{{Head: p.Head, PullRequests: []PullRequestVerdict{{Number: p.Number, Kind: NotJudged, ConflictReadPending: pending}}}},
			Admissions: []Admission{{Number: 1, Head: "head", Kind: WaitsForCap}}}
		got := JournalDecisions(s, e)[1]
		if got.ConflictReadPending != pending || got.Admission != "waits_for_cap" || got.Head != "head" {
			t.Errorf("a verdict whose conflict answer is pending=%v journals %+v, want that pending with the admission waits_for_cap", pending, got)
		}
	}
}

// endUnreadStacks marks a pull request whose stack is unread now and has been unread at every
// judgement since a time the wait or more ago, and wakes the pass when the next such wait ends. A
// stack that is read now, or one with no time, gets no mark, and a mark from before goes where its
// stack is read now. The snapshot it reads stays as it was.
func TestEndUnreadStacksMarksAStackUnreadForTheWait(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	const wait = GitHubReadBound
	unread := func(n int) PullRequest { return PullRequest{Number: n, Unread: []string{UnreadStack}} }
	read := PullRequest{Number: 4, StackKnown: true, StackUnreadEnded: true}
	s := Snapshot{PullRequests: []PullRequest{unread(1), unread(2), unread(3), read}}
	since := map[int]time.Time{1: now.Add(-wait), 2: now.Add(-wait + time.Minute), 4: now.Add(-2 * wait)}
	got, wake := endUnreadStacks(s, since, now, wait)
	want := map[int]bool{1: true, 2: false, 3: false, 4: false}
	for _, p := range got.PullRequests {
		if p.StackUnreadEnded != want[p.Number] {
			t.Errorf("#%d: StackUnreadEnded = %v, want %v", p.Number, p.StackUnreadEnded, want[p.Number])
		}
	}
	if !wake.Equal(now.Add(time.Minute)) {
		t.Errorf("wake = %s, want %s, when the wait of #2 ends", wake, now.Add(time.Minute))
	}
	if s.PullRequests[0].StackUnreadEnded || !s.PullRequests[3].StackUnreadEnded {
		t.Errorf("endUnreadStacks changed the snapshot it read: %+v", s.PullRequests)
	}
	if _, wake := endUnreadStacks(s, nil, now, wait); !wake.IsZero() {
		t.Errorf("wake = %s with no stack unread at a judgement, want none", wake)
	}
}

// A judgement keeps, for each pull request whose stack is unread now, the time from which its stack
// has been unread at every judgement, whatever the age of the last judgement, since a pass judges
// every window that changed (unreadStacksSince): the time stays while the stack stays unread. A stack
// unread for the first time gets the judgement's time. A stack read now, also one whose verdict still
// lists it because its chain is broken, and a pull request the snapshot does not hold, lose their
// time, so a later failure of the read starts a new wait.
func TestTheTimeAStackIsUnreadFromLastsWhileItStaysUnread(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	from := now.Add(-time.Hour)
	s := Snapshot{PullRequests: []PullRequest{
		{Number: 1, Unread: []string{UnreadStack}, StackUnreadEnded: true},
		{Number: 2, Unread: []string{UnreadStack}},
		{Number: 4, StackKnown: true},
	}}
	prior := map[int]time.Time{1: from, 4: from, 9: from}
	want := map[int]time.Time{1: from, 2: now}
	if got := unreadStacksSince(s, prior, now); !reflect.DeepEqual(got, want) {
		t.Errorf("unreadStacksSince = %v, want %v", got, want)
	}
	s.PullRequests = s.PullRequests[2:]
	if got := unreadStacksSince(s, prior, now); got != nil {
		t.Errorf("unreadStacksSince with every stack read = %v, want none", got)
	}
}
