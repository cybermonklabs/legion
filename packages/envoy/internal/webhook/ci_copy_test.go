package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

type ciCopyDelivery struct {
	name, event string
	body        []byte
	copy        string
}

func githubFixtureBody(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact the fixture %s: %v", name, err)
	}
	return compact.Bytes()
}

func bodyVariant(t *testing.T, body []byte, change func(map[string]any)) []byte {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	change(decoded)
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// projectedCopy is what the listener stores of a CI delivery of event whose body is body.
func projectedCopy(t *testing.T, event string, body []byte) string {
	t.Helper()
	fields, err := githubbody.ProjectCICopy(event, body)
	if err != nil {
		t.Fatalf("project the %s copy: %v", event, err)
	}
	return fields
}

// oversizeCopy is body with a leading member named member, of n bytes, which the listener reads
// past: of a member a body names twice, the last counts, and a copy keeps both. GitHub sends no
// body whose copy outgrows the broker, since a copy holds only the bounded fields Dispatch reads.
func oversizeCopy(body []byte, member string, n int) []byte {
	return append([]byte(`{"`+member+`":"`+strings.Repeat("x", n)+`",`), body[1:]...)
}

func ciCopyDeliveries(t *testing.T) []ciCopyDelivery {
	t.Helper()
	const helloWorld = "notifications.github.scrubbed-login-2.Hello-World.ci."
	const octoRepo = "notifications.github.scrubbed-login-1.octo-repo.ci."
	const exampleRepo = "notifications.github.example-org.example-repo.ci."
	dequeued := githubFixtureBody(t, "pull-request-dequeued.json")
	enqueued := bodyVariant(t, dequeued, func(body map[string]any) {
		body["action"] = "enqueued"
		delete(body, "reason")
	})
	return []ciCopyDelivery{
		{"a queued job", "workflow_job", recordedJob(t, "queued"), helloWorld + "workflow_job.queued"},
		{"a completed job", "workflow_job", recordedJob(t, "completed"), helloWorld + "workflow_job.completed"},
		{"a requested run", "workflow_run", recordedRun(t, "requested"), octoRepo + "workflow_run.requested"},
		{"a pull request's completed run", "workflow_run", pullRequestRun(t), octoRepo + "workflow_run.completed"},
		{"a pull request's created check run", "check_run", githubFixtureBody(t, "recorded/check_run-created.json"), helloWorld + "check_run.created"},
		{"a finished Actions job of no pull request", "check_run", githubFixtureBody(t, "check-run-actions-job-without-pr.json"), exampleRepo + "check_run.completed"},
		{"a pull request's completed check suite", "check_suite", githubFixtureBody(t, "recorded/check_suite-completed.json"), helloWorld + "check_suite.completed"},
		{"a requested check suite", "check_suite", githubFixtureBody(t, "recorded/check_suite-requested.json"), helloWorld + "check_suite.requested"},
		{"a commit status", "status", githubFixtureBody(t, "status-example.json"), "notifications.github.example-org.Hello-World.ci.status.success"},
		{"a merge group's requested checks", "merge_group", githubFixtureBody(t, "recorded/merge_group-checks_requested.json"), octoRepo + "merge_group.checks_requested"},
		{"a pull request the merge queue dequeued", "pull_request", dequeued, exampleRepo + "pull_request.dequeued"},
		{"a pull request the merge queue enqueued", "pull_request", enqueued, exampleRepo + "pull_request.enqueued"},
		{"a pull request opened", "pull_request", githubFixtureBody(t, "recorded/pull_request-opened.json"), ""},
	}
}

func githubLaneEnvelopes(t *testing.T, event, delivery string, body []byte) map[string]contracts.Envelope {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	envelopes := map[string]contracts.Envelope{}
	for _, item := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload, EventID: "e", TraceID: "t"}, "@legion") {
		envelopes[item.Topic] = item
	}
	return envelopes
}

func (r *ciLaneRig) notificationMessages(t *testing.T) []*nats.RawStreamMsg {
	t.Helper()
	return r.streamMessages(t, bus.Stream)
}

func alwaysFollowCI(context.Context, string) (bool, error) { return true, nil }

func withFixtureCICopies() GitHubOption {
	return WithCICopies(true, func() int64 { return 12345 }, copyEpochAt(12345))
}

// copyEpochRead answers each read of the copy stream's identity with *epoch, the value the
// test's cache holds: a test that replaces the copy stream sets it to the new stream's.
func copyEpochRead(epoch *int64) func(context.Context) (int64, error) {
	return func(context.Context) (int64, error) { return *epoch, nil }
}

func copyEpochAt(epoch int64) func(context.Context) (int64, error) { return copyEpochRead(&epoch) }

// replacingCopyPublisher deletes and recreates ENVOY_CI_COPIES once, around the first copy it
// publishes: before that publish when before is set, else right after its acknowledgement.
type replacingCopyPublisher struct {
	*bus.Client
	before  bool
	replace func()
}

func (p *replacingCopyPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, observed func(string, bool, bool, int)) (uint64, error) {
	replace := p.replace
	if stream != "ENVOY_CI_COPIES" || replace == nil {
		return p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
	}
	p.replace = nil
	if p.before {
		replace()
	}
	seq, err := p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
	if err == nil && !p.before {
		replace()
	}
	return seq, err
}

// A copy's acknowledgement names its stream and sequence, not the incarnation of
// ENVOY_CI_COPIES (its creation epoch) that stored it. A receipt that pairs one incarnation's
// epoch with another's sequence names no copy, and Dispatch can file it under an earlier
// receipt's position (INFRA-9991). A 200 answer's receipt names the incarnation that holds its
// copy. Where a read after the acknowledgement does not confirm that incarnation, the answer is
// a 503 that stores no receipt, and GitHub's redelivery stores it.
func TestCICopyReceiptNamesTheStreamThatHoldsItsCopy(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	for _, row := range []struct {
		name            string
		replace, before bool
		readErr         error
		noStream        bool
		answers         int
	}{
		{name: "stream not replaced", answers: 1},
		{name: "stream replaced after the epoch read, before the publish", replace: true, before: true, answers: 2},
		{name: "stream replaced right after the acknowledgement", replace: true, answers: 2},
		{name: "the read after the acknowledgement fails", readErr: errors.New("JetStream did not answer"), answers: 2},
		{name: "the read after the acknowledgement finds no stream", noStream: true, answers: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, nil)
			cached := addCopyStream(t, rig.js, 12*time.Hour)
			publisher := &replacingCopyPublisher{Client: rig.client, before: row.before}
			if row.replace {
				original := cached
				publisher.replace = func() {
					if err := rig.js.DeleteStream(stream); err != nil {
						t.Fatal(err)
					}
					if addCopyStream(t, rig.js, 12*time.Hour) == original {
						t.Fatalf("recreation kept the broker creation epoch %d", original)
					}
				}
			}
			live := func() int64 {
				t.Helper()
				info, err := rig.js.StreamInfo(stream, testnats.MaxWait(t))
				if err != nil {
					t.Fatal(err)
				}
				return bus.StreamEpoch(info.Created)
			}
			unanswered := row.readErr != nil || row.noStream
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithCICopies(true, func() int64 { return cached }, func(context.Context) (int64, error) {
					if unanswered {
						unanswered = false
						if row.readErr != nil {
							return 0, row.readErr
						}
						cached = 0
						return 0, nil
					}
					cached = live()
					return cached, nil
				}))
			delivery, body := uuid.NewString(), recordedJob(t, "completed")
			var codes []int
			for len(codes) < row.answers {
				post := serveSigned(handler, "workflow_job", delivery, body, "", "")
				codes = append(codes, post.Code)
				if post.Code == http.StatusOK {
					break
				}
				if post.Code != http.StatusServiceUnavailable {
					t.Fatalf("answers %v; a delivery whose copy is not confirmed gets 503", codes)
				}
				if n := len(rig.streamMessages(t, "ENVOY_CI_RECEIPTS")); n != 0 {
					t.Fatalf("answers %v: the 503 stored %d receipts; want none before a 200", codes, n)
				}
			}
			receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
			if len(receipts) != 1 {
				t.Fatalf("answers %v stored %d receipts; want one", codes, len(receipts))
			}
			receipt, err := contracts.DecodeGitHubCIReceipt(receipts[0].Subject, envelopeOf(t, receipts[0]))
			if err != nil {
				t.Fatal(err)
			}
			if now := live(); receipt.RawStream != stream || receipt.RawEpoch != now {
				t.Fatalf("answers %v: the receipt names copy %d of epoch %d; the stream that holds the copies has epoch %d",
					codes, receipt.RawSequence, receipt.RawEpoch, now)
			}
			copies := rig.streamMessages(t, stream)
			if len(copies) != 1 || copies[0].Sequence != receipt.RawSequence || envelopeOf(t, copies[0]).SourceEventID != delivery {
				t.Fatalf("answers %v: the receipt names copy %d; the stream holds %d copies", codes, receipt.RawSequence, len(copies))
			}
			if codes[len(codes)-1] != http.StatusOK || len(codes) != row.answers {
				t.Fatalf("answers %v; want %d answers: a 503 for each attempt whose copy's stream the read after its acknowledgement did not confirm, then a 200",
					codes, row.answers)
			}
		})
	}
}

