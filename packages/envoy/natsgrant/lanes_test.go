package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// listenerDeny is the publish deny of every grant built on the listener grant: Dispatch's lane,
// which Dispatch's user alone publishes, GitHub's lane and the CI lane, which the user of the
// listener that receives GitHub's webhook publishes, and both stream barriers, which the held
// operator alone publishes. Each of those grants takes its own lanes off, and Dispatch's grant
// takes GitHub's lane and the CI lane off too.
var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}

// publishes reports whether a user holding grant may publish subject, as nats-server judges it: an
// allow entry matches the subject, and no deny entry does.
func publishes(grant natsgrant.Permissions, subject string) bool {
	matches := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
	}
	return matches(grant.Publish) && !matches(grant.PublishDeny)
}

// Check, over natsgrant's own grants, which a hub renders and the auth
// service answers a connection with: only Dispatch's NATS user may publish directly on Dispatch's
// lane, and only the user of the listener that receives GitHub's webhook and Dispatch's user may
// publish directly on GitHub's lane and on the CI lane (natsgrant.Dispatch says why Dispatch's
// grant keeps both open). The rows are infra/core's lanes_test.go rows, each set named by the
// natsgrant grant core wraps, then the rows of WebhookListener, the webhook listener's grant as
// the auth service answers it, then the rows of Edge, the edge listener's grant, to which the spec
// gives no lane. A session on a shared host user can still have a message stored under each lane,
// by a stream update that adds a subject transform or a republish, until each session of the host
// connects through the auth service with its own broker token, in place of the host user it
// shares with the listener; this test checks the deny alone. Every other grant built
// on the listener grant still publishes the rest of notifications.>, a role lane among them.
// Dispatch's user may publish a repository's CI repair subject, may not publish the listener's
// resume lane, and still publishes the kept lane, the wake topic and a session's agent subject.
// The listener sets keep the resume and kept lanes, and so does Edge the resume lane.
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
	edge := func(machineID string) natsgrant.Permissions {
		grant, err := natsgrant.Edge(machineID, []string{"PRIV"})
		require.NoError(t, err)
		return grant
	}
	for _, row := range []struct {
		name    string
		grant   func(string) natsgrant.Permissions
		subject string
		publish bool
	}{
		{"Listener may not publish Dispatch's lane", natsgrant.Listener, dispatch, false},
		{"Listener may publish a role lane", natsgrant.Listener, role, true},
		{"ListenerHost may not publish Dispatch's lane", natsgrant.ListenerHost, dispatch, false},
		{"ListenerHost may publish a role lane", natsgrant.ListenerHost, role, true},
		{"Host may not publish Dispatch's lane", natsgrant.Host, dispatch, false},
		{"Host may publish a role lane", natsgrant.Host, role, true},
		{"Dispatch may publish Dispatch's lane", natsgrant.Dispatch, dispatch, true},
		{"the webhook listener's grant may publish GitHub's lane", natsgrant.WebhookListenerHost, github, true},
		{"the webhook listener's grant may not publish Dispatch's lane", natsgrant.WebhookListenerHost, dispatch, false},
		{"Listener may not publish GitHub's lane", natsgrant.Listener, github, false},
		{"ListenerHost may not publish GitHub's lane", natsgrant.ListenerHost, github, false},
		{"Dispatch may publish GitHub's lane, where it publishes its CI repair messages", natsgrant.Dispatch, github, true},
		{"Dispatch may publish a repository's CI repair subject", natsgrant.Dispatch, repair, true},
		{"the webhook listener's grant may publish a repository's CI repair subject", natsgrant.WebhookListenerHost, repair, true},
		{"Listener may not publish a repository's CI repair subject", natsgrant.Listener, repair, false},
		{"Host may not publish a repository's CI repair subject", natsgrant.Host, repair, false},
		{"Host may not publish GitHub's lane", natsgrant.Host, github, false},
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
		{"Host, the user a host's sessions share, may not publish the CI lane", natsgrant.Host, ci, false},
		{"Edge may not publish the CI lane", edge, ci, false},
		{"Dispatch may publish the CI lane, which its grant keeps open", natsgrant.Dispatch, ci, true},
		{"WebhookListener may publish the CI lane", natsgrant.WebhookListener, ci, true},
		{"WebhookListenerHost may publish the CI lane", natsgrant.WebhookListenerHost, ci, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			grant := row.grant(machine)
			if got := publishes(grant, row.subject); got != row.publish {
				t.Fatalf("publishes %s = %t, want %t (publish deny %q)", row.subject, got, row.publish, grant.PublishDeny)
			}
		})
	}
}

