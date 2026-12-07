package natsgrant_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
)

// set is one grant as the fixtures write it.
type set struct {
	Publish   []string `json:"publish"`
	Subscribe []string `json:"subscribe"`
}

// mergeBase is testdata/merge-base-grants.json: every set infra/core returned at 545b2116, before
// the sets moved here, for each machine id the fixture names. It was written once, by a throwaway
// program in the infra module calling core.ListenerPermissions, core.ListenerHostPermissions,
// core.DispatchPermissions, core.HostPermissions, core.SessionPermissions, core.DaemonPermissions
// and core.DispatchDurables at that commit, and is never regenerated: it is the record of what the
// hub rendered before this package existed.
type mergeBase struct {
	MachineIDs       []string       `json:"machine_ids"`
	Listener         map[string]set `json:"listener"`
	ListenerHost     map[string]set `json:"listener_host"`
	Dispatch         map[string]set `json:"dispatch"`
	Host             map[string]set `json:"host"`
	SessionPattern   set            `json:"session_pattern"`
	Daemon           set            `json:"daemon"`
	DispatchDurables []string       `json:"dispatch_durables"`
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, into))
}

// requireSet compares got with want element for element, after refusing an empty fixture set: an
// empty want would compare equal to an empty grant and prove nothing.
func requireSet(t *testing.T, want set, got natsgrant.Permissions, name string) {
	t.Helper()
	require.NotEmpty(t, want.Publish, "the fixture holds no publish list for %s", name)
	require.Equal(t, want.Publish, got.Publish, "%s publish", name)
	require.Equal(t, want.Subscribe, got.Subscribe, "%s subscribe", name)
}

// withStateBuckets is want with the listener state bucket's subjects for machineID
// (natsgrant.ListenerState) and the last-seen bucket's (natsgrant.LastSeen) where listenerGrant
// puts them, just before the interest bucket's purge. The fixture was written before those
// buckets joined the grant, and is never regenerated.
func withStateBuckets(t *testing.T, want set, machineID string) set {
	t.Helper()
	at := slices.Index(want.Publish, interestPurge)
	require.NotEqual(t, -1, at, "the fixture's publish list holds no %s", interestPurge)
	want.Publish = slices.Concat(want.Publish[:at], natsgrant.ListenerState(machineID), natsgrant.LastSeen(), want.Publish[at:])
	return want
}

// withPublish is s with entries after its publish list, in a list of its own.
func withPublish(s set, entries []string) set {
	return set{Publish: slices.Concat(s.Publish, entries), Subscribe: s.Subscribe}
}

// knownSessionPurge is the other entry every set built on listenerGrant has gained since the merge
// base the fixture records, beside the state buckets' subjects (withStateBuckets): the
// known-session store's purge of its replaced chunks' markers (internal/kvchunk,
// session.KnownSessions.purgeChunkMarkers), right after the interest bucket's purge.
const (
	interestPurge     = "$JS.API.STREAM.PURGE.KV_envoy_interests"
	knownSessionPurge = "$JS.API.STREAM.PURGE.KV_envoy_known_sessions"
)

// sinceMergeBase is a set the fixture records with knownSessionPurge added after its one
// interestPurge, which it must hold, so a fixture set the addition does not reach fails here rather
// than compare unchanged.
func sinceMergeBase(t *testing.T, base set, name string) set {
	t.Helper()
	at := slices.Index(base.Publish, interestPurge)
	require.NotEqual(t, -1, at, "the fixture's %s holds no %s to add %s after", name, interestPurge, knownSessionPurge)
	require.NotContains(t, base.Publish, knownSessionPurge, "the fixture's %s already holds %s", name, knownSessionPurge)
	base.Publish = slices.Insert(slices.Clone(base.Publish), at+1, knownSessionPurge)
	return base
}

// withRoomSubjects is dispatch, a Dispatch set of the merge-base fixture, with the document-room
// subjects Dispatch gained after the merge base: dispatch.rooms.> as the last entry of its publish
// list and of its subscribe list.
func withRoomSubjects(dispatch set) set {
	rooms := []string{"dispatch.rooms.>"}
	return set{
		Publish:   slices.Concat(dispatch.Publish, rooms),
		Subscribe: slices.Concat(dispatch.Subscribe, rooms),
	}
}

// Every set this package builds is, element for element and in order, the set infra/core built at
// the merge base, so moving them here rewrites no hub's rendered authorization; the changes since
// are the listener state and last-seen buckets' subjects (withStateBuckets) and the
// known-session bucket's purge (sinceMergeBase), each added to every set built on listenerGrant,
// the grants Dispatch gained (withLegionStateDurables, its two durables, and withRoomSubjects),
// added to the Dispatch set alone, and the Legion daemons' task bucket: the listener's two sets end
// their publish list with the bucket's reads (listenerTaskBucketReads), while Host, Dispatch, the
// session's set and the daemon's gain nothing of it. So every row compares the full list.
func TestEachGrantMatchesTheSetItReplaces(t *testing.T) {
	var base mergeBase
	readJSON(t, "testdata/merge-base-grants.json", &base)
	require.Equal(t, []string{"example-host-a", "example-dispatch", "example-hub"}, base.MachineIDs)
	for _, id := range base.MachineIDs {
		for name, pair := range map[string]struct {
			want set
			got  natsgrant.Permissions
		}{
			"Listener":     {withPublish(withStateBuckets(t, base.Listener[id], id), listenerTaskBucketReads), natsgrant.Listener(id)},
			"ListenerHost": {withPublish(withStateBuckets(t, base.ListenerHost[id], id), listenerTaskBucketReads), natsgrant.ListenerHost(id)},
			"Dispatch":     {withRoomSubjects(withLegionStateDurables(t, withStateBuckets(t, base.Dispatch[id], id))), natsgrant.Dispatch(id)},
			"Host":         {withStateBuckets(t, base.Host[id], id), natsgrant.Host(id)},
		} {
			name := name + "(" + strconv.Quote(id) + ")"
			requireSet(t, sinceMergeBase(t, pair.want, name), pair.got, name)
		}
	}
	requireSet(t, base.SessionPattern, natsgrant.SessionPattern(), "SessionPattern()")
	requireSet(t, base.Daemon, natsgrant.Daemon(), "Daemon()")
	require.NotEmpty(t, base.DispatchDurables)
	require.Equal(t, append(slices.Clone(base.DispatchDurables), "legion-state-events", "legion-state-private-events"), natsgrant.DispatchDurables())
}

