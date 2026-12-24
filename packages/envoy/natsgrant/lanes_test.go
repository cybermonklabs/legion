package natsgrant_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// listenerDeny is the publish deny of every grant built on the listener grant: Dispatch's lane,
// which Dispatch's user alone publishes, and GitHub's lane and the CI lane, which the user of the
// listener that receives GitHub's webhook alone publishes. Each of those grants takes its own
// lanes off, and Dispatch's grant takes the CI lane off too.
var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// listenerDeny is the publish deny of every grant built on the listener grant: Dispatch's lane,
// which Dispatch's user alone publishes, and GitHub's lane, which the user of the listener that
// receives GitHub's webhook alone publishes. Each of those grants takes its own lane off.
var listenerDeny = []string{"notifications.dispatch.>", "notifications.github.>"}
=======
// storeServiceDeny pins each reserved protocol lane independently of the bus's list, so a
// misspelled or missing lane cannot make both its grant and its test forget it.
var storeServiceDeny = []string{
	"notifications.envoy.fanout.owner.>",
	"notifications.envoy.context.>",
	"notifications.envoy.authority.>",
	"notifications.envoy.deadletter.>",
	"notifications.envoy.writer.>",
	"notifications.envoy.retire.*",
	"notifications.envoy.agentinput.cut",
}

// catchupDelete is the delete of the catch-up service's durable on the notification stream, by its
// exact name: every grant's publish deny begins with it (TestEveryGrantDeniesTheCatchupDurablesDelete).
const catchupDelete = "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements"

// listenerDeny is the base grant's deny before a lane's publisher removes its own lane.
var listenerDeny = slices.Concat([]string{catchupDelete, "notifications.dispatch.>", "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>"})
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

// publishes reports whether a user holding grant may publish subject, as nats-server judges it: an
// allow entry matches the subject, and no deny entry does.
func publishes(grant natsgrant.Permissions, subject string) bool {
	matches := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
	}
	return matches(grant.Publish) && !matches(grant.PublishDeny)
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Check, over natsgrant's own grants, which a hub renders and the auth
// service answers a connection with: only Dispatch's NATS user may publish directly on Dispatch's
// lane, and only the user of the listener that receives GitHub's webhook may publish directly on
// GitHub's lane and on the CI lane, which Dispatch's grant also keeps open (natsgrant.Dispatch says
// why). The rows are infra/core's lanes_test.go rows, each set named by the natsgrant
// grant core wraps, then the rows of WebhookListener, the webhook listener's grant as the auth
// service answers it, then the rows of Edge, the edge listener's grant, to which the spec gives
// no lane. A session on a shared host user can still have a message stored under each lane, by a
// stream update that adds a subject transform or a republish, until each session of the host
// connects through the auth service with its own broker token, in place of the host user it
// shares with the listener; this test checks the deny alone. Every other grant built
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Check l5 of dispatch://INFRA-3589, over natsgrant's own grants, which a hub renders and the auth
// service answers a connection with: only Dispatch's NATS user may publish directly on Dispatch's
// lane, and only the user of the listener that receives GitHub's webhook may publish directly on
// GitHub's lane. The rows are infra/core's lanes_test.go rows, each set named by the natsgrant
// grant core wraps, then the rows of WebhookListener, the webhook listener's grant as the auth
// service answers it, then the rows of Edge, the edge listener's grant, to which the spec gives
// neither lane. A session on a shared host user can still have a message stored under either
// lane, by a stream update that adds a subject transform, until the host's sessions connect through
// the auth service (dispatch://INFRA-840); this test checks the deny alone. Every other grant built
=======
// Only Dispatch's NATS user may publish directly on Dispatch's lane, and only the user of the
// listener that receives GitHub's webhook may publish directly on GitHub's lane. infra/core's
// lanes_test.go checks the corresponding wrapper sets; this test also checks WebhookListener,
// the webhook listener's grant as the auth service answers it, and Edge, the edge listener's
// grant, which permits neither lane. No grant built on the listener grant holds the stream's
// update, so none can store a message under either lane by adding a subject transform
// (TestNoServingUserCanChangeTheNotificationStream); the comment on dispatchLane names the route a
// session on a shared host user still has. This test checks the deny alone. Every other grant built
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// on the listener grant still publishes the rest of notifications.>, a role lane among them.
// Dispatch's user may not publish the listener's resume lane, and still publishes the kept lane,
// the wake topic and a session's agent subject. The listener sets keep the resume and kept lanes,
// and so does Edge the resume lane.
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
		{"Dispatch may not publish GitHub's lane", natsgrant.Dispatch, github, false},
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

