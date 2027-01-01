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

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	storeddelivery "github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/reader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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
			"CI copy": publisher.copies, "Dispatch receipt": publisher.dispatchReceipts,
			"session reference": publisher.sessionReferences, "session receipt": publisher.sessionReceipts,
			"CI lane": publisher.lane, "CI record": recorder.count,
		} {
			if count != want {
				t.Errorf("%s: %s ran %d times, want %d", when, name, count, want)
			}
		}
		if publisher.ordinary != want {
			t.Errorf("%s: %d ordinary sends, want %d: one pull request workflow envelope for each delivery handled", when, publisher.ordinary, want)
		}
		for stream, count := range map[string]int{cievidence.CopiesStream: want, cievidence.ReceiptsStream: want, bus.Stream: 3 * want, topology.CIEventsStream: want} {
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
	body, delivery := pullRequestRun(t), uuid.NewString()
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
	first := make(map[string][]string)
	for _, stream := range []string{cievidence.CopiesStream, cievidence.ReceiptsStream, bus.Stream} {
		messages := withoutPullRequestWorkflow(rig.streamMessages(t, stream))
		if len(messages) != 1 {
			t.Fatalf("the interrupted write left %d messages on %s, want one", len(messages), stream)
		}
		for _, message := range messages {
			id := message.Header.Get(nats.MsgIdHdr)
			key := "github-ci." + delivery
			if stream == cievidence.ReceiptsStream || contracts.IsGitHubCIReceiptSubject(message.Subject) {
				key = "ci-receipt." + delivery
			}
			if want := bus.ForwardMsgID(ciWebhookStoreKey(oldSecret, key), message.Subject); id != want {
				t.Errorf("%s ID = %q, want the original publication ID %q", message.Subject, id, want)
			}
			first[stream] = append(first[stream], id)
		}
	}
	expectWebhookStatus(t, makeHandler(newSecret, NewRepeatGuard(open)), repeatGitHubRequest("workflow_run", delivery, newSecret, body), http.StatusOK)
	for stream, want := range first {
		messages := withoutPullRequestWorkflow(rig.streamMessages(t, stream))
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
	if len(p.ids) != 4 {
		t.Fatalf("the partial write and retry used %d distinct publication sites, want four", len(p.ids))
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

func withoutPullRequestWorkflow(messages []*nats.RawStreamMsg) []*nats.RawStreamMsg {
	return slices.DeleteFunc(messages, func(message *nats.RawStreamMsg) bool {
		tokens := strings.Split(message.Subject, ".")
		return len(tokens) > 4 && tokens[0] == "notifications" && tokens[1] == "github" && tokens[4] == contracts.GithubPullRequestWorkflowKind
	})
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
