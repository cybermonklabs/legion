package mergestate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAnUnrelatedBasePushReadsNoMergeStateRecord(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	seedRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)
	if err := observePush(t.Context(), listener, "cybermonklabs", "legion", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 0, 0, 0)
}

func TestABasePushAsksTheLeaderOnceWithMatchingOpenPullRequests(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	other := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	legacy := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "20"}
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: other, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: legacy})
	deleted := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "21"}
	createPushRecord(t, bucket, Record{PullRequest: deleted, Base: "main"})
	kv, err := client.JS().KeyValue(bus.MergeStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := kv.Delete(Key(deleted)); err != nil {
		t.Fatal(err)
	}
	topic := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "22", TopicOnly: true}
	createPushRecord(t, bucket, Record{PullRequest: topic})
	closed := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "23"}
	createPushRecord(t, bucket, Record{PullRequest: closed, Base: "main", Closed: true})
	info, err := client.JS().StreamInfo(mergeStateStream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 6 || info.State.NumSubjects != 6 {
		t.Fatalf("the fixture holds %d messages on %d subjects, want six including the delete marker", info.State.Msgs, info.State.NumSubjects)
	}
	startPushWatchWithHeldTimers(t, listener, watcher)
	waitForPushIndex(t, listener)

	before := len(proxy.Traffic().APIRequests)
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	for _, pull := range []PullRequest{testPR, other, legacy} {
		requirePushOwed(t, bucket, pull, 1)
	}
	requirePushReads(t, counted, 0, 0, 3)
	var questions int
	for _, request := range proxy.Traffic().APIRequests[before:] {
		if request.Subject == "$JS.API.STREAM.INFO."+mergeStateStream {
			questions++
		}
	}
	if questions != 1 {
		t.Fatalf("push asked JetStream for stream info %d times, want one", questions)
	}
}

func TestARefillFromAnEarlierReadLeavesTheNewReadRunning(t *testing.T) {
	t.Parallel()
	index := &pushIndex{refill: make(chan struct{})}
	read := kvwatch.Read{Epoch: 1}
	index.BeginRead(read)
	first := index.read
	index.BeginRead(read)

	index.refillRead(first)
	select {
	case <-index.refill:
		t.Fatal("a refill requested by the first read stopped the second read on the same stream")
	default:
	}

	index.refillRead(index.read)
	select {
	case <-index.refill:
	default:
		t.Fatal("the current read could not request its own refill")
	}
}

func TestABasePushDoesNotReadAPurgedMergedPullRequest(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	other := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: other, Base: "release"})
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 0, 0, 1)
	observeRetirementClose(t, listener, true)
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "elsewhere"); err != nil {
		t.Fatal(err)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bucket.Get(Key(testPR)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the merged pull request is still in JetStream after the scan: %v", err)
	}
	info, err := client.JS().StreamInfo(mergeStateStream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("JetStream has %d records after the merge; want only the unrelated one", info.State.Msgs)
	}
	requirePushOwed(t, bucket, other, 0)
	counted.scans.Store(0)
	counted.scansRead.Store(0)
	counted.gets.Store(0)

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 0, 0, 0)
}

func TestABasePushUsesTheIndexAfterTheStreamTailWasPurgedBeforeTheWatch(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	tail := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: tail, Base: "main"})
	_, revision, err := bucket.Get(Key(tail))
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(Key(tail), revision); err != nil {
		t.Fatal(err)
	}
	info, err := client.JS().StreamInfo(mergeStateStream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 || info.State.LastSeq != revision || info.State.FirstSeq >= revision {
		t.Fatalf("the stream after purging its tail at sequence %d has state %+v", revision, info.State)
	}
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 0)
	requirePushReads(t, counted, 0, 0, 0)
}

func TestABasePushRefillsAfterTheStreamTailWasPurgedBeforeDelivery(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	startTestPushWatch(t, listener, client)
	before := waitForPushIndex(t, listener)
	resume := pausePushWatch(t, before)
	tail := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: tail, Base: "main"})
	_, revision, err := bucket.Get(Key(tail))
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(Key(tail), revision); err != nil {
		t.Fatal(err)
	}
	resume()

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 1, 1, 0)
	waitForRefilledPushIndex(t, listener, before)
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 0)
	requirePushReads(t, counted, 1, 1, 0)
}

