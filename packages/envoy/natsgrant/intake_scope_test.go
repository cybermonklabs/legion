package natsgrant_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// reaching is each entry of allow, a subscribe entry's queue group left out, that admits a subject
// pattern also matches (nats-server's SubjectsCollide), unless an entry of deny refuses every
// subject pattern matches.
func reaching(allow, deny []string, pattern string) []string {
	if slices.ContainsFunc(deny, func(entry string) bool { return bus.SubjectContains(entry, pattern) }) {
		return nil
	}
	var found []string
	for _, entry := range allow {
		subject, _, _ := strings.Cut(entry, " ")
		if natsserver.SubjectsCollide(subject, pattern) {
			found = append(found, entry)
		}
	}
	return found
}

// hearing is each subscribe entry of grant that admits subject, as reaching reads it.
func hearing(grant natsgrant.Permissions, subject string) []string {
	return reaching(grant.Subscribe, grant.SubscribeDeny, subject)
}

func TestTheReceiverGrantReadsNoCIStore(t *testing.T) {
	grant := natsgrant.IntakeReceiver()
	require.Equal(t, []string{bus.IntakeReceiverInbox + ".>"}, grant.Subscribe)
	for _, forbidden := range []string{
		"$KV.>", "$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket,
		"$JS.API.STREAM.MSG.GET.KV_" + bus.IntakeHeldBucket,
		"$JS.API.STREAM.INFO.KV_" + bus.IntakeHeldBucket,
		"$JS.API.STREAM.MSG.GET." + bus.IntakeDeliveriesStream,
		"$JS.API.CONSUMER.CREATE.>", "$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>", "$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.INFO." + bus.Stream,
		bus.CIRevisionSubjectPrefix + ">", "notifications.>",
	} {
		for _, allow := range grant.Publish {
			require.False(t, natsserver.SubjectsCollide(allow, forbidden), "%s reaches %s", allow, forbidden)
		}
	}
	for _, allow := range grant.Publish {
		for _, bucket := range []string{bus.CIStateBucket, bus.IntakeHeldBucket, bus.IntakeStateBucket, bus.WebhookRedeliveryBucket} {
			require.NotContains(t, allow, bucket, "receiver reaches bucket %s", bucket)
		}
	}
}

// The processor's grant publishes no lane of Dispatch's, no role, agent or legion lane and no
// subject of the daemon's merge decisions, and of notifications.> only the GitHub and Slack
// subjects the listener's grants publish and the CI lane's, notifications.ci.>, which it alone of
// intake's grants publishes (TestOnlyTheProcessorGrantOfIntakeReachesTheCILane). Its consumer
// creates name only the four limits streams its ordered consumers read, and it subscribes its reply
// inbox and the coverage ask alone.
func TestTheProcessorsGrantPublishesNoMergeOrDispatchSubject(t *testing.T) {
	grant := natsgrant.IntakeProcessor()
	require.Equal(t, []string{bus.IntakeProcessorInbox + ".>", bus.IntakeCoverageAskSubject}, grant.Subscribe)
	allowedNotifications := []string{contracts.GithubTopicPrefix + ">", contracts.SlackSubject("*", "*", ">"), bus.CISubjects + ".>"}
	for _, allow := range grant.Publish {
		if natsserver.SubjectsCollide(allow, "notifications.>") {
			require.Contains(t, allowedNotifications, allow, "a lane other than GitHub, Slack or the CI lane")
		}
		for _, forbidden := range []string{"dispatch.>", "notifications.dispatch.>", "notifications.legion.>", "notifications.role.>", "notifications.agent.>", "notifications.merge.>", "$JS.API.DIRECT.GET.>"} {
			require.False(t, natsserver.SubjectsCollide(allow, forbidden), "%s reaches %s", allow, forbidden)
		}
		if strings.HasPrefix(allow, "$JS.API.CONSUMER.CREATE.") {
			require.Contains(t, []string{
				"$JS.API.CONSUMER.CREATE.OBJ_" + bus.IntakeBodiesBucket + ".>",
				"$JS.API.CONSUMER.CREATE.OBJ_" + bus.IntakeCIPendingBodiesBucket + ".>",
				"$JS.API.CONSUMER.CREATE.KV_" + bus.CIStateBucket + ".>",
				"$JS.API.CONSUMER.CREATE.KV_" + bus.WebhookRedeliveryBucket + ".>",
			}, allow)
		}
		require.NotContains(t, allow, bus.CIEventsStream, "%s is a JetStream call of %s, which the CI lane's publish needs none of", allow, bus.CIEventsStream)
	}
	require.True(t, publishes(grant, contracts.GithubTopicPrefix+"example.repo.pr.1.opened"))
	require.True(t, publishes(grant, contracts.SlackSubject("team", "channel", "message")))
	require.True(t, publishes(grant, contracts.SlackThreadSubject("team", "channel", "123.456", "message")))
	require.True(t, publishes(grant, bus.CISubjects+".example.repo.workflow_job"))
}

