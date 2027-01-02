package dispatchendpoints

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpointstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
	"github.com/sjawhar/envoy/topology"
)

const (
	deployTopic   = "notifications.team.deploy"
	privateAsk    = "VAULT"
	dispatchAsked = `{"event":{"type":"message.created","issue_key":"VAULT-1","actor":{"kind":"user","id":"alice"},"payload":{` +
		`"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"VAULT-1","author":{"kind":"user","id":"alice"},"body":"look",` +
		`"target":"session:ses_c","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}},"delivery":{"attempt":1,"mode":"steer"}}`
)

type sessionsHub struct {
	t     *testing.T
	admin *nats.Conn
	js    nats.JetStreamContext
}

func newSessionsHub(t *testing.T, url string) *sessionsHub {
	t.Helper()
	h := &sessionsHub{t: t, admin: testnats.Connect(t, url)}
	t.Cleanup(h.admin.Close)
	js, err := h.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	h.js = js
	log := bustest.DeployedThreeCopyStream(func(config *nats.StreamConfig) {
		config.Replicas = 1
		config.Subjects = append(config.Subjects, native.SessionListPrefix+">")
	})
	_, err = js.AddStream(&log)
	require.NoError(t, err)
	for _, row := range topology.Declared() {
		if row.Name() == "KV_"+bus.PrivateProjectsBucket {
			config := row.Config()
			config.Replicas, config.Metadata = 1, map[string]string{bus.StreamIDMetadataKey: "private-projects"}
			_, err := js.AddStream(&config)
			require.NoError(t, err)
		}
	}
	writer, err := bus.ConnectPrivateProjects([]string{url}, bus.WithName("private-projects-writer"), bus.WithEnvironment(testnats.SeedOnly("")))
	require.NoError(t, err)
	defer writer.Close()
	_, err = writer.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
		return map[string]bus.ProjectPrivacy{privateAsk: {Explained: true, Newest: 1, NewestState: "committed"}}, nil
	})
	require.NoError(t, err)
	testnats.CreateKeyValueOn(t, h.admin, &nats.KeyValueConfig{Bucket: native.PresenceBucket, TTL: time.Hour})
	now := time.Now()
	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: now.Add(-time.Hour), Previous: now})
	require.NoError(t, err)
	_, err = kvpublish.Put(testwait.Context(t), h.admin, "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	require.NoError(t, err)
	return h
}

func (h *sessionsHub) list(session string, projects []string, list listentry.List) {
	h.t.Helper()
	scope, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope: native.RoleScopeNamed, Projects: projects, Owner: "fleet", BindingGeneration: 1, OnBehalfOf: "person:fleet@example.com",
	})
	require.NoError(h.t, err)
	list.ContextID, list.ListID, list.Scope, list.TakenOff = strings.Repeat("c", 64), "list", scope, map[string][]string{}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: list})
	require.NoError(h.t, err)
	_, err = h.js.PublishMsg(&nats.Msg{Subject: native.SessionListPrefix + session, Header: header, Data: body})
	require.NoError(h.t, err)
}

func (h *sessionsHub) runs(session, title string, capabilities ...string) {
	h.t.Helper()
	_, err := presence.Write(testwait.Context(h.t), h.admin, session, native.Presence{
		SessionID: session, ClientInstanceID: session + "-1", Plugin: "pi", PluginVersion: "1.0.0", MachineID: "box", Host: "box",
		Dir: "/work/" + session, Title: title, Capabilities: capabilities,
	})
	require.NoError(h.t, err)
}

func (h *sessionsHub) namesRoles(held ...native.RoleHeldBy) {
	h.t.Helper()
	side := native.RoleGroupState{Side: native.RoleGroupSideService, Number: 1}
	body, err := native.EncodeRoleHoldersAnswer(native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage, Small: side, Rest: side, Holders: held})
	require.NoError(h.t, err)
	_, err = h.admin.Subscribe(native.RoleServicePrefix+">", func(question *nats.Msg) { _ = question.Respond(body) })
	require.NoError(h.t, err)
	require.NoError(h.t, h.admin.Flush())
}

