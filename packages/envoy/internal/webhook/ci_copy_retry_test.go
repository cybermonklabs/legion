package webhook

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	envoytestwait "github.com/sjawhar/envoy/testwait"
)

const copyRetryRawTopic = "notifications.github.scrubbed-login-2.Hello-World.ci.workflow_job.completed"
const copyRetryReceiptTopic = "notifications.github.scrubbed-login-2.Hello-World.ci.receipt"

type shortCICopyLifetime struct {
	*bus.Client
	receiptTTL time.Duration
}

func (p shortCICopyLifetime) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, ttl time.Duration, published func(string, bool, bool)) (uint64, error) {
	switch ttl {
	case 12 * time.Hour:
		ttl = time.Second
	case 24 * time.Hour:
		if p.receiptTTL > 0 {
			ttl = p.receiptTTL
		}
	}
	return p.Client.PublishStoredEachWithin(ctx, item, ttl, published)
}

func TestCICopyReceiptRefusalCanResumeAfterRawExpiry(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	user := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: []string{copyRetryReceiptTopic}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	server := testnats.StartGranted(t, user)
	rig := newCILaneRigOn(t, server.AdminURL, nil)
	setCICopyTTL(t, rig.js)
	client, err := bus.Connect([]string{server.URL()}, bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	handler := GitHubHandler("s", "@legion", "", shortCICopyLifetime{Client: client}, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true))
	body, delivery := recordedJob(t, "completed"), uuid.NewString()
	post := func() *httptest.ResponseRecorder { return serveSigned(handler, "workflow_job", delivery, body, "", "") }
	if result := post(); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("receipt refusal answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	got := rig.notificationMessages(t)
	if len(got) != 1 || got[0].Subject != copyRetryRawTopic || got[0].Header.Get("Nats-TTL") != "1s" {
		t.Fatalf("want one raw copy and no receipt, got %q", rig.notificationSubjects(t))
	}
	raw := got[0]
	testwait.Until(t, "raw copy to expire from its store timestamp", func() (error, bool) {
		_, err := rig.js.GetMsg(bus.Stream, raw.Sequence, testnats.MaxWait(t))
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			t.Fatal(err)
		}
		return err, errors.Is(err, nats.ErrMsgNotFound)
	})
	if age := time.Since(raw.Time); age < time.Second {
		t.Fatalf("raw copy expired at age %s; TTL should be measured from broker store time", age)
	}
	user.Grant.Publish.Deny = nil
	server.Regrant(t, user)
	for range 2 {
		if result := post(); result.Code != http.StatusOK {
			t.Fatalf("retry answered HTTP %d, want 200: %s", result.Code, result.Body.String())
		}
	}
	got = rig.notificationMessages(t)
	if len(got) != 1 || got[0].Subject != copyRetryReceiptTopic {
		t.Fatalf("want one late receipt and no fresh raw copy, got %q", rig.notificationSubjects(t))
	}
	receipt, err := contracts.DecodeGitHubCIReceipt(got[0].Subject, envelopeOf(t, got[0]))
	if err != nil || receipt.RawSequence != raw.Sequence || got[0].Time.Sub(raw.Time) < time.Second {
		t.Fatalf("late receipt %+v (%v) does not point to original raw sequence %d or preserve its age", receipt, err, raw.Sequence)
	}
}

func TestCICopyRequiresBothBrokerAcks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		stored        int
	}{
		{"raw ack lost", copyRetryRawTopic, 1},
		{"receipt ack lost", copyRetryReceiptTopic, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cutCICopyAck(t, row.subject, row.stored)
		})
	}
}

func cutCICopyAck(t *testing.T, subject string, storedBeforeRetry int) {
	t.Helper()
	_, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil, WithCICopies(true), WithCILane(nil, nil))
	setCICopyTTL(t, rig.js)
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.Connect([]string{hold.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	handler := GitHubHandler("s", "@legion", "", client, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	held := hold.Hold(subject)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveSigned(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.ServeHTTP(w, r.WithContext(ctx))
		}), "workflow_job", delivery, body, "", "")
	}()
	testwait.Receive(t, "the publish's broker reply to be held", held.Withheld())
	cancel()
	if result := testwait.Receive(t, "the canceled delivery to answer", answered); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("unacknowledged publish answered HTTP %d: %s", result.Code, result.Body.String())
	}
	stored := rig.notificationMessages(t)
	if len(stored) != storedBeforeRetry || stored[0].Subject != copyRetryRawTopic {
		t.Fatalf("without the acknowledgement want %d records, got %q", storedBeforeRetry, rig.notificationSubjects(t))
	}
	if result := rig.postFrom(t, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("new handler answered HTTP %d: %s", result.Code, result.Body.String())
	}
	stored = rig.notificationMessages(t)
	if len(stored) != 2 || stored[1].Subject != copyRetryReceiptTopic {
		t.Fatalf("after retry want original copy and one receipt, got %q", rig.notificationSubjects(t))
	}
}

