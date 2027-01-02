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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
	"github.com/sjawhar/envoy/topology"
)

const earlyFamilyStream = "EARLY_FAMILIES"

func earlyFamilySubjects() map[string][]string {
	subjects := map[string][]string{
		"notifications.envoy.mailbox.>":                        {"notifications.envoy.mailbox.a.b", "notifications.envoy.mailbox.hold.barrier", "notifications.envoy.mailbox.fence.0", "notifications.envoy.mailbox.session.a.b", "notifications.envoy.mailbox.role.EXAMPLE.architect.c1"},
		"notifications.envoy.agentinput.cut":                   {"notifications.envoy.agentinput.cut"},
		"notifications.envoy.context.>":                        {"notifications.envoy.context.r.k", "notifications.envoy.context.sync"},
		"notifications.envoy.retire.>":                         {"notifications.envoy.retire.s", "notifications.envoy.retire.a.b"},
		"notifications.envoy.list.>":                           {"notifications.envoy.list.ses_a", "notifications.envoy.list.a.b"},
		"notifications.envoy.fanout.>":                         {"notifications.envoy.fanout.owner.0", "notifications.envoy.fanout.x"},
		"notifications.envoy.authority.>":                      {"notifications.envoy.authority.pass", "notifications.envoy.authority.repository.a.b"},
		"notifications.envoy.deadletter.*.*":                   {"notifications.envoy.deadletter.s.c"},
		"notifications.envoy.deadletter.r.*.*":                 {"notifications.envoy.deadletter.r.INFRA.r"},
		"notifications.envoy.catchup.witness":                  {"notifications.envoy.catchup.witness"},
		"notifications.envoy.catchup.visibility":               {"notifications.envoy.catchup.visibility"},
		"notifications.envoy.control.>":                        {"notifications.envoy.control.a.b", "notifications.envoy.control.catchup.witness", "notifications.envoy.control.fanout.fence.0"},
		"notifications.envoy.control.catchup.>":                {"notifications.envoy.control.catchup.visibility"},
		"notifications.envoy.control.fanout.>":                 {"notifications.envoy.control.fanout.fence.0"},
		"notifications.envoy.hold.barrier":                     {"notifications.envoy.hold.barrier"},
		"notifications.envoy.brokerwake.>":                     {"notifications.envoy.brokerwake.s", "notifications.envoy.brokerwake.a.b"},
		"notifications.envoy.mark.*.*":                         {"notifications.envoy.mark.INFRA.s"},
		"notifications.envoy.mark.owner.>":                     {"notifications.envoy.mark.owner.o.s.x"},
		"notifications.envoy.ownerwake.>":                      {"notifications.envoy.ownerwake.o", "notifications.envoy.ownerwake.a.b"},
		"notifications.envoy.kept.session.>":                   {"notifications.envoy.kept.session.s", "notifications.envoy.kept.session.a.b"},
		"notifications.envoy.kept.daemon.>":                    {"notifications.envoy.kept.daemon.k", "notifications.envoy.kept.daemon.a.b"},
		"notifications.envoy.kept.role.>":                      {"notifications.envoy.kept.role.example"},
		"notifications.envoy.kept.expired.>":                   {"notifications.envoy.kept.expired.example"},
		"envoy.kept.notices.>":                                 {"envoy.kept.notices.expired.example", "envoy.kept.notices.given-up.example"},
		"notifications.envoy.kept.for.>":                       {"notifications.envoy.kept.for.a.b", "notifications.envoy.kept.for.5.role.example"},
		"notifications.envoy.kept.for.*.role.>":                {"notifications.envoy.kept.for.5.role.example"},
		"notifications.envoy.resume.>":                         {"notifications.envoy.resume.ses_a"},
		"notifications.envoy.takeover.>":                       {"notifications.envoy.takeover.example"},
		"notifications.envoy.exceptions.notifications.agent.>": {"notifications.envoy.exceptions.notifications.agent.ses_a"},
		"notifications.envoy.exceptions.notifications.team.>":  {"notifications.envoy.exceptions.notifications.team.example"},
		"notifications.envoy.exceptions.notifications.role.>":  {"notifications.envoy.exceptions.notifications.role.fixture.architect", "notifications.envoy.exceptions.notifications.role.FIXTURE.architect"},
		"notifications.envoy.deliver.>":                        {"notifications.envoy.deliver.ses_a"},
		"notifications.envoy.relayreply.>":                     {"notifications.envoy.relayreply.edge-a.n1.ses_a.t1"},
		"notifications.legion.wake":                            {"notifications.legion.wake"},
		"notifications.legion.*.wake":                          {"notifications.legion.INFRA.wake"},
		"private.*.notifications.legion.*.wake":                {"private.INFRA.notifications.legion.INFRA.wake"},
		"private.*.notifications.legion.wake":                  {"private.INFRA.notifications.legion.wake"},
		"notifications.envoy.kept.fence.>":                     {"notifications.envoy.kept.fence.r"},
		"notifications.envoy.notice.>":                         {"notifications.envoy.notice._.s"},
		"$KV.envoy_presence.>":                                 {"$KV.envoy_presence.example.ses_a"},
		"$KV.envoy_presence._listeners":                        {"$KV.envoy_presence._listeners"},
		"$KV.envoy_presence._read_service":                     {"$KV.envoy_presence._read_service"},
		"notifications.envoy.mailbox.fence.>":                  {"notifications.envoy.mailbox.fence.0"},
		"notifications.envoy.mailbox.hold.barrier":             {"notifications.envoy.mailbox.hold.barrier"},
		"notifications.envoy.kept.cursor.>":                    {"notifications.envoy.kept.cursor.example"},
		"notifications.envoy.kept.for.*.cursor.>":              {"notifications.envoy.kept.for.5.cursor.example"},
		"notifications.envoy.kept.unseen":                      {"notifications.envoy.kept.unseen"},
		"notifications.legion.*.input.v1.>":                    {"notifications.legion.example.input.v1.ses_a.instruction", "notifications.legion.example.input.v1.a.b.control"},
		"notifications.envoy.github_rate.>":                    {"notifications.envoy.github_rate.example.scope"},
		"notifications.envoy.refused_message_end.>":            {"notifications.envoy.refused_message_end.ses_example"},
		"notifications.envoy.mailbox.session.>":                {"notifications.envoy.mailbox.session.example.ses_a"},
		"notifications.envoy.mailbox.role.>":                   {"notifications.envoy.mailbox.role.EXAMPLE.architect.c1", "notifications.envoy.mailbox.role.hold.barrier"},
		"$KV.envoy_waiting_items.>":                            {"$KV.envoy_waiting_items.example"},
		"$KV.envoy_session_records.>":                          {"$KV.envoy_session_records.ses_a"},
		"$KV.envoy_fanout.>":                                   {"$KV.envoy_fanout.example", "$KV.envoy_fanout.readiness", "$KV.envoy_fanout.sign.example"},
		"$KV.envoy_fanout.newest.>":                            {"$KV.envoy_fanout.newest.example", "$KV.envoy_fanout.newest.0.example"},
		"$KV.envoy_fanout.behind.>":                            {"$KV.envoy_fanout.behind.example", "$KV.envoy_fanout.behind.0.example"},
		"$KV.envoy_fanout.place.>":                             {"$KV.envoy_fanout.place.example"},
		"$KV.envoy_fanout.owner.>":                             {"$KV.envoy_fanout.owner.example"},
		"$KV.envoy_fanout.loss.>":                              {"$KV.envoy_fanout.loss.example", "$KV.envoy_fanout.loss.log"},
		"$KV.envoy_fanout.mail.>":                              {"$KV.envoy_fanout.mail.example"},
		"$KV.envoy_fanout.projects.>":                          {"$KV.envoy_fanout.projects.example"},
		"$KV.envoy_fanout.checkpoint.>":                        {"$KV.envoy_fanout.checkpoint.example"},
		"$KV.envoy_fanout.readiness":                           {"$KV.envoy_fanout.readiness"},
		"$KV.envoy_fanout_liveness.>":                          {"$KV.envoy_fanout_liveness.example"},
		"$KV.envoy_role_leases.>":                              {"$KV.envoy_role_leases.example", "$KV.envoy_role_leases.accounts.moved"},
		"$KV.envoy_role_succession.>":                          {"$KV.envoy_role_succession.example"},
		"$KV.envoy_role_outcomes.>":                            {"$KV.envoy_role_outcomes.example"},
		"$KV.envoy_role_groups.>":                              {"$KV.envoy_role_groups.group.small"},
		"$KV.envoy_role_groups_copy.>":                         {"$KV.envoy_role_groups_copy.group.small"},
		"$KV.envoy_role_groups.proof.pod_logins":               {"$KV.envoy_role_groups.proof.pod_logins"},
		"$KV.envoy_transfers.>":                                {"$KV.envoy_transfers.ses_a"},
		"$KV.envoy_private_projects.>":                         {"$KV.envoy_private_projects.EXAMPLE"},
		"$KV.envoy_privacy_answer.>":                           {"$KV.envoy_privacy_answer.answer"},
		"notifications.envoy.mailbox.role.*.*.*.>":             {"notifications.envoy.mailbox.role.0.EXAMPLE.architect.c1"},
		"notifications.envoy.mailbox.role.hold.barrier":        {"notifications.envoy.mailbox.role.hold.barrier"},
		"notifications.envoy.mailbox.role.*.hold.barrier":      {"notifications.envoy.mailbox.role.0.hold.barrier"},
		"notifications.envoy.kept.cutoff.>":                    {"notifications.envoy.kept.cutoff.small-0"},
		"notifications.envoy.mailbox.role.*.cutoff.>":          {"notifications.envoy.mailbox.role.2.cutoff.small-0"},
		"$KV.envoy_roles.cutoff.>":                             {"$KV.envoy_roles.cutoff.small-0"},
		"$KV.envoy_role_leases.cutoff.>":                       {"$KV.envoy_role_leases.cutoff.small-0"},
	}
	for _, store := range barrierStores() {
		subjects["$KV."+store+".hold.barrier"] = []string{"$KV." + store + ".hold.barrier"}
		subjects["$KV."+store+".hold.barrier.*"] = []string{"$KV." + store + ".hold.barrier.example"}
	}
	return subjects
}

