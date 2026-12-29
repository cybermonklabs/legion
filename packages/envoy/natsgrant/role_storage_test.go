package natsgrant_test

import (
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var (
	plainRole  = rolelease.Role{Project: "ACME", Name: "reviewer"}
	legionRole = rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}
)

func engineNotices(t *testing.T) []string {
	t.Helper()
	var subjects []string
	for _, role := range []rolelease.Role{plainRole, legionRole} {
		for _, public := range []rolelease.Answer{rolelease.Yes, rolelease.No} {
			for _, from := range []rolelease.Sender{
				{Kind: rolelease.CallerSession, Principal: "ann", Session: "ses_a"},
				{Kind: rolelease.CallerDispatch, Principal: "dispatch"},
			} {
				copied, err := rolelease.NewCopy(rolelease.Message{
					To: role, Public: func(string) rolelease.Answer { return public }, From: from, ID: "m1", Origin: "notifications.role.ACME.reviewer",
					NoticeID: strings.Repeat("a", 32), NoticeEventID: strings.Repeat("b", 32),
				})
				require.NoError(t, err)
				subjects = append(subjects, copied.NoticeTo)
			}
		}
		subjects = append(subjects, bus.KeptDaemonPrefix+"ACME."+role.Key())
	}
	return subjects
}

func engineSubjects(t *testing.T) []string {
	t.Helper()
	var subjects []string
	for _, bucket := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket, bus.RoleOutcomesBucket,
		native.PresenceBucket, native.MarksBucket, bus.PrivateProjectsBucket,
	} {
		subjects = append(subjects, "$JS.API.STREAM.INFO.KV_"+bucket, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
	}
	const leases = "KV_" + bus.RoleLeasesBucket
	shared, err := listenerwire.ProjectWakeSubject("ACME", false)
	require.NoError(t, err)
	private, err := listenerwire.ProjectWakeSubject("ACME", true)
	require.NoError(t, err)
	copyID := rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerDispatch}, "m1", plainRole)
	for n := range topology.RoleMailStreams {
		subjects = append(subjects, "$JS.API.STREAM.INFO."+n.Name(), "$JS.API.STREAM.MSG.GET."+n.Name(), "$JS.API.STREAM.PURGE."+n.Name(),
			n.Prefix()+plainRole.Key()+"."+copyID)
	}
	return slices.Concat(subjects, engineNotices(t), []string{
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.STREAM.PURGE." + leases,
		"$JS.API.STREAM.MSG.DELETE." + leases,
		"$JS.API.STREAM.MSG.DELETE.KV_" + bus.RoleSuccessionBucket,
		"$JS.API.STREAM.PURGE.KV_" + bus.RoleSuccessionBucket,
		"$JS.API.STREAM.PURGE.KV_" + bus.RoleGroupsBucket,
		"$JS.API.STREAM.PURGE.KV_" + bus.RoleGroupsCopyBucket,
		"$JS.API.CONSUMER.CREATE." + leases + ".watch.$KV." + bus.RoleLeasesBucket + ".>",
		"$JS.API.CONSUMER.DELETE." + leases + ".watch",
		"$JS.FC." + leases + ".watch.x1",
		"$KV." + bus.RoleLeasesBucket + "." + plainRole.Key(),
		"$KV." + bus.RoleLeasesBucket + "." + legionRole.Key(),
		"$KV." + bus.RoleSuccessionBucket + "." + rolelease.SuspendedKey(plainRole),
		"$KV." + bus.RoleGroupsBucket + "." + bus.RoleGroupSmall,
		"$KV." + bus.RoleGroupsBucket + "." + bus.RoleGroupRest,
		"$KV." + bus.RoleGroupsCopyBucket + "." + bus.RoleGroupSmall,
		"$KV." + bus.RoleGroupsCopyBucket + "." + bus.RoleGroupRest,
		"$KV." + bus.RoleOutcomesBucket + "." + copyID,
		contracts.LegionNoticeTopicPrefix + "wake",
		shared,
		private,
		"$SYS.REQ.USER.INFO",
	})
}

func TestTheRoleStorageGrantIsWhatTheEngineSends(t *testing.T) {
	t.Parallel()
	grant := natsgrant.RoleStorage()
	sent := engineSubjects(t)
	for _, subject := range sent {
		require.True(t, serverPublishes(grant, subject), "the engine sends %s, and the grant refuses it", subject)
	}
	for _, entry := range grant.Publish {
		require.True(t, slices.ContainsFunc(sent, func(subject string) bool { return natsserver.SubjectMatchesFilter(subject, entry) }),
			"the grant holds %s, and the engine sends nothing of it", entry)
		if strings.HasPrefix(entry, "$JS") || strings.HasPrefix(entry, "$KV") {
			require.NotEmpty(t, natsgrant.HeldEntryStream(entry), "%s names no stream", entry)
		}
	}
	require.Equal(t, []string{natsgrant.RoleStorageInbox + ".>"}, grant.Subscribe)
}