func TestDispatchsClientGetsItsFiveAnswersUnderTheGrantOfItsListener(t *testing.T) {
	t.Parallel()
	listenerSeed, listenerPublic := testnats.User(t)
	dispatchSeed, dispatchPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerPublic, Grant: parttest.ServerGrant(endpointsGrant(t, natsgrant.KindDispatchListener, natsgrant.FamilyGrantDispatchListener))},
		testnats.GrantedUser{Public: dispatchPublic, Grant: parttest.ServerGrant(endpointsGrant(t, natsgrant.KindDispatch, natsgrant.FamilyGrantDispatch))})
	h := newSessionsHub(t, server.AdminURL)
	h.list("ses_run", []string{"CORE", privateAsk}, listentry.List{Topics: []string{deployTopic}})
	h.runs("ses_run", "the reader", "steer")
	h.list("ses_stop", []string{"CORE"}, listentry.List{Topics: []string{deployTopic}})
	h.list("ses_old", []string{"CORE", privateAsk}, listentry.List{Handover: &listentry.HandoverTo{To: "ses_run", Since: 1, OfList: 1}})
	h.namesRoles(native.RoleHeldBy{HeldRole: native.HeldRole{Role: "triage", Project: "CORE", HolderEpoch: 3}, Session: "ses_run", ClientInstanceID: "ses_run-1"})
	for _, bucket := range []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions"} {
		_, err := h.js.StreamInfo("KV_" + bucket)
		require.ErrorIs(t, err, nats.ErrStreamNotFound, bucket)
	}

	client := endpointsClient(t, server.URL(), bus.WithEnvironment(testnats.SeedOnly(listenerSeed)))
	front, err := programcalls.New(t.Context(), programcalls.Config{
		Client: client, Clock: clock.Real(), Logger: logging.NewWithWriter(dispatchendpointstest.Machine, io.Discard), MachineID: dispatchendpointstest.Machine,
		Caller:    func(*http.Request) programcalls.Caller { return programcalls.Caller{} },
		Followers: store.OpenListFollowers(t.Context(), client, clock.Real(), slog.New(slog.DiscardHandler), store.WithAllListTopics()),
	})
	require.NoError(t, err)
	rig := startEndpoints(t, client, front)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", rig.logs.String())
		}
	})
	testwait.Eventually(t, "the server to hold each endpoint's subscription", rig.served.Serves)
	dispatch, err := envoybus.ConnectDispatchSessions(t.Name(), []string{server.URL()}, testnats.SeedOnly(dispatchSeed),
		natsgrant.DispatchEndpointsReplyPrefix(dispatchendpointstest.Machine), dispatchendpointstest.Machine)
	require.NoError(t, err)
	t.Cleanup(dispatch.Close)
	require.NoError(t, dispatch.AwaitReplies(testwait.Context(t)))
	ctx := testwait.Context(t)

	followers, err := dispatch.Follows(ctx, deployTopic)
	require.NoError(t, err)
	require.Len(t, followers, 2)
	require.Equal(t, []string{"ses_run", "ses_stop"}, []string{followers[0].SessionID, followers[1].SessionID})
	require.Equal(t, "/work/ses_run", followers[0].Dir)

	person := listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson}
	removed, err := dispatch.Unfollow(ctx, "ses_run", []string{deployTopic}, person)
	require.NoError(t, err)
	require.Empty(t, removed)
	var bad *envoybus.ErrBadRequest
	_, err = dispatch.Unfollow(ctx, "ses_run", []string{contracts.RoleTopicPrefix + "triage"}, person)
	require.ErrorAs(t, err, &bad, "a request that is wrong")

	private := privateAsk
	resolve := func(session, payload string, project *string) listenerwire.SendsResolveAnswer {
		t.Helper()
		message := contracts.Message{Source: "dispatch", Text: "look"}
		if payload != "" {
			message.Payload = &payload
		}
		item := contracts.AgentSendEnvelope(session, "k1", message)
		answer, err := dispatch.Resolve(ctx, listenerwire.SendsResolveRequest{SessionID: session, Subject: item.Topic, Envelope: item, Project: project}, nil)
		require.NoError(t, err)
		return answer
	}
	require.Equal(t, listenerwire.DispatchOutcomeConnected, resolve("ses_run", dispatchAsked, &private).Outcome)
	require.Equal(t, listenerwire.DispatchOutcomeStopped, resolve("ses_stop", "", nil).Outcome)
	require.Equal(t, listenerwire.DispatchOutcomeOutsideProjects, resolve("ses_stop", dispatchAsked, &private).Outcome)
	require.Equal(t, listenerwire.DispatchOutcomeUnknown, resolve("ses_nobody", "", nil).Outcome)
	testwait.Eventually(t, "the listener to refuse a post of a private project once it has read which ones are", func() bool {
		answer := resolve("ses_stop", dispatchAsked, nil)
		return answer.Outcome == listenerwire.DispatchOutcomeRefused && answer.Error == listenerwire.NoLoginForPost
	})
	for session, state := range map[string]string{"ses_run": listenerwire.ResolvedLive, "ses_stop": listenerwire.ResolvedStopped, "ses_nobody": listenerwire.ResolvedUnknown} {
		answer, err := dispatch.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: listenerwire.ResolveReadSend, SessionID: session})
		require.NoError(t, err)
		require.Equal(t, state, answer.Session.State, session)
	}
	owner, err := dispatch.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: listenerwire.ResolveReadStoppedMove, SessionID: "ses_stop"})
	require.NoError(t, err)
	require.Equal(t, &listenerwire.StoppedMoveOwner{SessionID: "ses_stop", Unsupported: true}, owner.Owner)

	successors, err := dispatch.Successors(ctx, "ses_old")
	require.NoError(t, err)
	require.Equal(t, []string{"ses_run"}, successors.Successors)

	roles, err := dispatch.Roles(ctx)
	require.NoError(t, err)
	require.Empty(t, roles.Registered)
	require.Len(t, roles.Unregistered, 1)
	require.Equal(t, "ses_run", roles.Unregistered[0].SessionID)
	require.Len(t, roles.Unregistered[0].Roles, 1)
}
