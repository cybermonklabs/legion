//go:build natslive

package testnats

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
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
// the response threshold the cluster was given, and a member in this process keeps its store on a
// memory filesystem under /dev/shm. It runs on both of the cluster's sources
// (catchupClusterSources).
func TestACatchupClusterCarriesASessionsRequestThroughItsImportToTheAnsweringUser(t *testing.T) {
	catchupClusterSources(t, carriesASessionsRequestThroughItsImport)
}

func carriesASessionsRequestThroughItsImport(t *testing.T, image string) {
	sid, ctx := catchupSession(t, "ses_catchup_request")
	const token = "infra"
	cluster := startCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold: catchupTestThreshold,
		DaemonTokens:      []string{token},
		SessionIDs:        []string{sid},
		Image:             image,
	})
	for i := range cluster.URLs() {
		if cluster.images == nil {
			server := cluster.Servers[i]
			if rel, err := filepath.Rel(memoryRoot, server.StoreDir()); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
				t.Fatalf("member %s keeps its store at %s, outside %s (%v)", cluster.Name(i), server.StoreDir(), memoryRoot, err)
			}
			if err := memoryFilesystem(server.StoreDir()); err != nil {
				t.Fatalf("member %s keeps its store at %s, which %v", cluster.Name(i), server.StoreDir(), err)
			}
		}
		for _, export := range listenerwire.CatchupSessionExports {
			if threshold, err := exportThreshold(t, cluster, i, export.Subject); err != nil || threshold != catchupTestThreshold {
				t.Fatalf("member %s holds the export %s with response threshold %v (%v), want the cluster's %v", cluster.Name(i), export.Subject, threshold, err, catchupTestThreshold)
			}
		}
	}

	type request struct{ subject, reply string }
	received := make(chan request, 4)
	answerer := cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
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

// A session user listed with its context publishes that context's requests and subscribes to its
// live subject and reply prefix, which the server takes without a refusal, and a store-side publish
// on its live subject crosses the stream import to it. Its publish on its own direct subject
// crosses the send import, and ENVOY_NOTIFICATIONS stores it with the Nats-Msg-Id the session
// chose. The server refuses each of its publishes on another context's request subject of its own
// session, on another session's request subject, on JetStream's API and on another subject of each
// stream ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES, ENVOY_CATCHUP_REQUESTS and ENVOY_CI_REVISIONS
// stores, its own context's among them, and its subscriptions to another context's live subject of
// its own session and to another session's live subject. It runs on both of the cluster's sources
// (catchupClusterSources).
func TestACatchupClusterHoldsEachSessionToItsOwnSubjects(t *testing.T) {
	catchupClusterSources(t, holdsEachSessionToItsOwnSubjects)
}

func holdsEachSessionToItsOwnSubjects(t *testing.T, image string) {
	sid, ctx := catchupSession(t, "ses_catchup_own")
	other, otherCtx := catchupSession(t, "ses_catchup_other")
	sibling, err := native.ContextID(sid, native.NewContextAuthority("project", false, []string{"OTHER"}, "", 0))
	if err != nil {
		t.Fatalf("the context id of another context of %s: %v", sid, err)
	}
	cluster := startCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold: catchupTestThreshold,
		SessionIDs:        []string{other},
		SessionContexts:   []SessionContext{{SessionID: sid, ContextID: ctx}},
		Image:             image,
	})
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
	answer := cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	if err := answer.Publish(live, []byte("frame")); err != nil {
		t.Fatalf("publish on the session's live subject as the answering user: %v", err)
	}
	if err := answer.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the answering user's publish: %v", err)
	}
	if frame := receive(t, boundOf(t), "the store-side publish on the session's live subject", frames); frame.Subject != live || string(frame.Data) != "frame" {
		t.Fatalf("the session received %s %q on its live subject, want the store-side publish on %s", frame.Subject, frame.Data, live)
	}
	requireCatchupPublishRefused(t, cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser), live)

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
	siblingRequest, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), sid, sibling)
	if err != nil {
		t.Fatalf("the register subject of the session's other context: %v", err)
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
		siblingRequest,
		othersRequest,
		"$JS.API.INFO",
		"$JS.API.STREAM.CREATE." + topology.CatchupRequestsStream,
		record,
		contracts.AgentSubject(contracts.NoProject, other),
		mailbox,
		topology.CatchupRequestsSubjectPrefix + sid + "." + ctx,
	} {
		requireCatchupPublishRefused(t, session, subject)
	}

	siblingLive, err := native.SessionLiveSubject(sid, sibling)
	if err != nil {
		t.Fatalf("the live subject of the session's other context: %v", err)
	}
	requireCatchupSubscriptionRefused(t, session, siblingLive)
	othersLive, err := native.SessionLiveSubject(other, otherCtx)
	if err != nil {
		t.Fatalf("the other session's live subject: %v", err)
	}
	requireCatchupSubscriptionRefused(t, session, othersLive)
}