// withLegionStateDurables is dispatch, a Dispatch set of the merge-base fixture, with the grants
// Dispatch gained after the merge base: the Legion state intake's durable legion-state-events
// and its private durable legion-state-private-events, which DispatchDurables names in that
// order after the two the
// fixture holds, so their four calls each follow delivery-jobs' in the publish list. Nothing else
// of the set moves here: the listener state and last-seen buckets' subjects and the known-session
// purge are withStateBuckets's and sinceMergeBase's.
func withLegionStateDurables(t *testing.T, dispatch set) set {
	t.Helper()
	after := slices.Index(dispatch.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS.delivery-jobs.>")
	require.GreaterOrEqual(t, after, 0, "the fixture's Dispatch set holds no delivery-jobs acknowledgement")
	return set{
		Publish: slices.Insert(slices.Clone(dispatch.Publish), after+1,
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-events",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-state-events.>",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-events",
			"$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-private-events",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-state-private-events.>",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-private-events",
			"$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-private-events.>",
		),
		Subscribe: dispatch.Subscribe,
	}
}

// Measure() is the grant of the static user envoy-measure (the fixture, as the deployment
// repository's clustered hub renders it at the commit its source names) with one publish entry
// more: _INBOX_envoy._measure.cutover.>, the cutover inbox under the reply root, on which the job's
// probe publishes once its inbox moves there (TestMeasureSubscribesItsInboxUnderBothRoots). The
// static user lacks that entry because its probe publishes under the legacy inbox alone (the hub's
// hubMeasureProbeSubject). The static user goes when the job moves to the auth service, and this
// test with it.
func TestMeasureMatchesTheDeployedList(t *testing.T) {
	const movedCutover = "_INBOX_envoy._measure.cutover.>"
	var deployed set
	readJSON(t, "testdata/deployment-measure-grant.json", &deployed)
	require.NotContains(t, deployed.Publish, movedCutover,
		"the deployed list publishes %s now: drop the difference this test adds", movedCutover)
	deployed.Publish = append(deployed.Publish, movedCutover)
	requireSet(t, deployed, natsgrant.Measure(), "Measure()")
}

// subscribes reports whether grant lets a client hold a plain subscription, one with no queue
// group, to subject, as nats-server 2.15.1 decides it (server/client.go, canSubscribeInternal and
// loadMsgDenyFilterIfNeeded): an allow entry covers it, and no deny entry overlaps it. A deny entry
// that matches the subscription refuses it, and one that only overlaps it drops the deliveries it
// covers; this helper reads any overlap as a refusal, the stricter answer. An entry with a queue
// group admits or denies that group alone, which this helper does not model, so it fails the test
// on one rather than answer for it.
func subscribes(t *testing.T, grant natsgrant.Permissions, subject string) bool {
	t.Helper()
	for _, entry := range slices.Concat(grant.Subscribe, grant.SubscribeDeny) {
		require.Len(t, strings.Fields(entry), 1,
			"subscribe entry %q carries a queue group, which subscribes does not model", entry)
	}
	if slices.ContainsFunc(grant.SubscribeDeny, func(deny string) bool { return natsserver.SubjectsCollide(subject, deny) }) {
		return false
	}
	return slices.ContainsFunc(grant.Subscribe, func(allow string) bool { return natsserver.SubjectMatchesFilter(subject, allow) })
}

// admits reports whether an entry of entries, a grant's allow list, covers subject
// (bus.SubjectContains).
func admits(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return bus.SubjectContains(entry, subject) })
}

// While the measurement job's inbox moves under the reply root, its grant admits it under both:
// the deployed job sets nats.js's inboxPrefix to _INBOX_envoy_measure, and the moved one to
// MeasureInbox. Each row is the subscription nats.js 2.29.3 makes for its requests, the prefix, a
// nuid and *, whose answers come on the prefix, the nuid and a token (protocol.js, the mux's
// SubscriptionImpl; muxsubscription.js, init). The grant admits no other client's replies:
// nats.go's _INBOX., another prefix under the root, or another token directly under it. The
// controls are a grant of the legacy inbox alone, _INBOX_envoy_measure.>, which refuses the moved
// inbox, and a deny entry over the moved inbox, which the helper must read as a refusal.
func TestMeasureSubscribesItsInboxUnderBothRoots(t *testing.T) {
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the deployed job's inbox", "_INBOX_envoy_measure.Fq3kZ.*", true},
		{"the inbox under the reply root", "_INBOX_envoy._measure.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the operator's prefix under the reply root", "_INBOX_envoy._operator.Fq3kZ.*", false},
		{"another token directly under the reply root", "_INBOX_envoy.Fq3kZ.*", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.Measure(), row.subscription),
				"Measure() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of the legacy inbox alone refuses the moved inbox", func(t *testing.T) {
		legacyOnly := natsgrant.Permissions{Subscribe: []string{"_INBOX_envoy_measure.>"}}
		require.True(t, subscribes(t, legacyOnly, "_INBOX_envoy_measure.Fq3kZ.*"))
		require.False(t, subscribes(t, legacyOnly, "_INBOX_envoy._measure.Fq3kZ.*"))
	})
	t.Run("control: a deny entry over the moved inbox refuses it", func(t *testing.T) {
		denied := natsgrant.Measure()
		denied.SubscribeDeny = []string{"_INBOX_envoy._measure.*.*"}
		require.False(t, subscribes(t, denied, "_INBOX_envoy._measure.Fq3kZ.*"))
		require.True(t, subscribes(t, denied, "_INBOX_envoy_measure.Fq3kZ.*"))
	})
}

// JSRead is the JetStream reader's grant as the deployment repository renders its static user
// legion-jsread today (envoy-cluster/hub.go, hubJSReadPublish and hubJSReadSubscribe), copied into
// the fixture entry for entry, in order, at the commit its source names. So a reader the auth
// service admits holds exactly the lists that static user holds, and a subject added to either
// list, or dropped from it, fails here naming it.
func TestJSReadMatchesTheDeployedList(t *testing.T) {
	var deployed set
	readJSON(t, "testdata/deployment-jsread-grant.json", &deployed)
	require.NotEmpty(t, deployed.Subscribe, "the fixture holds no subscribe list for JSRead()")
	requireSet(t, deployed, natsgrant.JSRead(), "JSRead()")
}

