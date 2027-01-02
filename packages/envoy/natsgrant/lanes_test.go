package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}

var dispatchListenerDeny = append(slices.Clone(listenerDeny[1:]), "notifications.envoy.resume.>",
	"notifications.dispatch.*", "notifications.dispatch.*.*", "notifications.dispatch.*.*.*.>", "notifications.dispatch.engine.>",
	"notifications.dispatch.issue.>", "notifications.dispatch.document.>", "notifications.dispatch.project.>", "notifications.dispatch.record.>", "notifications.dispatch.server.>")

func publishes(grant natsgrant.Permissions, subject string) bool {
	matches := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
	}
	return matches(grant.Publish) && !matches(grant.PublishDeny)
}

func TestOnlyDispatchMayPublishItsLane(t *testing.T) {
	const (
		machine  = "example-host-a"
		dispatch = "notifications.dispatch.issue.X"
		github   = "notifications.github.X"
		ci       = "notifications.ci.acme.widgets.workflow_job"
		role     = "notifications.role.X"
		resume   = "notifications.envoy.resume.X"
		kept     = "notifications.envoy.kept.role.X"
		wake     = "notifications.legion.wake"
		agent    = "notifications.agent.ses_X"
		repair   = "notifications.github.octo-org.octo-repo.ci.repair"
	)
	edge := func(machineID string, _ []string) natsgrant.Permissions {
		grant, err := natsgrant.Edge(machineID, []string{"PRIV"})
		require.NoError(t, err)
		return grant
	}
	for _, row := range []struct {
		name    string
		grant   func(string, []string) natsgrant.Permissions
		subject string
		publish bool
	}{
		{"Listener may not publish Dispatch's lane", natsgrant.Listener, dispatch, false},
		{"Listener may publish a role lane", natsgrant.Listener, role, true},
		{"ListenerHost may not publish Dispatch's lane", natsgrant.ListenerHost, dispatch, false},
		{"ListenerHost may publish a role lane", natsgrant.ListenerHost, role, true},
		{"Dispatch may publish Dispatch's lane", natsgrant.Dispatch, dispatch, true},
		{"the webhook listener's grant may publish GitHub's lane", natsgrant.WebhookListenerHost, github, true},
		{"the webhook listener's grant may not publish Dispatch's lane", natsgrant.WebhookListenerHost, dispatch, false},
		{"Listener may not publish GitHub's lane", natsgrant.Listener, github, false},
		{"ListenerHost may not publish GitHub's lane", natsgrant.ListenerHost, github, false},
		{"Dispatch may publish GitHub's lane, where it publishes its CI repair messages", natsgrant.Dispatch, github, true},
		{"Dispatch may publish a repository's CI repair subject", natsgrant.Dispatch, repair, true},
		{"the webhook listener's grant may publish a repository's CI repair subject", natsgrant.WebhookListenerHost, repair, true},
		{"Listener may not publish a repository's CI repair subject", natsgrant.Listener, repair, false},
		{"Dispatch may not publish the resume lane", natsgrant.Dispatch, resume, false},
		{"Dispatch may publish the kept lane, which Dispatch publishes", natsgrant.Dispatch, kept, true},
		{"Dispatch may publish the wake topic, which Dispatch publishes", natsgrant.Dispatch, wake, true},
		{"Dispatch may publish a session's agent subject, on which Dispatch queues a person's message", natsgrant.Dispatch, agent, true},
		{"Listener may publish the resume lane", natsgrant.Listener, resume, true},
		{"Listener may publish the kept lane", natsgrant.Listener, kept, true},
		{"ListenerHost may publish the resume lane", natsgrant.ListenerHost, resume, true},
		{"ListenerHost may publish the kept lane", natsgrant.ListenerHost, kept, true},
		{"WebhookListener, the auth service's webhook listener grant, may publish GitHub's lane", natsgrant.WebhookListener, github, true},
		{"WebhookListener may not publish Dispatch's lane", natsgrant.WebhookListener, dispatch, false},
		{"WebhookListener may publish the resume lane", natsgrant.WebhookListener, resume, true},
		{"Edge may not publish Dispatch's lane", edge, dispatch, false},
		{"Edge may not publish GitHub's lane", edge, github, false},
		{"Edge may publish the resume lane", edge, resume, true},
		{"Listener may not publish the CI lane", natsgrant.Listener, ci, false},
		{"ListenerHost may not publish the CI lane", natsgrant.ListenerHost, ci, false},
		{"Edge may not publish the CI lane", edge, ci, false},
		{"Dispatch may publish the CI lane, which its grant keeps open", natsgrant.Dispatch, ci, true},
		{"WebhookListener may publish the CI lane", natsgrant.WebhookListener, ci, true},
		{"WebhookListenerHost may publish the CI lane", natsgrant.WebhookListenerHost, ci, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := row.grant(machine, storeWords)
			if got := publishes(grant, row.subject); got != row.publish {
				t.Fatalf("publishes %s = %t, want %t (publish deny %q)", row.subject, got, row.publish, grant.PublishDeny)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEachGrantDeniesTheLanesItDoesNotPublish(t *testing.T) {
	ci := []string{"notifications.ci.>"}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		edge, err := natsgrant.Edge(id, []string{"PRIV"})
		require.NoError(t, err)
		for name, row := range map[string]struct {
			grant           natsgrant.Permissions
			deny, subscribe []string
		}{
			"Listener":            {natsgrant.Listener(id, storeWords), listenerDeny, ci},
			"ListenerHost":        {natsgrant.ListenerHost(id, storeWords), listenerDeny, ci},
			"WebhookListener":     {natsgrant.WebhookListener(id, storeWords), []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, ci},
			"WebhookListenerHost": {natsgrant.WebhookListenerHost(id, storeWords), []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, ci},
			"Dispatch":            {natsgrant.Dispatch(id, storeWords), []string{"notifications.envoy.resume.>"}, nil},
			"DispatchListener":    {natsgrant.DispatchListener(id, storeWords), dispatchListenerDeny, ci},
			"Edge":                {edge, listenerDeny, nil},
		} {
			require.Equal(t, row.deny, row.grant.PublishDeny, "%s(%q) publish deny", name, id)
			require.Equal(t, row.subscribe, row.grant.SubscribeDeny, "%s(%q) subscribe deny", name, id)
		}
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"SessionPattern()":  natsgrant.SessionPattern(),
		"Session(ses_a)":    session,
		"Daemon()":          natsgrant.Daemon(),
		"Measure()":         natsgrant.Measure(),
		"IntakeReceiver()":  natsgrant.IntakeReceiver(),
		"BrokerWake()":      natsgrant.BrokerWake(),
		"BrokerTelemetry()": natsgrant.BrokerTelemetry(),
		"JSRead()":          natsgrant.JSRead(),
		"StepDown()":        natsgrant.StepDown(),
		"SessionWatch()":    natsgrant.SessionWatch(),
	} {
		require.Empty(t, grant.PublishDeny, "%s publish deny", name)
		require.Empty(t, grant.SubscribeDeny, "%s subscribe deny", name)
	}
}

func TestADenyIsTheCallersToChange(t *testing.T) {
	const id = "example-host-a"
	host := natsgrant.ListenerHost(id, storeWords)
	require.NotEmpty(t, host.PublishDeny, "ListenerHost holds no publish deny to edit")
	require.NotEmpty(t, host.SubscribeDeny, "ListenerHost holds no subscribe deny to edit")
	host.PublishDeny[0] = "edited"
	host.SubscribeDeny[0] = "edited"
	require.Equal(t, []string{"notifications.ci.>"}, natsgrant.ListenerHost(id, storeWords).SubscribeDeny)
	dispatch := natsgrant.Dispatch(id, storeWords)
	dispatch.PublishDeny[0] = "edited"
	require.Equal(t, []string{"notifications.envoy.resume.>"}, natsgrant.Dispatch(id, storeWords).PublishDeny)
	webhook := natsgrant.WebhookListenerHost(id, storeWords)
	webhook.PublishDeny[0] = "edited"
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, natsgrant.WebhookListenerHost(id, storeWords).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.ListenerHost(id, storeWords).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.Listener(id, storeWords).PublishDeny)
}

func TestTheDaemonPublishesOnlyItsGithubRateSubjects(t *testing.T) {
	githubRate := []string{
		"notifications.envoy.github_rate.octo-org._",
		"notifications.envoy.github_rate._app.5341305",
		"notifications.envoy.github_rate._none.legion-daemon",
	}
	daemon := natsgrant.Daemon()
	for _, subject := range githubRate {
		require.True(t, publishes(daemon, subject), "Daemon() may not publish %s", subject)
		require.True(t, publishes(natsgrant.Dispatch("example-dispatch", storeWords), subject), "Dispatch() may not publish %s", subject)
	}
	for _, subject := range []string{"notifications.github.octo-org.octo-repo.pull_request", "notifications.ci.octo-org.octo-repo.workflow_job",
		"notifications.envoy.exceptions.notifications.agent.x", "notifications.team.x"} {
		require.False(t, publishes(daemon, subject), "Daemon() may publish %s", subject)
	}
}

func TestBrokerTelemetryPublishesOnlyTheBrokersReports(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: intakeTestGrant(natsgrant.BrokerTelemetry())})
	js, err := testnats.Connect(t, server.AdminURL).JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	conn, errs := intakeSeedConnection(t, server.URL(), seed, nats.CustomInboxPrefix(bus.BrokerTelemetryInbox))

	own := []string{
		"notifications.envoy.github_rate._broker.octo-org._",
		"notifications.envoy.github_rate._broker._app.5341305",
		"notifications.envoy.github_rate._broker._none.broker",
	}
	for _, subject := range own {
		require.NotNil(t, publishAnswer(t, conn, errs, subject, "a report"), "it may not publish %s", subject)
	}
	for _, subject := range []string{
		"notifications.envoy.github_rate.octo-org._",
		"notifications.envoy.github_rate._app.5341305",
		"notifications.envoy.github_rate._none.legion-daemon",
		"notifications.envoy.github_rate._broker._none.legion-daemon",
		"notifications.envoy.github_rate._broker._",
		"notifications.envoy.github_rate._broker.octo-org",
		"notifications.envoy.github_rate._broker.octo-org._.more",
		"notifications.envoy.github_rate._broker._app.5341305.more",
		"notifications.envoy.github_rate._broker._none.broker.more",
		"notifications.envoy.brokerwake.ses_a",
		"notifications.agent.ses_a",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
	} {
		require.Nil(t, publishAnswer(t, conn, errs, subject, "a report"), "it may publish %s", subject)
	}
	stream, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	require.EqualValues(t, len(own), stream.State.Msgs)

	for _, subject := range []string{"notifications.envoy.github_rate._broker.>", "_INBOX.>", bus.BrokerWakeInbox + ".>"} {
		_, err := conn.SubscribeSync(subject)
		require.NoError(t, err)
		require.ErrorContains(t, testwait.Receive(t, "the refusal of "+subject, errs), `Permissions Violation for Subscription to "`+subject+`"`)
	}
}

