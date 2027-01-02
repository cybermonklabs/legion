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

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copyRetryRawTopic = "envoy.ci.copies.scrubbed-login-2.Hello-World.workflow_job.completed"
const copyRetryReferenceTopic = "notifications.github.scrubbed-login-2.Hello-World.ci.workflow_job.completed"
const copyRetryReceiptTopic = "notifications.github.scrubbed-login-2.Hello-World.ci.receipt"

func addCopyStream(t *testing.T, js nats.JetStreamContext, maxAge time.Duration) int64 {
	t.Helper()
	info, err := js.AddStream(&nats.StreamConfig{
		Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"},
		MaxAge: maxAge, Discard: nats.DiscardNew, Storage: nats.FileStorage,
	})
	if err != nil {
		t.Fatalf("provision copy stream: %v", err)
	}
	return info.Created.UnixMicro()
}

// refusingCopyRig posts one delivery, again and again, to a webhook whose NATS user may not publish on refused until
// allow is called.
func refusingCopyRig(t *testing.T, refused string, copyAge time.Duration) (rig *ciLaneRig, delivery string, post func() *httptest.ResponseRecorder, allow func()) {
	t.Helper()
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{refused}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	server := testnats.StartGranted(t, user)
	rig = newCILaneRigOn(t, server.AdminURL, nil)
	epoch := addCopyStream(t, rig.js, copyAge)
	client, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI))
	body, delivery := recordedJob(t, "completed"), uuid.NewString()
	return rig, delivery, func() *httptest.ResponseRecorder { return serveSigned(handler, "workflow_job", delivery, body, "", "") }, func() {
		t.Helper()
		user.Grant.Publish.Deny = nil
		server.Regrant(t, user)
	}
}