// No store-account user but the operator may subscribe to the reply subjects of imported requests
// or to everything: the server refuses each such subscription of the answering, storage, writer,
// daemon and Dispatch users, and takes the operator's.
// The storage user's grant holds the queue's path: with ENVOY_CATCHUP_REQUESTS and its durable
// made from their declaration, it stores a request on its context's queue subject, reads it there
// by last-by-subject at the stream's leader (STREAM.MSG.GET), pulls it through the durable and
// acknowledges it, with no refusal. It runs on both of the cluster's sources
// (catchupClusterSources).
func TestACatchupClusterHoldsEachStoreUserToItsGrant(t *testing.T) {
	catchupClusterSources(t, holdsEachStoreUserToItsGrant)
}

func holdsEachStoreUserToItsGrant(t *testing.T, image string) {
	sid, ctx := catchupSession(t, "ses_catchup_store")
	const token, identity = "infra", "dispatch%2Eexample%2Einternal"
	cluster := startCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold:  catchupTestThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{identity},
		Image:              image,
	})
	static := func(user CatchupUser) func(*testing.T) *natsgo.Conn {
		return func(t *testing.T) *natsgo.Conn { return cluster.Connect(t, 0, user) }
	}
	kind := func(user string) func(*testing.T) *natsgo.Conn {
		return func(t *testing.T) *natsgo.Conn { return cluster.ConnectCatchup(t, 0, user) }
	}
	for _, user := range []struct {
		name    string
		connect func(*testing.T) *natsgo.Conn
	}{
		{"answering", kind(natscred.CatchupAnswerUser)},
		{"storage", kind(natscred.CatchupStoreUser)},
		{"writer", static(cluster.Writer)},
		{"daemon", static(cluster.Daemon(t, token))},
		{"dispatch", static(cluster.Dispatch(t, identity))},
	} {
		t.Run(user.name, func(t *testing.T) {
			conn := user.connect(t)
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
	storage := cluster.ConnectCatchup(t, 1, natscred.CatchupStoreUser)
	js, err := storage.JetStream()
	if err != nil {
		t.Fatalf("open the storage user's JetStream: %v", err)
	}
	queued := topology.CatchupRequestsSubjectPrefix + sid + "." + ctx
	if _, err := js.Publish(queued, []byte("request"), natsgo.MsgId(sid+"."+ctx+".request"), natsgo.Context(Context(t))); err != nil {
		t.Fatalf("store a request on %s as the storage user: %v", queued, err)
	}
	// The read goes out as its own request and a flush, so a refusal of it is the connection's last
	// error at once rather than a reply that never comes.
	inbox := storage.NewInbox()
	replies, err := storage.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe the storage user to %s: %v", inbox, err)
	}
	get := "$JS.API.STREAM.MSG.GET." + stream.Name
	if err := storage.PublishRequest(get, inbox, []byte(`{"last_by_subj":"`+queued+`"}`)); err != nil {
		t.Fatalf("send the storage user's read of %s: %v", queued, err)
	}
	if err := storage.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the storage user's read of %s: %v", queued, err)
	}
	if err := storage.LastError(); err != nil {
		t.Fatalf("the server refused the storage user's read of %s on %s: %v", queued, get, err)
	}
	reply, err := replies.NextMsgWithContext(Context(t))
	if err != nil {
		t.Fatalf("the answer to the storage user's read of %s: %v", queued, err)
	}
	var held struct {
		Message struct {
			Subject string `json:"subject"`
			Data    []byte `json:"data"`
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &held); err != nil || held.Message.Subject != queued || string(held.Message.Data) != "request" {
		t.Fatalf("the storage user's read of %s answered %s (%v), want the request it stored", queued, reply.Data, err)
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

// The Dispatch user of a dotted machine id publishes its own removal endpoint and its own
// followers read, and each request reaches the answering user with a reply under its own reply
// prefix, where the answer comes back to it. The server refuses its publish on another identity's
// endpoints and its subscription to another identity's reply prefix and to every direct caller's
// (_INBOX_envoy.>). The operator keeps its publish on every subject but a session's requests: the
// server takes its publish on Dispatch's endpoint, the replay, a daemon's read, JetStream's API and
// a direct subject, and refuses each of its publishes under the session export. It runs on both of
// the cluster's sources (catchupClusterSources).
func TestACatchupClusterHoldsTheDispatchUserAndTheOperatorToTheirGrants(t *testing.T) {
	catchupClusterSources(t, holdsTheDispatchUserAndTheOperatorToTheirGrants)
}

func holdsTheDispatchUserAndTheOperatorToTheirGrants(t *testing.T, image string) {
	// Two dotted machine ids as bus.ListenerSpelling spells them, which testnats cannot import.
	const own, other = "dispatch%2Eexample%2Einternal", "dispatch-b%2Eexample%2Einternal"
	sid, ctx := catchupSession(t, "ses_catchup_dispatch")
	const token = "infra"
	cluster := startCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold:  catchupTestThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{own, other},
		Image:              image,
	})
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
	answerer := cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	conn := cluster.Connect(t, 1, dispatch)
	var endpoint string
	for _, kind := range []struct {
		pattern string
		build   func(string) (string, error)
	}{
		{listenerwire.CatchupDispatchUnfollowPattern, listenerwire.CatchupDispatchUnfollowSubject},
		{listenerwire.CatchupDispatchFollowsPattern, listenerwire.CatchupDispatchFollowsSubject},
	} {
		ownEndpoint, err := kind.build(own)
		if err != nil {
			t.Fatalf("Dispatch's endpoint under %s: %v", kind.pattern, err)
		}
		othersEndpoint, err := kind.build(other)
		if err != nil {
			t.Fatalf("the other identity's endpoint under %s: %v", kind.pattern, err)
		}
		if _, err := answerer.Subscribe(kind.pattern, func(msg *natsgo.Msg) {
			// The operator's publish below names no reply; only Dispatch's request is answered.
			if msg.Reply == "" {
				return
			}
			received <- msg
			if err := msg.Respond([]byte("answer")); err != nil {
				t.Errorf("answer %s: %v", msg.Subject, err)
			}
		}); err != nil {
			t.Fatalf("subscribe the answering user to %s: %v", kind.pattern, err)
		}
		if err := answerer.FlushWithContext(Context(t)); err != nil {
			t.Fatalf("flush the answering user's subscription: %v", err)
		}
		cluster.AwaitAccountInterest(t, CatchupStoreAccount, ownEndpoint)
		// A connection of its own, since conn's last error may be an earlier endpoint's refusal.
		requireCatchupPublishTaken(t, cluster.Connect(t, 1, dispatch), ownEndpoint)
		answer, err := conn.RequestWithContext(Context(t), ownEndpoint, []byte("request"))
		if err != nil {
			t.Fatalf("Dispatch's request on %s: %v", ownEndpoint, err)
		}
		if string(answer.Data) != "answer" {
			t.Fatalf("Dispatch's request on %s was answered %q, want the answering user's answer", ownEndpoint, answer.Data)
		}
		if got := receive(t, boundOf(t), "Dispatch's request at the answering user", received); got.Subject != ownEndpoint || !strings.HasPrefix(got.Reply, prefix+".") {
			t.Fatalf("the answering user received Dispatch's request on %s with reply %s, want it on %s with a reply under %s", got.Subject, got.Reply, ownEndpoint, prefix)
		}
		requireCatchupPublishRefused(t, conn, othersEndpoint)
		if endpoint == "" {
			endpoint = ownEndpoint
		}
	}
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

// catchupClusterSources runs body as two subtests: "process" on a cluster in this process, which
// links the module's nats-server and its replace, and "image" on one of HubImage's containers,
// which needs Docker.
func catchupClusterSources(t *testing.T, body func(t *testing.T, image string)) {
	for _, source := range []struct{ name, image string }{{"process", ""}, {"image", HubImage}} {
		t.Run(source.name, func(t *testing.T) { body(t, source.image) })
	}
}

// startCatchupCluster is StartCatchupCluster with catch-up's two kinds given Cipher's own grants,
// natsgrant.CatchupStore() and natsgrant.CatchupAnswer(CatchupIdentity) (UseCatchupKindGrants), as
// catchuptest.StartCatchupCluster gives them to the service's tests.
func startCatchupCluster(t *testing.T, config CatchupClusterConfig) *CatchupCluster {
	t.Helper()
	answer, err := natsgrant.CatchupAnswer(CatchupIdentity)
	if err != nil {
		t.Fatalf("the answering grant of %s: %v", CatchupIdentity, err)
	}
	UseCatchupKindGrants(builtGrant(natsgrant.CatchupStore()), builtGrant(answer))
	return StartCatchupCluster(t, config)
}

// builtGrant is p, a grant natsgrant builds, as the catch-up cluster's callout signs it.
func builtGrant(p natsgrant.Permissions) Grant {
	return Grant{
		Publish:   GrantRules{Allow: p.Publish, Deny: p.PublishDeny},
		Subscribe: GrantRules{Allow: p.Subscribe, Deny: p.SubscribeDeny},
	}
}

// exportThreshold is the response threshold with which member i of cluster holds the store
// account's service export of subject: as the server in this process holds it, or, for an image
// member, whose monitoring endpoint lists the export (accountz) but no threshold of it, as
// nats-server's own parser reads the configuration the member was started with
// (configuredExportThreshold).
func exportThreshold(t *testing.T, cluster *CatchupCluster, i int, subject string) (time.Duration, error) {
	t.Helper()
	if cluster.images == nil {
		store, err := cluster.Servers[i].natsServer().LookupAccount(CatchupStoreAccount)
		if err != nil {
			return 0, err
		}
		return store.ServiceExportResponseThreshold(subject)
	}
	var accountz struct {
		Account *struct {
			Exports []struct {
				Subject string `json:"subject"`
			} `json:"exports"`
		} `json:"account_detail"`
	}
	if err := monitorRead(t, cluster.images[i].monitor, "/accountz", url.Values{"acc": {CatchupStoreAccount}}, &accountz); err != nil {
		return 0, err
	}
	if accountz.Account == nil {
		return 0, fmt.Errorf("the member lists no account %s", CatchupStoreAccount)
	}
	for _, export := range accountz.Account.Exports {
		if export.Subject == subject {
			return configuredExportThreshold(cluster.images[i].config, subject)
		}
	}
	return 0, fmt.Errorf("the account %s lists no export %s", CatchupStoreAccount, subject)
}

// configuredExportThreshold is the response threshold the store account's service export of
// subject takes in config, a member's configuration file, as nats-server's own parser reads it: the
// module's, the version of HubImage.
func configuredExportThreshold(config, subject string) (time.Duration, error) {
	opts := &natsserver.Options{}
	if err := opts.ProcessConfigString(config); err != nil {
		return 0, err
	}
	for _, account := range opts.Accounts {
		if account.Name == CatchupStoreAccount {
			return account.ServiceExportResponseThreshold(subject)
		}
	}
	return 0, fmt.Errorf("the configuration holds no account %s", CatchupStoreAccount)
}

// An image member's response threshold is read from the configuration it was started with, which
// holds each session export with the cluster's threshold: for a cluster given 47 s, member 0's image
// configuration (catchupImageConfig) parses to 47 s for each session export, as the same accounts
// give a member in this process.
func TestAnImageMembersConfigurationHoldsEachSessionExportsThreshold(t *testing.T) {
	cluster := StartCatchupCluster(t, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold})
	config := catchupImageConfig(0, cluster.authorization(t, cluster.config))
	for _, export := range listenerwire.CatchupSessionExports {
		configured, err := configuredExportThreshold(config, export.Subject)
		if err != nil || configured != catchupTestThreshold {
			t.Errorf("an image member's configuration gives the export %s the response threshold %v (%v), want the cluster's %v", export.Subject, configured, err, catchupTestThreshold)
		}
		held, err := exportThreshold(t, cluster, 0, export.Subject)
		if err != nil || held != configured {
			t.Errorf("member %s in this process holds the export %s with response threshold %v (%v), want the image configuration's %v", cluster.Name(0), export.Subject, held, err, configured)
		}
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
	ctx, err := native.ContextID(sid, native.NewContextAuthority("project", false, []string{"INFRA"}, "", 0))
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

// The catch-up cluster's callout admits each of catch-up's two kinds that presents the cluster's
// token, on every member, into the store account with that kind's grant: a storage user's publish
// on a context's queue subject, and an answering user's publish of an answer under _INBOX_envoy.,
// each reach the store account's operator, and the server refuses the answering user's publish on
// a queue subject. A dial as a kind with another password, and a dial as user service with the
// token, are refused. The callout read only those dials: no static user's connection, the
// operator's among them, reached it.
func TestTheCatchupCalloutAdmitsEachKindWithTheTokenAndItsGrant(t *testing.T) {
	sid, ctx := catchupSession(t, "ses_catchup_callout")
	cluster := startCatchupCluster(t, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold})
	token, _ := cluster.token()
	queue := topology.CatchupRequestsSubjectPrefix + sid + "." + ctx
	const answer = "_INBOX_envoy.callout.answer"
	for member := range cluster.Servers {
		t.Run(cluster.Name(member), func(t *testing.T) {
			operator := cluster.Connect(t, member, cluster.Operator)
			received, err := operator.SubscribeSync(queue)
			if err != nil {
				t.Fatalf("subscribe the operator to %s: %v", queue, err)
			}
			answers, err := operator.SubscribeSync(answer)
			if err != nil {
				t.Fatalf("subscribe the operator to %s: %v", answer, err)
			}
			if err := operator.FlushWithContext(Context(t)); err != nil {
				t.Fatalf("flush the operator's subscriptions: %v", err)
			}

			storage := cluster.ConnectCatchup(t, member, natscred.CatchupStoreUser)
			requireCatchupPublishTaken(t, storage, queue)
			if _, err := received.NextMsgWithContext(Context(t)); err != nil {
				t.Fatalf("the store account's operator received no publish of the storage user on %s: %v", queue, err)
			}

			answering := cluster.ConnectCatchup(t, member, natscred.CatchupAnswerUser)
			requireCatchupPublishTaken(t, answering, answer)
			if _, err := answers.NextMsgWithContext(Context(t)); err != nil {
				t.Fatalf("the store account's operator received no answer of the answering user on %s: %v", answer, err)
			}
			requireCatchupPublishRefused(t, answering, queue)

			for user, password := range map[string]string{natscred.CatchupStoreUser: "not-the-cluster-token", natscred.ServiceUser: token} {
				conn, err := AwaitConnectSeed(t, cluster.Servers[member].URL(), "", natsgo.UserInfo(user, password))
				if err == nil {
					conn.Close()
				}
				if !errors.Is(err, natsgo.ErrAuthorization) {
					t.Errorf("the dial as %s with another password than the kind's token answered %v, want the server's authorization violation", user, err)
				}
			}
		})
	}
	want := map[string]int{natscred.CatchupStoreUser + " admitted": 1, natscred.CatchupAnswerUser + " admitted": 1, natscred.CatchupStoreUser + " refused": 1, natscred.ServiceUser + " refused": 1}
	read := map[string]int{}
	for _, request := range cluster.Callout().Requests() {
		verdict := " refused"
		if request.Admitted {
			verdict = " admitted"
		}
		read[request.User+verdict]++
	}
	for dial, n := range want {
		if read[dial] != n*len(cluster.Servers) {
			t.Errorf("the callout read %d requests of %s, want %d: one on each member", read[dial], dial, n*len(cluster.Servers))
		}
		delete(read, dial)
	}
	if len(read) != 0 {
		t.Errorf("the callout read requests %v beside catch-up's dials, want none: a static user reached it", read)
	}
}

// Every static user of a catch-up cluster is in its callout's auth_users, so its connect never
// waits on the callout: with the callout answering nothing, the operator, the writer, a daemon, a
// Dispatch user, a session, the session account's unbound user and a client with no credential,
// which no_auth_user names, each connect at once, where a user the callout is asked about is
// refused at the authorization timeout.
func TestEveryStaticUserOfTheCatchupClusterBypassesTheCallout(t *testing.T) {
	sid, ctx := catchupSession(t, "ses_catchup_static")
	const token, identity = "infra", "dispatch%2Eexample%2Einternal"
	cluster := StartCatchupCluster(t, CatchupClusterConfig{
		ResponseThreshold:  catchupTestThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{identity},
	})
	cluster.Callout().SetAnswerMode(AnswerSilent)
	users := map[string][]natsgo.Option{
		"the operator":                       cluster.Operator.Options(t),
		"the writer":                         cluster.Writer.Options(t),
		"the daemon":                         cluster.Daemon(t, token).Options(t),
		"the Dispatch user":                  cluster.Dispatch(t, identity).Options(t),
		"the session":                        cluster.Session(t, sid, ctx).Options(t),
		"the session account's unbound user": cluster.UnboundSession.Options(t),
		"a client with no credential":        nil,
	}
	type dial struct {
		user string
		err  error
	}
	dials := make(chan dial, len(users))
	for user, options := range users {
		go func() {
			conn, err := ConnectSeed(t, cluster.Servers[0].URL(), "", options...)
			if err == nil {
				conn.Close()
			}
			dials <- dial{user, err}
		}()
	}
	for range users {
		if got := testwait.Receive(t, "a static user's connect", dials); got.err != nil {
			t.Errorf("%s's connect with the callout silent answered %v, want a connection: the member asked the callout about a static user", got.user, got.err)
		}
	}
}

// The callout caps an answering user at its request's iat plus AnswerLife: with AnswerLife 3
// seconds the answering connection ends with the server's authentication expiry 3 seconds after
// its request's iat, give or take the second a JWT's times are written in, while a storage
// connection, which expires with the token, still stands.
func TestTheCatchupCalloutCapsTheAnswerUserAtItsIat(t *testing.T) {
	const answerLife = 3 * time.Second
	cluster := startCatchupCluster(t, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold, Callout: &CatchupCallout{AnswerLife: answerLife}})
	storage := cluster.ConnectCatchup(t, 0, natscred.CatchupStoreUser)
	closed := make(chan time.Time, 1)
	// nats.go reports the server's expiry through the error handler, before the closed handler
	// runs; the connection's last error is then the socket's end.
	reported := make(chan error, 8)
	answering := cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser, natsgo.NoReconnect(),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case reported <- err:
			default:
			}
		}),
		natsgo.ClosedHandler(func(*natsgo.Conn) { closed <- time.Now() }))
	var iat time.Time
	for _, request := range cluster.Callout().Requests() {
		if request.User == natscred.CatchupAnswerUser {
			iat = request.IssuedAt
		}
	}
	// The expiry is written in whole seconds, so the end comes at most a second after iat plus
	// AnswerLife; a reading a second after that, with the connection still up, decides.
	due := iat.Add(answerLife + 2*time.Second)
	ended := testwait.Until(t, "the answering connection to end, or a reading past "+due.Format(time.RFC3339Nano), func() (time.Time, bool) {
		readAt := time.Now()
		select {
		case at := <-closed:
			return at, true
		default:
			return time.Time{}, readAt.After(due)
		}
	})
	if ended.IsZero() {
		t.Fatalf("the answering connection admitted at iat %s still stands past %s, want it ended %s after iat", iat.Format(time.RFC3339Nano), due.Format(time.RFC3339Nano), answerLife)
	}
	var errs []error
	for len(reported) > 0 {
		errs = append(errs, <-reported)
	}
	if !slices.ContainsFunc(errs, func(err error) bool { return errors.Is(err, natsgo.ErrAuthExpired) }) {
		t.Errorf("the answering connection ended reporting %v (last error %v), want the server's authentication expiry", errs, answering.LastError())
	}
	if lived := ended.Sub(iat); lived < answerLife || lived > answerLife+2*time.Second {
		t.Errorf("the answering connection ended %s after its request's iat, want %s give or take the second of a JWT's times", lived, answerLife)
	}
	if !storage.IsConnected() {
		t.Errorf("the storage connection ended once the answering one did, want it standing until its token expires")
	}
}