// The JetStream reader sets its inbox prefix to JSReadInbox (nats.CustomInboxPrefix), and its grant
// admits replies under that prefix alone. Each row is a subscription a client makes: the reader's
// request mux, the prefix, a nuid and * (nats.go's createNewRequestAndSend), is admitted; nats.go's
// default inbox, where other clients' replies arrive, a token under the reply root, the measurement
// job's inbox before its move, and a session's delivery channel are refused. The control is
// Daemon(), which subscribes nats.go's default inbox, so the helper admits that row for it.
func TestJSReadSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_legion_jsread", natsgrant.JSReadInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the reader's own inbox", "_INBOX_legion_jsread.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"the measurement job's inbox before its move", "_INBOX_envoy_measure.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.JSRead(), row.subscription),
				"JSRead() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// collisions is each publish entry of grant that collides with a subject of forbidden, by
// nats-server's own rule for two subjects one literal subject could both match (SubjectsCollide),
// with it.
func collisions(grant natsgrant.Permissions, forbidden []string) []string {
	var found []string
	for _, entry := range grant.Publish {
		for _, subject := range forbidden {
			if natsserver.SubjectsCollide(entry, subject) {
				found = append(found, entry+" collides with "+subject)
			}
		}
	}
	return found
}

// requireTheWholeJetStreamAPICollides is the control of a test that holds a grant's publish clear
// of forbidden (collisions): a grant of the whole JetStream API collides with each subject of
// forbidden that is a JetStream call, and with no other.
func requireTheWholeJetStreamAPICollides(t *testing.T, forbidden []string) {
	t.Helper()
	t.Run("control: a grant of the whole JetStream API", func(t *testing.T) {
		var want []string
		for _, subject := range forbidden {
			if strings.HasPrefix(subject, "$JS.API.") {
				want = append(want, "$JS.API.> collides with "+subject)
			}
		}
		require.Equal(t, want, collisions(natsgrant.Permissions{Publish: []string{"$JS.API.>"}}, forbidden))
	})
}

// The JetStream reader's grant reads JetStream's state and nothing past it: no publish entry of it
// collides, by nats-server's own rule for two subjects one literal subject could both match
// (SubjectsCollide), with a read of a stored message (a direct get, a stream message get), a
// consumer's create, durable or not, which would deliver a stream's messages to a subject of the
// creator's choosing, a stream's create, update, delete or purge, or any notification subject. The
// control is a grant of the whole JetStream API, which collides with each of those JetStream calls.
func TestJSReadPublishesOnlyJetStreamReads(t *testing.T) {
	forbidden := []string{
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"$JS.API.CONSUMER.CREATE.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.STREAM.CREATE.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"notifications.>",
	}
	require.NotEmpty(t, natsgrant.JSRead().Publish, "JSRead() publishes nothing, so no entry can collide")
	require.Empty(t, collisions(natsgrant.JSRead(), forbidden), "JSRead() publishes a subject that reads a message or changes JetStream")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// StepDown is the leader step-down service's grant as the deployment repository renders its static
// user envoy-stepdown today (envoy-cluster/hub.go, hubStepDownPublish and hubStepDownSubscribe),
// copied into the fixture entry for entry, in order, at the commit its source names. So a service
// the auth service admits holds exactly the lists that static user holds, and a subject added to
// either list, or dropped from it, fails here naming it.
func TestStepDownMatchesTheDeployedList(t *testing.T) {
	var deployed set
	readJSON(t, "testdata/deployment-stepdown-grant.json", &deployed)
	require.NotEmpty(t, deployed.Subscribe, "the fixture holds no subscribe list for StepDown()")
	requireSet(t, deployed, natsgrant.StepDown(), "StepDown()")
}

// The leader step-down service sets its inbox prefix to StepDownInbox (nats.CustomInboxPrefix),
// and its grant admits replies under that prefix alone. Each row is a subscription a client makes:
// the service's request mux, the prefix, a nuid and * (nats.go's createNewRequestAndSend), is
// admitted; nats.go's default inbox, where other clients' replies arrive, a token under the reply
// root, the JetStream reader's inbox and a session's delivery channel are refused. The control is
// Daemon(), which subscribes nats.go's default inbox, so the helper admits that row for it.
func TestStepDownSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_envoy_stepdown", natsgrant.StepDownInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the service's own inbox", "_INBOX_envoy_stepdown.Fq3kZ.*", true},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.StepDown(), row.subscription),
				"StepDown() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// The leader step-down service's grant moves the leadership of the notification stream and of its
// consumers and nothing past it: no publish entry of it collides, by nats-server's own rule for two
// subjects one literal subject could both match (SubjectsCollide), with a stream's info, which the
// grant refuses on purpose, the stream names or list, a consumer's info, a read of a stored message
// (a direct get, a stream message get), a consumer's create, durable or not, a stream's create,
// update, delete or purge, the leader step-down of another stream or of its consumers, the meta
// leader's step-down, or any notification subject. The control is a grant of the whole JetStream
// API, which collides with each of those JetStream calls.
func TestStepDownPublishesOnlyTheNotificationLeaderStepDowns(t *testing.T) {
	forbidden := []string{
		"$JS.API.STREAM.INFO.*",
		"$JS.API.STREAM.NAMES",
		"$JS.API.STREAM.LIST",
		"$JS.API.CONSUMER.INFO.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"$JS.API.CONSUMER.CREATE.>",
		"$JS.API.CONSUMER.DURABLE.CREATE.>",
		"$JS.API.STREAM.CREATE.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.STREAM.LEADER.STEPDOWN.KV_envoy_sessions",
		"$JS.API.CONSUMER.LEADER.STEPDOWN.KV_envoy_sessions.>",
		"$JS.API.META.LEADER.STEPDOWN",
		"notifications.>",
	}
	require.NotEmpty(t, natsgrant.StepDown().Publish, "StepDown() publishes nothing, so no entry can collide")
	require.Empty(t, collisions(natsgrant.StepDown(), forbidden), "StepDown() publishes a subject past the notification stream's leader step-downs")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// The OSS Verify find-index runner's grant is exactly the list its kind's specification writes,
// entry for entry and in order: for its one durable, ossv-find-builder, the durable's info, its
// pull and its acknowledgements, and a subscribe of its own inbox prefix alone, with no deny list.
// So an entry added to either list or dropped from it, another durable's entry, _INBOX.> in its
// subscribe, or a consumer create in its publish fails here. OSSVFindDurable is ossv-find-builder.
func TestOSSVFindIsExactly(t *testing.T) {
	require.Equal(t, "ossv-find-builder", natsgrant.OSSVFindDurable)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.ACK.ENVOY_NOTIFICATIONS.ossv-find-builder.>",
		},
		Subscribe: []string{"_INBOX_ossv_find.>"},
	}, natsgrant.OSSVFind(), "OSSVFind()")
}

