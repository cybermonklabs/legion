//go:build unix

package natsgrant_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func TestOnlyTheStorageLoginWritesListsAndNeitherBarrier(t *testing.T) {
	grants := map[string]natsgrant.Permissions{
		"listener": natsgrant.FamilyDeny(natsgrant.Listener("example-hub", storeWords), natsgrant.FamilyGrantListener),
		"dispatch": natsgrant.FamilyDeny(natsgrant.Dispatch("example-hub", storeWords), natsgrant.FamilyGrantDispatch),
		"store":    natsgrant.CatchupStore(),
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	grants["session"] = session
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	for name, grant := range grants {
		seed, public := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "LIST_RIGHTS", Subjects: []string{native.SessionListPrefix + ">", "$KV.envoy_presence.>", "$KV.envoy_session_records.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	for name := range grants {
		t.Run(name, func(t *testing.T) {
			var options []nats.Option
			if name == "store" {
				options = append(options, nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox))
			}
			conn, errs := intakeSeedConnection(t, server.URL(), seeds[name], options...)
			if name == "session" {
				subject := native.SessionListPrefix + "ses_a"
				intakePublishRefused(t, conn, errs, subject, name)
				_, err := js.GetLastMsg("LIST_RIGHTS", subject, nats.Context(testnats.Context(t)))
				require.ErrorIs(t, err, nats.ErrMsgNotFound)
				return
			}
			answer := publishAnswer(t, conn, errs, native.SessionListPrefix+"ses_"+name, name)
			if name == "store" {
				require.NotNil(t, answer)
				for _, subject := range []string{native.SessionListPrefix + "ses_a.other", "$KV.envoy_presence.hold.barrier", "$KV.envoy_session_records.hold.barrier"} {
					require.Nil(t, publishAnswer(t, conn, errs, subject, name), subject)
				}
			} else {
				require.Nil(t, answer, name)
			}
		})
	}
}

func TestTheReadServiceAnswersTheOperatorInItsOwnPart(t *testing.T) {
	t.Parallel()
	var users []testnats.GrantedUser
	var seeds []string
	for _, grant := range []natsgrant.Permissions{natsgrant.CatchupAnswer(), natsgrant.Operator(natsgrant.OperatorPhaseReleased)} {
		seed, public := testnats.User(t)
		seeds, users = append(seeds, seed), append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	service, refusals := intakeSeedConnection(t, server.URL(), seeds[0], nats.CustomInboxPrefix(natsgrant.CatchupAnswerInbox))
	for _, call := range natsgrant.CatchupOperatorCalls() {
		_, err := service.QueueSubscribe(call, natsgrant.CatchupQueue, func(msg *nats.Msg) { _ = msg.Respond([]byte(msg.Subject)) })
		require.NoError(t, err)
	}
	require.NoError(t, service.FlushWithContext(testnats.Context(t)))
	operator, errs := intakeSeedConnection(t, server.URL(), seeds[1], nats.CustomInboxPrefix(natsgrant.CatchupOperatorInbox))
	for _, call := range natsgrant.CatchupOperatorCalls() {
		answer := publishAnswer(t, operator, errs, call, "operator")
		require.NotNil(t, answer, "the hub refuses the operator %s", call)
		require.Equal(t, call, string(answer.Data))
	}
	require.Empty(t, refusals)
	intakePublishRefused(t, service, refusals, natsgrant.OperatorInbox+".other.1", "an answer")
}

func TestOnlyTheMoveToolAsksForTheEndOfAnySession(t *testing.T) {
	t.Parallel()
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{
		"service": natsgrant.CatchupAnswer(), "tool": natsgrant.SessionMove(), "session": session,
		"listener": natsgrant.Listener("example-hub", storeWords), "dispatch": natsgrant.Dispatch("example-hub", storeWords),
	}
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	for name, grant := range grants {
		seed, public := testnats.User(t)
		seeds[name], users = seed, append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	}
	server := testnats.StartGranted(t, users...)
	service, refusals := intakeSeedConnection(t, server.URL(), seeds["service"], nats.CustomInboxPrefix(natsgrant.CatchupAnswerInbox))
	_, err = service.QueueSubscribe(native.CatchupMoveEndPrefix+"*", natsgrant.CatchupQueue, func(msg *nats.Msg) { _ = msg.Respond([]byte(msg.Subject)) })
	require.NoError(t, err)
	require.NoError(t, service.FlushWithContext(testnats.Context(t)))
	subject, err := native.CatchupMoveEndSubject("ses_a")
	require.NoError(t, err)
	tool, errs := intakeSeedConnection(t, server.URL(), seeds["tool"], nats.CustomInboxPrefix(natsgrant.CatchupSessionMoveInbox))
	answer := publishAnswer(t, tool, errs, subject, "tool")
	require.NotNil(t, answer, "the hub refuses the tool")
	require.Equal(t, subject, string(answer.Data))
	require.Empty(t, refusals)
	for _, name := range []string{"session", "listener", "dispatch"} {
		conn, errs := intakeSeedConnection(t, server.URL(), seeds[name])
		intakePublishRefused(t, conn, errs, subject, name)
	}
	intakePublishRefused(t, service, refusals, natsgrant.SessionMoveInbox+".other.1", "an answer")
}
