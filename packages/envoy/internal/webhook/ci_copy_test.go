package webhook

// The copy of each CI delivery that GitHub's lane carries whole: its subject, its payload and its
// message id on a real hub, beside the envelopes the route publishes for the same delivery on
// GitHub's lane and on the CI lane.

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
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// ciCopyDelivery is one signed delivery of a CI kind: its event, its body as GitHub sends it, and
// the GitHub-lane subject its copy is stored on, empty for a delivery that has none.
type ciCopyDelivery struct {
	name, event string
	body        []byte
	copy        string
}

// githubFixtureBody is the fixture of scripts/fixtures/github named name, compact as GitHub sends
// a body.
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

// bodyVariant is body with change applied to its decoded object, encoded again.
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

// ciCopyDeliveries are a delivery of each CI kind, by both of the route's paths: a check run and a
// check suite of a pull request, which the route records in the CI store and publishes nothing
// else of, and every other delivery, which it publishes on GitHub's lane as it normalizes it. A
// pull request that is not a merge queue's move has no copy.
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

// githubLaneEnvelopes are the envelopes contracts.GithubEnvelopes gives the delivery of event under
// delivery, by topic: the normalized envelopes the route publishes on GitHub's lane.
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

// notificationMessages are the messages the notification stream holds, oldest first.
func (r *ciLaneRig) notificationMessages(t *testing.T) []*nats.RawStreamMsg {
	t.Helper()
	return r.streamMessages(t, bus.Stream)
}

// ciCopyStatusApp is the App whose webhook the CI rig takes a status from (WithStatusApp).
const ciCopyStatusApp = "5341305"

// postFrom sends body as a signed GitHub delivery of event under delivery from the webhook whose hook
// target headers are targetType and targetID, and returns the answer.
func (r *ciLaneRig) postFrom(t *testing.T, event, delivery string, body []byte, targetType, targetID string) *httptest.ResponseRecorder {
	t.Helper()
	return serveSigned(r.handler, event, delivery, body, targetType, targetID)
}

// serveSigned has handler serve body as a signed GitHub delivery of event under delivery from the
// webhook whose hook target headers are targetType and targetID, each left out where empty.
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

