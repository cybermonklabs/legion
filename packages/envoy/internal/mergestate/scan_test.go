package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type subscriptionList []Subscription

func (l subscriptionList) Read(context.Context, ...PullRequest) (Followers, error) { return l, nil }

func (subscriptionList) Whole() bool { return true }

func (l subscriptionList) Sessions(p PullRequest) []string {
	var out []string
	for _, s := range l {
		if s.PullRequest == p {
			out = append(out, s.Sessions...)
		}
	}
	return out
}

func (l subscriptionList) Subscriptions() ([]Subscription, error) { return l, nil }

func numberedPR(n int) PullRequest {
	return PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: strconv.Itoa(n)}
}

func followed(n int) subscriptionList {
	var out subscriptionList
	for i := range n {
		out = append(out, Subscription{PullRequest: numberedPR(i + 1), Sessions: []string{"s1"}})
	}
	return out
}

type pass struct {
	name string
	run  func(*Listener) error
}

var passes = []pass{
	{"scan", (*Listener).Scan},
	{"refresh at start", func(l *Listener) error { return l.RefreshSubscribed(context.Background()) }},
	{"push to the base", func(l *Listener) error {
		return l.basePushed(context.Background(), testPR.Owner, testPR.Repo, "main")
	}},
}

func eachPass(t *testing.T, test func(testing.TB, pass)) {
	t.Helper()
	for _, p := range passes {
		t.Run(p.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) { test(t, p) })
		})
	}
}

func seedFollowed(t testing.TB, n int) func(*heldBucket) {
	return func(b *heldBucket) {
		for i := range n {
			seedRecord(t, b.memBucket, Record{PullRequest: numberedPR(i + 1), Base: "main", OwedSeq: 1})
		}
	}
}

type heldCall struct {
	op, key string
	answer  chan error
}

type heldBucket struct {
	*memBucket
	mu    sync.Mutex
	calls []heldCall
	freed chan struct{}
	letGo func()
	twice bool
}

func (b *heldBucket) hold(op, key string) error {
	call := heldCall{op: op, key: key, answer: make(chan error, 1)}
	b.mu.Lock()
	b.calls = append(b.calls, call)
	b.mu.Unlock()
	select {
	case err := <-call.answer:
		return err
	case <-b.freed:
		return nil
	}
}

func (b *heldBucket) Get(key string) ([]byte, uint64, error) {
	if err := b.hold("get", key); err != nil {
		return nil, 0, err
	}
	return b.memBucket.Get(key)
}

func (b *heldBucket) Create(key string, value []byte) (uint64, error) {
	if err := b.hold("create", key); err != nil {
		return 0, err
	}
	return b.memBucket.Create(key, value)
}

func (b *heldBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := b.hold("update", key); err != nil {
		return 0, err
	}
	return b.memBucket.Update(key, value, last)
}

func (b *heldBucket) Delete(key string, revision uint64) error {
	if err := b.hold("delete", key); err != nil {
		return err
	}
	return b.memBucket.Delete(key, revision)
}

func (b *heldBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	return b.memBucket.Scan(ctx, filter, func(key string, value []byte) error {
		if b.twice {
			if err := visit(key, value); err != nil {
				return err
			}
		}
		return visit(key, value)
	})
}

func (b *heldBucket) waiting() []heldCall {
	synctest.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = nil
	return calls
}

func startHeld(t testing.TB, p pass, subs Subscribers, seed func(*heldBucket)) (*heldBucket, *memStream, <-chan error) {
	t.Helper()
	stream := &memStream{stored: map[string]contracts.Envelope{}}
	freed := make(chan struct{})
	bucket := &heldBucket{memBucket: newMemBucket(), freed: freed, letGo: sync.OnceFunc(func() { close(freed) })}
	t.Cleanup(bucket.letGo)
	seed(bucket)
	listener := &Listener{Bucket: bucket, Subscribers: subs, Publisher: stream, Log: slog.New(slog.DiscardHandler)}
	ended := make(chan error, 1)
	go func() { ended <- p.run(listener) }()
	return bucket, stream, ended
}

