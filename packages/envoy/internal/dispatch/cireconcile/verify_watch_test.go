package cireconcile

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var verifyWatchFilter = testnats.KVSubject(bus.CIStateBucket, "verify.*.*.*.*")

func (h *harness) followVerifyCreates() *testnats.ConsumerCreates {
	h.t.Helper()
	return testnats.FollowConsumerCreates(h.t, h.bus.Conn, "KV_"+bus.CIStateBucket)
}

func verifyCreatesOf(creates []testnats.ConsumerCreate) []testnats.ConsumerCreate {
	return slices.DeleteFunc(creates, func(create testnats.ConsumerCreate) bool {
		return !strings.HasSuffix(create.Subject, "."+verifyWatchFilter)
	})
}

func (h *harness) verifyWatchConsumer() string {
	h.t.Helper()
	infos, err := bus.ListConsumers(h.natsGiveUp, h.bus.Connection(), "KV_"+bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("list the CI bucket's consumers: %v", err)
	}
	var names []string
	for _, info := range infos {
		if info.Config.FilterSubject == verifyWatchFilter {
			names = append(names, info.Name)
		}
	}
	if len(names) != 1 {
		h.t.Fatalf("the CI bucket's stream carries %d consumers of the verify requests (%v), want the watch's one", len(names), names)
	}
	return names[0]
}

func (h *harness) ciBucket() nats.KeyValue {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

func (h *harness) ciStreamInfo() *nats.StreamInfo {
	h.t.Helper()
	info, err := h.bus.JS().StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("read the CI bucket's stream: %v", err)
	}
	return info
}

func verifyRequestKey(head contracts.CIHead) string {
	return "verify." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
}

func verifyRequestValue(t *testing.T, head contracts.CIHead, episode uint64) []byte {
	t.Helper()
	value, err := json.Marshal(map[string]any{
		"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": episode,
	})
	if err != nil {
		t.Fatalf("encode the verify request of %+v: %v", head, err)
	}
	return value
}

func putVerifyRequest(t *testing.T, kv nats.KeyValue, head contracts.CIHead, episode uint64) (uint64, error) {
	t.Helper()
	return kv.Put(verifyRequestKey(head), verifyRequestValue(t, head, episode))
}

func (h *harness) mustPutVerifyRequest(kv nats.KeyValue, head contracts.CIHead, episode uint64) uint64 {
	h.t.Helper()
	revision, err := putVerifyRequest(h.t, kv, head, episode)
	if err != nil {
		h.t.Fatalf("write the verify request of %+v: %v", head, err)
	}
	return revision
}

func verifyHead(n int) contracts.CIHead {
	return contracts.CIHead{Owner: "answered", Repo: "requests", Number: strconv.Itoa(n), SHA: fmt.Sprintf("%040x", n)}
}

type listed struct {
	Requests []contracts.CIVerifyRequest
	Err      error
}

func (h *harness) listing() listed {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		return listed{Err: err}
	}
	requests, err := writer.VerifyRequests(h.ctx)
	return listed{Requests: requests, Err: err}
}

func (l listed) holds(head contracts.CIHead, revision uint64) bool {
	return l.Err == nil && slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool {
		return request.Head == head && request.Revision == revision
	})
}

func (l listed) holdsHead(head contracts.CIHead) bool {
	return slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool { return request.Head == head })
}

func (h *harness) waitListed(head contracts.CIHead, revision uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return testwait.Until(h.t, fmt.Sprintf("a listing of the verify request of %s at revision %d", head.SHA, revision), func() (contracts.CIVerifyRequest, bool) {
		got := h.listing()
		index := slices.IndexFunc(got.Requests, func(request contracts.CIVerifyRequest) bool {
			return request.Head == head && request.Revision == revision
		})
		if got.Err != nil || index < 0 {
			return contracts.CIVerifyRequest{}, false
		}
		return got.Requests[index], true
	})
}

// Twenty verify passes make one consumer create of a watch of the verify requests: the first pass
// makes the watch and every later pass lists from it. Each pass listed the requests, so a pass that
// made no watch because it never listed does not count as one that made none.
func TestTwentyVerifyPassesMakeOneWatchOfTheVerifyRequests(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	creates := h.followVerifyCreates()

	for range 20 {
		h.verifyPass()
	}

	if h.logged("ci verify did not list the verify requests") {
		t.Fatalf("a verify pass did not list the requests:\n%s", h.logs.String())
	}
	if got := verifyCreatesOf(creates.Take(t)); len(got) != 1 || got[0].DeliverPolicy != "last_per_subject" {
		t.Fatalf("twenty verify passes sent %d consumer creates of a watch of the verify requests (%+v), want one new watch", len(got), got)
	}
}

