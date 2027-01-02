package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pushBody(branch string) map[string]any { return pushTo(testPR, branch) }

func pushTo(p PullRequest, branch string) map[string]any {
	return map[string]any{
		"ref":        "refs/heads/" + branch,
		"repository": map[string]any{"name": p.Repo, "owner": map[string]any{"login": p.Owner}},
	}
}

func answerPush(t testing.TB, l *Listener, branch string) {
	t.Helper()
	answerPushTo(t, l, testPR, branch)
}

func answerPushTo(t testing.TB, l *Listener, p PullRequest, branch string) {
	t.Helper()
	if err := l.Observe(t.Context(), "push", pushTo(p, branch)); err != nil {
		t.Fatalf("the push to %s was answered with %v", branch, err)
	}
}

func listenerOn(b Bucket, subs Subscribers) *Listener {
	return &Listener{Bucket: b, Subscribers: subs, Publisher: &memStream{stored: map[string]contracts.Envelope{}}, Log: slog.New(slog.DiscardHandler)}
}

func notesIn(t testing.TB, b Bucket) []pushNote {
	t.Helper()
	_, notes, err := stored(t.Context(), b, AllKeys, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

func requireMarked(t testing.TB, b *memBucket, want map[PullRequest]bool) {
	t.Helper()
	for p, marked := range want {
		if r, kept := readRecord(t, b, p); !kept || r.Owed != marked {
			t.Errorf("pull request %s: kept %t, owes a read %t, want %t", p.Number, kept, r.Owed, marked)
		}
	}
	if notes := notesIn(t, b); len(notes) != 0 {
		t.Errorf("the push left the notes %v, want none once each pull request is marked", notes)
	}
}

type hookedBucket struct {
	*memBucket
	scan   func(ctx context.Context, filter string) error
	listed func()
	read   func(key string)
	write  func(key string, value []byte) error
	call   func() error
}

func (b *hookedBucket) called() error {
	if b.call == nil {
		return nil
	}
	return b.call()
}

func (b *hookedBucket) Get(key string) ([]byte, uint64, error) {
	if err := b.called(); err != nil {
		return nil, 0, err
	}
	value, revision, err := b.memBucket.Get(key)
	if b.read != nil {
		b.read(key)
	}
	return value, revision, err
}

func (b *hookedBucket) GetFromLeader(key string) ([]byte, uint64, error) {
	if err := b.called(); err != nil {
		return nil, 0, err
	}
	return b.memBucket.GetFromLeader(key)
}

func (b *hookedBucket) Create(key string, value []byte) (uint64, error) {
	if err := b.called(); err != nil {
		return 0, err
	}
	return b.memBucket.Create(key, value)
}

func (b *hookedBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if err := b.called(); err != nil {
		return 0, err
	}
	if b.write != nil {
		if err := b.write(key, value); err != nil {
			return 0, err
		}
	}
	return b.memBucket.Update(key, value, last)
}

func (b *hookedBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	if err := b.called(); err != nil {
		return err
	}
	if b.scan != nil {
		if err := b.scan(ctx, filter); err != nil {
			return err
		}
	}
	err := b.memBucket.Scan(ctx, filter, visit)
	if b.listed != nil {
		b.listed()
	}
	return err
}

func TestABasePushIsAnsweredWhileAListingOfTheBucketHangs(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		bucket, freed := newMemBucket(), make(chan struct{})
		seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
		listener := listenerOn(&hookedBucket{memBucket: bucket, scan: func(ctx context.Context, _ string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-freed:
				return nil
			}
		}}, staticSubscribers{testPR: {"s1"}})
		answered := make(chan error, 1)
		go func() { answered <- listener.Observe(t.Context(), "push", pushBody("main")) }()
		synctest.Wait()
		defer close(freed)
		select {
		case err := <-answered:
			if err != nil {
				t.Fatalf("the push was answered with %v", err)
			}
		default:
			t.Fatal("the push waits for a listing of the bucket, which needs a new reader")
		}
	})
}

