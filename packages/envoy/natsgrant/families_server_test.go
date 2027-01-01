//go:build unix

package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const earlyFamilyStream = "EARLY_FAMILIES"

func earlyFamilySubjects() map[string][]string {
	return map[string][]string{
		"notifications.envoy.mailbox.>":          {"notifications.envoy.mailbox.fence.0", "notifications.envoy.mailbox.session.a.b", "notifications.envoy.mailbox.role.INFRA.r.c", "notifications.envoy.mailbox.role.hold.barrier"},
		"notifications.envoy.agentinput.cut":     {"notifications.envoy.agentinput.cut"},
		"notifications.envoy.context.>":          {"notifications.envoy.context.r.k", "notifications.envoy.context.sync"},
		"notifications.envoy.retire.>":           {"notifications.envoy.retire.s", "notifications.envoy.retire.a.b"},
		"notifications.envoy.list.>":             {"notifications.envoy.list.ses_a", "notifications.envoy.list.a.b"},
		"notifications.envoy.fanout.>":           {"notifications.envoy.fanout.owner.0", "notifications.envoy.fanout.x"},
		"notifications.envoy.authority.>":        {"notifications.envoy.authority.pass", "notifications.envoy.authority.repository.a.b"},
		"notifications.envoy.deadletter.*.*":     {"notifications.envoy.deadletter.s.c"},
		"notifications.envoy.deadletter.r.*.*":   {"notifications.envoy.deadletter.r.INFRA.r"},
		"notifications.envoy.catchup.witness":    {"notifications.envoy.catchup.witness"},
		"notifications.envoy.catchup.visibility": {"notifications.envoy.catchup.visibility"},
		"notifications.envoy.control.>":          {"notifications.envoy.control.catchup.witness", "notifications.envoy.control.fanout.fence.0"},
		"notifications.envoy.hold.barrier":       {"notifications.envoy.hold.barrier"},
		"notifications.envoy.brokerwake.>":       {"notifications.envoy.brokerwake.s", "notifications.envoy.brokerwake.a.b"},
		"notifications.envoy.mark.*.*":           {"notifications.envoy.mark.INFRA.s"},
		"notifications.envoy.mark.owner.>":       {"notifications.envoy.mark.owner.o.s.x"},
		"notifications.envoy.ownerwake.>":        {"notifications.envoy.ownerwake.o", "notifications.envoy.ownerwake.a.b"},
		"notifications.envoy.kept.session.>":     {"notifications.envoy.kept.session.s", "notifications.envoy.kept.session.a.b"},
		"notifications.envoy.kept.daemon.>":      {"notifications.envoy.kept.daemon.k", "notifications.envoy.kept.daemon.a.b"},
		"$KV.envoy_role_leases.>":                {"$KV.envoy_role_leases.INFRA.r", "$KV.envoy_role_leases.accounts.moved"},
		"$KV.envoy_role_succession.>":            {"$KV.envoy_role_succession.INFRA.r"},
		"$KV.envoy_role_groups.>":                {"$KV.envoy_role_groups.group.small"},
		"$KV.envoy_role_outcomes.>":              {"$KV.envoy_role_outcomes.o"},
		"envoy.dispatch.controller-projection.*": {"envoy.dispatch.controller-projection.install-projection-w1"},
	}
}