func TestABasePushRefillsAfterAWriteInterruptsPurgeReconciliation(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	purged := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: purged, Base: "release"})
	startTestPushWatch(t, listener, watcher)
	before := waitForPushIndex(t, listener)
	_, revision, err := bucket.Get(Key(purged))
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(Key(purged), revision); err != nil {
		t.Fatal(err)
	}
	listing := proxy.WithholdDelivery("", `"subjects":{`)
	defer listing.Drop()
	pushed := make(chan error, 1)
	go func() { pushed <- observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main") }()
	testwait.Receive(t, "the leader's key listing to be held", listing.Held())
	other := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "20"}
	createPushRecord(t, bucket, Record{PullRequest: other, Base: "release"})
	listing.Release()

	if err := testwait.Receive(t, "the first push to finish", pushed); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushReads(t, counted, 1, 2, 1)
	waitForRefilledPushIndex(t, listener, before)

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "elsewhere"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 1, 2, 1)
}

func TestACanceledBasePushLeavesTheWatchAvailableForTheNextPush(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	purged := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: purged, Base: "release"})
	startTestPushWatch(t, listener, watcher)
	index := waitForPushIndex(t, listener)
	_, revision, err := bucket.Get(Key(purged))
	if err != nil {
		t.Fatal(err)
	}
	if err := bucket.Delete(Key(purged), revision); err != nil {
		t.Fatal(err)
	}

	listing := proxy.WithholdDelivery("", `"subjects":{`)
	defer listing.Drop()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pushed := make(chan bool, 1)
	go func() {
		_, current := index.pulls(ctx, RepositoryKeys(testPR.Owner, testPR.Repo), "main")
		pushed <- current
	}()
	testwait.Receive(t, "the canceled push to reach the leader's key listing", listing.Held())
	cancel()
	if testwait.Receive(t, "the canceled push to stop using the index", pushed) {
		t.Fatal("the canceled push used the index without the key listing")
	}
	if !index.following() {
		t.Fatal("canceling the push invalidated the watch")
	}
	listing.Release()

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushReads(t, counted, 0, 0, 1)
}

func TestABasePushReadsAMergedPullRequestWhileItsRecordIsHeld(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)

	observeRetirementClose(t, listener, true)
	requirePushOwed(t, bucket, testPR, 1)
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 2)
	requirePushReads(t, counted, 0, 0, 2)
}

func TestABasePushSkipsAKeyPurgedBeforeTheWatchReadItsMerge(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startTestPushWatch(t, listener, client)
	resume := pausePushWatch(t, waitForPushIndex(t, listener))

	writer := connect(t, client.Connection().ConnectedUrl(), noEnvironment)
	otherBucket := &Bound{Client: writer}
	otherListener := &Listener{Bucket: otherBucket, Subscribers: staticSubscribers{}}
	observeRetirementClose(t, otherListener, true)
	if err := otherListener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := otherBucket.Get(Key(testPR)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("the other listener did not purge the merged record: %v", err)
	}
	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, otherBucket, Record{PullRequest: last, Base: "main"})
	resume()

	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 1)
	requirePushReads(t, counted, 0, 0, 1)
}