// Of intake's grants, every row of grantTable an intake program holds, only the processor's
// reaches the CI lane: no other publishes on the notifications.ci family, publishes or subscribes
// a pending subject or a subject of the pending body store, or makes a JetStream call that reads
// the pending stream or the pending body store. The processor publishes a pending copy and the
// pending fence, puts a pending body, reads a copy by its subject and pulls the pending durable.
// The control is a grant of every subject, which reaches each.
func TestOnlyTheProcessorGrantOfIntakeReachesTheCILane(t *testing.T) {
	const ciLane = "notifications.ci.>"
	pendingCarriers := []string{bus.IntakeCIPendingSubjects + ".>", "$O." + bus.IntakeCIPendingBodiesBucket + ".>"}
	var pendingReads []string
	for _, stream := range []string{bus.IntakeCIPendingStream, "OBJ_" + bus.IntakeCIPendingBodiesBucket} {
		pendingReads = append(pendingReads,
			"$JS.API.STREAM.INFO."+stream,
			"$JS.API.STREAM.MSG.GET."+stream,
			"$JS.API.DIRECT.GET."+stream+".>",
			"$JS.API.CONSUMER.CREATE."+stream+".>",
			"$JS.API.CONSUMER.MSG.NEXT."+stream+".*",
			"$JS.API.STREAM.PURGE."+stream,
		)
	}
	reaches := func(grant natsgrant.Permissions) []string {
		found := reaching(grant.Publish, grant.PublishDeny, ciLane)
		for _, carrier := range pendingCarriers {
			found = append(found, reaching(grant.Publish, grant.PublishDeny, carrier)...)
			found = append(found, reaching(grant.Subscribe, grant.SubscribeDeny, carrier)...)
		}
		for _, read := range pendingReads {
			found = append(found, reaching(grant.Publish, grant.PublishDeny, read)...)
		}
		return found
	}
	grants := grantTable(t)
	walked := 0
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		if !strings.HasPrefix(call, "Intake") || call == "IntakeProcessor()" {
			continue
		}
		walked++
		t.Run(call, func(t *testing.T) {
			require.Empty(t, reaches(grants[call]), "%s reaches the CI lane or its pending stores", call)
		})
	}
	require.NotZero(t, walked, "grantTable holds no intake grant but the processor's, so the walk held none")
	t.Run("IntakeProcessor()", func(t *testing.T) {
		processor := grants["IntakeProcessor()"]
		for _, subject := range []string{
			bus.CISubjects + ".example-owner.example_repo.workflow_job",
			bus.CISubjects + ".example-owner.example_repo.workflow_run",
			bus.CISubjects + ".example-owner.example_repo.check_run",
			bus.IntakeCIPendingSubjects + ".github.0123456789abcdef0123456789abcdef.attempt.copy",
			bus.IntakeCIPendingFenceSubject,
			"$O." + bus.IntakeCIPendingBodiesBucket + ".C.chunk",
			"$O." + bus.IntakeCIPendingBodiesBucket + ".M.meta",
			"$JS.API.STREAM.MSG.GET." + bus.IntakeCIPendingStream,
			"$JS.API.CONSUMER.MSG.NEXT." + bus.IntakeCIPendingStream + "." + bus.IntakeCIPendingDurable,
			"$JS.API.CONSUMER.INFO." + bus.IntakeCIPendingStream + "." + bus.IntakeCIPendingDurable,
		} {
			require.True(t, publishes(processor, subject), "the processor does not publish %s", subject)
		}
	})
	t.Run("control: a grant of every subject reaches each", func(t *testing.T) {
		found := reaches(natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})
		require.Len(t, found, 1+2*len(pendingCarriers)+len(pendingReads), "%q", found)
	})
}