// The grant of the Job that makes the OSS Verify find-index runner's durable is exactly the list
// its kind's specification writes, entry for entry and in order: for the one durable,
// ossv-find-builder, the durable's create, the subject with no filter token that a create of more
// than one filter subject takes and that also updates the durable, and its info, and a subscribe
// of its own inbox prefix alone, with no deny list. So an entry added to either list or dropped
// from it, another durable's entry, _INBOX.> in its subscribe, or a pull, an acknowledgement or a
// consumer delete in its publish fails here.
func TestOSSVFindConsumersIsExactly(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
		},
		Subscribe: []string{"_INBOX_ossv_find_consumers.>"},
	}, natsgrant.OSSVFindConsumers(), "OSSVFindConsumers()")
}

// The OSS Verify find-index runner sets its inbox prefix to OSSVFindInbox (nats.CustomInboxPrefix),
// and its grant admits replies under that prefix alone. Each row is a subscription a client makes:
// the runner's request mux, the prefix, a nuid and * (nats.go's createNewRequestAndSend), and a
// pull's inbox, the prefix and a nuid (nats.go's NewInbox, which jetstream's Fetch subscribes), are
// admitted; the inbox of the Job that makes its durable, whose prefix begins with the runner's
// characters and is another token, nats.go's default inbox, where other clients' replies arrive,
// the JetStream reader's inbox, a token under the reply root and a session's delivery channel are
// refused. The control is Daemon(), which subscribes nats.go's default inbox, so the helper admits
// that row for it.
func TestOSSVFindSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_ossv_find", natsgrant.OSSVFindInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the runner's own inbox", "_INBOX_ossv_find.Fq3kZ.*", true},
		{"the runner's pull inbox", "_INBOX_ossv_find.Fq3kZ", true},
		{"the inbox of the Job that makes its durable", "_INBOX_ossv_find_consumers.Fq3kZ.*", false},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.OSSVFind(), row.subscription),
				"OSSVFind() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// The Job that makes the OSS Verify find-index runner's durable sets its inbox prefix to
// OSSVFindConsumersInbox (nats.CustomInboxPrefix), and its grant admits replies under that prefix
// alone. Each row is a subscription a client makes: the Job's request mux, the prefix, a nuid and
// * (nats.go's createNewRequestAndSend), is admitted; the runner's inbox, nats.go's default inbox,
// where other clients' replies arrive, the JetStream reader's inbox, a token under the reply root
// and a session's delivery channel are refused. The control is Daemon(), which subscribes nats.go's
// default inbox, so the helper admits that row for it.
func TestOSSVFindConsumersSubscribesOnlyItsOwnInbox(t *testing.T) {
	require.Equal(t, "_INBOX_ossv_find_consumers", natsgrant.OSSVFindConsumersInbox)
	rows := []struct {
		name, subscription string
		admitted           bool
	}{
		{"the Job's own inbox", "_INBOX_ossv_find_consumers.Fq3kZ.*", true},
		{"the runner's inbox", "_INBOX_ossv_find.Fq3kZ.*", false},
		{"nats.go's inbox, where other clients' replies arrive", "_INBOX.Fq3kZ.*", false},
		{"the JetStream reader's inbox", "_INBOX_legion_jsread.x.*", false},
		{"a token under the reply root", "_INBOX_envoy.x.*", false},
		{"a session's delivery channel", "notifications.envoy.deliver.ses_a", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Equal(t, row.admitted, subscribes(t, natsgrant.OSSVFindConsumers(), row.subscription),
				"OSSVFindConsumers() admits a subscription to %q", row.subscription)
		})
	}
	t.Run("control: a grant of nats.go's inbox admits its row", func(t *testing.T) {
		require.True(t, subscribes(t, natsgrant.Daemon(), "_INBOX.Fq3kZ.*"))
	})
}