func TestABasePushSelectsTheOpenPullRequestsItCanChange(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	const total = 7118
	main := PullRequest{Owner: "Fixture", Repo: "a.b", Number: "1"}
	legacy := PullRequest{Owner: "Fixture", Repo: "a.b", Number: "2"}
	sameKeyRepository := PullRequest{Owner: "Fixture", Repo: "a=b", Number: "3"}
	otherCase := PullRequest{Owner: "fixture", Repo: "a.b", Number: "4"}
	otherBase := PullRequest{Owner: "Fixture", Repo: "a.b", Number: "5"}
	closed := PullRequest{Owner: "Fixture", Repo: "a.b", Number: "6"}
	topic := PullRequest{Owner: "Fixture", Repo: "a.b", Number: "7", TopicOnly: true}
	for _, r := range []Record{
		{PullRequest: main, Base: "release/v2"},
		{PullRequest: sameKeyRepository, Base: "release/v2", MovedTo: &otherCase},
		{PullRequest: otherCase, Base: "release/v2"},
		{PullRequest: otherBase, Base: "Release/v2"},
		{PullRequest: closed, Base: "release/v2", Closed: true},
		{PullRequest: topic},
	} {
		createPushRecord(t, bucket, r)
	}
	if _, err := bucket.Create(Key(legacy), []byte(`{"owner":"Fixture","repo":"a.b","number":"2"}`)); err != nil {
		t.Fatalf("store a pre-base record: %v", err)
	}
	for n := 8; n <= total; n++ {
		p := PullRequest{Owner: "Fixture", Repo: "a.b", Number: fmt.Sprint(n)}
		createPushRecord(t, bucket, Record{PullRequest: p, Base: "release/v2", Closed: true})
	}
	info, err := client.JS().StreamInfo(mergeStateStream)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != total {
		t.Fatalf("the merge-state fixture has %d records, want %d", info.State.Msgs, total)
	}
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)
	if _, _, err := update(bucket, topic, false, func(r *Record) error {
		r.Base = "release/v2"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := observePush(t.Context(), listener, "Fixture", "a.b", "release/v2"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []PullRequest{main, legacy, sameKeyRepository} {
		requirePushOwed(t, bucket, p, 1)
	}
	for _, p := range []PullRequest{closed, otherCase, otherBase, topic} {
		requirePushOwed(t, bucket, p, 0)
	}
	requirePushReads(t, counted, 0, 0, 3)

	if err := observePush(t.Context(), listener, "Fixture", "a.b", "elsewhere"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, legacy, 2)
	requirePushReads(t, counted, 0, 0, 4)
}

func TestABasePushFollowsBaseChangesClosingAndReopening(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)

	for _, step := range []struct {
		base   string
		closed bool
		branch string
		owed   uint64
	}{
		{base: "release", branch: "main", owed: 0},
		{base: "release", branch: "release", owed: 1},
		{base: "release", closed: true, branch: "release", owed: 1},
		{base: "release", branch: "release", owed: 2},
	} {
		if _, _, err := update(bucket, testPR, false, func(r *Record) error {
			r.Base = step.base
			r.Closed = step.closed
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, step.branch); err != nil {
			t.Fatal(err)
		}
		requirePushOwed(t, bucket, testPR, step.owed)
	}
	requirePushReads(t, counted, 0, 0, 2)
}

func TestABasePushCatchesUpWithAWriteFromAnotherConnection(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	replies := testnats.StartReplyHold(t, client.Connection().ConnectedUrl())
	proxy := testnats.StartProxy(t, replies.URL())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	startPushWatchWithHeldTimers(t, listener, watcher)
	waitForPushIndex(t, listener)

	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	held := holdPushDelivery(proxy, last)
	defer held.Drop()
	createPushRecord(t, bucket, Record{PullRequest: last, Base: "main"})
	testwait.Receive(t, "the proxy to withhold the new pull request", held.Held())
	replied := replies.WatchReply("$JS.API.STREAM.INFO." + mergeStateStream)
	pushed := make(chan error, 1)
	go func() { pushed <- observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main") }()
	select {
	case <-replied:
		held.Release()
	case err := <-pushed:
		t.Fatalf("the push returned before asking the stream for its current revision: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the stream gave no answer for the push")
	}
	if err := testwait.Receive(t, "the push to finish after the watch catches up", pushed); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 1)
	requirePushReads(t, counted, 0, 0, 1)
}

func TestABasePushUsesItsProvenSelectionWhenAnotherWriteFollowsTheLeaderSample(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startPushWatchWithHeldTimers(t, listener, watcher)
	index := waitForPushIndex(t, listener)

	reply := proxy.WithholdDelivery("", `"type":"io.nats.jetstream.api.v1.stream_info_response"`)
	defer reply.Drop()
	pushed := make(chan error, 1)
	go func() { pushed <- observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main") }()
	testwait.Receive(t, "the leader to sample the stream before the new write", reply.Held())
	other := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	createPushRecord(t, bucket, Record{PullRequest: other, Base: "release"})
	_, revision, err := bucket.Get(Key(other))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the watch to apply the write after the leader sample", func() (uint64, bool) {
		index.mu.RLock()
		defer index.mu.RUnlock()
		return index.applied, index.applied == revision
	})
	reply.Release()
	if err := testwait.Receive(t, "the push to finish", pushed); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushOwed(t, bucket, other, 0)
	requirePushReads(t, counted, 0, 0, 1)
}

func TestABasePushScansWhenAnOverwriteKeepsTheWatchAtTheSameCount(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	replies := testnats.StartReplyHold(t, client.Connection().ConnectedUrl())
	proxy := testnats.StartProxy(t, replies.URL())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	_, purgedRevision, err := bucket.Get(Key(testPR))
	if err != nil {
		t.Fatal(err)
	}
	startPushWatchWithHeldTimers(t, listener, watcher)
	index := waitForPushIndex(t, listener)
	resume := pausePushWatch(t, index)
	if err := bucket.Delete(Key(testPR), purgedRevision); err != nil {
		t.Fatal(err)
	}
	matching := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "20"}
	createPushRecord(t, bucket, Record{PullRequest: matching, Base: "main"})
	createPushRecord(t, bucket, Record{PullRequest: last, Base: "release"})
	_, sampledRevision, err := bucket.Get(Key(last))
	if err != nil {
		t.Fatal(err)
	}
	replied := replies.WatchReply("$JS.API.STREAM.INFO." + mergeStateStream)
	pushed := make(chan error, 1)
	go func() { pushed <- observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main") }()
	testwait.Receive(t, "the leader to answer before the overwrite", replied)

	if _, _, err := update(bucket, matching, false, func(r *Record) error {
		r.InterestUntil = 1
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	held := holdPushDelivery(proxy, matching)
	defer held.Drop()
	resume()
	testwait.Receive(t, "the watch delivery of the replacement to be held", held.Held())
	testwait.Until(t, "the watch to have applied the sequence the first leader reply sampled", func() (uint64, bool) {
		index.mu.RLock()
		defer index.mu.RUnlock()
		return index.applied, index.applied == sampledRevision
	})
	if err := testwait.Receive(t, "the push to finish with the replacement still withheld", pushed); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, matching, 1)
	requirePushOwed(t, bucket, last, 0)
	requirePushReads(t, counted, 1, 2, 1)
}

func TestABasePushScansWhenTheWatchIsOneRecordBehind(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	startTestPushWatch(t, listener, watcher)
	waitForPushIndex(t, listener)

	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	held := holdPushDelivery(proxy, last)
	defer held.Drop()
	createPushRecord(t, bucket, Record{PullRequest: last, Base: "main"})
	testwait.Receive(t, "the proxy to withhold the new pull request", held.Held())
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 1)
	requirePushOwed(t, bucket, testPR, 0)
	requirePushReads(t, counted, 1, 2, 1)
	held.Release()
}

func TestABasePushScansBeforeTheWatchCompletesItsInitialRead(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR})
	held := holdPushDelivery(proxy, testPR)
	defer held.Drop()
	startTestPushWatch(t, listener, watcher)
	testwait.Receive(t, "the proxy to withhold the first snapshot's record", held.Held())
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushReads(t, counted, 1, 1, 1)
	held.Release()
}