func seedRecord(t testing.TB, b Bucket, r Record) {
	t.Helper()
	if _, _, err := update(b, r.PullRequest, true, func(current *Record) error { *current = r; return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestAPassWorksOnSeveralKeysAtOnceAndOnSixtyFourAtMost(t *testing.T) {
	t.Parallel()
	eachPass(t, func(t testing.TB, p pass) {
		bucket, _, ended := startHeld(t, p, followed(200), seedFollowed(t, 200))
		most := 0
		for calls := bucket.waiting(); len(calls) > 0; calls = bucket.waiting() {
			most = max(most, len(calls))
			for _, call := range calls {
				call.answer <- nil
			}
		}
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		if most < 2 || most > 64 {
			t.Errorf("a pass over 200 keys had %d in work at once, want 2 to 64", most)
		}
		for i := range 200 {
			if r, _ := readRecord(t, bucket.memBucket, numberedPR(i+1)); r.OwedSeq != 2 {
				t.Errorf("the pass left pull request %d at sequence %d, want 2", i+1, r.OwedSeq)
			}
		}
	})
}

func TestAKeyListedTwiceIsWorkedOnOnce(t *testing.T) {
	t.Parallel()
	eachPass(t, func(t testing.TB, p pass) {
		bucket, _, ended := startHeld(t, p, followed(3), func(b *heldBucket) {
			b.twice = true
			seedFollowed(t, 3)(b)
		})
		for calls := bucket.waiting(); len(calls) > 0; calls = bucket.waiting() {
			if len(calls) > 3 {
				t.Fatalf("%d calls at once for 3 keys", len(calls))
			}
			for _, call := range calls {
				call.answer <- nil
			}
		}
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		if r, _ := readRecord(t, bucket.memBucket, numberedPR(1)); r.OwedSeq != 2 {
			t.Errorf("a pull request that the listing gave twice is at sequence %d, want 2", r.OwedSeq)
		}
	})
}

func TestAKeyOfTwoSubscriptionsIsWrittenOnceByOneGoroutine(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		conflicting, quiet := testPR, numberedPR(1)
		subs := subscriptionList{
			{PullRequest: conflicting, Sessions: []string{"s2"}}, {PullRequest: quiet, Sessions: []string{"s2"}},
			{PullRequest: conflicting, Sessions: []string{"s3"}}, {PullRequest: quiet, Sessions: []string{"s3"}},
		}
		bucket, stream, scanned := startHeld(t, passes[0], subs, func(b *heldBucket) {
			seedRecord(t, b.memBucket, confirmedRecord(time.Unix(100, 0)))
			seedRecord(t, b.memBucket, Record{PullRequest: quiet, OwedSeq: 1, Observed: []string{"s2", "s3"}})
		})
		writes := 0
		for calls := bucket.waiting(); len(calls) > 0; calls = bucket.waiting() {
			inWork := map[string]bool{}
			for _, call := range calls {
				if inWork[call.key] {
					t.Fatalf("two goroutines work on %s at once", call.key)
				}
				inWork[call.key] = true
			}
			for _, call := range calls {
				if call.op == "update" && call.key == Key(quiet) {
					writes++
				}
				call.answer <- nil
			}
		}
		if err := <-scanned; err != nil {
			t.Fatal(err)
		}
		if len(stream.stored) != 2 {
			t.Errorf("the scan stored %d copies of the standing conflict, want one for s2 and one for s3", len(stream.stored))
		}
		if r, _ := readRecord(t, bucket.memBucket, quiet); r.OwedSeq != 2 {
			t.Errorf("the renewal of a quiet key left sequence %d, want one fresh read owed, 2", r.OwedSeq)
		}
		if writes != 1 {
			t.Errorf("the scan wrote the quiet key %d times, want once: a read behind its own write can come from a replica that has not got it", writes)
		}
	})
}

func TestNoPruningStartsWhileARenewalIsOpen(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		merged := Record{PullRequest: testPR, Closed: true, ClosedAt: 1, Merged: true}
		bucket, _, scanned := startHeld(t, passes[0], followed(3), func(b *heldBucket) { seedRecord(t, b.memBucket, merged) })
		var open *heldCall
		for calls := bucket.waiting(); len(calls) > 0; calls = bucket.waiting() {
			for _, call := range calls {
				switch {
				case call.key == Key(testPR):
					t.Fatalf("the pruning began with a %s of %s before each renewal had ended", call.op, call.key)
				case open == nil && call.op == "create":
					open = &call
				default:
					call.answer <- nil
				}
			}
		}
		if open == nil {
			t.Fatal("the scan ended with no renewal held")
		}
		open.answer <- nil
		bucket.letGo()
		if err := <-scanned; err != nil {
			t.Fatal(err)
		}
		if _, kept := bucket.values[Key(testPR)]; kept {
			t.Error("the scan left the merged record once its renewals had ended")
		}
	})
}

