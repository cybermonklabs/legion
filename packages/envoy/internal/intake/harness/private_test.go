//go:build intake_harness && unix

package harness

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestIntakePrivateNative proves the reachable store-isolation rows. Its separate
// condition record is not a private-project delivery pass: this head has a bucket
// name and a fault-point reader, but no listener reader or private GitHub subject.
// Once that surface exists, the condition fails closed. The delivery proof must
// then use two real sessions, admit R only to the token seeing P, and fail when
// the application publishes R on the public subject instead.
func TestIntakePrivateNative(t *testing.T) {
	// Not parallel: this starts a complete real-process, three-server stack.
	out := os.Getenv("RUN")
	if out == "" {
		out = t.TempDir()
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	verdict := NewVerdict("ip-v-private")
	evidence := &privateEvidence{Status: "INCOMPLETE", DeliveryStatus: "NOT_OBSERVED", DeliveryPass: nil}
	evidence.Controls = map[string]any{
		"overbroad_session_subscribe": map[string]any{
			"status":             "ACTIVE",
			"patch":              "packages/envoy/internal/intake/harness/controls/private-session-subscribe-deliveries.patch",
			"expected_failures":  []string{"subscribe-refused/session/deliveries", "subscribe-refused/host/deliveries"},
			"protected_read_key": "protected_read_succeeded",
		},
		"public_subject_delivery": map[string]any{
			"status":    "WAITING_FOR_SECOND_MERGE",
			"condition": "Head already publishes GitHub events on their public subject because private GitHub subjects and P/R listener authorization are absent at this head; no meaningless mutation is staged, and this control waits with the delivery part for whichever of this PR and cybermonklabs/legion#6138 merges second.",
		},
	}
	var stack *Stack
	// These run after the launcher's cleanup, even when a prerequisite fails.
	// Never export Stack.Dir: it also contains seeds, broker keys and tokens.
	t.Cleanup(func() { verdict.Write(t, filepath.Join(out, "verdict-private.json")) })
	t.Cleanup(func() { privateExport(t, out, stack, evidence) })

	const sessionID = "ses_private_refusals"
	sessionGrant, err := natsgrant.Session(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	stack = Start(t, Options{Dir: filepath.Join(out, "private-stack"), Dispatch: true, ExtraUsers: map[string]natsgrant.Permissions{
		"private-session": sessionGrant,
		"private-host":    natsgrant.Host("private-proof-host"),
		"private-daemon":  natsgrant.Daemon(),
	}})
	stack.RecordBinaries(t, verdict)
	for _, mark := range []struct{ bucket, key, id string }{
		{bus.WebhookRedeliveryBucket, "stopped", "dispatch-stopped-marker"},
		{bus.IntakeStateBucket, "handover.taken", "processor-handover-taken"},
	} {
		entry := stack.AwaitKey(t, mark.bucket, mark.key)
		verdict.Assert(t, mark.id, entry.Revision() > 0, map[string]any{"bucket": mark.bucket, "key": mark.key, "revision": entry.Revision()})
	}

	admin, js := stack.Provisioning(t)
	clients := []*privateClient{
		privateConnect(t, stack, "session", "private-session", bus.DeliverSubject(sessionID)),
		privateConnect(t, stack, "host", "private-host", ""),
		privateConnect(t, stack, "daemon", "private-daemon", ""),
	}
	carriers := privateCarriers()
	adminWatches := make(map[string]*privateWatch, len(carriers))
	for _, carrier := range carriers {
		adminWatches[carrier.id] = privateSubscribe(t, admin, carrier.subject)
		for _, client := range clients {
			client.watches[carrier.id] = privateSubscribe(t, client.nc, carrier.subject)
		}
	}
	privateFlush(t, admin)
	for _, client := range clients {
		privateFlush(t, client.nc)
	}

	module := testcheckout.In(t, "../../..")
	body, err := os.ReadFile(filepath.Join(module, "scripts/fixtures/github/recorded/issues-opened.json"))
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	var repoBody struct {
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &repoBody); err != nil || repoBody.Repository.FullName == "" {
		t.Fatal("recorded issues fixture names no repository")
	}
	// The existing held/state_table_test.go uses this ignored-field padding to
	// exercise the object-backed receipt without changing the mapped envelope.
	payload["intake_test_padding"] = strings.Repeat("x", delivery.InlineLimit+1024)
	body, err = json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	sender := "private-native-" + randomHex(t, 16)
	expected := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "issues", Delivery: sender, Body: payload}, "")
	if len(expected) != 1 {
		t.Fatalf("recorded issues fixture maps to %d envelopes, want one", len(expected))
	}
	publicWatch := privateSubscribe(t, clients[1].nc, expected[0].Topic)
	privateFlush(t, clients[1].nc)

	// This is the provisional encoding accepted by the head's only bucket
	// reader (the fault point), not an invented private-topic or token API.
	projects, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.PrivateProjectsBucket, Storage: nats.FileStorage, Replicas: 3})
	if err != nil {
		t.Fatal(err)
	}
	projectValue, err := json.Marshal(map[string]any{"repositories": []string{repoBody.Repository.FullName}})
	if err != nil {
		t.Fatal(err)
	}
	projectRevision, err := projects.Put("PRIV", projectValue)
	if err != nil {
		t.Fatal(err)
	}
	evidence.Project = map[string]any{"project": "PRIV", "repository": repoBody.Repository.FullName, "bucket": bus.PrivateProjectsBucket, "revision": projectRevision, "encoding": "provisional repositories array; not a listener visibility API"}

	// Keep the receiver's real bytes available throughout all read attempts.
	exit := stack.Processor().Stop(t)
	evidence.ProcessorBefore = stack.Processor().LogTail(1000)
	verdict.Assert(t, "processor-stopped-for-stored-read", exit == 0, map[string]int{"exit_code": exit})
	status := stack.SendGitHub(t, sender, "issues", body)
	verdict.Assert(t, "object-backed-github-accepted", status == 200, map[string]any{"http_status": status, "body_bytes": len(body), "body_sha256": hex.EncodeToString(sum[:]), "source_event_id": sender})
	if status != 200 {
		t.Fatal("receiver did not store the protected read fixture")
	}
	stored := privateStoredDelivery(t, js, sender)
	objectName := stored.Header.Get("Envoy-Intake-Object")
	if objectName == "" {
		t.Fatal("receiver's large receipt names no body object")
	}
	objects, err := js.ObjectStore(bus.IntakeBodiesBucket)
	if err != nil {
		t.Fatal(err)
	}
	readBody, err := objects.GetBytes(objectName)
	if err != nil {
		t.Fatal(err)
	}
	readSum := sha256.Sum256(readBody)
	meta := "$O." + bus.IntakeBodiesBucket + ".M." + base64.URLEncoding.EncodeToString([]byte(objectName))
	metaMsg, err := js.GetLastMsg("OBJ_"+bus.IntakeBodiesBucket, meta)
	if err != nil {
		t.Fatalf("provisioning read of body meta %s: %v", meta, err)
	}
	verdict.Assert(t, "provisioning-reads-real-stored-delivery-and-body", readSum == sum && len(readBody) == len(body) && metaMsg.Subject == meta, map[string]any{
		"delivery_subject": stored.Subject, "delivery_sequence": stored.Sequence, "delivery_bytes": len(stored.Data),
		"object": objectName, "meta_subject": metaMsg.Subject, "meta_sequence": metaMsg.Sequence,
		"body_bytes": len(readBody), "body_sha256": hex.EncodeToString(readSum[:]),
	})
	privateReadMatrix(t, js, clients, stored.Subject, meta, verdict, evidence)

	before, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	stack.Processor().Start(t)
	published, envelope := privateAwaitEnvelope(t, js, sender, before.State.LastSeq+1)
	verdict.Assert(t, "same-head-processor-publishes-receiver-receipt", envelope.Validate() == nil && envelope.Source == "github" && envelope.SourceEventID == sender && envelope.DedupeKey == expected[0].DedupeKey && envelope.Payload == expected[0].Payload, map[string]any{
		"sequence": published.Sequence, "subject": published.Subject, "topic": envelope.Topic, "source_event_id": envelope.SourceEventID,
		"dedupe_key": envelope.DedupeKey, "payload_matches": envelope.Payload == expected[0].Payload, "envelope_valid": envelope.Validate() == nil,
	})
	privateSubscribeVerdicts(t, clients, adminWatches, stored, verdict, evidence)
	testwait.Holds(waitBound(t, 5*time.Second), 20*time.Millisecond, func() bool { return publicWatch.countNow() > 0 })

	evidence.PrivateSources = privateSourceEvidence(t, module)
	baselineOnly := len(evidence.PrivateSources) == 2
	for _, source := range evidence.PrivateSources {
		baselineOnly = baselineOnly && (source.Path == "internal/bus/stream.go" || source.Path == "internal/intake/processor/fault.go")
	}
	evidence.DeliveryStatus = "WAITING_FOR_SECOND_MERGE"
	evidence.DeliveryCondition = "Private GitHub subjects and the session listener's P/R authorization surface are absent at this head. DELIVERY PART and public-subject negative control wait for whichever of this application PR and cybermonklabs/legion#6138 merges second. No authorized/unauthorized-session delivery pass was observed."
	evidence.Publication = map[string]any{"expected_public_subject": expected[0].Topic, "actual_subject": published.Subject, "actual_topic": envelope.Topic, "host_public_read": publicWatch.snapshot(), "source_event_id": sender}
	// A public publication alone does not excuse a faulty private implementation.
	// Both the runtime observation and the exact source boundary must hold.
	condition := baselineOnly && published.Subject == expected[0].Topic && envelope.Topic == expected[0].Topic
	verdict.Assert(t, "private-delivery-absence-condition-not-delivery-pass", condition, map[string]any{"status": evidence.DeliveryStatus, "delivery_pass": nil, "condition": evidence.DeliveryCondition, "private_bucket_sources": evidence.PrivateSources, "publication": evidence.Publication})
	if !condition {
		evidence.DeliveryStatus = "DELIVERY_PROOF_REQUIRED_AT_THIS_HEAD"
		t.Error("private delivery absence was not established; run the real two-token P/R delivery proof and its public-subject control, do not accept a conditional result")
	}
	if t.Failed() {
		evidence.Status = "FAILED"
	} else {
		evidence.Status = "REACHABLE_REFUSALS_PASSED_DELIVERY_CONDITIONAL"
	}
	fmt.Fprintln(os.Stdout, "ip-v-private: DELIVERY PART WAITING_FOR_SECOND_MERGE; see private-evidence/observations.json; no private delivery pass claimed")
}

