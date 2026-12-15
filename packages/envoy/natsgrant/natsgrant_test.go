package natsgrant_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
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

// knownSessionPurge and streamNames are the entries every set built on listenerGrant has gained
// since the merge base the fixture records, beside the state buckets' subjects (withStateBuckets):
// streamNames right after accountInfo, and the known-session store's purge of its replaced chunks'
// markers (internal/kvchunk, session.KnownSessions.purgeChunkMarkers) right after the interest
// bucket's purge.
const (
	accountInfo       = "$JS.API.INFO"
	streamNames       = "$JS.API.STREAM.NAMES"
	interestPurge     = "$JS.API.STREAM.PURGE.KV_envoy_interests"
	knownSessionPurge = "$JS.API.STREAM.PURGE.KV_envoy_known_sessions"
)

// sinceMergeBase is a set the fixture records with streamNames added after its one accountInfo and
// knownSessionPurge added after its one interestPurge, each of which it must hold, so a fixture
// set either addition does not reach fails here rather than compare unchanged.
func sinceMergeBase(t *testing.T, base set, name string) set {
	t.Helper()
	infoAt := slices.Index(base.Publish, accountInfo)
	require.NotEqual(t, -1, infoAt, "the fixture's %s holds no %s to add %s after", name, accountInfo, streamNames)
	require.NotContains(t, base.Publish, streamNames, "the fixture's %s already holds %s", name, streamNames)
	publish := slices.Insert(slices.Clone(base.Publish), infoAt+1, streamNames)
	at := slices.Index(publish, interestPurge)
	require.NotEqual(t, -1, at, "the fixture's %s holds no %s to add %s after", name, interestPurge, knownSessionPurge)
	require.NotContains(t, publish, knownSessionPurge, "the fixture's %s already holds %s", name, knownSessionPurge)
	base.Publish = slices.Insert(publish, at+1, knownSessionPurge)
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
// are the listener state and last-seen buckets' subjects (withStateBuckets), JetStream's stream
// names and the known-session bucket's purge (sinceMergeBase), each added to every set built on
// listenerGrant, the four grants Dispatch gained (withLegionStateDurable, withCIRevisions,
// withRecordStatus, withRoomSubjects) and the CI store's writes it gave up
// (withoutDispatchsBucketWrites), each to or from the Dispatch set alone, and the selection bucket.
// The listener's two sets end their publish list with the selection bucket's reads and writes
// (withSelectionBucket), which the fresh consumer naming mode needs, while Host, Dispatch, the
// session's set and the daemon's gain none of them. Every row compares the full list.
func TestEachGrantMatchesTheSetItReplaces(t *testing.T) {
	var base mergeBase
	readJSON(t, "testdata/merge-base-grants.json", &base)
	require.Equal(t, []string{"example-host-a", "example-dispatch", "example-hub"}, base.MachineIDs)
	for _, id := range base.MachineIDs {
		for name, pair := range map[string]struct {
			want set
			got  natsgrant.Permissions
		}{
			"Listener":     {withSelectionBucket(withStateBuckets(t, base.Listener[id], id)), natsgrant.Listener(id)},
			"ListenerHost": {withSelectionBucket(withStateBuckets(t, base.ListenerHost[id], id)), natsgrant.ListenerHost(id)},
			"Dispatch":     {withRoomSubjects(withRecordStatus(t, withCIRevisions(t, withLegionStateDurable(t, withStateBuckets(t, withoutDispatchsBucketWrites(t, base.Dispatch[id]), id))))), natsgrant.Dispatch(id)},
			"Host":         {withStateBuckets(t, base.Host[id], id), natsgrant.Host(id)},
		} {
			name := name + "(" + strconv.Quote(id) + ")"
			requireSet(t, sinceMergeBase(t, pair.want, name), pair.got, name)
		}
	}
	requireSet(t, base.SessionPattern, natsgrant.SessionPattern(), "SessionPattern()")
	requireSet(t, base.Daemon, natsgrant.Daemon(), "Daemon()")
	require.NotEmpty(t, base.DispatchDurables)
	require.Equal(t, append(slices.Clone(base.DispatchDurables), "legion-state-events"), natsgrant.DispatchDurables())
}

// withoutDispatchsBucketWrites is dispatch, a Dispatch set of the merge-base fixture, without the
// key-value calls Dispatch gave up after the merge base: every entry of the CI store's,
// envoy_ci_state, which the listener grant names after legion_agents', but its stream info. That
// entry is the first of the read request's calls (natsgrant.ReadRequestCalls), which Dispatch keeps
// where the listener grant names it, so it stays where the fixture holds it; withCIRevisions adds
// the request's put and direct get after the revisions durable's calls. The webhook redelivery
// bucket's entries, which follow delivery-jobs' acknowledgement in the fixture, stay. The fixture
// must hold each entry it takes out once, so a fixture set the change does not reach fails here
// rather than compare unchanged.
func withoutDispatchsBucketWrites(t *testing.T, dispatch set) set {
	t.Helper()
	const stream = "KV_envoy_ci_state"
	gone := []string{
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$KV.envoy_ci_state.>",
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.DELETE." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
	for _, entry := range gone {
		at := slices.Index(dispatch.Publish, entry)
		require.True(t, at >= 0 && !slices.Contains(dispatch.Publish[at+1:], entry), "the fixture's Dispatch set holds %s other than once", entry)
	}
	return set{
		Publish:   slices.DeleteFunc(slices.Clone(dispatch.Publish), func(entry string) bool { return slices.Contains(gone, entry) }),
		Subscribe: dispatch.Subscribe,
	}
}

// withLegionStateDurable is dispatch, a Dispatch set of the merge-base fixture, with the grant
// Dispatch gained after the merge base: the Legion state intake's durable legion-state-events
// (dispatch://INFRA-3931), which DispatchDurables names after the two the fixture holds, so its
// four calls follow delivery-jobs' in the publish list. Nothing else of the set moves here: the
// listener state and last-seen buckets' subjects and the known-session purge are
// withStateBuckets's and sinceMergeBase's.
func withLegionStateDurable(t *testing.T, dispatch set) set {
	t.Helper()
	after := slices.Index(dispatch.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS.delivery-jobs.>")
	require.GreaterOrEqual(t, after, 0, "the fixture's Dispatch set holds no delivery-jobs acknowledgement")
	return set{
		Publish: slices.Insert(slices.Clone(dispatch.Publish), after+1,
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.legion-state-events",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.legion-state-events.>",
			"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-state-events",
			"$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>",
		),
		Subscribe: dispatch.Subscribe,
	}
}

// withCIRevisions is dispatch, a Dispatch set of the merge-base fixture with the Legion state
// intake's durable (withLegionStateDurable), with what Dispatch gained after the merge base for
// intake's CI evidence: after legion-state-events' calls in the publish list, the info, pull and
// acknowledgements of its durable dispatch-ci-revisions on ENVOY_CI_REVISIONS, then the put of a
// read request's key in envoy_ci_state and that key's direct get (natsgrant.ReadRequestCalls but
// the bucket's stream info, which the fixture holds already); and in the subscribe list, before
// every session's agent stream frames, the inbox prefix of the reader of the revisions. Nothing
// else of the set moves here.
func withCIRevisions(t *testing.T, dispatch set) set {
	t.Helper()
	after := slices.Index(dispatch.Publish, "$JS.ACK.ENVOY_NOTIFICATIONS.legion-state-events.>")
	require.GreaterOrEqual(t, after, 0, "the Dispatch set holds no legion-state-events acknowledgement")
	frames := slices.Index(dispatch.Subscribe, "agentstream.*.frames")
	require.GreaterOrEqual(t, frames, 0, "the fixture's Dispatch set subscribes no agent stream frames")
	return set{
		Publish: slices.Insert(slices.Clone(dispatch.Publish), after+1,
			"$JS.API.CONSUMER.INFO.ENVOY_CI_REVISIONS.dispatch-ci-revisions",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_REVISIONS.dispatch-ci-revisions",
			"$JS.ACK.ENVOY_CI_REVISIONS.dispatch-ci-revisions.>",
			"$KV.envoy_ci_state.ci.ask.*.*.*",
			"$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.ci.ask.*.*.*",
		),
		Subscribe: slices.Insert(slices.Clone(dispatch.Subscribe), frames, "_INBOX_envoy._dispatch_ci_revisions.>"),
	}
}

// withRecordStatus is dispatch, a Dispatch set of the merge-base fixture with what withCIRevisions
// adds, with the two calls of the CI store's writer that Dispatch's commit status recovery pass
// gained (cmd/dispatch's statusRecovery, through cistore.Writer.RecordStatus), right after the read
// request's direct get: the put of a pull request's record, whose key is four tokens, and that
// key's direct get. The bucket's stream info, the writer's third call, is the one the fixture holds
// already. Nothing else of the set moves here.
func withRecordStatus(t *testing.T, dispatch set) set {
	t.Helper()
	after := slices.Index(dispatch.Publish, "$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.ci.ask.*.*.*")
	require.GreaterOrEqual(t, after, 0, "the Dispatch set holds no direct get of a read request's key")
	return set{
		Publish: slices.Insert(slices.Clone(dispatch.Publish), after+1,
			"$KV.envoy_ci_state.*.*.*.*",
			"$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.*.*.*.*",
		),
		Subscribe: dispatch.Subscribe,
	}
}

// withSelectionBucket is s with the session consumers' selection bucket's calls appended to its
// publish list, as Listener appends them: the record store's leader read and key writes
// (KVRecordStore), the two calls consumernames.KVStore makes.
func withSelectionBucket(s set) set {
	stream := "KV_" + consumernames.SessionBucket
	s.Publish = append(slices.Clone(s.Publish),
		"$JS.API.STREAM.MSG.GET."+stream,
		"$KV."+consumernames.SessionBucket+".>",
	)
	return s
}

// The selection bucket's grant is the two calls the listener makes on it, through
// consumernames.KVStore: the leader read of a key's last message and the writes to its keys. It
// can neither create the bucket's stream nor update it, so a listener never makes a lost bucket
// again empty, and it holds none of nats.go's KV calls the listener does not make (the stream's
// info, a direct get, a watcher's consumer and its flow control). Only the users that manage
// session consumers hold it. Before, the listener held seven entries on the bucket, KVWrite less
// the stream's create and update.
func TestTheListenerWritesTheSelectionBucketAndCannotCreateIt(t *testing.T) {
	stream := "KV_" + consumernames.SessionBucket
	want := []string{"$JS.API.STREAM.MSG.GET." + stream, "$KV." + consumernames.SessionBucket + ".>"}
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":     natsgrant.Listener("example-host-a"),
		"ListenerHost": natsgrant.ListenerHost("example-host-a"),
	} {
		var held []string
		for _, entry := range grant.Publish {
			if strings.Contains(entry, stream) || strings.HasPrefix(entry, "$KV."+consumernames.SessionBucket+".") {
				held = append(held, entry)
			}
		}
		require.Equal(t, want, held, "%s's entries on the selection bucket", name)
	}
	// Control: KVWrite, which every other bucket's writer holds, does carry the create.
	require.Contains(t, natsgrant.KVWrite(consumernames.SessionBucket), "$JS.API.STREAM.CREATE."+stream)
	for _, refused := range []string{"$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream} {
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener":     natsgrant.Listener("example-host-a"),
			"ListenerHost": natsgrant.ListenerHost("example-host-a"),
			"Dispatch":     natsgrant.Dispatch("example-host-a"),
			"Host":         natsgrant.Host("example-host-a"),
		} {
			require.NotContains(t, grant.Publish, refused, "%s may create or update the selection bucket", name)
		}
	}
	require.NotContains(t, natsgrant.Dispatch("example-host-a").Publish, "$KV."+consumernames.SessionBucket+".>")
	require.NotContains(t, natsgrant.Host("example-host-a").Publish, "$KV."+consumernames.SessionBucket+".>")
}

// Measure() is the grant of the static user envoy-measure (the fixture, as the deployment
// repository's clustered hub renders it at the commit its source names) with one publish entry
// more: _INBOX_envoy._measure.cutover.>, the cutover inbox under the reply root, on which the job's
// probe publishes once its inbox moves there (TestMeasureSubscribesItsInboxUnderBothRoots). The
// static user lacks that entry because its probe publishes under the legacy inbox alone (the hub's
// hubMeasureProbeSubject). The fixture holds the leader read of a session's selection record
// ($JS.API.STREAM.MSG.GET.KV_envoy_session_consumers), which the job needs once sessions run on
// fresh names. The static user goes when the job moves to the auth service, and this test with it.
func TestMeasureMatchesTheDeployedList(t *testing.T) {
	const movedCutover = "_INBOX_envoy._measure.cutover.>"
	var deployed set
	readJSON(t, "testdata/deployment-measure-grant.json", &deployed)
	require.NotContains(t, deployed.Publish, movedCutover,
		"the deployed list publishes %s now: drop the difference this test adds", movedCutover)
	deployed.Publish = append(deployed.Publish, movedCutover)
	requireSet(t, deployed, natsgrant.Measure(), "Measure()")
}

// The measurement job's grant reads a session's selection record from the stream's leader, as
// consumernames.KVStore reads it, and nothing else of the bucket's API: the server refuses its
// direct get, a write of a key, and its stream's create, update, purge and delete. The control is
// the same grant without the leader read, which the server refuses the read.
func TestTheMeasurementGrantReadsASessionsRecordAndNothingElseOfTheBucket(t *testing.T) {
	stream := "KV_" + consumernames.SessionBucket
	leaderRead := "$JS.API.STREAM.MSG.GET." + stream
	measure := natsgrant.Measure()
	without := measure
	without.Publish = slices.DeleteFunc(slices.Clone(measure.Publish), func(entry string) bool { return entry == leaderRead })

	for _, tc := range []struct {
		name  string
		grant natsgrant.Permissions
		reads bool
	}{
		{name: "control: the grant without the leader read", grant: without, reads: false},
		{name: "Measure()", grant: measure, reads: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			seed, public := testnats.User(t)
			_, admin := testnats.User(t)
			quote := func(subjects []string) string {
				out := make([]string, len(subjects))
				for i, subject := range subjects {
					out[i] = strconv.Quote(subject)
				}
				return strings.Join(out, ", ")
			}
			config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }, { nkey: %q } ]\n}\nno_auth_user: %q\n",
				public, quote(tc.grant.Publish), quote(tc.grant.Subscribe), admin, admin)
			_, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
			adminConn := testnats.Connect(t, uri)
			t.Cleanup(adminConn.Close)
			adminStore, err := consumernames.CreateSessionBucket(ctx, adminConn, bus.ConnRequester{Conn: adminConn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone})
			require.NoError(t, err)
			_, err = adminStore.Write(ctx, "ses-measured", consumernames.Record{Current: "session~N", Start: 7}, 0)
			require.NoError(t, err)

			violations := make(chan error, 16)
			conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.CustomInboxPrefix("_INBOX_envoy_measure"),
				natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { violations <- err }))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			refused := func(subject string) {
				t.Helper()
				deadline := time.After(10 * time.Second)
				for {
					select {
					case err := <-violations:
						if strings.Contains(err.Error(), "Permissions Violation for Publish to") && strings.Contains(err.Error(), strconv.Quote(subject)) {
							return
						}
					case <-deadline:
						t.Fatalf("the server named no publish violation for %q", subject)
					}
				}
			}

			readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			record, _, err := consumernames.NewKVStore(bus.ConnRequester{Conn: conn}).Read(readCtx, "ses-measured")
			if !tc.reads {
				require.Error(t, err, "the grant without the leader read read the record")
				refused(leaderRead)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "session~N", record.Current)

			for _, subject := range []string{
				"$JS.API.DIRECT.GET." + stream,
				"$KV." + consumernames.SessionBucket + ".ses-measured",
				"$JS.API.STREAM.CREATE." + stream,
				"$JS.API.STREAM.UPDATE." + stream,
				"$JS.API.STREAM.PURGE." + stream,
				"$JS.API.STREAM.DELETE." + stream,
			} {
				require.NoError(t, conn.Publish(subject, []byte("{}")))
				require.NoError(t, conn.Flush())
				refused(subject)
			}
		})
	}
	require.Len(t, without.Publish, len(measure.Publish)-1, "Measure() holds the leader read once")
	for _, entry := range measure.Publish {
		if entry != leaderRead && (strings.Contains(entry, stream) || strings.Contains(entry, "$KV."+consumernames.SessionBucket)) {
			t.Fatalf("Measure() names the selection bucket in %q besides its leader read", entry)
		}
	}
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