func TestCICopyAndReceiptExpireAtTheirOwnBrokerBoundaries(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	setCICopyTTL(t, rig.js)
	handler := GitHubHandler("s", "@legion", "", shortCICopyLifetime{Client: rig.client, receiptTTL: 4 * time.Second}, &mockRecorder{},
		bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true))
	if result := serveSigned(handler, "workflow_job", uuid.NewString(), recordedJob(t, "completed"), "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	got := rig.notificationMessages(t)
	if len(got) != 2 || got[0].Subject != copyRetryRawTopic || got[1].Subject != copyRetryReceiptTopic {
		t.Fatalf("want one raw copy and one receipt, got %q", rig.notificationSubjects(t))
	}
	raw, receipt := got[0], got[1]
	if raw.Header.Get("Nats-TTL") != "1s" || receipt.Header.Get("Nats-TTL") != "4s" {
		t.Fatalf("scaled TTLs in the broker: raw=%q receipt=%q", raw.Header.Get("Nats-TTL"), receipt.Header.Get("Nats-TTL"))
	}
	expire := func(msg *nats.RawStreamMsg, ttl time.Duration) {
		t.Helper()
		envoytestwait.WithinPolling(t, ttl+2*time.Second, 10*time.Millisecond, msg.Subject+" to expire", func() bool {
			_, err := rig.js.GetMsg(bus.Stream, msg.Sequence, testnats.MaxWait(t))
			if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
				t.Fatal(err)
			}
			return errors.Is(err, nats.ErrMsgNotFound)
		})
		if age := time.Since(msg.Time); age < ttl {
			t.Errorf("%s expired after %s from its store timestamp, want at least %s", msg.Subject, age, ttl)
		}
	}
	expire(raw, time.Second)
	if still, err := rig.js.GetMsg(bus.Stream, receipt.Sequence, testnats.MaxWait(t)); err != nil || !still.Time.Equal(receipt.Time) {
		t.Fatalf("the original receipt must outlive the raw copy: %v", err)
	}
	expire(receipt, 4*time.Second)
}

func TestCICopyRetryAfterBrokerRestartKeepsOriginalReceipt(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newCILaneRigOn(t, url, nil)
	setCICopyTTL(t, rig.js)
	observer := &recordingObserver{err: errors.New("downstream store not ready")}
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	post := func(client *bus.Client) *httptest.ResponseRecorder {
		handler := GitHubHandler("s", "@legion", "", shortCICopyLifetime{Client: client}, &mockRecorder{},
			bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil), WithCICopies(true), WithMergeState(observer))
		return serveSigned(handler, "workflow_job", delivery, body, "", "")
	}
	if result := post(rig.client); result.Code != http.StatusServiceUnavailable || len(observer.events) != 1 {
		t.Fatalf("downstream failure answered %d after %d calls; want 503 after a publish", result.Code, len(observer.events))
	}
	original := rig.notificationMessages(t)
	if len(original) != 2 || original[0].Subject != copyRetryRawTopic || original[1].Subject != copyRetryReceiptTopic {
		t.Fatalf("want the original raw copy and receipt, got %q", rig.notificationSubjects(t))
	}
	raw, receipt := original[0], original[1]
	envoytestwait.WithinPolling(t, 5*time.Second, 10*time.Millisecond, "the raw copy to expire before restarting the broker", func() bool {
		_, err := rig.js.GetMsg(bus.Stream, raw.Sequence, testnats.MaxWait(t))
		return errors.Is(err, nats.ErrMsgNotFound)
	})
	server.Stop(t)
	server.Start(t)
	restarted := newCILaneRigOn(t, url, nil)
	if got := restarted.notificationMessages(t); len(got) != 1 || got[0].Sequence != receipt.Sequence {
		t.Fatalf("restart must recover only the original receipt, got %q", restarted.notificationSubjects(t))
	}
	observer.err = nil
	result := post(restarted.client)
	got := restarted.notificationMessages(t)
	if len(got) != 2 || got[1].Subject != copyRetryRawTopic || got[1].Sequence <= receipt.Sequence {
		t.Fatalf("the restarted broker must store a new raw copy and no new receipt, got %q", restarted.notificationSubjects(t))
	}
	kept := got[0]
	identity, err := contracts.DecodeGitHubCIReceipt(kept.Subject, envelopeOf(t, kept))
	if err != nil || identity.DeliveryGUID != delivery || identity.RawSequence != raw.Sequence ||
		kept.Sequence != receipt.Sequence || !kept.Time.Equal(receipt.Time) || !bytes.Equal(kept.Data, receipt.Data) {
		t.Fatalf("retry changed the original receipt: %+v, %v", identity, err)
	}
	if item := envelopeOf(t, got[1]); item.SourceEventID != identity.DeliveryGUID || item.Payload != string(body) {
		t.Fatalf("new raw copy did not identify the same delivery %s", identity.DeliveryGUID)
	}
	if result.Code != http.StatusOK || len(observer.events) != 2 {
		t.Fatalf("same delivery after restart answered %d after %d downstream writes, want 200 and 2", result.Code, len(observer.events))
	}
}
