package cireconcile

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The verify loop lists the CI bucket's verify requests every five seconds in each Dispatch
// process. A watch made for each listing starts at the bucket's first sequence, since the bucket
// keeps one message per key, and walks every block from the oldest verify key's message to the end
// of the stream on the server that holds its consumer: with every answered request's delete marker
// kept for the bucket's TTL, that walk grows with every request answered. The tests below hold the
// loop to one watch for its process's life, which follows the bucket's puts and deletes, carries
// over a NATS restart with no new walk, reads a bucket created again, and lets go of a request
// that left the bucket with no marker.

// verifyWatchFilter is the filter subject of a watch of the verify requests, the last tokens of the
// subject its consumer's create is sent on (`$JS.API.CONSUMER.CREATE.<stream>.<name>.<filter>`).
const verifyWatchFilter = "$KV." + bus.CIStateBucket + ".verify.*.*.*.*"

// verifyCreate is one consumer create of a watch of the verify requests, as its request names it:
// how the consumer starts delivering, "last_per_subject" for a new watch, which walks the stream
// from its first sequence, and "by_start_sequence" for nats.go's ordered consumer resuming at the
// record after the last one it delivered, and that start.
type verifyCreate struct {
	Policy string
	Start  uint64
}

// verifyCreates is the consumer creates of watches of the verify requests the harness's NATS
// account sends from the moment countVerifyCreates subscribes to them.
type verifyCreates struct {
	h   *harness
	sub *nats.Subscription
}

// countVerifyCreates subscribes, on the harness's own connection, which nats.go carries across a
// reconnect and which sends the writers' requests too, to every consumer create of the CI bucket's
// stream, before anything it counts is sent.
func (h *harness) countVerifyCreates() *verifyCreates {
	h.t.Helper()
	sub, err := h.bus.Conn.SubscribeSync("$JS.API.CONSUMER.CREATE.KV_" + bus.CIStateBucket + ".>")
	if err != nil {
		h.t.Fatalf("subscribe to the CI bucket's consumer creates: %v", err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := h.bus.Conn.Flush(); err != nil {
		h.t.Fatalf("flush the subscription to the consumer creates: %v", err)
	}
	return &verifyCreates{h: h, sub: sub}
}

// take answers every create of a watch of the verify requests the server sent before a round trip
// made now, in the order they were sent, and leaves out the creates of other consumers of the
// stream (the listener's watch of every key among them).
func (c *verifyCreates) take() []verifyCreate {
	c.h.t.Helper()
	if err := c.h.bus.Conn.Flush(); err != nil {
		c.h.t.Fatalf("flush before reading the consumer creates: %v", err)
	}
	pending, _, err := c.sub.Pending()
	if err != nil {
		c.h.t.Fatalf("read the consumer creates pending: %v", err)
	}
	var creates []verifyCreate
	for range pending {
		msg, err := c.sub.NextMsg(testwait.Poll)
		if err != nil {
			c.h.t.Fatalf("read a consumer create the flush had brought: %v", err)
		}
		if !strings.HasSuffix(msg.Subject, "."+verifyWatchFilter) {
			continue
		}
		var request struct {
			Config struct {
				DeliverPolicy string `json:"deliver_policy"`
				OptStartSeq   uint64 `json:"opt_start_seq"`
			} `json:"config"`
		}
		if err := json.Unmarshal(msg.Data, &request); err != nil {
			c.h.t.Fatalf("decode the consumer create sent on %s: %v", msg.Subject, err)
		}
		creates = append(creates, verifyCreate{Policy: request.Config.DeliverPolicy, Start: request.Config.OptStartSeq})
	}
	return creates
}

// ciBucket is a handle on the CI bucket as it is now.
func (h *harness) ciBucket() nats.KeyValue {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("bind the CI bucket: %v", err)
	}
	return kv
}

// ciStreamInfo is the CI bucket's stream as it is now.
func (h *harness) ciStreamInfo() *nats.StreamInfo {
	h.t.Helper()
	info, err := h.bus.JS().StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("read the CI bucket's stream: %v", err)
	}
	return info
}

// verifyRequestKey is the key of head's verify request (cistore's verifyKey).
func verifyRequestKey(head contracts.CIHead) string {
	return "verify." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
}