func TestABasePushScansWhenTheWatchCannotReadTheStream(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})
	startPushWatchWithHeldTimers(t, listener, watcher)
	waitForPushIndex(t, listener)

	held := proxy.Withhold("$JS.API.STREAM.INFO."+mergeStateStream, "")
	defer held.Drop()
	pushed := make(chan error, 1)
	go func() { pushed <- observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main") }()
	testwait.Receive(t, "the proxy to withhold the push's stream-info request", held.Held())
	if err := testwait.Receive(t, "the push to finish while stream info is unavailable", pushed); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushReads(t, counted, 1, 1, 1)
}

func TestPushWatchBacksOffAfterFailedAttachments(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher, err := bus.Connect([]string{proxy.URL()}, bus.WithEnvironment(noEnvironment), bus.WithRequestWait(250*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.Close)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "main"})

	retries := clocktest.New(time.Now())
	blocked := proxy.Withhold("", `"deliver_policy":"last_per_subject"`)
	defer blocked.Drop()
	runTestPushWatch(t, func(ctx context.Context) {
		listener.watchPushes(ctx, watcher, retries)
	})
	var previous time.Duration
	for attempt := 1; attempt <= 2; attempt++ {
		due := retries.AwaitArmed(t, "failed attachment retry", 1)
		if len(due) != 1 {
			t.Fatalf("retry %d armed %d timers, want one", attempt, len(due))
		}
		delay := due[0].Sub(retries.Now())
		if delay <= previous {
			t.Fatalf("retry %d due in %s, want a longer delay than %s", attempt, delay, previous)
		}
		previous = delay
		retries.Advance(delay - time.Nanosecond)
		if requests := blocked.Requests(); requests != attempt {
			t.Fatalf("watch sent %d attachment requests before retry %d was due, want %d", requests, attempt, attempt)
		}
		if attempt == 2 {
			blocked.Drop()
		}
		retries.Advance(time.Nanosecond)
	}
	waitForPushIndex(t, listener)
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, testPR, 1)
	requirePushReads(t, counted, 0, 0, 1)
}