func TestProofFrontierGrantNamesOnlyTheConfiguredDispatchDurablesAndItsInbox(t *testing.T) {
	grant, err := natsgrant.ProofFrontier([]string{"EXAMPLE", "SECOND"})
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.>",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND.>",
		},
		Subscribe: []string{"_INBOX_proof_frontier.>"},
	}, grant)
}

func TestProofFrontierGrantRefusesInvalidProjectLists(t *testing.T) {
	for name, projects := range map[string][]string{
		"nil list":       nil,
		"empty list":     {},
		"empty key":      {""},
		"exchange scope": {"-"},
		"wildcard":       {"*"},
		"wildcard mixed": {"EXAMPLE", "*"},
		"lowercase":      {"example"},
		"repeated":       {"EXAMPLE", "EXAMPLE"},
		"dotted":         {"EXAMPLE.SECOND"},
		"unsorted":       {"SECOND", "EXAMPLE"},
		"too many":       strings.Split("AA,AB,AC,AD,AE,AF,AG,AH,AI,AJ,AK,AL,AM,AN,AO,AP,AQ", ","),
	} {
		t.Run(name, func(t *testing.T) {
			grant, err := natsgrant.ProofFrontier(projects)
			require.Error(t, err)
			require.Equal(t, natsgrant.Permissions{}, grant)
		})
	}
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

// topologyPublish is the publish list of the topology service's grant for the stores of
// topology.Declared(), spelled here from each row: JetStream's account info; then, for each store,
// the info, create and update of its stream by the stream's exact name, a bucket's stream being
// KV_<bucket>; and, after each store, for each of its declared consumers, the durable's info and
// create by its exact name, and the create with a filter token after the name, the subject nats.go
// v1.55.0 sends the create of a consumer of one filter subject on (jsm.go, the create subject with
// the filter subject).
func topologyPublish(t *testing.T) []string {
	t.Helper()
	publish := []string{"$JS.API.INFO"}
	for _, store := range topology.Declared() {
		var stream string
		switch {
		case store.Stream != nil && store.Bucket == nil:
			stream = store.Stream.Name
		case store.Bucket != nil && store.Stream == nil:
			stream = "KV_" + store.Bucket.Bucket
		default:
			require.FailNow(t, "a row of topology.Declared() sets both or neither of Stream and Bucket", "%+v", store)
		}
		require.NotEmpty(t, stream, "a row of topology.Declared() names no stream: %+v", store)
		publish = append(publish, "$JS.API.STREAM.INFO."+stream, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
		for _, consumer := range store.Consumers {
			durable := consumer.Config.Durable
			require.NotEmpty(t, durable, "a declared consumer of %s names no durable", stream)
			publish = append(publish,
				"$JS.API.CONSUMER.INFO."+stream+"."+durable,
				"$JS.API.CONSUMER.CREATE."+stream+"."+durable,
				"$JS.API.CONSUMER.CREATE."+stream+"."+durable+".>",
			)
		}
	}
	return publish
}

// The topology service's grant changes only the stores topology.Declared() holds.
// Its publish list is topologyPublish's, entry for entry and in order, so a
// store or consumer of the table without each of its entries, or an entry of no store of the
// table, fails here; the walk reaches a bucket and a consumer, since the table holds the listener
// state bucket and the revisions stream with Dispatch's durable. No publish entry collides, by
// nats-server's own rule for two subjects one literal subject could both match (SubjectsCollide),
// with the info, create or update of the notification stream, of the interest bucket's stream or
// of a stream the table does not hold, with a stream's delete or purge, with the create of another
// consumer of the revisions stream or of any consumer of the notification stream, with a
// consumer's delete or pull, with a read of a stored message (a direct get, a stream message get),
// or with any notification subject, and no entry names ENVOY_NOTIFICATIONS. Its one subscribe is
// its own inbox prefix, TopologyInbox, under the reply root, and it has no deny list. The control
// is a grant of the whole JetStream API, which collides with each of those JetStream calls.
func TestTheTopologyGrantChangesOnlyTheDeclaredStreams(t *testing.T) {
	grant := natsgrant.Topology()
	require.Equal(t, "_INBOX_envoy._topology", natsgrant.TopologyInbox)
	require.Equal(t, topologyPublish(t), grant.Publish, "Topology() publish")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_listener", "the walk of the table reached no bucket")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions.>", "the walk of the table reached no consumer")
	require.Equal(t, []string{"_INBOX_envoy._topology.>"}, grant.Subscribe, "Topology() subscribe")
	require.Empty(t, grant.PublishDeny, "Topology() publish deny")
	require.Empty(t, grant.SubscribeDeny, "Topology() subscribe deny")
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		require.NotContains(t, entry, "ENVOY_NOTIFICATIONS", "Topology() names the notification stream")
	}
	forbidden := []string{
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.KV_envoy_interests",
		"$JS.API.STREAM.CREATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.INFO.ENVOY_UNDECLARED",
		"$JS.API.STREAM.CREATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.UPDATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.other.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>",
		"$JS.API.CONSUMER.DELETE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"notifications.>",
	}
	require.Empty(t, collisions(grant, forbidden), "Topology() publishes a subject past the declared stores")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// Every reply inbox a grant of this package subscribes sits under one token, ReplyRoot, which a
// render that puts JetStream in an account of its own exports to the clients' account as
// ReplyRoot+".>": a push or ordered consumer's deliveries and a stream's republish reach a client
// only through a subject that account exports. A reply inbox is a subscribe whose first token
// begins _INBOX, as nats.go's and nats.js's default prefix and every prefix this package names do
// (outsideTheRoot). Each row is one kind's grant, its inbox prefix under the root once its client
// moved, and the inboxes it still subscribes outside the root while its client moves
// (transitional), each named: nats.go's _INBOX.> for the listener's kinds, Dispatch and the daemon,
// the edge listener's own machine's prefix, the measurement job's prefix before its move,
// the JetStream reader's prefix (JSReadInbox), the proof frontier service's prefix
// (ProofFrontierInbox), the leader step-down service's prefix (StepDownInbox), the OSS Verify
// find-index runner's prefix (OSSVFindInbox) and the prefix of the Job that makes its durable
// (OSSVFindConsumersInbox). For each row, every reply inbox of the grant is under the root or one
// the row names; each one the row names is one the grant subscribes and one the root's export does
// not reach; and a prefix under the root is reached by the root's export and admitted by the
// grant. So a kind that subscribes any other inbox outside the root fails, naming it. The control
// is the edge row's grant checked without its listing, which names the edge's prefix.
func TestEveryReplyPrefixIsUnderTheReplyRoot(t *testing.T) {
	require.Equal(t, "_INBOX_envoy", natsgrant.ReplyRoot)
	export := natsgrant.ReplyRoot + ".>"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	frontier, err := natsgrant.ProofFrontier([]string{"EXAMPLE"})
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
		// Dispatch's CI revisions reader is under the root (DispatchCIRevisionsInbox), and
		// outsideTheRoot passes its subscribe; the row names no prefix, since the grant's role lanes
		// carry queue groups, which subscribes does not model, and
		// TestDispatchsGrantBindsTheCIRevisionsDurable holds the grant to that prefix on a server.
		{"dispatch", natsgrant.Dispatch("m"), "", []string{"_INBOX.>"}},
		{"host", natsgrant.Host("m"), "", []string{"_INBOX.>"}},
		{"daemon", natsgrant.Daemon(), "", []string{"_INBOX.>"}},
		{"session pattern", natsgrant.SessionPattern(), "", nil},
		{"session", session, "", nil},
		// The measurement job's prefix before its move shares the root's characters but not its
		// token, so the root's export does not reach it; it goes when no job sets it.
		{"measure", natsgrant.Measure(), natsgrant.MeasureInbox, []string{"_INBOX_envoy_measure.>"}},
		// The JetStream reader's prefix is the one the deployment's static user names, outside the
		// root. The reader only sends requests, and a request's reply comes back through the
		// service import's response mapping, which needs no export (ReplyRoot).
		{"jsread", natsgrant.JSRead(), "", []string{"_INBOX_legion_jsread.>"}},
		{"proof-frontier", frontier, "", []string{"_INBOX_proof_frontier.>"}},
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
		// The topology service's prefix is under the root from its start.
		{"topology", natsgrant.Topology(), natsgrant.TopologyInbox, nil},
		// The edge listener's own machine's prefix shares the root's characters but not its token,
		// so a render with JetStream in an account of its own exports it once per edge machine
		// until the edge listener moves under the root.
		{"edge", edge(t, "m", "PRIV"), "", []string{"_INBOX_envoy_edge_m.>"}},
		// A dotted machine id (R18) is one token of that prefix, spelled as the listener spells it,
		// so the prefix a render exports for it is the spelled one, outside the root as well.
		{"edge with a dotted machine id", edge(t, "host.example.internal", "PRIV"), "", []string{"_INBOX_envoy_edge_host%2Eexample%2Einternal.>"}},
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
	t.Run("control: the edge's grant without its listing names the edge's prefix", func(t *testing.T) {
		require.Equal(t, []string{"_INBOX_envoy_edge_m.>"}, outsideTheRoot(edge(t, "m", "PRIV"), nil))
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

// edgeGolden is testdata/edge.golden.json: the edge listener's grant for the machine id and the
// projects it names, which the deployment repository's hub user for an edge listener copies entry
// for entry. It is written by hand and never regenerated, so a change to Edge, or to a name it is
// built from, fails here until the golden and that copy change with it.
type edgeGolden struct {
	MachineID   string   `json:"machine_id"`
	Projects    []string `json:"projects"`
	Publish     []string `json:"publish"`
	Subscribe   []string `json:"subscribe"`
	PublishDeny []string `json:"publish_deny"`
}

// edge is natsgrant.Edge(machineID, projects), which must take the list.
func edge(t *testing.T, machineID string, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Edge(machineID, projects)
	require.NoError(t, err, "Edge(%q, %v)", machineID, projects)
	return grant
}

// The edge listener's grant is the golden, element for element and in order. Its publish deny is
// the listener's, Dispatch's lane and GitHub's lane (check l5 of dispatch://INFRA-3589), and it has
// no subscribe deny.
func TestTheEdgeGrantIsTheGolden(t *testing.T) {
	var golden edgeGolden
	readJSON(t, "testdata/edge.golden.json", &golden)
	require.Equal(t, "m", golden.MachineID)
	require.Equal(t, []string{"PRIV"}, golden.Projects)
	grant := edge(t, golden.MachineID, golden.Projects...)
	requireSet(t, set{Publish: golden.Publish, Subscribe: golden.Subscribe}, grant, "Edge("+strconv.Quote(golden.MachineID)+", "+strings.Join(golden.Projects, ",")+")")
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>"}, golden.PublishDeny)
	require.Equal(t, golden.PublishDeny, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
}

// Edge is Listener with the edge's changes and nothing else. In publish: in place of every
// notification topic, the finite list of the edge's own subjects - the agent subjects, each
// project's role subjects, the relay subjects, every edge machine's relay receipts, the resume
// lane, and the exception lanes of the agent subjects and of each project's role subjects - and no
// create or update of the stream or of any bucket's stream, no direct get of any bucket, none of
// the calls of the listener state bucket (ListenerState) or of the last-seen bucket (LastSeen),
// all of which Listener holds and the edge's grant never does.
// In place of the write of every key of the selection bucket, it holds a
// session's record (a key of one token) and its own durable's record. In subscribe: its own
// machine's inbox prefix in place of every reply inbox, every session's relay subject and its own
// machine's relay receipts, and neither role-lane queue group. Its publish deny is Listener's. So
// a change to Listener reaches Edge, and the golden above says that it did.
func TestTheEdgeGrantIsTheListenersWithTheEdgesChanges(t *testing.T) {
	for _, id := range []string{"m", "example-hub"} {
		require.Equal(t, "_INBOX_envoy_edge_"+id, natsgrant.EdgeInboxPrefix(id), "EdgeInboxPrefix(%q)", id)
		require.Equal(t, "notifications.envoy.relayreply."+id, natsgrant.EdgeRelayReplyPrefix(id), "EdgeRelayReplyPrefix(%q)", id)
		for _, projects := range [][]string{{"PRIV"}, {"OTHER", "PRIV"}} {
			listener, edge := natsgrant.Listener(id), edge(t, id, projects...)
			state := slices.Concat(natsgrant.ListenerState(id), natsgrant.LastSeen())
			require.Equal(t, "notifications.>", listener.Publish[0])
			kept := slices.DeleteFunc(slices.Clone(listener.Publish[1:]), func(entry string) bool {
				return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.") || strings.HasPrefix(entry, "$JS.API.DIRECT.GET.") || slices.Contains(state, entry)
			})
			require.Len(t, kept, len(listener.Publish)-1-2*(1+len(bus.ListenerBuckets()))-len(bus.ListenerBuckets())-len(state), "Listener(%q) holds every notification topic, the create and update of the stream and of each bucket's stream, each bucket's direct get, and the listener state and last-seen buckets' calls", id)
			selection := slices.Index(kept, "$KV.envoy_session_consumers.>")
			require.NotEqual(t, -1, selection, "Listener(%q) writes every key of the selection bucket", id)
			kept = slices.Replace(kept, selection, selection+1, "$KV.envoy_session_consumers.*", "$KV.envoy_session_consumers.durable.listener-"+id)
			own := []string{"notifications.agent.>"}
			for _, project := range projects {
				own = append(own, "notifications.role."+project+".>")
			}
			own = append(own, "notifications.envoy.deliver.*", "notifications.envoy.relayreply.>", "notifications.envoy.resume.>", "notifications.envoy.exceptions.notifications.agent.>")
			for _, project := range projects {
				own = append(own, "notifications.envoy.exceptions.notifications.role."+project+".>")
			}
			require.Equal(t, append(own, kept...), edge.Publish, "Edge(%q, %v) publish", id, projects)
			require.Equal(t, []string{"_INBOX_envoy_edge_" + id + ".>", "notifications.envoy.deliver.*", "notifications.envoy.relayreply." + id + ".>"}, edge.Subscribe, "Edge(%q, %v) subscribe", id, projects)
			require.Equal(t, listener.PublishDeny, edge.PublishDeny, "Edge(%q, %v) publish deny", id, projects)
		}
	}
}

// Check l16 of dispatch://INFRA-3589 (R18) for the edge: Edge takes a dotted machine id, such as a
// fully qualified host name, and spells it in its inbox prefix and its receipt family as the
// listener spells it in its durable (bus.ListenerSpelling): each dot as %2E, so each name is one
// subject token. An id that holds none of the characters the spelling escapes keeps its prefix
// byte for byte, so a deployed edge's prefix does not move.
func TestADottedEdgeMachineIDIsOneTokenInEachEdgeName(t *testing.T) {
	const id, spelled = "host.example.internal", "host%2Eexample%2Einternal"
	require.Equal(t, "_INBOX_envoy_edge_"+spelled, natsgrant.EdgeInboxPrefix(id))
	require.Equal(t, "notifications.envoy.relayreply."+spelled, natsgrant.EdgeRelayReplyPrefix(id))
	grant := edge(t, id, "PRIV")
	require.Equal(t, []string{"_INBOX_envoy_edge_" + spelled + ".>", "notifications.envoy.deliver.*", "notifications.envoy.relayreply." + spelled + ".>"}, grant.Subscribe)
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+bus.ListenerDurable(id))
	require.Equal(t, "listener-"+spelled, bus.ListenerDurable(id))
	for _, plain := range []string{"m", "example-hub", "edge_a-1", "EDGE"} {
		require.Equal(t, "_INBOX_envoy_edge_"+plain, natsgrant.EdgeInboxPrefix(plain), "EdgeInboxPrefix(%q)", plain)
		require.Equal(t, "notifications.envoy.relayreply."+plain, natsgrant.EdgeRelayReplyPrefix(plain), "EdgeRelayReplyPrefix(%q)", plain)
	}
}

// Two edge machines subscribe inbox prefixes and receipt families of their own, so neither is
// delivered the other's replies nor reads the other's receipts: neither's subscribe entries match
// a subject the other names. Each publishes the other's receipt, as the listener serving a
// session's relay socket answers on the family of the machine holding the session's consumer. A
// machine whose id begins another's (edge-a, edge-ab) is no exception, since a NATS wildcard
// matches whole tokens, and nor is one whose id is another's and a dotted suffix (edge-a,
// edge-a.internal), since the spelling makes the dotted id one token. The other machine's own
// entries match the same subjects, which shows the matcher finds one.
func TestEachEdgeMachineHoldsItsOwnInboxesAndReceipts(t *testing.T) {
	for _, pair := range [][2]string{{"edge-a", "edge-b"}, {"edge-a", "edge-ab"}, {"edge-a", "edge-a.internal"}, {"edge-a.internal", "edge-a"}} {
		a, b := edge(t, pair[0], "PRIV"), edge(t, pair[1], "PRIV")
		inboxOfB := natsgrant.EdgeInboxPrefix(pair[1]) + ".nuid"
		receiptOfB := natsgrant.EdgeRelayReplyPrefix(pair[1]) + ".nuid"
		require.True(t, admits(b.Subscribe, inboxOfB), "%s does not subscribe its own inbox %s", pair[1], inboxOfB)
		require.False(t, admits(a.Subscribe, inboxOfB), "%s subscribes %s's inbox %s", pair[0], pair[1], inboxOfB)
		require.True(t, admits(b.Subscribe, receiptOfB), "%s does not subscribe its own receipt %s", pair[1], receiptOfB)
		require.False(t, admits(a.Subscribe, receiptOfB), "%s subscribes %s's receipt %s", pair[0], pair[1], receiptOfB)
		require.True(t, admits(a.Publish, receiptOfB), "%s does not publish %s's receipt %s, which the relay socket's answer needs", pair[0], pair[1], receiptOfB)
	}
}

// Edge refuses, naming why and building no subject, a machine id whose prefixes would share
// another machine's: a space, which the spelling writes as a hyphen, and one holding the escape
// character '%' (a%2Eb would spell as a.b does). It also refuses what a BROKER_NATS_SERVICES entry
// refuses (natsgrant.MachineIDToken): a wildcard and an empty id. It takes a dotted id, which the
// spelling makes one token. It refuses a project list it cannot name: none, which would render the
// whole consumer and key-value reach serving no project, or one oauthwire.ValidProjects refuses (a
// wildcard here; its own tests read every rule).
func TestTheEdgeGrantRefusesAMachineOrProjectsItCannotName(t *testing.T) {
	for _, machineID := range []string{"example hub", "*", ">", "", "a%2Eb"} {
		grant, err := natsgrant.Edge(machineID, []string{"PRIV"})
		require.ErrorContains(t, err, strconv.Quote(machineID), "Edge(%q, [PRIV])", machineID)
		require.Equal(t, natsgrant.Permissions{}, grant)
	}
	_, err := natsgrant.Edge("a.b", []string{"PRIV"})
	require.NoError(t, err, "Edge(a.b, [PRIV])")
	for name, projects := range map[string][]string{"no list": nil, "an empty list": {}, "a wildcard": {"*"}} {
		grant, err := natsgrant.Edge("m", projects)
		require.Error(t, err, "Edge(m, %s)", name)
		require.Equal(t, natsgrant.Permissions{}, grant)
	}
	for _, projects := range [][]string{{"PRIV"}, {"OTHER", "PRIV"}} {
		_, err := natsgrant.Edge("m", projects)
		require.NoError(t, err, "Edge(m, %q)", projects)
	}
}

// The edge publishes each of its own lanes and nothing else of the notification topics: no event
// of another source, no Legion wake, no role subject of another project or in the form that names
// none, no kept role lane or drain cursor, no exception lane but its own two, no reply to another
// client's request and no agent stream subject, and it subscribes no agent stream subject either.
// The listener's own grant admits each publish the edge's refuses, which shows the matcher can
// find one.
func TestTheEdgeGrantPublishesNothingOutsideItsLanes(t *testing.T) {
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("m")
	for _, subject := range []string{
		"notifications.dispatch.issue.PRIV.PRIV-1.comment.created",
		"notifications.github.acme.pub.pr.1.opened",
		"notifications.slack.example-channel",
		"notifications.legion.wake",
		"notifications.team.deploy-squad",
		"notifications.role.INFRA.x",
		"notifications.role.legion-infra-controller",
		"notifications.envoy.kept.role.x",
		"notifications.envoy.kept.cursor.x",
		"notifications.envoy.exceptions.notifications.github.acme.pub.pr.1.opened",
		"notifications.envoy.exceptions.notifications.role.INFRA.x",
		"notifications.envoy.exceptions.notifications.team.deploy-squad",
		"notifications.envoy.relayreply",
		"$JS.API.STREAM.CREATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
		"$JS.API.DIRECT.GET.KV_envoy_interests.$KV.envoy_interests.k",
		"$JS.API.DIRECT.GET.KV_envoy_dpop_proofs.$KV.envoy_dpop_proofs.k",
		"$JS.API.STREAM.INFO.KV_envoy_listener",
		"$JS.API.STREAM.UPDATE.KV_envoy_listener",
		"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-m",
		"$KV.envoy_listener.lease.listener-m",
		"$JS.API.STREAM.INFO.KV_envoy_last_seen",
		"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
		"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.ses_a",
		"$KV.envoy_last_seen.seen.ses_a",
	} {
		require.False(t, admits(edge.Publish, subject), "Edge publishes %s", subject)
		require.True(t, admits(listener.Publish, subject), "Listener does not publish %s, so the matcher finds nothing", subject)
	}
	for _, subject := range []string{
		"notifications.agent.ses_a",
		"notifications.role.PRIV.reviewer",
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.relayreply.m.t1",
		"notifications.envoy.relayreply.other.t1",
		"notifications.envoy.resume.ses_a",
		"notifications.envoy.exceptions.notifications.agent.ses_a",
		"notifications.envoy.exceptions.notifications.role.PRIV.reviewer",
	} {
		require.True(t, admits(edge.Publish, subject), "Edge does not publish %s", subject)
	}
	for _, entries := range [][]string{edge.Publish, edge.Subscribe} {
		for _, entry := range entries {
			require.False(t, strings.HasPrefix(entry, "agentstream."), "Edge names the agent stream subject %q", entry)
		}
	}
	for _, entry := range edge.Publish {
		require.False(t, strings.HasPrefix(entry, "_INBOX"), "Edge publishes to the reply inboxes %q", entry)
	}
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

// The auth service's guard passes the edge's grant: it opens neither direction and names no system
// subject. The same check on a copy with no subscribe list finds that direction open.
func TestTheEdgeGrantOpensNoDirection(t *testing.T) {
	grant := edge(t, "m", "PRIV")
	direction, open := natsgrant.OpenDirection(grant)
	require.False(t, open, "Edge opens its %s direction", direction)
	entry, named := natsgrant.NamesSystemSubject(grant)
	require.False(t, named, "Edge names %q", entry)
	grant.Subscribe = nil
	direction, open = natsgrant.OpenDirection(grant)
	require.True(t, open)
	require.Equal(t, "subscribe", direction)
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
		require.False(t, natsgrant.SessionToken(id), "SessionToken(%q)", id)
	}
	require.True(t, natsgrant.SessionToken("ses_a"))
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
	frontier, err := natsgrant.ProofFrontier([]string{"EX"})
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{
		"SessionPattern()":    natsgrant.SessionPattern(),
		"Session(ses_a)":      session,
		"Daemon()":            natsgrant.Daemon(),
		"Measure()":           natsgrant.Measure(),
		"JSRead()":            natsgrant.JSRead(),
		"ProofFrontier(EX)":   frontier,
		"StepDown()":          natsgrant.StepDown(),
		"OSSVFind()":          natsgrant.OSSVFind(),
		"OSSVFindConsumers()": natsgrant.OSSVFindConsumers(),
		"Topology()":          natsgrant.Topology(),
		"HoldProbe()":         natsgrant.HoldProbe(),
		"Operator(released)":  natsgrant.Operator(natsgrant.OperatorPhaseReleased),
		"Operator(prepare)":   natsgrant.Operator(natsgrant.OperatorPhasePrepare),
		"Operator(held)":      natsgrant.Operator(natsgrant.OperatorPhaseHeld),
	}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		grants["Listener("+id+")"] = natsgrant.Listener(id)
		grants["WebhookListener("+id+")"] = natsgrant.WebhookListener(id)
		grants["WebhookListenerHost("+id+")"] = natsgrant.WebhookListenerHost(id)
		grants["ListenerHost("+id+")"] = natsgrant.ListenerHost(id)
		grants["Dispatch("+id+")"] = natsgrant.Dispatch(id)
		grants["Host("+id+")"] = natsgrant.Host(id)
		grants["Edge("+id+", PRIV)"] = edge(t, id, "PRIV")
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

// undeclaredStreamChanges is each publish entry of grant that admits the create or the update of
// a stream outside declared, the names of topology.Declared()'s streams: an entry that collides,
// by nats-server's own rule for two subjects one literal subject could both match
// (SubjectsCollide), with the create or the update of any stream, and is not the exact create or
// update of a stream declared names. So a wildcard over the stream token counts, and so does the
// name of a stream the table does not hold. An entry a deny entry of grant covers whole
// (bus.SubjectContains) is refused by the server and does not count.
func undeclaredStreamChanges(grant natsgrant.Permissions, declared []string) []string {
	var found []string
	for _, entry := range grant.Publish {
		if !natsserver.SubjectsCollide(entry, "$JS.API.STREAM.CREATE.*") && !natsserver.SubjectsCollide(entry, "$JS.API.STREAM.UPDATE.*") {
			continue
		}
		if slices.ContainsFunc(declared, func(stream string) bool {
			return entry == "$JS.API.STREAM.CREATE."+stream || entry == "$JS.API.STREAM.UPDATE."+stream
		}) || admits(grant.PublishDeny, entry) {
			continue
		}
		found = append(found, entry)
	}
	return found
}

// A grant that holds the create or the update of a stream outside topology.Declared() can give
// that stream a configuration whose source is ENVOY_CI_REVISIONS, and read the copies through any
// read of that stream it holds (the comment on natsgrant.Measure). This indirect read stays open
// until the production cut. This inventory names, for each row of grantTable that holds such a
// call (undeclaredStreamChanges), the cut that removes stream creates and updates from serving
// grants in production and in the grant table. The held operator keeps those calls: after the
// cut it alone makes and changes a stream, inside a writer hold that refuses every other client.
// Topology() is walked and holds none, since each
// of its stream calls names a declared stream. So a grant that gains such a call, or one that
// loses its last, fails here, naming it. It asserts no read: whether a read through such a source
// succeeds is no claim of it. The control is the reader itself: a wildcard over the JetStream API
// or over the stream token, and an undeclared stream's name, count; a declared stream's create, a
// stream's info, a consumer's create and an entry a deny covers whole do not.
func TestEachGrantThatCanSourceTheRevisionsStreamNamesTheCutThatRemovesIt(t *testing.T) {
	var declared []string
	for _, store := range topology.Declared() {
		declared = append(declared, store.Name())
	}
	require.Contains(t, declared, "ENVOY_CI_REVISIONS")
	const (
		cut  = "dispatch://INFRA-8495's cut in production; dispatch://INFRA-7052's task s-grant-cut in natsgrant"
		kept = "no cut: after it the held operator alone makes and changes a stream, inside a writer hold, and R7 excepts it"
	)
	want := map[string]string{"Operator(held)": kept}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "WebhookListener", "WebhookListenerHost", "ListenerHost", "Dispatch", "Host"} {
			want[grant+"("+id+")"] = cut
		}
	}
	grants := grantTable(t)
	_, walked := grants["Topology()"]
	require.True(t, walked, "grantTable lists no Topology(), so this walk would not read it")
	got := map[string][]string{}
	for name, grant := range grants {
		if found := undeclaredStreamChanges(grant, declared); len(found) > 0 {
			got[name] = found
		}
	}
	require.Empty(t, got["Topology()"], "Topology() creates or updates a stream outside topology.Declared()")
	for name, entries := range got {
		_, named := want[name]
		require.True(t, named, "%s creates or updates a stream outside topology.Declared() (%q), and this inventory names no cut that removes it", name, entries)
	}
	for name, removedBy := range want {
		_, holds := got[name]
		require.True(t, holds, "the inventory names %s (%s), which creates or updates no stream outside topology.Declared(): drop its row", name, removedBy)
	}
	t.Run("control: the reader", func(t *testing.T) {
		require.Equal(t,
			[]string{"$JS.API.>", "$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS"},
			undeclaredStreamChanges(natsgrant.Permissions{Publish: []string{
				"$JS.API.>",
				"$JS.API.STREAM.UPDATE.*",
				"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
				"$JS.API.STREAM.UPDATE.ENVOY_CI_REVISIONS",
				"$JS.API.STREAM.INFO.*",
				"$JS.API.CONSUMER.CREATE.>",
			}}, declared))
		require.Empty(t, undeclaredStreamChanges(natsgrant.Permissions{
			Publish:     []string{"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"},
			PublishDeny: []string{"$JS.API.STREAM.>"},
		}, declared))
	})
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

// grantOf is grant as a user of a test server holds it (testnats.StartGranted).
func grantOf(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// grantedConnection connects to uri as the nkey user whose seed is seed, with options, and
// returns the connection with the asynchronous errors the server sends it, a refused publish's
// among them. It connects through testnats.AwaitConnectSeed, which makes the connect again when a
// try times out, until the test binary's deadline less testwait's margin, so a handshake a loaded
// machine answers late costs the row time and not its connection; a refusal of the connect fails
// the row, which needs the connection. The test's end closes the connection.
func grantedConnection(t *testing.T, uri, seed string, options ...natsgo.Option) (*natsgo.Conn, <-chan error) {
	t.Helper()
	errs := make(chan error, 16)
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append(options, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		select {
		case errs <- err:
		default:
		}
	}))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn, errs
}

// answered runs call, a request of a granted client, on a goroutine of its own and returns what
// call returns. A refused publish gets no answer, so a call the grant refuses would wait out its
// own bound: the server's permissions violation reaching errs first fails the test at once, naming
// what and the refusal. call calls no method of t.
func answered(t *testing.T, errs <-chan error, what string, call func() error) error {
	t.Helper()
	expired := testwait.Context(t)
	returned := make(chan error, 1)
	go func() { returned <- call() }()
	for {
		select {
		case err := <-returned:
			return err
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				t.Fatalf("the server refused %s: %v", what, err)
			}
		case <-expired.Done():
			t.Fatalf("gave up waiting for an answer to %s", what)
		}
	}
}

// requireRefused runs request on a goroutine of its own with a context it cancels once done, and
// requires the server's permissions violation naming the publish to subject among errs, passing
// over every other error. A request the server answers, whatever the answer, was not refused, and
// fails the test at once, naming subject and the answer. request calls no method of t.
func requireRefused(t *testing.T, errs <-chan error, subject string, request func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- request(ctx) }()
	refusal := fmt.Sprintf("Publish to %q", subject)
	for {
		select {
		case err := <-errs:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), refusal) {
				cancel()
				testwait.Receive(t, "the refused request on "+subject+" to return once its context was cancelled", returned)
				return
			}
		case err := <-returned:
			t.Fatalf("the server answered the publish to %s (%v), where its permissions violation was wanted", subject, err)
		case <-ctx.Done():
			t.Fatalf("gave up waiting for the server's permissions violation naming the publish to %s", subject)
		}
	}
}