// Each CI delivery, sent twice under one GUID through the listener's App's webhook as GitHub's
// redelivery sends it, is stored once on the notification stream on its GitHub-lane CI subject,
// notifications.github.<owner>.<repo>.ci.<event>.<action> (a status's state in place of the
// action), with GitHub's body byte for byte as its payload, under the delivery's key and that
// subject as its message id, which no envelope the route normalizes from the delivery carries.
// Beside it the stream holds the ordinary normalized envelopes and any authorized readiness
// invalidation, once each. A reader of GitHub's lane but the CI copies (contracts.GithubFiltersWithoutCI)
// receives these envelopes but not the raw copy. The CI lane still holds each workflow_job and
// workflow_run once. A pull request opened is no CI delivery and
// has no copy.
func TestEachCIDeliveryIsStoredOnceOnItsGitHubLaneCISubject(t *testing.T) {
	t.Parallel()
	for _, row := range ciCopyDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, smallStream, WithCICopies(true))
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
			for _, msg := range rig.notificationMessages(t) {
				subjects = append(subjects, msg.Subject)
				item := envelopeOf(t, msg)
				if msg.Subject == row.copy {
					if want := "github-ci." + delivery + ":" + row.copy; msg.Header.Get(nats.MsgIdHdr) != want {
						t.Errorf("the copy's message id is %q, want %q", msg.Header.Get(nats.MsgIdHdr), want)
					}
					if item.Payload != string(row.body) || item.Topic != row.copy || item.Source != "github" ||
						item.SourceEventID != delivery || item.DedupeKey != "github-ci."+delivery {
						t.Errorf("the copy is %+v with a payload of %d bytes, want GitHub's %d-byte body whole on %s from delivery %s under key github-ci.%s",
							item, len(item.Payload), len(row.body), row.copy, delivery, delivery)
					}
					continue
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
			if contracts.IsCILaneEvent(row.event) {
				held := rig.messages(t)
				if len(held) != 1 || envelopeOf(t, held[0]).Payload != string(row.body) || !strings.HasPrefix(held[0].Subject, contracts.CITopicPrefix) {
					t.Errorf("%s holds %d messages, want the delivery's body once on its CI-lane subject", topology.CIEventsStream, len(held))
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

// With the copies off (ENVOY_GITHUB_CI_COPIES unset, the rig's default), each CI delivery, a
// status from the merge window's App's webhook among them, stores on the notification stream the
// envelopes contracts.GithubEnvelopes gives it, each once, and no copy: what the route published
// before the copies.
func TestACIDeliveryWithTheCopiesOffPublishesWhatItDidBefore(t *testing.T) {
	t.Parallel()
	for _, row := range ciCopyDeliveries(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCILaneRig(t, smallStream)
			delivery := uuid.NewString()
			if rec := rig.postFrom(t, row.event, delivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			want := slices.Collect(maps.Keys(githubLaneEnvelopes(t, row.event, delivery, row.body)))
			held := rig.notificationSubjects(t)
			slices.Sort(want)
			slices.Sort(held)
			if !slices.Equal(held, want) {
				t.Errorf("%s holds %q, want the normalized envelopes alone, %q", bus.Stream, held, want)
			}
		})
	}
}

// A status is published only where the listener's App's webhook delivered it: one delivered by a
// repository's webhook, by another App's or by a webhook that names no target is answered 200 and
// stored nowhere, since its copy carries GitHub's body and not the headers that say which webhook
// delivered it. The same body from the App's webhook is stored, so the refusal is the webhook's.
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
			rig := newCILaneRig(t, smallStream, WithCICopies(true))
			if rec := rig.postFrom(t, "status", uuid.NewString(), body, row.targetType, row.targetID); rec.Code != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
			}
			held := rig.notificationSubjects(t)
			want := []string{}
			if row.copied {
				want = append(want, "notifications.github.example-org.Hello-World.ci.status.success",
					"notifications.github.example-org.Hello-World.readiness")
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
	const readiness = "notifications.github.scrubbed-login-2.Hello-World.readiness"
	const copy = "notifications.github.scrubbed-login-2.Hello-World.ci.check_run.created"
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
				{"authorized", ciCopyStatusApp, true, []string{readiness, copy}},
				{"other_webhook", "5341240", true, []string{copy}},
				{"copies_off", ciCopyStatusApp, false, nil},
			} {
				t.Run(setting.name, func(t *testing.T) {
					publisher, recorder := &mockPublisher{}, &mockRecorder{}
					handler := GitHubHandler("s", "@legion", "", publisher, recorder,
						bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(setting.copies), WithStatusApp(ciCopyStatusApp))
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

// copyFailingPublisher publishes every envelope through mockPublisher, and fails each publish of a
// CI copy with copyErr. Readiness events still publish.
type copyFailingPublisher struct {
	mockPublisher
	copyErr error
}

func (p *copyFailingPublisher) PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error {
	tokens := strings.SplitN(item.Topic, ".", 6)
	if len(tokens) == 6 && tokens[4] == contracts.GithubCIKind {
		return p.copyErr
	}
	return p.mockPublisher.PublishEachWithin(ctx, item, published)
}

// A delivery whose copy the bus does not store is answered 503, so GitHub's redelivery sends it
// again, for every CI kind, after what the route does first: a pull request's check run and check
// suite are folded into the CI record, and every other kind's normalized envelopes are published.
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
			handler := GitHubHandler("s", "@legion", "", publisher, recorder, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true), WithStatusApp(ciCopyStatusApp))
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

// A delivery whose copy the bus does not store logs no outcome line, which the overlap reader takes
// as an attempt that failed, and its `github publish failed` line, after the error, names the
// delivery, its event and the copy's subject, so the failure can be tied to its delivery.
func TestACopyThatIsNotStoredNamesItsDeliveryEventAndTopic(t *testing.T) {
	logged := captureLog(t)
	for _, row := range ciCopyDeliveries(t) {
		if row.copy == "" {
			continue
		}
		t.Run(row.name, func(t *testing.T) {
			logged.Reset()
			publisher := &copyFailingPublisher{copyErr: errors.New("the test's bus stores no copy")}
			handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true), WithStatusApp(ciCopyStatusApp))
			delivery := uuid.NewString()
			if rec := serveSigned(handler, row.event, delivery, row.body, "integration", ciCopyStatusApp); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d %q, want 503", rec.Code, rec.Body.String())
			}
			want := fmt.Sprintf("github publish failed: the test's bus stores no copy delivery=%q event=%q topic=%s", delivery, row.event, row.copy)
			if got := linesStarting(logged.String(), "github publish failed: "); !slices.Equal(got, []string{want}) {
				t.Errorf("failure lines = %q, want %q", got, want)
			}
			if got := linesStarting(logged.String(), "github delivery outcome "); len(got) != 0 {
				t.Errorf("the failed delivery logged the outcome %q, want none", got)
			}
		})
	}
}

// A CI copy on an interest-retention stream stays until both readers acknowledge it. With no
// covering consumer, the same signed delivery's copy is not retained.
func TestCICopyOnInterestRetentionWaitsForBothReaders(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, smallStream, WithCICopies(true))
	info, err := rig.js.StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	config := info.Config
	config.Retention = nats.InterestPolicy
	if _, err := rig.js.UpdateStream(&config, testnats.MaxWait(t)); err != nil {
		t.Fatalf("set interest retention: %v", err)
	}
	body := recordedJob(t, "completed")
	if rec := rig.postFrom(t, contracts.GithubWorkflowJob, uuid.NewString(), body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("post without readers: status %d %q", rec.Code, rec.Body.String())
	}
	info, err = rig.js.StreamInfo(bus.Stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read the notification stream without readers: %v", err)
	}
	if info.State.Msgs != 0 {
		t.Fatalf("without readers the notification stream holds %d messages, want none", info.State.Msgs)
	}

	readers := []string{"clickhouse-notifications", "dispatch-ci"}
	filters := []string{"notifications.github.>", "notifications.github.*.*.ci.>"}
	var subs []*nats.Subscription
	for i, name := range readers {
		if _, err := rig.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
			Durable: name, FilterSubject: filters[i], AckPolicy: nats.AckExplicitPolicy,
		}, testnats.MaxWait(t)); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		sub, err := rig.js.PullSubscribe(filters[i], name, nats.Bind(bus.Stream, name))
		if err != nil {
			t.Fatalf("bind %s: %v", name, err)
		}
		subs = append(subs, sub)
	}
	if _, err := rig.js.AddConsumer(bus.Stream, &nats.ConsumerConfig{
		Durable: "non-ci", FilterSubject: "notifications.github.*.*.pr.>", AckPolicy: nats.AckExplicitPolicy,
	}, testnats.MaxWait(t)); err != nil {
		t.Fatalf("create the non-CI reader: %v", err)
	}
	delivery := uuid.NewString()
	if rec := rig.postFrom(t, contracts.GithubWorkflowJob, delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("post with readers: status %d %q", rec.Code, rec.Body.String())
	}
	legacy := rig.messages(t)
	if len(legacy) != 2 || envelopeOf(t, legacy[1]).Payload != string(body) {
		t.Fatalf("the CI lane holds %d messages, want both deliveries with the original body", len(legacy))
	}
	held := rig.notificationMessages(t)
	if len(held) != 1 || envelopeOf(t, held[0]).Payload != string(body) {
		t.Fatalf("stream holds %d messages, want the CI copy with the original body", len(held))
	}
	seq := held[0].Sequence
	pr, err := rig.js.Publish("notifications.github.acme.widgets.pr.7", []byte("pull request"))
	if err != nil {
		t.Fatalf("publish a pull request: %v", err)
	}
	for i, sub := range subs {
		messages, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
		if err != nil || len(messages) != 1 {
			t.Fatalf("fetch from %s: %d messages, %v", readers[i], len(messages), err)
		}
		if err := messages[0].AckSync(nats.Context(testwait.Context(t))); err != nil {
			t.Fatalf("acknowledge %s: %v", readers[i], err)
		}
		_, err = rig.js.GetMsg(bus.Stream, seq, testnats.MaxWait(t))
		if i == 0 && err != nil {
			t.Fatalf("the copy left before %s acknowledged it: %v", readers[1], err)
		}
		if i == 1 && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatalf("the copy remains after both acknowledgements: %v", err)
		}
	}
	if _, err := rig.js.GetMsg(bus.Stream, pr.Sequence, testnats.MaxWait(t)); err != nil {
		t.Fatalf("the pull request left with the CI copy: %v", err)
	}
}