func TestCICopyReferenceNamesTheFirstReceiptAfterARefusedTry(t *testing.T) {
	t.Parallel()
	rig, _, post, allow := refusingCopyRig(t, copyRetryReferenceTopic, 12*time.Hour)
	if result := post(); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("reference refusal answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	const besideTopic = "notifications.github.scrubbed-login-2.Hello-World.issue.1"
	if _, err := rig.js.Publish(besideTopic, []byte("{}")); err != nil {
		t.Fatalf("store another message before the second try: %v", err)
	}
	allow()
	for range 2 {
		if result := post(); result.Code != http.StatusOK {
			t.Fatalf("retry answered HTTP %d, want 200: %s", result.Code, result.Body.String())
		}
	}
	if got, want := rig.notificationSubjects(t), []string{copyRetryReceiptTopic, besideTopic, copyRetryReferenceTopic}; !slices.Equal(got, want) {
		t.Fatalf("the notification stream holds %q, want %q", got, want)
	}
	got := rig.notificationMessages(t)
	receipt, reference := got[0], got[2]
	named, ok := contracts.DecodeGitHubCICopyReference(reference.Subject, envelopeOf(t, reference))
	if !ok || named.ReceiptSequence != receipt.Sequence {
		t.Fatalf("the reference at %d is read as one: %t, and names its receipt at %d, want %d", reference.Sequence, ok, named.ReceiptSequence, receipt.Sequence)
	}
}

func TestCICopyReceiptRefusalCanResumeAfterRawExpiry(t *testing.T) {
	t.Parallel()
	rig, delivery, post, allow := refusingCopyRig(t, copyRetryReceiptTopic, time.Second)
	if result := post(); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("receipt refusal answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	got := rig.streamMessages(t, "ENVOY_CI_COPIES")
	if len(got) != 1 || got[0].Subject != copyRetryRawTopic {
		t.Fatalf("want one stored raw copy, got %v", got)
	}
	if got := rig.notificationSubjects(t); len(got) != 0 {
		t.Fatalf("while its receipt is refused the notification stream holds %v, want no reference", got)
	}
	raw := got[0]
	testwait.Until(t, "raw copy to expire from its store timestamp", func() (error, bool) {
		_, err := rig.js.GetMsg("ENVOY_CI_COPIES", raw.Sequence, testnats.MaxWait(t))
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatal(err)
		}
		return err, errors.Is(err, nats.ErrMsgNotFound)
	})
	if age := time.Since(raw.Time); age < time.Second {
		t.Fatalf("raw copy expired at age %s; MaxAge is measured from broker store time", age)
	}
	allow()
	for range 2 {
		if result := post(); result.Code != http.StatusOK {
			t.Fatalf("retry answered HTTP %d, want 200: %s", result.Code, result.Body.String())
		}
	}
	got = rig.notificationMessages(t)
	if len(got) != 2 || got[0].Subject != copyRetryReceiptTopic || got[1].Subject != copyRetryReferenceTopic {
		t.Fatalf("want one late receipt and then one reference, got %q", rig.notificationSubjects(t))
	}
	if first, again := envelopeOf(t, raw).EventID, envelopeOf(t, got[1]).EventID; again != first {
		t.Errorf("the delivery that is sent again has the event id %s, want %s as at first", again, first)
	}
	receipt, err := contracts.DecodeGitHubCIReceipt(got[0].Subject, envelopeOf(t, got[0]))
	if err != nil || receipt.RawSequence < raw.Sequence || got[0].Time.Sub(raw.Time) < time.Second {
		t.Fatalf("late receipt %+v (%v) predates raw sequence %d or its expiry", receipt, err, raw.Sequence)
	}
	if receipt.RawSequence != raw.Sequence {
		retry, err := rig.js.GetMsg("ENVOY_CI_COPIES", receipt.RawSequence, testnats.MaxWait(t))
		if err != nil || envelopeOf(t, retry).SourceEventID != delivery {
			t.Fatalf("receipt points to neither the original copy nor its retry: %v", err)
		}
	}
}

type ciCopyAckRecovery struct {
	name, subject          string
	stored                 int
	followed               bool
	result                 string
	sessionReceiptRetained bool
}

const copyAckRawTopic = "envoy.ci.copies.scrubbed-login-2.Hello-World.check_run.created"
const copyAckDispatchReceiptTopic = "envoy.ci.receipts.scrubbed-login-2.Hello-World.check_run.created"
const copyAckReferenceTopic = "notifications.github.scrubbed-login-2.Hello-World.ci.check_run.created"

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestCICopyRequiresEveryBrokerAck(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "ci-copy-recovery", time.Hour)
	for _, row := range []ciCopyAckRecovery{
		{"raw ack lost", copyAckRawTopic, 0, true, "stored", false},
		// The receipt precedes the copy, so the attempt whose copy acknowledgement is lost stored
		// both. With no follower to write, the retry stores no record the delivery lacked: the
		// receipt each attempt stores does not make the line stored.
		{"raw ack lost without session followers", copyAckRawTopic, 0, false, "duplicate", false},
		// The first receipt's acknowledgement is lost before the copy is published, so the delivery is
		// answered 503 and stores no copy. Main stores no receipt before the copy and could answer 200
		// here; the redelivery this answer can cost is a named limit of INFRA-3663 (#13897).
		{"dispatch receipt ack lost", copyAckDispatchReceiptTopic, 0, true, "stored", false},
		// With the copy and the session receipt retained, the reference is the one record the retry
		// stores, so its own result makes the line stored.
		{"raw ack lost with the session receipt retained", copyAckRawTopic, 0, true, "stored", true},
		{"receipt ack lost", copyRetryReceiptTopic, 1, true, "stored", false},
		{"reference ack lost", copyAckReferenceTopic, 2, true, "duplicate", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			cutCICopyAck(t, lines, row)
		})
	}
	// Main's arm whose Dispatch receipt acknowledgement is lost after the copy: here the receipt of the
	// accepted copy, the second on the Dispatch receipt subject. The copy is retained, as on main, and
	// the retry stores it no more.
	t.Run("accepted copy's receipt ack lost", func(t *testing.T) {
		cutCICopyAckAfter(t, lines, ciCopyAckRecovery{"accepted copy's receipt ack lost", copyAckDispatchReceiptTopic, 0, true, "stored", false}, 1)
	})
}