// Dispatch's grant binds, pulls and acknowledges its durable on intake's CI evidence revisions
// stream as the reader of internal/dispatch/delivery does (CIRevisions: nats.go's PullSubscribe
// with Bind, then Fetch and Ack), on a connection whose inbox prefix is the reader's
// (natsgrant.DispatchCIRevisionsInbox), which sits under the reply root so that the root's export
// reaches its replies, and makes, changes and deletes no consumer of the stream and reads none of
// its stored messages. On a server of its own whose admin makes the stream and the durable from
// topology.Declared(), with one replica for the fixture's single server, a client holding the
// grant binds the durable, fetches a revision the admin published and acknowledges it, after which the durable
// holds nothing pending and nothing awaiting acknowledgement; the server's refusal of any of those
// calls fails the row at once, naming it. The same client is then refused, each as the server's
// permissions violation naming the call's subject, a create of another durable on the stream, an
// update of its own durable, which nats-server takes on the create's subject, the delete of its
// durable, and a stored-message get and a direct get of the stream; after them the stream holds
// the one durable, as the admin made it. No row has a client of the grant pull with nats.go's
// default _INBOX. prefix: the grant subscribes _INBOX.> for the listener beside envoy-dispatch, so
// such a client would pull as well, and the reader's own prefix, not the grant, keeps a pull's
// answer from the other clients that subscribe _INBOX.>.
func TestDispatchsGrantBindsTheCIRevisionsDurable(t *testing.T) {
	require.True(t, natsserver.SubjectMatchesFilter(natsgrant.DispatchCIRevisionsInbox+".Fq3kZ.7", natsgrant.ReplyRoot+".>"),
		"the reply root's export %s.> does not reach a reply under the reader's prefix %s", natsgrant.ReplyRoot, natsgrant.DispatchCIRevisionsInbox)
	seed, public := testnats.User(t)
	server := testnats.LargeFileStoreLimit.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(natsgrant.Dispatch("example-dispatch"))})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stream, durable := testnats.CIRevisions(t)
	_, err = adminJS.AddStream(&stream)
	require.NoError(t, err, "make the revisions stream")
	_, err = adminJS.AddConsumer(cievidence.RevisionsStream, &durable)
	require.NoError(t, err, "make Dispatch's durable")
	client, errs := grantedConnection(t, server.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.DispatchCIRevisionsInbox))
	js, err := client.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	t.Run("it binds, pulls and acknowledges its durable", func(t *testing.T) {
		head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "4f2c6e1d9a8b7c3e5f60718293a4b5c6d7e8f901"}
		_, err := adminJS.Publish(cievidence.HeadSubject(head), []byte("revision 1"))
		require.NoError(t, err, "publish a revision")
		var sub *natsgo.Subscription
		err = answered(t, errs, "the bind of Dispatch's durable", func() (err error) {
			sub, err = js.PullSubscribe(cievidence.RevisionsSubjects, cievidence.DispatchDurable, natsgo.Bind(cievidence.RevisionsStream, cievidence.DispatchDurable))
			return err
		})
		require.NoError(t, err, "bind Dispatch's durable")
		pull := testwait.Context(t)
		var msgs []*natsgo.Msg
		err = answered(t, errs, "the pull of Dispatch's durable", func() (err error) {
			msgs, err = sub.Fetch(1, natsgo.Context(pull))
			return err
		})
		require.NoError(t, err, "pull Dispatch's durable")
		require.Len(t, msgs, 1)
		require.Equal(t, cievidence.HeadSubject(head), msgs[0].Subject)
		require.Equal(t, "revision 1", string(msgs[0].Data))
		require.NoError(t, msgs[0].Ack(), "acknowledge the revision")
		testwait.Until(t, "Dispatch's durable to hold nothing pending once its revision is acknowledged", func() (string, bool) {
			info, err := adminJS.ConsumerInfo(cievidence.RevisionsStream, cievidence.DispatchDurable)
			require.NoError(t, err, "read Dispatch's durable")
			reading := fmt.Sprintf("%d pending, %d awaiting acknowledgement", info.NumPending, info.NumAckPending)
			select {
			case err := <-errs:
				if errors.Is(err, natsgo.ErrPermissionViolation) {
					t.Fatalf("the server refused the acknowledgement, so Dispatch's durable keeps the revision pending (%s): %v", reading, err)
				}
			default:
			}
			return reading, info.NumPending == 0 && info.NumAckPending == 0
		})
	})

	jsClient, err := jetstream.New(client, testnats.RequestTimeout(t))
	require.NoError(t, err)
	for _, row := range []struct {
		name, subject string
		request       func(ctx context.Context) error
	}{
		{"a create of another durable on the stream", "$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions-2.envoy.ci.revisions.>", func(ctx context.Context) error {
			_, err := jsClient.CreateConsumer(ctx, cievidence.RevisionsStream, jetstream.ConsumerConfig{
				Durable: cievidence.DispatchDurable + "-2", FilterSubject: cievidence.RevisionsSubjects, AckPolicy: jetstream.AckExplicitPolicy,
			})
			return err
		}},
		{"an update of its own durable", "$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions.envoy.ci.revisions.>", func(ctx context.Context) error {
			_, err := jsClient.UpdateConsumer(ctx, cievidence.RevisionsStream, jetstream.ConsumerConfig{
				Durable: cievidence.DispatchDurable, FilterSubject: cievidence.RevisionsSubjects, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour,
			})
			return err
		}},
		{"the delete of its durable", "$JS.API.CONSUMER.DELETE.ENVOY_CI_REVISIONS.dispatch-ci-revisions", func(ctx context.Context) error {
			return jsClient.DeleteConsumer(ctx, cievidence.RevisionsStream, cievidence.DispatchDurable)
		}},
		{"a stored-message get of the stream", "$JS.API.STREAM.MSG.GET.ENVOY_CI_REVISIONS", func(ctx context.Context) error {
			_, err := js.GetMsg(cievidence.RevisionsStream, 1, natsgo.Context(ctx))
			return err
		}},
		{"a direct get of the stream", "$JS.API.DIRECT.GET.ENVOY_CI_REVISIONS", func(ctx context.Context) error {
			_, err := js.GetMsg(cievidence.RevisionsStream, 1, natsgo.DirectGet(), natsgo.Context(ctx))
			return err
		}},
	} {
		t.Run("it is refused "+row.name, func(t *testing.T) {
			requireRefused(t, errs, row.subject, row.request)
		})
	}

	t.Run("the stream holds its one durable as the admin made it", func(t *testing.T) {
		info, err := adminJS.ConsumerInfo(cievidence.RevisionsStream, cievidence.DispatchDurable)
		require.NoError(t, err, "read Dispatch's durable after its refused delete")
		require.Equal(t, durable.AckWait, info.Config.AckWait, "the refused update changed Dispatch's durable")
		streamInfo, err := adminJS.StreamInfo(cievidence.RevisionsStream)
		require.NoError(t, err, "read the revisions stream")
		require.Equal(t, 1, streamInfo.State.Consumers, "a refused create made a consumer of the revisions stream")
	})
}