// A workflow_job copy's github published line names the App that delivered it and the job's id
// and status, as the github delivery identity line does, so a reader can tell two deliveries of one
// job apart on the copy path too.
func TestACICopyLineNamesItsAppAndItsJob(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, smallStream, WithCICopies(true))
	delivery := uuid.NewString()
	if rec := rig.postFrom(t, contracts.GithubWorkflowJob, delivery, recordedJob(t, "completed"), "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	const topic = "notifications.github.scrubbed-login-2.Hello-World.ci.workflow_job.completed"
	var lines []string
	for _, line := range linesStarting(logged.String(), "github published ") {
		if slices.Contains(logFields(line), "topic="+topic) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("github published lines for the copy = %q, want one on %s", lines, topic)
	}
	fields := logFields(lines[0])
	for _, want := range []string{`key="github-ci.` + delivery + `"`, `target_id="` + ciCopyStatusApp + `"`, `object_id="1000001"`, `change_key="completed:success"`} {
		if !slices.Contains(fields, want) {
			t.Errorf("the copy's line %q has no field %s", lines[0], want)
		}
	}
}

// A stored copy makes a delivery's outcome published only for workflow_job and workflow_run, where
// it takes the CI lane's place. A check run of no pull request records nothing, so its outcome is
// ignored with its copy on as off, and the copy's own github published line logs the copy.
func TestACopiedCheckRunThatRecordsNothingIsIgnored(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, smallStream, WithCICopies(true))
	delivery := uuid.NewString()
	body := []byte(`{"action":"completed","check_run":{"id":600,"name":"build","status":"completed","conclusion":"success",` +
		`"head_sha":"abcdef1234567890abcdef1234567890abcdef12","pull_requests":[],"app":{"id":1}},` +
		`"repository":{"full_name":"acme/widgets","name":"widgets","owner":{"login":"acme"}}}`)
	if rec := rig.postFrom(t, "check_run", delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	const topic = "notifications.github.acme.widgets.ci.check_run.completed"
	var copies int
	for _, line := range linesStarting(logged.String(), "github published ") {
		if slices.Contains(logFields(line), "topic="+topic) {
			copies++
		}
	}
	if copies != 1 {
		t.Errorf("github published lines for the copy on %s = %d, want 1:\n%s", topic, copies, logged.String())
	}
	want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", delivery, ciCopyStatusApp, "ignored")
	if got := linesStarting(logged.String(), "github delivery outcome "); !slices.Equal(got, []string{want}) {
		t.Errorf("outcome lines = %q, want %q", got, want)
	}
}

