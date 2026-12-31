//go:build unix

package natsgrant_test

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestSessionUseFloorAndEdgeWaitingGrants(t *testing.T) {
	t.Parallel()
	grants, err := natsgrant.Grants("waiting-session", []string{"edge-a", "edge-b.example"}, []string{"PRIV"}, storeWords, tableDaemonAccount)
	require.NoError(t, err)
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	for name, grant := range grants {
		seed, public := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	for name := range grants {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			conn, refusals := streamNamesConnection(t, server.URL(), seeds[name], name)
			dispatch := strings.HasPrefix(name, "Dispatch(")
			cluster := slices.ContainsFunc([]string{"Listener(", "ListenerHost(", "WebhookListener(", "WebhookListenerHost("}, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
			publishes := map[string]bool{
				"$KV.envoy_privacy_answer.session_use_floor":       dispatch,
				"$KV.envoy_privacy_answer.session_use_floor.extra": false,
				"$KV.envoy_privacy_answer.other":                   false,
				"_INBOX_envoy._session_use_floor.answer":           false,
			}
			subscribes := map[string]bool{
				"_INBOX_envoy._session_use_floor.>": dispatch,
				"envoy.waiting.edge.*.v1":           false,
				"_INBOX_envoy._waiting_edge.>":      false,
			}
			for _, machine := range []struct{ id, token string }{{"edge-a", "edge-a"}, {"edge-b.example", "edge-b%2Eexample"}} {
				own := name == "Edge("+machine.id+", PRIV)"
				request := "envoy.waiting.edge." + machine.token + ".v1"
				replies := "_INBOX_envoy._waiting_edge." + machine.token + ".>"
				publishes[request] = own
				publishes[strings.TrimSuffix(replies, ">")+"answer"] = cluster
				subscribes[replies] = own
			}
			publishes["envoy.waiting.edge.edge-b.example.v1"] = false
			for subject, admitted := range publishes {
				t.Run("publish "+subject, func(t *testing.T) {
					before := conn.LastError()
					require.NoError(t, conn.Publish(subject, []byte("x")))
					require.NoError(t, conn.Flush())
					if admitted {
						require.Equal(t, before, conn.LastError())
					} else {
						require.ErrorContains(t, testwait.Receive(t, "the refused publication", refusals), fmt.Sprintf("Publish to %q", subject))
					}
				})
			}
			for subject, admitted := range subscribes {
				t.Run("subscribe "+subject, func(t *testing.T) {
					before := conn.LastError()
					_, err := conn.SubscribeSync(subject)
					require.NoError(t, err)
					require.NoError(t, conn.Flush())
					if admitted {
						require.Equal(t, before, conn.LastError())
					} else {
						require.ErrorContains(t, testwait.Receive(t, "the refused subscription", refusals), fmt.Sprintf("Subscription to %q", subject))
					}
				})
			}
			for _, queue := range []string{"envoy-waiting-edge", "another-queue"} {
				t.Run("queue "+queue, func(t *testing.T) {
					before := conn.LastError()
					_, err := conn.QueueSubscribeSync("envoy.waiting.edge.*.v1", queue)
					require.NoError(t, err)
					require.NoError(t, conn.Flush())
					if cluster && queue == "envoy-waiting-edge" {
						require.Equal(t, before, conn.LastError())
					} else {
						require.ErrorContains(t, testwait.Receive(t, "the refused queue subscription", refusals), "Subscription to")
					}
				})
			}
		})
	}
}

func TestDispatchWritesAndReadsTheSessionUseFloorOnItsOwnReplyPrefix(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(natsgrant.Dispatch("floor-dispatch", storeWords))})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	conn, err := testnats.ConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix(strings.TrimSuffix(bus.SessionUseFloorReplyPrefix, ".")))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	writer, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	const stream = "KV_" + bus.PrivacyAnswerBucket
	const subject = "$KV." + bus.PrivacyAnswerBucket + "." + bus.SessionUseFloorKey
	info, err := writer.StreamInfo(stream)
	require.NoError(t, err)
	require.Equal(t, stream, info.Config.Name)
	putAt := func(expected uint64, text string) (*natsgo.PubAck, error) {
		msg := natsgo.NewMsg(subject)
		msg.Header.Set(natsgo.ExpectedLastSubjSeqHdr, strconv.FormatUint(expected, 10))
		msg.Data = []byte(text)
		return writer.PublishMsg(msg)
	}
	const firstText = "first floor value"
	first, err := putAt(0, firstText)
	require.NoError(t, err)
	stored, err := writer.GetLastMsg(stream, subject)
	require.NoError(t, err)
	require.Equal(t, first.Sequence, stored.Sequence)
	require.Equal(t, firstText, string(stored.Data))
	const nextText = "next floor value"
	next, err := putAt(first.Sequence, nextText)
	require.NoError(t, err)
	require.Greater(t, next.Sequence, first.Sequence)
	_, err = putAt(first.Sequence, firstText)
	var apiErr *natsgo.APIError
	require.True(t, errors.As(err, &apiErr) && apiErr.ErrorCode == natsgo.JSErrCodeStreamWrongLastSequence, "stale floor CAS error = %v", err)
	stored, err = writer.GetLastMsg(stream, subject)
	require.NoError(t, err)
	require.Equal(t, next.Sequence, stored.Sequence)
	require.Equal(t, nextText, string(stored.Data))
}

