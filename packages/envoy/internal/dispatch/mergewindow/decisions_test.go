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

// endUnreadStacks marks a pull request whose stack is unread now and whose fact "the stack of #n"
// the last judgement recorded as missing since a time the wait or more ago, and wakes the pass when
// the next such wait ends. A stack that is read now, or a fact not recorded as missing, gets no mark,
// and a mark from before goes where its stack is read now. The snapshot it reads stays as it was.
func TestEndUnreadStacksMarksAStackUnreadForTheWait(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	const wait = GitHubReadBound
	unread := func(n int) PullRequest { return PullRequest{Number: n, Unread: []string{UnreadStack}} }
	read := PullRequest{Number: 4, StackKnown: true, StackUnreadEnded: true}
	s := Snapshot{PullRequests: []PullRequest{unread(1), unread(2), unread(3), read}}
	since := map[string]time.Time{
		"the stack of #1": now.Add(-wait),
		"the stack of #2": now.Add(-wait + time.Minute),
		"the stack of #4": now.Add(-2 * wait),
	}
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
		t.Errorf("wake = %s with no fact missing, want none", wake)
	}
	// The pass that marks #1 keeps the time its stack has been missing from, though no verdict
	// lists the stack once the pull requests it holds in no outcome go on; #3's fact, which no
	// verdict lists and which carries no mark, is not kept.
	later := now.Add(time.Minute)
	prior := map[string]time.Time{"the stack of #1": since["the stack of #1"], "the stack of #3": now}
	if kept := missingSince(got, Evaluation{}, prior, later); !kept["the stack of #1"].Equal(since["the stack of #1"]) || len(kept) != 1 {
		t.Errorf("missingSince kept %v; want only the stack of #1 since %s", kept, since["the stack of #1"])
	}
}

// The time a stack has been missing from lasts while the stack stays unread, so its wait does not
// start again: a pass judges only a window that changed, so the last judgement can be older than
// twice the read bound while the stack stays unread, and the next judgement keeps that stack's time
// (priorMissing) though it drops the others. A judgement that finds the stack read drops its time,
// also where it keeps the other times for an unread merge bot (missingSince).
func TestTheTimeAStackIsMissingFromLastsWhileItStaysUnread(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	from := now.Add(-time.Hour)
	s := Snapshot{PullRequests: []PullRequest{
		{Number: 1, Unread: []string{UnreadStack}, StackUnreadEnded: true},
		{Number: 2, Unread: []string{UnreadStack}},
		{Number: 4, StackKnown: true},
	}}
	stored := missingFacts{JudgedAt: now.Add(-2*GitHubReadBound - time.Minute), Since: map[string]time.Time{
		"the stack of #1": from, "the stack of #2": from, "the stack of #4": from, "the checks of #3": from,
	}}
	want := map[string]time.Time{"the stack of #1": from, "the stack of #2": from}
	if got := priorMissing(stored, s, now); !reflect.DeepEqual(got, want) {
		t.Errorf("priorMissing after an old judgement = %v, want %v", got, want)
	}
	stored.JudgedAt = now.Add(-time.Minute)
	if got := priorMissing(stored, s, now); !reflect.DeepEqual(got, stored.Since) {
		t.Errorf("priorMissing after a recent judgement = %v, want %v", got, stored.Since)
	}
	s.Bot = &BotFacts{Unread: "the merge bot's groups"}
	got := missingSince(s, Evaluation{}, stored.Since, now)
	if _, kept := got["the stack of #4"]; kept || !got["the stack of #1"].Equal(from) || !got["the checks of #3"].Equal(from) {
		t.Errorf("missingSince with the merge bot unread = %v; want the stack of #4 dropped, the stack of #1 and the checks of #3 since %s", got, from)
	}
}
