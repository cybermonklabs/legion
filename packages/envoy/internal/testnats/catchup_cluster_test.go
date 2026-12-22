//go:build natslive

package testnats

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// catchupTestThreshold is the response threshold the rows below give their cluster: one no
// default of nats-server's or of the catch-up service's is, so a member that reports it took it
// from the cluster's configuration.
const catchupTestThreshold = 47 * time.Second

// A session user's request on its own tail subject crosses the session account's import into the
// store account, where a responder the answering user runs on another member receives it on the
// request's own subject with a reply subject nats-server mapped under _R_., and the answer comes
// back to the session. A daemon's trusted read reaches the same responder directly, and the
// answer comes back on the daemon's own reply prefix. Every member holds each session export with
// the response threshold the cluster was given, and keeps its store on a memory filesystem under
// /dev/shm.
func TestACatchupClusterCarriesASessionsRequestThroughItsImportToTheAnsweringUser(t *testing.T) {
	sid, ctx := catchupSession(t, "ses_catchup_request")
	const token = "infra"
	cluster := StartCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold: catchupTestThreshold,
		DaemonTokens:      []string{token},
		SessionIDs:        []string{sid},
	})
	for i, server := range cluster.Servers {
		if rel, err := filepath.Rel(memoryRoot, server.StoreDir()); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			t.Fatalf("member %s keeps its store at %s, outside %s (%v)", cluster.Name(i), server.StoreDir(), memoryRoot, err)
		}
		if err := memoryFilesystem(server.StoreDir()); err != nil {
			t.Fatalf("member %s keeps its store at %s, which %v", cluster.Name(i), server.StoreDir(), err)
		}
		store, err := server.natsServer().LookupAccount(CatchupStoreAccount)
		if err != nil {
			t.Fatalf("member %s has no store account: %v", cluster.Name(i), err)
		}
		for _, export := range listenerwire.CatchupSessionExports {
			if threshold, err := store.ServiceExportResponseThreshold(export.Subject); err != nil || threshold != catchupTestThreshold {
				t.Fatalf("member %s holds the export %s with response threshold %v (%v), want the cluster's %v", cluster.Name(i), export.Subject, threshold, err, catchupTestThreshold)
			}
		}
	}

	type request struct{ subject, reply string }
	received := make(chan request, 4)
	answerer := cluster.Connect(t, 0, cluster.Answerer)
	respond := func(msg *natsgo.Msg) {
		received <- request{subject: msg.Subject, reply: msg.Reply}
		if err := msg.Respond(append([]byte("answer to "), msg.Data...)); err != nil {
			t.Errorf("answer %s: %v", msg.Subject, err)
		}
	}
	tail, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), sid, ctx)
	if err != nil {
		t.Fatalf("the session's tail subject: %v", err)
	}
	read, err := native.DaemonReadSubject(token)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	for _, subject := range append(catchupExportSubjects(), read) {
		if _, err := answerer.Subscribe(subject, respond); err != nil {
			t.Fatalf("subscribe the answering user to %s: %v", subject, err)
		}
	}
	if err := answerer.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the answering user's subscriptions: %v", err)
	}
	cluster.AwaitAccountInterest(t, CatchupStoreAccount, tail)
	cluster.AwaitAccountInterest(t, CatchupStoreAccount, read)

	session := cluster.Connect(t, 1, cluster.Session(t, sid, ctx))
	answer, err := session.RequestWithContext(Context(t), tail, []byte("tail"))
	if err != nil {
		t.Fatalf("the session's request on %s through the import: %v", tail, err)
	}
	if string(answer.Data) != "answer to tail" {
		t.Fatalf("the session's request on %s was answered %q, want the answering user's answer", tail, answer.Data)
	}
	got := receive(t, boundOf(t), "the session's request at the answering user", received)
	if got.subject != tail || !strings.HasPrefix(got.reply, "_R_.") {
		t.Fatalf("the answering user received the session's request on %s with reply %s, want it on %s with a reply nats-server mapped under _R_.", got.subject, got.reply, tail)
	}

	daemon := cluster.Connect(t, 1, cluster.Daemon(t, token))
	answer, err = daemon.RequestWithContext(Context(t), read, []byte("read"))
	if err != nil {
		t.Fatalf("the daemon's trusted read on %s: %v", read, err)
	}
	if string(answer.Data) != "answer to read" {
		t.Fatalf("the daemon's trusted read was answered %q, want the answering user's answer", answer.Data)
	}
	prefix, err := native.DaemonReplyPrefix(token)
	if err != nil {
		t.Fatalf("the daemon's reply prefix: %v", err)
	}
	if got := receive(t, boundOf(t), "the daemon's trusted read at the answering user", received); got.subject != read || !strings.HasPrefix(got.reply, prefix+".") {
		t.Fatalf("the answering user received the daemon's read on %s with reply %s, want it on %s with a reply under %s", got.subject, got.reply, read, prefix)
	}
}