func TestCICopyPublishErrorRefreshesEpoch(t *testing.T) {
	t.Parallel()
	publisher := &copyFailingPublisher{copyErr: errors.New("CI copy publish unavailable")}
	reads := 0
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true, func() int64 { return 12345 }, func(context.Context) (int64, error) {
			reads++
			return 12345, nil
		}))
	post := serveSigned(handler, "workflow_job", uuid.NewString(), recordedJob(t, "completed"), "", "")
	if post.Code != http.StatusServiceUnavailable || reads != 1 {
		t.Fatalf("copy error returned HTTP %d and read the epoch %d times; want 503 and one read", post.Code, reads)
	}
}

// A failed copy publish can follow a replacement of ENVOY_CI_COPIES, so the webhook reads the
// stream's epoch again before it answers 503. The answer waits for that read, so the read keeps
// to the request's deadline. While NATS is unreachable every publish fails and each read waits
// its whole timeout, so concurrent failures share one read.
func TestCICopyPublishFailuresShareOneRefreshWithinTheRequestDeadline(t *testing.T) {
	t.Parallel()
	const deadline = 2 * time.Second
	publisher := &copyFailingPublisher{copyErr: errors.New("CI copy publish unavailable")}
	var reads atomic.Int32
	reading := make(chan struct{}, 4)
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return 12345 }, func(ctx context.Context) (int64, error) {
			reads.Add(1)
			reading <- struct{}{}
			select { // A read that NATS does not answer, bounded so that the test ends.
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(5 * deadline):
				return 0, errors.New("the read ignored the request's deadline")
			}
		}))
	body := recordedJob(t, "completed")
	type answer struct {
		code    int
		elapsed time.Duration
	}
	answers := make(chan answer, 3)
	post := func() {
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body)).WithContext(ctx)
		req.Header.Set("X-GitHub-Delivery", uuid.NewString())
		req.Header.Set("X-GitHub-Event", "workflow_job")
		req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
		rec := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(rec, req)
		answers <- answer{rec.Code, time.Since(start)}
	}
	go post()
	select {
	case <-reading:
	case <-time.After(deadline):
		t.Fatal("the first failed publish did not read the copy stream's epoch")
	}
	go post() // Both fail while the first read waits.
	go post()
	for range 3 {
		a := <-answers
		if a.code != http.StatusServiceUnavailable || a.elapsed > deadline+time.Second {
			t.Errorf("a failed copy publish answered HTTP %d after %s; want 503 within its request's deadline of %s",
				a.code, a.elapsed.Round(time.Millisecond), deadline)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("three concurrent failed publishes read the copy stream's epoch %d times; want one read they share", n)
	}
}

func TestCICopyRefreshesAZeroEpochBeforePublishing(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	actual := addCopyStream(t, rig.js, 12*time.Hour)
	var cached int64
	recoverCache := false
	reads := 0
	handler := GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return cached }, func(context.Context) (int64, error) {
			reads++
			if recoverCache {
				cached = actual
			}
			return cached, nil
		}))
	send := func() int {
		return serveSigned(handler, "workflow_job", uuid.NewString(), recordedJob(t, "completed"), "", "").Code
	}
	if code := send(); code != http.StatusServiceUnavailable || reads != 1 ||
		len(rig.streamMessages(t, "ENVOY_CI_COPIES")) != 0 || len(rig.streamMessages(t, "ENVOY_CI_RECEIPTS")) != 0 {
		t.Fatalf("unavailable epoch wrote a record or did not read it: HTTP %d, reads %d", code, reads)
	}
	recoverCache = true
	if code := send(); code != http.StatusOK || reads < 2 {
		t.Fatalf("the later request did not recover a missed creation advisory: HTTP %d, reads %d", code, reads)
	}
	receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
	if len(receipts) != 1 {
		t.Fatalf("got %d receipts, want exactly one", len(receipts))
	}
	receipt, err := contracts.DecodeGitHubCIReceipt(receipts[0].Subject, envelopeOf(t, receipts[0]))
	if err != nil || receipt.RawEpoch != actual {
		t.Fatalf("refreshed receipt: %+v, %v; want epoch %d", receipt, err, actual)
	}
}

func TestUnfollowedCIDeliveryStillStoresADispatchReceipt(t *testing.T) {
	t.Parallel()
	const receiptStream = "ENVOY_CI_RECEIPTS"
	const receiptSubject = "envoy.ci.receipts.scrubbed-login-2.Hello-World.workflow_job.completed"
	var epoch int64
	rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil))
	epoch = addCopyStream(t, rig.js, 12*time.Hour)
	delivery := uuid.NewString()
	for range 2 {
		if rec := rig.postFrom(t, "workflow_job", delivery, recordedJob(t, "completed"), "", ""); rec.Code != http.StatusOK {
			t.Fatalf("send with no follower: HTTP %d: %s", rec.Code, rec.Body.String())
		}
	}
	if held := rig.notificationSubjects(t); len(held) != 0 {
		t.Errorf("unfollowed repository generated notification records: %v", held)
	}
	copies, receipts := rig.streamMessages(t, "ENVOY_CI_COPIES"), rig.streamMessages(t, receiptStream)
	if len(receipts) != 1 || len(copies) != 1 {
		t.Fatalf("retained %d receipts and %d copies; want one of each", len(receipts), len(copies))
	}
	item := envelopeOf(t, receipts[0])
	receipt, err := contracts.DecodeGitHubCIReceipt(receipts[0].Subject, item)
	if err != nil || receipts[0].Subject != receiptSubject || receipts[0].Header.Get("Nats-TTL") != "" ||
		receipt.RawStream != "ENVOY_CI_COPIES" || receipt.RawSequence != copies[0].Sequence || receipt.RawEpoch != epoch || receipt.DeliveryGUID != delivery {
		t.Fatalf("Dispatch receipt does not name the acknowledged copy: %+v, %v", receipt, err)
	}
	info, err := rig.js.StreamInfo(receiptStream, testnats.MaxWait(t))
	if err != nil || info.State.Msgs != 1 || info.State.Bytes == 0 || info.Config.Storage != nats.FileStorage {
		t.Fatalf("need the stored byte count of exactly one file-backed receipt: %+v, %v", info, err)
	}
	t.Logf("file-backed Dispatch receipt STREAM.INFO state.bytes=%d", info.State.Bytes)
}

func TestCICopyAndReceiptUseSeparateAgeRetainedStreams(t *testing.T) {
	t.Parallel()
	const copyStream = "ENVOY_CI_COPIES"
	const copySubject = "envoy.ci.copies.scrubbed-login-2.Hello-World.workflow_job.completed"
	const referenceSubject = "notifications.github.scrubbed-login-2.Hello-World.ci.workflow_job.completed"
	const receiptSubject = "notifications.github.scrubbed-login-2.Hello-World.ci.receipt"
	for _, oversize := range []bool{false, true} {
		t.Run(fmt.Sprintf("oversize=%t", oversize), func(t *testing.T) {
			registry := metrics.New()
			const metric = "test_ci_copy_bytes"
			sizes := registry.NewHistogram(metric, "File-store size of each CI copy.", []float64{1024, 16384})
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCICopySizeHistogram(sizes))
			copyInfo, err := rig.js.AddStream(&nats.StreamConfig{
				Name: copyStream, Subjects: []string{"envoy.ci.copies.>"}, MaxAge: 12 * time.Hour,
				Retention: nats.LimitsPolicy, Discard: nats.DiscardNew,
			})
			if err != nil {
				t.Fatal(err)
			}
			epoch = copyInfo.Created.UnixMicro()
			body := recordedJob(t, "completed")
			if oversize {
				body = oversizeCopy(body, "action", int(rig.client.Conn.MaxPayload()))
			}
			delivery := uuid.NewString()
			for range 2 {
				if rec := rig.postFrom(t, "workflow_job", delivery, body, "", ""); rec.Code != http.StatusOK {
					t.Fatalf("publish without per-message TTL: HTTP %d: %s", rec.Code, rec.Body.String())
				}
			}
			copies, receipts := rig.streamMessages(t, copyStream), rig.notificationMessages(t)
			if len(copies) != 1 || copies[0].Subject != copySubject {
				t.Fatalf("copy stream holds %v; want one %s", copies, copySubject)
			}
			info, err := rig.js.StreamInfo(copyStream, testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			kind := "copy"
			if oversize {
				kind = "marker"
			}
			labels := fmt.Sprintf(`{family="workflow_job",kind=%q}`, kind)
			text := string(registry.Text(metric))
			if !strings.Contains(text, metric+"_count"+labels+" 1\n") ||
				!strings.Contains(text, metric+"_sum"+labels+" "+strconv.FormatUint(info.State.Bytes, 10)+"\n") {
				t.Fatalf("histogram does not count exactly one %s of %d stored bytes:\n%s", kind, info.State.Bytes, text)
			}
			if len(receipts) != 2 || receipts[0].Subject != referenceSubject || receipts[1].Subject != receiptSubject {
				t.Fatalf("notification stream holds %v; want one body-free reference then one receipt", receipts)
			}
			raw, reference, receipt := copies[0], receipts[0], receipts[1]
			const namespace = "envoy-ci-publish-id\x00"
			for _, msg := range []*nats.RawStreamMsg{raw, reference, receipt} {
				if got := msg.Header.Get("Nats-TTL"); got != "" {
					t.Errorf("%s has Nats-TTL %q", msg.Subject, got)
				}
				item := envelopeOf(t, msg)
				digest := strings.TrimPrefix(githubSign("s", []byte(namespace+item.DedupeKey)), "sha256=")
				want := "ci-webhook." + digest + ":" + msg.Subject
				if got := msg.Header.Get(nats.MsgIdHdr); got != want {
					t.Errorf("%s broker ID = %q; want ID scoped to the private webhook key and record", msg.Subject, got)
				}
			}
			if payload := envelopeOf(t, raw).Payload; !oversize {
				if payload != string(body) {
					t.Error("raw copy does not contain the signed webhook body")
				}
			} else {
				var marker contracts.GithubCIMarker
				if err := json.Unmarshal([]byte(payload), &marker); err != nil || marker.BodyBytes != len(body) || marker.Delivery != delivery || marker.BodyOmitted == "" {
					t.Fatalf("oversize payload is not a marker: %+v, %v", marker, err)
				}
			}
			var identity struct {
				RawStream   string `json:"raw_stream"`
				RawSequence uint64 `json:"raw_sequence"`
				RawEpoch    int64  `json:"raw_epoch"`
				Body        json.RawMessage
			}
			for _, msg := range []*nats.RawStreamMsg{reference, receipt} {
				if err := json.Unmarshal([]byte(envelopeOf(t, msg).Payload), &identity); err != nil ||
					identity.RawStream != copyStream || identity.RawSequence != raw.Sequence || identity.RawEpoch != info.Created.UnixMicro() || len(identity.Body) != 0 {
					t.Fatalf("%s does not name the stored copy without a body: %+v, %v", msg.Subject, identity, err)
				}
				t.Logf("%s: subject + JetStream headers + stored envelope = %d bytes", msg.Subject,
					bus.MessageBytes(&nats.Msg{Subject: msg.Subject, Data: msg.Data, Header: msg.Header}))
			}
		})
	}
}