// The read request's calls (natsgrant.ReadRequestCalls) are the calls Dispatch's one sender of
// intake's read request makes (internal/dispatch/delivery's CIHeadReads), and they are enough. On a
// server of its own whose admin makes the CI store (cievidence.BucketName) as a key-value bucket, a
// client holding those calls alone, beside a subscribe of the reader's inbox prefix it asks on
// (natsgrant.DispatchCIRevisionsInbox), opens the store as the sender does (jetstream.New, then
// KeyValue) and asks with kvask.Ask: a head's first ask puts its request; an ask while the request
// waits puts nothing; an ask once intake has answered the request and deleted it, or purged it,
// puts it anew; and a head whose repository's name begins with a dot is asked too, since
// cievidence.Segment writes each dot '=' and its key keeps AskKey's five tokens. The same client is
// refused the write of a pull request's record whose owner is ci and repository ask (four tokens,
// as internal/cistore's Key writes it), which a grant of ci.ask.> would admit. The control holds
// the calls but the direct get of a request's key: once a request was answered and deleted, its
// next ask is refused at that get, which kvask.Ask's Create makes of a key its put found written,
// before it writes over the delete marker. Dispatch's grant holds every one of the calls.
func TestTheReadRequestCallsAreTheCallsAnAskMakes(t *testing.T) {
	const directGet = "$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.ci.ask.*.*.*"
	calls := natsgrant.ReadRequestCalls()
	require.Contains(t, calls, directGet)
	require.Subset(t, natsgrant.Dispatch("example-dispatch").Publish, calls, "Dispatch's grant lacks a call of the read request")
	inbox := []string{natsgrant.DispatchCIRevisionsInbox + ".>"}
	askerSeed, askerKey := testnats.User(t)
	controlSeed, controlKey := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: askerKey, Grant: grantOf(natsgrant.Permissions{Publish: calls, Subscribe: inbox})},
		testnats.GrantedUser{Public: controlKey, Grant: grantOf(natsgrant.Permissions{
			Publish:   slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return call == directGet }),
			Subscribe: inbox,
		})},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	store, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	require.NoError(t, err, "make the CI store")

	// open opens the CI store as the sender does, on a client of seed with the reader's prefix.
	open := func(t *testing.T, seed string) (jetstream.KeyValue, <-chan error) {
		t.Helper()
		client, errs := grantedConnection(t, server.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.DispatchCIRevisionsInbox))
		js, err := jetstream.New(client, testnats.RequestTimeout(t))
		require.NoError(t, err)
		var kv jetstream.KeyValue
		err = answered(t, errs, "the open of the CI store", func() (err error) {
			kv, err = js.KeyValue(ctx, cievidence.BucketName)
			return err
		})
		require.NoError(t, err, "open the CI store")
		return kv, errs
	}
	ask := func(ctx context.Context, kv jetstream.KeyValue, head cievidence.Head) (bool, error) {
		return kvask.Ask(ctx, kv, cievidence.ReadRequest{Head: head, Reason: "the copy holds no revision of the head", AskedAt: time.Now()})
	}
	// requireAsked requires what, an ask of head on kv, to be answered and to put a request
	// where put is true, and nothing where it is false.
	requireAsked := func(t *testing.T, kv jetstream.KeyValue, errs <-chan error, head cievidence.Head, put bool, what string) {
		t.Helper()
		var asked bool
		err := answered(t, errs, what, func() (err error) {
			asked, err = ask(ctx, kv, head)
			return err
		})
		require.NoError(t, err, what)
		require.Equal(t, put, asked, "%s put a request", what)
	}

	kv, errs := open(t, askerSeed)
	head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "4f2c6e1d9a8b7c3e5f60718293a4b5c6d7e8f901"}
	requireAsked(t, kv, errs, head, true, "a head's first ask")
	requireAsked(t, kv, errs, head, false, "an ask while the head's request waits")
	require.NoError(t, store.Delete(ctx, cievidence.AskKey(head)), "answer the request")
	requireAsked(t, kv, errs, head, true, "an ask once intake deleted the answered request")
	require.NoError(t, store.Purge(ctx, cievidence.AskKey(head)), "purge the request")
	requireAsked(t, kv, errs, head, true, "an ask once intake purged the answered request")
	requireAsked(t, kv, errs, cievidence.Head{Owner: "sjawhar", Repo: ".github", SHA: head.SHA}, true,
		"the first ask of a head whose repository's name begins with a dot")
	requireRefused(t, errs, "$KV.envoy_ci_state.ci.ask.7."+head.SHA, func(ctx context.Context) error {
		_, err := kv.Put(ctx, "ci.ask.7."+head.SHA, []byte("{}"))
		return err
	})

	t.Run("control: without the direct get of a request's key", func(t *testing.T) {
		kv, errs := open(t, controlSeed)
		head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"}
		requireAsked(t, kv, errs, head, true, "a head's first ask")
		require.NoError(t, store.Delete(ctx, cievidence.AskKey(head)), "answer the request")
		requireRefused(t, errs, "$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state."+cievidence.AskKey(head), func(ctx context.Context) error {
			_, err := ask(ctx, kv, head)
			return err
		})
	})
}