// Every reply inbox a grant of this package subscribes sits under one token, ReplyRoot, which a
// render that puts JetStream in an account of its own exports to the clients' account as
// ReplyRoot+".>": a push or ordered consumer's deliveries and a stream's republish reach a client
// only through a subject that account exports. A reply inbox is a subscribe whose first token
// begins _INBOX, as nats.go's and nats.js's default prefix and every prefix this package names do
// (outsideTheRoot). Each row is one kind's grant, its inbox prefix under the root once its client
// moved, and the inboxes it still subscribes outside the root while its client moves
// (transitional), each named: nats.go's _INBOX.> for the listener's kinds, Dispatch and the daemon,
// the measurement job's prefix before its move, the JetStream reader's prefix (JSReadInbox), the
// leader step-down service's prefix (StepDownInbox), the OSS Verify find-index runner's prefix
// (OSSVFindInbox) and the prefix of the Job that makes its durable (OSSVFindConsumersInbox). For
// each row, every reply inbox of the grant is under the root or one the row names; each one the
// row names is one the grant subscribes and one the root's export does not reach; and a prefix
// under the root is reached by the root's export and admitted by the grant. So a kind that
// subscribes any other inbox outside the root fails, naming it. The control is the listener row's
// grant checked without its listing, which names nats.go's _INBOX.>.
func TestEveryReplyPrefixIsUnderTheReplyRoot(t *testing.T) {
	require.Equal(t, "_INBOX_envoy", natsgrant.ReplyRoot)
	export := natsgrant.ReplyRoot + ".>"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	edgeSession, err := natsgrant.EdgeSession("00000000-0000-4000-8000-000000000001", "ses_a")
	require.NoError(t, err)
	rows := []struct {
		name  string
		grant natsgrant.Permissions
		// prefix is the kind's inbox prefix under the root, empty while its client has not moved.
		prefix string
		// transitional are the inboxes a kind subscribes outside the root while its client moves.
		transitional []string
	}{
		{"listener", natsgrant.Listener("m"), "", []string{"_INBOX.>"}},
		{"listener host", natsgrant.ListenerHost("m"), "", []string{"_INBOX.>"}},
		{"dispatch", natsgrant.Dispatch("m"), "", []string{"_INBOX.>"}},
		{"host", natsgrant.Host("m"), "", []string{"_INBOX.>"}},
		{"daemon", natsgrant.Daemon(), "", []string{"_INBOX.>"}},
		{"session pattern", natsgrant.SessionPattern(), "", nil},
		{"session", session, "", nil},
		// An edge session subscribes no reply inbox: its receipts are publishes alone.
		{"edge session", edgeSession, "", nil},
		// The measurement job's prefix before its move shares the root's characters but not its
		// token, so the root's export does not reach it; it goes when no job sets it.
		{"measure", natsgrant.Measure(), natsgrant.MeasureInbox, []string{"_INBOX_envoy_measure.>"}},
		// The JetStream reader's prefix is the one the deployment's static user names, outside the
		// root. The reader only sends requests, and a request's reply comes back through the
		// service import's response mapping, which needs no export (ReplyRoot).
		{"jsread", natsgrant.JSRead(), "", []string{"_INBOX_legion_jsread.>"}},
		// The leader step-down service's prefix is the one the deployment's static user names; it
		// shares the root's characters but not its token, so the root's export does not reach it.
		// The service only sends requests, and a request's reply comes back through the service
		// import's response mapping, which needs no export (ReplyRoot).
		{"stepdown", natsgrant.StepDown(), "", []string{"_INBOX_envoy_stepdown.>"}},
		// The OSS Verify find-index runner's prefix is the one the deployment's runner connects
		// with, outside the root. The runner only sends requests, its pulls among them, and a
		// request's reply comes back through the service import's response mapping, which needs no
		// export (ReplyRoot).
		{"ossv-find", natsgrant.OSSVFind(), "", []string{"_INBOX_ossv_find.>"}},
		// The prefix of the Job that makes the runner's durable is the one the deployment's Job
		// connects with, outside the root. The Job only sends requests, and a request's reply comes
		// back through the service import's response mapping, which needs no export (ReplyRoot).
		{"ossv-find-consumers", natsgrant.OSSVFindConsumers(), "", []string{"_INBOX_ossv_find_consumers.>"}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			require.Empty(t, outsideTheRoot(row.grant, row.transitional),
				"%s subscribes these reply inboxes outside the reply root %q", row.name, natsgrant.ReplyRoot)
			for _, entry := range row.transitional {
				require.Contains(t, row.grant.Subscribe, entry,
					"%s's row names %q, which its grant does not subscribe; drop it from the row", row.name, entry)
				require.False(t, natsserver.SubjectMatchesFilter(entry, export),
					"%s's transitional subscribe %q is under the root; drop it from the row", row.name, entry)
			}
			if row.prefix == "" {
				return
			}
			subscription, reply := row.prefix+".Fq3kZ.*", row.prefix+".Fq3kZ.7"
			require.True(t, strings.HasPrefix(row.prefix, natsgrant.ReplyRoot+"."),
				"%s's prefix %q is not under the reply root %q", row.name, row.prefix, natsgrant.ReplyRoot)
			require.True(t, natsserver.SubjectMatchesFilter(reply, export),
				"the reply root's export %s does not reach %s's reply %q", export, row.name, reply)
			require.True(t, subscribes(t, row.grant, subscription),
				"%s's grant does not admit its own inbox's subscription %q", row.name, subscription)
		})
	}
	t.Run("control: the listener's grant without its listing names nats.go's inboxes", func(t *testing.T) {
		require.Equal(t, []string{"_INBOX.>"}, outsideTheRoot(natsgrant.Listener("m"), nil))
	})
}

// outsideTheRoot returns each reply inbox grant subscribes, a subscribe whose first token begins
// _INBOX, that is not under ReplyRoot and that transitional does not name.
func outsideTheRoot(grant natsgrant.Permissions, transitional []string) []string {
	var outside []string
	for _, entry := range grant.Subscribe {
		if strings.HasPrefix(entry, "_INBOX") && !strings.HasPrefix(entry, natsgrant.ReplyRoot+".") && !slices.Contains(transitional, entry) {
			outside = append(outside, entry)
		}
	}
	return outside
}

// Every session's last-seen record is in a bucket of its own, and every set built on
// listenerGrant holds the same rights on it: its stream's info, create and update, and a direct
// get and a write of `seen.*`, every session's whichever machine registered it (LastSeen). It
// holds no other call of that bucket, and no `seen.` key of the listener state bucket, whose calls
// (ListenerState) are the machine's own lease, hand-back marks and ledger alone.
func TestTheLastSeenRecordsAreGrantedInTheirOwnBucketAlone(t *testing.T) {
	require.Len(t, natsgrant.LastSeen(), 5)
	for _, id := range []string{"m", "example-hub"} {
		require.Len(t, natsgrant.ListenerState(id), 9, "ListenerState(%q)", id)
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener": natsgrant.Listener(id), "ListenerHost": natsgrant.ListenerHost(id), "Dispatch": natsgrant.Dispatch(id), "Host": natsgrant.Host(id),
		} {
			for _, subject := range []string{
				"$JS.API.STREAM.INFO.KV_envoy_last_seen",
				"$JS.API.STREAM.CREATE.KV_envoy_last_seen",
				"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
				"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.ses_a",
				"$KV.envoy_last_seen.seen.ses_a",
				"$KV.envoy_last_seen.seen.=0123456789abcdef0123456789abcdef",
			} {
				require.True(t, admits(grant.Publish, subject), "%s(%q) does not publish %s", name, id, subject)
			}
			for _, subject := range []string{
				"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.seen.ses_a",
				"$KV.envoy_listener.seen.ses_a",
				"$KV.envoy_last_seen.lease." + bus.ListenerDurable(id),
				"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.lease." + bus.ListenerDurable(id),
				"$JS.API.STREAM.MSG.GET.KV_envoy_last_seen",
				"$JS.API.CONSUMER.CREATE.KV_envoy_last_seen.watch",
				"$JS.API.STREAM.PURGE.KV_envoy_last_seen",
			} {
				require.False(t, admits(grant.Publish, subject), "%s(%q) publishes %s", name, id, subject)
			}
		}
	}
}