func TestACutCheckRunCopyFitsWhereTheWholeCopyFits(t *testing.T) {
	t.Parallel()
	const event, stream, limit = "check_run", "ENVOY_CI_COPIES", 13_500
	for _, boundary := range []struct {
		name string
		set  func(*nats.StreamConfig)
	}{
		{"stream bytes", func(c *nats.StreamConfig) { c.MaxBytes = limit }},
		{"message size", func(c *nats.StreamConfig) { c.MaxMsgSize = limit }},
	} {
		t.Run(boundary.name, func(t *testing.T) {
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil))
			config := nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}, Discard: nats.DiscardNew, Storage: nats.FileStorage}
			boundary.set(&config)
			info, err := rig.js.AddStream(&config)
			if err != nil {
				t.Fatal(err)
			}
			epoch = bus.StreamEpoch(info.Created)
			prefix := `{"action":"completed","repository":{"id":900,"full_name":"acme/widgets"},"check_run":{"id":123,"head_sha":"` +
				strings.Repeat("a", 40) + `","status":"completed","conclusion":"success","output":{"summary":"`
			summary := strings.Repeat("<", 2000)
			body := prefix + summary + `<"}}}`
			var fields map[string]any
			if err := json.Unmarshal([]byte(body), &fields); err != nil {
				t.Fatal(err)
			}
			input := contracts.GithubEnvelopeInput{Event: event, Delivery: uuid.NewString(), Body: fields, EventID: uuid.NewString(), TraceID: uuid.NewString()}
			whole, ok := contracts.GithubCICopy(input, []byte(body))
			if !ok {
				t.Fatal("the whole-body control did not route to the copy stream")
			}
			whole.Topic = contracts.GitHubCICopyReferenceStreamSubject(whole.Topic)
			if _, err := rig.client.PublishStoredEachWithin(t.Context(), whole, stream, ciWebhookStoreKey("s", whole.DedupeKey), nil); err != nil {
				t.Fatalf("the old whole-body copy must fit: %v", err)
			}
			wholeInfo, err := rig.js.StreamInfo(stream)
			if err != nil || wholeInfo.State.Msgs != 1 {
				t.Fatalf("read the whole-body copy's size: %+v, %v", wholeInfo, err)
			}
			if err := rig.js.PurgeStream(stream); err != nil {
				t.Fatal(err)
			}

			delivery := uuid.NewString()
			if rec := rig.postFrom(t, event, delivery, []byte(body), "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("the whole copy fit at %d stored bytes, but the webhook answered %d: %s", wholeInfo.State.Bytes, rec.Code, rec.Body.String())
			}
			copies := rig.streamMessages(t, stream)
			if len(copies) != 1 {
				t.Fatalf("stored %d copies, want one", len(copies))
			}
			item := envelopeOf(t, copies[0])
			want := prefix + summary + `"}}}`
			if item.SourceEventID != delivery || item.Payload != want {
				t.Fatalf("stored %d payload bytes for %q, want the %d-byte cut copy for %q", len(item.Payload), item.SourceEventID, len(want), delivery)
			}
			info, err = rig.js.StreamInfo(stream)
			if err != nil || info.State.Bytes >= wholeInfo.State.Bytes {
				t.Fatalf("the cut copy's stream state = %+v, %v; want fewer than %d stored bytes", info, err, wholeInfo.State.Bytes)
			}
			receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
			if len(receipts) != 1 {
				t.Fatalf("stored %d receipts, want one", len(receipts))
			}
			receipt, err := contracts.DecodeGitHubCIReceipt(receipts[0].Subject, envelopeOf(t, receipts[0]))
			if err != nil || receipt.RawSequence != copies[0].Sequence || receipt.DeliveryGUID != delivery {
				t.Fatalf("receipt %+v, %v; want the retained copy at sequence %d", receipt, err, copies[0].Sequence)
			}
			t.Logf("whole copy used %d stored bytes, cut copy used %d at a %d-byte limit", wholeInfo.State.Bytes, info.State.Bytes, limit)
		})
	}
}

// ciReferences is the session references to CI copies that the notification stream holds.
func ciReferences(t *testing.T, rig *ciLaneRig) []*nats.RawStreamMsg {
	t.Helper()
	var references []*nats.RawStreamMsg
	for _, msg := range rig.notificationMessages(t) {
		if contracts.IsGithubCIKindSubject(msg.Subject) && !contracts.IsGitHubCIReceiptSubject(msg.Subject) {
			references = append(references, msg)
		}
	}
	return references
}

// ciSessionReceipts is the receipts of CI copies that the notification stream holds for sessions.
func ciSessionReceipts(t *testing.T, rig *ciLaneRig) []*nats.RawStreamMsg {
	t.Helper()
	var receipts []*nats.RawStreamMsg
	for _, msg := range rig.notificationMessages(t) {
		if contracts.IsGitHubCIReceiptSubject(msg.Subject) {
			receipts = append(receipts, msg)
		}
	}
	return receipts
}

// rawSequenceOf is the copy's sequence that a receipt or a reference names.
func rawSequenceOf(t *testing.T, msg *nats.RawStreamMsg) uint64 {
	t.Helper()
	var named struct {
		RawSequence uint64 `json:"raw_sequence"`
	}
	if err := json.Unmarshal([]byte(envelopeOf(t, msg).Payload), &named); err != nil {
		t.Fatal(err)
	}
	return named.RawSequence
}