// With the CI lane off, as after P6, a workflow_job whose copy is stored logs effect="published",
// and a job that targets an environment names its deployment's updated_at as the third part of
// change_key on its identity line and on its copy's github published line.
func TestAWorkflowJobCopyIsItsPublishWithTheCILaneOff(t *testing.T) {
	logged := captureLog(t)
	rig := newCILaneRig(t, nil, WithCICopies(true), WithCILane(nil, nil))
	delivery := uuid.NewString()
	body := bodyVariant(t, recordedJob(t, "completed"), func(b map[string]any) {
		b["deployment"] = map[string]any{"updated_at": "2026-12-20T09:00:00Z"}
	})
	if rec := rig.postFrom(t, contracts.GithubWorkflowJob, delivery, body, "integration", ciCopyStatusApp); rec.Code != http.StatusOK {
		t.Fatalf("status = %d %q, want 200", rec.Code, rec.Body.String())
	}
	const topic = "notifications.github.scrubbed-login-2.Hello-World.ci.workflow_job.completed"
	identity := linesStarting(logged.String(), "github delivery identity ")
	var copied []string
	for _, line := range linesStarting(logged.String(), "github published ") {
		if slices.Contains(logFields(line), "topic="+topic) {
			copied = append(copied, line)
		}
	}
	for _, lines := range [][]string{identity, copied} {
		if len(lines) != 1 {
			t.Fatalf("lines = %q, want one", lines)
		}
		fields := logFields(lines[0])
		for _, want := range []string{`object_id="1000001"`, `change_key="completed:success:2026-12-20T09:00:00Z"`} {
			if !slices.Contains(fields, want) {
				t.Errorf("the line %q has no field %s", lines[0], want)
			}
		}
	}
	want := fmt.Sprintf("github delivery outcome delivery=%q target_id=%q effect=%q", delivery, ciCopyStatusApp, "published")
	if got := linesStarting(logged.String(), "github delivery outcome "); !slices.Equal(got, []string{want}) {
		t.Errorf("outcome lines = %q, want %q", got, want)
	}
}