// A session's grant names its own subjects and no other session's - its replies too, under
// _INBOX.*.<id>.>, where the shared pattern publishes every _INBOX. subject - and an id that is not
// one subject token is refused, because a dot, a wildcard or a space in it would widen the grant.
func TestSessionGrantNamesOnlyItsOwnSession(t *testing.T) {
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX.*.ses_a.>", contracts.AgentStreamFramesSubject("ses_a")},
		Subscribe: []string{bus.DeliverSubject("ses_a"), contracts.AgentStreamControlSubject("ses_a")},
	}, grant)
	require.Equal(t, bus.SessionReplies("ses_a"), grant.Publish[0])
	require.Equal(t, "_INBOX.>", natsgrant.SessionPattern().Publish[0], "the shared pattern keeps every reply inbox")
	for _, id := range []string{"a.b", "*", ">", "", "a b", "a\tb", "a\x00b"} {
		_, err := natsgrant.Session(id)
		require.ErrorContains(t, err, strconv.Quote(id), "Session(%q)", id)
		require.False(t, bus.SubjectToken(id), "bus.SubjectToken(%q)", id)
	}
	require.True(t, bus.SubjectToken("ses_a"))
}

// An edge session's grant is one subscribe, the session's relay subject spelled with its token
// (bus.EdgeDeliverSubject), and one publish, that session's receipts under that token
// (bus.EdgeSessionReplies), and nothing else. It reaches no subject of another session or another
// token, no session's plain relay or reply subject, no notification or private subject, no reply
// inbox, no agent stream subject and no JetStream or KV call; it opens neither direction and names
// no system subject, so the auth service's guard passes it. Either id that is not one subject token
// is refused naming it. The control is each refused subject checked against an entry that reaches
// it, which shows the check finds a collision.
func TestEdgeSessionGrantNamesOnlyItsOwnDeliverySubject(t *testing.T) {
	const tokenID, sessionID = "00000000-0000-4000-8000-000000000001", "ses_a"
	grant, err := natsgrant.EdgeSession(tokenID, sessionID)
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX.*." + tokenID + ".ses_a.>"},
		Subscribe: []string{"notifications.envoy.deliver." + tokenID + ".ses_a"},
	}, grant)
	spelled := func(subject string, err error) string {
		t.Helper()
		require.NoError(t, err)
		return subject
	}
	require.Equal(t, spelled(bus.EdgeSessionReplies(tokenID, sessionID)), grant.Publish[0])
	require.Equal(t, spelled(bus.EdgeDeliverSubject(tokenID, sessionID)), grant.Subscribe[0])
	direction, open := natsgrant.OpenDirection(grant)
	require.False(t, open, "EdgeSession opens its %s direction", direction)
	entry, named := natsgrant.NamesSystemSubject(grant)
	require.False(t, named, "EdgeSession names %q", entry)

	inbox := "_INBOX.Fq3kZ"
	unreached := []string{
		spelled(bus.EdgeDeliverSubject("tok-other", sessionID)),
		spelled(bus.EdgeDeliverSubject(tokenID, "ses_b")),
		spelled(bus.EdgeSessionReplySubject(inbox, "tok-other", sessionID)),
		spelled(bus.EdgeSessionReplySubject(inbox, tokenID, "ses_b")),
		bus.DeliverSubject(sessionID),
		bus.SessionReplySubject(inbox, sessionID),
		inbox,
		inbox + ".7",
		"notifications.agent.ses_a",
		"notifications.role.PRIV.reviewer",
		"private.PRIV.notifications.role.PRIV.reviewer",
		contracts.AgentStreamFramesSubject(sessionID),
		contracts.AgentStreamControlSubject(sessionID),
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO." + bus.Stream,
		"$JS.API.CONSUMER.CREATE." + bus.Stream + ".s-ses_a",
		"$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + ".s-ses_a",
		"$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + ".$KV." + bus.SessionBucket + ".ses_a",
		"$KV." + bus.SessionBucket + ".ses_a",
	}
	for _, subject := range unreached {
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			require.False(t, natsserver.SubjectsCollide(entry, subject), "EdgeSession(%s, %s)'s entry %q reaches %q", tokenID, sessionID, entry, subject)
		}
		require.True(t, natsserver.SubjectsCollide(">", subject), "control: > does not reach %q", subject)
	}
	require.True(t, natsserver.SubjectsCollide(grant.Publish[0], spelled(bus.EdgeSessionReplySubject(inbox, tokenID, sessionID))),
		"EdgeSession's publish does not reach its own receipts")

	for _, bad := range []string{"a.b", "*", ">", "", "a b", "a\tb", "a\x00b"} {
		for _, ids := range [][2]string{{bad, sessionID}, {tokenID, bad}} {
			refused, err := natsgrant.EdgeSession(ids[0], ids[1])
			require.ErrorContains(t, err, strconv.Quote(bad), "EdgeSession(%q, %q)", ids[0], ids[1])
			require.Equal(t, natsgrant.Permissions{}, refused)
		}
	}
}

// A BROKER_NATS_SERVICES entry's machine id is one MachineIDToken takes, a dotted one among them,
// that holds neither delimiter of the entry's own form, '/' and '=', and is not "-", the entry's
// spelling of no machine id: ServiceMachineID takes those and refuses a space, a wildcard, either
// delimiter, "-", the empty id and a control character. MachineIDToken itself still takes the
// three ids only the entry's form refuses, so the difference is ServiceMachineID's own.
func TestServiceMachineIDIsAnIDAnEntryCanName(t *testing.T) {
	for _, id := range []string{"envoy-hub", "envoy.hub"} {
		require.True(t, natsgrant.ServiceMachineID(id), "ServiceMachineID(%q)", id)
	}
	for _, id := range []string{"a b", "a*", "a>", "a/b", "a=b", "-", "", "a\x00b"} {
		require.False(t, natsgrant.ServiceMachineID(id), "ServiceMachineID(%q)", id)
	}
	for _, id := range []string{"a/b", "a=b", "-"} {
		require.True(t, natsgrant.MachineIDToken(id), "MachineIDToken(%q)", id)
	}
}

// The read-only bucket grant reads a bucket and watches it, and writes nothing: no key, no stream
// create or update.
func TestKVReadIsReadOnly(t *testing.T) {
	read := natsgrant.KVRead("b")
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_b",
		"$JS.API.DIRECT.GET.KV_b.>",
		"$JS.API.STREAM.MSG.GET.KV_b",
		"$JS.API.CONSUMER.CREATE.KV_b.>",
		"$JS.API.CONSUMER.DELETE.KV_b.>",
		"$JS.FC.KV_b.>",
	}, read)
	for _, entry := range read {
		require.NotEqual(t, "$KV.b.>", entry)
		require.NotContains(t, entry, "STREAM.CREATE")
		require.NotContains(t, entry, "STREAM.UPDATE")
	}
	require.Subset(t, natsgrant.KVWrite("b"), read, "the write grant holds every read call")
	require.Contains(t, natsgrant.KVWrite("b"), "$KV.b.>")
}