// A session that follows a CI delivery reads GitHub's whole body, as before copies held only the
// fields Dispatch reads; a delivery nobody follows is stored as those fields. An attempt answered
// with a failure stores one copy, never both. Only where a follower registered before the listener's
// registry view applied the registration, and the caught-up registry names it, is the whole body
// stored beside the fields: the one delivery is answered 200, as before, and the follower is
// referred only to the whole body.
func TestACIFollowerReadsTheWholeMergeGroupBody(t *testing.T) {
	t.Parallel()
	const event, copyStream = "merge_group", "ENVOY_CI_COPIES"
	body := githubFixtureBody(t, "recorded/legion-merge_group-checks_requested.json")
	var sent struct {
		MergeGroup struct {
			HeadSHA string `json:"head_sha"`
		} `json:"merge_group"`
	}
	if err := json.Unmarshal(body, &sent); err != nil || len(sent.MergeGroup.HeadSHA) != 40 {
		t.Fatalf("the fixture names no merge_group.head_sha: %q, %v", sent.MergeGroup.HeadSHA, err)
	}
	for _, row := range []struct {
		name                           string
		view                           []bool // the view's answer; none where the listener has no view
		followed, catching, epochFails bool   // the first lookup fails (the registry is behind); the first epoch read after a copy fails
		whole                          []bool // each stored copy in order: whether it is GitHub's whole body
		referenced                     int    // the stored copy the follower's reference names, or -1
	}{
		{"a follower the view holds", []bool{true}, true, false, false, []bool{true}, 0},
		{"no follower", []bool{false}, false, false, false, []bool{false}, -1},
		{"a follower the view missed", []bool{false}, true, false, false, []bool{false, true}, 1},
		{"a follower and no view", nil, true, false, false, []bool{true}, 0},
		{"a follower the view missed, redelivered after a 503", []bool{false}, true, true, false, []bool{false, true}, 1},
		{"a follower the view missed, redelivered after the copy's own 503", []bool{false}, true, false, true, []bool{false, true}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var lookups atomic.Int32
			follows := func(context.Context, string) (bool, error) {
				if lookups.Add(1) == 1 && row.catching {
					return false, errors.New("the interest registry has not caught up")
				}
				return row.followed, nil
			}
			var epoch int64
			read := copyEpochRead(&epoch)
			var reads atomic.Int32
			readEpoch := func(ctx context.Context) (int64, error) {
				if reads.Add(1) == 1 && row.epochFails {
					return 0, errors.New("the copy stream's leader did not answer")
				}
				return read(ctx)
			}
			options := []GitHubOption{WithCICopies(true, func() int64 { return epoch }, readEpoch), WithCILane(nil, nil), WithCISessionFollowers(follows)}
			if len(row.view) > 0 {
				options = append(options, WithCIFollowerView(func(string) bool { return row.view[0] }))
			}
			rig := newCILaneRig(t, nil, options...)
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			delivery := uuid.NewString()
			if row.catching || row.epochFails {
				if rec := rig.postFrom(t, event, delivery, body, "integration", ciCopyStatusApp); rec.Code < http.StatusMultipleChoices {
					t.Fatalf("control: the attempt before the registry caught up answered HTTP %d, want a failure", rec.Code)
				}
				if copies := rig.streamMessages(t, copyStream); len(copies) != 1 || envelopeOf(t, copies[0]).Payload != projectedCopy(t, event, body) {
					t.Fatalf("after the failed attempt the stream holds %d copies, want only the fields: an attempt answered with a failure stores one copy", len(copies))
				}
			}
			if rec := rig.postFrom(t, event, delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("HTTP %d: %s", rec.Code, rec.Body.String())
			}
			copies := rig.streamMessages(t, copyStream)
			if len(copies) != len(row.whole) {
				t.Fatalf("stored %d copies, want %d", len(copies), len(row.whole))
			}
			for i, whole := range row.whole {
				stored := envelopeOf(t, copies[i]).Payload
				if whole && stored != string(body) {
					t.Fatalf("copy %d holds %d bytes, want GitHub's whole %d-byte body with merge_group.head_sha %s", i, len(stored), len(body), sent.MergeGroup.HeadSHA)
				}
				if !whole && (stored != projectedCopy(t, event, body) || strings.Contains(stored, sent.MergeGroup.HeadSHA)) {
					t.Fatalf("copy %d must hold only the fields Dispatch reads, got %s", i, stored)
				}
			}
			references := ciReferences(t, rig)
			if row.referenced < 0 {
				if len(references) != 0 {
					t.Fatalf("no follower, but the notification stream holds %d references", len(references))
				}
				return
			}
			if len(references) != 1 || rawSequenceOf(t, references[0]) != copies[row.referenced].Sequence {
				t.Fatalf("the follower holds %d references, want one naming sequence %d, GitHub's whole body, and none naming the fields", len(references), copies[row.referenced].Sequence)
			}
			if receipts := ciSessionReceipts(t, rig); len(receipts) != 1 || rawSequenceOf(t, receipts[0]) != copies[row.referenced].Sequence {
				t.Fatalf("the notification stream holds %d receipts for sessions, want one naming the copy the reference names, sequence %d", len(receipts), copies[row.referenced].Sequence)
			}
			// Dispatch's receipt names the first copy; the intake refuses a later one under the same
			// dedupe key as a duplicate.
			receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
			if len(receipts) != 1 || rawSequenceOf(t, receipts[0]) != copies[0].Sequence {
				t.Fatalf("the receipts stream holds %d receipts, want one naming the first copy, sequence %d", len(receipts), copies[0].Sequence)
			}
		})
	}
}

// A full stream that refuses the fields of a copy is answered as it was when the listener stored
// the whole body: the whole body is stored, or its marker where the whole body is past the payload
// limit, and only a refusal of that is a 503, whose redelivery GitHub would be asked for. Where the
// stream took the fields of a delivery whose follower registered before the listener's registry
// view applied it, and then refuses the whole body, the answer is the 503 a refused copy got before,
// with no reference to the fields: a host drops a second reference to the same delivery, so only
// then can the redelivery refer the follower to the whole body.
func TestAFullStreamStoresWhatTheWholeBodyWouldHaveStored(t *testing.T) {
	t.Parallel()
	const event, stream, payloadCap = "check_run", "ENVOY_CI_COPIES", 16 << 10
	body := []byte(`{"action":"completed","repository":{"id":900,"full_name":"acme/widgets"},"check_run":{"id":123,"head_sha":"` +
		strings.Repeat("a", 40) + `","status":"completed","conclusion":"success","output":{"summary":"` + strings.Repeat("<", 2001) +
		`","text":"` + strings.Repeat("x", 8<<10) + `"}}}`)
	for _, row := range []struct {
		name     string
		connect  []bus.ConnectOption
		maxBytes int64
		follower bool
		code     int
		stored   string
	}{
		{"a whole body past the payload limit", []bus.ConnectOption{bus.WithMaxPayloadCap(payloadCap)}, 4 << 10, false, http.StatusOK, "marker"},
		{"a whole body within the payload limit", nil, 4 << 10, false, http.StatusServiceUnavailable, ""},
		{"a follower the view missed, with room for the fields alone", nil, 16 << 10, true, http.StatusServiceUnavailable, "fields"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var epoch int64
			options := []GitHubOption{WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil)}
			if row.follower {
				options = append(options, WithCISessionFollowers(alwaysFollowCI), WithCIFollowerView(func(string) bool { return false }))
			}
			rig := newCILaneRigWith(t, testnats.URL(t), row.connect, nil, options...)
			info, err := rig.js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}, Discard: nats.DiscardNew,
				Storage: nats.FileStorage, MaxBytes: row.maxBytes})
			if err != nil {
				t.Fatal(err)
			}
			epoch = bus.StreamEpoch(info.Created)
			var fields map[string]any
			if err := json.Unmarshal(body, &fields); err != nil {
				t.Fatal(err)
			}
			input := contracts.GithubEnvelopeInput{Event: event, Delivery: uuid.NewString(), Body: fields, EventID: uuid.NewString(), TraceID: uuid.NewString()}
			whole, _ := contracts.GithubCICopy(input, body)
			whole.Topic = contracts.GitHubCICopyReferenceStreamSubject(whole.Topic)
			projected := whole
			projected.Payload = projectedCopy(t, event, body)
			if err := rig.client.TooLargeToPublish(whole); errors.Is(err, bus.ErrTooLarge) != (row.stored == "marker") {
				t.Fatalf("control: the whole body's size check = %v, want too large %t", err, row.stored == "marker")
			}
			if !row.follower {
				if _, err := rig.client.PublishStoredEachWithin(t.Context(), projected, stream, "control-fields", nil); !errors.Is(err, bus.ErrStreamFull) {
					t.Fatalf("control: the stream must refuse the fields as full: %v", err)
				}
			}

			delivery := uuid.NewString()
			rec := rig.postFrom(t, event, delivery, body, "integration", ciCopyStatusApp)
			copies := rig.streamMessages(t, stream)
			if rec.Code != row.code {
				t.Fatalf("HTTP %d and %d stored copies, want %d: %s", rec.Code, len(copies), row.code, rec.Body.String())
			}
			switch row.stored {
			case "":
				if len(copies) != 0 {
					t.Fatalf("a full stream refuses the whole body too, yet it holds %d copies", len(copies))
				}
			case "marker":
				var marker contracts.GithubCIMarker
				if len(copies) != 1 {
					t.Fatalf("stored %d copies, want the whole body's marker", len(copies))
				}
				item := envelopeOf(t, copies[0])
				if err := json.Unmarshal([]byte(item.Payload), &marker); err != nil || marker.BodyOmitted == "" || marker.BodyBytes != len(body) || item.SourceEventID != delivery {
					t.Fatalf("stored %q for %q, want the marker of the %d-byte body of %q: %v", item.Payload, item.SourceEventID, len(body), delivery, err)
				}
			case "fields":
				if _, err := rig.client.PublishStoredEachWithin(t.Context(), whole, stream, "control-whole", nil); !errors.Is(err, bus.ErrStreamFull) {
					t.Fatalf("control: the stream must have no room for the whole body beside the fields: %v", err)
				}
				if references := ciReferences(t, rig); len(copies) != 1 || envelopeOf(t, copies[0]).Payload != projected.Payload || len(references) != 0 {
					t.Fatalf("the stream holds %d copies and the follower %d references, want the fields and no reference to them", len(copies), len(references))
				}
				// Room comes back, as when older copies age out; GitHub's redelivery then stores the
				// whole body and refers the follower only to it.
				info, err := rig.js.StreamInfo(stream)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxBytes = 64 << 10
				if _, err := rig.js.UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
				if rec := rig.postFrom(t, event, delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
					t.Fatalf("the redelivery answered HTTP %d once the stream had room: %s", rec.Code, rec.Body.String())
				}
				copies = rig.streamMessages(t, stream)
				references := ciReferences(t, rig)
				if len(copies) != 2 || envelopeOf(t, copies[1]).Payload != string(body) || len(references) != 1 || rawSequenceOf(t, references[0]) != copies[1].Sequence {
					t.Fatalf("after the redelivery the stream holds %d copies and the follower %d references, want the fields, the whole body, and one reference to the whole body", len(copies), len(references))
				}
			}
		})
	}
}

