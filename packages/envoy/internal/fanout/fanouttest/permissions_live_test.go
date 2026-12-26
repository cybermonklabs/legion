//go:build natslive

package fanouttest_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Fan-out's storage user holds only its grant. On a rig whose stores Stores and ContextHeads
// made, the server refuses the user's publish into the agent-input family, into a role's mailbox,
// on the sender-notice lane, notifications.envoy.kept.session.<project>.<sid>,
// notifications.envoy.control.catchup.witness, and on a subject under fan-out's own part of
// ENVOY_CONTROL other than its control fence and its pass subject, which its grant names each
// literally, while its account's import of that part is lane-wide; on a context's head subject in
// ENVOY_NOTIFICATIONS, on a context's authority part in envoy_context_records and on a key deeper
// than a head key there, h.<sid>.<ctx>.x; a delete of a message of ENVOY_NOTIFICATIONS; and its
// reads of envoy_transfers, a subscription to the bucket's keys and a direct get of one. The server
// admits the user's subscription to the move-back endpoint, listenerwire.MoveBackSubject, in its
// queue group, listenerwire.MoveBackQueue, and its publish of an answer under _R_., where
// nats-server sends the reply of a request that crossed an account's import.
// JetStream stores the user's put of a head key, h.<sid>.<ctx>, and of the sync key, h.sync, in
// envoy_context_records, a project's wake on the project's public lane and on its private one,
// and its body-free readiness report on bus.LegionWakeTopic, each crossing from fan-out's serving
// account into the Notifications account. The proxy recorded every publish,
// in the order the connection sent them.
func TestTheFanoutUserIsRefusedOutsideItsPermissions(t *testing.T) {
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	fanouttest.ContextHeads(t, ops)
	conn, proxy := rig.ConnectFanout(t, 1)

	const sid = "ses_fanout_grant"
	agentInput, err := native.AgentInputSubject("infra", sid, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	roleMailbox, err := native.RoleMailboxSubject("INFRA", "implementer")
	if err != nil {
		t.Fatalf("the role mailbox subject: %v", err)
	}
	transferKey, err := native.TransferKeySubject(sid)
	if err != nil {
		t.Fatalf("the transfer key subject: %v", err)
	}
	ctx, err := native.ContextID(sid, native.ProjectScopePerson, false, []string{"INFRA"})
	if err != nil {
		t.Fatalf("the context id: %v", err)
	}
	headSubject, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the context's head subject: %v", err)
	}
	authorityKey, err := native.ContextAuthorityKeySubject(sid, ctx, 0)
	if err != nil {
		t.Fatalf("the authority part's key subject: %v", err)
	}
	headKey, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatalf("the head key subject: %v", err)
	}
	var sent []string
	for _, subject := range []string{
		agentInput,
		roleMailbox,
		bus.KeptTopicPrefix + "session.INFRA." + sid,
		"notifications.envoy.control.catchup.witness",
		topology.ControlFanoutPrefix + "other",
		"$JS.API.DIRECT.GET.KV_" + native.TransfersBucket + "." + transferKey,
		headSubject,
		authorityKey,
		headKey + ".x",
		"$JS.API.STREAM.MSG.DELETE." + bus.Stream,
	} {
		requirePublishRefused(t, conn, subject)
		sent = append(sent, subject)
	}
	requireSubscriptionRefused(t, conn, "$KV."+native.TransfersBucket+".>")
	if _, err := conn.QueueSubscribeSync(listenerwire.MoveBackSubject, listenerwire.MoveBackQueue); err != nil {
		t.Fatalf("send the subscription to %s in %s: %v", listenerwire.MoveBackSubject, listenerwire.MoveBackQueue, err)
	}
	requireAdmitted(t, conn, "Subscription to", listenerwire.MoveBackSubject)
	const answer = "_R_.moveback.answer"
	if err := conn.Publish(answer, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", answer, err)
	}
	requireAdmitted(t, conn, "Publish to", answer)
	sent = append(sent, answer)

	public, err := listenerwire.ProjectWakeSubject("INFRA", false)
	if err != nil {
		t.Fatalf("the public wake lane: %v", err)
	}
	private, err := listenerwire.ProjectWakeSubject("INFRA", true)
	if err != nil {
		t.Fatalf("the private wake lane: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the storage user's JetStream: %v", err)
	}
	now := time.Now().UnixMilli()
	for _, key := range []string{headKey, native.ContextSyncKeySubject} {
		ack, err := js.Publish(key, []byte("{}"), natsgo.Context(testnats.Context(t)))
		if err != nil || ack.Stream != "KV_"+native.ContextRecordsBucket {
			t.Fatalf("put %s as fan-out's storage user: %+v, %v; want it stored in KV_%s", key, ack, err, native.ContextRecordsBucket)
		}
		sent = append(sent, key)
	}
	for _, wake := range []struct {
		subject string
		report  listenerwire.WakeReport
	}{
		{public, listenerwire.WakeReport{Kind: listenerwire.WakeKindAgentMessage, Session: sid, At: now, Service: "envoy-fanout"}},
		{private, listenerwire.WakeReport{Kind: listenerwire.WakeKindAgentMessage, Session: sid, At: now, Service: "envoy-fanout"}},
		{bus.LegionWakeTopic, listenerwire.WakeReport{Kind: listenerwire.WakeKindFanoutReady, At: now, Service: "envoy-fanout"}},
	} {
		body, err := json.Marshal(wake.report)
		if err != nil {
			t.Fatalf("encode the wake report: %v", err)
		}
		publish, cancel := context.WithTimeout(testnats.Context(t), 2*time.Second)
		ack, err := js.Publish(wake.subject, body, natsgo.MsgId(wake.subject), natsgo.Context(publish))
		cancel()
		if err != nil || ack.Stream != bus.Stream {
			t.Fatalf("store a wake on %s as fan-out's storage user: %+v, %v; want it stored in %s", wake.subject, ack, err, bus.Stream)
		}
		sent = append(sent, wake.subject)
	}

	if recorded := proxy.TakeSubjects(t); !inOrder(sent, recorded) {
		t.Fatalf("the proxy recorded %q, want every publish the storage user sent, in order: %q", recorded, sent)
	}
}