func TestAPassReportsEachFailedKeyInTheOrderOfItsKeys(t *testing.T) {
	t.Parallel()
	eachPass(t, func(t testing.TB, p pass) {
		refused := map[string]error{Key(numberedPR(2)): errors.New("refused the second"), Key(numberedPR(4)): errors.New("refused the fourth")}
		bucket, _, ended := startHeld(t, p, followed(5), seedFollowed(t, 5))
		for calls := bucket.waiting(); len(calls) > 0; calls = bucket.waiting() {
			slices.SortFunc(calls, func(a, b heldCall) int { return strings.Compare(b.key, a.key) })
			for _, call := range calls {
				if call.op == "update" {
					call.answer <- refused[call.key]
				} else {
					call.answer <- nil
				}
				synctest.Wait()
			}
		}
		err := <-ended
		if err == nil {
			t.Fatal("a pass with two refused writes answered no error")
		}
		second, fourth := strings.Index(err.Error(), "refused the second"), strings.Index(err.Error(), "refused the fourth")
		if second < 0 || fourth < second {
			t.Errorf("the pass answered %q, want the second key's failure and then the fourth's", err)
		}
		for i, want := range []uint64{2, 1, 2, 1, 2} {
			if r, _ := readRecord(t, bucket.memBucket, numberedPR(i+1)); r.OwedSeq != want {
				t.Errorf("the pass left pull request %d at sequence %d, want %d", i+1, r.OwedSeq, want)
			}
		}
	})
}

func TestAPassThatLosesItsRaceCountsTheSessionsAndTheTimeOfItsNextTry(t *testing.T) {
	t.Parallel()
	started := time.Unix(100, 0)
	pushed := started.Add(20 * time.Second)
	pushes := []pass{
		{"push to the head", func(l *Listener) error { return l.headPushed(t.Context(), testPR, "main") }},
		{"close", func(l *Listener) error { return l.closePushed(t.Context(), testPR, "main", false) }},
	}
	for _, p := range slices.Concat(passes, pushes) {
		for _, stays := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, session stays %t", p.name, stays), func(t *testing.T) {
				t.Parallel()
				now := started
				subs := staticSubscribers{testPR: {"s1"}}
				listener, bucket, _ := newTestListener(subs)
				listener.Now = func() time.Time { return now }
				seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main", OwedSeq: 3, Observed: []string{"s1"}})
				listener.Bucket = &retirementRaceBucket{Bucket: bucket, beforeRetire: func() {
					now = pushed
					if !stays {
						delete(subs, testPR)
					}
					if err := listener.Observe(context.Background(), "pull_request", pullRequestBody("synchronize", "open", "main")); err != nil {
						t.Error(err)
					}
				}}
				if err := p.run(listener); err != nil {
					t.Fatal(err)
				}
				until, seq := pushed.Add(90*time.Second), uint64(5)
				if !stays {
					until = pushed
					if p.name == "scan" {
						seq = 4
					}
				}
				r, _ := readRecord(t, bucket, testPR)
				if r.InterestUntil != until.UnixMilli() || r.OwedSeq != seq {
					t.Fatalf("the next try left a lease until %d and sequence %d, want %d and %d", r.InterestUntil, r.OwedSeq, until.UnixMilli(), seq)
				}
				if p.name == "close" && r.ClosedAt != pushed.UnixMilli() {
					t.Errorf("the next try dated the close %d, want its own time %d", r.ClosedAt, pushed.UnixMilli())
				}
			})
		}
	}
}

func TestAScanThatStoredNoRenewalStillOwesTheFreshRead(t *testing.T) {
	t.Parallel()
	subs := staticSubscribers{testPR: {"s1"}}
	listener, bucket, _ := newTestListener(subs)
	seedRecord(t, bucket, Record{PullRequest: testPR, OwedSeq: 3, Observed: []string{"s1"}})
	listener.Bucket = &retirementRaceBucket{Bucket: bucket, beforeRetire: func() {
		delete(subs, testPR)
		if err := listener.headPushed(t.Context(), testPR, "main"); err != nil {
			t.Error(err)
		}
	}}
	for _, want := range []uint64{4, 5} {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if r, _ := readRecord(t, bucket, testPR); r.OwedSeq != want {
			t.Fatalf("the scan left sequence %d, want %d: the first renewal that this listener stores owes a fresh read", r.OwedSeq, want)
		}
		subs[testPR] = []string{"s1"}
	}
}

