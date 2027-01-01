//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	nats "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	copyWaitStream = "ENVOY_CI_COPIES"
	copyWaitFilter = "envoy.ci.copies.acme.repo.check_run.completed"
	copyWaitBody   = `{"check_run":{"id":7}}`
)

func copyWaitCreate(name, filter string) map[string]any {
	return map[string]any{"stream_name": copyWaitStream, "config": nats.ConsumerConfig{
		Name: name, FilterSubject: filter, AckPolicy: nats.AckNonePolicy, DeliverPolicy: nats.DeliverAllPolicy,
		MemoryStorage: true, InactiveThreshold: time.Minute,
	}}
}

// The event wait of a ci subject reads the CI copy stream through a consumer of its own: a listener's grant, as the
// auth service issues it, takes that consumer's filtered create, read, pull and delete, and nothing wider: no create
// without a filter or with one outside the stream's subjects, no call on Dispatch's consumer, and no consumer of the
// receipt stream. Edge, host, Dispatch and session grants take none of it.
func TestTheEventWaitsCopyConsumerIsAListenersAndNothingWider(t *testing.T) {
	t.Parallel()
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"hub-a"})
	require.NoError(t, err)
	edge, err := natsgrant.Edge("hub-a", []string{"INFRA"})
	require.NoError(t, err)
	session, err := natsgrant.Session("ses_copy_wait")
	require.NoError(t, err)
	listener := natsgrant.Listener("hub-a", storeWords)
	wider := listener
	wider.Publish = append(slices.Clone(listener.Publish), "$JS.API.CONSUMER.CREATE."+copyWaitStream+".>")
	users := []struct {
		name    string
		grant   natsgrant.Permissions
		inbox   string
		allowed bool
	}{
		{"listener", pc.Deny(listener, natsgrant.SessionListenerOwner("hub-a")), "", true},
		{"edge", pc.Deny(edge, natsgrant.ListenerPairOwner("hub-a")), natsgrant.EdgeInboxPrefix("hub-a"), false},
		{"host", natsgrant.Host("hub-a"), "", false},
		{"dispatch", natsgrant.Dispatch("hub-a", storeWords), "", false},
		{"session", session, "", false},
		{"control: a grant with every create on the stream", wider, "", true},
	}
	seeds := make([]string, len(users))
	grants := make([]testnats.GrantedUser, len(users))
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i] = seed
		grants[i] = testnats.GrantedUser{Public: public, Grant: intakeTestGrant(user.grant)}
	}
	server := testnats.StartGranted(t, grants...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for _, stream := range []nats.StreamConfig{
		{Name: copyWaitStream, Subjects: []string{"envoy.ci.copies.>"}},
		{Name: "ENVOY_CI_RECEIPTS", Subjects: []string{"envoy.ci.receipts.>"}},
	} {
		_, err := js.AddStream(&stream)
		require.NoError(t, err)
	}
	_, err = js.Publish(copyWaitFilter, []byte(copyWaitBody))
	require.NoError(t, err)
	_, err = js.AddConsumer(copyWaitStream, &nats.ConsumerConfig{Durable: "dispatch-ci", AckPolicy: nats.AckExplicitPolicy, FilterSubject: "envoy.ci.copies.>"})
	require.NoError(t, err)

	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			var opts []nats.Option
			if user.inbox != "" {
				opts = append(opts, nats.CustomInboxPrefix(user.inbox))
			}
			conn, refusals := intakeSeedConnection(t, server.URL(), seeds[i], opts...)
			name := "event-wait-" + strings.ReplaceAll(strings.Fields(user.name)[0], ":", "")
			create := "$JS.API.CONSUMER.CREATE." + copyWaitStream + "." + name + "." + copyWaitFilter
			if !user.allowed {
				body, err := json.Marshal(copyWaitCreate(name, copyWaitFilter))
				require.NoError(t, err)
				require.NoError(t, conn.Publish(create, body))
				require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
				refusal := testwait.Receive(t, "the refusal of the create", refusals)
				require.ErrorIs(t, refusal, nats.ErrPermissionViolation)
				require.Contains(t, refusal.Error(), `Publish to "`+create+`"`)
				return
			}
			if strings.HasPrefix(user.name, "control") {
				// The wider grant takes a create without a filter, which the checks below must refuse to the others.
				protectedServerAPI(t, conn, "$JS.API.CONSUMER.CREATE."+copyWaitStream+"."+name, copyWaitCreate(name, copyWaitFilter))
				protectedServerAPI(t, admin, "$JS.API.CONSUMER.DELETE."+copyWaitStream+"."+name, nil)
				return
			}
			protectedServerAPI(t, conn, create, copyWaitCreate(name, copyWaitFilter))
			var info struct {
				Name   string
				Config struct {
					FilterSubject string `json:"filter_subject"`
				}
			}
			answer := protectedServerRequest(t, conn, "$JS.API.CONSUMER.INFO."+copyWaitStream+"."+name, nil)
			require.NoError(t, json.Unmarshal(answer.Data, &info), "%s", answer.Data)
			require.Equal(t, name, info.Name, "%s", answer.Data)
			require.Equal(t, copyWaitFilter, info.Config.FilterSubject, "%s", answer.Data)
			copied := protectedServerRequest(t, conn, "$JS.API.CONSUMER.MSG.NEXT."+copyWaitStream+"."+name, map[string]any{"batch": 1})
			require.Empty(t, copied.Header.Get("Status"), "%s", copied.Header)
			require.Equal(t, copyWaitBody, string(copied.Data))
			protectedServerAPI(t, conn, "$JS.API.CONSUMER.DELETE."+copyWaitStream+"."+name, nil)

			for _, refused := range []struct {
				subject string
				body    any
			}{
				{"$JS.API.CONSUMER.CREATE." + copyWaitStream + "." + name, copyWaitCreate(name, copyWaitFilter)},
				{"$JS.API.CONSUMER.CREATE." + copyWaitStream, copyWaitCreate("", copyWaitFilter)},
				{"$JS.API.CONSUMER.DURABLE.CREATE." + copyWaitStream + "." + name, copyWaitCreate(name, copyWaitFilter)},
				{"$JS.API.CONSUMER.CREATE." + copyWaitStream + "." + name + ".notifications.github.acme.repo.ci.check_run.completed",
					copyWaitCreate(name, "notifications.github.acme.repo.ci.check_run.completed")},
				{"$JS.API.CONSUMER.CREATE." + copyWaitStream + ".dispatch-ci." + copyWaitFilter, copyWaitCreate("dispatch-ci", copyWaitFilter)},
				{"$JS.API.CONSUMER.MSG.NEXT." + copyWaitStream + ".dispatch-ci", map[string]any{"batch": 1, "no_wait": true}},
				{"$JS.API.CONSUMER.DELETE." + copyWaitStream + ".dispatch-ci", nil},
				{"$JS.API.CONSUMER.PAUSE." + copyWaitStream + "." + name, map[string]any{"pause_until": time.Now().Add(time.Hour)}},
				{"$JS.API.CONSUMER.RESET." + copyWaitStream + "." + name, map[string]any{}},
				{"$JS.API.CONSUMER.NAMES." + copyWaitStream, nil},
				{"$JS.API.CONSUMER.LIST." + copyWaitStream, nil},
				{"$JS.ACK." + copyWaitStream + ".dispatch-ci.1.1.1.0.0", nil},
				{"$JS.API.STREAM.PURGE." + copyWaitStream, nil},
				{"$JS.API.STREAM.UPDATE." + copyWaitStream, map[string]any{"name": copyWaitStream, "subjects": []string{"envoy.ci.copies.>"}}},
				{"$JS.API.STREAM.DELETE." + copyWaitStream, nil},
				{"$JS.API.CONSUMER.CREATE.ENVOY_CI_RECEIPTS." + name + ".envoy.ci.receipts.acme", copyWaitCreate(name, "envoy.ci.receipts.acme")},
				{"$JS.API.CONSUMER.INFO.ENVOY_CI_RECEIPTS." + name, nil},
				{"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_RECEIPTS." + name, map[string]any{"batch": 1, "no_wait": true}},
				{"$JS.API.CONSUMER.DELETE.ENVOY_CI_RECEIPTS." + name, nil},
			} {
				protectedServerRefused(t, conn, refusals, refused.subject, refused.body)
			}
			durable, err := js.ConsumerInfo(copyWaitStream, "dispatch-ci")
			require.NoError(t, err)
			require.Equal(t, "envoy.ci.copies.>", durable.Config.FilterSubject)
		})
	}
}