func TestABasePushIsAnsweredWithoutAReaderOrAKeyListing(t *testing.T) {
	t.Parallel()
	purged := numberedPR(1)
	for _, tc := range []struct {
		name  string
		watch func(t *testing.T, listener *Listener, bucket *Bound, proxy *testnats.Proxy) (release func())
	}{
		{"no watch follows the bucket", func(*testing.T, *Listener, *Bound, *testnats.Proxy) func() { return func() {} }},
		{"the watch has just started", func(t *testing.T, listener *Listener, _ *Bound, proxy *testnats.Proxy) func() {
			held := holdPushDelivery(proxy, testPR)
			t.Cleanup(held.Drop)
			startTestPushWatch(t, listener, connect(t, proxy.URL(), noEnvironment))
			testwait.Receive(t, "the watch's first delivery to be held", held.Held())
			return held.Release
		}},
		{"the watch's server is gone", func(t *testing.T, listener *Listener, _ *Bound, proxy *testnats.Proxy) func() {
			startTestPushWatch(t, listener, connect(t, proxy.URL(), noEnvironment))
			index := waitForPushIndex(t, listener)
			proxy.Cut()
			testwait.Until(t, "the watch to notice that its server is gone", func() (bool, bool) {
				following := index.following()
				return following, !following
			})
			return proxy.Restore
		}},
		{"a purge left the index one key too many", func(t *testing.T, listener *Listener, bucket *Bound, proxy *testnats.Proxy) func() {
			startTestPushWatch(t, listener, connect(t, proxy.URL(), noEnvironment))
			waitForPushIndex(t, listener)
			_, revision, err := bucket.Get(Key(purged))
			if err != nil {
				t.Fatal(err)
			}
			if err := bucket.Delete(Key(purged), revision); err != nil {
				t.Fatal(err)
			}
			listing := proxy.WithholdDelivery("", `"subjects":{`)
			t.Cleanup(listing.Drop)
			return listing.Release
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			proxy := testnats.StartProxy(t, testnats.URL(t))
			client := bustest.HeldClient(t, hold.URL())
			ctx := testwait.Context(t)
			if err := Open(ctx, client, 1); err != nil {
				t.Fatal(err)
			}
			bucket := &Bound{Client: client, Log: slog.New(slog.DiscardHandler)}
			createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
			createPushRecord(t, bucket, Record{PullRequest: purged, Base: "release"})
			listener := listenerOn(bucket, staticSubscribers{})
			release := tc.watch(t, listener, bucket, proxy)
			held := hold.Hold("$JS.API.CONSUMER.CREATE." + mergeStateStream)
			before := len(proxy.Traffic().APIRequests)

			answered := make(chan error, 1)
			go func() { answered <- listener.Observe(ctx, "push", pushBody("main")) }()
			select {
			case err := <-answered:
				if err != nil {
					t.Fatalf("the push was answered with %v", err)
				}
			case <-held.Withheld():
				t.Fatal("the push asked the server for a new reader before its answer")
			case <-ctx.Done():
				t.Fatalf("the push had no answer; its watch asked for %v", proxy.Traffic().APIRequests[before:])
			}
			finishHeldPush(t, listener, bucket, hold, release)
		})
	}
}

func finishHeldPush(t *testing.T, listener *Listener, bucket *Bound, hold *testnats.ReplyHold, release func()) {
	t.Helper()
	hold.Release()
	release()
	testwait.Until(t, "the work on the push to finish once the server answers", func() (error, bool) {
		err := listener.WorkPushes(t.Context())
		return err, err == nil
	})
	if r, err := readOne(bucket, testPR); err != nil || !r.Owed {
		t.Errorf("after the work on the push the pull request on its branch owes a read %t (%v), want true", r.Owed, err)
	}
	if notes := notesIn(t, bucket); len(notes) != 0 {
		t.Errorf("the work on the push left the notes %v, want none", notes)
	}
}

func TestFiftyPushesOneAfterAnotherListNoKeysOfTheIndex(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	purged := numberedPR(1)
	createPushRecord(t, bucket, Record{PullRequest: purged, Base: "release"})
	startPushWatchWithHeldTimers(t, listener, connect(t, proxy.URL(), noEnvironment))
	index := waitForPushIndex(t, listener)
	listing := proxy.WithholdDelivery("", `"subjects":{`)
	t.Cleanup(listing.Drop)

	const pushes, onMain = 50, 5
	for n := range pushes {
		branch := fmt.Sprintf("branch-%d", n)
		if n%(pushes/onMain) == 0 {
			branch = "main"
		}
		answerPush(t, listener, branch)
		if notes := notesIn(t, bucket); len(notes) != 1 || notes[0].Branch != branch {
			t.Fatalf("push %d to %s left the notes %v at its answer, want its own", n, branch, notes)
		}
		if err := listener.WorkPushes(t.Context()); err != nil {
			t.Fatal(err)
		}
		if notes := notesIn(t, bucket); len(notes) != 0 {
			t.Fatalf("the work on push %d left the notes %v, want none", n, notes)
		}
	}
	requirePushOwed(t, bucket, testPR, onMain)
	if scans := counted.scans.Load(); listing.Count() != 0 || scans != 0 || listener.pushes.Load() != index {
		t.Errorf("%d pushes listed the keys %d times and the records %d times, and kept the index %t; want 0, 0 and true",
			pushes, listing.Count(), scans, listener.pushes.Load() == index)
	}

	_, revision, err := bucket.Get(Key(purged))
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(Key(purged), revision); err != nil {
		t.Fatal(err)
	}
	answerPush(t, listener, "main")
	worked := make(chan error, 1)
	go func() { worked <- listener.WorkPushes(t.Context()) }()
	testwait.Receive(t, "the first push after a purge to list the keys", listing.Held())
	listing.Release()
	if err := testwait.Receive(t, "the work on the push after the purge", worked); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, onMain+1)
}

