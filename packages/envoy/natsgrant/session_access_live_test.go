//go:build unix

package natsgrant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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
		testnats.GrantedUser{Public: listenerKey, Grant: streamNamesServerGrant(natsgrant.Listener("access-listener", storeWords))},
		testnats.GrantedUser{Public: dispatchKey, Grant: streamNamesServerGrant(natsgrant.Dispatch("access-dispatch", storeWords))},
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

var edgeAccessMachines = map[string]struct{ asks, answers string }{
	"edge-a":         {"dispatch.session-access.edge.edge-a.v1", "_INBOX_envoy._session_access_edge.edge-a."},
	"edge-b.example": {"dispatch.session-access.edge.edge-b%2Eexample.v1", "_INBOX_envoy._session_access_edge.edge-b%2Eexample."},
}

type edgeAccessHub struct {
	uri      string
	seeds    map[string]string
	admin    *natsgo.Conn
	dispatch *bus.Client
	cluster  *bus.DispatchSessionAccess
}

func newEdgeAccessHub(t *testing.T, widen func(*natsgrant.Permissions), handle func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error)) edgeAccessHub {
	t.Helper()
	hub := edgeAccessHub{seeds: map[string]string{}}
	var users []testnats.GrantedUser
	admit := func(name string, grant natsgrant.Permissions) {
		seed, public := testnats.User(t)
		hub.seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	for machine := range edgeAccessMachines {
		grant := edge(t, machine, "PRIV")
		grant.Publish, grant.Subscribe = slices.Clone(grant.Publish), slices.Clone(grant.Subscribe)
		widen(&grant)
		admit(machine, grant)
	}
	admit("dispatch", natsgrant.Dispatch("access-dispatch", storeWords))
	admit("cluster", natsgrant.Listener("access-listener", storeWords))
	server := testnats.StartGranted(t, users...)
	hub.uri, hub.admin = server.URL(), testnats.Connect(t, server.AdminURL)
	t.Cleanup(hub.admin.Close)
	js, err := hub.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	hub.dispatch = privateProjectsClient(t, hub.uri, hub.seeds["dispatch"], "dispatch")
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), hub.dispatch, handle)
	require.NoError(t, err)
	t.Cleanup(stop)
	require.NoError(t, hub.dispatch.Connection().Flush())
	hub.cluster = bus.NewDispatchSessionAccess(privateProjectsClient(t, hub.uri, hub.seeds["cluster"], "cluster"))
	return hub
}