// putVerifyRequest writes head's verify request for episode, as the listener's summary loop writes
// one, and answers the revision the write got.
func putVerifyRequest(t *testing.T, kv nats.KeyValue, head contracts.CIHead, episode uint64) (uint64, error) {
	t.Helper()
	value, err := json.Marshal(map[string]any{
		"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": episode,
	})
	if err != nil {
		t.Fatalf("encode the verify request of %+v: %v", head, err)
	}
	return kv.Put(verifyRequestKey(head), value)
}

// mustPutVerifyRequest is putVerifyRequest, failing the test on an error.
func (h *harness) mustPutVerifyRequest(kv nats.KeyValue, head contracts.CIHead, episode uint64) uint64 {
	h.t.Helper()
	revision, err := putVerifyRequest(h.t, kv, head, episode)
	if err != nil {
		h.t.Fatalf("write the verify request of %+v: %v", head, err)
	}
	return revision
}

// verifyHead is a head no listener holds a record of, numbered n.
func verifyHead(n int) contracts.CIHead {
	return contracts.CIHead{Owner: "answered", Repo: "requests", Number: strconv.Itoa(n), SHA: fmt.Sprintf("%040x", n)}
}

// leaveVerifyMarkers writes n verify requests and deletes each, as the listener and the verify
// loop leave every request once it is answered: a delete marker on its key for the bucket's TTL.
// It checks that the bucket holds a message on each of the n keys, so a count that comes out low
// is not a setup that left nothing to walk.
func (h *harness) leaveVerifyMarkers(n int) {
	h.t.Helper()
	kv := h.ciBucket()
	for i := range n {
		head := verifyHead(1000 + i)
		h.mustPutVerifyRequest(kv, head, 1)
		if err := kv.Delete(verifyRequestKey(head)); err != nil {
			h.t.Fatalf("delete the verify request of %+v: %v", head, err)
		}
	}
	info, err := h.bus.JS().StreamInfo("KV_"+bus.CIStateBucket, &nats.StreamInfoRequest{SubjectsFilter: "$KV." + bus.CIStateBucket + ".verify.>"})
	if err != nil {
		h.t.Fatalf("read the CI bucket's verify subjects: %v", err)
	}
	if len(info.State.Subjects) < n {
		h.t.Fatalf("the CI bucket holds messages on %d verify keys after %d requests were written and deleted, want at least %d", len(info.State.Subjects), n, n)
	}
}

// listed is what one listing answered: the requests, or the error.
type listed struct {
	Requests []contracts.CIVerifyRequest
	Err      error
}

// listing is one listing of the verify requests through a writer the verify loop's Open binds.
func (h *harness) listing() listed {
	h.t.Helper()
	writer, err := h.reconciler.Open()
	if err != nil {
		return listed{Err: err}
	}
	requests, err := writer.VerifyRequests(h.ctx)
	return listed{Requests: requests, Err: err}
}

// holds reports whether the listing answered head's request at revision.
func (l listed) holds(head contracts.CIHead, revision uint64) bool {
	return l.Err == nil && slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool {
		return request.Head == head && request.Revision == revision
	})
}

// holdsHead reports whether the listing answered any request of head.
func (l listed) holdsHead(head contracts.CIHead) bool {
	return slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool { return request.Head == head })
}

// waitListed lists the requests until a listing answers head's request at revision, and answers
// that request.
func (h *harness) waitListed(head contracts.CIHead, revision uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	got := testwait.Until(h.t, fmt.Sprintf("a listing of the verify request of %s at revision %d", head.SHA, revision), func() (listed, bool) {
		got := h.listing()
		return got, got.holds(head, revision)
	})
	for _, request := range got.Requests {
		if request.Head == head {
			return request
		}
	}
	return contracts.CIVerifyRequest{}
}