// A session user publishes its own requests and subscribes to its own live subject and reply
// prefix, which the server takes without a refusal, and a store-side publish on its live subject
// crosses the stream import to it. Its publish on its own direct subject crosses the send import,
// and ENVOY_NOTIFICATIONS stores it with the Nats-Msg-Id the session chose. The server refuses each
// of its publishes on another session's request subject, on JetStream's API and on another subject
// of each stream ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES, ENVOY_CATCHUP_REQUESTS and ENVOY_CI_REVISIONS
// stores, its own context's among them, and its subscription to another session's live subject.
func TestACatchupClusterHoldsEachSessionToItsOwnSubjects(t *testing.T) {
	sid, ctx := catchupSession(t, "ses_catchup_own")
	other, otherCtx := catchupSession(t, "ses_catchup_other")
	cluster := StartCatchupCluster(t, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold, SessionIDs: []string{sid, other}})
	session := cluster.Connect(t, 1, cluster.Session(t, sid, ctx))

	own, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCatchup), sid, ctx)
	if err != nil {
		t.Fatalf("the session's catch-up subject: %v", err)
	}
	live, err := native.SessionLiveSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session's live subject: %v", err)
	}
	inbox, err := native.SessionReplyPrefix(sid, ctx)
	if err != nil {
		t.Fatalf("the session's reply prefix: %v", err)
	}
	frames := make(chan *natsgo.Msg, 4)
	if _, err := session.ChanSubscribe(live, frames); err != nil {
		t.Fatalf("subscribe the session to its live subject: %v", err)
	}
	if _, err := session.SubscribeSync(inbox + ".own"); err != nil {
		t.Fatalf("subscribe the session to its reply prefix: %v", err)
	}
	if err := session.Publish(own, []byte("{}")); err != nil {
		t.Fatalf("publish the session's own request: %v", err)
	}
	if err := session.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the session's own subjects: %v", err)
	}
	// The server reads a connection's operations in order and sends its refusal of one before its
	// answer to a later flush, so nats.go holds any refusal as the connection's last error by now.
	if err := session.LastError(); err != nil {
		t.Fatalf("the server refused the session's own subjects: %v", err)
	}

	cluster.AwaitAccountInterest(t, CatchupStoreAccount, live)
	storage := cluster.Connect(t, 0, cluster.Storage)
	if err := storage.Publish(live, []byte("frame")); err != nil {
		t.Fatalf("publish on the session's live subject as the storage user: %v", err)
	}
	if err := storage.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the storage user's publish: %v", err)
	}
	if frame := receive(t, boundOf(t), "the store-side publish on the session's live subject", frames); frame.Subject != live || string(frame.Data) != "frame" {
		t.Fatalf("the session received %s %q on its live subject, want the store-side publish on %s", frame.Subject, frame.Data, live)
	}

	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	stream, err := admin.AddStream(&natsgo.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"},
		Storage: natsgo.MemoryStorage, Replicas: 3,
	}, natsgo.Context(Context(t)))
	if err != nil {
		t.Fatalf("create the notification store: %v", err)
	}
	cluster.AwaitStreamApplied(t, CatchupStoreAccount, stream.Config.Name)
	js, err := session.JetStream()
	if err != nil {
		t.Fatalf("open the session's publisher: %v", err)
	}
	direct := contracts.AgentSubject(contracts.NoProject, sid)
	const msgID = "session-chosen-id"
	ack, err := js.Publish(direct, []byte("session notification"), natsgo.MsgId(msgID), natsgo.Context(Context(t)))
	if err != nil {
		t.Fatalf("store on the session's direct subject through its import: %v", err)
	}
	if ack.Stream != stream.Config.Name || ack.Duplicate {
		t.Fatalf("the session's publish answered %+v, want a fresh store in %s", ack, stream.Config.Name)
	}
	stored, err := admin.GetMsg(stream.Config.Name, ack.Sequence, natsgo.Context(Context(t)))
	if err != nil {
		t.Fatalf("read the session's stored publication: %v", err)
	}
	if stored.Subject != direct || string(stored.Data) != "session notification" || stored.Header.Get("Nats-Msg-Id") != msgID {
		t.Fatalf("the imported publication stored %+v, want %s with its body and chosen id", stored, direct)
	}

	othersRequest, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), other, otherCtx)
	if err != nil {
		t.Fatalf("the other session's tail subject: %v", err)
	}
	mailbox, err := native.SessionMailboxSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session's mailbox subject: %v", err)
	}
	record, err := native.ContextSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session's context record subject: %v", err)
	}
	for _, subject := range []string{
		othersRequest,
		"$JS.API.INFO",
		"$JS.API.STREAM.CREATE." + topology.CatchupRequestsStream,
		record,
		contracts.AgentSubject(contracts.NoProject, other),
		mailbox,
		topology.CatchupRequestsSubjectPrefix + sid + "." + ctx,
		topology.CIRevisionsSubjectPrefix + "x",
	} {
		requireCatchupPublishRefused(t, session, subject)
	}

	othersLive, err := native.SessionLiveSubject(other, otherCtx)
	if err != nil {
		t.Fatalf("the other session's live subject: %v", err)
	}
	requireCatchupSubscriptionRefused(t, session, othersLive)
}

