package mergestate

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
)

type failMarkBucket struct {
	*memBucket
	fail bool
}

func (b *failMarkBucket) Update(key string, value []byte, revision uint64) (uint64, error) {
	if b.fail {
		return 0, errors.New("crash after publication before mark")
	}
	return b.memBucket.Update(key, value, revision)
}

type publishHook struct {
	Publisher
	after func()
}

func (p publishHook) Publish(env contracts.Envelope) error {
	if err := p.Publisher.Publish(env); err != nil {
		return err
	}
	if p.after != nil {
		p.after()
	}
	return nil
}
func followForReview(t *testing.T, w *world, s int) {
	t.Helper()
	sub, err := w.stream.js.PullSubscribe(contracts.LegacyAgentSubject(sessionID(s)), fmt.Sprintf("review-%d", s), nats.BindStream("MERGE_MODEL"), nats.DeliverNew(), nats.ManualAck())
	if err != nil {
		t.Fatal(err)
	}
	w.stream.consumers[s] = sub
}
func seedReviewPending(t *testing.T, w *world) Record {
	t.Helper()
	r := Record{PullRequest: pr("A")}
	r.Owe("main")
	answer := Answer{State: "OPEN", Head: "head0", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}
	r.Apply(answer, w.clock)
	r.Apply(answer, w.clock.Add(ConfirmWait))
	_, _, err := update(w.bucket, r.PullRequest, true, func(current *Record) error { *current = r; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReviewCrashThenNewSubscriberGetsOwnCopy(t *testing.T) {
	w := newWorld(t)
	w.subs["A"], w.session["A"] = true, 1
	followForReview(t, w, 1)
	followForReview(t, w, 2)
	r := seedReviewPending(t, w)
	b := &failMarkBucket{memBucket: w.bucket}
	w.listener.Bucket = b
	w.listener.Publisher = publishHook{Publisher: w.stream, after: func() { b.fail = true }}
	if err := w.listener.publishOne(r); err == nil {
		t.Fatal("control did not interrupt the publish mark")
	}
	if err := w.stream.receive("1", 1, "head0"); err != nil {
		t.Fatal(err)
	}
	b.fail = false
	w.listener.Publisher = w.stream
	w.session["A"] = 2
	r, _, _ = w.read("A")
	if err := w.listener.publishOne(r); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 2, "head0"); err != nil {
		t.Fatal(err)
	}
	delivered, kept, err := w.read("A")
	if err != nil || !kept {
		t.Fatalf("read recovered delivery identities: kept=%t err=%v", kept, err)
	}
	if len(delivered.Delivered["head0"]) != 2 {
		t.Fatalf("recovery forgot absent S1's identity: %+v", delivered.Delivered)
	}
	if err := w.listener.copyOne(pr("A"), []string{"s1", "s2"}); err != nil {
		t.Fatal(err)
	}
	if len(w.stream.stored) != 2 {
		t.Fatalf("stored %d messages, want one per session", len(w.stream.stored))
	}
	info, err := w.stream.consumers[1].ConsumerInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != 0 {
		t.Fatalf("S1 has %d duplicate copies", info.NumPending)
	}
	t.Log("crash after publish; S1 and later S2 each consumed one distinct copy")
}

func TestReviewSubscribeDuringPublicationHasNoBroadcastRace(t *testing.T) {
	w := newWorld(t)
	w.subs["A"], w.session["A"] = true, 1
	followForReview(t, w, 1)
	followForReview(t, w, 2)
	r := seedReviewPending(t, w)
	w.listener.Publisher = publishHook{Publisher: w.stream, after: func() { w.session["A"] = 2 }}
	if err := w.listener.publishOne(r); err != nil {
		t.Fatal(err)
	}
	w.listener.Publisher = w.stream
	if err := w.listener.copyOne(pr("A"), []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if err := w.listener.copyOne(pr("A"), []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 1, "head0"); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 2, "head0"); err != nil {
		t.Fatal(err)
	}
	if len(w.stream.stored) != 2 {
		t.Fatalf("stored %d messages, want 2", len(w.stream.stored))
	}
}

// A record the previous release's listener wrote keeps its lease: retries stop when it expires.
func TestReviewInterestExpiryStopsUnknownAndFailedReads(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprint(unknown), func(t *testing.T) {
			now := time.Unix(100, 0)
			r := Record{PullRequest: testPR, InterestUntil: ms(now.Add(3 * ScanInterval))}
			r.Owe("main")
			if unknown {
				r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown, Seq: r.OwedSeq}, now)
			} else {
				r.Fail(now)
			}
			if !r.Due(now.Add(LadderWait), true) {
				t.Fatal("interested retry was abandoned")
			}
			if r.Due(now.Add(3*ScanInterval), true) {
				t.Fatal("reader continues after subscriber lease expires")
			}
		})
	}
}

func TestReviewTerminalObservationKeepsSentHistory(t *testing.T) {
	now := time.Unix(100, 0)
	r := confirmedRecord(now)
	r.Owe("main")
	r.Apply(Answer{State: "CLOSED", Seq: r.OwedSeq}, now.Add(2*ConfirmWait))
	if r.Base != "" || r.First != nil || r.Pending != nil || r.Standing != nil || r.Owed || r.Claim != nil {
		t.Fatalf("terminal active observation retained: %+v", r)
	}
	r.Owe("main")
	a := Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}
	r.Apply(a, now.Add(3*ConfirmWait))
	r.Apply(a, now.Add(4*ConfirmWait))
	if r.Pending != nil || len(r.CopyOwed([]string{"s1", "s2"})) != 1 {
		t.Fatalf("reopen lost sent identity: %+v", r)
	}
}