// The calls of a commit status's write (natsgrant.RecordStatusCalls) are the calls the CI store's
// writer makes for one (cistore.OpenWriter, then Writer.RecordStatus), the one write Dispatch's
// commit status recovery pass makes, and they are enough. On a server of its own whose admin makes
// the CI store (cievidence.BucketName) as a key-value bucket, a client holding those calls alone,
// beside a subscribe of nats.go's default inbox prefix, binds the writer and records a head's first
// status, which creates its record after a direct get that finds no key; a status of a second
// context, which reads the record back with that get and writes it at its revision; and the first
// status again, which changes nothing. The record then holds both contexts. The control holds the
// calls but the direct get of a record's key: its first write is refused at that get, which the
// writer makes before it writes. Dispatch's grant holds every one of the calls.
func TestTheRecordStatusCallsAreTheCallsAStatusWriteMakes(t *testing.T) {
	const directGet = "$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.*.*.*.*"
	calls := natsgrant.RecordStatusCalls()
	require.Equal(t, []string{"$JS.API.STREAM.INFO.KV_envoy_ci_state", "$KV.envoy_ci_state.*.*.*.*", directGet}, calls)
	require.Subset(t, natsgrant.Dispatch("example-dispatch").Publish, calls, "Dispatch's grant lacks a call of the commit status's write")
	inbox := []string{"_INBOX.>"}
	writerSeed, writerKey := testnats.User(t)
	controlSeed, controlKey := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: writerKey, Grant: grantOf(natsgrant.Permissions{Publish: calls, Subscribe: inbox})},
		testnats.GrantedUser{Public: controlKey, Grant: grantOf(natsgrant.Permissions{
			Publish:   slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return call == directGet }),
			Subscribe: inbox,
		})},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
	require.NoError(t, err)
	ctx := testnats.Context(t)
	store, err := adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: cievidence.BucketName, History: 1, Storage: jetstream.FileStorage})
	require.NoError(t, err, "make the CI store")
	status := func(head cievidence.Head, name string) contracts.StatusObservation {
		return contracts.StatusObservation{Owner: head.Owner, Repo: head.Repo, Number: "7", SHA: head.SHA,
			Context: name, State: "success", CreatedAt: "2026-12-15T09:00:00Z"}
	}

	// open binds the CI store's writer as the status pass does, on a client of seed.
	open := func(t *testing.T, seed string) (*cistore.Writer, <-chan error) {
		t.Helper()
		client, errs := grantedConnection(t, server.URL(), seed)
		var writer *cistore.Writer
		err := answered(t, errs, "the bind of the CI store's writer", func() error {
			legacy, err := client.JetStream()
			if err != nil {
				return err
			}
			writer, err = cistore.OpenWriter(client, legacy, logging.New("natsgrant-test"), nil)
			return err
		})
		require.NoError(t, err, "bind the CI store's writer")
		return writer, errs
	}
	// requireRecorded requires what, the write of observation, to be answered, and to change the
	// head's record where changed is true and nothing where it is false.
	requireRecorded := func(t *testing.T, writer *cistore.Writer, errs <-chan error, observation contracts.StatusObservation, changed bool, what string) {
		t.Helper()
		var got bool
		err := answered(t, errs, what, func() (err error) {
			got, err = writer.RecordStatus(ctx, observation)
			return err
		})
		require.NoError(t, err, what)
		require.Equal(t, changed, got, "%s changed the head's record", what)
	}

	writer, errs := open(t, writerSeed)
	head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "4f2c6e1d9a8b7c3e5f60718293a4b5c6d7e8f901"}
	requireRecorded(t, writer, errs, status(head, "ci/build"), true, "a head's first status")
	requireRecorded(t, writer, errs, status(head, "ci/lint"), true, "a status of a second context")
	requireRecorded(t, writer, errs, status(head, "ci/build"), false, "the first status again")
	entry, err := store.Get(ctx, cistore.Key(head.Owner, head.Repo, "7", head.SHA))
	require.NoError(t, err, "read the head's record")
	var record cistore.State
	require.NoError(t, json.Unmarshal(entry.Value(), &record), "decode the head's record")
	require.ElementsMatch(t, []string{"ci/build", "ci/lint"}, slices.Collect(maps.Keys(record.Statuses)), "the contexts of the head's record")

	t.Run("control: without the direct get of a record's key", func(t *testing.T) {
		writer, errs := open(t, controlSeed)
		other := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567"}
		key := cistore.Key(other.Owner, other.Repo, "7", other.SHA)
		requireRefused(t, errs, "$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state."+key, func(ctx context.Context) error {
			_, err := writer.RecordStatus(ctx, status(other, "ci/build"))
			return err
		})
	})
}