func TestAPushWhoseProcessEndsWithoutItsReaderIsFinishedByAnotherListenersScan(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := bustest.HeldClient(t, hold.URL())
	ctx := testwait.Context(t)
	if err := Open(ctx, client, 1); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	bucket := &Bound{Client: client, Log: log}
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	held := hold.Hold("$JS.API.CONSUMER.CREATE." + mergeStateStream)
	listener := listenerOn(bucket, staticSubscribers{})
	working, stop := context.WithCancel(ctx)
	worked := make(chan struct{})
	answerPush(t, listener, "main")
	go func() { defer close(worked); _ = listener.WorkPushes(working) }()
	testwait.Receive(t, "the work on the push to ask for a reader that the server does not answer", held.Withheld())
	answerPush(t, listener, "release")
	stop()
	testwait.Receive(t, "the work on the push to end with its process", worked)

	other := &Bound{Client: bustest.HeldClient(t, testnats.URL(t)), Log: log}
	if notes := notesIn(t, other); len(notes) != 2 {
		t.Fatalf("the process that ended left the notes %v, want one for each of its two pushes", notes)
	}
	if err := listenerOn(other, staticSubscribers{}).Scan(); err != nil {
		t.Fatal(err)
	}
	if r, err := readOne(other, testPR); err != nil || !r.Owed {
		t.Errorf("after another listener's scan the pull request on the pushed branch owes a read %t (%v), want true", r.Owed, err)
	}
	if notes := notesIn(t, other); len(notes) != 0 {
		t.Errorf("the scan left the notes %v, want none", notes)
	}
}

func TestAPushWhoseProcessDiesAtAnyCallIsFinishedByAnotherListener(t *testing.T) {
	t.Parallel()
	dead := errors.New("the process is dead")
	const readAndWriteOfTheNote = 2
	died := 0
	for calls := readAndWriteOfTheNote; ; calls++ {
		bucket := newMemBucket()
		want := map[PullRequest]bool{numberedPR(1): true, numberedPR(2): true, numberedPR(3): true, numberedPR(4): false, numberedPR(5): false}
		seedRecord(t, bucket, Record{PullRequest: numberedPR(1), Base: "main"})
		seedRecord(t, bucket, Record{PullRequest: numberedPR(2), Base: "main"})
		seedRecord(t, bucket, Record{PullRequest: numberedPR(3)})
		seedRecord(t, bucket, Record{PullRequest: numberedPR(4), Base: "release"})
		seedRecord(t, bucket, Record{PullRequest: numberedPR(5), Base: "main", Closed: true})
		var mu sync.Mutex
		left := calls
		dying := listenerOn(&hookedBucket{memBucket: bucket, call: func() error {
			mu.Lock()
			defer mu.Unlock()
			if left == 0 {
				return dead
			}
			left--
			return nil
		}}, staticSubscribers{})
		answerPush(t, dying, "main")
		err := dying.WorkPushes(t.Context())
		if err != nil {
			died++
			if notes := notesIn(t, bucket); len(notes) != 1 {
				t.Fatalf("a process that died after %d calls left the notes %v, want the push's", calls, notes)
			}
		}
		if err := listenerOn(bucket, staticSubscribers{}).Scan(); err != nil {
			t.Fatal(err)
		}
		requireMarked(t, bucket, want)
		if t.Failed() {
			t.Fatalf("the push whose process died after %d calls was not finished", calls)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, dead) {
			t.Fatal(err)
		}
	}
	const listThreeUpdatesAndTheEnd = 1 + 3*2 + 2
	if died != listThreeUpdatesAndTheEnd {
		t.Errorf("the process died at %d calls after the note, want %d", died, listThreeUpdatesAndTheEnd)
	}
}