// A request written after the watch was made is listed, and once deleted it is not: the watch
// follows the bucket's puts and deletes rather than keeping what its first read found.
func TestTheVerifyWatchListsARequestWrittenAfterItAndNotOneDeleted(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	if first := h.listing(); first.Err != nil || len(first.Requests) != 0 {
		t.Fatalf("the first listing of an empty bucket answered %+v", first)
	}
	kv := h.ciBucket()
	head := verifyHead(1)
	revision := h.mustPutVerifyRequest(kv, head, 3)

	request := h.waitListed(head, revision)
	if request.Episode != 3 || request.Stream != h.ciStreamInfo().Created.UnixNano() {
		t.Fatalf("the listed request is %+v, want episode 3 and the stream the bucket is held in", request)
	}

	if err := kv.Delete(verifyRequestKey(head)); err != nil {
		t.Fatalf("delete the request: %v", err)
	}
	testwait.Until(t, "a listing without the deleted request", func() (listed, bool) {
		got := h.listing()
		return got, got.Err == nil && !got.holdsHead(head)
	})
}

type watchWaits struct {
	mu    sync.Mutex
	waits []*watchWait
}

type watchWait struct {
	delay   time.Duration
	fire    func()
	stopped atomic.Bool
}

func (w *watchWait) Stop() bool {
	return !w.stopped.Swap(true)
}

func (w *watchWaits) options() []kvwatch.Option {
	return []kvwatch.Option{
		kvwatch.WithAfterFunc(w.after),
		kvwatch.WithScanIdleAfterFunc(w.idleAfter),
	}
}

func (w *watchWaits) after(d time.Duration, fire func()) kvwatch.Timer {
	w.mu.Lock()
	defer w.mu.Unlock()
	wait := &watchWait{delay: d, fire: fire}
	w.waits = append(w.waits, wait)
	return wait
}

func (w *watchWaits) idleAfter(time.Duration, func()) kvwatch.Timer {
	return &watchWait{}
}

func (w *watchWaits) armed(t *testing.T, what string, delay time.Duration) *watchWait {
	t.Helper()
	w.mu.Lock()
	for i := len(w.waits) - 1; i >= 0; i-- {
		if w.waits[i].delay == delay && !w.waits[i].stopped.Load() {
			wait := w.waits[i]
			w.mu.Unlock()
			return wait
		}
	}
	w.mu.Unlock()
	t.Fatalf("the verify watch armed no %s (%s); armed waits: %v", what, delay, w.pending())
	return nil
}

func (w *watchWaits) pending() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	var delays []time.Duration
	for _, wait := range w.waits {
		if !wait.stopped.Load() {
			delays = append(delays, wait.delay)
		}
	}
	return delays
}

// After the bucket is deleted and created again, the listing answers the new bucket's requests,
// each under the new stream's identity, and none of the old bucket's; an answer to a request read
// in the old bucket is refused by MarkVerified, whose revision would number the new bucket's
// requests wrong.
func TestAfterTheCIBucketIsCreatedAgainTheVerifyListingIsTheNewBuckets(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	var waits watchWaits
	h.reconciler.Open = h.openWriter(h.ciClock.Now, waits.options()...)
	old := verifyHead(1)
	stale := h.waitListed(old, h.mustPutVerifyRequest(h.ciBucket(), old, 1))

	js := h.bus.JS()
	bustest.RemoveBucket(t, js, bus.CIStateBucket)
	testnats.RecreateKeyValue(t, js, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: nats.FileStorage, TTL: time.Hour})
	fresh := verifyHead(2)
	revision := h.mustPutVerifyRequest(h.ciBucket(), fresh, 1)
	stream := h.ciStreamInfo().Created.UnixNano()
	if stream == stale.Stream {
		t.Fatalf("the bucket created again kept the old stream's identity %d", stream)
	}

	waits.armed(t, "stream probe", 2*time.Second).fire()
	waits.armed(t, "re-read of the recreated bucket", 5*time.Second).fire()

	got := h.listing()
	if got.Err != nil {
		t.Fatalf("list the new bucket's verify requests: %v", got.Err)
	}
	if !got.holds(fresh, revision) || got.holdsHead(old) ||
		slices.ContainsFunc(got.Requests, func(request contracts.CIVerifyRequest) bool { return request.Stream != stream }) ||
		len(got.Requests) != 1 {
		t.Fatalf("the new bucket's listing is %+v, want its one request", got)
	}

	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("bind a writer: %v", err)
	}
	if _, err := writer.MarkVerified(h.ctx, stale.Head, stale.Revision, stale.Stream); err == nil {
		t.Fatalf("an answer to the request read at %d in the old bucket was written into the new one", stale.Revision)
	}
}

const restartReconnectWait = 20 * time.Millisecond