// bucketSubjects are the subjects a call on bucket can send, as patterns: each key of it
// ($KV.<bucket>.>); each JetStream API request on its stream KV_<bucket> - a stream verb of one
// token (STREAM.INFO, STREAM.UPDATE) or two (STREAM.MSG.GET), the direct get, a consumer verb of
// one token (CONSUMER.CREATE, CONSUMER.INFO) or one of the three of two tokens
// (CONSUMER.DURABLE.CREATE, CONSUMER.MSG.NEXT, CONSUMER.LEADER.STEPDOWN), with or without tokens
// after the stream; and the stream's flow-control replies, acknowledgements and snapshot
// subjects. The consumer verbs of two tokens are named rather than matched by a wildcard:
// $JS.API.CONSUMER.*.*.KV_<bucket>.> would also reach a consumer named KV_<bucket> of another
// stream, which every grant of that stream's consumer creates (CONSUMER.CREATE.<stream>.>) admits.
func bucketSubjects(bucket string) []string {
	stream := "KV_" + bucket
	return []string{
		"$KV." + bucket + ".>",
		"$JS.API.STREAM.*." + stream, "$JS.API.STREAM.*." + stream + ".>",
		"$JS.API.STREAM.*.*." + stream,
		"$JS.API.DIRECT.GET." + stream, "$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.CONSUMER.*." + stream, "$JS.API.CONSUMER.*." + stream + ".>",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".>",
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + stream + ".>",
		"$JS.FC." + stream + ".>",
		"$JS.ACK." + stream + ".>",
		"$JS.SNAPSHOT.ACK." + stream + ".>",
		"$JS.SNAPSHOT.RESTORE." + stream + ".>",
	}
}