// unansweredFieldsPublisher stores the first CI copy it publishes but answers as a stream that did
// not acknowledge it, and refuses the next one as a full stream where refuseWhole is set.
type unansweredFieldsPublisher struct {
	*bus.Client
	copies      atomic.Int32
	refuseWhole bool
}

func (p *unansweredFieldsPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, observed func(string, bool, bool, int)) (uint64, error) {
	if stream != "ENVOY_CI_COPIES" {
		return p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
	}
	switch p.copies.Add(1) {
	case 1:
		if _, err := p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("publish %s: %w", item.Topic, bus.ErrUnacknowledged)
	case 2:
		if p.refuseWhole {
			return 0, fmt.Errorf("publish %s: %w", item.Topic, bus.ErrStreamFull)
		}
	}
	return p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
}

// A publish of the fields that the stream does not answer may have stored them. Before copies held
// only the fields, such an attempt could store the whole body, which a redelivery found as a
// duplicate even in a full stream. So where the view names a follower by then, the listener stores
// the whole body before it answers the 503 an unanswered copy got before, and GitHub's redelivery
// finds that copy and refers the follower to it, as before. Where the view still names no
// follower, the attempt stores nothing more.
func TestAnUnansweredFieldsCopyIsFollowedByTheWholeBodyWhereTheViewNowNamesAFollower(t *testing.T) {
	t.Parallel()
	const event, copyStream = "merge_group", "ENVOY_CI_COPIES"
	body := githubFixtureBody(t, "recorded/legion-merge_group-checks_requested.json")
	for _, row := range []struct {
		name                  string
		viewAfter, refuse     bool
		codes                 []int  // the answer to each attempt
		whole                 []bool // each stored copy in order: whether it is GitHub's whole body
		referenced, receipted int    // the copy the follower's reference and Dispatch's receipt name, or -1
	}{
		{"the view names a follower after the fields went unanswered", true, false, []int{http.StatusServiceUnavailable, http.StatusOK}, []bool{false, true}, 1, 1},
		{"the view names a follower, and the stream refuses the whole body", true, true, []int{http.StatusServiceUnavailable}, []bool{false}, -1, -1},
		{"the view names no follower then either", false, false, []int{http.StatusServiceUnavailable, http.StatusOK}, []bool{false}, -1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var views atomic.Int32
			view := func(string) bool { return views.Add(1) > 1 && row.viewAfter }
			follows := func(context.Context, string) (bool, error) { return row.viewAfter, nil }
			var epoch int64
			rig := newCILaneRig(t, nil)
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			publisher := &unansweredFieldsPublisher{Client: rig.client, refuseWhole: row.refuse}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
				WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil),
				WithCISessionFollowers(follows), WithCIFollowerView(view))
			delivery := uuid.NewString()
			var codes []int
			for range row.codes {
				codes = append(codes, serveSigned(handler, event, delivery, body, "", "").Code)
				if n := len(rig.streamMessages(t, copyStream)); len(codes) == 1 && n != len(row.whole) {
					t.Fatalf("after the unanswered attempt the stream holds %d copies, want %d", n, len(row.whole))
				}
			}
			if !slices.Equal(codes, row.codes) {
				t.Fatalf("the attempts answered %v, want %v", codes, row.codes)
			}
			copies := rig.streamMessages(t, copyStream)
			if len(copies) != len(row.whole) {
				t.Fatalf("stored %d copies, want %d", len(copies), len(row.whole))
			}
			for i, whole := range row.whole {
				if stored := envelopeOf(t, copies[i]).Payload; whole != (stored == string(body)) || !whole && stored != projectedCopy(t, event, body) {
					t.Fatalf("copy %d holds %d bytes, want GitHub's whole body %t", i, len(stored), whole)
				}
			}
			references := ciReferences(t, rig)
			if row.referenced < 0 && len(references) != 0 || row.referenced >= 0 && (len(references) != 1 || rawSequenceOf(t, references[0]) != copies[row.referenced].Sequence) {
				t.Fatalf("the notification stream holds %d references, want one naming copy %d (-1: none)", len(references), row.referenced)
			}
			receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
			if row.receipted < 0 && len(receipts) != 0 || row.receipted >= 0 && (len(receipts) != 1 || rawSequenceOf(t, receipts[0]) != copies[row.receipted].Sequence) {
				t.Fatalf("the receipts stream holds %d receipts, want one naming copy %d (-1: none)", len(receipts), row.receipted)
			}
		})
	}
}

func TestMeasureStoredCICopyExamples(t *testing.T) {
	t.Parallel()
	const copyStream, receiptStream = "ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS"
	post := func(t *testing.T, rig *ciLaneRig, event string, body []byte) {
		t.Helper()
		if rec := rig.postFrom(t, event, uuid.NewString(), body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
			t.Fatalf("post %s: HTTP %d: %s", event, rec.Code, rec.Body.String())
		}
	}
	streamBytes := func(t *testing.T, rig *ciLaneRig, name string) uint64 {
		t.Helper()
		info, err := rig.js.StreamInfo(name, testnats.MaxWait(t))
		if err != nil || info.State.Msgs != 1 || info.Config.Storage != nats.FileStorage {
			t.Fatalf("%s must contain one file-backed record: %+v, %v", name, info, err)
		}
		return info.State.Bytes
	}
	escaped := func(t *testing.T, payload string) uint64 {
		t.Helper()
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return uint64(len(encoded) - 2)
	}
	type sized struct {
		event, action, fixture string
		body                   []byte
	}
	var fixtures []sized
	for _, family := range []struct {
		event   string
		actions []string
	}{
		{"check_run", []string{"created", "completed", "rerequested"}},
		{"check_suite", []string{"completed", "requested"}},
		{"workflow_job", []string{"queued", "in_progress", "waiting", "completed"}},
		{"workflow_run", []string{"requested", "completed"}},
		{"merge_group", []string{"checks_requested"}},
	} {
		for _, action := range family.actions {
			name := family.event + "-" + action
			fixtures = append(fixtures, sized{family.event, action, name, githubFixtureBody(t, "recorded/"+name+".json")})
		}
	}
	fixtures = append(fixtures, sized{"status", "success", "status-example", githubFixtureBody(t, "status-example.json")},
		sized{"pull_request", "dequeued", "pull-request-dequeued", githubFixtureBody(t, "pull-request-dequeued.json")})
	for _, row := range legionCIDeliveries(t) {
		var named struct{ Action, State string }
		if err := json.Unmarshal(row.body, &named); err != nil {
			t.Fatal(err)
		}
		fixtures = append(fixtures, sized{row.event, named.Action + named.State, strings.ReplaceAll(row.name, " ", "-"), row.body})
	}
	for _, fixture := range fixtures {
		t.Run(fixture.fixture, func(t *testing.T) {
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			post(t, rig, fixture.event, fixture.body)
			messages := rig.streamMessages(t, copyStream)
			copied := projectedCopy(t, fixture.event, fixture.body)
			if len(messages) != 1 || envelopeOf(t, messages[0]).Payload != copied {
				t.Fatal("the stored record does not hold the fields of the fixture that Dispatch reads")
			}
			stored := streamBytes(t, rig, copyStream)
			escapedCopy, escapedBody := escaped(t, copied), escaped(t, string(fixture.body))
			if stored <= escapedCopy {
				t.Fatalf("stored size %d does not include the encoded copy of %d bytes", stored, escapedCopy)
			}
			fixed := stored - escapedCopy
			// A copy of the whole body, as the listener stored before, differs only in its payload.
			t.Logf("COPY_SIZE family=%s action=%s fixture=%s topic_bytes=%d raw_bytes=%d copy_bytes=%d fixed_bytes=%d whole_stored_bytes=%d copy_stored_bytes=%d receipt_stored_bytes=%d",
				fixture.event, fixture.action, fixture.fixture, len(messages[0].Subject), len(fixture.body), len(copied), fixed,
				fixed+escapedBody, stored, streamBytes(t, rig, receiptStream))
		})
	}
	for _, row := range ciCopyDeliveries(t) {
		switch row.event {
		case "merge_group", "status", "pull_request":
			if row.copy == "" {
				continue
			}
		default:
			continue
		}
		t.Run("ceiling/"+row.name, func(t *testing.T) {
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			limit := rig.client.Conn.MaxPayload()
			if limit <= 0 {
				t.Fatal("the broker did not report a payload limit")
			}
			member := "action"
			if row.event == "status" {
				member = "state"
			}
			body := oversizeCopy(row.body, member, int(limit))
			post(t, rig, row.event, body)
			raw := rig.streamMessages(t, copyStream)
			if len(raw) != 1 {
				t.Fatalf("got %d stored records for one oversized delivery", len(raw))
			}
			var marker contracts.GithubCIMarker
			if err := json.Unmarshal([]byte(envelopeOf(t, raw[0]).Payload), &marker); err != nil || marker.BodyOmitted == "" || marker.BodyBytes != len(body) {
				t.Fatalf("oversized delivery did not become a marker: %+v, %v", marker, err)
			}
			t.Logf("COPY_CEILING family=%s topic_bytes=%d broker_payload_bytes=%d file_ceiling_bytes=%d oversized_raw_bytes=%d marker_stored_bytes=%d",
				row.event, len(raw[0].Subject), limit, limit+int64(len(raw[0].Subject))+34, len(body), streamBytes(t, rig, copyStream))
		})
	}
}