func TestTheRoleStorageGrantRefusesByName(t *testing.T) {
	t.Parallel()
	grant := natsgrant.RoleStorage()
	const fanout = "KV_" + native.FanoutBucket
	keys := ".$KV." + native.FanoutBucket + "."
	projects, err := native.ProjectsKey("owner", "ses_a")
	require.NoError(t, err)
	mark, err := native.MarkKey("owner", "ses_a")
	require.NoError(t, err)
	const marks = "KV_" + native.MarksBucket
	refused := append(slices.Concat(roleLeaseKeys, roleBarriers),
		"$KV."+native.MarksBucket+"."+mark,
		"$JS.API.DIRECT.GET."+marks,
		"$JS.API.DIRECT.GET."+marks+".$KV."+native.MarksBucket+"."+mark,
		"$JS.API.DIRECT.GET."+fanout+keys+projects,
		"$JS.API.DIRECT.GET."+fanout+keys+bus.FanoutReadinessKey,
		"$JS.API.DIRECT.GET."+fanout+keys+bus.FanoutCheckpointKeyPrefix+"0",
		"$JS.API.DIRECT.GET."+fanout,
		"$JS.API.STREAM.MSG.GET."+fanout,
		"$JS.API.STREAM.INFO."+fanout,
		"$KV."+native.FanoutBucket+"."+projects,
		bus.MailboxHoldBarrier,
		bus.NotificationsHoldBarrier,
		"$SYS.REQ.USER.AUTH",
		"$SYS.REQ.SERVER.PING.CONNZ",
		"$JS.API.INFO",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.MSG.GET."+bus.Stream,
		"$JS.API.STREAM.MSG.DELETE."+native.MailboxStream,
		"$JS.API.DIRECT.GET.KV_"+bus.RoleGroupsBucket+".$KV."+bus.RoleGroupsBucket+"."+bus.RoleGroupSmall,
		"$KV."+bus.RoleGroupsBucket+".other",
		"$KV."+bus.RoleGroupsCopyBucket+".other",
		"$JS.API.STREAM.INFO.KV_"+bus.RoleClaimBucket,
		"$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket,
		"notifications.envoy.mailbox.session.ses_a.c.m1",
		"notifications.envoy.kept.session.ACME.ses_a",
		"notifications.envoy.kept.role.reviewer",
		"notifications.envoy.deadletter.r.ACME.reviewer",
		"notifications.agent.ses_a",
		"envoy.roles.v1.send.session.ses_a.c",
		"envoy.live.session.ses_a.c",
		"_INBOX_envoy.session.ses_a.c.roles.x",
	)
	const leases = "KV_" + bus.RoleLeasesBucket
	var mail []string
	for n := range topology.RoleMailStreams {
		mail = append(mail, n.Name())
		refused = append(refused, "$JS.API.STREAM.MSG.DELETE."+n.Name())
	}
	for _, stream := range append(slices.Clone(mail),
		leases, bus.Stream, native.MailboxStream, fanout, topology.CIEventsStream,
		"KV_"+bus.RoleSuccessionBucket, "KV_"+bus.RoleGroupsBucket, "KV_"+bus.RoleGroupsCopyBucket, "KV_"+bus.RoleOutcomesBucket,
		"KV_"+bus.RoleClaimBucket, "KV_"+native.PresenceBucket, "KV_"+native.MarksBucket, "KV_"+bus.PrivateProjectsBucket,
	) {
		if stream != leases {
			refused = append(refused, "$JS.API.CONSUMER.CREATE."+stream+".c", "$JS.API.CONSUMER.CREATE."+stream+".c.>", "$JS.API.CONSUMER.DELETE."+stream+".c")
		}
		if !slices.Contains(append([]string{leases, "KV_" + bus.RoleSuccessionBucket, "KV_" + bus.RoleGroupsBucket, "KV_" + bus.RoleGroupsCopyBucket}, mail...), stream) {
			refused = append(refused, "$JS.API.STREAM.PURGE."+stream)
		}
		if stream != leases && stream != "KV_"+bus.RoleSuccessionBucket {
			refused = append(refused, "$JS.API.STREAM.MSG.DELETE."+stream)
		}
		refused = append(refused, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream, "$JS.API.STREAM.DELETE."+stream, "$JS.API.CONSUMER.MSG.NEXT."+stream+".c")
	}
	for _, bucket := range []string{bus.RoleClaimBucket, native.PresenceBucket, native.MarksBucket, bus.PrivateProjectsBucket} {
		refused = append(refused, "$KV."+bucket+".k")
	}
	for _, subject := range refused {
		require.False(t, serverPublishes(grant, literal(subject)), "the grant publishes %s", subject)
	}
	for _, inbox := range []string{"_INBOX.x", "_INBOX_envoy.role-service.x", "_INBOX_envoy.session.ses_a.c.x", "_INBOX_envoy.role-storage.service.legacy.x", bus.Stream} {
		require.False(t, serverAllows(grant.Subscribe, inbox), "the grant subscribes %s", inbox)
	}
}

