package mergestate

import (
	"context"
	"slices"
	"testing"
	"time"
)

type rereviewMoveSubscribers struct {
	staticSubscribers
	moves map[PullRequest]PullRequest
}

func (s rereviewMoveSubscribers) Read(context.Context, ...PullRequest) (Followers, error) {
	return s, nil
}

func (s rereviewMoveSubscribers) MovedRepository(p PullRequest) (PullRequest, bool) {
	next, ok := s.moves[p]
	return next, ok
}

func TestRereviewMoveBackMustBecomeReadable(t *testing.T) {
	t.Parallel()
	a := PullRequest{Owner: "a", Repo: "repo", Number: "7"}
	b := PullRequest{Owner: "b", Repo: "repo", Number: "7"}
	l, bucket, stream := newTestListener(nil)
	now := time.Unix(100, 0)
	for _, p := range []PullRequest{a, b} {
		if _, _, err := update(bucket, p, true, func(r *Record) error { r.Owe("main"); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	queuedAtA := Event{Head: "queued-at-a", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, a, false, func(r *Record) error {
		r.Told = []string{"h"}
		r.recordDelivery("h", "s1")
		r.queue(queuedAtA, "queued-a")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.Subscribers = rereviewMoveSubscribers{staticSubscribers: staticSubscribers{b: {"s1"}}, moves: map[PullRequest]PullRequest{a: b}}
	l.Now = func() time.Time { return now }
	recs, err := records(context.Background(), bucket, AllKeys, l.log())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.prepareMoves(context.Background(), everyFollower(l), recs); err != nil {
		t.Fatal(err)
	}
	old, _ := readRecord(t, bucket, a)
	current, _ := readRecord(t, bucket, b)
	if !old.MoveCommitted || !slices.Contains(current.Delivered["h"], "s1") {
		t.Fatal("control: first move did not commit and retain sent identity")
	}
	t.Log("control: first move A to B committed and retained the sent identity")
	queuedAtB := Event{Head: "queued-at-b", Base: "main", ConfirmedAt: ms(now)}
	if _, _, err := update(bucket, b, false, func(r *Record) error {
		r.Told = append(r.Told, "sent-at-b")
		r.recordDelivery("sent-at-b", "s1")
		r.queue(queuedAtB, "queued-b")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	l.Subscribers = rereviewMoveSubscribers{staticSubscribers: staticSubscribers{a: {"s1"}}, moves: map[PullRequest]PullRequest{b: a}}
	recs, err = records(context.Background(), bucket, AllKeys, l.log())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.prepareMoves(context.Background(), everyFollower(l), recs); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(bucket, a, false, func(r *Record) error { r.Owe("main"); return nil }); err != nil {
		t.Fatal(err)
	}
	restored, _ := readRecord(t, bucket, a)
	if !restored.Due(now) {
		t.Fatalf("returned canonical A remains permanently unreadable: MovedTo=%+v MoveCommitted=%t Owed=%t", restored.MovedTo, restored.MoveCommitted, restored.Owed)
	}
	frozen, _ := readRecord(t, bucket, b)
	if restored.MoveCommitted || restored.MovedTo != nil || !frozen.MoveCommitted || frozen.MovedTo == nil || *frozen.MovedTo != a {
		t.Fatalf("return did not exchange active and frozen addresses: a=%+v b=%+v", restored, frozen)
	}
	for _, head := range []string{"h", "sent-at-b"} {
		if !slices.Contains(restored.Delivered[head], "s1") {
			t.Fatalf("return lost sent identity %s/s1", head)
		}
	}
	wantQueued := map[string]string{"queued-a": Copy(a, queuedAtA, "queued-a").DedupeKey, "queued-b": Copy(b, queuedAtB, "queued-b").DedupeKey}
	if len(restored.Queued) != len(wantQueued) {
		t.Fatalf("return lost queued copies: %+v", restored.Queued)
	}
	for _, delivery := range restored.Queued {
		if got := Copy(a, delivery.Event, delivery.Session).DedupeKey; got != wantQueued[delivery.Session] {
			t.Fatalf("return changed %s's queued stream key: %s, want %s", delivery.Session, got, wantQueued[delivery.Session])
		}
	}
	github := &afterInactiveTriggerGitHub{head: "new-head-after-return", mergeable: Conflicting}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: l.Now}
	reader.Pass(t.Context())
	now = now.Add(ConfirmWait)
	reader.Pass(t.Context())
	current, _ = readRecord(t, bucket, a)
	if github.calls != 2 || current.Pending == nil || current.Pending.Head != github.head {
		t.Fatalf("returned address did not confirm its new conflicting head: calls=%d record=%+v", github.calls, current)
	}
	if err := l.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	delivered, _ := readRecord(t, bucket, a)
	if !slices.Contains(delivered.Delivered[github.head], "s1") || stream.published != 3 {
		t.Fatalf("new head or preserved queues were not delivered: published=%d record=%+v", stream.published, delivered)
	}
	if err := l.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if stream.published != 3 {
		t.Fatalf("return repeated a delivered head: published=%d", stream.published)
	}
}
