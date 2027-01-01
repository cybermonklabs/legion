package webhook

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	storeddelivery "github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/reader"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func repeatGitHubRequest(event, delivery, secret string, body []byte) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", githubSign(secret, body))
	return req
}

func expectWebhookStatus(t *testing.T, handler http.Handler, req *http.Request, status int) {
	t.Helper()
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, req)
	if answer.Code != status || answer.Body.Len() == 0 {
		t.Fatalf("%s answered %d %q, want %d", req.URL.Path, answer.Code, answer.Body.String(), status)
	}
}

type repeatCIEffects struct {
	*bus.Client
	ordinary, copies, dispatchReceipts, sessionReferences, sessionReceipts, lane int
}

func (p *repeatCIEffects) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(string, bool, bool)) error {
	p.ordinary++
	return p.Client.PublishEachWithin(ctx, item, published)
}

func (p *repeatCIEffects) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, id string, published func(string, bool, bool, int)) (uint64, error) {
	switch {
	case stream == cievidence.CopiesStream:
		p.copies++
	case stream == cievidence.ReceiptsStream:
		p.dispatchReceipts++
	case stream == bus.Stream && contracts.IsGitHubCIReceiptSubject(item.Topic):
		p.sessionReceipts++
	case stream == bus.Stream:
		p.sessionReferences++
	}
	return p.Client.PublishStoredEachWithin(ctx, item, stream, id, published)
}

// PublishCICopyWithin counts the CI copy, which the listener stores fenced to the copy stream's epoch.
func (p *repeatCIEffects) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, key string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	p.copies++
	return p.Client.PublishCICopyWithin(ctx, item, key, epoch, published)
}

// PublishStoredOnceWithin counts Dispatch's receipts: the listener stores them with no message ID,
// one before the copy and one marked copy_accepted after it, for each attempt.
func (p *repeatCIEffects) PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error) {
	if stream == cievidence.ReceiptsStream {
		p.dispatchReceipts++
	}
	return p.Client.PublishStoredOnceWithin(ctx, item, stream)
}

func (p *repeatCIEffects) PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	p.lane++
	return p.Client.PublishCI(ctx, item)
}