func TestOnlyTheNamedWritersPublishInTheRoleServicesBuckets(t *testing.T) {
	t.Parallel()
	for bucket, writers := range map[string][]string{
		bus.RoleLeasesBucket:     {"RoleStorage()", "Operator(held)"},
		bus.RoleSuccessionBucket: {"RoleStorage()"},
		bus.RoleGroupsBucket:     {"RoleStorage()"},
		bus.RoleGroupsCopyBucket: {"RoleStorage()"},
		bus.RoleOutcomesBucket:   {"RoleStorage()"},
	} {
		var publish []string
		for name, grant := range grantTable(t) {
			if len(collisions(grant, []string{"$KV." + bucket + ".>"})) > 0 {
				publish = append(publish, name)
			}
		}
		require.ElementsMatch(t, writers, publish, "the grants that publish in %s", bucket)
	}
}

func TestOnlyTheRoleServiceDeletesInItsBuckets(t *testing.T) {
	t.Parallel()
	service := []string{"RoleStorage()"}
	for bucket, may := range map[string]struct{ purge, single []string }{
		bus.RoleLeasesBucket: {service, service}, bus.RoleSuccessionBucket: {service, service},
		bus.RoleGroupsBucket: {service, nil}, bus.RoleGroupsCopyBucket: {service, nil}, bus.RoleOutcomesBucket: {},
	} {
		stream := "KV_" + bucket
		var purge, single []string
		for name, grant := range grantTable(t) {
			if strings.HasPrefix(name, "Operator(") {
				continue
			}
			if len(collisions(grant, []string{"$JS.API.STREAM.PURGE." + stream})) > 0 {
				purge = append(purge, name)
			}
			if len(collisions(grant, []string{"$JS.API.STREAM.MSG.DELETE." + stream})) > 0 {
				single = append(single, name)
			}
		}
		require.ElementsMatch(t, may.purge, purge, "the grants that purge %s", stream)
		require.ElementsMatch(t, may.single, single, "the grants that delete a message of %s", stream)
	}
}

func TestNoSessionOrDaemonReadsTheGroups(t *testing.T) {
	t.Parallel()
	var reads []string
	for _, stream := range []string{"KV_" + bus.RoleGroupsBucket, "KV_" + bus.RoleGroupsCopyBucket} {
		reads = append(reads, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.DIRECT.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>", "$JS.API.CONSUMER.CREATE."+stream+".>")
	}
	for name, grant := range grantTable(t) {
		builder, _, _ := strings.Cut(name, "(")
		if strings.Contains(builder, "Session") || strings.Contains(builder, "Daemon") {
			require.Empty(t, collisions(grant, reads), "%s reads a group's record", name)
		}
	}
}

func TestEachRoleServiceCallIsItsCallersOwn(t *testing.T) {
	t.Parallel()
	const dotted = "host.example"
	ids := []string{"example-host-a", "example-dispatch", "example-hub", dotted}
	grants := grantTable(t)
	for name, grant := range map[string]natsgrant.Permissions{
		"Dispatch": natsgrant.Dispatch(dotted), "Listener": natsgrant.Listener(dotted), "ListenerHost": natsgrant.ListenerHost(dotted),
		"WebhookListener": natsgrant.WebhookListener(dotted), "WebhookListenerHost": natsgrant.WebhookListenerHost(dotted),
		"Host": natsgrant.Host(dotted), "Edge": edge(t, dotted, "PRIV"),
	} {
		grants[name+"("+dotted+")"] = grant
	}
	for name, grant := range grants {
		function, rest, _ := strings.Cut(name, "(")
		own, _, _ := strings.Cut(strings.TrimSuffix(rest, ")"), ",")
		for _, id := range ids {
			holders, err := native.RoleHoldersSubject(bus.ListenerSpelling(id))
			require.NoError(t, err)
			chain, err := native.RoleChainSubject(native.RoleChainCallerListener, bus.ListenerSpelling(id))
			require.NoError(t, err)
			require.Equal(t, function == "Dispatch" && own == id, serverPublishes(grant, holders), "%s publishes %s", name, holders)
			listens := slices.Contains([]string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Edge"}, function)
			require.Equal(t, listens && own == id, serverPublishes(grant, chain), "%s publishes %s", name, chain)
		}
	}
	for _, id := range []string{"", "a\x00b"} {
		for name, grant := range map[string]natsgrant.Permissions{"Dispatch": natsgrant.Dispatch(id), "Listener": natsgrant.Listener(id)} {
			require.Empty(t, collisions(grant, []string{native.RoleServicePrefix + ">"}), "%s(%q) calls the role service", name, id)
		}
	}
}