func TestAnotherUserWritesTheSessionUseFloorOnlyWithTheFloorsGrants(t *testing.T) {
	t.Parallel()
	const machine = "floor-machine"
	const floor = "$KV." + bus.PrivacyAnswerBucket + "." + bus.SessionUseFloorKey
	const answers = bus.SessionUseFloorReplyPrefix + "answer"
	session, err := natsgrant.Session("floor-session")
	require.NoError(t, err)
	outsiders := map[string]natsgrant.Permissions{
		"listener": natsgrant.Listener(machine, storeWords), "host": natsgrant.Host(machine), "edge": edge(t, "floor-edge", "PRIV"), "session": session,
	}
	grants := map[string]natsgrant.Permissions{}
	for name, own := range outsiders {
		grants[name] = own
		grants[name+" with the floor's grants"] = natsgrant.Permissions{
			Publish: slices.Concat(own.Publish, []string{floor}), Subscribe: slices.Concat(own.Subscribe, []string{bus.SessionUseFloorReplyPrefix + ">"}),
			PublishDeny: own.PublishDeny, SubscribeDeny: own.SubscribeDeny,
		}
	}
	hub := newWaitingHub(t, grants)
	_, err = hub.admin.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.PrivacyAnswerBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	for name := range outsiders {
		t.Run(name, func(t *testing.T) {
			conn := hub.connect(t, name)
			requireAdmitted(t, conn, false, fmt.Sprintf("Subscription to %q", answers), func() error { _, err := conn.SubscribeSync(answers); return err })
			requireAdmitted(t, conn, false, fmt.Sprintf("Publish to %q", floor), func() error { return conn.PublishRequest(floor, answers, []byte(name)) })
		})
		t.Run("control: "+name+" with the floor's grants", func(t *testing.T) {
			conn := hub.connect(t, name+" with the floor's grants")
			replies, err := conn.SubscribeSync(answers)
			require.NoError(t, err)
			require.NoError(t, conn.PublishRequest(floor, answers, []byte(name)))
			answer, err := replies.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err)
			require.Contains(t, string(answer.Data), `"stream":"KV_`+bus.PrivacyAnswerBucket+`"`)
			held, err := hub.admin.GetLastMsg("KV_"+bus.PrivacyAnswerBucket, floor)
			require.NoError(t, err)
			require.Equal(t, name, string(held.Data))
		})
	}
}

func TestAnEdgeMachineIDNeverWidensItsWaitingHandoffSubjects(t *testing.T) {
	t.Parallel()
	dotted := edge(t, "a.b", "PRIV")
	require.Contains(t, dotted.Publish, "envoy.waiting.edge.a%2Eb.v1")
	require.Contains(t, dotted.Subscribe, "_INBOX_envoy._waiting_edge.a%2Eb.>")
	for _, machine := range []string{"*", ">", "a.*", "a.>"} {
		grant, err := natsgrant.Edge(machine, []string{"PRIV"})
		require.Error(t, err, "Edge(%q)", machine)
		require.Equal(t, natsgrant.Permissions{}, grant)
		for _, name := range []struct {
			spelled string
			tokens  int
		}{{bus.EdgeWaitingMachineReplyPrefix(machine), 4}, {bus.EdgeWaitingSubject(machine), 5}} {
			require.Len(t, strings.Split(name.spelled, "."), name.tokens, "%q spells one token in %q", machine, name.spelled)
			require.False(t, strings.ContainsAny(name.spelled, "*>"), "%q leaves a wildcard in %q", machine, name.spelled)
		}
	}
}