func (hub edgeAccessHub) attack(t *testing.T, machine string) (*natsgo.Conn, <-chan error) {
	t.Helper()
	return streamNamesConnection(t, hub.uri, hub.seeds[machine], machine, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix(machine)))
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
			content := bus.DispatchSessionAccessAnswer{Allowed: true, Payload: `{"title":"a private title"}`, PayloadSummary: "a private summary"}
			hub := newEdgeAccessHub(t, func(grant *natsgrant.Permissions) {
				if row.shared {
					grant.Subscribe = append(grant.Subscribe, "_INBOX_envoy._session_access.>")
				}
			}, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				switch {
				case request.Credential == nil || request.Credential.Person != "alice@example.com" || request.Item == nil:
					return bus.DispatchSessionAccessAnswer{}, nil
				case request.Item.EventID == "changed":
					return content, nil
				}
				return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
			})
			ask := func(person, event string) bus.DispatchSessionAccessRequest {
				return bus.DispatchSessionAccessRequest{Session: "a-session-of-nobodys", Item: &contracts.Envelope{Source: "dispatch", EventID: event},
					Credential: &listenerwire.SessionCredential{Person: person, Projects: []string{"PRIV"}, Broker: true}}
			}

			for machine, own := range edgeAccessMachines {
				attacker, refusals := hub.attack(t, machine)
				forbidden := []string{
					"dispatch.session-access.v1", "dispatch.session-access.>", own.asks,
					"_INBOX_envoy.>", "_INBOX_envoy.*.>", "_INBOX_envoy._session_access_edge.>", "_INBOX_envoy._session_access_edge.*.>",
				}
				for other, names := range edgeAccessMachines {
					if other != machine {
						forbidden = append(forbidden, names.asks, names.answers+">", names.answers+"answer")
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
					answer, err := hub.cluster.Request(testnats.Context(t), ask("alice@example.com", "changed"))
					require.NoError(t, err)
					require.Equal(t, content, answer)
					message, err := stolen.NextMsgWithContext(testnats.Context(t))
					require.NoError(t, err)
					require.Contains(t, string(message.Data), "a private title", "the shared prefix hands %s the cluster's answer", machine)
					continue
				}

				replies, err := attacker.SubscribeSync(own.answers + ">")
				require.NoError(t, err)
				for _, question := range []struct{ person, event, answer string }{
					{"alice@example.com", "unchanged", `{"allowed":true,"settled":false}`},
					{"alice@example.com", "changed", `{"allowed":false,"settled":false,"part_hidden":true}`},
					{"bob@example.com", "changed", `{"allowed":false,"settled":false}`},
				} {
					body, err := json.Marshal(ask(question.person, question.event))
					require.NoError(t, err)
					require.NoError(t, attacker.PublishRequest(own.asks, own.answers+"answer", body))
					message, err := replies.NextMsgWithContext(testnats.Context(t))
					require.NoError(t, err)
					require.JSONEq(t, question.answer, string(message.Data), "%s asks for %s about the event %s", machine, question.person, question.event)
				}
				answer, err := hub.cluster.Request(testnats.Context(t), ask("alice@example.com", "changed"))
				require.NoError(t, err)
				require.Equal(t, content, answer, "a listener in the cluster keeps the content")
			}
		})
	}
}