const ciCopyStatusApp = "5341305"

func (r *ciLaneRig) postFrom(t *testing.T, event, delivery string, body []byte, targetType, targetID string) *httptest.ResponseRecorder {
	t.Helper()
	return serveSigned(r.handler, event, delivery, body, targetType, targetID)
}

func serveSigned(handler http.Handler, event, delivery string, body []byte, targetType, targetID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", body))
	if targetType != "" {
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", targetType)
	}
	if targetID != "" {
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", targetID)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestEachCIDeliveryIsStoredOnceOnItsGitHubLaneCISubject(t *testing.T) {
	t.Parallel()
	for _, row := range ciCopyDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var epoch int64
			rig := newCILaneRig(t, smallStream, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
			if row.copy != "" {
				epoch = addCopyStream(t, rig.js, 12*time.Hour)
			}
			delivery := uuid.NewString()
			for attempt := range 2 {
				if rec := rig.postFrom(t, row.event, delivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
					t.Fatalf("send %d: status = %d %q, want 200", attempt+1, rec.Code, rec.Body.String())
				}
			}
			normalized := githubLaneEnvelopes(t, row.event, delivery, row.body)
			if row.event == "status" || row.event == "check_run" {
				var body map[string]any
				if err := json.Unmarshal(row.body, &body); err != nil {
					t.Fatal(err)
				}
				item, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{Event: row.event, Delivery: delivery, Body: body})
				if !ok && row.event == "status" {
					t.Fatal("the authorized status has no readiness envelope")
				}
				if ok {
					normalized[item.Topic] = item
				}
			}
			var subjects []string
			var receipt *nats.RawStreamMsg
			var rawSequence uint64
			if row.copy != "" {
				held := rig.streamMessages(t, "ENVOY_CI_COPIES")
				topic := contracts.GitHubCICopyReferenceStreamSubject(row.copy)
				if len(held) != 1 || held[0].Subject != topic {
					t.Fatalf("stored copies = %v, want one on %s", held, topic)
				}
				msg := held[0]
				rawSequence = msg.Sequence
				item := envelopeOf(t, msg)
				if item.Payload != string(row.body) || item.Topic != topic || item.Source != "github" ||
					item.SourceEventID != delivery || item.DedupeKey != "github-ci."+delivery ||
					!strings.HasPrefix(msg.Header.Get(nats.MsgIdHdr), "ci-webhook.") || msg.Header.Get("Nats-TTL") != "" {
					t.Fatalf("invalid stored copy on %s: %s", msg.Subject, msg.Header)
				}
			}
			for _, msg := range rig.notificationMessages(t) {
				if contracts.IsGitHubCIReceiptSubject(msg.Subject) {
					if receipt != nil {
						t.Fatal("duplicate receipt")
					}
					receipt = msg
					continue
				}
				subjects = append(subjects, msg.Subject)
				item := envelopeOf(t, msg)
				if msg.Subject == row.copy {
					ref, ok := contracts.DecodeGitHubCICopyReference(msg.Subject, item)
					if !ok || ref.RawSequence != rawSequence || ref.DeliveryGUID != delivery || msg.Header.Get("Nats-TTL") != "" {
						t.Errorf("invalid body-free copy reference on %s: %+v", msg.Subject, ref)
					}
					continue
				}
				if ttl := msg.Header.Get("Nats-TTL"); ttl != "" {
					t.Errorf("normalized envelope TTL = %q", ttl)
				}
				want, ok := normalized[msg.Subject]
				if !ok {
					t.Errorf("the stream holds a message on %s, which is neither the copy's subject %q nor a topic contracts.GithubEnvelopes gives", msg.Subject, row.copy)
					continue
				}
				if item.Payload != want.Payload || item.PayloadSummary != want.PayloadSummary || item.DedupeKey != want.DedupeKey ||
					item.Source != want.Source || item.SourceEventID != want.SourceEventID {
					t.Errorf("the envelope on %s is %+v, want contracts.GithubEnvelopes' %+v", msg.Subject, item, want)
				}
			}
			want := slices.Collect(maps.Keys(normalized))
			if row.copy != "" {
				want = append(want, row.copy)
			}
			slices.Sort(want)
			slices.Sort(subjects)
			if !slices.Equal(subjects, want) {
				t.Errorf("%s holds %q, want one message on each of %q", bus.Stream, subjects, want)
			}
			if row.copy == "" && receipt != nil || row.copy != "" && receipt == nil {
				t.Fatalf("receipt present = %t, want %t", receipt != nil, row.copy != "")
			}
			if receipt != nil {
				item := envelopeOf(t, receipt)
				decoded, err := contracts.DecodeGitHubCIReceipt(receipt.Subject, item)
				if err != nil || decoded.Kind != row.event || decoded.RawSequence != rawSequence || decoded.DeliveryGUID != delivery {
					t.Fatalf("receipt does not identify its raw copy: %+v, %v", decoded, err)
				}
				t.Logf("%s receipt payload=%d envelope=%d wire-body=%d bytes", row.event, len(item.Payload), len(receipt.Data),
					bus.MessageBytes(&nats.Msg{Data: receipt.Data, Header: receipt.Header}))
			}
			if contracts.IsCILaneEvent(row.event) {
				held := rig.messages(t)
				if len(held) != 1 || envelopeOf(t, held[0]).Payload != string(row.body) || !strings.HasPrefix(held[0].Subject, contracts.CITopicPrefix) {
					t.Errorf("%s holds %d messages, want the delivery's body once on its CI-lane subject", topology.CIEventsStream, len(held))
				} else if ttl := held[0].Header.Get("Nats-TTL"); ttl != "" {
					t.Errorf("legacy CI lane TTL = %q", ttl)
				}
			}
			reader, err := rig.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
				FilterSubjects: contracts.GithubFiltersWithoutCI(contracts.GithubTopicPrefix + "*.*"),
				AckPolicy:      nats.AckNonePolicy,
			}, testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("create a reader of GitHub's lane but the CI copies: %v", err)
			}
			if reader.NumPending != uint64(len(normalized)) {
				t.Errorf("a reader of GitHub's lane but the CI copies has %d messages pending, want the %d normalized envelopes", reader.NumPending, len(normalized))
			}
		})
	}
}

func TestACIDeliveryWithTheCopiesOffPublishesNoCICopy(t *testing.T) {
	t.Parallel()
	for _, row := range ciCopyDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &mockPublisher{}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithStatusApp(ciCopyStatusApp),
				WithCILane(answeringLane{ack: bus.StoredAck{Sequence: 1}}, nil))
			if rec := serveSigned(handler, row.event, sharedDelivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			for _, item := range publisher.published {
				if strings.Contains(item.Topic, ".ci.") {
					t.Errorf("published %s with CI copies disabled", item.Topic)
				}
			}
		})
	}
}

func TestAStatusFromAnyWebhookButTheAppsPublishesNoCopy(t *testing.T) {
	t.Parallel()
	body := githubFixtureBody(t, "status-example.json")
	for _, row := range []struct {
		name, targetType, targetID string
		copied                     bool
	}{
		{"a repository's webhook", "repository", "1296269", false},
		{"another App's webhook", "integration", "5341240", false},
		{"a repository's webhook of the App's id", "repository", ciCopyStatusApp, false},
		{"no target headers", "", "", false},
		{"the App's webhook", "integration", ciCopyStatusApp, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var epoch int64
			rig := newCILaneRig(t, smallStream, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			if rec := rig.postFrom(t, "status", uuid.NewString(), body, row.targetType, row.targetID); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			held := rig.notificationSubjects(t)
			want := []string{}
			if row.copied {
				want = append(want, "notifications.github.example-org.Hello-World.ci.receipt",
					"notifications.github.example-org.Hello-World.ci.status.success", "notifications.github.example-org.Hello-World.readiness")
			}
			slices.Sort(held)
			if !slices.Equal(held, want) {
				t.Fatalf("%s holds %q, want %q", bus.Stream, held, want)
			}
		})
	}
}