func TestABasePushRefillsAfterTheNATSConnectionChanges(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	startTestPushWatch(t, listener, watcher)
	old := waitForPushIndex(t, listener)

	proxy.Cut()
	old.conn.Close()
	testwait.Receive(t, "the client to signal that the old connection has changed", old.changed)
	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	held := holdPushDelivery(proxy, last)
	defer held.Drop()
	createPushRecord(t, bucket, Record{PullRequest: last, Base: "main"})

	proxy.Restore()
	replacement, err := bus.RequestOnConnection(testwait.Context(t), watcher, func(context.Context) (bool, error) {
		return watcher.Connection() != old.conn, nil
	})
	if err != nil || !replacement {
		t.Fatalf("open a replacement NATS connection: changed=%t, err=%v", replacement, err)
	}
	testwait.Receive(t, "the proxy to withhold the replacement connection's snapshot record", held.Held())
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 1)
	requirePushReads(t, counted, 1, 2, 1)

	held.Release()
	fresh := waitForPushIndex(t, listener)
	if fresh == old || fresh.conn == old.conn || fresh.conn != watcher.Connection() {
		t.Fatal("the current index does not follow the replacement connection")
	}
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 2)
	requirePushReads(t, counted, 1, 2, 2)
}

func TestABasePushDropsTheOldIndexWhenTheBucketIsRecreated(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
	watcher := connect(t, proxy.URL(), noEnvironment)
	createPushRecord(t, bucket, Record{PullRequest: testPR, Base: "release"})
	retries := clocktest.New(time.Now())
	runTestPushWatch(t, func(ctx context.Context) {
		listener.watchPushes(ctx, watcher, retries)
	})
	old := waitForPushIndex(t, listener)
	_, oldStream := old.watcher.StreamHandle()
	gone := proxy.WithholdDelivery("", fmt.Sprintf(`"err_code":%d`, nats.JSErrCodeStreamNotFound))
	defer gone.Drop()

	if err := client.JS().DeleteKeyValue(bus.MergeStateBucket); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "JetStream's reply that the old stream disappeared", gone.Held())
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	last := PullRequest{Owner: testPR.Owner, Repo: testPR.Repo, Number: "19"}
	held := holdPushDelivery(proxy, last)
	defer held.Drop()
	createPushRecord(t, bucket, Record{PullRequest: last, Base: "main"})
	gone.Release()
	if seen := testwait.Until(t, "the recreated bucket's snapshot or a retry timer", func() (bool, bool) {
		snapshot := held.Count() != 0
		return snapshot, snapshot || retries.Arms() != 0
	}); !seen {
		t.Fatal("the completed watch backed off after its bucket was recreated")
	}
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, last, 1)
	requirePushReads(t, counted, 1, 1, 1)
	held.Release()
	fresh := waitForPushIndex(t, listener)
	_, stream := fresh.watcher.StreamHandle()
	if stream.Equal(oldStream) || stream.IsZero() {
		t.Fatalf("the current index follows stream created at %v, want a different stream from %v", stream, oldStream)
	}
	if err := observePush(t.Context(), listener, testPR.Owner, testPR.Repo, "release"); err != nil {
		t.Fatal(err)
	}
	requirePushReads(t, counted, 1, 1, 1)
}

func TestABasePushIgnoresPayloadsWithTheWrongPullRequestKey(t *testing.T) {
	t.Parallel()
	listener, counted, bucket, client := newPushTestListener(t)
	pull := PullRequest{Owner: "example", Repo: "demo", Number: "1"}
	wrongKey := PullRequest{Owner: "example", Repo: "demo", Number: "2"}
	createPushRecord(t, bucket, Record{PullRequest: pull, Base: "release"})
	if _, err := bucket.Create(Key(wrongKey), []byte(`{"owner":"example","repo":"demo","number":"1","base":"main"}`)); err != nil {
		t.Fatal(err)
	}
	startTestPushWatch(t, listener, client)
	waitForPushIndex(t, listener)
	if err := observePush(t.Context(), listener, "example", "demo", "main"); err != nil {
		t.Fatal(err)
	}
	requirePushOwed(t, bucket, pull, 0)
	requirePushReads(t, counted, 0, 0, 0)
}

func newPushTestListener(t *testing.T) (*Listener, *pushBucketReads, *Bound, *bus.Client) {
	t.Helper()
	client := connect(t, testnats.URL(t), noEnvironment)
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &Bound{Client: client}
	counted := &pushBucketReads{Bucket: bucket}
	listener := &Listener{Bucket: counted, Subscribers: staticSubscribers{}, Log: slog.New(slog.DiscardHandler)}
	return listener, counted, bucket, client
}