// Each identity acts with every subject allowed and the denies of the newest level that do not exempt it,
// since this module builds no grant for most of the stores' writers.
func TestAWriterIsRefusedWhatAnotherOneWritesBesideIt(t *testing.T) {
	const heldOperator = "Operator(held)"
	barriers := func(store string) []string {
		return []string{"$KV." + store + ".hold.barrier", "$KV." + store + ".hold.barrier.example"}
	}
	fanoutKeys := []string{
		"$KV.envoy_fanout.newest.example", "$KV.envoy_fanout.behind.example", "$KV.envoy_fanout.place.example", "$KV.envoy_fanout.owner.example", "$KV.envoy_fanout.loss.example",
		"$KV.envoy_fanout.mail.example", "$KV.envoy_fanout.projects.example", "$KV.envoy_fanout.checkpoint.example", "$KV.envoy_fanout.readiness",
	}
	rows := []struct {
		identity, own, writer string
		refused               []string
	}{
		{"kind:role-storage", "$KV.envoy_role_leases.example", heldOperator, barriers("envoy_role_leases")},
		{"kind:role-storage", "$KV.envoy_role_outcomes.example", heldOperator, barriers("envoy_role_outcomes")},
		{"kind:role-storage", "notifications.envoy.mailbox.role.0.EXAMPLE.architect.c1", heldOperator, []string{"notifications.envoy.mailbox.role.0.hold.barrier"}},
		{"kind:role-storage", "notifications.envoy.mailbox.role.EXAMPLE.architect.c1", heldOperator, []string{"notifications.envoy.mailbox.role.hold.barrier"}},
		{"kind:role-move", "$KV.envoy_role_groups.group.small", heldOperator, barriers("envoy_role_groups")},
		{"kind:role-storage", "$KV.envoy_role_leases.example", "kind:role-move", []string{"$KV.envoy_role_leases.cutoff.small-0"}},
		{"kind:role-storage", "notifications.envoy.mailbox.role.2.EXAMPLE.architect.c1", "kind:role-move", []string{"notifications.envoy.mailbox.role.2.cutoff.small-0"}},
		{heldOperator, "$KV.envoy_role_leases.hold.barrier", "kind:role-move", []string{"$KV.envoy_role_leases.cutoff.small-0", "$KV.envoy_roles.cutoff.small-0"}},
		{"Listener", "$KV.envoy_roles.example", "kind:role-move", []string{"$KV.envoy_roles.cutoff.small-0"}},
		{"Listener", "notifications.envoy.kept.role.example", "kind:role-move", []string{"notifications.envoy.kept.cutoff.small-0"}},
		{"Dispatch", "$KV.envoy_private_projects.EXAMPLE", heldOperator, barriers("envoy_private_projects")},
		{"kind:fanout", "$KV.envoy_fanout.readiness", heldOperator, barriers("envoy_fanout")},
		{"Listener", "$KV.envoy_presence.example.ses_a", heldOperator, barriers("envoy_presence")},
		{"Operator(released)", "$KV.envoy_fanout.sign.example", "kind:fanout", fanoutKeys},
		{"Operator(prepare)", "$KV.envoy_fanout.sign.example", "kind:fanout", fanoutKeys},
		{"kind:role-move", "notifications.envoy.kept.for.5.cursor.example", "Dispatch", []string{"notifications.envoy.kept.for.5.role.example"}},
		{heldOperator, "notifications.envoy.mailbox.role.0.hold.barrier", "kind:role-storage", []string{"notifications.envoy.mailbox.role.0.EXAMPLE.architect.c1"}},
		{heldOperator, "notifications.envoy.mailbox.role.hold.barrier", "kind:role-move", []string{"notifications.envoy.mailbox.role.0.EXAMPLE.architect.c1"}},
		{"kind:fanout", "notifications.envoy.control.fanout.fence.0", "kind:catchup-store", []string{"notifications.envoy.control.catchup.visibility"}},
		{"kind:catchup-store", "$KV.envoy_presence._read_service", "Listener", []string{"$KV.envoy_presence._listeners"}},
		{"Listener", "$KV.envoy_presence._listeners", "kind:catchup-store", []string{"$KV.envoy_presence._read_service"}},
		{"kind:catchup-store", "notifications.envoy.control.catchup.visibility", "kind:fanout", []string{"notifications.envoy.control.fanout.fence.0"}},
	}
	records := natslevel.Records()
	seeds := map[string]string{}
	var users []testnats.GrantedUser
	add := func(identity string) {
		if seeds[identity] != "" {
			return
		}
		grant := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}}
		for _, deny := range records[len(records)-1].Denies {
			if !deny.Example && !slices.Contains(deny.Exempt, identity) {
				grant.PublishDeny = append(grant.PublishDeny, deny.Subject)
			}
		}
		seed, public := testnats.User(t)
		seeds[identity] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(grant)})
	}
	for _, row := range rows {
		add(row.identity)
		add(row.writer)
	}
	server := testnats.StartGranted(t, users...)
	js, err := testnats.Connect(t, server.AdminURL).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: earlyFamilyStream, Storage: nats.MemoryStorage, Subjects: []string{"notifications.envoy.>", "$KV.>"}})
	require.NoError(t, err)
	for _, row := range rows {
		t.Run(row.identity+"/"+row.own+"/"+row.refused[0], func(t *testing.T) {
			conn, errs := intakeSeedConnection(t, server.URL(), seeds[row.identity])
			writer, writerErrs := intakeSeedConnection(t, server.URL(), seeds[row.writer])
			require.NotNil(t, publishAnswer(t, conn, errs, row.own, row.identity), "%s is refused its own %s", row.identity, row.own)
			for _, subject := range row.refused {
				require.Nil(t, publishAnswer(t, conn, errs, subject, row.identity), "%s publishes %s", row.identity, subject)
				require.NotNil(t, publishAnswer(t, writer, writerErrs, subject, row.writer), "%s is refused %s", row.writer, subject)
			}
		})
	}
}