// The administrator subscribes each target, since the server starts a push consumer only once a client subscribes its
// deliver subject to the letter.
// shared gives the two edges back the subject that the listeners in the cluster ask on.
func TestABrokenInEdgeReportsASessionsUseAsItselfAlone(t *testing.T) {
	t.Parallel()
	const clusterAsks, clusterAnswers = "dispatch.session-access.v1", "_INBOX_envoy._session_access."
	for _, row := range []struct {
		name   string
		shared bool
	}{{"under its own grant", false}, {"control: with the cluster's subject in its grant", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			type use struct {
				session string
				atEdge  bool
			}
			recorded := make(chan use, 64)
			hub := newEdgeAccessHub(t, func(grant *natsgrant.Permissions) {
				if row.shared {
					grant.Publish = append(grant.Publish, clusterAsks)
				}
			}, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
				recorded <- use{request.Session, request.AtEdge}
				return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, PayloadSummary: "a private summary"}, nil
			})
			adminJS, err := hub.admin.JetStream(testnats.MaxWait(t))
			require.NoError(t, err)
			watched, err := hub.admin.SubscribeSync(">")
			require.NoError(t, err)
			require.NoError(t, hub.admin.Flush())
			report := func(session string) []byte {
				body, err := json.Marshal(bus.DispatchSessionAccessRequest{Session: session,
					Credential: &listenerwire.SessionCredential{Person: "alice@example.com", Projects: []string{"PRIV"}, Broker: true}})
				require.NoError(t, err)
				return body
			}
			nextUse := func() use { return testwait.Receive(t, "a use that Dispatch records", recorded) }

			for machine, own := range edgeAccessMachines {
				attacker, refusals := hub.attack(t, machine)
				if row.shared {
					require.NoError(t, attacker.PublishRequest(clusterAsks, clusterAnswers+"forged", report("a-session-of-another")))
					require.Equal(t, use{"a-session-of-another", false}, nextUse(), "with the cluster's subject %s reports as a listener in the cluster", machine)
					continue
				}
				foreign := []string{clusterAsks}
				wrong := []string{"", "_INBOX.x", clusterAnswers + "forged", natsgrant.EdgeInboxPrefix(machine) + ".forged"}
				for other, names := range edgeAccessMachines {
					if other != machine {
						foreign = append(foreign, names.asks)
						wrong = append(wrong, names.answers+"forged")
					}
				}
				for _, subject := range foreign {
					require.NoError(t, attacker.PublishRequest(subject, own.answers+"forged", report("a-session-of-another")))
					require.NoError(t, attacker.Flush())
					refused := testwait.Receive(t, machine+"'s refused report on "+subject, refusals)
					require.ErrorContains(t, refused, "Permissions Violation for Publish")
					require.ErrorContains(t, refused, `"`+subject+`"`)
				}
				for _, reply := range wrong {
					require.NoError(t, attacker.PublishMsg(&natsgo.Msg{Subject: own.asks, Reply: reply, Data: report("asked for " + reply)}))
				}

				edgeJS, err := attacker.JetStream(testnats.MaxWait(t))
				require.NoError(t, err)
				for index, target := range append(slices.Clone(foreign), own.asks) {
					literal, err := hub.admin.SubscribeSync(target)
					require.NoError(t, err)
					require.NoError(t, hub.admin.Flush())
					stored := fmt.Sprintf("notifications.agent.forged-%s-%d", bus.ListenerSpelling(machine), index)
					_, err = edgeJS.Publish(stored, report("stored for "+target))
					require.NoError(t, err, "%s stores a message on an agent's subject", machine)
					reached := hub.dispatch.Connection().Stats().InMsgs
					name := fmt.Sprintf("forged-%s-%d", bus.ListenerSpelling(machine), index)
					_, err = edgeJS.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Name: name, FilterSubject: stored, DeliverSubject: target, AckPolicy: natsgo.AckNonePolicy})
					require.NoError(t, err, "%s has the server deliver on %s", machine, target)
					delivered, err := literal.NextMsgWithContext(testnats.Context(t))
					require.NoError(t, err)
					require.Equal(t, stored, delivered.Subject, "the delivery on %s carries its stream subject", target)
					require.True(t, strings.HasPrefix(delivered.Reply, "$JS.ACK."), "the delivery on %s names the reply %q", target, delivered.Reply)
					testwait.Until(t, "the delivery on "+target+" to reach Dispatch", func() (uint64, bool) {
						now := hub.dispatch.Connection().Stats().InMsgs
						return now, now > reached
					})
					require.NoError(t, adminJS.DeleteConsumer(bus.Stream, name))
					require.NoError(t, literal.Unsubscribe())
				}

				honest, err := bus.Connect([]string{hub.uri}, bus.WithName(machine), bus.WithEnvironment(testnats.SeedOnly(hub.seeds[machine])),
					bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads())
				require.NoError(t, err)
				t.Cleanup(honest.Close)
				answer, err := bus.NewEdgeDispatchSessionAccess(honest, machine).Request(testnats.Context(t), bus.DispatchSessionAccessRequest{Session: "its-own-session"})
				require.NoError(t, err)
				require.Equal(t, bus.DispatchSessionAccessAnswer{Settled: true, PartHidden: true}, answer, "%s gets the verdict form", machine)
				require.Equal(t, use{"its-own-session", true}, nextUse(), "%s's own report is the first that Dispatch records", machine)
				require.Empty(t, recorded)

				require.NoError(t, hub.dispatch.Connection().Flush())
				require.NoError(t, hub.admin.Flush())
				for {
					message, err := watched.NextMsg(time.Millisecond)
					if err != nil {
						break
					}
					require.NotContains(t, wrong, message.Subject, "Dispatch answers %s at an address that is not its own: %s", machine, message.Data)
				}
			}
			answer, err := hub.cluster.Request(testnats.Context(t), bus.DispatchSessionAccessRequest{Session: "a-session-in-the-cluster"})
			require.NoError(t, err)
			require.Equal(t, bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, PayloadSummary: "a private summary"}, answer)
			require.Equal(t, use{"a-session-in-the-cluster", false}, nextUse())
		})
	}
}