func TestWebhookRepeatAfterSecretRotationSkipsAllCIWrites(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, smallStream)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher := &repeatCIEffects{Client: rig.client}
	conn := bustest.Connect(t, url)
	t.Cleanup(conn.Close)
	ctx := testnats.Context(t)
	store, err := cistore.Open(ctx, conn, logging.New("repeat-fixture"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.StopWatch)
	if err := store.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	recorder := &repeatEventRecorder{CIRecorder: store}
	open := newRepeatTestBucket(t, rig.client)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	freshOpen := func(ctx context.Context) (bus.KeyValue, error) {
		return bus.OpenKeyValue(ctx, conn, js, topology.WebhookHandledBucket)
	}
	counter := rig.registry.NewCounter("ci_lane_repeat", "test")
	makeHandler := func(secret string, open func(context.Context) (bus.KeyValue, error), now func() time.Time) http.Handler {
		guard := NewRepeatGuard(open)
		guard.now = now
		return GitHubHandler(secret, "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			WithCILane(publisher, counter),
			WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI),
			WithGitHubRepeatGuard(guard))
	}
	oldSecret, newSecret := "old-secret", "rotated-secret"
	body, delivery := pullRequestRun(t), uuid.NewString()
	now := time.Now()
	first := makeHandler(oldSecret, open, time.Now)
	later := clocktest.New(now.Add(71 * time.Hour))
	fresh := makeHandler(newSecret, freshOpen, later.Now)
	assertEffects := func(want int, when string) {
		t.Helper()
		for name, count := range map[string]int{
			"CI copy":           publisher.copies,
			"session reference": publisher.sessionReferences, "session receipt": publisher.sessionReceipts,
			"CI lane": publisher.lane, "CI record": recorder.count,
		} {
			if count != want {
				t.Errorf("%s: %s ran %d times, want %d", when, name, count, want)
			}
		}
		// Each delivery the guard lets through stores two receipts for Dispatch: one before the copy
		// and one marked copy_accepted after it.
		if publisher.dispatchReceipts != 2*want {
			t.Errorf("%s: Dispatch receipt ran %d times, want %d", when, publisher.dispatchReceipts, 2*want)
		}
		if publisher.ordinary != 0 {
			t.Errorf("%s: unexpected ordinary sends: %d", when, publisher.ordinary)
		}
		for stream, count := range map[string]int{cievidence.CopiesStream: want, cievidence.ReceiptsStream: 2 * want, bus.Stream: 2 * want, topology.CIEventsStream: want} {
			if got := len(rig.streamMessages(t, stream)); got != count {
				t.Errorf("%s: %s stores %d messages, want %d", when, stream, got, count)
			}
		}
	}
	expectWebhookStatus(t, first, repeatGitHubRequest("workflow_run", delivery, oldSecret, body), http.StatusOK)
	assertEffects(1, "first delivery")
	bucketStream := "KV_" + topology.WebhookHandledBucket
	info, err := rig.js.StreamInfo(bucketStream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if info.Config.MaxAge != 72*time.Hour || info.Config.MaxMsgsPerSubject != 1 {
		t.Fatalf("guard store has retention %s and history %d, want 72 hours and one revision", info.Config.MaxAge, info.Config.MaxMsgsPerSubject)
	}
	marks := rig.streamMessages(t, bucketStream)
	if len(marks) != 1 || string(marks[0].Data) != "handled" {
		t.Fatal("expected a single metadata-only handled mark")
	}
	replays := repeatTestQueue{items: make(chan queue.Taken, 1)}
	r := reader.New(reader.Config{Handler: fresh, GitHubSecret: newSecret, CI: reader.Lane{Queue: replays, InHand: 1}, Clock: later})
	runCtx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(runCtx)
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the reader to stop", done)
	}()
	replay := func(id string) {
		t.Helper()
		header := make(http.Header)
		header.Set("X-GitHub-Event", "workflow_run")
		header.Set("X-GitHub-Delivery", id)
		header.Set("X-GitHub-Hook-ID", "second-hook")
		header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		header.Set("X-GitHub-Hook-Installation-Target-ID", "123")
		stored := storeddelivery.Stored{Route: storeddelivery.GitHub, Header: header, Body: body, Received: now}
		item := &repeatTestTaken{message: stored.Message(), settled: make(chan error, 1)}
		replays.items <- item
		if err := testwait.Receive(t, "the replay to be confirmed", item.settled); err != nil {
			t.Fatal(err)
		}
	}
	replay(delivery)
	assertEffects(1, "repeat after 71 hours signed with the rotated secret")
	if latest := rig.streamMessages(t, bucketStream); len(latest) != 1 || latest[0].Sequence != marks[0].Sequence {
		t.Fatal("the repeat refreshed the handled mark's retention")
	}
	replay(uuid.NewString())
	assertEffects(2, "distinct delivery with the same body")
}

func TestWebhookRepeatReusesPrivateCIIDsAfterPartialWriteAndSecretRotation(t *testing.T) {
	t.Parallel()
	checkWebhookRepeatReusesPrivateCIIDs(t, false)
}

func TestWebhookRepeatReusesLegacyCIIDsAfterSecretRotation(t *testing.T) {
	t.Parallel()
	checkWebhookRepeatReusesPrivateCIIDs(t, true)
}