// listsAway answers as staticSubscribers, without the sessions that only the log knows.
type listsAway struct{ staticSubscribers }

func (s listsAway) Read(context.Context, ...PullRequest) (Followers, error) { return s, nil }

func (listsAway) Whole() bool { return false }

func TestARefreshWithoutTheListsLeavesEachOpenRecordToTheNextScanOfAnyProcess(t *testing.T) {
	t.Parallel()
	now := time.Unix(100, 0)
	for _, row := range []struct {
		name    string
		refresh Subscribers
		closed  bool
		want    uint64
	}{
		{name: "the lists are away", refresh: listsAway{}, want: 4},
		{name: "nobody follows", refresh: staticSubscribers{}, want: 3},
		{name: "the lists are away and the pull request is closed", refresh: listsAway{}, closed: true, want: 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			active, bucket, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
			standby := &Listener{Bucket: bucket, Subscribers: row.refresh, Log: active.Log, Now: func() time.Time { return now }}
			active.Now = standby.Now
			seedRecord(t, bucket, Record{PullRequest: testPR, OwedSeq: 3, Observed: []string{"s1"}, Reached: []string{"s1"},
				Standing: &Event{Head: "old-head", Base: "main"}, Closed: row.closed})
			if err := active.Scan(); err != nil {
				t.Fatal(err)
			}
			if r, _ := readRecord(t, bucket, testPR); r.OwedSeq != 3 {
				t.Fatalf("control: the scan before the refresh moved the sequence to %d", r.OwedSeq)
			}
			if err := standby.RefreshSubscribed(t.Context()); err != nil {
				t.Fatal(err)
			}
			if r, _ := readRecord(t, bucket, testPR); r.OwedSeq != row.want || row.want != 3 && r.Due(now) {
				t.Fatalf("the refresh left sequence %d and due=%t, want %d and no read before a scan finds a follower", r.OwedSeq, r.Due(now), row.want)
			}
			for range 2 {
				if err := active.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			if r, _ := readRecord(t, bucket, testPR); r.OwedSeq != row.want || r.Due(now) != (row.want != 3) {
				t.Fatalf("the scans left sequence %d and due=%t, want %d and %t", r.OwedSeq, r.Due(now), row.want, row.want != 3)
			}
		})
	}
}

func TestAScanWithoutTheListsForgetsNoTopicAndNoMergedPullRequest(t *testing.T) {
	t.Parallel()
	now := time.Unix(100, 0)
	topic := testPR
	topic.TopicOnly = true
	follower := subscriptionList{{PullRequest: testPR, Sessions: []string{"s1"}}, {PullRequest: topic, Sessions: []string{"s1"}}}
	listener, bucket, _ := newTestListener(nil)
	listener.Subscribers, listener.Now = follower, func() time.Time { return now }
	seedRecord(t, bucket, Record{PullRequest: testPR, OwedSeq: 3, Observed: []string{"s1"}, Closed: true, ClosedAt: 1, Merged: true})
	scan := func(subscribers Subscribers) {
		t.Helper()
		listener.Subscribers = subscribers
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		now = now.Add(4 * ScanInterval)
	}
	scan(follower)
	before, kept := readRecord(t, bucket, topic)
	if _, merged := readRecord(t, bucket, testPR); !kept || merged {
		t.Fatalf("control: the scan that retires the merged pull request kept its topic %t and its record %t, want true and false", kept, merged)
	}
	scan(listsAway{})
	scan(follower)
	if after, _ := readRecord(t, bucket, topic); after.Incarnation != before.Incarnation {
		t.Error("the scans after the gap made the topic anew, so its repository is looked up again")
	}
	if _, again := readRecord(t, bucket, testPR); again {
		t.Error("the scans after the gap made the merged pull request's record anew, so GitHub is asked for it again")
	}
	scan(staticSubscribers{})
	if _, kept := readRecord(t, bucket, topic); kept || len(listener.retired) != 0 {
		t.Errorf("once the lists show no follower, the topic is kept %t and %d merged pull requests are remembered, want false and 0", kept, len(listener.retired))
	}
}

type countedReads struct {
	Followers
	reads int
}

func (s *countedReads) Read(context.Context, ...PullRequest) (Followers, error) {
	s.reads++
	return s, nil
}