// Dispatch's grant and the processor's alone hold the coverage ask, each its own half of it:
// Dispatch publishes the ask and subscribes its own machine's reply family, which no other
// machine's reply reaches, and holds no subject of the processor's state bucket; the processor
// subscribes the ask and publishes every answer. The walk takes every row of grantTable, so a
// grant added later is held to it with no edit here. The control is a grant of every subject,
// which holds both halves.
func TestOnlyDispatchAndTheProcessorHoldTheCoverageAsk(t *testing.T) {
	ask := bus.IntakeCoverageAskSubject
	replies := bus.IntakeCoverageReplySubjects + ".>"
	type halves struct{ publishAsk, subscribeAsk, publishReply, subscribeReply []string }
	held := func(grant natsgrant.Permissions) halves {
		return halves{
			publishAsk:     reaching(grant.Publish, grant.PublishDeny, ask),
			subscribeAsk:   reaching(grant.Subscribe, grant.SubscribeDeny, ask),
			publishReply:   reaching(grant.Publish, grant.PublishDeny, replies),
			subscribeReply: reaching(grant.Subscribe, grant.SubscribeDeny, replies),
		}
	}
	grants := grantTable(t)
	var machines []string
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		name, argument, _ := strings.Cut(call, "(")
		machine := strings.TrimSuffix(argument, ")")
		grant := grants[call]
		t.Run(call, func(t *testing.T) {
			got := held(grant)
			switch name {
			case "Dispatch":
				machines = append(machines, machine)
				require.Equal(t, halves{
					publishAsk:     []string{ask},
					subscribeReply: []string{bus.IntakeCoverageReplyPrefix(machine) + ".>"},
				}, got, "%s's half of the coverage ask", call)
				for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
					require.NotContains(t, entry, bus.IntakeStateBucket, "%s holds %q, a subject of the processor's state bucket", call, entry)
				}
			case "IntakeProcessor":
				require.Equal(t, halves{
					subscribeAsk: []string{ask},
					publishReply: []string{replies},
				}, got, "%s's half of the coverage ask", call)
			default:
				require.Equal(t, halves{}, got, "%s holds the coverage ask", call)
			}
		})
	}
	require.Len(t, machines, 3, "grantTable's Dispatch rows")
	for _, machine := range machines {
		for _, other := range machines {
			if other == machine {
				continue
			}
			reply := bus.IntakeCoverageReplyPrefix(other) + ".nonce"
			require.Empty(t, hearing(natsgrant.Dispatch(machine), reply), "Dispatch(%s) hears %s, Dispatch(%s)'s answer", machine, reply, other)
		}
	}
	t.Run("a dotted machine id is one token of its reply family", func(t *testing.T) {
		dotted, plain := "dispatch.example.internal", "dispatch"
		require.Equal(t, bus.IntakeCoverageReplySubjects+".dispatch%2Eexample%2Einternal", bus.IntakeCoverageReplyPrefix(dotted))
		require.Empty(t, hearing(natsgrant.Dispatch(plain), bus.IntakeCoverageReplyPrefix(dotted)+".nonce"))
		require.NotEmpty(t, hearing(natsgrant.Dispatch(dotted), bus.IntakeCoverageReplyPrefix(dotted)+".nonce"))
	})
	t.Run("control: a grant of every subject holds both halves", func(t *testing.T) {
		got := held(natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})
		require.Equal(t, halves{publishAsk: []string{">"}, subscribeAsk: []string{">"}, publishReply: []string{">"}, subscribeReply: []string{">"}}, got)
	})
}