func checkWebhookRepeatReusesPrivateCIIDs(t *testing.T, legacy bool) {
	t.Helper()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, smallStream)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	open := newRepeatTestBucket(t, rig.client)
	p := &lostSessionReceiptAck{Client: rig.client, lose: true, ids: make(map[string][]string)}
	makeHandler := func(secret string, guard *RepeatGuard) http.Handler {
		return GitHubHandler(secret, "@legion", "", p, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
			WithGitHubRepeatGuard(guard), WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)),
			WithCISessionFollowers(alwaysFollowCI))
	}
	const oldSecret, newSecret = "before-rotation", "after-rotation"
	// The delivery is fixed so that the copy's ID is a literal under the old secret, made outside this
	// code with Python's hmac module (openssl dgst -sha256 -hmac gives the same digest), as the vectors
	// of TestTheCICopyIDIs22CharactersOfAnHMACKeyedByItsStoreKeyOverItsSubject are.
	const delivery = "55555555-5555-4555-8555-555555555555"
	const copySubject, copyID = "envoy.ci.copies.scrubbed-login-1.octo-repo.workflow_run.completed", "wGMNu_tDG7NZWDlZLd79iA"
	body := pullRequestRun(t)
	guard := NewRepeatGuard(open)
	firstGuard := guard
	if legacy {
		firstGuard = nil
	}
	expectWebhookStatus(t, makeHandler(oldSecret, firstGuard), repeatGitHubRequest("workflow_run", delivery, oldSecret, body), http.StatusServiceUnavailable)
	if legacy {
		kv, err := open(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		legacyValue := "retryable " + ciWebhookStoreKey(oldSecret, "github-ci."+delivery) + " " + ciWebhookStoreKey(oldSecret, "ci-receipt."+delivery)
		if _, err := kv.UpdateWithin(t.Context(), repeatKey("github", delivery), []byte(legacyValue), 0); err != nil {
			t.Fatalf("seed legacy partial CI claim: %v", err)
		}
	}
	// Dispatch's receipts carry no message ID: each attempt stores one before the copy and one
	// marked copy_accepted after it, so the retry adds two more.
	unkeyedReceipts := func(want int, when string) {
		t.Helper()
		messages := rig.streamMessages(t, cievidence.ReceiptsStream)
		if len(messages) != want {
			t.Fatalf("%s left %d messages on %s, want %d", when, len(messages), cievidence.ReceiptsStream, want)
		}
		for _, message := range messages {
			if id := message.Header.Get(nats.MsgIdHdr); id != "" {
				t.Errorf("%s: a receipt on %s has the message ID %q, want none", when, cievidence.ReceiptsStream, id)
			}
		}
	}
	unkeyedReceipts(2, "the interrupted write")
	first := make(map[string][]string)
	for _, stream := range []string{cievidence.CopiesStream, bus.Stream} {
		messages := rig.streamMessages(t, stream)
		if len(messages) != 1 {
			t.Fatalf("the interrupted write left %d messages on %s, want one", len(messages), stream)
		}
		for _, message := range messages {
			id := message.Header.Get(nats.MsgIdHdr)
			key := "github-ci." + delivery
			if contracts.IsGitHubCIReceiptSubject(message.Subject) {
				key = "ci-receipt." + delivery
			}
			want := bus.ForwardMsgID(ciWebhookStoreKey(oldSecret, key), message.Subject)
			if stream == cievidence.CopiesStream {
				if message.Subject != copySubject {
					t.Fatalf("the copy is on %s; the literal copy ID names %s", message.Subject, copySubject)
				}
				want = copyID
			}
			if id != want {
				t.Errorf("%s ID = %q, want the original publication ID %q", message.Subject, id, want)
			}
			first[stream] = append(first[stream], id)
		}
	}
	expectWebhookStatus(t, makeHandler(newSecret, NewRepeatGuard(open)), repeatGitHubRequest("workflow_run", delivery, newSecret, body), http.StatusOK)
	unkeyedReceipts(4, "the retry")
	for stream, want := range first {
		messages := rig.streamMessages(t, stream)
		if stream == bus.Stream {
			if len(messages) != 2 || !contracts.IsGitHubCIReceiptSubject(messages[0].Subject) ||
				contracts.IsGitHubCIReceiptSubject(messages[1].Subject) {
				t.Fatalf("the recovered session stream must contain its original receipt followed by one reference")
			}
			want = append(want, bus.ForwardMsgID(ciWebhookStoreKey(oldSecret, "github-ci."+delivery), messages[1].Subject))
		}
		var got []string
		for _, message := range messages {
			got = append(got, message.Header.Get(nats.MsgIdHdr))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s IDs after retry = %q, want %q", stream, got, want)
		}
	}
	if len(p.ids) != 3 {
		t.Fatalf("the partial write and retry used %d distinct keyed publication sites, want three", len(p.ids))
	}
	for site, ids := range p.ids {
		stream, subject, _ := strings.Cut(site, " ")
		if stream == bus.Stream && !contracts.IsGitHubCIReceiptSubject(subject) {
			want := ciWebhookStoreKey(oldSecret, "github-ci."+delivery)
			if len(ids) != 1 || ids[0] != want {
				t.Errorf("%s publication IDs across attempts = %q, want one try using the original copy ID", site, ids)
			}
			continue
		}
		if len(ids) != 2 || ids[0] != ids[1] {
			t.Errorf("%s publication IDs across attempts = %q, want two tries using one ID", site, ids)
		}
	}
	if len(p.copyEventIDs) != 2 || p.copyEventIDs[0] == "" || p.copyEventIDs[0] != p.copyEventIDs[1] {
		t.Fatalf("copy event IDs across secret rotation = %q, want one stable event ID", p.copyEventIDs)
	}
}