// Twenty verify passes over a bucket that holds fifty delete markers of answered requests make one
// consumer create of a watch of the verify requests: the first pass makes the watch and every later
// pass lists from it. A watch made for each listing made one create a pass, twenty here, each a
// walk of the stream from its first sequence. Each pass listed the requests, so a pass that made no
// watch because it never listed does not count as one that made none.
func TestTwentyVerifyPassesMakeOneWatchOfTheVerifyRequests(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, reviewerAppID)
	h.leaveVerifyMarkers(50)
	creates := h.countVerifyCreates()

	for range 20 {
		h.verifyPass()
	}

	if h.logged("ci verify did not list the verify requests") {
		t.Fatalf("a verify pass did not list the requests:\n%s", h.logs.String())
	}
	if got := creates.take(); len(got) != 1 || got[0].Policy != "last_per_subject" {
		t.Fatalf("twenty verify passes sent %d consumer creates of a watch of the verify requests (%+v), want one new watch", len(got), got)
	}
}

// A request written after the watch was made is listed, and once deleted it is not: the watch
// follows the bucket's puts and deletes rather than keeping what its first read found.
func TestTheVerifyWatchListsARequestWrittenAfterItAndNotOneDeleted(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, reviewerAppID)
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

// After the bucket is deleted and created again, the listing answers the new bucket's requests,
// each under the new stream's identity, and none of the old bucket's; an answer to a request read
// in the old bucket is refused by MarkVerified, whose revision would number the new bucket's
// requests wrong.
func TestAfterTheCIBucketIsCreatedAgainTheVerifyListingIsTheNewBuckets(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, reviewerAppID)
	old := verifyHead(1)
	stale := h.waitListed(old, h.mustPutVerifyRequest(h.ciBucket(), old, 1))

	js := h.bus.JS()
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	// The config the listener's store makes the bucket with (startListener).
	testnats.RecreateKeyValue(t, js, &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: nats.FileStorage, TTL: time.Hour})
	fresh := verifyHead(2)
	revision := h.mustPutVerifyRequest(h.ciBucket(), fresh, 1)
	stream := h.ciStreamInfo().Created.UnixNano()
	if stream == stale.Stream {
		t.Fatalf("the bucket created again kept the old stream's identity %d", stream)
	}

	got := testwait.Until(t, "a listing of the new bucket's request under its stream alone", func() (listed, bool) {
		got := h.listing()
		return got, got.holds(fresh, revision) && !got.holdsHead(old) &&
			!slices.ContainsFunc(got.Requests, func(request contracts.CIVerifyRequest) bool { return request.Stream != stream })
	})
	if len(got.Requests) != 1 {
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

// After the NATS server restarts, the watch goes on: a request written after the restart is listed,
// and no new watch is made for the reconnect. nats.go's ordered consumer, which the server lost with
// the restart, is created again resuming at the record after the last one it delivered, past the
// bucket's first sequence; a new watch would start at that first sequence and walk the stream.
func TestAfterTheNATSServerRestartsTheVerifyWatchResumesWithNoNewWatch(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	h := newVerifyHarnessOn(t, reviewerAppID, uri)
	h.leaveVerifyMarkers(10)
	before := verifyHead(1)
	h.waitListed(before, h.mustPutVerifyRequest(h.ciBucket(), before, 1))
	creates := h.countVerifyCreates()

	server.Stop(t)
	server.Start(t)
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

	first := h.ciStreamInfo().State.FirstSeq
	got := creates.take()
	t.Logf("the consumer creates of the verify requests' watch after the restart: %+v; the bucket's first sequence %d", got, first)
	if len(got) == 0 {
		t.Fatalf("no consumer create of the verify requests' watch came after the restart: the server lost the consumer, so its resume must create one, and this count saw none")
	}
	for _, create := range got {
		if create.Policy != "by_start_sequence" || create.Start <= first {
			t.Fatalf("the creates after the restart are %+v, want each a resume by start sequence past the bucket's first sequence %d, and no new watch", got, first)
		}
	}
}

// A request that leaves the bucket with no delete marker -- a purge of its key -- brings the watch
// no record that would take it out; once its DoneVerifying finds it gone, the listing answers it no
// more.
func TestARequestPurgedWithNoMarkerLeavesTheListingOnceItsDeleteFindsItGone(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, reviewerAppID)
	head := verifyHead(1)
	revision := h.mustPutVerifyRequest(h.ciBucket(), head, 1)
	h.waitListed(head, revision)

	if err := h.bus.JS().PurgeStream("KV_"+bus.CIStateBucket, &nats.StreamPurgeRequest{Subject: "$KV." + bus.CIStateBucket + "." + verifyRequestKey(head)}); err != nil {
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