// The answering user publishes answers only: the server refuses its publish on a session's live
// subject, which only the storage user's frames take. No store-account user but the operator may
// subscribe to the reply subjects of imported requests or to everything: the server refuses each
// such subscription of the answering, storage, writer, daemon and Dispatch users, and takes the
// operator's.
// The storage user's grant holds the queue's path: with ENVOY_CATCHUP_REQUESTS and its durable
// made from their declaration, it stores a request on its context's queue subject, pulls it
// through the durable and acknowledges it, with no refusal.
func TestACatchupClusterHoldsEachStoreUserToItsGrant(t *testing.T) {
	sid, ctx := catchupSession(t, "ses_catchup_store")
	const token, identity = "infra", "dispatch%2Eexample%2Einternal"
	cluster := StartCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold:  catchupTestThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{identity},
	})
	live, err := native.SessionLiveSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session's live subject: %v", err)
	}
	requireCatchupPublishRefused(t, cluster.Connect(t, 0, cluster.Answerer), live)

	for _, user := range []struct {
		name string
		user CatchupUser
	}{
		{"answering", cluster.Answerer},
		{"storage", cluster.Storage},
		{"writer", cluster.Writer},
		{"daemon", cluster.Daemon(t, token)},
		{"dispatch", cluster.Dispatch(t, identity)},
	} {
		t.Run(user.name, func(t *testing.T) {
			conn := cluster.Connect(t, 0, user.user)
			for _, subject := range []string{catchupImportReplies, ">"} {
				requireCatchupSubscriptionRefused(t, conn, subject)
			}
		})
	}

	operator := cluster.Connect(t, 0, cluster.Operator)
	for _, subject := range []string{catchupImportReplies, ">"} {
		if _, err := operator.SubscribeSync(subject); err != nil {
			t.Fatalf("send the operator's subscription to %s: %v", subject, err)
		}
	}
	if err := operator.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the operator's subscriptions: %v", err)
	}
	if err := operator.LastError(); err != nil {
		t.Fatalf("the server refused the operator's subscriptions: %v", err)
	}

	requests := topology.CatchupRequestsFixedSettings(2)
	stream := requests.Config()
	durable := requests.Consumers[0].Config
	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if _, err := admin.AddStream(&stream, natsgo.Context(Context(t))); err != nil {
		t.Fatalf("make %s from its declaration: %v", stream.Name, err)
	}
	cluster.AwaitStreamApplied(t, CatchupStoreAccount, stream.Name)
	if _, err := admin.AddConsumer(stream.Name, &durable, natsgo.Context(Context(t))); err != nil {
		t.Fatalf("make the durable %s from its declaration: %v", durable.Durable, err)
	}
	storage := cluster.Connect(t, 1, cluster.Storage)
	js, err := storage.JetStream()
	if err != nil {
		t.Fatalf("open the storage user's JetStream: %v", err)
	}
	queued := topology.CatchupRequestsSubjectPrefix + sid + "." + ctx
	if _, err := js.Publish(queued, []byte("request"), natsgo.MsgId(sid+"."+ctx+".request"), natsgo.Context(Context(t))); err != nil {
		t.Fatalf("store a request on %s as the storage user: %v", queued, err)
	}
	pull, err := js.PullSubscribe(durable.FilterSubject, durable.Durable, natsgo.Bind(stream.Name, durable.Durable))
	if err != nil {
		t.Fatalf("bind the storage user to the durable %s: %v", durable.Durable, err)
	}
	msgs, err := pull.Fetch(1, natsgo.Context(Context(t)))
	if err != nil || len(msgs) != 1 || msgs[0].Subject != queued || string(msgs[0].Data) != "request" {
		t.Fatalf("the storage user pulled %v (%v) from the durable, want the request on %s", msgs, err, queued)
	}
	if err := msgs[0].AckSync(natsgo.Context(Context(t))); err != nil {
		t.Fatalf("acknowledge the request as the storage user: %v", err)
	}
	if err := storage.LastError(); err != nil {
		t.Fatalf("the server refused the storage user's queue path: %v", err)
	}
}