func cutCICopyAck(t *testing.T, lines *eventlinetest.Lines, row ciCopyAckRecovery) {
	t.Helper()
	cutCICopyAckAfter(t, lines, row, 0)
}

// cutCICopyAckAfter withholds the broker's reply to the publish on row's subject that follows the first
// skip of them.
func cutCICopyAckAfter(t *testing.T, lines *eventlinetest.Lines, row ciCopyAckRecovery, skip int) {
	t.Helper()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	logged := captureLog(t)
	registry := metrics.New()
	const copyBytesMetric = "test_ci_copy_recovery_bytes"
	sizes := registry.NewHistogram(copyBytesMetric, "File-store size of each CI copy.", []float64{1024, 16384})
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.Connect([]string{hold.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	recorder := &perPRCIRecorder{decisions: map[string]cistore.Decision{"2": cistore.DecisionRepeat}}
	options := []GitHubOption{WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCICopySizeHistogram(sizes)}
	if row.followed {
		options = append(options, WithCISessionFollowers(alwaysFollowCI))
	}
	handler := GitHubHandler("s", "@legion", "", client, recorder,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
	requireLine := func(before int, result string) {
		t.Helper()
		var got []map[string]any
		for _, entry := range lines.Entries(t)[before:] {
			if entry["event"] == "envoy.webhook" {
				got = append(got, entry)
			}
		}
		if len(got) != 1 {
			t.Fatalf("the delivery wrote %d webhook lines, want one: %v", len(got), got)
		}
		if got[0]["webhook_event"] != "check_run" || got[0]["result"] != result || got[0]["observation"] != "redelivery" {
			t.Errorf("the webhook line is %v, want event check_run, result %s and observation redelivery", got[0], result)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	delivery, body := uuid.NewString(), githubFixtureBody(t, "recorded/check_run-created.json")
	held := hold.HoldAfter(row.subject, skip)
	answered := make(chan *httptest.ResponseRecorder, 1)
	before := len(lines.Entries(t))
	go func() {
		answered <- serveSigned(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(ctx))
		}), "check_run", delivery, body, "", "")
	}()
	testwait.Receive(t, "the publish's broker reply to be held", held.Withheld())
	cancel()
	if result := testwait.Receive(t, "the canceled delivery to answer", answered); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("unacknowledged publish answered HTTP %d: %s", result.Code, result.Body.String())
	}
	requireLine(before, "refused")
	stored := rig.notificationMessages(t)
	if len(stored) != row.stored {
		t.Fatalf("without the acknowledgement want %d notification records, got %q", row.stored, rig.notificationSubjects(t))
	}
	copies := rig.streamMessages(t, "ENVOY_CI_COPIES")
	// The receipt is stored before the copy, so an attempt whose receipt acknowledgement is lost
	// stores no copy, and the first retry stores it.
	wantCopies := 1
	if row.subject == copyAckDispatchReceiptTopic && skip == 0 {
		wantCopies = 0
	}
	if len(copies) != wantCopies || (wantCopies == 1 && copies[0].Subject != copyAckRawTopic) {
		t.Fatalf("without the acknowledgement want %d retained raw copies, got %v", wantCopies, copies)
	}
	if row.subject == copyAckDispatchReceiptTopic || row.sessionReceiptRetained {
		receipts := rig.streamMessages(t, "ENVOY_CI_RECEIPTS")
		if len(receipts) != 1+skip || receipts[skip].Subject != copyAckDispatchReceiptTopic {
			t.Fatalf("without the acknowledgement want %d retained Dispatch receipts, got %v", 1+skip, receipts)
		}
		receipt := envelopeOf(t, receipts[skip])
		receipt.Topic = copyRetryReceiptTopic
		if _, err := rig.client.PublishStoredEachWithin(t.Context(), receipt, bus.Stream, ciWebhookStoreKey("s", receipt.DedupeKey), nil); err != nil {
			t.Fatalf("retain the session receipt before recovering its reference: %v", err)
		}
	}
	streams := []string{"ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS", bus.Stream}
	retained := map[string][]*nats.RawStreamMsg{}
	for _, stream := range streams {
		retained[stream] = rig.streamMessages(t, stream)
	}
	retry := GitHubHandler("s", "@legion", "", rig.client, recorder,
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), options...)
	histogramBefore := registry.Text(copyBytesMetric)
	initialReceipts := 1
	if row.subject == copyAckReferenceTopic || row.subject == copyRetryReceiptTopic || skip > 0 {
		initialReceipts = 2
	}
	for attempt, want := range []string{row.result, "duplicate"} {
		before := len(lines.Entries(t))
		logged.Reset()
		if result := serveSigned(retry, "check_run", delivery, body, "", ""); result.Code != http.StatusOK {
			t.Fatalf("new handler answered HTTP %d: %s", result.Code, result.Body.String())
		}
		requireLine(before, want)
		copyResult := "duplicate"
		if attempt == 0 && wantCopies == 0 {
			copyResult = "stored"
		}
		publications := linesStarting(logged.String(), "github published ")
		if len(publications) != 1 || !strings.Contains(publications[0], "topic="+copyAckRawTopic+" ") ||
			!strings.Contains(publications[0], " result="+copyResult+" resent=false ") {
			t.Errorf("retry publication logs = %q, want only the %s raw copy", publications, copyResult)
		}
		histogramAfter := registry.Text(copyBytesMetric)
		switch {
		case copyResult == "duplicate" && !bytes.Equal(histogramBefore, histogramAfter):
			t.Errorf("retry added copy-size observations:\nbefore:\n%safter:\n%s", histogramBefore, histogramAfter)
		case copyResult == "stored" && bytes.Equal(histogramBefore, histogramAfter):
			t.Errorf("the retry that stored the copy added no copy-size observation:\n%s", histogramAfter)
		}
		histogramBefore = histogramAfter
		stored = rig.notificationMessages(t)
		var subjects []string
		for _, message := range stored {
			subjects = append(subjects, message.Subject)
		}
		var wantSubjects []string
		if row.followed {
			wantSubjects = []string{copyRetryReceiptTopic, copyAckReferenceTopic}
		}
		if !slices.Equal(subjects, wantSubjects) {
			t.Fatalf("after retry want notification subjects %q, got %q", wantSubjects, subjects)
		}
		for _, stream := range streams {
			messages := rig.streamMessages(t, stream)
			wantMessages := 1
			if stream == "ENVOY_CI_RECEIPTS" {
				wantMessages = initialReceipts + 2*(attempt+1)
			}
			if stream != bus.Stream && len(messages) != wantMessages {
				t.Fatalf("after retry want %d messages on %s, got %d", wantMessages, stream, len(messages))
			}
			for _, original := range retained[stream] {
				message, err := rig.js.GetMsg(stream, original.Sequence, testnats.MaxWait(t))
				if err != nil || !message.Time.Equal(original.Time) || !bytes.Equal(message.Data, original.Data) {
					t.Fatalf("retry changed retained message %d on %s: %v", original.Sequence, stream, err)
				}
			}
			retained[stream] = messages
		}
	}
}