// Each grant's deny lists, element for element, for each machine id the merge-base fixture names.
// TestEachGrantMatchesTheSetItReplaces compares the allow lists alone, and the lane deny adds deny
// entries alone, so these are the deny's own assertions: the listener grant's deny in every grant
// built on it, Edge's included, the lanes of each lane's one publisher taken off its own, GitHub's
// lane and the CI lane taken off Dispatch's too and the resume lane added to it, so Dispatch's deny
// is both stream barriers and the resume lane, the CI lane denied in the subscribe of every grant
// built on the listener grant but Edge's and Dispatch's, neither of whose subscribe allows reaches
// the lane (Dispatch's may not gain a deny before its pins pass this release: the pin mover holds
// the broker at a release whose Dispatch grant does not contain every serving Dispatch build's,
// natsgrant.Dispatch), and no deny in a session's, the daemon's, the measurement job's, the
// JetStream reader's, the leader step-down service's, the OSS Verify find-index runner's or the
// grant of the Job that makes its durable. The webhook listener's grants differ from the
// listener's in that deny and in the CI events stream's calls after the listener's publish list
// (webhook_ci_stream_test.go holds those).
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
			"Listener":            {natsgrant.Listener(id), listenerDeny, ci},
			"ListenerHost":        {natsgrant.ListenerHost(id), listenerDeny, ci},
			"Host":                {natsgrant.Host(id), listenerDeny, ci},
			"WebhookListener":     {natsgrant.WebhookListener(id), []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, ci},
			"WebhookListenerHost": {natsgrant.WebhookListenerHost(id), []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, ci},
			"Dispatch":            {natsgrant.Dispatch(id), []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier", "notifications.envoy.resume.>"}, nil},
			"Edge":                {edge, listenerDeny, nil},
		} {
			require.Equal(t, row.deny, row.grant.PublishDeny, "%s(%q) publish deny", name, id)
			require.Equal(t, row.subscribe, row.grant.SubscribeDeny, "%s(%q) subscribe deny", name, id)
		}
		for name, pair := range map[string][2]natsgrant.Permissions{
			"WebhookListener":     {natsgrant.Listener(id), natsgrant.WebhookListener(id)},
			"WebhookListenerHost": {natsgrant.ListenerHost(id), natsgrant.WebhookListenerHost(id)},
		} {
			require.Equal(t, append(slices.Clone(pair[0].Publish), "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS", "$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS",
				"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>"),
				pair[1].Publish, "%s(%q) publish", name, id)
			require.Equal(t, pair[0].Subscribe, pair[1].Subscribe, "%s(%q) subscribe", name, id)
		}
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"SessionPattern()":    natsgrant.SessionPattern(),
		"Session(ses_a)":      session,
		"Daemon()":            natsgrant.Daemon(),
		"Measure()":           natsgrant.Measure(),
		"IntakeReceiver()":    natsgrant.IntakeReceiver(),
		"JSRead()":            natsgrant.JSRead(),
		"StepDown()":          natsgrant.StepDown(),
		"OSSVFind()":          natsgrant.OSSVFind(),
		"OSSVFindConsumers()": natsgrant.OSSVFindConsumers(),
	} {
		require.Empty(t, grant.PublishDeny, "%s publish deny", name)
		require.Empty(t, grant.SubscribeDeny, "%s subscribe deny", name)
	}
}

// Each call builds its deny lists afresh: a caller that edits one grant's deny changes no later
// call's, and a grant that takes a lane off its own deny (WebhookListenerHost, Dispatch) changes
// no other grant's.
func TestADenyIsTheCallersToChange(t *testing.T) {
	const id = "example-host-a"
	host := natsgrant.Host(id)
	require.NotEmpty(t, host.PublishDeny, "Host holds no publish deny to edit")
	require.NotEmpty(t, host.SubscribeDeny, "Host holds no subscribe deny to edit")
	host.PublishDeny[0] = "edited"
	host.SubscribeDeny[0] = "edited"
	require.Equal(t, listenerDeny, natsgrant.Host(id).PublishDeny)
	require.Equal(t, []string{"notifications.ci.>"}, natsgrant.Host(id).SubscribeDeny)
	require.Equal(t, []string{"notifications.ci.>"}, natsgrant.ListenerHost(id).SubscribeDeny)
	dispatch := natsgrant.Dispatch(id)
	dispatch.PublishDeny[0] = "edited"
	require.Equal(t, []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier", "notifications.envoy.resume.>"}, natsgrant.Dispatch(id).PublishDeny)
	webhook := natsgrant.WebhookListenerHost(id)
	webhook.PublishDeny[0] = "edited"
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}, natsgrant.WebhookListenerHost(id).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.ListenerHost(id).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.Listener(id).PublishDeny)
}

// The daemon's grant publishes its GitHub API use by the github_rate subjects alone: each of the
// three subject forms contracts.GithubRateSubject builds (an installation's account, an App's own
// key, a program's none scope), and no other notification subject, GitHub's lane, which the
// daemon reads, and the CI lane among them. Dispatch's grant publishes the same github_rate
// subjects (its listener grant's notifications.> holds them, and no deny takes them away).
func TestTheDaemonPublishesOnlyItsGithubRateSubjects(t *testing.T) {
	githubRate := []string{
		"notifications.envoy.github_rate.octo-org._",
		"notifications.envoy.github_rate._app.5341305",
		"notifications.envoy.github_rate._none.legion-daemon",
	}
	daemon := natsgrant.Daemon()
	for _, subject := range githubRate {
		require.True(t, publishes(daemon, subject), "Daemon() may not publish %s", subject)
		require.True(t, publishes(natsgrant.Dispatch("example-dispatch"), subject), "Dispatch() may not publish %s", subject)
	}
	for _, subject := range []string{"notifications.github.octo-org.octo-repo.pull_request", "notifications.ci.octo-org.octo-repo.workflow_job",
		"notifications.envoy.exceptions.notifications.agent.x", "notifications.team.x"} {
		require.False(t, publishes(daemon, subject), "Daemon() may publish %s", subject)
	}
}

// Each github_rate publisher's grant reads ClickHouse's durable's info, which each pass reads
// before it publishes (githubrateevents.DurableReads): a publisher refused it would hold its
// messages for good.
func TestTheGithubRatePublishersReadClickHousesDurable(t *testing.T) {
	info := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable
	require.True(t, publishes(natsgrant.Daemon(), info), "Daemon() may not read %s", info)
	require.True(t, publishes(natsgrant.Dispatch("example-dispatch"), info), "Dispatch() may not read %s", info)
}