// The Dispatch user of a dotted machine id publishes its own removal endpoint, and its request
// reaches the answering user with a reply under its own reply prefix, where the answer comes back
// to it. The server refuses its publish on another identity's endpoint and its subscription to
// another identity's reply prefix and to every direct caller's (_INBOX_envoy.>). The operator keeps
// its publish on every subject but a session's requests: the server takes its publish on
// Dispatch's endpoint, the replay, a daemon's read, JetStream's API and a direct subject, and
// refuses each of its publishes under the session export.
func TestACatchupClusterHoldsTheDispatchUserAndTheOperatorToTheirGrants(t *testing.T) {
	// Two dotted machine ids as bus.ListenerSpelling spells them, which testnats cannot import.
	const own, other = "dispatch%2Eexample%2Einternal", "dispatch-b%2Eexample%2Einternal"
	sid, ctx := catchupSession(t, "ses_catchup_dispatch")
	const token = "infra"
	cluster := StartCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold:  catchupTestThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{own, other},
	})
	endpoint, err := listenerwire.CatchupDispatchUnfollowSubject(own)
	if err != nil {
		t.Fatalf("Dispatch's endpoint: %v", err)
	}
	othersEndpoint, err := listenerwire.CatchupDispatchUnfollowSubject(other)
	if err != nil {
		t.Fatalf("the other identity's endpoint: %v", err)
	}
	prefix, err := listenerwire.CatchupDispatchReplyPrefix(own)
	if err != nil {
		t.Fatalf("Dispatch's reply prefix: %v", err)
	}
	othersPrefix, err := listenerwire.CatchupDispatchReplyPrefix(other)
	if err != nil {
		t.Fatalf("the other identity's reply prefix: %v", err)
	}
	dispatch := cluster.Dispatch(t, own)
	if dispatch.InboxPrefix != prefix {
		t.Fatalf("Dispatch's user takes the inbox prefix %q, want its reply prefix %q", dispatch.InboxPrefix, prefix)
	}

	received := make(chan *natsgo.Msg, 2)
	answerer := cluster.Connect(t, 0, cluster.Answerer)
	if _, err := answerer.Subscribe(listenerwire.CatchupDispatchUnfollowPattern, func(msg *natsgo.Msg) {
		// The operator's publish below names no reply; only Dispatch's request is answered.
		if msg.Reply == "" {
			return
		}
		received <- msg
		if err := msg.Respond([]byte("answer")); err != nil {
			t.Errorf("answer %s: %v", msg.Subject, err)
		}
	}); err != nil {
		t.Fatalf("subscribe the answering user to %s: %v", listenerwire.CatchupDispatchUnfollowPattern, err)
	}
	if err := answerer.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the answering user's subscription: %v", err)
	}
	cluster.AwaitAccountInterest(t, CatchupStoreAccount, endpoint)
	conn := cluster.Connect(t, 1, dispatch)
	answer, err := conn.RequestWithContext(Context(t), endpoint, []byte("removal"))
	if err != nil {
		t.Fatalf("Dispatch's request on %s: %v", endpoint, err)
	}
	if string(answer.Data) != "answer" {
		t.Fatalf("Dispatch's request was answered %q, want the answering user's answer", answer.Data)
	}
	if got := receive(t, boundOf(t), "Dispatch's request at the answering user", received); got.Subject != endpoint || !strings.HasPrefix(got.Reply, prefix+".") {
		t.Fatalf("the answering user received Dispatch's request on %s with reply %s, want it on %s with a reply under %s", got.Subject, got.Reply, endpoint, prefix)
	}
	requireCatchupPublishRefused(t, conn, othersEndpoint)
	for _, subject := range []string{othersPrefix + ".>", envoyInboxes} {
		requireCatchupSubscriptionRefused(t, conn, subject)
	}

	replay, err := listenerwire.CatchupReplaySubject("catchup-operator")
	if err != nil {
		t.Fatalf("the operator's replay subject: %v", err)
	}
	read, err := native.DaemonReadSubject(token)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	kept := cluster.Connect(t, 2, cluster.Operator)
	for _, subject := range []string{endpoint, replay, read, "$JS.API.INFO", contracts.AgentSubject(contracts.NoProject, sid)} {
		if err := kept.Publish(subject, []byte("{}")); err != nil {
			t.Fatalf("send the operator's publish on %s: %v", subject, err)
		}
	}
	if err := kept.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the operator's publishes: %v", err)
	}
	if err := kept.LastError(); err != nil {
		t.Fatalf("the server refused a publish the operator keeps: %v", err)
	}
	operator := cluster.Connect(t, 2, cluster.Operator)
	for _, verb := range listenerwire.AllCatchupVerbs {
		subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
		if err != nil {
			t.Fatalf("the session's %s subject: %v", verb, err)
		}
		requireCatchupPublishRefused(t, operator, subject)
	}
}