func TestCICopyAndReceiptExpireAtTheirOwnBrokerBoundaries(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, time.Second)
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.MaxAge, info.Config.Duplicates = 4*time.Second, 4*time.Second
	if _, err := rig.js.UpdateStream(&info.Config); err != nil {
		t.Fatal(err)
	}
	handler := GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI))
	if result := serveSigned(handler, "workflow_job", uuid.NewString(), recordedJob(t, "completed"), "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, notifications := rig.streamMessages(t, "ENVOY_CI_COPIES"), rig.notificationMessages(t)
	if len(copies) != 1 || len(notifications) != 2 || notifications[0].Subject != copyRetryReceiptTopic {
		t.Fatalf("want one raw copy, receipt and reference: %v, %q", copies, rig.notificationSubjects(t))
	}
	raw, receipt := copies[0], notifications[0]
	expire := func(stream string, msg *nats.RawStreamMsg, ttl time.Duration) {
		t.Helper()
		testwait.WithinPolling(t, ttl+2*time.Second, 10*time.Millisecond, msg.Subject+" to expire", func() bool {
			_, err := rig.js.GetMsg(stream, msg.Sequence, testnats.MaxWait(t))
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatal(err)
			}
			return errors.Is(err, nats.ErrMsgNotFound)
		})
		if age := time.Since(msg.Time); age < ttl {
			t.Errorf("%s expired after %s from its store timestamp, want at least %s", msg.Subject, age, ttl)
		}
	}
	expire("ENVOY_CI_COPIES", raw, time.Second)
	if still, err := rig.js.GetMsg(bus.Stream, receipt.Sequence, testnats.MaxWait(t)); err != nil || !still.Time.Equal(receipt.Time) {
		t.Fatalf("the original receipt must outlive the raw copy: %v", err)
	}
	expire(bus.Stream, receipt, 4*time.Second)
}