func TestTwoListenersWorkOnOnePushWhileAPullRequestOpens(t *testing.T) {
	t.Parallel()
	seeded, opens := numberedPR(1), testPR
	for _, tc := range []struct {
		name string
		at   func(b *hookedBucket, meanwhile func())
	}{
		{"before the first one's listing", func(b *hookedBucket, meanwhile func()) {
			b.scan = func(context.Context, string) error { meanwhile(); return nil }
		}},
		{"after the first one's listing", func(b *hookedBucket, meanwhile func()) { b.listed = meanwhile }},
		{"between the first one's read and write of a record", func(b *hookedBucket, meanwhile func()) {
			b.read = func(key string) {
				if !isPushKey(key) {
					meanwhile()
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := newMemBucket()
			seedRecord(t, bucket, Record{PullRequest: seeded, Base: "main"})
			subs := staticSubscribers{seeded: {"s1"}, opens: {"s2"}}
			hooked := &hookedBucket{memBucket: bucket}
			first, second := listenerOn(hooked, subs), listenerOn(bucket, subs)
			met := false
			tc.at(hooked, sync.OnceFunc(func() {
				met = true
				if err := second.Observe(t.Context(), "pull_request", pullRequestBody("opened", "open", "main")); err != nil {
					t.Error(err)
				}
				if err := second.Scan(); err != nil {
					t.Error(err)
				}
				requireMarked(t, bucket, map[PullRequest]bool{seeded: true, opens: true})
			}))
			answerPush(t, first, "main")
			if err := first.WorkPushes(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !met {
				t.Fatal("the two listeners did not meet")
			}
			requireMarked(t, bucket, map[PullRequest]bool{seeded: true, opens: true})
		})
	}
}

func TestAPushDuringTheWorkOnAnEarlierOneOfItsBranchKeepsItsNote(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	hooked := &hookedBucket{memBucket: bucket}
	first, second := listenerOn(hooked, staticSubscribers{}), listenerOn(bucket, staticSubscribers{})
	var atSecondPush uint64
	hooked.listed = sync.OnceFunc(func() {
		r, _ := readRecord(t, bucket, testPR)
		atSecondPush = r.OwedSeq
		answerPush(t, second, "main")
	})
	answerPush(t, first, "main")
	if err := first.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if notes := notesIn(t, bucket); len(notes) != 1 {
		t.Fatalf("the end of the first push's work left the notes %v, want the second push's", notes)
	}
	if err := second.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
	if r, _ := readRecord(t, bucket, testPR); r.OwedSeq <= atSecondPush {
		t.Errorf("the record is at sequence %d, want one past the %d it had at the second push", r.OwedSeq, atSecondPush)
	}
}

func TestAPushMarksARecordThatAReplicaDoesNotHaveYet(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	listener := listenerOn(&emptyReplicaBucket{bucket}, staticSubscribers{})
	answerPush(t, listener, "main")
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
}

type emptyReplicaBucket struct{ *memBucket }

func (b *emptyReplicaBucket) Get(string) ([]byte, uint64, error) {
	return nil, 0, nats.ErrKeyNotFound
}

func TestAPushMarksARecordThatIsTooLargeOnlyInAReplicasOldCopy(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main", Queued: []Delivery{{Event: Event{Head: "h", Base: "main"}, Session: strings.Repeat("s", 1000)}}})
	large := bucket.values[Key(testPR)]
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	replica := &laggingBucket{memBucket: bucket, behind: map[string]memValue{Key(testPR): large}}
	limited := &limitedBucket{laggingBucket: replica, limit: len(large.value)}
	listener := listenerOn(limited, staticSubscribers{})
	answerPush(t, listener, "main")
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if limited.refused != 1 {
		t.Fatalf("the bucket refused %d values for their size, want 1: the mark on the replica's old copy", limited.refused)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
}

type limitedBucket struct {
	*laggingBucket
	limit, refused int
}

func (b *limitedBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if len(value) > b.limit {
		b.refused++
		return 0, fmt.Errorf("%w: a value of %d bytes", bus.ErrTooLarge, len(value))
	}
	return b.laggingBucket.Update(key, value, last)
}

func TestRunPushesTriesAFailedPushAgainAndListsOnceForThePushesThatWaited(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		bucket := newMemBucket()
		onMain, onRelease := numberedPR(1), numberedPR(2)
		seedRecord(t, bucket, Record{PullRequest: onMain, Base: "main"})
		seedRecord(t, bucket, Record{PullRequest: onRelease, Base: "release"})
		var mu sync.Mutex
		var listings []string
		made := func() []string {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(listings)
		}
		listener := listenerOn(&hookedBucket{memBucket: bucket, scan: func(_ context.Context, filter string) error {
			mu.Lock()
			defer mu.Unlock()
			listings = append(listings, filter)
			if len(listings) == 1 {
				return nats.ErrTimeout
			}
			return nil
		}}, staticSubscribers{})
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); listener.RunPushes(ctx) }()
		defer func() { stop(); <-ended }()

		answerPush(t, listener, "main")
		synctest.Wait()
		for range 2 {
			answerPush(t, listener, "release")
		}
		synctest.Wait()
		if first := made(); len(first) != 1 || len(notesIn(t, bucket)) != 2 {
			t.Fatalf("after a failed listing the work made %d listings and left the notes %v, want 1 and one for each branch", len(first), notesIn(t, bucket))
		}
		synctest.Sleep(PublishInterval)
		requireMarked(t, bucket, map[PullRequest]bool{onMain: true, onRelease: true})
		if both := made(); len(both) != 2 {
			t.Errorf("the pushes that waited took the listings %v, want one more for their repository", both[1:])
		}

		if _, _, err := update(bucket, onMain, false, func(r *Record) error { r.Owed = false; return nil }); err != nil {
			t.Fatal(err)
		}
		answerPush(t, listener, "main")
		synctest.Wait()
		requireMarked(t, bucket, map[PullRequest]bool{onMain: true})
	})
}

func TestEachListingOfTheRecordsPassesOverAPushNote(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	answerPush(t, listenerOn(bucket, staticSubscribers{}), "main")
	notes := notesIn(t, bucket)
	if len(notes) != 1 {
		t.Fatalf("the push left the notes %v, want one", notes)
	}
	key := notes[0].key()
	value, _, err := bucket.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	if IsKey(key) || wakes(key, value) {
		t.Errorf("the note %s reads as a pull request's record", key)
	}
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, nil))
	recs, err := records(t.Context(), bucket, AllKeys, log)
	if err != nil || len(recs) != 1 || recs[0].PullRequest != testPR {
		t.Errorf("the listing of the whole bucket gave %v (%v), want the one record", recs, err)
	}
	for _, filter := range []string{pullKeys, topicKeys} {
		if keyMatches(filter, key) {
			t.Errorf("Dispatch's listing of %s names the note %s", filter, key)
		}
	}
	other := listenerOn(bucket, staticSubscribers{testPR: {"s1"}})
	other.Log = log
	if err := errors.Join(other.RefreshSubscribed(t.Context()), other.PublishPending(t.Context())); err != nil {
		t.Fatal(err)
	}
	reader := &Reader{Bucket: func() (Bucket, error) { return bucket, nil }, Installation: byOwner, Log: log,
		GitHub: &afterInactiveTriggerGitHub{head: "h", mergeable: Mergeable}}
	reader.Pass(t.Context())
	if logs.Len() != 0 {
		t.Errorf("a pass beside the note logged:\n%s", logs.String())
	}
	if left := notesIn(t, bucket); len(left) != 1 {
		t.Errorf("the passes left the notes %v, want the push's untouched", left)
	}
}