func privateStoredDelivery(t *testing.T, js nats.JetStreamContext, sender string) *nats.RawStreamMsg {
	t.Helper()
	filter := bus.IntakeDeliverySubjects + ".github." + bus.SenderToken(sender) + ".>"
	var message *nats.RawStreamMsg
	var last error
	found := testwait.Holds(waitBound(t, time.Minute), 50*time.Millisecond, func() bool {
		info, err := js.StreamInfo(bus.IntakeDeliveriesStream, &nats.StreamInfoRequest{SubjectsFilter: filter})
		if err != nil {
			last = err
			return false
		}
		if len(info.State.Subjects) != 1 {
			return false
		}
		for subject := range info.State.Subjects {
			message, last = js.GetLastMsg(bus.IntakeDeliveriesStream, subject)
		}
		return last == nil && message != nil
	})
	if !found {
		t.Fatalf("receiver receipt was not readable through provisioning: %v", last)
	}
	return message
}

// privateAwaitEnvelope scans the stream from next for the envelope of sender's
// delivery. Its cursor passes a sequence only once that sequence was read or
// the stream answered that it holds no message there: any other failed read
// ends the poll at that sequence, the next poll reads it again, and a wait that
// ends on such a read fails with its error.
func privateAwaitEnvelope(t *testing.T, js nats.JetStreamContext, sender string, next uint64) (*nats.RawStreamMsg, contracts.Envelope) {
	t.Helper()
	var message *nats.RawStreamMsg
	var envelope contracts.Envelope
	var last error
	found := testwait.Holds(waitBound(t, 2*time.Minute), 100*time.Millisecond, func() bool {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			last = fmt.Errorf("read %s stream info: %w", bus.Stream, err)
			return false
		}
		last = nil
		next = max(next, info.State.FirstSeq)
		for ; next > 0 && next <= info.State.LastSeq; next++ {
			candidate, err := js.GetMsg(bus.Stream, next)
			if errors.Is(err, nats.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				last = fmt.Errorf("read %s seq %d: %w", bus.Stream, next, err)
				return false
			}
			var item contracts.Envelope
			if json.Unmarshal(candidate.Data, &item) == nil && item.SourceEventID == sender {
				message, envelope = candidate, item
				return true
			}
		}
		return false
	})
	if !found && last != nil {
		t.Fatalf("same-head processor did not publish the receiver receipt: %v", last)
	}
	if !found {
		t.Fatal("same-head processor did not publish the receiver receipt")
	}
	return message, envelope
}