func TestCICopyRetryAfterBrokerRestartKeepsOriginalReceipt(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	epoch := addCopyStream(t, rig.js, time.Second)
	observer := &recordingObserver{err: errors.New("downstream store not ready")}
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	post := func(client *bus.Client) *httptest.ResponseRecorder {
		handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{},
			bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true, func() int64 { return epoch }, copyEpochRead(&epoch)), WithCISessionFollowers(alwaysFollowCI), WithMergeState(observer))
		return serveSigned(handler, "workflow_job", delivery, body, "", "")
	}
	if result := post(rig.client); result.Code != http.StatusServiceUnavailable || len(observer.events) != 1 {
		t.Fatalf("downstream failure answered %d after %d calls; want 503 after a publish", result.Code, len(observer.events))
	}
	copies, original := rig.streamMessages(t, "ENVOY_CI_COPIES"), rig.notificationMessages(t)
	if len(copies) != 1 || len(original) != 2 || original[0].Subject != copyRetryReceiptTopic || original[1].Subject != copyRetryReferenceTopic {
		t.Fatalf("want the original copy, receipt and reference, got %q", rig.notificationSubjects(t))
	}
	raw, receipt := copies[0], original[0]
	testwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the raw copy to expire before restarting the broker", func() bool {
		_, err := rig.js.GetMsg("ENVOY_CI_COPIES", raw.Sequence, testnats.MaxWait(t))
		return errors.Is(err, nats.ErrMsgNotFound)
	})
	server.Stop(t)
	server.Start(t)
	restarted := newCILaneRigOn(t, url, nil)
	if got := restarted.notificationMessages(t); len(got) != 2 || got[0].Sequence != receipt.Sequence {
		t.Fatalf("restart must keep the reference and original receipt, got %q", restarted.notificationSubjects(t))
	}
	observer.err = nil
	result := post(restarted.client)
	got := restarted.notificationMessages(t)
	if len(got) != 2 || got[0].Subject != copyRetryReceiptTopic {
		t.Fatalf("retry must retain one reference and one receipt, got %q", restarted.notificationSubjects(t))
	}
	kept := got[0]
	identity, err := contracts.DecodeGitHubCIReceipt(kept.Subject, envelopeOf(t, kept))
	if err != nil || identity.DeliveryGUID != delivery || identity.RawSequence != raw.Sequence ||
		kept.Sequence != receipt.Sequence || !kept.Time.Equal(receipt.Time) || !bytes.Equal(kept.Data, receipt.Data) {
		t.Fatalf("retry changed the original receipt: %+v, %v", identity, err)
	}
	for _, copy := range restarted.streamMessages(t, "ENVOY_CI_COPIES") {
		if item := envelopeOf(t, copy); item.SourceEventID != identity.DeliveryGUID || item.Payload != projectedCopy(t, "workflow_job", body) {
			t.Fatalf("retried raw copy did not identify the same delivery %s", identity.DeliveryGUID)
		}
	}
	if result.Code != http.StatusOK || len(observer.events) != 2 {
		t.Fatalf("same delivery after restart answered %d after %d downstream writes, want 200 and 2", result.Code, len(observer.events))
	}
}