func TestEachPushIsNotedUnderOneOfTheFixedKeys(t *testing.T) {
	t.Parallel()
	keys := map[string]bool{}
	for n := range pushKeys {
		keys[fmt.Sprintf("merge_push.%02d", n)] = true
	}
	used := map[string]bool{}
	for n := range 1000 {
		for _, branch := range []string{"team/fix *>. é", "main"} {
			note := pushNote{Owner: "a.b", Repo: fmt.Sprintf("c%d", n), Branch: branch}
			later := note
			later.ID = "later"
			if key := note.key(); !keys[key] || later.key() != key {
				t.Fatalf("%+v has the key %s and a later push to its branch %s, want one of the %d keys for both", note, key, later.key(), pushKeys)
			}
			used[note.key()] = true
		}
	}
	if len(used) != pushKeys {
		t.Errorf("2000 branches use %d keys, want all %d", len(used), pushKeys)
	}
}

func branchWithTheKeyOf(t testing.TB, branch string) string {
	t.Helper()
	return pushWithTheKeyOf(t, branch, func(other string) pushNote {
		return pushNote{Owner: testPR.Owner, Repo: testPR.Repo, Branch: other}
	}).Branch
}

func pushWithTheKeyOf(t testing.TB, branch string, push func(other string) pushNote) pushNote {
	t.Helper()
	key := pushNote{Owner: testPR.Owner, Repo: testPR.Repo, Branch: branch}.key()
	for n := range 100 * pushKeys {
		if other := push(fmt.Sprintf("other-%d", n)); other.key() == key {
			return other
		}
	}
	t.Fatalf("no other push shares the key of %s", branch)
	return pushNote{}
}

func TestPushesToTwoBranchesOfOneKeyKeepANoteEach(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		push func(other string) pushNote
	}{
		{"in one repository", func(other string) pushNote {
			return pushNote{Owner: testPR.Owner, Repo: testPR.Repo, Branch: other}
		}},
		{"of one name in two repositories of one owner", func(other string) pushNote {
			return pushNote{Owner: testPR.Owner, Repo: other, Branch: "main"}
		}},
		{"of one name in one repository name of two owners", func(other string) pushNote {
			return pushNote{Owner: other, Repo: testPR.Repo, Branch: "main"}
		}},
	} {
		for _, between := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, both at once %t", tc.name, between), func(t *testing.T) {
				bucket, other := newMemBucket(), pushWithTheKeyOf(t, "main", tc.push)
				onMain, onOther := numberedPR(1), PullRequest{Owner: other.Owner, Repo: other.Repo, Number: "2"}
				seedRecord(t, bucket, Record{PullRequest: onMain, Base: "main"})
				seedRecord(t, bucket, Record{PullRequest: onOther, Base: other.Branch})
				hooked := &hookedBucket{memBucket: bucket}
				first, second := listenerOn(hooked, staticSubscribers{}), listenerOn(bucket, staticSubscribers{})
				if between {
					noted := sync.OnceFunc(func() { answerPushTo(t, second, onOther, other.Branch) })
					hooked.read = func(string) { noted() }
				} else {
					answerPushTo(t, second, onOther, other.Branch)
				}
				answerPush(t, first, "main")
				if notes := notesIn(t, bucket); len(notes) != 2 {
					t.Fatalf("the two pushes left the notes %v, want one each", notes)
				}
				if err := first.WorkPushes(t.Context()); err != nil {
					t.Fatal(err)
				}
				left := notesIn(t, bucket)
				for i := range left {
					left[i].ID = ""
				}
				if !slices.Equal(left, []pushNote{other}) {
					t.Fatalf("the work on the push to main left the notes %v, want the one of %v", left, other)
				}
				if r, _ := readRecord(t, bucket, onOther); r.Owed {
					t.Error("the work on the push to main marked a pull request on the other branch")
				}
				if err := second.WorkPushes(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireMarked(t, bucket, map[PullRequest]bool{onMain: true, onOther: true})
			})
		}
	}
}

func TestAPushIsNotedAfterManyOtherWritersOfItsKey(t *testing.T) {
	t.Parallel()
	const lostTries = 3 * updateAttempts
	bucket, other := newMemBucket(), branchWithTheKeyOf(t, "main")
	second := listenerOn(bucket, staticSubscribers{})
	meanwhile, calls := 2*lostTries, 0
	first := listenerOn(&hookedBucket{memBucket: bucket, call: func() error {
		if calls++; calls <= meanwhile {
			answerPush(t, second, other)
		}
		return nil
	}}, staticSubscribers{})
	answerPush(t, first, "main")
	if calls != meanwhile+2 {
		t.Errorf("the note took %d calls, want %d lost tries of two calls and one that wrote", calls, lostTries)
	}
	if notes := notesIn(t, bucket); len(notes) != 2 {
		t.Errorf("the pushes to two branches left the notes %v, want the last one of each", notes)
	}
}