// A catch-up cluster fails its test, at the test's end and before its members stop, for a running
// member whose JetStream is shut down, as nats-server shuts it down when the member's store runs
// out of room, naming the member and /dev/shm. Here the member's JetStream is shut down by hand.
func TestACatchupClusterFailsItsTestForAMemberWhoseJetStreamIsShutDown(t *testing.T) {
	recorder := &errorRecorder{TB: t}
	var name string
	t.Cleanup(func() {
		failures := recorder.recorded()
		if len(failures) != 1 {
			t.Fatalf("the cluster recorded %d failures at the test's end, want 1: %q", len(failures), failures)
		}
		for _, want := range []string{name, memoryRoot + " has ", "JetStream shut down"} {
			if !strings.Contains(failures[0], want) {
				t.Errorf("the failure does not say %q:\n%s", want, failures[0])
			}
		}
	})
	cluster := StartCatchupCluster(recorder, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold})
	name = cluster.Servers[1].name
	srv := cluster.Servers[1].natsServer()
	srv.ShutdownJetStream()
	if srv.JetStreamEnabled() {
		t.Fatalf("member %s still has JetStream after its shutdown", name)
	}
}

// catchupSession is session id sid with one of its context ids.
func catchupSession(t *testing.T, sid string) (string, string) {
	t.Helper()
	ctx, err := native.ContextID(sid, "project", false, []string{"INFRA"})
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	return sid, ctx
}

// catchupExportSubjects are the subjects of listenerwire.CatchupSessionExports, the catch-up
// endpoints a session reaches.
func catchupExportSubjects() []string {
	subjects := make([]string, len(listenerwire.CatchupSessionExports))
	for i, export := range listenerwire.CatchupSessionExports {
		subjects[i] = export.Subject
	}
	return subjects
}

// requireCatchupPublishRefused publishes on subject as conn and fails the test unless the server
// refused the publish with its permissions violation (requireCatchupRefusal).
func requireCatchupPublishRefused(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", subject, err)
	}
	requireCatchupRefusal(t, conn, "Publish to", subject)
}

// requireCatchupSubscriptionRefused subscribes to subject as conn and fails the test unless the
// server refused the subscription with its permissions violation (requireCatchupRefusal).
func requireCatchupSubscriptionRefused(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if _, err := conn.SubscribeSync(subject); err != nil {
		t.Fatalf("send the subscription to %s: %v", subject, err)
	}
	requireCatchupRefusal(t, conn, "Subscription to", subject)
}

// requireCatchupRefusal flushes conn and fails the test unless the connection's last error is
// the server's permissions violation for kind ("Publish to" or "Subscription to") subject. The
// server reads a connection's operations in order and sends its refusal of one before its answer
// to the flush after it, and nats.go records the refusal as the connection's last error as it
// reads it, so a refusal is there once the flush returns, and an operation the server took leaves
// an earlier refusal there, which names another subject, or none at all.
func requireCatchupRefusal(t *testing.T, conn *natsgo.Conn, kind, subject string) {
	t.Helper()
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush after the %s %s: %v", kind, subject, err)
	}
	if err := conn.LastError(); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), kind+` "`+subject+`"`) {
		t.Fatalf("after the %s %s the connection's last error is %v, want the server's permissions violation for it", kind, subject, err)
	}
}