func TestEarlyFamilyServer(t *testing.T) {
	const machine = "m"
	subjects := earlyFamilySubjects()
	for _, row := range earlyFamilyRows() {
		if row.hostOnly {
			continue
		}
		require.NotEmpty(t, subjects[row.deny], "no subject of %s", row.deny)
		alone := subjects[row.deny][0]
		for _, other := range earlyFamilyRows() {
			require.Equal(t, other.deny == row.deny, natsserver.SubjectMatchesFilter(alone, other.deny), "%s against %s", alone, other.deny)
		}
	}
	const notice, fence = "notifications.envoy.notice._.s", "notifications.envoy.kept.fence.r"

	var users []testnats.GrantedUser
	seeds := make(map[string]string)
	add := func(name string, grant natsgrant.Permissions) {
		seed, public := testnats.User(t)
		seeds[name] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	}
	listener := func(grant natsgrant.Permissions) natsgrant.Permissions {
		return natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantListener)
	}
	add("Listener", listener(natsgrant.Listener(machine, storeWords)))
	add("ListenerHost", listener(natsgrant.ListenerHost(machine, storeWords)))
	add("WebhookListener", listener(natsgrant.WebhookListener(machine, storeWords)))
	add("WebhookListenerHost", listener(natsgrant.WebhookListenerHost(machine, storeWords)))
	add("Dispatch", listener(natsgrant.Dispatch(machine, storeWords)))
	add("DispatchListener", listener(natsgrant.DispatchListener(machine, storeWords)))
	add("Host", natsgrant.FamilyDeny(natsgrant.Host(machine), natsgrant.FamilyGrantHost))
	add("Host without family denies", natsgrant.Host(machine))
	built := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener", "Host"}
	listeners, dispatchAndListeners := built[:4], built[:5]
	const permit, duplicate = "notifications.envoy.kept.delivery-permit.p", "notifications.envoy.kept.delivery-duplicate.p"
	controllerSamples := []struct {
		pattern, subject string
		writers          []string
	}{
		{"envoy.dispatch.marked-expiry.v1", "envoy.dispatch.marked-expiry.v1", dispatchAndListeners},
		{"envoy.controller-feed.receipt.>", "envoy.controller-feed.receipt.fixture-controller.1.2.digest", listeners},
		{"notifications.envoy.kept.delivery-permit.*", permit, dispatchAndListeners},
		{"notifications.envoy.kept.delivery-duplicate.*", duplicate, dispatchAndListeners},
		{"envoy.dispatch.controller-delivery.*", "envoy.dispatch.controller-delivery.reserve", dispatchAndListeners},
		{"envoy.dispatch.controller-delivery-reply.*", "envoy.dispatch.controller-delivery-reply.answer", []string{"Dispatch"}},
		{"envoy.dispatch.edge-controller-claim.*.*", "envoy.dispatch.edge-controller-claim.FIXTURE.fixture", []string{"Edge"}},
		{"envoy.dispatch.edge-controller-claim-reply.>", "envoy.dispatch.edge-controller-claim-reply.fixture.answer", listeners},
		{"envoy.controller-feed.intake.*.*", "envoy.controller-feed.intake.FIXTURE.fixture", []string{"Edge"}},
		{"envoy.controller-feed.intake-answers.>", "envoy.controller-feed.intake-answers.fixture.answer", listeners},
		{"envoy.dispatch.controller-projection.*", "envoy.dispatch.controller-projection.release-outbox-w1", nil},
	}
	add("writer", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}})
	exported := make(map[string]natsgrant.Permissions)
	for _, builder := range natsgrant.Builders() {
		exported[builder.Name] = builder.Grant
		add("exported "+builder.Name, builder.Grant)
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: earlyFamilyStream, Storage: nats.MemoryStorage,
		Subjects: []string{"notifications.envoy.>", "notifications.legion.*.wake", "private.>", "envoy.dispatch.>", "envoy.controller-feed.>",
			"$KV.envoy_role_leases.>", "$KV.envoy_role_succession.>", "$KV.envoy_role_groups.>", "$KV.envoy_role_outcomes.>"}})
	require.NoError(t, err)
	stored := func(subject string) bool {
		_, err := js.GetLastMsg(earlyFamilyStream, subject, nats.Context(testnats.Context(t)))
		if err != nil {
			require.ErrorIs(t, err, nats.ErrMsgNotFound)
		}
		return err == nil
	}
	requireStored := func(name, subject string) {
		t.Helper()
		last, err := js.GetLastMsg(earlyFamilyStream, subject, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		require.Equal(t, name, string(last.Data), "%s", subject)
	}
	publish := func(conn *nats.Conn, errs <-chan error, name, subject string) {
		t.Helper()
		require.NotNil(t, publishAnswer(t, conn, errs, subject, name), "%s is refused %s", name, subject)
		requireStored(name, subject)
	}

	for _, name := range built {
		conn, errs := intakeSeedConnection(t, server.URL(), seeds[name])
		for _, row := range earlyFamilyRows() {
			for _, subject := range subjects[row.deny] {
				require.Nil(t, publishAnswer(t, conn, errs, subject, name), "%s publishes %s", name, subject)
				require.False(t, stored(subject), "%s's %s is stored", name, subject)
			}
		}
		if name == "Host" {
			for _, subject := range []string{notice, fence} {
				require.Nil(t, publishAnswer(t, conn, errs, subject, name), "%s publishes %s", name, subject)
				require.False(t, stored(subject), "Host's %s is stored", subject)
			}
		}
	}
	for _, name := range built {
		if name == "Host" {
			continue
		}
		conn, errs := intakeSeedConnection(t, server.URL(), seeds[name])
		publish(conn, errs, name, notice)
		publish(conn, errs, name, fence)
	}
	writer, writerErrs := intakeSeedConnection(t, server.URL(), seeds["writer"])
	for _, row := range earlyFamilyRows() {
		for _, subject := range subjects[row.deny] {
			publish(writer, writerErrs, "writer", subject)
		}
	}

	for _, name := range []string{"Host", "ListenerHost", "WebhookListenerHost"} {
		conn, _ := intakeSeedConnection(t, server.URL(), seeds[name])
		heard, err := conn.SubscribeSync("notifications.>")
		require.NoError(t, err)
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		for _, subject := range []string{"notifications.envoy.list.s", "notifications.envoy.brokerwake.s", notice, "notifications.example.s"} {
			require.NoError(t, writer.Publish(subject, []byte(name)))
		}
		for _, subject := range []string{"notifications.envoy.brokerwake.s", notice, "notifications.example.s"} {
			message, err := heard.NextMsgWithContext(testnats.Context(t))
			require.NoError(t, err, "%s hears %s", name, subject)
			require.Equal(t, subject, message.Subject, "what %s hears", name)
		}
	}

	samples := map[string][]string{
		"notifications.envoy.mailbox.>":         {"notifications.envoy.mailbox.hold.barrier"},
		"notifications.envoy.kept.fence.>":      {fence},
		"notifications.envoy.notice.>":          {notice},
		"notifications.legion.*.wake":           {"notifications.legion.INFRA.wake"},
		"private.*.notifications.legion.*.wake": {"private.INFRA.notifications.legion.INFRA.wake"},
	}
	host, hostErrs := intakeSeedConnection(t, server.URL(), seeds["Host"])
	hostControl, hostControlErrs := intakeSeedConnection(t, server.URL(), seeds["Host without family denies"])
	for _, sample := range controllerSamples {
		samples[sample.pattern] = []string{sample.subject}
		control := "writer"
		if sample.subject == permit || sample.subject == duplicate {
			control = "Host without family denies"
			publish(hostControl, hostControlErrs, control, sample.subject)
		} else {
			publish(writer, writerErrs, control, sample.subject)
		}
		require.Nil(t, publishAnswer(t, host, hostErrs, sample.subject, "Host"), "Host publishes %s", sample.subject)
		requireStored(control, sample.subject)
	}
	published := make(map[string]bool)
	for _, row := range earlyFamilyRows() {
		candidates := slices.Concat(samples[row.deny], subjects[row.deny])
		for _, name := range row.writers {
			grant, ok := exported[name]
			if !ok && (strings.HasPrefix(name, "kind:") || strings.HasPrefix(name, "static:")) {
				continue
			}
			require.True(t, ok, "%s names %s, which Builders() lacks", row.capture, name)
			index := slices.IndexFunc(candidates, func(subject string) bool {
				return natsserver.SubjectMatchesFilter(subject, row.capture) && slices.ContainsFunc(grant.Publish, func(allow string) bool {
					return natsserver.SubjectMatchesFilter(subject, allow)
				})
			})
			if index < 0 {
				reaches := slices.ContainsFunc(grant.Publish, func(allow string) bool { return natsserver.SubjectsCollide(allow, row.capture) })
				require.False(t, reaches, "%s, a writer of %s, is allowed it and no sample subject is both", name, row.capture)
				continue
			}
			var options []nats.Option
			if strings.HasPrefix(name, "Operator") {
				options = append(options, nats.CustomInboxPrefix(natsgrant.OperatorInbox))
			} else if name == "kind:"+natsgrant.KindBrokerWake {
				options = append(options, nats.CustomInboxPrefix(bus.BrokerWakeInbox))
			} else if name == "Edge" {
				options = append(options, nats.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("fixture")))
			} else if name == "kind:"+natsgrant.KindCatchupStore {
				options = append(options, nats.CustomInboxPrefix(natsgrant.CatchupStoreInbox))
			} else if name == "ControllerCutoverOperator" {
				options = append(options, nats.CustomInboxPrefix(strings.TrimSuffix(bus.ControllerProjectionReplyPrefix, ".")))
			}
			if name == "kind:"+natsgrant.KindRoleStorage {
				options = append(options, nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
			}
			conn, errs := intakeSeedConnection(t, server.URL(), seeds["exported "+name], options...)
			publish(conn, errs, "exported "+name, candidates[index])
			published[name+" "+candidates[index]] = true
		}
	}
	for _, name := range append(slices.Clone(dispatchAndListeners), "Edge") {
		for _, sample := range controllerSamples {
			require.Equal(t, slices.Contains(sample.writers, name), published[name+" "+sample.subject],
				"%s publishing %s", name, sample.subject)
		}
	}
	for _, subject := range []string{"notifications.envoy.deadletter.s.c", "notifications.envoy.list.ses_a", notice} {
		require.True(t, published["kind:"+natsgrant.KindCatchupStore+" "+subject], "kind:%s published no %s", natsgrant.KindCatchupStore, subject)
	}
	for _, name := range built[:6] {
		for _, subject := range []string{notice, fence, "notifications.legion.INFRA.wake"} {
			require.True(t, published[name+" "+subject], "%s, a writer, published no %s", name, subject)
		}
	}
	for name, written := range map[string][]string{
		"Operator(held)": {
			"notifications.envoy.agentinput.cut", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier",
			"notifications.envoy.mailbox.role.hold.barrier", "$KV.envoy_role_leases.accounts.moved",
		},
		"OperatorHeldIn": {"notifications.envoy.agentinput.cut", "notifications.envoy.hold.barrier"},
		"kind:" + natsgrant.KindRoleStorage: {
			"notifications.envoy.mailbox.role.INFRA.r.c", "notifications.envoy.kept.daemon.a.b", notice,
			"notifications.legion.INFRA.wake",
			"$KV.envoy_role_leases.INFRA.r", "$KV.envoy_role_succession.INFRA.r", "$KV.envoy_role_groups.group.small", "$KV.envoy_role_outcomes.o",
		},
	} {
		for _, subject := range written {
			require.True(t, published[name+" "+subject], "%s, a writer, published no %s", name, subject)
		}
	}
}