func pausePushWatch(t *testing.T, index *pushIndex) func() {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := index.watcher.KV().Streams().Stream(ctx, mergeStateStream)
	if err != nil {
		t.Fatal(err)
	}
	consumers := stream.ConsumerNames(ctx)
	var names []string
	for name := range consumers.Name() {
		names = append(names, name)
	}
	if err := consumers.Err(); err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 {
		t.Fatalf("merge-state stream has watch consumers %v, want one", names)
	}
	if _, err := stream.PauseConsumer(ctx, names[0], time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := stream.ResumeConsumer(ctx, names[0]); err != nil {
			t.Fatal(err)
		}
	}
}

func observePush(ctx context.Context, listener *Listener, owner, repo, branch string) error {
	return listener.Observe(ctx, "push", map[string]any{
		"ref":        "refs/heads/" + branch,
		"repository": map[string]any{"name": repo, "owner": map[string]any{"login": owner}},
	})
}

func holdPushDelivery(proxy *testnats.Proxy, p PullRequest) *testnats.Withheld {
	return proxy.WithholdDelivery("$KV."+bus.MergeStateBucket+"."+Key(p), "")
}

func createPushRecord(t *testing.T, b Bucket, r Record) {
	t.Helper()
	value, err := encode(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(Key(r.PullRequest), value); err != nil {
		t.Fatalf("create %s: %v", Key(r.PullRequest), err)
	}
}

func requirePushOwed(t *testing.T, b Bucket, p PullRequest, want uint64) {
	t.Helper()
	record, err := readOne(b, p)
	if err != nil {
		t.Fatal(err)
	}
	if record.OwedSeq != want || record.Owed != (want != 0) {
		t.Fatalf("%s owes a read %t at sequence %d after the push, want %t at sequence %d",
			Key(p), record.Owed, record.OwedSeq, want != 0, want)
	}
}

func requirePushReads(t *testing.T, b *pushBucketReads, scans, scanned, gets int64) {
	t.Helper()
	actual := [3]int64{b.scans.Load(), b.scansRead.Load(), b.gets.Load()}
	if actual != [3]int64{scans, scanned, gets} {
		t.Fatalf("push made %d scan(s) yielding %d record(s) and %d individual read(s); want %d, %d, %d",
			actual[0], actual[1], actual[2], scans, scanned, gets)
	}
}

func startTestPushWatch(t *testing.T, listener *Listener, client Watched, opts ...kvwatch.Option) {
	t.Helper()
	runTestPushWatch(t, func(ctx context.Context) {
		listener.watchPushes(ctx, client, clock.Real(), opts...)
	})
}

func runTestPushWatch(t *testing.T, watch func(context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		watch(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "merge-state push watch to stop", done)
	})
}

func startPushWatchWithHeldTimers(t *testing.T, listener *Listener, client Watched) {
	t.Helper()
	timers := clocktest.New(time.Now())
	startTestPushWatch(t, listener, client, kvwatch.WithNow(timers.Now), kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
		return timers.AfterFunc(d, f)
	}))
}

func waitForPushIndex(t *testing.T, listener *Listener) *pushIndex {
	t.Helper()
	return testwait.Until(t, "merge-state push watch to complete its read", func() (*pushIndex, bool) {
		index := listener.pushes.Load()
		return index, index != nil && index.following()
	})
}

func waitForRefilledPushIndex(t *testing.T, listener *Listener, before *pushIndex) {
	t.Helper()
	testwait.Until(t, "the merge-state push watch to start and finish a fresh read", func() (bool, bool) {
		after := listener.pushes.Load()
		refilled := after != nil && after != before && after.following()
		return refilled, refilled
	})
}

type pushBucketReads struct {
	Bucket
	scans, scansRead, gets atomic.Int64
}

func (b *pushBucketReads) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	b.scans.Add(1)
	return b.Bucket.Scan(ctx, filter, func(key string, value []byte) error {
		b.scansRead.Add(1)
		return visit(key, value)
	})
}

func (b *pushBucketReads) Get(key string) ([]byte, uint64, error) {
	b.gets.Add(1)
	return b.Bucket.Get(key)
}

func (b *pushBucketReads) GetFromLeader(key string) ([]byte, uint64, error) {
	b.gets.Add(1)
	return b.Bucket.GetFromLeader(key)
}