// No grant built on the listener grant may publish CI events directly. The broad notification
// allows need the CI deny; Edge's narrower allows reach no CI subject, and its deny stays pinned
// by TestEachGrantDeniesTheLanesItDoesNotPublish.
func TestNoGrantBuiltOnTheListenerGrantMayPublishCIEvents(t *testing.T) {
	const (
		machine = "example-host-a"
		ci      = "notifications.ci.acme.widget.workflow_job"
	)
	edge, err := natsgrant.Edge(machine, []string{"PRIV"})
	require.NoError(t, err)
	for _, row := range []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"Listener", natsgrant.Listener(machine)},
		{"ListenerHost", natsgrant.ListenerHost(machine)},
		{"Host", natsgrant.Host(machine)},
		{"WebhookListener", natsgrant.WebhookListener(machine)},
		{"WebhookListenerHost", natsgrant.WebhookListenerHost(machine)},
		{"Dispatch", natsgrant.Dispatch(machine)},
		{"Edge", edge},
	} {
		t.Run(row.name, func(t *testing.T) {
			require.False(t, publishes(row.grant, ci), "publishes %s (publish deny %q)", ci, row.grant.PublishDeny)
		})
	}
}

// Each grant's deny lists, element for element, for each machine id the merge-base fixture names.
// TestEachGrantMatchesTheSetItReplaces compares the allow lists alone, and the lane deny adds deny
// entries alone, so these are the deny's own assertions: the listener grant's deny in every grant
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// built on it, Edge's included, the lanes of each lane's one publisher taken off its own, the CI
// lane taken off Dispatch's too and the resume lane added to it, the CI lane denied in the
// subscribe of every grant built on the listener grant but Edge's and Dispatch's, neither of whose
// subscribe allows reaches the lane (Dispatch's may not gain a deny before its pins pass this
// release: the pin mover holds the broker at a release whose Dispatch grant does not contain every
// serving Dispatch build's, natsgrant.Dispatch), and no deny in a session's, the daemon's, the
// measurement job's, the JetStream reader's, the leader step-down service's, the OSS Verify
// find-index runner's or the
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// built on it, Edge's included, the lane of each lane's one publisher taken off its own, the
// resume lane added to Dispatch's, and no deny in a session's, the daemon's, the measurement job's,
// the JetStream reader's, the leader step-down service's, the OSS Verify find-index runner's or the
=======
// built on it, Edge's included, the lane of each lane's one publisher taken off its own, the
// resume lane added to Dispatch's, the CI events stream's info the measurement job's own deny
// (TestNoGrantButTopologyJSReadAndBackupReachesTheCIEventsStream reads why), and every grant's
// deny alone, the delete of the catch-up service's durable, in a session's, the daemon's, the
// JetStream reader's, the leader step-down service's, the OSS Verify find-index runner's and the
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// grant of the Job that makes its durable. The webhook listener's grants differ from the
// listener's in that deny and in the CI events stream's calls after the listener's publish list
// (webhook_ci_stream_test.go holds those).
func TestEachGrantDeniesTheLanesItDoesNotPublish(t *testing.T) {
	ci := []string{"notifications.ci.>"}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		edge, err := natsgrant.Edge(id, []string{"PRIV"})
		require.NoError(t, err)
		for name, row := range map[string]struct {
			grant           natsgrant.Permissions
			deny, subscribe []string
		}{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			"Listener":            {natsgrant.Listener(id), listenerDeny, ci},
			"ListenerHost":        {natsgrant.ListenerHost(id), listenerDeny, ci},
			"Host":                {natsgrant.Host(id), listenerDeny, ci},
			"WebhookListener":     {natsgrant.WebhookListener(id), []string{"notifications.dispatch.>"}, ci},
			"WebhookListenerHost": {natsgrant.WebhookListenerHost(id), []string{"notifications.dispatch.>"}, ci},
			"Dispatch":            {natsgrant.Dispatch(id), []string{"notifications.github.>", "notifications.envoy.resume.>"}, nil},
			"Edge":                {edge, listenerDeny, nil},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			"Listener":            {natsgrant.Listener(id), listenerDeny},
			"ListenerHost":        {natsgrant.ListenerHost(id), listenerDeny},
			"Host":                {natsgrant.Host(id), listenerDeny},
			"WebhookListener":     {natsgrant.WebhookListener(id), []string{"notifications.dispatch.>"}},
			"WebhookListenerHost": {natsgrant.WebhookListenerHost(id), []string{"notifications.dispatch.>"}},
			"Dispatch":            {natsgrant.Dispatch(id), []string{"notifications.github.>", "notifications.envoy.resume.>"}},
			"Edge":                {edge, listenerDeny},
=======
			"Listener":            {natsgrant.Listener(id), listenerDeny},
			"ListenerHost":        {natsgrant.ListenerHost(id), listenerDeny},
			"Host":                {natsgrant.Host(id), listenerDeny},
			"WebhookListener":     {natsgrant.WebhookListener(id), slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"})},
			"WebhookListenerHost": {natsgrant.WebhookListenerHost(id), slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"})},
			"Dispatch":            {natsgrant.Dispatch(id), slices.Concat([]string{catchupDelete, "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>", "notifications.envoy.resume.>"})},
			"Edge":                {edge, listenerDeny},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	require.Equal(t, []string{catchupDelete, "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS"}, natsgrant.Measure().PublishDeny, "Measure() publish deny")
	require.Empty(t, natsgrant.Measure().SubscribeDeny, "Measure() subscribe deny")
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for name, grant := range map[string]natsgrant.Permissions{
		"SessionPattern()":    natsgrant.SessionPattern(),
		"Session(ses_a)":      session,
		"Daemon()":            natsgrant.Daemon(),
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"Measure()":           natsgrant.Measure(),
		"IntakeReceiver()":    natsgrant.IntakeReceiver(),
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		"Measure()":           natsgrant.Measure(),
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		"JSRead()":            natsgrant.JSRead(),
		"StepDown()":          natsgrant.StepDown(),
		"OSSVFind()":          natsgrant.OSSVFind(),
		"OSSVFindConsumers()": natsgrant.OSSVFindConsumers(),
	} {
		require.Equal(t, []string{catchupDelete}, grant.PublishDeny, "%s publish deny", name)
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
	require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.github.>"}, storeServiceDeny, []string{"notifications.ci.>", "notifications.envoy.resume.>"}), natsgrant.Dispatch(id).PublishDeny)
	webhook := natsgrant.WebhookListenerHost(id)
	webhook.PublishDeny[0] = "edited"
	require.Equal(t, slices.Concat([]string{catchupDelete, "notifications.dispatch.>"}, storeServiceDeny, []string{"notifications.ci.>"}), natsgrant.WebhookListenerHost(id).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.ListenerHost(id).PublishDeny)
	require.Equal(t, listenerDeny, natsgrant.Listener(id).PublishDeny)
}

// Direct publish permissions are checked here, not the server's replies to JetStream requests.
// Every exported constructor and its callout answer must refuse every store-service lane.
func TestNoGrantMayPublishStoreServiceRecords(t *testing.T) {
	grants := grantTable(t)
	requireTheTableNamesEveryGrant(t, grants)
	require.Equal(t, storeServiceDeny, bus.StoreServiceLanes())
	subjects := []string{
		"notifications.envoy.fanout.owner.0",
		"notifications.envoy.context.ses_a.ctx_a",
		"notifications.envoy.authority.repository.acme.widgets",
		"notifications.envoy.authority.pass",
		"notifications.envoy.deadletter.ses_a.ctx_a",
		"notifications.envoy.writer.role-service.0",
		"notifications.envoy.retire.ses_a",
		"notifications.envoy.agentinput.cut",
	}
	for name, grant := range withCalloutAnswers(grants) {
		t.Run(name, func(t *testing.T) {
			for _, subject := range subjects {
				require.False(t, publishes(grant, subject), "%s directly publishes %s", name, subject)
			}
			for _, lane := range storeServiceDeny {
				if slices.ContainsFunc(grant.Publish, func(entry string) bool { return bus.SubjectsOverlap(entry, lane) }) {
					require.Contains(t, grant.PublishDeny, lane, "%s allows a publish overlapping %s without its explicit deny", name, lane)
				}
			}
		})
	}
	// Removing these denies from a broad listener grant must open every record subject:
	// otherwise a broken matcher could make every negative assertion above pass.
	faulted := natsgrant.Listener("example-host-a")
	faulted.PublishDeny = slices.DeleteFunc(faulted.PublishDeny, func(entry string) bool {
		return slices.Contains(storeServiceDeny, entry)
	})
	for _, subject := range subjects {
		require.True(t, publishes(faulted, subject), "fault control: the listener still refuses %s without its store-service deny", subject)
	}
}