// After the NATS server restarts, the watch goes on: a request written after the restart is listed,
// and no new watch is made for the reconnect, nor for the first read of the restarted server's
// stream. nats.go's ordered consumer, which the server lost with the restart, is created again
// resuming at the record after the last one it delivered, past the bucket's first sequence; a new
// watch would start at that first sequence and walk the stream.
func TestAfterTheNATSServerRestartsTheVerifyWatchResumesWithNoNewWatch(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	h := newVerifyHarnessOn(t, verdictAppID, uri, bus.WithReconnectWait(restartReconnectWait))
	var waits watchWaits
	h.reconciler.Open = h.openWriter(h.ciClock.Now, waits.options()...)
	before := verifyHead(1)
	h.waitListed(before, h.mustPutVerifyRequest(h.ciBucket(), before, 1))
	creates := h.followVerifyCreates()
	conn := h.bus.Connection()
	gap := testnats.OrderedConsumerGap(t, conn, "KV_"+bus.CIStateBucket, h.verifyWatchConsumer())
	reconnected := conn.StatusChanged(nats.CONNECTED)

	server.Stop(t)
	server.Start(t)
	testwait.Receive(t, "the client's reconnect to the restarted server", reconnected)
	conn.RemoveStatusListener(reconnected)
	gap.Send(t, conn)
	after := verifyHead(2)
	revision := testwait.Until(t, "a write of a verify request once the server is back", func() (uint64, bool) {
		kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
		if err != nil {
			return 0, false
		}
		revision, err := putVerifyRequest(t, kv, after, 1)
		return revision, err == nil
	})
	h.waitListed(after, revision)
	waits.armed(t, "stream probe", 2*time.Second).fire()
	if pending := waits.pending(); !slices.Equal(pending, []time.Duration{2 * time.Second}) {
		t.Fatalf("after the stream probe of the restarted server the verify watch has %v armed, "+
			"want only its next probe (2s): the probe took the stream for another and armed a "+
			"re-read of the bucket whole, a new watch", pending)
	}
	h.waitListed(after, revision)

	first := h.ciStreamInfo().State.FirstSeq
	got := verifyCreatesOf(creates.Take(t))
	t.Logf("the consumer creates of the verify requests' watch after the restart: %+v; the bucket's first sequence %d", got, first)
	if len(got) == 0 {
		t.Fatalf("no consumer create of the verify requests' watch came after the restart: the server lost the consumer, so its resume must create one, and this count saw none")
	}
	for _, create := range got {
		if create.DeliverPolicy != "by_start_sequence" || create.OptStartSeq <= first {
			t.Fatalf("the creates after the restart are %+v, want each a resume by start sequence past the bucket's first sequence %d, and no new watch", got, first)
		}
	}
}

// A request that leaves the bucket with no delete marker -- a purge of its key -- brings the watch
// no record that would take it out; once its DoneVerifying finds it gone, the listing answers it no
// more.
func TestARequestPurgedWithNoMarkerLeavesTheListingOnceItsDeleteFindsItGone(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	head := verifyHead(1)
	revision := h.mustPutVerifyRequest(h.ciBucket(), head, 1)
	h.waitListed(head, revision)

	if err := h.bus.JS().PurgeStream("KV_"+bus.CIStateBucket, &nats.StreamPurgeRequest{Subject: testnats.KVSubject(bus.CIStateBucket, verifyRequestKey(head))}); err != nil {
		t.Fatalf("purge the request's key: %v", err)
	}
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("bind a writer: %v", err)
	}
	if err := writer.DoneVerifying(h.ctx, head, revision); err != nil {
		t.Fatalf("done verifying the purged request: %v", err)
	}
	if got := h.listing(); got.Err != nil || got.holdsHead(head) {
		t.Fatalf("the listing after the purged request's DoneVerifying is %+v, want it without the request", got)
	}
}