func TestSignedCheckRunReadinessUsesTheSameGateWithAndWithoutAPullRequest(t *testing.T) {
	t.Parallel()
	head := githubFixtureBody(t, "recorded/check_run-created.json")
	merge := bodyVariant(t, head, func(body map[string]any) {
		run := body["check_run"].(map[string]any)
		run["head_sha"] = "0123456789abcdef0123456789abcdef01234567"
		run["pull_requests"] = []any{}
		run["check_suite"].(map[string]any)["head_branch"] = "refs/pull/2/merge"
	})
	const repository = "notifications.github.scrubbed-login-2.Hello-World"
	const readiness = repository + ".readiness"
	const copy = "envoy.ci.copies.scrubbed-login-2.Hello-World.check_run.created"
	const receipt = "envoy.ci.receipts.scrubbed-login-2.Hello-World.check_run.created"
	for _, run := range []struct {
		name     string
		body     []byte
		recorded int
	}{
		{"pull_request_head", head, 1},
		{"test_merge_without_pull_request", merge, 0},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			for _, setting := range []struct {
				name, targetID string
				copies         bool
				topics         []string
			}{
				{"authorized", ciCopyStatusApp, true, []string{copy, receipt, readiness}},
				{"other_webhook", "5341240", true, []string{copy, receipt}},
				{"copies_off", ciCopyStatusApp, false, nil},
			} {
				t.Run(setting.name, func(t *testing.T) {
					publisher, recorder := &mockPublisher{}, &mockRecorder{}
					handler := GitHubHandler("s", "@legion", "", publisher, recorder,
						bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(setting.copies, func() int64 { return 12345 }, copyEpochAt(12345)), WithStatusApp(ciCopyStatusApp))
					rec := serveSigned(handler, "check_run", uuid.NewString(), run.body, "integration", setting.targetID)
					if rec.Code != http.StatusOK {
						t.Fatalf("signed check run returned %d, want 200: %s", rec.Code, rec.Body.String())
					}
					if got := len(recorder.calls); got != run.recorded {
						t.Errorf("recorded %d CI observations, want %d", got, run.recorded)
					}
					var topics []string
					for _, item := range publisher.published {
						topics = append(topics, item.Topic)
					}
					if !slices.Equal(topics, setting.topics) {
						t.Errorf("published %q in order, want %q", topics, setting.topics)
					}
				})
			}
		})
	}
}

func TestRulesetReadinessUsesTheAuthorizedWebhookAndBodySizeFallback(t *testing.T) {
	t.Parallel()
	const ready = "notifications.github.acme.widgets.readiness"
	const updated = "2026-09-03T12:03:00Z"
	const branchRuleset = `{"action":"edited","repository":{"full_name":"acme/widgets"},"repository_ruleset":{"id":71,"target":"branch","updated_at":"` + updated + `"}}`
	tagRuleset := strings.Replace(branchRuleset, `"branch"`, `"tag"`, 1)
	for _, row := range []struct {
		name, event, targetID, body string
		copies, tooLarge, published bool
	}{
		{name: "authorized with copies off", event: "repository_ruleset", targetID: ciCopyStatusApp, body: branchRuleset, published: true},
		{name: "oversized body", event: "repository_ruleset", targetID: ciCopyStatusApp, body: branchRuleset, tooLarge: true, published: true},
		{name: "another app", event: "repository_ruleset", targetID: "5341240", body: branchRuleset, copies: true},
		{name: "non-branch ruleset", event: "repository_ruleset", targetID: ciCopyStatusApp, body: tagRuleset, copies: true},
		{name: "status without context or state", event: "status", targetID: ciCopyStatusApp, body: `{"repository":{"full_name":"acme/widgets"}}`, copies: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			publisher := &bodyPublisher{tooLarge: row.tooLarge}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithStatusApp(ciCopyStatusApp),
				WithBodies(true), WithCICopies(row.copies, func() int64 { return 12345 }, copyEpochAt(12345)))
			delivery := uuid.NewString()
			rec := serveSigned(handler, row.event, delivery, []byte(row.body), "integration", row.targetID)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			if !row.published {
				if len(publisher.published) != 0 {
					t.Fatalf("published %+v, want no envelopes", publisher.published)
				}
				return
			}
			if len(publisher.published) != 1 {
				t.Fatalf("published %+v, want one readiness envelope", publisher.published)
			}
			item := publisher.published[0]
			if item.Topic != ready || item.GithubEvent != row.event {
				t.Fatalf("published on %q with event %q, want %q with event %q", item.Topic, item.GithubEvent, ready, row.event)
			}
			if !row.tooLarge {
				if item.GithubBody != row.body || item.GithubBodyOmitted != nil {
					t.Fatalf("readiness envelope does not carry the ruleset body: %+v", item)
				}
				return
			}
			marker := item.GithubBodyOmitted
			if publisher.refused != 1 || item.GithubBody != "" || marker == nil || marker.ObjectID != "71" || marker.Delivery != delivery {
				t.Fatalf("body refused %d times, want one refusal and a marker for ruleset 71: %+v", publisher.refused, item)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil || payload["ruleset_updated_at"] != updated {
				t.Fatalf("omitted ruleset revision = %q, want %q: %v", payload["ruleset_updated_at"], updated, err)
			}
		})
	}
}

type copyFailingPublisher struct {
	mockPublisher
	copyErr error
}

func (p *copyFailingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	if p.copyErr != nil && contracts.IsGithubCIKindSubject(item.Topic) {
		return p.copyErr
	}
	return p.mockPublisher.PublishEachWithin(ctx, item, published)
}

func (p *copyFailingPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, published func(string, bool, bool, int)) (uint64, error) {
	if p.copyErr != nil {
		return 0, p.copyErr
	}
	return p.mockPublisher.PublishStoredEachWithin(ctx, item, stream, key, published)
}

func TestACopyThatIsNotStoredIsAnswered503AfterTheRecordAndTheEnvelopes(t *testing.T) {
	t.Parallel()
	for _, row := range ciCopyDeliveries(t) {
		if row.copy == "" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			publisher := &copyFailingPublisher{copyErr: errors.New("the test's bus stores no copy")}
			recorder := &mockRecorder{}
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies(), WithStatusApp(ciCopyStatusApp))
			delivery := uuid.NewString()
			if rec := serveSigned(handler, row.event, delivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d %q, want 503", rec.Code, rec.Body.String())
			}
			var payload map[string]any
			if err := json.Unmarshal(row.body, &payload); err != nil {
				t.Fatal(err)
			}
			observed := len(contracts.GithubCIObservations(row.event, payload, ""))
			if recorded := len(recorder.calls) + len(recorder.suiteCalls); observed > 0 && recorded == 0 {
				t.Errorf("the CI record took none of the delivery's %d observations before the copy's publish", observed)
			}
			var topics []string
			for _, item := range publisher.published {
				topics = append(topics, item.Topic)
			}
			want := slices.Collect(maps.Keys(githubLaneEnvelopes(t, row.event, delivery, row.body)))
			if item, ok := contracts.GithubReadinessEnvelope(contracts.GithubEnvelopeInput{
				Event: row.event, Delivery: delivery, Body: payload,
			}); ok {
				want = append(want, item.Topic)
			}
			slices.Sort(topics)
			slices.Sort(want)
			if !slices.Equal(topics, want) {
				t.Errorf("published %q before the copy's failure, want the normalized envelopes %q", topics, want)
			}
		})
	}
}

func TestACopiedCheckRunThatRecordsNothingPublishesOnlyItsReadiness(t *testing.T) {
	logged := captureLog(t)
	var epoch int64
	rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil), WithCISessionFollowers(nil))
	epoch = addCopyStream(t, rig.js, 12*time.Hour)
	delivery := uuid.NewString()
	body := []byte(`{"action":"completed","check_run":{"id":600,"name":"build","status":"completed","conclusion":"success",` +
		`"head_sha":"abcdef1234567890abcdef1234567890abcdef12","pull_requests":[],"app":{"id":1}},` +
		`"repository":{"full_name":"acme/widgets","name":"widgets","owner":{"login":"acme"}}}`)
	if rec := rig.postFrom(t, "check_run", delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	if got := rig.notificationSubjects(t); !slices.Equal(got, []string{"notifications.github.acme.widgets.readiness"}) {
		t.Errorf("notification subjects = %q, want only readiness", got)
	}
	for _, stream := range []string{"ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS"} {
		if got := rig.streamMessages(t, stream); len(got) != 1 {
			t.Errorf("%s holds %d envelopes, want one", stream, len(got))
		}
	}
	want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", delivery, ciCopyStatusApp, "published")
	if got := linesStarting(logged.String(), "github delivery outcome "); !slices.Equal(got, []string{want}) {
		t.Errorf("outcome lines = %q, want %q", got, want)
	}
}