func TestTheCatchupStorageGrantReadsOnlyTheReadinessKeyOfEnvoyFanout(t *testing.T) {
	cluster := startCatchupCluster(t, CatchupClusterConfig{ResponseThreshold: catchupTestThreshold})
	store := CatchupFanoutStore()
	config := store.Config()
	admin, err := cluster.Connect(t, 0, cluster.Operator).JetStream()
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	if _, err := admin.AddStream(&config, natsgo.Context(Context(t))); err != nil {
		t.Fatalf("make %s from its declaration: %v", config.Name, err)
	}
	cluster.AwaitStreamApplied(t, CatchupStoreAccount, config.Name)
	readiness := "$KV." + fanoutBucket + ".readiness"
	other := "$KV." + fanoutBucket + ".owner.0"
	wakeKey := "$KV." + fanoutBucket + ".wake-key"
	for _, subject := range []string{readiness, other, wakeKey} {
		if _, err := admin.Publish(subject, []byte(`{"google":null,"oidc":null,"service":"envoy-fanout","status":"healthy"}`), natsgo.Context(Context(t))); err != nil {
			t.Fatalf("store %s: %v", subject, err)
		}
	}

	AwaitSettledStream(t, admin, config.Name)
	storage := cluster.ConnectCatchup(t, 1, natscred.CatchupStoreUser)
	direct := "$JS.API.DIRECT.GET." + config.Name + "." + readiness
	requireCatchupPublishTaken(t, storage, direct)
	answer, err := storage.RequestWithContext(Context(t), direct, nil)
	if err != nil {
		t.Fatalf("the storage identity's direct get of %s: %v", readiness, err)
	}
	if answer.Header.Get(natsgo.JSSubject) != readiness || string(answer.Data) != `{"google":null,"oidc":null,"service":"envoy-fanout","status":"healthy"}` {
		t.Fatalf("the direct get answered headers %v and body %s, want the readiness entry", answer.Header, answer.Data)
	}
	if err := storage.LastError(); err != nil {
		t.Fatalf("the server refused the storage identity's read of %s: %v", readiness, err)
	}
	for _, subject := range []string{
		"$JS.API.DIRECT.GET." + config.Name,
		"$JS.API.DIRECT.GET." + config.Name + "." + other,
		"$JS.API.DIRECT.GET." + config.Name + "." + wakeKey,
		"$JS.API.STREAM.MSG.GET." + config.Name,
		"$JS.API.STREAM.INFO." + config.Name,
		"$JS.API.CONSUMER.CREATE." + config.Name + ".reader",
		"$JS.API.CONSUMER.CREATE." + config.Name + ".reader." + readiness,
		readiness,
		other,
		wakeKey,
	} {
		requireCatchupPublishRefused(t, storage, subject)
	}
}