// VerifyRequests lists every request the bucket holds while another client writes one of them
// again, as the listener does when a request goes unanswered: a watch that stops at its first
// empty entry can leave such a request out of a pass, whose head then waits for the next one.
// Here the test writes the request again with the bytes the bucket holds for it, and keeps listing
// until the watch has observed two rewrites past the starting revision so concurrent writes and
// deliveries run while the listings do.
func TestVerifyRequestsListsARequestWrittenAgainDuringTheRead(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pulls := []fakePull{head(21), head(22)}
	for i, pull := range pulls {
		run := runAt(pull, int64(100+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
	}
	var asked contracts.CIVerifyRequest
	for _, pull := range pulls {
		asked = h.waitForRequestOf(pull.sha, 0)
	}
	requestKey := verifyRequestKey(asked.Head)
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}

	h.whileWrittenAgain(requestKey, func() {
		stored, err := h.ci.Get(requestKey)
		if err != nil {
			t.Fatalf("read %s before listing: %v", requestKey, err)
		}
		lastRev := stored.Revision()
		calls, rewrites := 0, 0
		listOnce := func() {
			call := calls
			calls++
			requests, err := writer.VerifyRequests(h.ctx)
			if err != nil {
				t.Fatalf("call %d of VerifyRequests: %v", call, err)
			}
			for _, pull := range pulls {
				index := slices.IndexFunc(requests, func(listed contracts.CIVerifyRequest) bool { return listed.Head.SHA == pull.sha })
				if index < 0 {
					t.Fatalf("call %d of VerifyRequests left out the request of head %s of pull request %d, which the bucket holds: it listed %+v", call, pull.sha, pull.number, requests)
				}
				if pull.sha == asked.Head.SHA && requests[index].Revision > lastRev {
					lastRev = requests[index].Revision
					rewrites++
				}
			}
		}
		testwait.Until(t, "a rewrite of "+requestKey+" reaching VerifyRequests", func() (int, bool) {
			listOnce()
			return rewrites, rewrites >= 1
		})
		for range 100 {
			listOnce()
		}
		if rewrites < 2 {
			testwait.Until(t, "a second rewrite of "+requestKey+" reaching VerifyRequests", func() (int, bool) {
				listOnce()
				return rewrites, rewrites >= 2
			})
		}
	})
}

// VerifyRequests reads no answered request from the stream's leader. An answered request leaves a
// delete marker in the bucket until the bucket's TTL (DoneVerifying deletes it), and the watch
// delivers each marker with no leader read per key, so a pass costs no stream message get per
// request answered in the bucket's last seven days. A leader read is a stream message get of the
// CI bucket's stream, which the connection the reconciler's writer reads through (openWriter)
// receives too, since NATS hands a connection the messages it publishes; the requests are counted
// once a sentinel published on that connection after VerifyRequests answered has come back, as one
// connection's messages reach it in the order the server took them, so none is still on its way. A
// VerifyRequests that reads each listed key from the leader reads all 200.
func TestVerifyRequestsReadsNoAnsweredRequestFromTheLeader(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	const answered, live = 200, 3
	request := func(i int) (string, []byte, contracts.CIHead) {
		head := contracts.CIHead{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(i + 1), SHA: fmt.Sprintf("%040x", i+1)}
		return verifyRequestKey(head), verifyRequestValue(t, head, 1), head
	}
	js := h.bus.JS()
	answeredKeys := make(map[string]bool, answered)
	futures := make([]nats.PubAckFuture, 0, 2*answered)
	for i := range answered {
		key, value, _ := request(i)
		subject := testnats.KVSubject(bus.CIStateBucket, key)
		put, err := js.PublishAsync(subject, value)
		if err != nil {
			t.Fatalf("publish the verify request %s: %v", key, err)
		}
		marker := nats.NewMsg(subject)
		marker.Header.Set("KV-Operation", "DEL")
		answer, err := js.PublishMsgAsync(marker)
		if err != nil {
			t.Fatalf("publish the answer of the verify request %s: %v", key, err)
		}
		futures = append(futures, put, answer)
		answeredKeys[key] = true
	}
	testwait.Receive(t, "the stream's acknowledgements of the answered requests' messages", js.PublishAsyncComplete())
	for _, future := range futures {
		select {
		case err := <-future.Err():
			t.Fatalf("the stream refused the message on %s (%v): %v", future.Msg().Subject, future.Msg().Header, err)
		default:
		}
	}
	var want []string
	for i := range live {
		key, value, head := request(answered + i)
		if _, err := h.ci.Put(key, value); err != nil {
			t.Fatalf("write the verify request %s: %v", key, err)
		}
		want = append(want, fmt.Sprintf("%+v", head))
	}
	writer, err := h.reconciler.Open()
	if err != nil {
		t.Fatalf("open a writer: %v", err)
	}
	conn := h.bus.Conn
	leaderReads, err := conn.SubscribeSync("$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("subscribe to the stream message gets of the CI bucket: %v", err)
	}
	t.Cleanup(func() { _ = leaderReads.Unsubscribe() })

	requests, err := writer.VerifyRequests(h.ctx)
	if err != nil {
		t.Fatalf("VerifyRequests: %v", err)
	}
	var read []string
	for _, key := range testnats.LeaderReadsBefore(t, conn, leaderReads, bus.CIStateBucket) {
		if answeredKeys[key] {
			read = append(read, key)
		}
	}
	if len(read) != 0 {
		t.Errorf("VerifyRequests read %d of the %d answered requests from the stream's leader, among them %v; want none, since its watch delivers each one's marker",
			len(read), answered, read[:min(len(read), 3)])
	}
	var listed []string
	for _, request := range requests {
		listed = append(listed, fmt.Sprintf("%+v", request.Head))
	}
	slices.Sort(listed)
	slices.Sort(want)
	if !slices.Equal(listed, want) {
		t.Fatalf("VerifyRequests listed %v, want the %d live requests %v alone", listed, live, want)
	}
}
