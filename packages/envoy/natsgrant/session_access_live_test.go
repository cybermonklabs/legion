//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestOnlyListenerAccountsCanReportSessionUseAndOnlyDispatchCanAnswer(t *testing.T) {
	t.Parallel()
	listenerSeed, listenerKey := testnats.User(t)
	dispatchSeed, dispatchKey := testnats.User(t)
	sessionSeed, sessionKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	sessionGrant, err := natsgrant.Session("access-session")
	require.NoError(t, err)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener("access-listener"))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch("access-dispatch"))},
		testnats.GrantedUser{Public: sessionKey, Grant: streamNamesServerGrant(sessionGrant)},
		testnats.GrantedUser{Public: hostKey, Grant: streamNamesServerGrant(natsgrant.Host("access-host"))},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	listener := privateProjectsClient(t, server.URL(), listenerSeed, "listener")
	dispatch := privateProjectsClient(t, server.URL(), dispatchSeed, "dispatch")
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), dispatch, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		return bus.DispatchSessionAccessAnswer{Allowed: request.Credential != nil && request.Credential.Person == "alice@example.com", Settled: true}, nil
	})
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, dispatch.Connection().Flush())
	answer, err := bus.NewDispatchSessionAccess(listener).Request(testnats.Context(t), bus.DispatchSessionAccessRequest{Session: "access-session", Credential: &listenerwire.SessionCredential{Person: "alice@example.com"}})
	require.NoError(t, err)
	require.True(t, answer.Allowed)
	intruder, refusals := streamNamesConnection(t, server.URL(), sessionSeed, "session")
	require.NoError(t, intruder.Publish(bus.DispatchSessionAccessSubject, []byte(`{"session":"forged"}`)))
	require.NoError(t, intruder.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the session's denied report", refusals), "Permissions Violation")
	listenerConn, listenerRefusals := streamNamesConnection(t, server.URL(), listenerSeed, "forged-answer")
	require.NoError(t, listenerConn.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
	require.NoError(t, listenerConn.Flush())
	require.ErrorContains(t, testwait.Receive(t, "the listener's denied answer", listenerRefusals), "Permissions Violation")
	host, hostRefusals := streamNamesConnection(t, server.URL(), hostSeed, "host")
	for _, outsider := range []struct {
		name     string
		conn     *natsgo.Conn
		refusals <-chan error
	}{{"session", intruder, refusals}, {"host", host, hostRefusals}} {
		refused := func(what string) {
			t.Helper()
			require.NoError(t, outsider.conn.Flush())
			denied := testwait.Receive(t, "the "+outsider.name+"'s denied "+what, outsider.refusals)
			require.ErrorContains(t, denied, "Permissions Violation")
			require.ErrorContains(t, denied, bus.DispatchSessionAccessReplyPrefix)
		}
		require.NoError(t, outsider.conn.Publish(bus.DispatchSessionAccessReplyPrefix+"forged", []byte(`{"allowed":true}`)))
		refused("answer")
		_, err := outsider.conn.SubscribeSync(bus.DispatchSessionAccessReplyPrefix + ">")
		require.NoError(t, err)
		refused("subscription")
	}
}

// A broken-in edge server holds its own grant and nothing else. shared gives the two edges back the prefix that the
// listeners in the cluster read.
func TestABrokenInEdgeReadsNoAnswerButItsOwnAndNoContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		shared bool
	}{{"under its own grant", false}, {"control: with the shared prefix in its grant", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := map[string]string{
				"edge-a":         "_INBOX_envoy._session_access_edge.edge-a.",
				"edge-b.example": "_INBOX_envoy._session_access_edge.edge-b%2Eexample.",
			}
			seeds := map[string]string{}
			var users []testnats.GrantedUser
			admit := func(name string, grant natsgrant.Permissions) {
				seed, public := testnats.User(t)
				seeds[name] = seed
				users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
			}
			for machine := range answers {
				grant := edge(t, machine, "PRIV")
				if row.shared {
					grant.Subscribe = append(slices.Clone(grant.Subscribe), "_INBOX_envoy._session_access.>")
				}
				admit(machine, grant)
			}
			admit("dispatch", natsgrant.Dispatch("access-dispatch"))
			admit("cluster", natsgrant.Listener("access-listener"))
			server := testnats.StartGranted(t, users...)
			admin := testnats.Connect(t, server.AdminURL)
			t.Cleanup(admin.Close)
			js, err := admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
			require.NoError(t, err)

			dispatch := privateProjectsClient(t, server.URL(), seeds["dispatch"], "dispatch")
			content := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{"title":"a private title"}`, PayloadSummary: "a private summary"}
			stop, err := bus.ServeDispatchSessionAccess(t.Context(), dispatch, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				switch {
				case request.Credential == nil || request.Credential.Person != "alice@example.com" || request.Item == nil:
					return bus.DispatchSessionAccessAnswer{}, nil
				case request.Item.EventID == "changed":
					return content, nil
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
			})
			require.NoError(t, err)
			t.Cleanup(stop)
			require.NoError(t, dispatch.Connection().Flush())
			ask := func(person, event string) bus.DispatchSessionAccessRequest {
				return bus.DispatchSessionAccessRequest{Session: "a-session-of-nobodys", Item: &contracts.Envelope{Source: "dispatch", EventID: event},
					Credential: &listenerwire.SessionCredential{Person: person, Projects: []string{"PRIV"}, Broker: true}}
			}
			cluster := bus.NewDispatchSessionAccess(privateProjectsClient(t, server.URL(), seeds["cluster"], "cluster"))

			for machine, own := range answers {
				attacker, refusals := streamNamesConnection(t, server.URL(), seeds[machine], machine, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix(machine)))
				forbidden := []string{
					bus.DispatchSessionAccessSubject, "_INBOX_envoy.>", "_INBOX_envoy.*.>", "_INBOX_envoy._session_access_edge.>", "_INBOX_envoy._session_access_edge.*.>",
				}
				for other, prefix := range answers {
					if other != machine {
						forbidden = append(forbidden, prefix+">", prefix+"answer")
					}
				}
				if !row.shared {
					forbidden = append(forbidden, "_INBOX_envoy._session_access.>", "_INBOX_envoy._session_access.answer")
				}
				for _, subject := range forbidden {
					_, err := attacker.SubscribeSync(subject)
					require.NoError(t, err)
					require.NoError(t, attacker.Flush())
					refused := testwait.Receive(t, machine+"'s refused subscription to "+subject, refusals)
					require.ErrorContains(t, refused, "Permissions Violation")
					require.ErrorContains(t, refused, `"`+subject+`"`)
				}
				if row.shared {
					stolen, err := attacker.SubscribeSync("_INBOX_envoy._session_access.>")
					require.NoError(t, err)
					require.NoError(t, attacker.Flush())
					answer, err := cluster.Request(testnats.Context(t), ask("alice@example.com", "changed"))
					require.NoError(t, err)
					require.Equal(t, content, answer)
					message, err := stolen.NextMsgWithContext(testnats.Context(t))
					require.NoError(t, err)
					require.Contains(t, string(message.Data), "a private title", "the shared prefix hands %s the cluster's answer", machine)
					continue
				}

				replies, err := attacker.SubscribeSync(own + ">")
				require.NoError(t, err)
				for _, question := range []struct{ person, event, answer string }{
					{"alice@example.com", "unchanged", `{"allowed":true,"settled":false}`},
					{"alice@example.com", "changed", `{"allowed":false,"settled":false,"part_hidden":true}`},
					{"bob@example.com", "changed", `{"allowed":false,"settled":false}`},
				} {
					body, err := json.Marshal(ask(question.person, question.event))
					require.NoError(t, err)
					require.NoError(t, attacker.PublishRequest(bus.DispatchSessionAccessSubject, own+"answer", body))
					message, err := replies.NextMsgWithContext(testnats.Context(t))
					require.NoError(t, err)
					require.JSONEq(t, question.answer, string(message.Data), "%s asks for %s about the event %s", machine, question.person, question.event)
				}
				answer, err := cluster.Request(testnats.Context(t), ask("alice@example.com", "changed"))
				require.NoError(t, err)
				require.Equal(t, content, answer, "a listener in the cluster keeps the content")
			}
		})
	}
}

func TestASessionAccessAnswerIsReadByItsOwnListenersAlone(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("access-session", []string{"edge-a", "edge-b.example"}, []string{"PRIV"})
	require.NoError(t, err)
	inCluster := []string{"Listener(", "ListenerHost(", "WebhookListener(", "WebhookListenerHost(", "Dispatch("}
	for name, grant := range grants {
		for _, row := range []struct {
			answer string
			reads  bool
		}{
			{"_INBOX_envoy._session_access_edge.edge-a.answer", name == "Edge(edge-a, PRIV)"},
			{"_INBOX_envoy._session_access_edge.edge-b%2Eexample.answer", name == "Edge(edge-b.example, PRIV)"},
			{"_INBOX_envoy._session_access_edge.edge-b.example.answer", false},
			{"_INBOX_envoy._session_access.answer", slices.ContainsFunc(inCluster, func(kind string) bool { return strings.HasPrefix(name, kind) })},
		} {
			require.Equal(t, row.reads, admits(grant.Subscribe, row.answer), "%s subscribes %s", name, row.answer)
			require.Equal(t, strings.HasPrefix(name, "Dispatch("), admits(grant.Publish, row.answer), "%s publishes %s", name, row.answer)
		}
		require.NotContains(t, grant.Subscribe, natsgrant.ReplyRoot+".>", "%s holds every reply under the root", name)
	}
}

func TestAnEdgeMachineIDNeverWidensItsSessionAccessAddress(t *testing.T) {
	t.Parallel()
	require.Contains(t, edge(t, "a.b", "PRIV").Subscribe, "_INBOX_envoy._session_access_edge.a%2Eb.>")
	for _, machine := range []string{"*", ">", "a.*", "a.>"} {
		grant, err := natsgrant.Edge(machine, []string{"PRIV"})
		require.Error(t, err, "Edge(%q)", machine)
		require.Empty(t, grant.Subscribe)
		prefix := bus.EdgeSessionAccessReplyPrefix(machine)
		require.Len(t, strings.Split(prefix, "."), 4, "%q spells one token in %q", machine, prefix)
		require.False(t, strings.ContainsAny(prefix, "*>"), "%q leaves a wildcard in %q", machine, prefix)
	}
}