// requireCatchupPublishTaken publishes on subject as conn and fails the test if the server refused
// it (requireCatchupRefusal): after the flush the connection holds no error.
func requireCatchupPublishTaken(t *testing.T, conn *natsgo.Conn, subject string) {
	t.Helper()
	if err := conn.Publish(subject, []byte("{}")); err != nil {
		t.Fatalf("send the publish on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush after the publish on %s: %v", subject, err)
	}
	if err := conn.LastError(); err != nil {
		t.Fatalf("after the publish on %s the connection's last error is %v, want none", subject, err)
	}
}

// A cluster's start returns once every member holds its whole pool of routes to every other member,
// with no duplicate, so a three-copy stream is placed at its first create.
func TestAClusterStartsOnEveryRouteUpAndPlacesAThreeCopyStreamAtOnce(t *testing.T) {
	c := StartCluster(t, 3)
	if _, err := c.routeSet(memberRoutes); err != nil {
		t.Fatalf("the cluster's start returned before its routes were up: %v", err)
	}
	if _, err := c.JetStream(t).AddStream(&natsgo.StreamConfig{Name: "ROUTES_UP", Subjects: []string{"routes.up"}, Replicas: 3}); err != nil {
		t.Fatalf("the first create of a three-copy stream right after the cluster's start: %v", err)
	}
}