func TestEarlyFamilyServer(t *testing.T) {
	const machine = "m"
	subjects := earlyFamilySubjects()
	for _, row := range earlyFamilyRows() {
		require.NotEmpty(t, subjects[row.deny], "no subject of %s", row.deny)
		for _, subject := range subjects[row.deny] {
			require.True(t, natsserver.SubjectMatchesFilter(subject, row.deny), "%s is outside %s", subject, row.deny)
		}
		require.True(t, slices.ContainsFunc(subjects[row.deny], func(subject string) bool {
			return !slices.ContainsFunc(earlyFamilyRows(), func(other earlyFamilyRow) bool {
				return natsserver.SubjectMatchesFilter(subject, other.deny) && !natsserver.SubjectMatchesFilter(row.deny, other.deny)
			})
		}), "another row denies each sample of %s, so no refusal here shows that this row does", row.deny)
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
	add("Dispatch", natsgrant.FamilyDeny(natsgrant.Dispatch(machine, storeWords), natsgrant.FamilyGrantDispatch))
	add("DispatchListener", natsgrant.FamilyDeny(natsgrant.DispatchListener(machine, storeWords), natsgrant.FamilyGrantDispatchListener))
	add("Host", natsgrant.FamilyDeny(natsgrant.Host(machine), natsgrant.FamilyGrantHost))
	built := []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener", "Host"}
	inboxes := map[string]string{
		"Operator(prepare)": natsgrant.OperatorInbox, "Operator(released)": natsgrant.OperatorInbox, "Operator(held)": natsgrant.OperatorInbox, "OperatorHeldIn": natsgrant.OperatorInbox,
		"kind:" + natsgrant.KindBrokerWake: bus.BrokerWakeInbox, "kind:" + natsgrant.KindRoleStorage: natsgrant.RoleStorageInbox, "kind:" + natsgrant.KindCatchupStore: natsgrant.CatchupStoreInbox,
		"kind:" + natsgrant.KindSessionMove: natsgrant.SessionMoveInbox, "kind:" + natsgrant.KindFanout: natsgrant.FanoutInbox,
		"WithinProjects(Daemon)": natsgrant.InboxPrefix("system:serviceaccount:fixture:daemon"), "Edge": natsgrant.EdgeInboxPrefix("fixture"),
	}
	add("writer", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}})
	exported := make(map[string]natsgrant.Permissions)
	for _, builder := range natsgrant.Builders() {
		exported[builder.Name] = builder.Grant
		add("exported "+builder.Name, builder.Grant)
	}
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	connected := func(name string) (*nats.Conn, <-chan error) {
		var options []nats.Option
		if inbox := inboxes[name]; inbox != "" {
			options = append(options, nats.CustomInboxPrefix(inbox))
		}
		return intakeSeedConnection(t, server.URL(), seeds["exported "+name], options...)
	}
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: earlyFamilyStream, Storage: nats.MemoryStorage,
		Subjects: []string{"notifications.envoy.>", "notifications.legion.>", "private.>", "$KV.>", "envoy.kept.notices.>"}})
	require.NoError(t, err)
	stored := func(subject string) bool {
		_, err := js.GetLastMsg(earlyFamilyStream, subject, nats.Context(testnats.Context(t)))
		if err != nil {
			require.ErrorIs(t, err, nats.ErrMsgNotFound)
		}
		return err == nil
	}
	publish := func(conn *nats.Conn, errs <-chan error, name, subject string) {
		t.Helper()
		require.NotNil(t, publishAnswer(t, conn, errs, subject, name), "%s is refused %s", name, subject)
		last, err := js.GetLastMsg(earlyFamilyStream, subject, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		require.Equal(t, name, string(last.Data), "%s", subject)
	}

	refused := func(name string, conn *nats.Conn, errs <-chan error) {
		for _, row := range earlyFamilyRows() {
			if slices.Contains(row.writers, name) {
				continue
			}
			for _, subject := range subjects[row.deny] {
				require.Nil(t, publishAnswer(t, conn, errs, subject, name), "%s publishes %s", name, subject)
				require.False(t, stored(subject), "%s's %s is stored", name, subject)
			}
		}
	}
	for _, name := range built {
		conn, errs := intakeSeedConnection(t, server.URL(), seeds[name])
		refused(name, conn, errs)
	}
	for _, kind := range []string{natsgrant.KindRoleStorage, natsgrant.KindCatchupStore, natsgrant.KindSessionMove} {
		conn, errs := connected("kind:" + kind)
		refused("kind:"+kind, conn, errs)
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

	published := make(map[string]bool)
	for _, row := range earlyFamilyRows() {
		candidates := subjects[row.deny]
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
			conn, errs := connected(name)
			publish(conn, errs, "exported "+name, candidates[index])
			published[name+" "+candidates[index]] = true
		}
	}
	for _, subject := range []string{"notifications.envoy.deadletter.s.c", "notifications.envoy.list.ses_a", notice} {
		require.True(t, published["kind:"+natsgrant.KindCatchupStore+" "+subject], "kind:%s published no %s", natsgrant.KindCatchupStore, subject)
	}
	for _, name := range built[:6] {
		for _, subject := range []string{notice, fence, "notifications.legion.INFRA.wake", "notifications.legion.wake",
			"notifications.envoy.kept.role.example", "notifications.envoy.kept.cursor.example", "notifications.envoy.takeover.example",
			"envoy.kept.notices.expired.example"} {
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
			"notifications.envoy.mailbox.role.EXAMPLE.architect.c1", "notifications.envoy.kept.daemon.a.b", notice,
			"notifications.legion.INFRA.wake", "private.INFRA.notifications.legion.wake",
			"$KV.envoy_role_leases.example", "$KV.envoy_role_succession.example", "$KV.envoy_role_groups.group.small", "$KV.envoy_role_groups_copy.group.small", "$KV.envoy_role_outcomes.example",
		},
		"kind:" + natsgrant.KindFanout: {"notifications.legion.INFRA.wake", "notifications.legion.wake", "private.INFRA.notifications.legion.wake"},
	} {
		for _, subject := range written {
			require.True(t, published[name+" "+subject], "%s, a writer, published no %s", name, subject)
		}
	}
}