func TestAPushIsNotedOverAValueThatHoldsNoNotes(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	if _, err := bucket.Create(pushNote{Owner: testPR.Owner, Repo: testPR.Repo, Branch: "main"}.key(), []byte("{")); err != nil {
		t.Fatal(err)
	}
	listener := listenerOn(bucket, staticSubscribers{})
	if err := listener.Scan(); err != nil {
		t.Fatalf("a scan failed at the value: %v", err)
	}
	answerPush(t, listener, "main")
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
}

func TestAPushWhoseNoteIsNotStoredIsAnsweredWithTheFailure(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]int{"its read fails": 0, "its write fails": 1} {
		bucket, calls := newMemBucket(), 0
		listener := listenerOn(&hookedBucket{memBucket: bucket, call: func() error {
			if calls++; calls > answered {
				return nats.ErrTimeout
			}
			return nil
		}}, staticSubscribers{})
		if err := listener.Observe(t.Context(), "push", pushBody("main")); !errors.Is(err, nats.ErrTimeout) {
			t.Errorf("%s: the push was answered with %v, want the failure", name, err)
		}
		if kept := listener.noted.take(); len(kept) != 0 {
			t.Errorf("%s: the listener kept %v of a push that it did not answer", name, kept)
		}
	}
}

func TestAPushWhoseNoteHangsIsAnsweredAtItsDeadline(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		bucket, freed := newMemBucket(), make(chan struct{})
		listener := listenerOn(&hookedBucket{memBucket: bucket, call: func() error { <-freed; return nil }}, staticSubscribers{})
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		from := time.Now()
		err := listener.Observe(ctx, "push", pushBody("main"))
		if took := time.Since(from); !errors.Is(err, context.DeadlineExceeded) || took != time.Second {
			t.Errorf("the push was answered with %v after %s, want the end of its deadline after 1s", err, took)
		}
		close(freed)
		synctest.Wait()
	})
}

func TestARecordTooLargeToStoreIsNamedOnceForEachPushAndHoldsNothingUp(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		bucket := newMemBucket()
		healthy, large := numberedPR(1), numberedPR(2)
		seedRecord(t, bucket, Record{PullRequest: healthy, Base: "main"})
		seedRecord(t, bucket, Record{PullRequest: large, Base: "main"})
		size := 0
		listener := listenerOn(&hookedBucket{memBucket: bucket, write: func(key string, value []byte) error {
			if key != Key(large) {
				return nil
			}
			size = len(value)
			return fmt.Errorf("%w: a value of %d bytes", bus.ErrTooLarge, size)
		}}, staticSubscribers{})
		var logs strings.Builder
		listener.Log = slog.New(slog.NewTextHandler(&logs, nil))
		ctx, stop := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); listener.RunPushes(ctx) }()
		defer func() { stop(); <-ended }()
		for push := range 2 {
			answerPush(t, listener, "main")
			synctest.Sleep(10 * time.Minute)
			if r, _ := readRecord(t, bucket, healthy); r.OwedSeq != uint64(push+1) {
				t.Errorf("%d pushes marked the healthy pull request %d times, want once each", push+1, r.OwedSeq)
			}
			if notes := notesIn(t, bucket); len(notes) != 0 {
				t.Errorf("push %d left the notes %v, want none", push+1, notes)
			}
			line := fmt.Sprintf("repository=cybermonklabs/legion pull_request=2 branch=main record_bytes=%d ", size)
			if got := logs.String(); strings.Count(got, "level=ERROR") != push+1 || strings.Count(got, line) != push+1 || strings.Count(got, "level=") != push+1 {
				t.Errorf("%d pushes logged\n%swant one ERROR line for each, with %q", push+1, got, line)
			}
		}
	})
}

func TestTheListenerKeepsTheLastPushOfEachBranchWhileItsWorkFails(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	var listener *Listener
	failing := true
	hooked := &hookedBucket{memBucket: bucket, scan: func(context.Context, string) error {
		if !failing {
			return nil
		}
		answerPush(t, listener, "main")
		return nats.ErrTimeout
	}}
	listener = listenerOn(hooked, staticSubscribers{})
	for range 10 {
		for _, branch := range []string{"main", "release", "main"} {
			answerPush(t, listener, branch)
		}
		if err := listener.WorkPushes(t.Context()); !errors.Is(err, nats.ErrTimeout) {
			t.Fatalf("the work on the pushes gave %v, want the failure of its listing", err)
		}
	}
	listener.noted.mu.Lock()
	kept := len(listener.noted.notes)
	listener.noted.mu.Unlock()
	if kept != 2 {
		t.Errorf("after 40 pushes to two branches the listener keeps %d notes, want one for each branch", kept)
	}
	failing = false
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
}

func TestTwoPushesToOneBranchAreBothEndedInAnyOrder(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	listener := listenerOn(bucket, staticSubscribers{})
	answerPush(t, listener, "main")
	stored := listener.noted.take()
	answerPush(t, listener, "main")
	for _, earlier := range stored {
		listener.noted.add(earlier)
	}
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
}

