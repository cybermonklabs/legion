//go:build unix

package natsgrant_test

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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
