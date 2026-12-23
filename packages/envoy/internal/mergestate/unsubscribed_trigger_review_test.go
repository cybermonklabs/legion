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

func (g *afterInactiveTriggerGitHub) MergeStates(_ context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	g.calls++
	answers := map[string]Answer{}
	for _, number := range numbers {
		p := PullRequest{Owner: owner, Repo: repo, Number: number}
		answers[number] = Answer{PullRequest: p, State: "OPEN", Head: g.head, Base: "main", Mergeable: g.mergeable}
	}
	return answers, nil
}

func TestReviewUnsubscribedPushRefreshesStandingBeforeNextSession(t *testing.T) {
	for _, kind := range []string{"head", "base"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Unix(100, 0)
			subs := staticSubscribers{testPR: {"s1"}}
			listener, bucket, publisher := newTestListener(subs)
			listener.Now = func() time.Time { return now }
			if _, _, err := update(bucket, testPR, true, func(r *Record) error { *r = confirmedRecord(now); return nil }); err != nil {
				t.Fatal(err)
			}
			delete(subs, testPR)
			github := &afterInactiveTriggerGitHub{head: "h", mergeable: Mergeable}
			if kind == "head" {
				github.head, github.mergeable = "new-head", Conflicting
				if _, err := listener.headPushed("", listener.now(), testPR, "main"); err != nil {
					t.Fatal(err)
				}
			} else if _, err := listener.basePushed(context.Background(), "", listener.now(), testPR.Owner, testPR.Repo, "main"); err != nil {
				t.Fatal(err)
			}
			reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, GitHub: github, Now: listener.Now}
			reader.Pass(context.Background())
			if github.calls != 0 {
				t.Fatalf("unsubscribed push issued %d GitHub reads", github.calls)
			}
			subs[testPR] = []string{"s2"}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			r, _ := readRecord(t, bucket, testPR)
			if !r.Owed || len(publisher.stored) != 0 {
				t.Fatalf("S2 got a stale standing copy before the known %s push was read: owed=%t copies=%d", kind, r.Owed, len(publisher.stored))
			}
			reader.Pass(context.Background())
			now = now.Add(ConfirmWait)
			reader.Pass(context.Background())
			if err := listener.PublishPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			if kind == "base" {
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