// TestASessionLoginIsRefusedTheKeptNotices holds the kept notices that the listeners store for
// Dispatch (topology.KeptNoticesSubjects) to the session listeners and Dispatch. A session signs in
// as Session through the auth service, or shares its machine's Host login. Neither grant allows the
// notices today, so each login here is given their publish on purpose, and the family's deny alone
// refuses it: Session with every subject allowed and each deny of the newest level that does not
// exempt it, as a login service at that level promises, and Host with the notices' publish added to
// its grant, under the family denies that the hub and the auth service add to it
// (natsgrant.FamilyDeny). The listener, which the deny exempts, stores each notice, and so do both
// logins without the deny, so the stream answers and only the deny refuses.
func TestASessionLoginIsRefusedTheKeptNotices(t *testing.T) {
	const machine = "m"
	notices := earlyFamilySubjects()[topology.KeptNoticesSubjects]
	require.NotEmpty(t, notices, "no sample subject of %s", topology.KeptNoticesSubjects)
	records := natslevel.Records()
	newest := records[len(records)-1]
	at := slices.IndexFunc(newest.Denies, func(deny natslevel.Deny) bool { return deny.Subject == topology.KeptNoticesSubjects })
	require.GreaterOrEqual(t, at, 0, "level %d denies no %s", newest.Level, topology.KeptNoticesSubjects)
	require.Equal(t, []string{"Dispatch", "DispatchListener", "Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost"}, newest.Denies[at].Exempt,
		"the grants that level %d lets write %s", newest.Level, topology.KeptNoticesSubjects)

	own, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{"Session": own, "Host": natsgrant.Host(machine)} {
		require.True(t, natsgrant.PassesFamily(grant, topology.KeptNoticesSubjects), "%s's own grant publishes %s", name, topology.KeptNoticesSubjects)
	}
	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}}
	session := everything
	for _, deny := range newest.Denies {
		if !deny.Example && !slices.Contains(deny.Exempt, "Session") {
			session.PublishDeny = append(session.PublishDeny, deny.Subject)
		}
	}
	gained := natsgrant.Host(machine)
	gained.Publish = append(slices.Clone(gained.Publish), topology.KeptNoticesSubjects)
	require.False(t, natsgrant.PassesFamily(gained, topology.KeptNoticesSubjects), "Host given the notices' publish reaches them")
	host := natsgrant.FamilyDeny(gained, natsgrant.FamilyGrantHost)
	require.Contains(t, host.PublishDeny, topology.KeptNoticesSubjects, "the family denies of Host given the notices' publish")

	logins := []struct {
		name    string
		grant   natsgrant.Permissions
		refused bool
	}{
		{"Session", session, true},
		{"Host", host, true},
		{"Session without the level's denies", everything, false},
		{"Host without its family denies", gained, false},
		{"Listener", natsgrant.FamilyDeny(natsgrant.Listener(machine, storeWords), natsgrant.FamilyGrantListener), false},
	}
	seeds := make([]string, len(logins))
	var users []testnats.GrantedUser
	for index, login := range logins {
		seed, public := testnats.User(t)
		seeds[index] = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(login.grant)})
	}
	server := testnats.StartGranted(t, users...)
	js, err := testnats.Connect(t, server.AdminURL).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: topology.KeptNoticesStream, Storage: nats.MemoryStorage, Subjects: []string{topology.KeptNoticesSubjects}})
	require.NoError(t, err)
	conns := make([]*nats.Conn, len(logins))
	errs := make([]<-chan error, len(logins))
	for index := range logins {
		conns[index], errs[index] = intakeSeedConnection(t, server.URL(), seeds[index])
	}
	for _, subject := range notices {
		for index, login := range logins {
			answer := publishAnswer(t, conns[index], errs[index], subject, login.name)
			last, err := js.GetLastMsg(topology.KeptNoticesStream, subject, nats.Context(testnats.Context(t)))
			if login.refused {
				require.Nil(t, answer, "%s publishes %s", login.name, subject)
				require.ErrorIs(t, err, nats.ErrMsgNotFound, "%s's %s is stored", login.name, subject)
				continue
			}
			require.NotNil(t, answer, "%s is refused %s", login.name, subject)
			require.NoError(t, err)
			require.Equal(t, login.name, string(last.Data), "the last message on %s", subject)
		}
	}
}