// The route condition holds only where each member holds its whole pool of routes to each other
// member and no more, and each pinned route once each way.
func TestTheRouteConditionRefusesAMissingOrADuplicateRoute(t *testing.T) {
	members := []string{"n1", "n2", "n3"}
	pools := map[string]int{"n1": 3, "n2": 3, "n3": 3}
	whole := func() map[string][]RouteConn {
		routes := map[string][]RouteConn{}
		var rid uint64
		for _, member := range members {
			for _, peer := range members {
				if peer == member {
					continue
				}
				for _, account := range []string{"", "", "", "$SYS"} {
					rid++
					routes[member] = append(routes[member], RouteConn{Rid: rid, Peer: peer, Account: account})
				}
			}
		}
		return routes
	}
	withoutOne := func(routes []RouteConn, peer, account string) []RouteConn {
		i := slices.IndexFunc(routes, func(r RouteConn) bool { return r.Peer == peer && r.Account == account })
		if i < 0 {
			t.Fatalf("no route to %s pinned to %q to take away", peer, account)
		}
		return slices.Delete(slices.Clone(routes), i, i+1)
	}
	if _, err := routesUp(members, pools, whole()); err != nil {
		t.Fatalf("the whole route set is not up: %v", err)
	}
	for _, row := range []struct {
		name, want string
		change     func(routes map[string][]RouteConn)
	}{
		{"a pool route missing", "holds 2 of its 3 pool routes", func(routes map[string][]RouteConn) {
			routes["n1"] = withoutOne(routes["n1"], "n2", "")
		}},
		{"no route to a member", "holds 0 of its 3 pool routes", func(routes map[string][]RouteConn) {
			routes["n3"] = slices.DeleteFunc(routes["n3"], func(r RouteConn) bool { return r.Peer == "n1" })
		}},
		{"a duplicate pool route", "a duplicate route", func(routes map[string][]RouteConn) {
			routes["n2"] = append(routes["n2"], RouteConn{Rid: 100, Peer: "n3"})
		}},
		{"a duplicate pinned route", "a duplicate route", func(routes map[string][]RouteConn) {
			routes["n3"] = append(routes["n3"], RouteConn{Rid: 101, Peer: "n1", Account: "$SYS"})
		}},
		{"a pinned route one way", "pinned to accounts", func(routes map[string][]RouteConn) {
			routes["n1"] = withoutOne(routes["n1"], "n2", "$SYS")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			routes := whole()
			row.change(routes)
			if set, err := routesUp(members, pools, routes); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the route condition answered %q, %v; want an error naming %q", set, err, row.want)
			}
		})
	}
}