func TestACICopyPublishFailureCountsTowardThePublishFailureAlarm(t *testing.T) {
	logged := captureDatedLog(t)
	publisher := &copyFailingPublisher{copyErr: errors.New("CI copy publish unavailable")}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), withFixtureCICopies())
	post := serveSigned(handler, contracts.GithubWorkflowJob, sharedDelivery, recordedJob(t, "completed"), "", "")
	if post.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %q, want 503", post.Code, post.Body.String())
	}
	var counted int
	for _, line := range loggedLines(logged) {
		if countedAsAFailedPublish(line) {
			counted++
		}
	}
	if counted != 1 {
		t.Errorf("got %d lines the publish-failure alarm counts, want one:\n%s", counted, logged.String())
	}
}

func TestCICopyReferenceAlsoUsesTheFormerRepositorySubject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		provision bool
		huge      bool
	}{
		{name: "disabled"},
		{name: "copied", provision: true},
		{name: "oversize stand-in", provision: true, huge: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, nil, WithCILane(nil, nil))
			var epoch int64
			if row.provision {
				epoch = addCopyStream(t, rig.js, 12*time.Hour)
			}
			const sha = "abcdef1234567890abcdef1234567890abcdef12"
			const rawSubject = "envoy.ci.copies.acme.widgets.workflow_job.completed"
			const referenceSubject = "notifications.github.acme.widgets.ci.workflow_job.completed"
			const receiptSubject = "notifications.github.acme.widgets.ci.receipt"
			body := []byte(`{"action":"completed","workflow_job":{"id":612,"head_sha":"` + sha + `","run_attempt":3},"repository":{"full_name":"acme/widgets","id":900,"private":true},"description":"never copied into the receipt"}`)
			renames, err := ghrename.Parse("acme/previous=acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			rig.handler = GitHubHandler("s", "@legion", "", ghrename.Publishing(rig.client, renames, logging.New("test")), &mockRecorder{},
				bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI))
			if row.huge {
				body = oversizeCopy(body, "action", int(rig.client.Conn.MaxPayload()))
			}
			delivery := uuid.NewString()
			wantCode := http.StatusServiceUnavailable
			if row.provision {
				wantCode = http.StatusOK
			}
			for range 2 {
				if result := rig.postFrom(t, "workflow_job", delivery, body, "", ""); result.Code != wantCode {
					t.Errorf("HTTP %d, want %d: %s", result.Code, wantCode, result.Body.String())
				}
			}
			if result := rig.postFrom(t, "pull_request", uuid.NewString(), githubFixtureBody(t, "recorded/pull_request-opened.json"), "", ""); result.Code != http.StatusOK {
				t.Fatalf("ordinary PR delivery: HTTP %d: %s", result.Code, result.Body.String())
			}
			var receipt *nats.RawStreamMsg
			references := 0
			var ordinary int
			var former int
			for _, msg := range rig.notificationMessages(t) {
				if got := msg.Header.Get("Nats-TTL"); got != "" {
					t.Errorf("%s has Nats-TTL %q", msg.Subject, got)
				}
				switch msg.Subject {
				case referenceSubject:
					references++
				case "notifications.github.acme.previous.ci.workflow_job.completed":
					former++
					if item := envelopeOf(t, msg); item.Source != "envoy" || !strings.Contains(item.Payload, `"raw_stream":"ENVOY_CI_COPIES"`) {
						t.Errorf("former name did not receive a body-free reference: %+v", item)
					}
				case receiptSubject:
					if receipt != nil {
						t.Fatal("duplicate receipt")
					}
					receipt = msg
				case "notifications.github.scrubbed-login-1.Hello-World.pr.2":
					ordinary++
				default:
					t.Errorf("unexpected publication on %s", msg.Subject)
				}
			}
			if ordinary != 1 {
				t.Errorf("ordinary publication count = %d, want 1", ordinary)
			}
			if !row.provision {
				if receipt != nil || former != 0 || references != 0 {
					t.Fatal("refused publish stored a reference or receipt")
				}
				return
			}
			copies := rig.streamMessages(t, "ENVOY_CI_COPIES")
			if len(copies) != 1 || receipt == nil || references != 1 {
				t.Fatal("missing or duplicated the raw copy, reference or receipt")
			}
			raw := copies[0]
			if former != 1 {
				t.Fatalf("former-name copies = %d, want 1", former)
			}
			if raw.Time.After(receipt.Time) {
				t.Fatalf("raw copy %d at %v did not precede receipt %d at %v", raw.Sequence, raw.Time, receipt.Sequence, receipt.Time)
			}
			if msgID := raw.Header.Get(nats.MsgIdHdr); !strings.HasSuffix(msgID, ":"+rawSubject) || strings.Contains(msgID, delivery) {
				t.Errorf("raw message ID does not bind its subject privately: %q", msgID)
			}
			if msgID := receipt.Header.Get(nats.MsgIdHdr); !strings.HasSuffix(msgID, ":"+receiptSubject) || strings.Contains(msgID, delivery) {
				t.Errorf("receipt message ID does not bind its subject privately: %q", msgID)
			}
			if item := envelopeOf(t, receipt); item.Source != "envoy" || item.SourceEventID != delivery {
				t.Fatalf("receipt source = %q/%q, want envoy/%s", item.Source, item.SourceEventID, delivery)
			}
			rawPayload := envelopeOf(t, raw).Payload
			if row.huge {
				var marker contracts.GithubCIMarker
				if err := json.Unmarshal([]byte(rawPayload), &marker); err != nil || marker.BodyBytes != len(body) || marker.Delivery != delivery || marker.BodyOmitted == "" {
					t.Fatalf("the copy is not the oversized stand-in: %#v, %v", marker, err)
				}
			} else if rawPayload != string(body) {
				t.Fatal("raw copy no longer holds the signed body")
			}
			receiptPayload := envelopeOf(t, receipt).Payload
			want := fmt.Sprintf(`{"repository":{"full_name":"acme/widgets","id":900},"head_sha":%q,"kind":"workflow_job","object_id":612,"attempt":3,"raw_stream":"ENVOY_CI_COPIES","raw_sequence":%d,"raw_epoch":%d}`, sha, raw.Sequence, epoch)
			if receiptPayload != want {
				t.Errorf("receipt = %s\nwant      %s", receiptPayload, want)
			}
			t.Logf("receipt payload bytes=%d, stored envelope bytes=%d", len(receiptPayload), len(receipt.Data))
		})
	}
}

func TestCICopyStatusContextSize(t *testing.T) {
	t.Parallel()
	const receiptTopic = "notifications.github.example-org.Hello-World.ci.receipt"
	post := func(value string) (stored *nats.RawStreamMsg, limit int) {
		t.Run(fmt.Sprintf("context-%d-bytes", len(value)), func(t *testing.T) {
			var epoch int64
			rig := newCILaneRig(t, nil, WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCILane(nil, nil))
			epoch = addCopyStream(t, rig.js, 12*time.Hour)
			limit = int(rig.client.Conn.MaxPayload())
			body := bodyVariant(t, githubFixtureBody(t, "status-example.json"), func(b map[string]any) {
				b["context"] = value
			})
			result := rig.postFrom(t, "status", uuid.NewString(), body, "integration", ciCopyStatusApp)
			msg, err := rig.js.GetLastMsg(bus.Stream, receiptTopic, testnats.MaxWait(t))
			if result.Code == http.StatusUnprocessableEntity && errors.Is(err, nats.ErrMsgNotFound) {
				return
			}
			if result.Code != http.StatusOK || err != nil {
				t.Fatalf("status context of %d bytes answered %d and receipt read returned %v", len(value), result.Code, err)
			}
			decoded, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelopeOf(t, msg))
			if err != nil || decoded.Context != value {
				t.Fatalf("receipt changed the %d-byte status context: %v", len(value), err)
			}
			stored = msg
		})
		return stored, limit
	}
	stress := strings.Repeat("🌱", 100)
	msg, limit := post(stress)
	if msg == nil {
		t.Fatal("the 100-character UTF-8 status context was refused")
	}
	t.Logf("status context=%d bytes (100 four-byte characters), receipt envelope=%d, wire-body=%d",
		len(stress), len(msg.Data), bus.MessageBytes(&nats.Msg{Data: msg.Data, Header: msg.Header}))
	low, high := 0, limit
	for high-low > 1 {
		middle := low + (high-low)/2
		if candidate, _ := post(strings.Repeat("x", middle)); candidate != nil {
			low = middle
		} else {
			high = middle
		}
	}
	largest, _ := post(strings.Repeat("x", low))
	firstRefused, _ := post(strings.Repeat("x", high))
	if largest == nil || firstRefused != nil {
		t.Fatalf("context admission boundary did not reproduce at %d and %d bytes on the %d-byte broker", low, high, limit)
	}
	t.Logf("broker max=%d bytes, longest admitted ASCII context=%d bytes, next byte refused, receipt envelope=%d, wire-body=%d bytes",
		limit, low, len(largest.Data), bus.MessageBytes(&nats.Msg{Data: largest.Data, Header: largest.Header}))
}