func TestRunPushesWorksOffTheLastPushesAtItsEnd(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		bucket := newMemBucket()
		seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
		hangs := true
		listener := listenerOn(&hookedBucket{memBucket: bucket, scan: func(ctx context.Context, _ string) error {
			if hangs {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		}}, staticSubscribers{})
		ended, stop := context.WithCancel(t.Context())
		stop()
		answerPush(t, listener, "main")
		from := time.Now()
		listener.RunPushes(ended)
		if took := time.Since(from); took != lastPushWork || len(notesIn(t, bucket)) != 1 {
			t.Errorf("a listing that hangs held the end for %s and left the notes %v, want %s and the push's", took, notesIn(t, bucket), lastPushWork)
		}
		hangs = false
		listener.RunPushes(ended)
		requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
	})
}

func TestARepositoryWhoseWorkFailsLeavesTheOthersTheirs(t *testing.T) {
	t.Parallel()
	const orders = 20
	elsewhere := PullRequest{Owner: "other", Repo: "repo", Number: "9"}
	for range orders {
		bucket := newMemBucket()
		seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
		seedRecord(t, bucket, Record{PullRequest: elsewhere, Base: "main"})
		listener := listenerOn(failingListing(bucket), staticSubscribers{})
		for _, p := range []PullRequest{testPR, elsewhere} {
			if err := listener.Observe(t.Context(), "push", pushTo(p, "main")); err != nil {
				t.Fatal(err)
			}
		}
		if err := listener.WorkPushes(t.Context()); !errors.Is(err, nats.ErrTimeout) {
			t.Fatalf("the work on the pushes gave %v, want the failure of one repository's listing", err)
		}
		if r, _ := readRecord(t, bucket, elsewhere); !r.Owed {
			t.Fatal("the failure of one repository left another one's pull request unmarked")
		}
		if notes := notesIn(t, bucket); len(notes) != 1 || notes[0].Owner != testPR.Owner {
			t.Fatalf("the work left the notes %v, want the failed repository's", notes)
		}
	}
}

func failingListing(bucket *memBucket) *hookedBucket {
	return &hookedBucket{memBucket: bucket, scan: func(_ context.Context, filter string) error {
		if filter == RepositoryKeys(testPR.Owner, testPR.Repo) {
			return nats.ErrTimeout
		}
		return nil
	}}
}

func TestAScanWhosePushWorkFailsRenewsTheSubscribedAndSaysSo(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	elsewhere := PullRequest{Owner: "other", Repo: "repo", Number: "9"}
	seedRecord(t, bucket, Record{PullRequest: elsewhere, Base: "main"})
	listener := listenerOn(failingListing(bucket), staticSubscribers{elsewhere: {"s1"}})
	answerPush(t, listener, "main")
	if err := listener.Scan(); !errors.Is(err, nats.ErrTimeout) {
		t.Errorf("the scan gave %v, want the failure of its work on the push", err)
	}
	if r, _ := readRecord(t, bucket, elsewhere); r.InterestUntil == 0 {
		t.Error("the scan did not renew the subscribed pull request of another repository")
	}
}

func TestAScanWhosePushWorkFailsStillCopiesAndPrunes(t *testing.T) {
	t.Parallel()
	conflicting := PullRequest{Owner: "other", Repo: "repo", Number: "9"}
	merged := PullRequest{Owner: "other", Repo: "repo", Number: "10"}
	listener, bucket, stream := newTestListener(staticSubscribers{conflicting: {"s1", "s2"}})
	standing := confirmedRecord(time.Unix(100, 0))
	standing.PullRequest = conflicting
	seedRecord(t, bucket, standing)
	seedRecord(t, bucket, Record{PullRequest: merged, Closed: true, ClosedAt: 1, Merged: true})
	listener.Bucket = failingListing(bucket)
	answerPush(t, listener, "main")
	if err := listener.Scan(); !errors.Is(err, nats.ErrTimeout) {
		t.Fatalf("the scan gave %v, want the failure of its work on the push", err)
	}
	if r, _ := readRecord(t, bucket, conflicting); len(stream.stored) != 1 || !slices.Contains(r.Delivered["h"], "s2") {
		t.Errorf("the scan stored %d copies of the standing conflict and left delivered %v, want the copy for s2 stored and recorded", len(stream.stored), r.Delivered)
	}
	if _, kept := readRecord(t, bucket, merged); kept {
		t.Error("the scan left the record of a merged pull request")
	}
}

func TestAScanRenewsTheSubscribedBeforeItsWorkOnPushes(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	elsewhere := PullRequest{Owner: "other", Repo: "repo", Number: "9"}
	seedRecord(t, bucket, Record{PullRequest: elsewhere, Base: "main"})
	worked := false
	listener := listenerOn(&hookedBucket{memBucket: bucket, scan: func(_ context.Context, filter string) error {
		if filter == RepositoryKeys(testPR.Owner, testPR.Repo) {
			worked = true
			if r, _ := readRecord(t, bucket, elsewhere); r.InterestUntil == 0 {
				t.Error("the scan began its work on the push before it renewed the subscribed pull request of another repository")
			}
		}
		return nil
	}}, staticSubscribers{elsewhere: {"s1"}})
	answerPush(t, listener, "main")
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if !worked {
		t.Fatal("the scan did not work on the push")
	}
}