// reaching is each publish entry of grant that collides with a subject of subjects, by
// nats-server's own rule for two subjects one literal subject could both match (SubjectsCollide),
// in the grant's order. An entry and a subject may both hold wildcards, so neither need hold the
// other: $JS.API.> reaches $JS.API.STREAM.*.KV_b, and so does $JS.API.STREAM.INFO.*.
func reaching(grant natsgrant.Permissions, subjects []string) []string {
	var found []string
	for _, entry := range grant.Publish {
		if slices.ContainsFunc(subjects, func(subject string) bool { return natsserver.SubjectsCollide(entry, subject) }) {
			found = append(found, entry)
		}
	}
	return found
}

// Dispatch's grant names of the webhook redelivery bucket its KV calls (natsgrant.KVWrite), which
// its redelivery sweep makes, and of the CI store (cievidence.BucketName) only the read request's
// calls and the calls of its commit status write (cistore.Writer.RecordStatus): the entries that
// collide with a subject of the redelivery bucket (bucketSubjects) are exactly its KVWrite, in
// order, and those that collide with a subject of the CI store are exactly the store's stream
// info, the put and direct get of a read request's key, and the put and direct get of a pull
// request's record. A record's key has four tokens (internal/cistore's Key), so those two reach no
// verify request and no listener read request, whose keys have five. The controls: each bucket's
// KV calls (natsgrant.KVWrite) reach it, entry for entry, and those of a bucket whose name begins
// with its name reach nothing of it; and each subject a client sends on the bucket, its key put,
// stream and consumer calls among them, matches a pattern of bucketSubjects, while that subject of
// the other bucket matches none. On a server of its own whose admin makes both buckets, a client
// holding the grant, with the inbox prefix of the sender of the read request
// (natsgrant.DispatchCIRevisionsInbox), opens the CI store and asks a head's read (kvask.Ask),
// records two commit statuses of the head through the CI store's writer (cistore.OpenWriter),
// opens the redelivery bucket and puts its cursor, and is then refused, each as the server's
// permissions violation naming the call's subject, a verify answer and the answer of a listener's
// read request in the CI store, a check run's write in the CI evidence store and a consumer create
// on the CI store. After them the CI store holds the one request and the head's one record, and
// the redelivery bucket the cursor. A record's put carries whatever record its writer sends, a
// check run's among them: no grant tells one record from another by its subject, so what the
// status pass writes is its code's to keep to statuses.
func TestDispatchsGrantPutsOnlyReadRequestsAndRecordsInTheCIBucketAndWritesTheRedeliveryBucket(t *testing.T) {
	const redelivery = "envoy_webhook_redelivery"
	grant := natsgrant.Dispatch("example-dispatch")
	require.NotEmpty(t, grant.Publish, "Dispatch's grant publishes nothing, so no entry can reach a bucket")
	head := cievidence.Head{Owner: "cybermonklabs", Repo: "legion", SHA: "4f2c6e1d9a8b7c3e5f60718293a4b5c6d7e8f901"}
	record := "cybermonklabs.legion.pr7." + head.SHA

	t.Run("of the redelivery bucket it names the bucket's KV calls alone", func(t *testing.T) {
		require.Equal(t, natsgrant.KVWrite(redelivery), reaching(grant, bucketSubjects(redelivery)))
	})
	t.Run("of the CI store it names the read request's calls and the status write's alone", func(t *testing.T) {
		require.ElementsMatch(t, []string{
			"$JS.API.STREAM.INFO.KV_envoy_ci_state",
			"$KV.envoy_ci_state.ci.ask.*.*.*",
			"$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.ci.ask.*.*.*",
			"$KV.envoy_ci_state.*.*.*.*",
			"$JS.API.DIRECT.GET.KV_envoy_ci_state.$KV.envoy_ci_state.*.*.*.*",
		}, reaching(grant, bucketSubjects(cievidence.BucketName)))
	})
	t.Run("a record's put reaches no verify request and no listener read request", func(t *testing.T) {
		require.True(t, admits(grant.Publish, "$KV.envoy_ci_state."+record), "Dispatch's grant refuses the put of %s, a pull request's record", record)
		for _, key := range []string{"verify." + record, "read." + record} {
			require.False(t, admits(grant.Publish, "$KV.envoy_ci_state."+key), "Dispatch's grant admits the put of %s", key)
		}
	})
	t.Run("control: the patterns reach each bucket's calls and no other bucket's", func(t *testing.T) {
		for _, bucket := range []string{redelivery, cievidence.BucketName} {
			own := natsgrant.Permissions{Publish: natsgrant.KVWrite(bucket)}
			require.Equal(t, own.Publish, reaching(own, bucketSubjects(bucket)), "%s's KV calls", bucket)
			require.Empty(t, reaching(natsgrant.Permissions{Publish: natsgrant.KVWrite(bucket + "_2")}, bucketSubjects(bucket)),
				"the KV calls of %s_2 reach %s", bucket, bucket)
			reached := func(subject string) bool {
				return slices.ContainsFunc(bucketSubjects(bucket), func(pattern string) bool { return natsserver.SubjectMatchesFilter(subject, pattern) })
			}
			for _, call := range []string{
				"$KV.%s.cursor",
				"$JS.API.STREAM.INFO.KV_%s",
				"$JS.API.STREAM.CREATE.KV_%s",
				"$JS.API.STREAM.UPDATE.KV_%s",
				"$JS.API.STREAM.DELETE.KV_%s",
				"$JS.API.STREAM.PURGE.KV_%s",
				"$JS.API.STREAM.MSG.GET.KV_%s",
				"$JS.API.DIRECT.GET.KV_%s",
				"$JS.API.DIRECT.GET.KV_%s.$KV.%[1]s.cursor",
				"$JS.API.CONSUMER.CREATE.KV_%s.watch",
				"$JS.API.CONSUMER.DURABLE.CREATE.KV_%s.watch",
				"$JS.API.CONSUMER.INFO.KV_%s.watch",
				"$JS.API.CONSUMER.DELETE.KV_%s.watch",
				"$JS.API.CONSUMER.MSG.NEXT.KV_%s.watch",
				"$JS.FC.KV_%s.Fq3kZ.7",
				"$JS.ACK.KV_%s.watch.1.1.1.1735689600000000000.0",
			} {
				require.True(t, reached(fmt.Sprintf(call, bucket)), "no pattern of %s reaches %s", bucket, fmt.Sprintf(call, bucket))
				require.False(t, reached(fmt.Sprintf(call, bucket+"_2")), "a pattern of %s reaches %s", bucket, fmt.Sprintf(call, bucket+"_2"))
			}
		}
	})

	t.Run("on a server it asks a read, records statuses, writes the redelivery bucket and is refused every other write", func(t *testing.T) {
		seed, public := testnats.User(t)
		server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grantOf(grant)})
		admin := testnats.Connect(t, server.AdminURL)
		t.Cleanup(admin.Close)
		adminJS, err := jetstream.New(admin, testnats.RequestTimeout(t))
		require.NoError(t, err)
		ctx := testnats.Context(t)
		stores := map[string]jetstream.KeyValue{}
		for _, bucket := range []string{cievidence.BucketName, redelivery} {
			stores[bucket], err = adminJS.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, History: 1, Storage: jetstream.FileStorage})
			require.NoError(t, err, "make %s", bucket)
		}
		client, errs := grantedConnection(t, server.URL(), seed, natsgo.CustomInboxPrefix(natsgrant.DispatchCIRevisionsInbox))
		js, err := jetstream.New(client, testnats.RequestTimeout(t))
		require.NoError(t, err)
		var kv jetstream.KeyValue
		err = answered(t, errs, "the open of the CI store", func() (err error) {
			kv, err = js.KeyValue(ctx, cievidence.BucketName)
			return err
		})
		require.NoError(t, err, "open the CI store")
		var asked bool
		err = answered(t, errs, "a head's ask", func() (err error) {
			asked, err = kvask.Ask(ctx, kv, cievidence.ReadRequest{Head: head, Reason: "the copy holds no revision of the head", AskedAt: time.Now()})
			return err
		})
		require.NoError(t, err, "ask a head's read")
		require.True(t, asked, "a head's first ask put no request")
		require.Equal(t, record, cistore.Key(head.Owner, head.Repo, "7", head.SHA), "the record's key is not the one internal/cistore's Key writes")
		// The first status creates the head's record, after a direct get that finds no key; the
		// second reads the record back with that get and writes it at its revision.
		for _, name := range []string{"ci/build", "ci/lint"} {
			var recorded bool
			err = answered(t, errs, "the write of the commit status "+name, func() error {
				legacy, err := client.JetStream()
				if err != nil {
					return err
				}
				writer, err := cistore.OpenWriter(client, legacy, logging.New("natsgrant-test"), nil)
				if err != nil {
					return err
				}
				recorded, err = writer.RecordStatus(ctx, contracts.StatusObservation{
					Owner: head.Owner, Repo: head.Repo, Number: "7", SHA: head.SHA,
					Context: name, State: "success", CreatedAt: "2026-12-15T09:00:00Z",
				})
				return err
			})
			require.NoError(t, err, "record the commit status %s", name)
			require.True(t, recorded, "the commit status %s changed no record", name)
		}
		var cursor jetstream.KeyValue
		err = answered(t, errs, "the open of the redelivery bucket", func() (err error) {
			cursor, err = js.KeyValue(ctx, redelivery)
			return err
		})
		require.NoError(t, err, "open the redelivery bucket")
		err = answered(t, errs, "a put in the redelivery bucket", func() error {
			_, err := cursor.Put(ctx, "cursor", []byte("{}"))
			return err
		})
		require.NoError(t, err, "put the redelivery bucket's cursor")

		for _, row := range []struct {
			name, subject string
			request       func(ctx context.Context) error
		}{
			{"a verify answer in the CI store", "$KV.envoy_ci_state.verify." + record, func(ctx context.Context) error {
				return kv.Delete(ctx, "verify."+record)
			}},
			{"the answer of a listener's read request in the CI store", "$KV.envoy_ci_state.read." + record, func(ctx context.Context) error {
				return kv.Delete(ctx, "read."+record)
			}},
			{"a check run's write in the CI evidence store", "$KV.envoy_ci_evidence.cybermonklabs.legion." + head.SHA, func(ctx context.Context) error {
				_, err := js.Publish(ctx, "$KV.envoy_ci_evidence.cybermonklabs.legion."+head.SHA, []byte(`{"check_runs":[]}`))
				return err
			}},
			{"a consumer create on the CI store", "$JS.API.CONSUMER.CREATE.KV_envoy_ci_state.dispatch-ci-watch.$KV.envoy_ci_state.>", func(ctx context.Context) error {
				_, err := js.CreateConsumer(ctx, "KV_"+cievidence.BucketName, jetstream.ConsumerConfig{
					Durable: "dispatch-ci-watch", FilterSubject: "$KV." + cievidence.BucketName + ".>", AckPolicy: jetstream.AckExplicitPolicy,
				})
				return err
			}},
		} {
			t.Run("it is refused "+row.name, func(t *testing.T) {
				requireRefused(t, errs, row.subject, row.request)
			})
		}

		t.Run("the CI store holds the one request and the head's record, and the redelivery bucket the cursor", func(t *testing.T) {
			keys, err := stores[cievidence.BucketName].Keys(ctx)
			require.NoError(t, err, "list the CI store's keys")
			require.ElementsMatch(t, []string{cievidence.AskKey(head), record}, keys)
			keys, err = stores[redelivery].Keys(ctx)
			require.NoError(t, err, "list the redelivery bucket's keys")
			require.Equal(t, []string{"cursor"}, keys)
		})
	})
}

// Only the sets whose processes write buckets through bus.KeyValue or publish through
// bus.Client.sendStored (every set built on listenerGrant: Listener, ListenerHost,
// WebhookListener, WebhookListenerHost, Edge, Dispatch, and Host), plus the read and operator sets
// that already list streams (Measure, JSRead, Operator(held)), publish $JS.API.STREAM.NAMES. No
// session-only, daemon, step-down, OSS Verify, probe, or non-held operator set holds it.
func TestOnlyWritePathAndReadGrantsHoldStreamNames(t *testing.T) {
	for name, grant := range grantTable(t) {
		fn, _, _ := strings.Cut(name, "(")
		want := fn == "Listener" || fn == "ListenerHost" || fn == "WebhookListener" ||
			fn == "WebhookListenerHost" || fn == "Edge" || fn == "Dispatch" || fn == "Host" ||
			fn == "Measure" || fn == "JSRead" || name == "Operator(held)"
		require.Equal(t, want, admits(grant.Publish, streamNames), "%s publish reach of %s", name, streamNames)
	}
}