func TestAPassThatPublishesSeveralConflictsReadsTheFollowersOnce(t *testing.T) {
	t.Parallel()
	subscribers := &countedReads{Followers: followed(5)}
	listener, bucket, stream := newTestListener(nil)
	listener.Subscribers = subscribers
	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if subscribers.reads != 0 {
		t.Errorf("a pass with no conflict read the followers %d times, want none", subscribers.reads)
	}
	for i := range 5 {
		event := &Event{Head: "h", Base: "main", ConfirmedAt: 1000}
		seedRecord(t, bucket, Record{PullRequest: numberedPR(i + 1), OwedSeq: 1, Standing: event, Pending: event})
	}
	if err := listener.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if subscribers.reads != 1 || len(stream.stored) != 5 {
		t.Errorf("a pass with 5 conflicts read the followers %d times and stored %d copies, want 1 and 5", subscribers.reads, len(stream.stored))
	}
}

type laggingBucket struct {
	*memBucket
	behind map[string]memValue
}

func (b *laggingBucket) Get(key string) ([]byte, uint64, error) {
	if v, ok := b.behind[key]; ok {
		return slices.Clone(v.value), v.revision, nil
	}
	return b.memBucket.Get(key)
}

func (b *laggingBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	replaced := b.values[key]
	revision, err := b.memBucket.Update(key, value, last)
	if err == nil {
		b.behind[key] = replaced
	}
	return revision, err
}

func TestALateSubscriberGetsItsCopyWhileReplicasAreOneWriteBehind(t *testing.T) {
	t.Parallel()
	now := time.Unix(100, 0)
	listener, bucket, stream := newTestListener(staticSubscribers{testPR: {"s1", "s2"}})
	listener.Now = func() time.Time { return now }
	seedRecord(t, bucket, confirmedRecord(now))
	listener.Bucket = &laggingBucket{memBucket: bucket, behind: map[string]memValue{}}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, bucket, testPR)
	if len(stream.stored) != 1 || !slices.Contains(r.Delivered["h"], "s2") || len(r.Queued) != 0 {
		t.Fatalf("the scan stored %d copies and left delivered %v and queued %v, want the copy for s2 stored and recorded", len(stream.stored), r.Delivered, r.Queued)
	}
}

func TestAnOldCloseIsCompactedWhileReplicasAreOneWriteBehind(t *testing.T) {
	t.Parallel()
	listener, bucket, _ := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return time.Unix(100, 0).Add(ClosedRetention) }
	lagging := &laggingBucket{memBucket: bucket, behind: map[string]memValue{}}
	for range 2 {
		seedRecord(t, lagging, Record{PullRequest: testPR, Closed: true, ClosedAt: 1})
	}
	listener.Bucket = lagging
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if r, kept := readRecord(t, bucket, testPR); !kept || r.ClosedAt != 0 {
		t.Fatalf("the scan left kept=%t and the close of %d, want the record without it", kept, r.ClosedAt)
	}
}

func TestAWriteAsksTheLeaderOnlyOnceItHasLostItsRace(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	connection := mergeConnection{conn, js}
	if err := Open(t.Context(), connection, 1); err != nil {
		t.Fatal(err)
	}
	bound := &Bound{Client: connection}
	seedRecord(t, bound, Record{PullRequest: testPR, OwedSeq: 1})
	asked, err := conn.SubscribeSync("$JS.API.STREAM.MSG.GET.KV_" + bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	owe := func(r *Record) error { r.Owe(""); return nil }
	if _, _, err := update(bound, testPR, false, owe); err != nil {
		t.Fatal(err)
	}
	if keys := testnats.LeaderReadsBefore(t, conn, asked, bus.MergeStateBucket); len(keys) != 0 {
		t.Errorf("a write that no other writer overtook asked the stream's leader for %v, want nothing", keys)
	}
	raced := &retirementRaceBucket{Bucket: bound, beforeRetire: func() {
		if _, _, err := update(bound, testPR, false, owe); err != nil {
			t.Error(err)
		}
	}}
	r, _, err := update(raced, testPR, false, owe)
	if err != nil || r.OwedSeq != 4 {
		t.Fatalf("the write that lost its race left sequence %d (%v), want 4", r.OwedSeq, err)
	}
	if keys := testnats.LeaderReadsBefore(t, conn, asked, bus.MergeStateBucket); !slices.Equal(keys, []string{Key(testPR)}) {
		t.Errorf("a write that lost one race asked the stream's leader for %v, want its record once", keys)
	}
}