// NamesSystemSubject finds an entry that reaches a system subject, the auth service's own
// authorization subject among them, in either list and with or without a queue group, whatever
// whitespace stands before the queue group: nats-server splits an entry with strings.Fields
// (server/client.go, splitSubjectQueue), so a tab or a no-break space separates it as a space
// does. And it finds none in any grant this package returns.
func TestNamesSystemSubject(t *testing.T) {
	for _, entry := range []string{
		"$SYS.REQ.USER.AUTH",
		"$SYS.>",
		">",
		"*.REQ.USER.AUTH",
		"*.>",
		"$SYS.REQ.USER.AUTH envoy-auth",
		">\tenvoy-auth",
		"$SYS.REQ.USER.AUTH\tenvoy-auth",
		">\u00a0envoy-auth",
	} {
		for _, p := range []natsgrant.Permissions{
			{Publish: []string{"_INBOX.>", entry}},
			{Subscribe: []string{"notifications.envoy.deliver.ses_a", entry}},
		} {
			got, found := natsgrant.NamesSystemSubject(p)
			require.True(t, found, "%q in %v", entry, p)
			require.Equal(t, entry, got)
		}
	}
	grants := grantTable(t)
	grants["KVRead"] = natsgrant.Permissions{Publish: natsgrant.KVRead(bus.InterestBucket)}
	grants["KVWrite"] = natsgrant.Permissions{Publish: natsgrant.KVWrite(bus.InterestBucket)}
	for name, grant := range grants {
		require.NotEmpty(t, slices.Concat(grant.Publish, grant.Subscribe), name)
		entry, found := natsgrant.NamesSystemSubject(grant)
		require.False(t, found, "%s names %q", name, entry)
	}
}

// grantTable is every grant this package builds, keyed by the call that builds it: the function's
// name, with its argument in parentheses where it takes one. TestTheGrantTableNamesEveryGrant holds
// it to the declarations of the package's non-test files, so a new grant function fails that test
// until it is listed here, and every test that walks the table walks the new grant too.
func grantTable(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	edgeSession, err := natsgrant.EdgeSession("00000000-0000-4000-8000-000000000001", "ses_a")
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{
		"SessionPattern()":        natsgrant.SessionPattern(),
		"Session(ses_a)":          session,
		"EdgeSession(tok, ses_a)": edgeSession,
		"Daemon()":                natsgrant.Daemon(),
		"Measure()":               natsgrant.Measure(),
		"JSRead()":                natsgrant.JSRead(),
		"StepDown()":              natsgrant.StepDown(),
		"OSSVFind()":              natsgrant.OSSVFind(),
		"OSSVFindConsumers()":     natsgrant.OSSVFindConsumers(),
		"HoldProbe()":             natsgrant.HoldProbe(),
		"Operator(released)":      natsgrant.Operator(natsgrant.OperatorPhaseReleased),
		"Operator(prepare)":       natsgrant.Operator(natsgrant.OperatorPhasePrepare),
		"Operator(held)":          natsgrant.Operator(natsgrant.OperatorPhaseHeld),
	}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		grants["Listener("+id+")"] = natsgrant.Listener(id)
		grants["WebhookListener("+id+")"] = natsgrant.WebhookListener(id)
		grants["WebhookListenerHost("+id+")"] = natsgrant.WebhookListenerHost(id)
		grants["ListenerHost("+id+")"] = natsgrant.ListenerHost(id)
		grants["Dispatch("+id+")"] = natsgrant.Dispatch(id)
		grants["Host("+id+")"] = natsgrant.Host(id)
	}
	return grants
}

// Every exported function a non-test .go file of the package declares that returns Permissions,
// read from the source by go/ast, has a row in grantTable, and every row names one of them: a grant
// added to the package, in natsgrant.go or in a file beside it such as lanes.go, is walked by every
// test that reads the table, or this test names it.
func TestTheGrantTableNamesEveryGrant(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	files := token.NewFileSet()
	declared := map[string]string{}
	for _, entry := range entries {
		path := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, 0)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			if result, ok := fn.Type.Results.List[0].Type.(*ast.Ident); ok && result.Name == "Permissions" {
				declared[fn.Name.Name] = path
			}
		}
	}
	require.NotEmpty(t, declared, "the package's files declare no grant function: the reading enumerated nothing")
	listed := map[string]bool{}
	for call := range grantTable(t) {
		name, _, _ := strings.Cut(call, "(")
		require.NotEmpty(t, declared[name], "grantTable lists %s, which no file of the package declares as a grant", call)
		listed[name] = true
	}
	for name, path := range declared {
		require.True(t, listed[name], "%s declares the grant %s, which grantTable does not list", path, name)
	}
}

// The buckets envoy-infra buckets copies, whose infos the operator reads outside a hold and whose
// streams it snapshots, makes, changes, removes and restores only inside one.
var copiedBuckets = []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state"}

// operatorReleased is Operator(OperatorPhaseReleased)'s publish list: reads only, no snapshot and
// no stream create, each of which writes a subject its requester chooses.
func operatorReleased() []string {
	publish := []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.KV_envoy_session_consumers",
	}
	for _, b := range copiedBuckets {
		publish = append(publish, "$JS.API.STREAM.INFO.KV_"+b)
	}
	return append(publish,
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.ENVOY_MEASURE",
	)
}

// operatorPrepare is Operator(OperatorPhasePrepare)'s publish list as the plan writes it.
func operatorPrepare() []string {
	return append(operatorReleased(),
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.KV_legion_agents",
		"$JS.API.STREAM.INFO.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
	)
}

