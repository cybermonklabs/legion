//go:build unix

package natsgrant_test

import (
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestWhatAListenersUpdateOfItsOwnStoreCarries(t *testing.T) {
	const machine = "example-host-a"
	seed, key := testnats.User(t)
	grant := natsgrant.Listener(machine)
	grant.Publish = append(grant.Publish, natsgrant.PrivateProjectsRead()...)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: key, Grant: streamNamesServerGrant(grant)})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(natsgo.MaxWait(10 * time.Second))
	require.NoError(t, err)
	listener, errs := streamNamesConnection(t, server.URL(), seed, "listener")
	listenerJS, err := listener.JetStream(natsgo.MaxWait(10 * time.Second))
	require.NoError(t, err)
	r := &carryRig{mode: "the listener's rendered login", admin: admin, login: listener, js: adminJS, loginErrs: errs, settle: func(testing.TB) {}}
	t.Logf("CARRY | listener | nats-server %s", listener.ConnectedServerVersion())

	own := "KV_" + bus.InterestBucket
	ownKey := "$KV." + bus.InterestBucket + ".trigger"
	leases, redelivery, ci := "KV_"+bus.RoleLeasesBucket, "KV_"+bus.WebhookRedeliveryBucket, topology.CIEventsStream
	leaseKey := "$KV." + bus.RoleLeasesBucket + ".example"
	redeliveryKey := "$KV." + bus.WebhookRedeliveryBucket + ".example"
	const ciSubject = "notifications.ci.example.repo.job"

	remake := func(t *testing.T) {
		t.Helper()
		r.drop(t, own, leases, redelivery, ci)
		for _, bucket := range []string{bus.InterestBucket, bus.RoleLeasesBucket, bus.WebhookRedeliveryBucket} {
			testnats.CreateKeyValueOn(t, admin, &natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.FileStorage})
		}
		testnats.CreateStreamOn(t, admin, natsgo.StreamConfig{Name: ci, Subjects: []string{topology.CIEventsSubjects}, Storage: natsgo.FileStorage})
		require.Equal(t, leases, r.put(t, leaseKey, "a role's lease"))
		require.Equal(t, redelivery, r.put(t, redeliveryKey, "a redelivery record"))
		require.Equal(t, ci, r.put(t, ciSubject, "a CI delivery"))
	}
	update := func(t *testing.T, change func(*natsgo.StreamConfig)) string {
		t.Helper()
		info, err := listenerJS.StreamInfo(own)
		require.NoError(t, err, "the listener reads its own store's settings")
		config := info.Config
		change(&config)
		if _, err := listenerJS.UpdateStream(&config); err != nil {
			return "REFUSED " + err.Error()
		}
		return "ACCEPTED"
	}
	read := func(subject string) string {
		return carryPoll(func() (string, bool) {
			msg, err := listenerJS.GetLastMsg(own, subject)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("the listener reads %s = %q in its own store", msg.Subject, msg.Data), true
		})
	}

	remake(t)
	for _, control := range []string{
		"$JS.API.STREAM.MSG.GET." + leases, "$JS.API.STREAM.MSG.GET." + redelivery, "$JS.API.STREAM.MSG.GET." + ci,
		"$JS.API.STREAM.UPDATE." + leases, "$JS.API.STREAM.UPDATE." + redelivery, "$JS.API.STREAM.UPDATE." + ci,
		leaseKey, redeliveryKey, ciSubject,
	} {
		t.Run("control "+control, func(t *testing.T) {
			protectedServerRefused(t, listener, errs, control, "{}")
			r.row(t, "control: the listener's own publish on "+control, "REFUSED by its rights", "")
		})
	}

	for _, from := range []struct{ stream, subject string }{{leases, leaseKey}, {redelivery, redeliveryKey}, {ci, ciSubject}} {
		t.Run("source "+from.stream, func(t *testing.T) {
			remake(t)
			answer, effect := update(t, func(c *natsgo.StreamConfig) { c.Sources = []*natsgo.StreamSource{{Name: from.stream}} }), ""
			if answer == "ACCEPTED" {
				effect = read(from.subject)
			}
			r.row(t, "updates "+own+": adds a source of "+from.stream, answer, effect)
		})
	}

	for _, to := range []struct{ stream, subject, before string }{
		{leases, leaseKey, "a role's lease"}, {redelivery, redeliveryKey, "a redelivery record"}, {ci, "notifications.ci.example.repo.forged", ""},
	} {
		t.Run("republish "+to.stream, func(t *testing.T) {
			remake(t)
			heard, err := admin.SubscribeSync(to.subject)
			require.NoError(t, err)
			require.NoError(t, admin.FlushTimeout(10*time.Second))
			answer, effect := update(t, func(c *natsgo.StreamConfig) { c.RePublish = &natsgo.RePublish{Source: ownKey, Destination: to.subject} }), ""
			if answer == "ACCEPTED" {
				_, err := listenerJS.Publish(ownKey, []byte("chosen by the listener"))
				require.NoError(t, err)
				effect = "after one write of its own key: " + r.stored(to.stream, to.subject, to.before)
				if msg, err := heard.NextMsg(carryWait); err != nil {
					effect += "; a subscriber: " + err.Error()
				} else {
					effect += fmt.Sprintf("; a subscriber receives %q", msg.Data)
				}
			}
			r.row(t, "updates "+own+": republish of its own key to "+to.subject, answer, effect)
		})
	}

	for _, taken := range []struct{ stream, subjects, probe string }{
		{leases, "$KV." + bus.RoleLeasesBucket + ".>", leaseKey}, {ci, topology.CIEventsSubjects, ciSubject},
	} {
		t.Run("subjects "+taken.stream, func(t *testing.T) {
			remake(t)
			add := func(c *natsgo.StreamConfig) { c.Subjects = append(c.Subjects, taken.subjects) }
			r.row(t, "updates "+own+": adds "+taken.subjects+", its store stands", update(t, add), "")
			r.drop(t, taken.stream)
			answer, effect := update(t, add), ""
			if answer == "ACCEPTED" {
				effect = "the owner's write is stored by " + r.put(t, taken.probe, "written by its owner") + "; " + read(taken.probe)
			}
			r.row(t, "updates "+own+": adds "+taken.subjects+", its store is gone", answer, effect)
		})
	}
}