func TestDaemonInstructionsRefuseStrangers(t *testing.T) {
	const (
		stream       = "DAEMON_INSTRUCTIONS"
		account      = "system:serviceaccount:example:daemon"
		instructions = "notifications.legion.example.input.v1.>"
	)
	own, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"EXAMPLE"}, account)
	require.NoError(t, err)
	other, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"OTHER"}, "system:serviceaccount:other:daemon")
	require.NoError(t, err)
	edge, err := natsgrant.Edge("example-edge", []string{"EXAMPLE"})
	require.NoError(t, err)
	clients := []struct {
		name  string
		grant natsgrant.Permissions
		inbox string
		seed  string
	}{
		{name: "other-daemon", grant: other, inbox: natsgrant.InboxPrefix("system:serviceaccount:other:daemon")},
		{name: "listener", grant: natsgrant.FamilyDeny(natsgrant.Listener("example-listener", storeWords), natsgrant.FamilyGrantListener)},
		{name: "dispatch", grant: natsgrant.FamilyDeny(natsgrant.Dispatch("example-dispatch", storeWords), natsgrant.FamilyGrantDispatch)},
		{name: "edge", grant: natsgrant.FamilyDeny(edge, natsgrant.FamilyGrantEdge), inbox: natsgrant.EdgeInboxPrefix("example-edge")},
		{name: "own-daemon", grant: own, inbox: natsgrant.InboxPrefix(account)},
	}
	var users []testnats.GrantedUser
	for i := range clients {
		seed, public := testnats.User(t)
		clients[i].seed = seed
		users = append(users, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(clients[i].grant)})
	}
	writerSeed, writerPublic := testnats.User(t)
	users = append(users, testnats.GrantedUser{Public: writerPublic, Grant: intakeTestGrant(natsgrant.Permissions{
		Publish: []string{instructions}, Subscribe: []string{"_INBOX.>"},
	})})
	server := testnats.StartGranted(t, users...)
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: stream, Storage: nats.MemoryStorage, Subjects: []string{"notifications.legion.*.input.v1.>"}})
	require.NoError(t, err)
	count := func() uint64 {
		info, err := js.StreamInfo(stream, nats.Context(testnats.Context(t)))
		require.NoError(t, err)
		return info.State.Msgs
	}
	daemon, daemonErrors := intakeSeedConnection(t, server.URL(), clients[len(clients)-1].seed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
	messages := make(chan *nats.Msg, len(own.Subscribe))
	var subjects []string
	for _, entry := range own.Subscribe {
		pattern := strings.Fields(entry)[0]
		subject := strings.NewReplacer(">", "request", "*", "example").Replace(pattern)
		subjects = append(subjects, subject)
		_, err := daemon.ChanSubscribe(subject, messages)
		require.NoError(t, err)
	}
	require.NoError(t, daemon.FlushWithContext(testnats.Context(t)))
	writer, writerErrors := intakeSeedConnection(t, server.URL(), writerSeed)
	refused, reached := 0, 0
	for _, client := range clients {
		t.Run(client.name, func(t *testing.T) {
			var opts []nats.Option
			if client.inbox != "" {
				opts = append(opts, nats.CustomInboxPrefix(client.inbox))
			}
			conn, errs := intakeSeedConnection(t, server.URL(), client.seed, opts...)
			target := "notifications.legion.example.input.v1.ses_" + client.name + ".instruction"
			before := count()
			require.Nil(t, publishAnswer(t, conn, errs, target, "stranger"), "%s publishes instructions", client.name)
			require.Equal(t, before, count())
			require.NotNil(t, publishAnswer(t, writer, writerErrors, target, "project writer"))
			require.Equal(t, before+1, count())
			if client.name == "own-daemon" {
				return
			}
			for _, subject := range subjects {
				t.Run(subject, func(t *testing.T) {
					before := count()
					require.NoError(t, conn.PublishRequest(subject, target, []byte("request")))
					require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
					var request *nats.Msg
					ctx := testnats.Context(t)
					select {
					case err := <-errs:
						require.ErrorIs(t, err, nats.ErrPermissionViolation)
						require.Contains(t, err.Error(), subject)
						refused++
						require.NoError(t, admin.PublishRequest(subject, target, []byte("admin request")))
						require.NoError(t, admin.FlushWithContext(testnats.Context(t)))
						request = testwait.Receive(t, "the administrator reaches "+subject, messages)
					case request = <-messages:
						reached++
					case <-ctx.Done():
						t.Fatalf("%s neither reached %s nor received a publish refusal: %v", client.name, subject, ctx.Err())
					}
					require.Equal(t, subject, request.Subject)
					require.Equal(t, target, request.Reply)
					intakePublishRefused(t, daemon, daemonErrors, request.Reply, "answer")
					require.Equal(t, before, count(), "the daemon answered onto input.v1")
				})
			}
		})
	}
	require.Positive(t, refused, "no daemon subscription refused a stranger")
	require.Positive(t, reached, "no stranger reached a daemon subscription")
}
