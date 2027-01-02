package mergestate

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestReviewStaleTerminalAnswerKeepsReopen(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED"} {
		t.Run(state, func(t *testing.T) {
			now := time.Unix(100, 0)
			r := Record{PullRequest: testPR}
			r.Owe("main")
			claim := r.Take(now)
			r.Owe("main")
			r.Apply(Answer{State: state, Seq: claim.Seq}, now)
			if r.Closed || !r.Owed || !r.Due(now) {
				t.Fatalf("reopened trigger lost: %+v", r)
			}
		})
	}
}

func confirmedRecord(now time.Time) Record {
	r := Record{PullRequest: testPR}
	r.Owe("main")
	a := Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}
	r.Apply(a, now)
	r.Apply(a, now.Add(ConfirmWait))
	r.Published("h")
	r.recordDelivery("h", "s1")
	return r
}

func TestReviewRecurrentConflictRestoresStanding(t *testing.T) {
	now := time.Unix(100, 0)
	r := confirmedRecord(now)
	r.Owe("")
	a := Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable, Seq: r.OwedSeq}
	r.Apply(a, now.Add(2*ConfirmWait))
	r.Owe("")
	a.Mergeable, a.Seq = Conflicting, r.OwedSeq
	r.Apply(a, now.Add(3*ConfirmWait))
	r.Apply(a, now.Add(4*ConfirmWait))
	if r.Standing == nil || len(r.CopyOwed([]string{"s1", "s2"})) != 1 {
		t.Fatalf("recurring conflict not owed to s2: %+v", r)
	}
	if r.Pending != nil {
		t.Fatal("recurrence broadcast to the original session again")
	}
}

func TestReviewReturningSHAKeepsDeliveryHistory(t *testing.T) {
	now := time.Unix(100, 0)
	r := confirmedRecord(now)
	for i := range 70 {
		r.Owe("")
		a := Answer{PullRequest: testPR, State: "OPEN", Head: fmt.Sprintf("other%d", i), Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}
		at := now.Add(time.Duration(2*i+2) * ConfirmWait)
		r.Apply(a, at)
		r.Apply(a, at.Add(ConfirmWait))
		r.Published(a.Head)
		r.recordDelivery(a.Head, "s1")
	}
	r.Owe("")
	a := Answer{PullRequest: testPR, State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}
	r.Apply(a, now.Add(200*ConfirmWait))
	r.Apply(a, now.Add(201*ConfirmWait))
	if r.Pending != nil || len(r.CopyOwed([]string{"s1"})) != 0 {
		t.Fatalf("returning SHA h was repeated to s1: %+v", r)
	}
}

func TestReviewUnknownNeverAbandonsInterestedRead(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			now := time.Unix(100, 0)
			r := Record{PullRequest: testPR}
			r.Owe("main")
			if first {
				r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}, now)
			}
			at := now
			for i := range 25 {
				wait := LadderWait
				if i >= UnknownRereads {
					wait = UnknownWait
				}
				at = at.Add(wait)
				r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown, Seq: r.OwedSeq}, at)
				if !r.Owed && r.First == nil {
					t.Fatalf("abandoned after %d UNKNOWN answers", i+1)
				}
				early := i >= UnknownRereads && r.Due(at.Add(wait-LadderWait))
				if r.Due(at) || !r.Due(at.Add(wait)) || early {
					t.Fatalf("retry is not bounded at UNKNOWN %d: %+v", i+1, r)
				}
			}
		})
	}
}

func TestReviewLaterSubscriberRefreshesCleanRecord(t *testing.T) {
	l, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	_, _, err := update(b, testPR, false, func(r *Record) error {
		r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable, Seq: r.OwedSeq}, time.Unix(100, 0))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	l.Subscribers = staticSubscribers{testPR: {"s2"}}
	if err := l.Scan(); err != nil {
		t.Fatal(err)
	}
	if r, _ := readRecord(t, b, testPR); !r.Owed {
		t.Fatalf("s2 cannot discover conflict after unsubscribed push: %+v", r)
	}
}

type clockedGitHub struct {
	b     *memBucket
	now   *time.Time
	calls int
	t     *testing.T
}

func (g *clockedGitHub) MergeStates(_ context.Context, _ int64, pulls []PullRequest) (Read, error) {
	g.calls++
	if g.calls > 1 {
		for _, p := range pulls {
			if _, taken, err := take(g.b, p, *g.now); err != nil || taken {
				g.t.Fatalf("second reader took freshly claimed %s/%s#%s (taken=%t err=%v)", p.Owner, p.Repo, p.Number, taken, err)
			}
		}
	}
	*g.now = g.now.Add(40 * time.Second)
	return readEach(pulls, Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Mergeable}), nil
}

func TestReviewLaterChunksHaveFreshClaims(t *testing.T) {
	now := time.Unix(100, 0)
	b := newMemBucket()
	for _, owner := range []string{"o1", "o2"} {
		_, _, err := update(b, PullRequest{Owner: owner, Repo: "r", Number: "1"}, true, func(r *Record) error { r.Owe("main"); return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	gh := &clockedGitHub{b: b, now: &now, t: t}
	reader := Reader{Bucket: func() (Bucket, error) { return b, nil }, GitHub: gh, Installation: byOwner, Now: func() time.Time { return now }}
	for range 2 {
		reader.Pass(context.Background())
	}
	if gh.calls != 2 {
		t.Fatalf("sent %d queries, want one for each installation", gh.calls)
	}
}