func TestARestoredStreamWaitsForEveryLiveHostToBeCurrent(t *testing.T) {
	const stream = "RESTORED"
	const account = natsserver.DEFAULT_GLOBAL_ACCOUNT
	c := StartCluster(t, 3)
	js := c.JetStream(t)
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"restored"}, Replicas: 2, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish("restored", []byte("snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	AwaitStreamCopies(t, js, stream, 2)
	c.AwaitStreamStored(t, account, stream, 2, ack.Sequence)
	current := func(srv *natsserver.Server) bool { return srv.JetStreamIsStreamCurrent(account, stream) }
	untilErr(t, boundOf(t), "both hosts to be current", func() (error, bool) {
		err := c.streamRestored(account, stream, current)
		return err, err == nil
	})
	var hosts []int
	nonhost := -1
	for i, member := range c.Servers {
		detail, hosted, err := ownStream(member.natsServer(), account, stream)
		if err != nil {
			t.Fatal(err)
		}
		if !hosted {
			nonhost = i
			continue
		}
		if detail.State.LastSeq != ack.Sequence {
			t.Fatalf("%s stores through %d, want %d", c.Name(i), detail.State.LastSeq, ack.Sequence)
		}
		hosts = append(hosts, i)
	}
	if len(hosts) != 2 || nonhost < 0 {
		t.Fatalf("hosts %v, nonhost %d, want two hosts and one nonhost", hosts, nonhost)
	}
	short := c.Servers[hosts[1]].natsServer()
	if err := c.streamRestored(account, stream, func(srv *natsserver.Server) bool {
		return srv != short && current(srv)
	}); err == nil {
		t.Fatal("restore completed with the same hosts and stored sequences but one host not current")
	}
	if err := c.streamRestored(account, stream, func(srv *natsserver.Server) bool {
		if srv == c.Servers[nonhost].natsServer() {
			t.Error("restore checked whether a nonhost was current")
		}
		return current(srv)
	}); err != nil {
		t.Fatalf("current hosts with a nonhost: %v", err)
	}
	missing := &Cluster{Servers: []*Server{c.Servers[hosts[0]], c.Servers[nonhost]}}
	if err := missing.streamRestored(account, stream, current); err == nil {
		t.Fatal("restore completed with only one of two expected hosts")
	}
	if err := (&Cluster{}).streamRestored(account, stream, current); err == nil {
		t.Fatal("restore completed without any running host")
	}
	if err := c.streamRestored(account, "MISSING", current); err == nil {
		t.Fatal("restore completed for a missing stream")
	}
	c.Servers[nonhost].stop(t)
	if err := c.streamRestored(account, stream, current); err != nil {
		t.Fatalf("current hosts with a stopped nonhost: %v", err)
	}
	if err := c.streamRestored("MISSING", stream, current); err == nil {
		t.Fatal("restore treated a running member's unreadable account as stopped")
	}
}

func TestARestoredStreamOmitsStoppedMembersFromItsExpectedCopies(t *testing.T) {
	const stream = "RESTORED"
	const account = natsserver.DEFAULT_GLOBAL_ACCOUNT
	c := StartCluster(t, 3)
	js := c.JetStream(t)
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"restored"}, Replicas: 3, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	c.AwaitStreamRestored(t, js, account, stream)
	stopped := -1
	for i, member := range c.Servers {
		if !member.natsServer().JetStreamIsStreamLeader(account, stream) {
			stopped = i
			break
		}
	}
	if stopped < 0 {
		t.Fatal("no follower to stop")
	}
	c.Servers[stopped].stop(t)
	c.AwaitStreamRestored(t, js, account, stream)
}
