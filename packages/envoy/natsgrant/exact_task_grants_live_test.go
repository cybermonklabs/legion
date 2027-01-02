//go:build natslive

package natsgrant_test

import (
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestExactTaskGrantsKeepTheOfferAndSettlementFromSharedSessions(t *testing.T) {
	const target = "exact-task-session"
	const project = "PRIV"
	const machine = "edge-own"
	settle := "$KV." + bus.TaskClaimsBucket + "." + project + "." + strings.Repeat("0", 64)
	ownGrant, err := natsgrant.Edge(machine, []string{project})
	require.NoError(t, err)
	foreignGrant, err := natsgrant.Edge("edge-foreign", []string{"OTHER"})
	require.NoError(t, err)
	sessionGrant, err := natsgrant.Session(target)
	require.NoError(t, err)
	grants := []natsgrant.Permissions{natsgrant.Listener("test-hub", storeWords), ownGrant, foreignGrant, natsgrant.Host("legacy-host"), sessionGrant}
	users := make([]testnats.StaticUser, len(grants))
	seeds := make([]string, len(grants))
	for i, grant := range grants {
		seed, key := testnats.User(t)
		users[i] = testnats.StaticUser{NKey: key, Publish: grant.Publish, Subscribe: grant.Subscribe}
		seeds[i] = seed
	}
	auditSeed, auditKey := testnats.User(t)
	users = append(users, testnats.StaticUser{
		NKey: auditKey, Publish: []string{"example.unused"}, Subscribe: []string{settle},
	})
	_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(users...), []string{"-js"}, false)
	hub, _ := grantedConnection(t, uri, seeds[0])
	own, ownErrors := grantedConnection(t, uri, seeds[1])
	audit, _ := grantedConnection(t, uri, auditSeed)
	ctx := testnats.Context(t)
	wake := listenerwire.TaskSubjectPrefix + target
	offer := listenerwire.TaskOfferPrefix + project + ".test-offer"
	reply := listenerwire.TaskOfferReplyPrefix + project + "." + bus.ListenerSpelling(machine) + ".test-nonce"
	const wakeBody = `{"task_id":"agent-task-test"}`
	const privateBody = "the server-only task body"

	answers, err := own.SubscribeSync(reply)
	require.NoError(t, err)
	requests, err := hub.SubscribeSync(offer)
	require.NoError(t, err)
	writes, err := audit.SubscribeSync(settle)
	require.NoError(t, err)
	require.NoError(t, own.FlushWithContext(ctx))
	require.NoError(t, hub.FlushWithContext(ctx))
	require.NoError(t, audit.FlushWithContext(ctx))
	require.NoError(t, own.PublishRequest(offer, reply, nil))
	request := nextMsg(t, requests, "the owning project's request for the task")
	require.Empty(t, request.Data)
	require.Equal(t, reply, request.Reply)
	require.NoError(t, request.Respond([]byte(privateBody)))
	require.Equal(t, privateBody, string(nextMsg(t, answers, "the task body at the owning edge").Data))
	require.NoError(t, own.Publish(settle, []byte("settlement marker")))
	require.Equal(t, "settlement marker", string(nextMsg(t, writes, "the owning edge's settlement write").Data))

	for _, client := range []struct {
		name string
		seed string
	}{
		{"legacy shared host", seeds[3]},
		{"exact session", seeds[4]},
		{"foreign project edge", seeds[2]},
	} {
		t.Run(client.name, func(t *testing.T) {
			conn, errs := grantedConnection(t, uri, client.seed)
			wakes, err := conn.SubscribeSync(wake)
			require.NoError(t, err)
			require.NoError(t, conn.FlushWithContext(ctx))
			require.NoError(t, hub.Publish(wake, []byte(wakeBody)))
			seen := nextMsg(t, wakes, "the shared opaque wake")
			require.Equal(t, wakeBody, string(seen.Data))
			require.Empty(t, seen.Reply)
			for _, subject := range []string{offer, reply} {
				leaked := make(chan *natsgo.Msg, 1)
				probe, err := conn.ChanSubscribe(subject, leaked)
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(ctx))
				require.NoError(t, hub.Publish(subject, []byte(privateBody)))
				require.NoError(t, hub.FlushWithContext(ctx))
				select {
				case message := <-leaked:
					t.Fatalf("the %s received a private offer frame on %s: %q", client.name, subject, message.Data)
				case err := <-errs:
					require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
					require.Contains(t, err.Error(), `Subscription to "`+subject+`"`)
				case <-ctx.Done():
					t.Fatalf("the %s saw neither a frame nor a refusal on %s", client.name, subject)
				}
				require.NoError(t, probe.Unsubscribe())
			}
			for _, subject := range []string{offer, reply, settle} {
				require.NoError(t, conn.Publish(subject, []byte("forbidden marker")))
				require.NoError(t, conn.FlushWithContext(ctx))
				refusedNaming(t, errs, `Publish to "`+subject+`"`)
			}
		})
	}
	otherMachineReply := listenerwire.TaskOfferReplyPrefix + project + ".other-machine.test-nonce"
	_, err = own.SubscribeSync(otherMachineReply)
	require.NoError(t, err)
	require.NoError(t, own.FlushWithContext(ctx))
	refusedNaming(t, ownErrors, `Subscription to "`+otherMachineReply+`"`)
}
