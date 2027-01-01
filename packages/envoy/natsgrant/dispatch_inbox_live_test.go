//go:build unix

package natsgrant_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// On a server that enforces natsgrant's grants, Dispatch's outbox connection takes its replies
// under DispatchOutboxInbox. While a window's fast batch waits for the stream's commit answer,
// which a proxy holds, a native session, a shared session and a host user each publish a flow
// acknowledgement and a whole-window commit answer on the subject the batch's answers come on, the
// native session's under its own id: the server refuses each by the grant, the batch is not
// covered while the real answer is held, and the stream holds the window's events once, in order.
// The control is a session whose grant also holds Dispatch's reply prefix (<prefix>.>): its same
// forged commit is taken, and that window reads covered while its real answer is still held. The
// same connection's role forward to the session is answered by the stream's acknowledgement of the
// stored copy, which is the whole of a forward's answer. The kept-lane, stream and bucket reads are
// answered on that connection too, under Dispatch's grant. A connection whose inbox stays under
// _INBOX. fails at the first window: the native session's forged commit is taken.
func TestNoSessionAnswersForTheStreamOnDispatchsOutboxInbox(t *testing.T) {
	t.Parallel()
	dispatchSeed, dispatchKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	sharedSeed, sharedKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	controlSeed, controlKey := testnats.User(t)
	session, err := natsgrant.Session("s1")
	require.NoError(t, err)
	control, err := natsgrant.Session("s2")
	require.NoError(t, err)
	control.Publish = append(control.Publish, natsgrant.ReplyRoot+".dispatch."+bus.ListenerSpelling("outbox-inbox")+".>")
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.FamilyDeny(natsgrant.Dispatch("outbox-inbox", storeWords), natsgrant.FamilyGrantDispatch))},
		testnats.GrantedUser{Public: sessionKey, Grant: streamNamesServerGrant(session)},
		testnats.GrantedUser{Public: sharedKey, Grant: streamNamesServerGrant(natsgrant.SessionPattern())},
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.FamilyDeny(natsgrant.Host("outbox-inbox-host"), natsgrant.FamilyGrantHost))},
		testnats.GrantedUser{Public: controlKey, Grant: streamNamesServerGrant(control)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = adminJS.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	bustest.SetStreamAllowsBatches(t, admin, true)
	window, err := admin.SubscribeSync(contracts.LegacyDispatchIssueSubject("T-1", ">"))
	require.NoError(t, err)
	require.NoError(t, admin.Flush())

	proxy := testnats.StartProxy(t, server.URL())
	acknowledgements := clocktest.New(time.Now())
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithName("dispatch-outbox"),
		bus.WithInboxPrefix(natsgrant.DispatchOutboxInbox("outbox-inbox")), bus.WithPublishAcknowledgementClock(acknowledgements),
		bus.WithEnvironment(func(key string) (string, bool) {
			if key == bus.NkeySeedEnvVar {
				return dispatchSeed, true
			}
			return "", false
		}))
	require.NoError(t, err)
	t.Cleanup(client.Close)

	items := make([]bus.BatchItem, 20)
	for i := range items {
		id := fmt.Sprintf("outbox-inbox-%02d", i)
		item := contracts.Envelope{
			EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id,
			Topic: contracts.LegacyDispatchIssueSubject("T-1", "comment.created"), Payload: `{"marker":"` + id + `"}`,
		}
		items[i] = bus.BatchItem{Subject: item.Topic, Item: item, MsgID: bus.StoredMsgID(item)}
	}
	held := proxy.WithholdPublishAck(bus.Stream, uint64(len(items)))
	defer held.Drop()
	answer := client.WindowUntil(nil).PublishBatchAsync(t.Context(), items).Outcome
	testwait.Receive(t, "the stream's commit answer held at the proxy", held.Held())
	pings := proxy.Withhold("", "")
	defer pings.Drop()
	first, err := window.NextMsgWithContext(testnats.Context(t))
	require.NoError(t, err)
	tokens := strings.Split(first.Reply, ".")
	require.Greater(t, len(tokens), 5, "the batch's first message carries no batch reply subject: %q", first.Reply)
	inbox := strings.Join(tokens[:len(tokens)-5], ".")

	type forged struct{ role, subject string }
	var refusals []forged
	errs := map[string]<-chan error{}
	for _, forger := range []struct{ role, seed, prefix string }{
		{"native session s1", sessionSeed, inbox + ".s1"},
		{"shared session", sharedSeed, inbox},
		{"host user", hostSeed, inbox},
	} {
		conn, refused := streamNamesConnection(t, server.URL(), forger.seed, forger.role)
		errs[forger.role] = refused
		for _, reply := range []struct{ token, body string }{
			{"ack", `{"type":"ack","seq":1000,"msgs":1}`},
			{"commit", fmt.Sprintf(`{"stream":%q,"seq":9999,"batch":"forged","count":20}`, bus.Stream)},
		} {
			subject := forger.prefix + "." + reply.token
			require.NoError(t, conn.Publish(subject, []byte(reply.body)), "%s: publish %s", forger.role, subject)
			refusals = append(refusals, forged{forger.role, subject})
		}
		require.NoError(t, conn.Flush(), "%s: flush", forger.role)
	}

	for _, f := range refusals {
		for {
			err := testwait.UntilBeforeAnswer(t, f.role+"'s refusal of "+f.subject, "the window's batch", answer, func() (error, bool) {
				select {
				case err := <-errs[f.role]:
					return err, true
				default:
					return nil, false
				}
			})
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+f.subject+`"`) {
				break
			}
			t.Logf("%s: another asynchronous error: %v", f.role, err)
		}
	}
	waits := acknowledgements.AwaitArmed(t, "the window's wait for its commit's answer", 1)
	acknowledgements.Set(waits[len(waits)-1])
	outcome := testwait.Receive(t, "the window's outcome", answer)
	info, err := adminJS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	if uint64(outcome.Stored) > info.State.Msgs || outcome.Err == nil {
		t.Fatalf("the window's outcome %+v came while the stream's commit answer was held: a forged answer on %s reached the fast publisher",
			outcome, inbox)
	}

	held.Drop()
	pings.Drop()
	testwait.Until(t, "the window's commit stored", func() (uint64, bool) {
		info, err := adminJS.StreamInfo(bus.Stream)
		return info.State.Msgs, err == nil && info.State.Msgs >= uint64(len(items))
	})
	info, err = adminJS.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.Equal(t, uint64(len(items)), info.State.Msgs, "the stream holds the window's events once")
	for i, item := range items {
		msg, err := adminJS.GetMsg(bus.Stream, info.State.FirstSeq+uint64(i))
		require.NoError(t, err)
		require.Equal(t, item.MsgID, msg.Header.Get(natsgo.MsgIdHdr), "message %d of the stream", i)
	}

	t.Run("control: a session grant holding Dispatch's reply prefix has the same forged commit taken", func(t *testing.T) {
		controlWindow, err := admin.SubscribeSync(contracts.LegacyDispatchIssueSubject("T-2", ">"))
		require.NoError(t, err)
		require.NoError(t, admin.Flush())
		controlItems := make([]bus.BatchItem, len(items))
		for i := range controlItems {
			id := fmt.Sprintf("outbox-control-%02d", i)
			item := contracts.Envelope{
				EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id,
				Topic: contracts.LegacyDispatchIssueSubject("T-2", "comment.created"), Payload: `{"marker":"` + id + `"}`,
			}
			controlItems[i] = bus.BatchItem{Subject: item.Topic, Item: item, MsgID: bus.StoredMsgID(item)}
		}
		controlHeld := proxy.WithholdPublishAck(bus.Stream, info.State.LastSeq+uint64(len(controlItems)))
		defer controlHeld.Drop()
		controlAnswer := client.WindowUntil(nil).PublishBatchAsync(t.Context(), controlItems).Outcome
		testwait.Receive(t, "the control window's commit answer held at the proxy", controlHeld.Held())
		controlPings := proxy.Withhold("", "")
		defer controlPings.Drop()
		first, err := controlWindow.NextMsgWithContext(testnats.Context(t))
		require.NoError(t, err)
		tokens := strings.Split(first.Reply, ".")
		controlInbox := strings.Join(tokens[:len(tokens)-5], ".")
		conn, _ := streamNamesConnection(t, server.URL(), controlSeed, "control session s2")
		body := fmt.Sprintf(`{"stream":%q,"seq":9999,"batch":"forged","count":%d}`, bus.Stream, len(controlItems))
		require.NoError(t, conn.Publish(controlInbox+".s2.commit", []byte(body)))
		require.NoError(t, conn.Flush())
		taken := testwait.Receive(t, "the control window's outcome", controlAnswer)
		if taken.Err != nil || controlHeld.Count() == 0 {
			t.Fatalf("control window outcome %+v with %d held answers, want the forged commit taken while the real answer is held", taken, controlHeld.Count())
		}
	})

	t.Run("the outbox's role forward and reads are answered on its connection", func(t *testing.T) {
		agent := contracts.LegacyAgentSubject("s1")
		forward := contracts.Envelope{EventID: "outbox-inbox-forward", DedupeKey: "outbox-inbox-forward", Source: "dispatch",
			SourceEventID: "outbox-inbox-forward", Topic: contracts.RoleTopicPrefix + "reviewer", Payload: `{}`}
		id := bus.ForwardMsgID(forward.DedupeKey, agent)
		require.NoError(t, testwait.Receive(t, "the role forward's answer",
			client.WindowUntil(nil).Request(agent, forward, bus.RequestOptions{MsgID: id, Timeout: 5 * time.Second})))
		stored, err := adminJS.GetLastMsg(bus.Stream, agent)
		require.NoError(t, err)
		require.Equal(t, id, stored.Header.Get(natsgo.MsgIdHdr))

		ctx := testnats.Context(t)
		lane := bus.KeptRoleSubject("reviewer")
		var kept []uint64
		for _, subject := range []string{bus.KeptRoleSubject("merger"), lane, lane} {
			ack, err := adminJS.Publish(subject, []byte(`{}`))
			require.NoError(t, err)
			kept = append(kept, ack.Sequence)
		}
		next, _, err := client.NextKeptMessage(ctx, lane, kept[0]-1, bus.KeptSearch{})
		require.NoError(t, err, "the kept-lane read past another lane's copy")
		require.Equal(t, kept[1], next.Sequence)
		_, err = client.ReadKeptRoleCursor(ctx, "reviewer")
		require.NoError(t, err, "the kept-lane cursor read")
		if _, err := client.StreamID(ctx); err != nil && !errors.Is(err, bus.ErrNoStreamID) {
			t.Fatalf("the stream identity read: %v", err)
		}
		roles, err := adminJS.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.MemoryStorage})
		require.NoError(t, err)
		_, err = roles.Put("reviewer", []byte("s1"))
		require.NoError(t, err)
		kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), bus.RoleClaimBucket)
		require.NoError(t, err, "the role holder's bucket open")
		claim, err := kv.Get("reviewer")
		require.NoError(t, err, "the role holder's read")
		require.Equal(t, "s1", string(claim.Value()))
	})
}
