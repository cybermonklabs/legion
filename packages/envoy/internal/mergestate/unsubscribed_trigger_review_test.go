package mergestate

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type afterInactiveTriggerGitHub struct {
	head, mergeable string
	calls           int
}

func (g *afterInactiveTriggerGitHub) MergeStates(_ context.Context, _ int64, pulls []PullRequest) (Read, error) {
	g.calls++
	return readEach(pulls, Answer{State: "OPEN", Head: g.head, Base: "main", Mergeable: g.mergeable}), nil
}

func TestReviewUnsubscribedPushRefreshesStandingBeforeNextSession(t *testing.T) {
	for _, kind := range []string{"head", "base", "refresh"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Unix(100, 0)
			subs := staticSubscribers{testPR: {"s1"}}
			listener, bucket, publisher := newTestListener(subs)
			listener.Now = func() time.Time { return now }
			if _, _, err := update(bucket, testPR, true, func(r *Record) error { *r = confirmedRecord(now); return nil }); err != nil {
				t.Fatal(err)
			}
			github := &afterInactiveTriggerGitHub{head: "h", mergeable: Mergeable}
			var err error
			switch kind {
			case "head":
				delete(subs, testPR)
				github.head, github.mergeable = "new-head", Conflicting
				_, err = listener.headPushed("", listener.now(), testPR, "main")
			case "base":
				delete(subs, testPR)
				_, err = listener.basePushed(context.Background(), "", listener.now(), testPR.Owner, testPR.Repo, "main")
			case "refresh":
				listener.Bucket = &retirementRaceBucket{Bucket: bucket, beforeRetire: func() {
					delete(subs, testPR)
					if _, _, err := update(bucket, testPR, false, func(*Record) error { return nil }); err != nil {
						t.Error(err)
					}
				}}
				err = listener.RefreshSubscribed(context.Background())
			}
			if err != nil {
				t.Fatal(err)
			}
			reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Installation: byOwner, Now: listener.Now}
			reader.Pass(context.Background())
			if github.calls != 0 {
				t.Fatalf("a %s without a session issued %d GitHub reads", kind, github.calls)
			}
			subs[testPR] = []string{"s2"}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r, _ := readRecord(t, bucket, testPR)
			if !r.Owed || len(publisher.stored) != 0 {
				t.Fatalf("S2 got a stale standing copy before the read that the %s owed: owed=%t copies=%d", kind, r.Owed, len(publisher.stored))
			}
			reader.Pass(context.Background())
			now = now.Add(ConfirmWait)
			reader.Pass(context.Background())
			if err := listener.PublishPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			if kind != "head" {
				if len(publisher.stored) != 0 {
					t.Fatal("the cleared conflict was copied to S2")
				}
				return
			}
			if len(publisher.stored) != 1 {
				t.Fatalf("new head copies=%d, want 1", len(publisher.stored))
			}
			for _, envelope := range publisher.stored {
				var payload Payload
				if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
					t.Fatal(err)
				}
				if payload.HeadSHA != "new-head" {
					t.Fatalf("wrong head copied: %+v", payload)
				}
			}
		})
	}
}

func TestReviewUnsubscribedObservedReopenCancelsRetirement(t *testing.T) {
	now := time.Unix(100, 0)
	listener, bucket, _ := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return now }
	seedRetirementRecord(t, listener, bucket)
	observeRetirementClose(t, listener, false)
	if err := listener.Observe(context.Background(), "", "pull_request", pullRequestBody("reopened", "open", "main")); err != nil {
		t.Fatal(err)
	}
	r, kept := readRecord(t, bucket, testPR)
	if !kept || r.ClosedAt != 0 || r.Due(now) {
		t.Fatalf("observed unsubscribed reopen did not cancel retirement without a read: kept=%t record=%+v", kept, r)
	}
	now = now.Add(ClosedRetention)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, kept := readRecord(t, bucket, testPR); !kept {
		t.Fatal("observed open identity was retired after the old close")
	}
}