type lostSessionReceiptAck struct {
	*bus.Client
	lose         bool
	ids          map[string][]string
	copyEventIDs []string
}

// PublishCICopyWithin records the fenced copy's key and event ID, as PublishStoredEachWithin does for
// the other keyed sites.
func (p *lostSessionReceiptAck) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, key string, epoch int64, published func(string, bool, bool, int)) (uint64, error) {
	site := cievidence.CopiesStream + " " + item.Topic
	p.ids[site] = append(p.ids[site], key)
	p.copyEventIDs = append(p.copyEventIDs, item.EventID)
	return p.Client.PublishCICopyWithin(ctx, item, key, epoch, published)
}

func (p *lostSessionReceiptAck) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, published func(string, bool, bool, int)) (uint64, error) {
	site := stream + " " + item.Topic
	p.ids[site] = append(p.ids[site], key)
	if stream == cievidence.CopiesStream {
		p.copyEventIDs = append(p.copyEventIDs, item.EventID)
	}
	seq, err := p.Client.PublishStoredEachWithin(ctx, item, stream, key, published)
	if err == nil && p.lose && stream == bus.Stream && contracts.IsGitHubCIReceiptSubject(item.Topic) {
		p.lose = false
		return 0, errors.New("session receipt stored but its acknowledgement was lost")
	}
	return seq, err
}

func newRepeatTestBucket(t *testing.T, client *bus.Client) func(context.Context) (bus.KeyValue, error) {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Bucket == nil || store.Bucket.Bucket != topology.WebhookHandledBucket {
			continue
		}
		config := *store.Bucket
		config.Replicas = 1
		bustest.OpenTestBucket(t, client, config)
		return func(ctx context.Context) (bus.KeyValue, error) {
			return bus.OpenKeyValue(ctx, client.Connection(), client.JS(), config.Bucket)
		}
	}
	t.Fatalf("topology has no %s bucket", topology.WebhookHandledBucket)
	return nil
}

type repeatEventRecorder struct {
	CIRecorder
	count int
}

func (r *repeatEventRecorder) RecordSuiteEvent(ctx context.Context, observation contracts.SuiteEventObservation) (cistore.Decision, error) {
	r.count++
	return r.CIRecorder.RecordSuiteEvent(ctx, observation)
}

type repeatTestQueue struct{ items chan queue.Taken }

func (q repeatTestQueue) Put(context.Context, storeddelivery.Message) error {
	return errors.New("unexpected enqueue")
}

func (q repeatTestQueue) Take(ctx context.Context, _ int) ([]queue.Taken, error) {
	select {
	case item := <-q.items:
		return []queue.Taken{item}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type repeatTestTaken struct {
	message storeddelivery.Message
	settled chan error
}

func (t *repeatTestTaken) Message() storeddelivery.Message { return t.message }
func (t *repeatTestTaken) Keep(context.Context) error      { return nil }
func (t *repeatTestTaken) Confirm(context.Context) error {
	t.settled <- nil
	return nil
}
func (t *repeatTestTaken) GiveBack(context.Context, time.Duration) error {
	t.settled <- errors.New("reader returned the replay to the queue")
	return nil
}