// operatorHeld is Operator(OperatorPhaseHeld)'s publish list as the plan writes it, with every
// snapshot and the create of ENVOY_MEASURE, which released held before.
func operatorHeld() []string {
	publish := append(operatorPrepare(),
		"$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.DELETE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.NAMES",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.CREATE.ENVOY_MEASURE",
		"$KV.envoy_session_consumers.>",
		"$JS.API.STREAM.CREATE.KV_envoy_session_consumers",
		"$JS.API.STREAM.SNAPSHOT.KV_envoy_session_consumers",
		"$JS.SNAPSHOT.ACK.KV_envoy_session_consumers.>",
		"$JS.API.STREAM.RESTORE.KV_envoy_session_consumers",
		"$JS.SNAPSHOT.RESTORE.KV_envoy_session_consumers.*",
	)
	for _, b := range copiedBuckets {
		publish = append(publish,
			"$JS.API.STREAM.CREATE.KV_"+b,
			"$JS.API.STREAM.UPDATE.KV_"+b,
			"$JS.API.STREAM.DELETE.KV_"+b,
			"$JS.API.STREAM.SNAPSHOT.KV_"+b,
			"$JS.SNAPSHOT.ACK.KV_"+b+".>",
			"$JS.API.STREAM.RESTORE.KV_"+b,
			"$JS.SNAPSHOT.RESTORE.KV_"+b+".*",
			"$KV."+b+".hold.barrier.*",
		)
	}
	publish = append(publish,
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.CREATE.KV_legion_agents",
		"$JS.API.STREAM.CREATE.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.CREATE.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.UPDATE.KV_legion_agents",
		"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.UPDATE.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.CONSUMER.DELETE.*.*",
	)
	for _, s := range []string{"ENVOY_NOTIFICATIONS", "KV_legion_agents", "KV_envoy_dpop_proofs", "KV_envoy_webhook_redelivery"} {
		publish = append(publish,
			"$JS.API.STREAM.SNAPSHOT."+s,
			"$JS.SNAPSHOT.ACK."+s+".>",
			"$JS.API.STREAM.RESTORE."+s,
			"$JS.SNAPSHOT.RESTORE."+s+".*",
		)
	}
	return publish
}

// Operator's three phases and HoldProbe are each exactly the lists the plan writes, entry for
// entry and in order, so a subject added to any phase, or a phase that grants another's entry, fails
// here naming it. Every operator connection subscribes its own inbox prefix alone.
func TestOperatorIsExactly(t *testing.T) {
	inbox := []string{"_INBOX_envoy._operator.>"}
	for phase, want := range map[natsgrant.OperatorPhase][]string{
		natsgrant.OperatorPhaseReleased: operatorReleased(),
		natsgrant.OperatorPhasePrepare:  operatorPrepare(),
		natsgrant.OperatorPhaseHeld:     operatorHeld(),
	} {
		got := natsgrant.Operator(phase)
		for _, entry := range got.Publish {
			require.Contains(t, want, entry, "Operator(%s) publishes %q, which the plan's list does not hold", phase, entry)
		}
		for _, entry := range want {
			require.Contains(t, got.Publish, entry, "Operator(%s) does not publish %q, which the plan's list holds", phase, entry)
		}
		require.Equal(t, natsgrant.Permissions{Publish: want, Subscribe: inbox}, got, "Operator(%s)", phase)
	}
	require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased), natsgrant.Operator("paused"),
		"a phase outside the three is answered with the released grant")
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_ENVOY_HOLD_PROBE.none"},
		Subscribe: []string{"_ENVOY_HOLD_PROBE.none"},
	}, natsgrant.HoldProbe())
	require.Equal(t, "_INBOX_envoy._operator", natsgrant.OperatorInbox)
	require.Equal(t, "ENVOY_HOLD_BARRIER", natsgrant.HoldBarrierStream)
}

// The operator's inbox prefix sits under the one reply root, "_INBOX_envoy", as a token of its
// own, so a render that moves JetStream into an account of its own and exports only the reply
// root reaches the operator's replies through that one export. It fails when the operator's prefix
// leaves the root, as "_INBOX_envoy_operator" did, which shares the root's characters but not its
// token.
func TestTheOperatorInboxIsUnderTheReplyRoot(t *testing.T) {
	require.Equal(t, "_INBOX_envoy", natsgrant.ReplyRoot)
	require.True(t, strings.HasPrefix(natsgrant.OperatorInbox, natsgrant.ReplyRoot+"."),
		"OperatorInbox %q is not under the reply root %q", natsgrant.OperatorInbox, natsgrant.ReplyRoot)
	require.True(t, natsserver.SubjectMatchesFilter(natsgrant.OperatorInbox+".x", natsgrant.ReplyRoot+".>"),
		"the reply root's export %s.> does not reach an operator reply", natsgrant.ReplyRoot)
}

// No grant the package builds names the retired hold bucket, KV_envoy_maintenance or its keys:
// the hold lives in the broker's Postgres, and a NATS record of it could be stored over by any
// user with a JetStream API grant.
func TestNoGrantNamesTheRetiredHoldBucket(t *testing.T) {
	for name, grant := range grantTable(t) {
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe, grant.PublishDeny, grant.SubscribeDeny) {
			require.False(t, strings.Contains(entry, "KV_envoy_maintenance") || strings.Contains(entry, "$KV.envoy_maintenance."),
				"%s names the retired hold bucket in %q", name, entry)
		}
	}
}

// No grant the package builds subscribes a subject any KV bucket's key can have: each subscribe
// entry is held to $KV.> by NATS's own rule for two subjects that one literal subject could both
// match (nats-server's SubjectsCollide), so a $KV.<bucket>.> of any bucket, a $KV.*.>, a *.> or a
// > is caught as a literal key is. A push consumer of ENVOY_NOTIFICATIONS, which the prepare and
// held operator can create, becomes active only while some client subscribes exactly its deliver
// subject (nats-server v2.15.1 server/sublist.go:186-193), and then delivers each message under its
// own subject to every matching subscriber (server/stream.go:8620-8621), the bucket's stream, which
// captures $KV.<bucket>.>, among them: measured on one server, a notification was stored inside
// KV_envoy_sessions. A subscribe of a key subject in any grant would be that client.
func TestNoGrantSubscribesAKeySubject(t *testing.T) {
	const keys = "$KV.>"
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Subscribe {
			fields := strings.Fields(entry)
			require.NotEmpty(t, fields, "%s subscribes a blank entry", name)
			require.False(t, natsserver.SubjectsCollide(fields[0], keys),
				"%s subscribes %q, which a key subject of some bucket (%s) matches", name, entry, keys)
		}
	}
	for _, pattern := range []string{"$KV.envoy_roles.>", "$KV.envoy_sessions.k", "$KV.*.>", ">", "*.>", "$KV.envoy_sessions.*"} {
		require.True(t, natsserver.SubjectsCollide(pattern, keys), "the rule misses %q", pattern)
	}
	for _, pattern := range []string{"_INBOX.>", "notifications.>", "$KV", "KV.envoy_roles.>"} {
		require.False(t, natsserver.SubjectsCollide(pattern, keys), "the rule refuses %q, which no key subject matches", pattern)
	}
}