// requirePublishRefused publishes on subject as conn and fails the test unless the server refused
// the publish with its permissions violation (requireRefusal).
func requirePublishRefused(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", subject, err)
	}
	requireRefusal(t, conn, "Publish to", subject)
}

// requireSubscriptionRefused subscribes to subject as conn and fails the test unless the server
// refused the subscription with its permissions violation (requireRefusal).
func requireSubscriptionRefused(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if _, err := conn.SubscribeSync(subject); err != nil {
		t.Fatalf("send the subscription to %s: %v", subject, err)
	}
	requireRefusal(t, conn, "Subscription to", subject)
}

// requireRefusal flushes conn and fails the test unless the connection's last error is the
// server's permissions violation for kind ("Publish to" or "Subscription to") subject. The server
// reads a connection's operations in order and sends its refusal of one before its answer to the
// flush after it, and nats.go records the refusal as the connection's last error as it reads it,
// so a refusal is there once the flush returns, and an operation the server took leaves an earlier
// refusal there, which names another subject, or none at all.
func requireRefusal(t *testing.T, conn *natsgo.Conn, kind, subject string) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the %s %s: %v", kind, subject, err)
	}
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), kind+` "`+subject+`"`) {
		t.Fatalf("after the %s %s the connection's last error is %v, want the server's permissions violation for it", kind, subject, err)
	}
}

func requireAdmitted(t *testing.T, conn *natsgo.Conn, kind, subject string) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush after the %s %s: %v", kind, subject, err)
	}
	if err := conn.LastError(); err != nil && strings.Contains(err.Error(), kind+` "`+subject+`"`) {
		t.Fatalf("the server refused the %s %s: %v", kind, subject, err)
	}
}

// inOrder reports whether every subject of want is in got, in want's order: a publish nats.go
// sends again after no responder answered it is recorded again beside itself.
func inOrder(want, got []string) bool {
	for _, subject := range got {
		if len(want) > 0 && subject == want[0] {
			want = want[1:]
		}
	}
	return len(want) == 0
}