func TestAScanReadsTheFollowersOnceForEveryRepositoryWithANotedPush(t *testing.T) {
	t.Parallel()
	bucket := newMemBucket()
	elsewhere := PullRequest{Owner: "other", Repo: "repo", Number: "9"}
	subscribers := &countedReads{Followers: staticSubscribers{testPR: {"s1"}, elsewhere: {"s2"}}}
	listener := listenerOn(bucket, subscribers)
	for _, p := range []PullRequest{testPR, elsewhere} {
		seedRecord(t, bucket, Record{PullRequest: p, Base: "main"})
		answerPushTo(t, listener, p, "main")
	}
	before := subscribers.reads
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true, elsewhere: true})
	if reads := subscribers.reads - before; reads != 1 {
		t.Errorf("the scan read the followers %d times, want once for the whole scan", reads)
	}
}

func TestAScanCopiesNoConflictThatANotedPushMayHaveCleared(t *testing.T) {
	t.Parallel()
	listener, bucket, stream := newTestListener(staticSubscribers{testPR: {"s1", "s2"}})
	seedRecord(t, bucket, confirmedRecord(time.Unix(100, 0)))
	answerPush(t, listener, "main")
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	requireMarked(t, bucket, map[PullRequest]bool{testPR: true})
	if len(stream.stored) != 0 {
		t.Errorf("the scan stored %d copies of the conflict confirmed before the push, want none until the next read", len(stream.stored))
	}
}

func TestTwoBranchesOfOneBatchAreMarkedThroughTheIndex(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	onMain, onRelease, onOther := numberedPR(1), numberedPR(2), numberedPR(3)
	createPushRecord(t, bucket, Record{PullRequest: onMain, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: onRelease, Base: "release"})
	createPushRecord(t, bucket, Record{PullRequest: onOther, Base: "other"})
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)
	answerPush(t, listener, "main")
	answerPush(t, listener, "release")
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, onMain, 1)
	requirePushOwed(t, bucket, onRelease, 1)
	requirePushOwed(t, bucket, onOther, 0)
	if scans := counted.scans.Load(); scans != 0 {
		t.Errorf("the work on the two pushes listed the records %d times, want 0: the index is current", scans)
	}
}

func holdLeaderQuestion(proxy *testnats.Proxy) *testnats.Withheld {
	return proxy.Withhold("$JS.API.STREAM.INFO."+mergeStateStream, "")
}

func waitForIndexAtTheTail(t *testing.T, index *pushIndex, client *bus.Client) {
	t.Helper()
	testwait.Until(t, "the index to apply the last write", func() (uint64, bool) {
		info, err := client.JS().StreamInfo(mergeStateStream)
		if err != nil {
			t.Fatal(err)
		}
		index.mu.RLock()
		defer index.mu.RUnlock()
		return index.applied, index.applied == info.State.LastSeq
	})
}

func TestAnIndexThatEndsBetweenTwoBranchesOfOneBatchLosesNeither(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	onMain, onRelease := numberedPR(1), numberedPR(2)
	createPushRecord(t, bucket, Record{PullRequest: onMain, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: onRelease, Base: "release"})
	startPushWatchWithHeldTimers(t, listener, connect(t, proxy.URL(), noEnvironment))
	index := waitForPushIndex(t, listener)
	answerPush(t, listener, "main")
	answerPush(t, listener, "release")
	waitForIndexAtTheTail(t, index, client)

	aboutMain := holdLeaderQuestion(proxy)
	t.Cleanup(aboutMain.Drop)
	worked := make(chan error, 1)
	go func() { worked <- listener.WorkPushes(t.Context()) }()
	testwait.Receive(t, "the leader question about the first branch", aboutMain.Held())
	aboutRelease := holdLeaderQuestion(proxy)
	t.Cleanup(aboutRelease.Drop)
	aboutMain.Release()
	testwait.Receive(t, "the leader question about the second branch", aboutRelease.Held())
	proxy.Cut()
	if err := testwait.Receive(t, "the work on the two pushes", worked); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, onMain, 1)
	requirePushOwed(t, bucket, onRelease, 1)
	if scans := counted.scans.Load(); scans != 1 {
		t.Errorf("the work on the two pushes listed the records %d times, want once for the branch that the index did not answer", scans)
	}
}

func TestAPushUsesTheIndexThroughOtherWritesDuringItsQuestions(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startPushWatchWithHeldTimers(t, listener, connect(t, proxy.URL(), noEnvironment))
	index := waitForPushIndex(t, listener)
	answerPush(t, listener, "main")
	waitForIndexAtTheTail(t, index, client)

	question := holdLeaderQuestion(proxy)
	t.Cleanup(question.Drop)
	worked := make(chan error, 1)
	go func() { worked <- listener.WorkPushes(t.Context()) }()
	for other := range 5 {
		testwait.Receive(t, "the next leader question about the push", question.Held())
		createPushRecord(t, bucket, Record{PullRequest: numberedPR(other + 1), Base: "release"})
		next := holdLeaderQuestion(proxy)
		t.Cleanup(next.Drop)
		question.Release()
		question = next
	}
	question.Release()
	if err := testwait.Receive(t, "the work on the push", worked); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	if scans := counted.scans.Load(); scans != 0 {
		t.Errorf("the work on the push listed the records %d times, want 0: the watch followed each other write", scans)
	}
}