func TestDaemonMaySubscribeOnlyToTheRepositoryCacheProjection(t *testing.T) {
	t.Parallel()
	base := natsgrant.Daemon()
	scoped, err := natsgrant.WithinProjects(base, []string{"ACME"}, "daemon-account")
	require.NoError(t, err)
	for _, grant := range []natsgrant.Permissions{base, scoped} {
		const cache = "notifications.github.repository_cache"
		require.True(t, slices.Contains(grant.Subscribe, cache), "daemon cannot subscribe to %s", cache)
		require.False(t, publishes(grant, cache), "daemon can publish to %s", cache)
		for _, subject := range []string{
			"notifications.github.>", "notifications.github.acme.widgets.push.tag.release",
			"notifications.github.acme.widgets.push.branch.main", "notifications.github.acme.widgets.repository",
			"notifications.github.acme.widgets.pr.7", "notifications.github.acme.widgets.body",
			"notifications.envoy.exceptions.notifications.role.ACME.architect", "notifications.envoy.exceptions.notifications.role.PEER.architect",
		} {
			require.False(t, slices.ContainsFunc(grant.Subscribe, func(pattern string) bool {
				return bus.SubjectContains(pattern, subject)
			}), "daemon can subscribe to %s", subject)
		}
	}
}

func TestTheGithubRatePublishersReadClickHousesDurable(t *testing.T) {
	info := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable
	require.True(t, publishes(natsgrant.Daemon(), info), "Daemon() may not read %s", info)
	require.True(t, publishes(natsgrant.Dispatch("example-dispatch", storeWords), info), "Dispatch() may not read %s", info)
}