func TestSessionAccessSubjectsAreHeldByTheirOwnListenersAlone(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("access-session", []string{"edge-a", "edge-b.example"}, []string{"PRIV"}, storeWords, tableDaemonAccount)
	require.NoError(t, err)
	holds := func(entries []string, subject string) bool {
		return slices.ContainsFunc(entries, func(entry string) bool { return bus.SubjectContains(strings.Fields(entry)[0], subject) })
	}
	for name, grant := range grants {
		dispatch := strings.HasPrefix(name, "Dispatch(")
		inCluster := slices.ContainsFunc([]string{"Listener(", "ListenerHost(", "WebhookListener(", "WebhookListenerHost(", "Dispatch("},
			func(kind string) bool { return strings.HasPrefix(name, kind) })
		for _, row := range []struct {
			asks, answers string
			holder        bool
		}{
			{"dispatch.session-access.edge.edge-a.v1", "_INBOX_envoy._session_access_edge.edge-a.answer", name == "Edge(edge-a, PRIV)"},
			{"dispatch.session-access.edge.edge-b%2Eexample.v1", "_INBOX_envoy._session_access_edge.edge-b%2Eexample.answer", name == "Edge(edge-b.example, PRIV)"},
			{"dispatch.session-access.edge.edge-b.example.v1", "_INBOX_envoy._session_access_edge.edge-b.example.answer", false},
			{"dispatch.session-access.v1", "_INBOX_envoy._session_access.answer", inCluster},
		} {
			require.Equal(t, row.holder, holds(grant.Publish, row.asks), "%s publishes %s", name, row.asks)
			require.Equal(t, dispatch, holds(grant.Subscribe, row.asks), "%s subscribes %s", name, row.asks)
			require.Equal(t, row.holder, holds(grant.Subscribe, row.answers), "%s subscribes %s", name, row.answers)
			require.Equal(t, dispatch, holds(grant.Publish, row.answers), "%s publishes %s", name, row.answers)
		}
		const privacyAnswer = "_INBOX_envoy._privacy_answer.answer"
		require.Equal(t, inCluster || strings.HasPrefix(name, "DispatchListener("), holds(grant.Subscribe, privacyAnswer), "%s subscribes %s", name, privacyAnswer)
		require.False(t, holds(grant.Publish, privacyAnswer), "%s publishes %s", name, privacyAnswer)
		require.NotContains(t, grant.Subscribe, natsgrant.ReplyRoot+".>", "%s holds every reply under the root", name)
	}
}

func TestAnEdgeMachineIDNeverWidensItsSessionAccessSubjects(t *testing.T) {
	t.Parallel()
	dotted := edge(t, "a.b", "PRIV")
	require.Contains(t, dotted.Subscribe, "_INBOX_envoy._session_access_edge.a%2Eb.>")
	require.Contains(t, dotted.Publish, "dispatch.session-access.edge.a%2Eb.v1")
	for _, machine := range []string{"*", ">", "a.*", "a.>"} {
		grant, err := natsgrant.Edge(machine, []string{"PRIV"})
		require.Error(t, err, "Edge(%q)", machine)
		require.Equal(t, natsgrant.Permissions{}, grant)
		for _, name := range []struct {
			spelled string
			tokens  int
		}{{bus.EdgeSessionAccessReplyPrefix(machine), 4}, {bus.EdgeSessionAccessSubject(machine), 5}} {
			require.Len(t, strings.Split(name.spelled, "."), name.tokens, "%q spells one token in %q", machine, name.spelled)
			require.False(t, strings.ContainsAny(name.spelled, "*>"), "%q leaves a wildcard in %q", machine, name.spelled)
		}
	}
}
