package natsgrant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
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
// puts them, just before the interest bucket's purge, and with the merge-state bucket's KV calls
// where bus.ListenerBuckets puts that bucket, between the CI state and spent-proof buckets. The
// fixture was written before those buckets joined the grant, and is never regenerated.
func withStateBuckets(t *testing.T, want set, machineID string) set {
	t.Helper()
	dpop := slices.Index(want.Publish, "$JS.API.STREAM.INFO.KV_envoy_dpop_proofs")
	require.NotEqual(t, -1, dpop, "the fixture's publish list holds no spent-proof bucket")
	publish := slices.Insert(slices.Clone(want.Publish), dpop,
		"$JS.API.STREAM.INFO.KV_envoy_merge_state",
		"$JS.API.STREAM.CREATE.KV_envoy_merge_state",
		"$JS.API.STREAM.UPDATE.KV_envoy_merge_state",
		"$JS.API.DIRECT.GET.KV_envoy_merge_state.>",
		"$JS.API.STREAM.MSG.GET.KV_envoy_merge_state",
		"$KV.envoy_merge_state.>",
		"$JS.API.CONSUMER.CREATE.KV_envoy_merge_state.>",
		"$JS.API.CONSUMER.DELETE.KV_envoy_merge_state.>",
		"$JS.FC.KV_envoy_merge_state.>",
	)
	at := slices.Index(publish, interestPurge)
	require.NotEqual(t, -1, at, "the fixture's publish list holds no %s", interestPurge)
	want.Publish = slices.Concat(publish[:at], natsgrant.ListenerState(machineID), natsgrant.LastSeen(), publish[at:])
	return want
}

// mergeStatePurge is the listener's retirement of a merge-state record's earlier generations, which
// Listener puts just before the session consumers' calls and no other set holds.
const mergeStatePurge = "$JS.API.STREAM.PURGE.KV_envoy_merge_state"

// withMergeStatePurge is a listener set of the fixture with mergeStatePurge before its first
// session-consumer call.
func withMergeStatePurge(t *testing.T, listener set) set {
	t.Helper()
	at := slices.Index(listener.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*")
	require.NotEqual(t, -1, at, "the fixture's listener set holds no session-consumer calls")
	listener.Publish = slices.Insert(slices.Clone(listener.Publish), at, mergeStatePurge)
	return listener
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The fixture pins the order rendered into each hub's authorization, since a change to that text
// can replace a VM hub. Each intentional difference must be explicit in the expected set.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Every set this package builds is, element for element and in order, the set infra/core built at
// the merge base, so moving them here rewrites no hub's rendered authorization; the changes since
// are the listener state and last-seen buckets' subjects (withStateBuckets), JetStream's stream
// names and the known-session bucket's purge (sinceMergeBase), each added to every set built on
// listenerGrant, the two grants Dispatch gained (withLegionStateDurable, withRoomSubjects), added
// to the Dispatch set alone, and the selection bucket. The listener's two sets end their publish
// list with the selection bucket's reads and writes (withSelectionBucket), which the fresh consumer
// naming mode needs, while Host, Dispatch, the session's set and the daemon's gain none of them.
// Every row compares the full list.
=======
// streamWritesCut are the stream creates and updates the merge-base fixture's sets hold and no set
// built on listenerGrant holds since the cut: the notification stream's, each bucket's of
// bus.ListenerBuckets (KVWrite), and each of buckets' besides, the webhook redelivery bucket's in
// Dispatch's set. The fixture is never regenerated, so these are its removals.
func streamWritesCut(buckets ...string) []string {
	cut := []string{"$JS.API.STREAM.CREATE." + bus.Stream, "$JS.API.STREAM.UPDATE." + bus.Stream}
	for _, bucket := range slices.Concat(bus.ListenerBuckets(), buckets) {
		cut = append(cut, "$JS.API.STREAM.CREATE.KV_"+bucket, "$JS.API.STREAM.UPDATE.KV_"+bucket)
	}
	return cut
}

// withoutTheCut is s, a set of the fixture, without the entries of cut, each of which it must hold,
// so a fixture set the cut does not reach fails here rather than compare unchanged.
func withoutTheCut(t *testing.T, s set, name string, cut []string) set {
	t.Helper()
	for _, entry := range cut {
		require.Contains(t, s.Publish, entry, "the fixture's %s holds no %s for the cut to remove", name, entry)
	}
	s.Publish = slices.DeleteFunc(slices.Clone(s.Publish), func(entry string) bool { return slices.Contains(cut, entry) })
	return s
}

// Every set this package builds is, element for element and in order, the set infra/core built at
// the merge base, so moving them here rewrites no hub's rendered authorization; the changes since
// are the listener state and last-seen buckets' subjects (withStateBuckets), JetStream's stream
// names and the known-session bucket's purge (sinceMergeBase), each added to every set built on
// listenerGrant, the two grants Dispatch gained (withLegionStateDurable, withRoomSubjects), added
// to the Dispatch set alone, and the selection bucket. The listener's two sets end their publish
// list with the selection bucket's reads and writes (withSelectionBucket), which the fresh consumer
// naming mode needs, while Host, Dispatch, the session's set and the daemon's gain none of them;
// and the cut, which takes every stream create and update out of every set built on listenerGrant
// (withoutTheCut, streamWritesCut).
// Every row compares the full list.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestEachGrantMatchesTheSetItReplaces(t *testing.T) {
	var base mergeBase
	readJSON(t, "testdata/merge-base-grants.json", &base)
	require.Equal(t, []string{"example-host-a", "example-dispatch", "example-hub"}, base.MachineIDs)
	for _, id := range base.MachineIDs {
		for name, pair := range map[string]struct {
			want set
			got  natsgrant.Permissions
			cut  []string
		}{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			"Listener":     {withHandOver(t, withSelectionBucket(withMergeStatePurge(t, withStateBuckets(t, base.Listener[id], id)))), natsgrant.Listener(id)},
			"ListenerHost": {withHandOver(t, withSelectionBucket(withMergeStatePurge(t, withStateBuckets(t, base.ListenerHost[id], id)))), natsgrant.ListenerHost(id)},
			"Dispatch":     {withRoomSubjects(withUnfilteredDeliveryCreate(t, withLegionStateDurable(t, withStateBuckets(t, base.Dispatch[id], id)))), natsgrant.Dispatch(id)},
			"Host":         {withoutStreamConfiguration(t, withStateBuckets(t, base.Host[id], id)), natsgrant.Host(id)},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			"Listener":     {withSelectionBucket(withStateBuckets(t, base.Listener[id], id)), natsgrant.Listener(id)},
			"ListenerHost": {withSelectionBucket(withStateBuckets(t, base.ListenerHost[id], id)), natsgrant.ListenerHost(id)},
			"Dispatch":     {withRoomSubjects(withLegionStateDurable(t, withStateBuckets(t, base.Dispatch[id], id))), natsgrant.Dispatch(id)},
			"Host":         {withStateBuckets(t, base.Host[id], id), natsgrant.Host(id)},
=======
			"Listener":     {withSelectionBucket(withStateBuckets(t, base.Listener[id], id)), natsgrant.Listener(id), streamWritesCut()},
			"ListenerHost": {withSelectionBucket(withStateBuckets(t, base.ListenerHost[id], id)), natsgrant.ListenerHost(id), streamWritesCut()},
			"Dispatch":     {withRoomSubjects(withLegionStateDurable(t, withStateBuckets(t, base.Dispatch[id], id))), natsgrant.Dispatch(id), streamWritesCut(bus.WebhookRedeliveryBucket)},
			"Host":         {withStateBuckets(t, base.Host[id], id), natsgrant.Host(id), streamWritesCut()},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		} {
			name := name + "(" + strconv.Quote(id) + ")"
			requireSet(t, withoutTheCut(t, sinceMergeBase(t, pair.want, name), name, pair.cut), pair.got, name)
		}
	}
	requireSet(t, base.SessionPattern, natsgrant.SessionPattern(), "SessionPattern()")
	requireSet(t, base.Daemon, natsgrant.Daemon(), "Daemon()")
	require.NotEmpty(t, base.DispatchDurables)
	require.Equal(t, append(slices.Clone(base.DispatchDurables), "legion-state-events"), natsgrant.DispatchDurables())
}

// Only a listener retires merge-state records, so only the listener sets hold the purge of that
// bucket's stream: not Host or Dispatch, whose users write the bucket too, and not Edge, which
// mounts no GitHub webhook route.
func TestOnlyTheListenerSetsPurgeTheMergeStateBucket(t *testing.T) {
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("m"),
		"ListenerHost":        natsgrant.ListenerHost("m"),
		"WebhookListener":     natsgrant.WebhookListener("m"),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("m"),
	} {
		require.Contains(t, grant.Publish, mergeStatePurge, "%s", name)
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"Host":     natsgrant.Host("m"),
		"Dispatch": natsgrant.Dispatch("m"),
		"Edge":     edge(t, "m", "PRIV"),
	} {
		require.NotContains(t, grant.Publish, mergeStatePurge, "%s", name)
		require.Contains(t, grant.Publish, "$KV.envoy_merge_state.>", "%s writes the merge-state bucket", name)
	}
}

// withoutStreamConfiguration is host, a Host set of the merge-base fixture with the state buckets'
// subjects, less every stream's create and update ($JS.API.STREAM.CREATE.<stream> and
// $JS.API.STREAM.UPDATE.<stream>), which Host no longer holds: the listener grant's of the
// notification stream and of each bucket. It must hold some, so a set the removal does not reach
// fails here rather than compare unchanged.
func withoutStreamConfiguration(t *testing.T, host set) set {
	t.Helper()
	publish := slices.DeleteFunc(slices.Clone(host.Publish), func(entry string) bool {
		return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.")
	})
	require.Less(t, len(publish), len(host.Publish), "the fixture's Host set holds no stream's create or update to take off")
	return set{Publish: publish, Subscribe: host.Subscribe}
}

// withLegionStateDurable is dispatch, a Dispatch set of the merge-base fixture, with the grant
// Dispatch gained after the merge base: the Legion state intake's durable legion-state-events,
// which DispatchDurables names after the two the fixture holds, so its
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

// withUnfilteredDeliveryCreate is dispatch, a Dispatch set of the merge-base fixture, with the
// create of the delivery intake's durable that names no filter right after the one that does: the
// durable has several filter subjects, and the create of such a consumer names none in its subject.
func withUnfilteredDeliveryCreate(t *testing.T, dispatch set) set {
	t.Helper()
	const filtered = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events.>"
	after := slices.Index(dispatch.Publish, filtered)
	require.GreaterOrEqual(t, after, 0, "the fixture's Dispatch set holds no %s", filtered)
	return set{
		Publish:   slices.Insert(slices.Clone(dispatch.Publish), after+1, strings.TrimSuffix(filtered, ".>")),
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

// withHandOver is s, a listener set, with what a relay's hand-over and the fixed mode's claimed
// repair need: the consumer pause and reset right after the session consumers' pull
// (CONSUMER.MSG.NEXT), and the repair claims' four calls on their own bucket appended, as Listener
// appends them after the selection bucket's: the bucket's info and create, with no update, the
// leader read and the writes.
func withHandOver(t *testing.T, s set) set {
	t.Helper()
	pull := slices.Index(s.Publish, "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.*")
	require.NotEqual(t, -1, pull, "the fixture's listener set holds no session consumers' pull")
	publish := slices.Insert(slices.Clone(s.Publish), pull+1,
		"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.*",
	)
	s.Publish = append(publish,
		"$JS.API.STREAM.INFO.KV_envoy_consumer_repairs",
		"$JS.API.STREAM.CREATE.KV_envoy_consumer_repairs",
		"$JS.API.STREAM.MSG.GET.KV_envoy_consumer_repairs",
		"$KV.envoy_consumer_repairs.>",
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
	// Control: Topology(), the grant that makes the stores topology declares, the selection bucket
	// among them, does carry its stream's create and update.
	require.Contains(t, natsgrant.Topology().Publish, "$JS.API.STREAM.CREATE."+stream)
	require.Contains(t, natsgrant.Topology().Publish, "$JS.API.STREAM.UPDATE."+stream)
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
// fresh names. Its publish deny of the CI events stream's info is not the deployed user's either
// (Measure's comment): requireSet compares the allow lists alone, and
// TestEachGrantDeniesTheLanesItDoesNotPublish reads the deny. The static user goes when the job
// moves to the auth service, and this test with it.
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
// group, to subject, as nats-server 2.15.4 decides it (server/client.go, canSubscribeInternal,
// which checks the subscription against each list as a filter, :3474-3507, and
// loadMsgDenyFilterIfNeeded, :3525-3545): an allow entry covers it, and no deny entry overlaps it.
// A deny entry that covers the subscription refuses it, and one that only overlaps it drops the
// deliveries it names (checkDenySub, :3688-3703); this helper reads any overlap as a refusal, the
// stricter answer. An entry with a queue group admits or denies that group alone, which this
// helper does not model, so it fails the test on one rather than answer for it.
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
// pull and its acknowledgements, and a subscribe of its own inbox prefix alone, with every grant's
// deny alone (catchupDelete). So an entry added to either list or dropped from it, another
// durable's entry, _INBOX.> in its subscribe, or a consumer create in its publish fails here.
// OSSVFindDurable is ossv-find-builder.
func TestOSSVFindIsExactly(t *testing.T) {
	require.Equal(t, "ossv-find-builder", natsgrant.OSSVFindDurable)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.ACK.ENVOY_NOTIFICATIONS.ossv-find-builder.>",
		},
		Subscribe:   []string{"_INBOX_ossv_find.>"},
		PublishDeny: []string{catchupDelete},
	}, natsgrant.OSSVFind(), "OSSVFind()")
}

// The grant of the Job that makes the OSS Verify find-index runner's durable is exactly the list
// its kind's specification writes, entry for entry and in order: for the one durable,
// ossv-find-builder, the durable's create, the subject with no filter token that a create of more
// than one filter subject takes and that also updates the durable, and its info, and a subscribe
// of its own inbox prefix alone, with every grant's deny alone (catchupDelete). So an entry added
// to either list or dropped from it, another durable's entry, _INBOX.> in its subscribe, or a
// pull, an acknowledgement or a consumer delete in its publish fails here.
func TestOSSVFindConsumersIsExactly(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
		},
		Subscribe:   []string{"_INBOX_ossv_find_consumers.>"},
		PublishDeny: []string{catchupDelete},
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// the info, create and update by the exact stream name, using KV_ and OBJ_ for buckets;
// and, after each store, for each declared consumer, the durable's info and
// create by its exact name, and the create with a filter token after the name, the subject nats.go
// v1.55.0 sends the create of a consumer of one filter subject on (jsm.go, the create subject with
// the filter subject).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// the info, create and update of its stream by the stream's exact name, a bucket's stream being
// KV_<bucket>; and, after each store, for each of its declared consumers, the durable's info and
// create by its exact name, and the create with a filter token after the name, the subject nats.go
// v1.55.0 sends the create of a consumer of one filter subject on (jsm.go, the create subject with
// the filter subject).
=======
// the info, create and update of its stream by the stream's exact name, a bucket's stream being
// KV_<bucket>, and the restore of that stream with its chunks ($JS.SNAPSHOT.RESTORE.<stream>.*, the
// subject nats-server names for a restore's chunks); and, after each store, for each of its
// declared consumers, the durable's info and create by its exact name, and the create with a
// filter token after the name, the subject nats.go v1.55.0 sends the create of a consumer of one
// filter subject on (jsm.go, the create subject with the filter subject).
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func topologyPublish(t *testing.T) []string {
	t.Helper()
	publish := []string{"$JS.API.INFO"}
	for _, store := range topology.Declared() {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		var stream string
		switch {
		case store.Stream != nil && store.Bucket == nil && store.Object == nil:
			stream = store.Stream.Name
		case store.Bucket != nil && store.Stream == nil && store.Object == nil:
			stream = "KV_" + store.Bucket.Bucket
		case store.Object != nil && store.Stream == nil && store.Bucket == nil:
			stream = "OBJ_" + store.Object.Bucket
		default:
			require.FailNow(t, "a declared row must set exactly one kind", "%+v", store)
		}
		require.NotEmpty(t, stream, "a row of topology.Declared() names no stream: %+v", store)
		publish = append(publish, "$JS.API.STREAM.INFO."+stream, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
		stream := declaredStream(t, store)
		publish = append(publish,
			"$JS.API.STREAM.INFO."+stream,
			"$JS.API.STREAM.CREATE."+stream,
			"$JS.API.STREAM.UPDATE."+stream,
			"$JS.API.STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// declaredStream is the stream behind store, a row of topology.Declared(), spelled here from the
// row: a stream's name, KV_<bucket> for a bucket and OBJ_<store> for an object store. A row that
// sets other than exactly one of Stream, Bucket and ObjectStore, or names no stream, fails t.
func declaredStream(t *testing.T, store topology.Store) string {
	t.Helper()
	var stream string
	switch {
	case store.Stream != nil && store.Bucket == nil && store.ObjectStore == nil:
		stream = store.Stream.Name
	case store.Bucket != nil && store.Stream == nil && store.ObjectStore == nil:
		stream = "KV_" + store.Bucket.Bucket
	case store.ObjectStore != nil && store.Stream == nil && store.Bucket == nil:
		stream = "OBJ_" + store.ObjectStore.Bucket
	default:
		require.FailNow(t, "a row of topology.Declared() sets other than exactly one of Stream, Bucket and ObjectStore", "%+v", store)
	}
	require.NotEmpty(t, stream, "a row of topology.Declared() names no stream: %+v", store)
	return stream
}

// The topology service's grant changes only the stores topology.Declared() holds.
// Its publish list is topologyPublish's, entry for entry and in order, so a
// store or consumer of the table without each of its entries, or an entry of no store of the
// table, fails here; the walk reaches a bucket, an object store and a consumer, since the table
// holds the listener state bucket, intake's body store and the revisions stream with Dispatch's
// durable. The table holds the notification stream and the catch-up service's durable on it, so
// the grant holds the stream's info, create, update and restore by exact name, and of its
// consumers that durable's info and create alone. No publish entry collides, by nats-server's own
// rule for two subjects one literal subject could both match (SubjectsCollide), with the info,
// create, update or restore of a stream the table does not hold, with a restore's chunks for such
// a stream, with any stream's snapshot, delete or purge, with the create or info of another
// consumer of the revisions stream or of the notification stream, with a consumer's delete or
// pull, with a read of a stored message (a direct get, a stream message get), or with any
// notification subject. Its one subscribe is its own inbox prefix, TopologyInbox, under the reply
// root, and its deny is every grant's alone (catchupDelete). The control is a grant of the whole
// JetStream API, which collides with each of those JetStream calls.
func TestTheTopologyGrantChangesOnlyTheDeclaredStreams(t *testing.T) {
	grant := natsgrant.Topology()
	require.Equal(t, "_INBOX_envoy._topology", natsgrant.TopologyInbox)
	require.Equal(t, topologyPublish(t), grant.Publish, "Topology() publish")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_listener", "the walk of the table reached no bucket")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.UPDATE.OBJ_envoy_intake_bodies", "the walk of the table reached no object store")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions.>", "the walk of the table reached no consumer")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Contains(t, grant.Publish, "$JS.API.STREAM.CREATE.OBJ_envoy_intake_bodies")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-github.>")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack.>")
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	require.Contains(t, grant.Publish, "$JS.API.STREAM.RESTORE.ENVOY_NOTIFICATIONS", "the walk of the table reached no restore")
	require.Contains(t, grant.Publish, "$JS.SNAPSHOT.RESTORE.KV_envoy_sessions.*", "the walk of the table reached no restore's chunks")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.Equal(t, []string{"_INBOX_envoy._topology.>"}, grant.Subscribe, "Topology() subscribe")
	require.Equal(t, []string{catchupDelete}, grant.PublishDeny, "Topology() publish deny")
	require.Empty(t, grant.SubscribeDeny, "Topology() subscribe deny")
	var notificationConsumers []string
	for _, entry := range grant.Publish {
		if strings.HasPrefix(entry, "$JS.API.CONSUMER.") && strings.Contains(entry, ".ENVOY_NOTIFICATIONS.") {
			notificationConsumers = append(notificationConsumers, entry)
		}
	}
	require.Equal(t, []string{
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.catchup-retirements",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.catchup-retirements",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.catchup-retirements.>",
	}, notificationConsumers, "Topology()'s calls on the notification stream's consumers are other than the catch-up service's durable's info and create")
	forbidden := []string{
		"$JS.API.STREAM.INFO.KV_envoy_undeclared",
		"$JS.API.STREAM.CREATE.KV_envoy_undeclared",
		"$JS.API.STREAM.UPDATE.KV_envoy_undeclared",
		"$JS.API.STREAM.RESTORE.KV_envoy_undeclared",
		"$JS.API.STREAM.INFO.OBJ_envoy_undeclared",
		"$JS.API.STREAM.CREATE.OBJ_envoy_undeclared",
		"$JS.API.STREAM.UPDATE.OBJ_envoy_undeclared",
		"$JS.API.STREAM.RESTORE.OBJ_envoy_undeclared",
		"$JS.API.STREAM.CREATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.UPDATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.RESTORE.ENVOY_UNDECLARED",
		"$JS.SNAPSHOT.RESTORE.ENVOY_UNDECLARED.>",
		"$JS.API.STREAM.SNAPSHOT.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.other.>",
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other.>",
		"$JS.API.CONSUMER.CREATE.OBJ_envoy_intake_bodies.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>",
=======
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other.>",
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		"$JS.API.CONSUMER.DELETE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"notifications.>",
	}
	require.Empty(t, collisions(grant, forbidden), "Topology() publishes a subject past the declared stores")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// backupPublish is the publish list of the backup service's grant for the stores of
// topology.Declared(), spelled here from each row: JetStream's account info; then, for each row
// marked for backup (topology.Store.BackedUp) and no other, by its stream's exact name, the
// stream's info, its snapshot and the flow-control answers its chunks ask for.
func backupPublish(t *testing.T) []string {
	t.Helper()
	publish := []string{"$JS.API.INFO"}
	for _, store := range topology.Declared() {
		stream := declaredStream(t, store)
		if !store.BackedUp {
			continue
		}
		publish = append(publish,
			"$JS.API.STREAM.INFO."+stream,
			"$JS.API.STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
		)
	}
	return publish
}

// The backup service's grant changes no stream: its publish list is backupPublish's, entry for
// entry and in order, JetStream's account info and then the info, snapshot and snapshot
// acknowledgements of each row the table marks for backup, the notification stream and the
// session bucket among them, and nothing of a row it does not mark, such as the revisions stream
// or the listener state bucket. No publish entry collides, by nats-server's own rule for two
// subjects one literal subject could both match (SubjectsCollide), with any stream's create,
// update, delete, purge or restore, with a restore's chunks, with a stored message's delete or
// read (a stream message get, a direct get), with any consumer call or acknowledgement, with a key
// write, or with any notification subject, so it can make, change or remove no stream and read no
// message but through a snapshot. The auth service answers it whole (ForCallout removes nothing of
// it). Its one subscribe is its own inbox prefix, BackupInbox, under the reply root, which takes
// the replies nats.go puts under that prefix and no other client's, and its deny is every grant's
// alone (catchupDelete). The control is a grant of the whole JetStream API, which collides with
// each of those JetStream calls.
func TestTheBackupGrantChangesNoStream(t *testing.T) {
	grant := natsgrant.Backup()
	require.Equal(t, "_INBOX_envoy._backup", natsgrant.BackupInbox)
	require.Equal(t, backupPublish(t), grant.Publish, "Backup() publish")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.SNAPSHOT.ENVOY_NOTIFICATIONS", "the walk of the table reached no backed-up stream")
	require.Contains(t, grant.Publish, "$JS.SNAPSHOT.ACK.KV_envoy_sessions.>", "the walk of the table reached no backed-up bucket")
	for _, unmarked := range []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener"} {
		for _, entry := range grant.Publish {
			require.NotContains(t, entry, "."+unmarked, "Backup() names %s, a row the table does not mark for backup", unmarked)
		}
	}
	require.Equal(t, []string{"_INBOX_envoy._backup.>"}, grant.Subscribe, "Backup() subscribe")
	require.Equal(t, []string{catchupDelete}, grant.PublishDeny, "Backup() publish deny")
	require.Empty(t, grant.SubscribeDeny, "Backup() subscribe deny")
	require.Equal(t, grant, natsgrant.ForCallout(grant), "the auth service would answer Backup() less a stream configuration call")
	require.True(t, subscribes(t, grant, natsgrant.BackupInbox+".Fq3kZ.*"), "Backup() refuses its own inbox")
	require.False(t, subscribes(t, grant, "_INBOX.Fq3kZ.*"), "Backup() subscribes nats.go's inbox, where other clients' replies arrive")
	require.False(t, subscribes(t, grant, natsgrant.OperatorInbox+".Fq3kZ.*"), "Backup() subscribes the operator's inbox")
	forbidden := []string{
		"$JS.API.STREAM.CREATE.*",
		"$JS.API.STREAM.UPDATE.*",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.STREAM.RESTORE.*",
		"$JS.API.STREAM.MSG.DELETE.*",
		"$JS.API.STREAM.MSG.GET.*",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.CONSUMER.>",
		"$JS.API.STREAM.SNAPSHOT.ENVOY_CI_REVISIONS",
		"$JS.API.STREAM.SNAPSHOT.KV_envoy_listener",
		"$JS.SNAPSHOT.RESTORE.>",
		"$JS.ACK.>",
		"$KV.>",
		"notifications.>",
	}
	require.Empty(t, collisions(grant, forbidden), "Backup() publishes a subject that changes a stream or reads a message")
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{"intake receiver", natsgrant.IntakeReceiver(), bus.IntakeReceiverInbox, nil},
		// The consumer-age job's prefix is under the root from its start.
		{"consumer-age", natsgrant.ConsumerAge(), natsgrant.ConsumerAgeInbox, nil},
		{"consumer-drill", natsgrant.ConsumerDrill(), natsgrant.ConsumerDrillInbox, nil},
		{"capture-read", natsgrant.CaptureRead(), natsgrant.CaptureReadInbox, nil},
		// ClickHouse's reader, Redpanda Connect, takes no inbox prefix (ClickHouse's comment), so it
		// subscribes nats.go's default root, as the listener does.
		{"clickhouse", natsgrant.ClickHouse(), "", []string{"_INBOX.>"}},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
		// The backup service's prefix is under the root from its start.
		{"backup", natsgrant.Backup(), natsgrant.BackupInbox, nil},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
// the listener's, Dispatch's lane, GitHub's lane and the CI lane, and it has no subscribe deny.
func TestTheEdgeGrantIsTheGolden(t *testing.T) {
	var golden edgeGolden
	readJSON(t, "testdata/edge.golden.json", &golden)
	require.Equal(t, "m", golden.MachineID)
	require.Equal(t, []string{"PRIV"}, golden.Projects)
	grant := edge(t, golden.MachineID, golden.Projects...)
	requireSet(t, set{Publish: golden.Publish, Subscribe: golden.Subscribe}, grant, "Edge("+strconv.Quote(golden.MachineID)+", "+strings.Join(golden.Projects, ",")+")")
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>", "notifications.ci.>"}, golden.PublishDeny)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.Equal(t, []string{"notifications.dispatch.>", "notifications.github.>"}, golden.PublishDeny)
=======
	require.Equal(t, listenerDeny, golden.PublishDeny)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.Equal(t, golden.PublishDeny, grant.PublishDeny)
	require.Empty(t, grant.SubscribeDeny)
}

// Edge is Listener with the edge's changes and nothing else. In publish: in place of every
// notification topic, the finite list of the edge's own subjects - the agent subjects, each
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// project's role subjects and its Legion report subject, the relay subjects, every edge machine's
// relay receipts, the resume lane, and the exception lanes of the agent subjects and of each
// project's role subjects - and no
// create or update of the stream or of any bucket's stream, no direct get of any bucket, none of
// the calls of the listener state bucket (ListenerState) or of the last-seen bucket (LastSeen),
// and no purge of the merge-state bucket, all of which Listener holds and the edge's grant never
// does.
// In place of the write of every key of the selection bucket, it holds a
// session's record (a key of one token) and its own durable's record. In subscribe: its own
// machine's inbox prefix in place of every reply inbox, every session's relay subject and its own
// machine's relay receipts, and neither role-lane queue group. Its publish deny is Listener's. So
// a change to Listener reaches Edge, and the golden above says that it did.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// project's role subjects, the relay subjects, every edge machine's relay receipts, the resume
// lane, and the exception lanes of the agent subjects and of each project's role subjects - and no
// direct get of any bucket and none of the calls of the listener state bucket (ListenerState) or
// of the last-seen bucket (LastSeen), all of which Listener holds and the edge's grant never does;
// and in place of the write of every key of the selection bucket, a session's record (a key of one
// token) and its own durable's record. Neither holds a create, update, delete or restore of the
// stream or of any bucket's stream since the cut. In subscribe: its own machine's inbox prefix in
// place of every reply inbox, every session's relay subject and its own machine's relay receipts,
// and neither role-lane queue group. Its publish deny is Listener's. So a change to Listener
// reaches Edge, and the golden above says that it did.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestTheEdgeGrantIsTheListenersWithTheEdgesChanges(t *testing.T) {
	for _, id := range []string{"m", "example-hub"} {
		require.Equal(t, "_INBOX_envoy_edge_"+id, natsgrant.EdgeInboxPrefix(id), "EdgeInboxPrefix(%q)", id)
		require.Equal(t, "notifications.envoy.relayreply."+id, natsgrant.EdgeRelayReplyPrefix(id), "EdgeRelayReplyPrefix(%q)", id)
		for _, projects := range [][]string{{"PRIV"}, {"OTHER", "PRIV"}} {
			listener, edge := natsgrant.Listener(id), edge(t, id, projects...)
			require.Empty(t, streamWriters(listener), "Listener(%q) creates, updates, deletes or restores a stream", id)
			require.Empty(t, streamWriters(edge), "Edge(%q, %v) creates, updates, deletes or restores a stream", id, projects)
			state := slices.Concat(natsgrant.ListenerState(id), natsgrant.LastSeen())
			require.Equal(t, "notifications.>", listener.Publish[0])
			kept := slices.DeleteFunc(slices.Clone(listener.Publish[1:]), func(entry string) bool {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
				return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.") || strings.HasPrefix(entry, "$JS.API.DIRECT.GET.") || slices.Contains(state, entry) || entry == mergeStatePurge
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
				return strings.HasPrefix(entry, "$JS.API.STREAM.CREATE.") || strings.HasPrefix(entry, "$JS.API.STREAM.UPDATE.") || strings.HasPrefix(entry, "$JS.API.DIRECT.GET.") || slices.Contains(state, entry)
=======
				return strings.HasPrefix(entry, "$JS.API.DIRECT.GET.") || slices.Contains(state, entry)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			})
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			require.Len(t, kept, len(listener.Publish)-1-2*(1+len(bus.ListenerBuckets()))-len(bus.ListenerBuckets())-len(state)-2, "Listener(%q) holds every notification topic, the create and update of the stream and of each bucket's stream, each bucket's direct get, the listener state and last-seen buckets' calls, the merge-state purge and the repairs bucket's create", id)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			require.Len(t, kept, len(listener.Publish)-1-2*(1+len(bus.ListenerBuckets()))-len(bus.ListenerBuckets())-len(state), "Listener(%q) holds every notification topic, the create and update of the stream and of each bucket's stream, each bucket's direct get, and the listener state and last-seen buckets' calls", id)
=======
			require.Len(t, kept, len(listener.Publish)-1-len(bus.ListenerBuckets())-len(state), "Listener(%q) holds every notification topic, each bucket's direct get, and the listener state and last-seen buckets' calls", id)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			selection := slices.Index(kept, "$KV.envoy_session_consumers.>")
			require.NotEqual(t, -1, selection, "Listener(%q) writes every key of the selection bucket", id)
			kept = slices.Replace(kept, selection, selection+1, "$KV.envoy_session_consumers.*", "$KV.envoy_session_consumers.durable.listener-"+id)
			own := []string{"notifications.agent.>"}
			for _, project := range projects {
				own = append(own, "notifications.role."+project+".>")
			}
			for _, project := range projects {
				own = append(own, "notifications.legion."+project+".reports")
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

// For the edge: Edge takes a dotted machine id, such as a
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
// find one. Neither publishes a create or an update of the stream or of any bucket's stream.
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
		"$JS.API.DIRECT.GET.KV_envoy_interests.$KV.envoy_interests.k",
		"$JS.API.DIRECT.GET.KV_envoy_dpop_proofs.$KV.envoy_dpop_proofs.k",
		"$JS.API.STREAM.INFO.KV_envoy_listener",
		"$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.listener-m",
		"$KV.envoy_listener.lease.listener-m",
		"$JS.API.STREAM.INFO.KV_envoy_last_seen",
		"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.ses_a",
		"$KV.envoy_last_seen.seen.ses_a",
	} {
		require.False(t, admits(edge.Publish, subject), "Edge publishes %s", subject)
		require.True(t, admits(listener.Publish, subject), "Listener does not publish %s, so the matcher finds nothing", subject)
	}
	for _, subject := range []string{
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.CREATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.UPDATE.KV_envoy_listener",
		"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
	} {
		require.False(t, admits(edge.Publish, subject), "Edge publishes %s", subject)
		require.False(t, admits(listener.Publish, subject), "Listener publishes %s", subject)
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

// A Legion daemon's notice core reads Envoy's receipts and dead letters of its notices on its
// project's report subject (bus.LegionReportSubject). A shared listener's grant publishes every
// project's; an edge's publishes the report subject of each project it serves, where its relay
// sends the receipt of a frame its session answered done, beside that project's role subjects,
// and no other project's; no session's grant publishes any. The listener's grant admits each,
// which shows the matcher can find one.
func TestTheReportSubjectIsAListenersAndAnEdgesForTheProjectsItServes(t *testing.T) {
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("m")
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	require.True(t, admits(edge.Publish, bus.LegionReportSubject("PRIV")), "Edge does not publish its served project's report subject")
	require.False(t, admits(edge.Publish, bus.LegionReportSubject("INFRA")), "Edge publishes a report subject of a project it does not serve")
	for _, subject := range []string{bus.LegionReportSubject("PRIV"), bus.LegionReportSubject("INFRA")} {
		require.False(t, admits(session.Publish, subject), "Session publishes %s", subject)
		require.True(t, admits(listener.Publish, subject), "Listener does not publish %s, so the matcher finds nothing", subject)
	}
}

// Every session's last-seen record is in a bucket of its own, and every set built on
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// listenerGrant holds the same rights on it: its stream's info, and a direct get and a write of
// `seen.*`, every session's whichever machine registered it (LastSeen), and every set but Host
// its stream's create and update too, which Host holds for no stream. It holds no other call of
// that bucket, and no `seen.` key of the listener state bucket, whose calls (ListenerState) are
// the machine's own lease, hand-back marks and ledger alone.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// listenerGrant holds the same rights on it: its stream's info, create and update, and a direct
// get and a write of `seen.*`, every session's whichever machine registered it (LastSeen). It
// holds no other call of that bucket, and no `seen.` key of the listener state bucket, whose calls
// (ListenerState) are the machine's own lease, hand-back marks and ledger alone.
=======
// listenerGrant holds the same rights on it: its stream's info, and a direct get and a write of
// `seen.*`, every session's whichever machine registered it (LastSeen). It holds no other call of
// that bucket, no create or update of its stream among them, and no `seen.` key of the listener
// state bucket, whose calls (ListenerState) are the machine's own lease, hand-back marks and ledger
// alone.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestTheLastSeenRecordsAreGrantedInTheirOwnBucketAlone(t *testing.T) {
	require.Len(t, natsgrant.LastSeen(), 3)
	for _, id := range []string{"m", "example-hub"} {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		require.Len(t, natsgrant.ListenerState(id), 9, "ListenerState(%q)", id)
		for name, row := range map[string]struct {
			grant      natsgrant.Permissions
			configures bool
		}{
			"Listener":     {natsgrant.Listener(id), true},
			"ListenerHost": {natsgrant.ListenerHost(id), true},
			"Dispatch":     {natsgrant.Dispatch(id), true},
			"Host":         {natsgrant.Host(id), false},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		require.Len(t, natsgrant.ListenerState(id), 9, "ListenerState(%q)", id)
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener": natsgrant.Listener(id), "ListenerHost": natsgrant.ListenerHost(id), "Dispatch": natsgrant.Dispatch(id), "Host": natsgrant.Host(id),
=======
		require.Len(t, natsgrant.ListenerState(id), 7, "ListenerState(%q)", id)
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener": natsgrant.Listener(id), "ListenerHost": natsgrant.ListenerHost(id), "Dispatch": natsgrant.Dispatch(id), "Host": natsgrant.Host(id),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		} {
			grant := row.grant
			for _, subject := range []string{
				"$JS.API.STREAM.INFO.KV_envoy_last_seen",
				"$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.ses_a",
				"$KV.envoy_last_seen.seen.ses_a",
				"$KV.envoy_last_seen.seen.=0123456789abcdef0123456789abcdef",
			} {
				require.True(t, admits(grant.Publish, subject), "%s(%q) does not publish %s", name, id, subject)
			}
			for _, subject := range []string{"$JS.API.STREAM.CREATE.KV_envoy_last_seen", "$JS.API.STREAM.UPDATE.KV_envoy_last_seen"} {
				require.Equal(t, row.configures, admits(grant.Publish, subject), "whether %s(%q) publishes %s", name, id, subject)
			}
			for _, subject := range []string{
				"$JS.API.STREAM.CREATE.KV_envoy_last_seen",
				"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
				"$JS.API.STREAM.CREATE.KV_envoy_listener",
				"$JS.API.STREAM.UPDATE.KV_envoy_listener",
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
// _INBOX.*.<id>.>, where the shared pattern publishes every _INBOX. subject - beside every grant's
// deny (catchupDelete), and an id that is not one subject token is refused, because a dot, a
// wildcard or a space in it would widen the grant.
func TestSessionGrantNamesOnlyItsOwnSession(t *testing.T) {
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish:     []string{"_INBOX.*.ses_a.>", contracts.AgentStreamFramesSubject("ses_a")},
		Subscribe:   []string{bus.DeliverSubject("ses_a"), contracts.AgentStreamControlSubject("ses_a")},
		PublishDeny: []string{catchupDelete},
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

// The bucket writer's grant is the calls nats.go's KV makes on a bucket it finds, in this order:
// the bucket's stream info, its direct and stored-message gets, the writes to its keys, its
// watchers' consumer create and delete, and their flow-control replies. It holds nothing more, no
// create or update of the bucket's stream among it: the topology's provisioning makes the bucket.
func TestKVWriteMakesNoBucket(t *testing.T) {
	write := natsgrant.KVWrite("b")
	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_b",
		"$JS.API.DIRECT.GET.KV_b.>",
		"$JS.API.STREAM.MSG.GET.KV_b",
		"$KV.b.>",
		"$JS.API.CONSUMER.CREATE.KV_b.>",
		"$JS.API.CONSUMER.DELETE.KV_b.>",
		"$JS.FC.KV_b.>",
	}, write)
	for _, entry := range write {
		require.NotContains(t, entry, "STREAM.CREATE")
		require.NotContains(t, entry, "STREAM.UPDATE")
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
		"IntakeReceiver()":    natsgrant.IntakeReceiver(),
		"JSRead()":            natsgrant.JSRead(),
		"ProofFrontier(EX)":   frontier,
		"StepDown()":          natsgrant.StepDown(),
		"OSSVFind()":          natsgrant.OSSVFind(),
		"OSSVFindConsumers()": natsgrant.OSSVFindConsumers(),
		"Topology()":          natsgrant.Topology(),
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"ClickHouse()":        natsgrant.ClickHouse(),
		"ConsumerAge()":       natsgrant.ConsumerAge(),
		"ConsumerDrill()":     natsgrant.ConsumerDrill(),
		"CaptureRead()":       natsgrant.CaptureRead(),
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
		"Backup()":            natsgrant.Backup(),
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// It globs *.go, the only files it reads: a Go test's data holds no BUILD file or document of
	// its package (bazel/go/defs.bzl, test_files).
	paths, err := filepath.Glob("*.go")
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	entries, err := os.ReadDir(".")
=======
	requireTheTableNamesEveryGrant(t, grantTable(t))
}

// requireTheTableNamesEveryGrant fails t unless table, keyed by the call that builds each grant
// (grantTable's keys), names every exported function a non-test .go file of the package declares
// that returns Permissions and takes none, read from the source by go/ast, and names no other.
func requireTheTableNamesEveryGrant(t *testing.T, table map[string]natsgrant.Permissions) {
	t.Helper()
	entries, err := os.ReadDir(".")
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	require.NoError(t, err)
	files := token.NewFileSet()
	declared := map[string]string{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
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
	for call := range table {
		name, _, _ := strings.Cut(call, "(")
		require.NotEmpty(t, declared[name], "the table lists %s, which no file of the package declares as a grant", call)
		listed[name] = true
	}
	for name, path := range declared {
		require.True(t, listed[name], "%s declares the grant %s, which the table does not list", path, name)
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

// listenerStreamOwners are the rows of grantTable built on the listener grant that keep its stream
// creates and updates, for each machine id grantTable names: Listener, ListenerHost,
// WebhookListener, WebhookListenerHost and Dispatch. Host and Edge take those calls off.
func listenerStreamOwners() []string {
	var names []string
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"} {
			names = append(names, grant+"("+id+")")
		}
	}
	return names
}

// A grant that holds the create or the update of a stream outside topology.Declared() can give
// that stream a configuration whose source is ENVOY_CI_REVISIONS, and read the copies through any
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// read of that stream it holds (the comment on natsgrant.Measure). This indirect read stays open
// until the production cut. This inventory names, for each row of grantTable that holds such a
// call (undeclaredStreamChanges), the cut that removes stream creates and updates from serving
// grants in production and in the grant table. The held operator keeps those calls: after the
// cut it alone makes and changes a stream, inside a writer hold that refuses every other client.
// Topology() is walked and holds none, since each of its stream calls names a declared stream, and
// Host() holds none at all (TestOnlyAStreamsOwnersMayCreateUpdateOrRestoreIt). So a grant that
// gains such a call, or one that loses its last, fails here, naming it. It asserts no read:
// whether a read through such a source succeeds is no claim of it. The control is the reader
// itself: a wildcard over the JetStream API or over the stream token, and an undeclared stream's
// name, count; a declared stream's create, a stream's info, a consumer's create and an entry a
// deny covers whole do not.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
// read of that stream it holds (the comment on natsgrant.Measure). No serving grant creates or
// updates any stream since the cut
// (TestNoGrantButTheHeldOperatorsChangesAStreamOnceStreamsAreOperatorMade), so this inventory
// names the held operator alone, whose barrier stream is no row: after the
// production cut it alone makes and changes a stream, inside a writer hold that refuses every other
// client. Topology() is walked and holds none, since each of its stream calls names a declared
// stream. So a grant that gains such a call, or one that loses its last, fails here, naming it. It
// asserts no read: whether a read through such a source succeeds is no claim of it. The control is
// the reader itself: a wildcard over the JetStream API or over the stream token, and an undeclared
// stream's name, count; a declared stream's create, a stream's info, a consumer's create and an
// entry a deny covers whole do not.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestEachGrantThatCanSourceTheRevisionsStreamNamesTheCutThatRemovesIt(t *testing.T) {
	var declared []string
	for _, store := range topology.Declared() {
		declared = append(declared, store.Name())
	}
	require.Contains(t, declared, "ENVOY_CI_REVISIONS")
	require.Contains(t, declared, "ENVOY_NOTIFICATIONS")
	const kept = "no cut: after it the held operator alone makes and changes a stream, inside a writer hold, and R7 excepts it"
	want := map[string]string{"Operator(held)": kept}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	for _, name := range listenerStreamOwners() {
		want[name] = cut
	}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "WebhookListener", "WebhookListenerHost", "ListenerHost", "Dispatch", "Host"} {
			want[grant+"("+id+")"] = cut
		}
	}
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
			[]string{"$JS.API.>", "$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.CREATE.ENVOY_UNDECLARED"},
			undeclaredStreamChanges(natsgrant.Permissions{Publish: []string{
				"$JS.API.>",
				"$JS.API.STREAM.UPDATE.*",
				"$JS.API.STREAM.CREATE.ENVOY_UNDECLARED",
				"$JS.API.STREAM.UPDATE.ENVOY_CI_REVISIONS",
				"$JS.API.STREAM.INFO.*",
				"$JS.API.CONSUMER.CREATE.>",
			}}, declared))
		require.Empty(t, undeclaredStreamChanges(natsgrant.Permissions{
			Publish:     []string{"$JS.API.STREAM.UPDATE.ENVOY_UNDECLARED"},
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

// operatorPrepare is Operator(OperatorPhasePrepare)'s publish list as the plan writes it, with the
// exact infos of ENVOY_CI_REVISIONS and KV_envoy_listener and no create or update.
func operatorPrepare() []string {
	return append(operatorReleased(),
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.KV_legion_agents",
		"$JS.API.STREAM.INFO.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
		"$JS.API.STREAM.INFO.ENVOY_CI_REVISIONS",
		"$JS.API.STREAM.INFO.KV_envoy_listener",
	)
}

// operatorHeld is Operator(OperatorPhaseHeld)'s publish list as the plan writes it, with every
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// snapshot and the create of ENVOY_MEASURE, which released held before.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// snapshot and the create of ENVOY_MEASURE, which released held before, the Legion task bucket's
// info, create and update, which envoy-infra streams update makes and raises, and the purge of
// every bucket the barrier key can be in, which hold release and hold abort send to remove it.
=======
// snapshot, the purge of every bucket the barrier key can be in, which hold release and hold abort
// send to remove it, and the info, create and update of every store topology.Declared() names by
// exact name, in the table's order, each call an earlier entry does not hold already: the Legion
// task bucket, ENVOY_MEASURE, ENVOY_CI_EVENTS, ENVOY_CI_REVISIONS, intake's stores, the listener state
// and last-seen buckets, the session consumers' records' update, the private projects bucket and
// the CI evidence bucket; and last the snapshot with its chunks' acknowledgements and the restore
// with its chunks of ENVOY_CI_EVENTS and of the CI evidence bucket, the rows marked for backup
// whose recovery calls no earlier entry holds: a store restore snapshots the stream it restored to
// check it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func operatorHeld() []string {
	publish := append(operatorPrepare(),
		"$JS.API.STREAM.CREATE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.DELETE.ENVOY_HOLD_BARRIER",
		"$JS.API.STREAM.LIST",
		"$JS.API.STREAM.NAMES",
		"$JS.API.CONSUMER.LIST.*",
		"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*",
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		"$JS.API.STREAM.CREATE.ENVOY_MEASURE",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		"$JS.API.STREAM.CREATE.ENVOY_MEASURE",
		"$JS.API.STREAM.INFO.KV_legion_tasks",
		"$JS.API.STREAM.CREATE.KV_legion_tasks",
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		measureUpdate,
		taskBucketUpdate,
=======
		"$JS.API.STREAM.INFO.KV_legion_tasks",
		"$JS.API.STREAM.CREATE.KV_legion_tasks",
		taskBucketUpdate,
		"$JS.API.STREAM.CREATE.ENVOY_MEASURE",
		measureUpdate,
		"$JS.API.STREAM.INFO.ENVOY_CI_EVENTS",
		"$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS",
		"$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS",
		"$JS.API.STREAM.CREATE.ENVOY_CI_REVISIONS",
		"$JS.API.STREAM.UPDATE.ENVOY_CI_REVISIONS",
	)
	for _, stream := range []string{"ENVOY_INTAKE_DELIVERIES", "OBJ_envoy_intake_bodies", "KV_envoy_intake_held", "ENVOY_INTAKE_CI_PENDING", "OBJ_envoy_intake_ci_pending_bodies", "KV_envoy_intake_state"} {
		publish = append(publish, "$JS.API.STREAM.INFO."+stream, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream)
	}
	publish = append(publish,
		"$JS.API.STREAM.CREATE.KV_envoy_listener",
		"$JS.API.STREAM.UPDATE.KV_envoy_listener",
		"$JS.API.STREAM.INFO.KV_envoy_last_seen",
		"$JS.API.STREAM.CREATE.KV_envoy_last_seen",
		"$JS.API.STREAM.UPDATE.KV_envoy_last_seen",
		"$JS.API.STREAM.UPDATE.KV_envoy_session_consumers",
		"$JS.API.STREAM.INFO.KV_envoy_private_projects",
		"$JS.API.STREAM.CREATE.KV_envoy_private_projects",
		"$JS.API.STREAM.UPDATE.KV_envoy_private_projects",
		"$JS.API.STREAM.INFO.KV_envoy_ci_evidence",
		"$JS.API.STREAM.CREATE.KV_envoy_ci_evidence",
		"$JS.API.STREAM.UPDATE.KV_envoy_ci_evidence",
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	return append(publish,
		"$JS.API.STREAM.SNAPSHOT.ENVOY_CI_EVENTS",
		"$JS.SNAPSHOT.ACK.ENVOY_CI_EVENTS.>",
		"$JS.API.STREAM.RESTORE.ENVOY_CI_EVENTS",
		"$JS.SNAPSHOT.RESTORE.ENVOY_CI_EVENTS.*",
		"$JS.API.STREAM.SNAPSHOT.KV_envoy_ci_evidence",
		"$JS.SNAPSHOT.ACK.KV_envoy_ci_evidence.>",
		"$JS.API.STREAM.RESTORE.KV_envoy_ci_evidence",
		"$JS.SNAPSHOT.RESTORE.KV_envoy_ci_evidence.*",
	)
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Operator's three phases and HoldProbe are each exactly the lists the plan writes, entry for
// entry and in order, so a subject added to any phase, or a phase that grants another's entry, fails
// here naming it. Every operator connection subscribes its own inbox prefix alone.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// measureUpdate is the update of ENVOY_MEASURE, which envoy-infra streams update sends to raise
// its copies. Held alone holds it: no grant outside a hold holds a stream update.
const measureUpdate = "$JS.API.STREAM.UPDATE.ENVOY_MEASURE"

// taskBucketUpdate is the update of the Legion task bucket, which envoy-infra streams update sends
// to raise its copies. Held alone holds it, as it holds ENVOY_MEASURE's.
const taskBucketUpdate = "$JS.API.STREAM.UPDATE.KV_legion_tasks"

// Operator's three phases and HoldProbe are each exactly the lists the plan writes, entry for
// entry and in order, so a subject added to any phase, or a phase that grants another's entry, fails
// here naming it: held's list holds ENVOY_MEASURE's and the Legion task bucket's updates, which
// released and prepare do not.
// Every operator connection subscribes its own inbox prefix alone.
=======
// measureUpdate is the update of ENVOY_MEASURE, which envoy-infra streams update sends to raise
// its copies. Held alone holds it: no grant outside a hold holds a stream update.
const measureUpdate = "$JS.API.STREAM.UPDATE.ENVOY_MEASURE"

// taskBucketUpdate is the update of the Legion task bucket, which envoy-infra streams update sends
// to raise its copies. Held alone holds it, as it holds ENVOY_MEASURE's.
const taskBucketUpdate = "$JS.API.STREAM.UPDATE.KV_legion_tasks"

// Operator's three phases hold exactly the policy's permission entries, independent of list
// order: held holds ENVOY_MEASURE's and the Legion task bucket's updates, which released and
// prepare do not, each phase subscribes its own inbox prefix alone, and each phase's publish deny
// is the delete of the catch-up service's durable (catchupDelete) and nothing else. HoldProbe
// holds only its probe subject, beside that deny.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestOperatorIsExactly(t *testing.T) {
	inbox := []string{"_INBOX_envoy._operator.>"}
	for phase, want := range map[natsgrant.OperatorPhase][]string{
		natsgrant.OperatorPhaseReleased: operatorReleased(),
		natsgrant.OperatorPhasePrepare:  operatorPrepare(),
		natsgrant.OperatorPhaseHeld:     operatorHeld(),
	} {
		got := natsgrant.Operator(phase)
		require.ElementsMatch(t, want, got.Publish, "Operator(%s) publish", phase)
		require.Equal(t, inbox, got.Subscribe, "Operator(%s) subscribe", phase)
		require.Equal(t, []string{catchupDelete}, got.PublishDeny, "Operator(%s) publish deny", phase)
		require.Empty(t, got.SubscribeDeny, "Operator(%s) subscribe deny", phase)
	}
	require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased), natsgrant.Operator("paused"),
		"a phase outside the three is answered with the released grant")
	require.Equal(t, natsgrant.Permissions{
		Publish:     []string{"_ENVOY_HOLD_PROBE.none"},
		Subscribe:   []string{"_ENVOY_HOLD_PROBE.none"},
		PublishDeny: []string{catchupDelete},
	}, natsgrant.HoldProbe())
	require.Equal(t, "_INBOX_envoy._operator", natsgrant.OperatorInbox)
	require.Equal(t, "ENVOY_HOLD_BARRIER", natsgrant.HoldBarrierStream)
}

// lacksCatchupDeny names, sorted, each grant of grants whose publish deny does not name the delete
// of the catch-up service's durable (catchupDelete) literally.
func lacksCatchupDeny(grants map[string]natsgrant.Permissions) []string {
	var found []string
	for name, grant := range grants {
		if !slices.Contains(grant.PublishDeny, catchupDelete) {
			found = append(found, name)
		}
	}
	slices.Sort(found)
	return found
}

// Every grant the package builds (grantTable, which TestTheGrantTableNamesEveryGrant holds to the
// package's declarations), the operator's in each of its three phases included, and the auth
// service's answer of each (ForCallout), carries the delete of the catch-up service's durable
// (catchupDelete) in its publish deny by that literal subject, so none publishes it: the held
// operator's census removals and a listener's session consumers' calls name every consumer of the
// notification stream by a wildcard token, which no allow entry can narrow. That subject is the
// delete of each durable the topology table declares on the notification stream. The control
// takes the deny off the held operator alone: the check names that grant and no other, and the
// grant then publishes the delete.
func TestEveryGrantDeniesTheCatchupDurablesDelete(t *testing.T) {
	grants := grantTable(t)
	requireTheTableNamesEveryGrant(t, grants)
	for _, phase := range []string{"Operator(released)", "Operator(prepare)", "Operator(held)"} {
		_, listed := grants[phase]
		require.True(t, listed, "grantTable lists no %s, so this walk would not read it", phase)
	}
	var declared []string
	for _, store := range topology.Declared() {
		if store.Name() != bus.Stream {
			continue
		}
		for _, consumer := range store.Consumers {
			declared = append(declared, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+consumer.Config.Durable)
		}
	}
	require.Equal(t, []string{catchupDelete}, declared, "the deletes of the notification stream's declared durables")
	walked := withCalloutAnswers(grants)
	require.Empty(t, lacksCatchupDeny(walked), "grants whose publish deny lacks %s", catchupDelete)
	for name, grant := range walked {
		require.False(t, publishes(grant, catchupDelete), "%s publishes %s", name, catchupDelete)
	}

	held := walked["Operator(held)"]
	held.PublishDeny = slices.DeleteFunc(slices.Clone(held.PublishDeny), func(entry string) bool { return entry == catchupDelete })
	faulted := make(map[string]natsgrant.Permissions, len(walked))
	for name, grant := range walked {
		faulted[name] = grant
	}
	faulted["Operator(held)"] = held
	require.Equal(t, []string{"Operator(held)"}, lacksCatchupDeny(faulted), "control: the held operator without the deny")
	require.True(t, publishes(held, catchupDelete), "control: the held operator without the deny still refuses %s", catchupDelete)
}

// gained are the entries of with that without lacks, in with's order.
func gained(with, without []string) []string {
	return slices.DeleteFunc(slices.Clone(with), func(entry string) bool { return slices.Contains(without, entry) })
}

// withoutSources are stores, each row's consumer source and held restore marker taken off.
func withoutSources(stores []topology.Store) []topology.Store {
	stores = slices.Clone(stores)
	for i := range stores {
		stores[i].ConsumerSource = nil
		stores[i].HeldSourceRestore = false
	}
	return stores
}

// A row's consumer source (topology.Store.ConsumerSource) gives two routes their calls of the
// origin's consumers, from the declaration: the topology service's grant gains exactly the info and
// the two creates of the first epoch's consumer by its literal name, the declared durables' shapes,
// and the held operator's grant exactly the durable create and the info of every consumer of the
// origin, $JS.API.CONSUMER.DURABLE.CREATE.<origin>.* and $JS.API.CONSUMER.INFO.<origin>.*, with
// no CONSUMER.CREATE form of the origin's; prepare and released gain nothing. The rows are the
// table's with a test's source beside them (testnats.SourceRows), against the same rows with its
// source taken off. No row of the table declares a source, so Topology() and Operator(held) are
// the grants over the table alone and hold no durable create. The control gives a row of the table
// itself a source: the held grant then holds more than TestOperatorIsExactly's list, and the
// topology service's more than Topology()'s, so a row of the table that gains one changes both.
func TestADeclaredConsumerSourceGivesItsRoutesTheOriginsConsumerCalls(t *testing.T) {
	require.Equal(t, natsgrant.Topology().Publish, natsgrant.TopologyPublish(topology.Declared()))
	require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish, natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, topology.Declared()))
	for _, grant := range []natsgrant.Permissions{natsgrant.Topology(), natsgrant.Operator(natsgrant.OperatorPhaseHeld)} {
		require.False(t, slices.ContainsFunc(grant.Publish, func(entry string) bool { return strings.Contains(entry, "CONSUMER.DURABLE.CREATE") }),
			"a grant over the table holds a durable create, though no row declares a source")
	}

	sourceRows := testnats.SourceRows(topology.Replicas)
	sourceRows[0].HeldSourceRestore = false
	rows := append(topology.Declared(), sourceRows...)
	without := withoutSources(rows)
	origin := testnats.SourceOrigin
	require.Equal(t, []string{
		"$JS.API.CONSUMER.INFO.KV_envoy_test_context_records.test_context_heads_1",
		"$JS.API.CONSUMER.CREATE.KV_envoy_test_context_records.test_context_heads_1",
		"$JS.API.CONSUMER.CREATE.KV_envoy_test_context_records.test_context_heads_1.>",
	}, gained(natsgrant.TopologyPublish(rows), natsgrant.TopologyPublish(without)), "what the topology service gains")
	require.Empty(t, gained(natsgrant.TopologyPublish(without), natsgrant.TopologyPublish(rows)), "what the topology service loses")

	held := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
	require.Equal(t, []string{
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_test_context_records.*",
		"$JS.API.CONSUMER.INFO.KV_envoy_test_context_records.*",
	}, gained(held, natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, without)), "what the held operator gains")
	require.False(t, slices.ContainsFunc(held, func(entry string) bool {
		return natsserver.SubjectsCollide(entry, "$JS.API.CONSUMER.CREATE."+origin+".any")
	}), "the held operator holds a CONSUMER.CREATE form of the origin's consumers")
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		require.Equal(t, natsgrant.OperatorPublish(phase, without), natsgrant.OperatorPublish(phase, rows), "Operator(%s) gains from the source", phase)
	}

	const tasks = "KV_legion_tasks"
	changed := topology.Declared()
	for i := range changed {
		if changed[i].Name() == topology.MeasureStream {
			changed[i].ConsumerSource = &topology.ConsumerSource{
				Origin: tasks, ConsumerPrefix: "measure_", DeliverPrefix: "_measure.deliver",
				Transforms:    []natsgo.SubjectTransformConfig{{Source: "$KV.legion_tasks.>", Destination: "envoy-measure.tasks.>"}},
				MaxAckPending: 1,
			}
		}
	}
	require.NoError(t, topology.ValidateSources(changed))
	require.Equal(t, []string{
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_legion_tasks.*",
		"$JS.API.CONSUMER.INFO.KV_legion_tasks.*",
	},
		gained(natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, changed), operatorHeld()),
		"control: a row of the table with a source leaves the held grant TestOperatorIsExactly's list")
	for _, subject := range []string{
		"$JS.API.STREAM.MSG.GET.KV_legion_tasks", "$JS.API.STREAM.MSG.GET.ENVOY_MEASURE", "$KV.legion_tasks.>",
	} {
		require.False(t, admits(natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, changed), subject),
			"an unmarked consumer source grants payload authority on %s", subject)
	}
	require.Len(t, gained(natsgrant.TopologyPublish(changed), natsgrant.Topology().Publish), 3,
		"control: a row of the table with a source leaves the topology service's grant as it is")
}

// Only the explicit origin marker adds payload reads and publishes. Its absence leaves the
// generic consumer calls intact; no phase or DELETE boundary changes when the marker is present.
func TestMarkedSourceRestoreGetsOnlyTheReviewedHeldPayloadCalls(t *testing.T) {
	t.Parallel()
	rows := append(topology.Declared(), testnats.SourceRows(topology.Replicas)...)
	require.NoError(t, topology.ValidateSources(rows))
	unmarked := slices.Clone(rows)
	for i := range unmarked {
		unmarked[i].HeldSourceRestore = false
	}
	without := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, unmarked)
	held := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
	require.Equal(t, []string{
		"$JS.API.STREAM.MSG.GET.KV_envoy_test_context_records",
		"$JS.API.STREAM.MSG.GET.ENVOY_TEST_CONTEXT",
		"$KV.envoy_test_context_records.h.*.*",
		"$KV.envoy_test_context_records.h.sync",
	}, gained(held, without), "the marker's entire held payload grant")
	require.Empty(t, gained(without, held), "the marker removes no held call")
	require.Equal(t, natsgrant.TopologyPublish(unmarked), natsgrant.TopologyPublish(rows),
		"the marker changes the topology service's generic consumer calls")
	require.Equal(t, streamConfigurationEntries(without), streamConfigurationEntries(held),
		"the marker changes the stream-mutation inventory")
	for _, subject := range []string{
		"$JS.API.STREAM.MSG.GET.KV_envoy_test_context_records",
		"$JS.API.STREAM.MSG.GET.ENVOY_TEST_CONTEXT",
		"$KV.envoy_test_context_records.h.alpha.beta",
		"$KV.envoy_test_context_records.h.sync",
	} {
		require.False(t, admits(without, subject), "the unmarked source grants %s", subject)
		require.True(t, admits(held, subject), "the marked source lacks %s", subject)
	}
	for _, subject := range []string{
		"$JS.API.DIRECT.GET.KV_envoy_test_context_records.h.alpha.beta",
		"$JS.API.DIRECT.GET.ENVOY_TEST_CONTEXT.test.context.alpha.beta",
		"$JS.API.STREAM.MSG.GET.KV_legion_tasks",
		"$JS.API.STREAM.MSG.GET.ENVOY_MEASURE",
		"$KV.envoy_test_context_records.>",
		"$KV.envoy_test_context_records.private.alpha",
		"$KV.envoy_test_context_records.h.alpha",
		"$KV.envoy_test_context_records.h.alpha.beta.extra",
		"$KV.other_records.h.alpha.beta",
		"test.context.alpha.beta",
		"_test_source.context_heads.1",
	} {
		require.False(t, admits(held, subject), "the marker grants unreviewed authority on %s", subject)
	}
	for phase, want := range map[natsgrant.OperatorPhase][]string{
		natsgrant.OperatorPhaseReleased: operatorReleased(),
		natsgrant.OperatorPhasePrepare:  operatorPrepare(),
		"paused":                        operatorReleased(),
	} {
		require.Equal(t, want, natsgrant.OperatorPublish(phase, rows), "%s gains a marked-row right", phase)
	}
	for _, phase := range []natsgrant.OperatorPhase{
		natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld, "paused",
	} {
		grant := natsgrant.Operator(phase)
		grant.Publish = natsgrant.OperatorPublish(phase, rows)
		require.Equal(t, []string{"_INBOX_envoy._operator.>"}, grant.Subscribe, "%s subscribe", phase)
		require.Empty(t, grant.SubscribeDeny, "%s subscribe deny", phase)
		require.Equal(t, []string{"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements"}, grant.PublishDeny,
			"%s must keep every literal DELETE deny", phase)
		require.False(t, publishes(grant, "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.catchup-retirements"),
			"%s permits the protected durable's delete", phase)
		for _, subject := range []string{
			"$JS.API.STREAM.DELETE.KV_envoy_test_context_records",
			"$JS.API.STREAM.DELETE.ENVOY_TEST_CONTEXT",
			"$JS.API.CONSUMER.DELETE.KV_envoy_test_context_records.test_context_heads_1",
		} {
			require.Equal(t, phase == natsgrant.OperatorPhaseHeld, publishes(grant, subject),
				"%s changes the existing delete boundary for %s", phase, subject)
		}
	}
}

// Even a caller that bypasses declaration admission cannot turn an invalid marked shape into
// payload authority. Generic consumer calls retain their existing contract.
func TestInvalidMarkedSourcesGainNoHeldPayloadAuthority(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func([]topology.Store)
	}{
		{"a broad source filter", func(rows []topology.Store) {
			rows[1].ConsumerSource.Transforms[0].Source = "$KV.envoy_test_context_records.>"
		}},
		{"another bucket's filter", func(rows []topology.Store) { rows[1].ConsumerSource.Transforms[0].Source = "$KV.other_records.h.*.*" }},
		{"a different head mapping", func(rows []topology.Store) {
			rows[1].ConsumerSource.Transforms[0].Destination = "test.context.{{wildcard(2)}}.{{wildcard(1)}}"
		}},
		{"a different sync destination", func(rows []topology.Store) { rows[1].ConsumerSource.Transforms[1].Destination = "test.other.sync" }},
		{"a destination outside its subjects", func(rows []topology.Store) { rows[1].Stream.Subjects = []string{"elsewhere.>"} }},
		{"no transforms", func(rows []topology.Store) { rows[1].ConsumerSource.Transforms = nil }},
		{"a missing destination source", func(rows []topology.Store) { rows[1].ConsumerSource = nil }},
		{"a marker on the destination", func(rows []topology.Store) {
			rows[0].HeldSourceRestore, rows[1].HeldSourceRestore = false, true
		}},
		{"an invalid generic consumer setting", func(rows []topology.Store) { rows[1].ConsumerSource.MaxAckPending = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows := testnats.SourceRows(1)
			row.change(rows)
			require.Error(t, topology.ValidateSources(rows), "the invalid marked declaration was admitted")
			unmarked := slices.Clone(rows)
			for i := range unmarked {
				unmarked[i].HeldSourceRestore = false
			}
			held := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
			require.Equal(t, natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, unmarked), held,
				"an invalid marker grants payload rights")
			for _, subject := range []string{
				"$JS.API.STREAM.MSG.GET.KV_envoy_test_context_records",
				"$JS.API.STREAM.MSG.GET.ENVOY_TEST_CONTEXT",
				"$KV.envoy_test_context_records.h.alpha.beta",
				"$KV.envoy_test_context_records.h.sync",
				"$KV.envoy_test_context_records.private.alpha",
				"$KV.other_records.h.alpha.beta",
			} {
				require.False(t, admits(held, subject),
					"the invalid marker grants %s", subject)
			}
		})
	}
}

// The expected inventory is literal, not derived from the marker or the source declaration.
// Marking a second pair must produce independently named additions that this inventory rejects.
func TestASecondMarkedSourcePairChangesTheLiteralHeldInventory(t *testing.T) {
	t.Parallel()
	want := append(operatorHeld(),
		"$JS.API.STREAM.INFO.KV_envoy_test_context_records",
		"$JS.API.STREAM.CREATE.KV_envoy_test_context_records",
		"$JS.API.STREAM.UPDATE.KV_envoy_test_context_records",
		"$JS.API.STREAM.INFO.ENVOY_TEST_CONTEXT",
		"$JS.API.STREAM.CREATE.ENVOY_TEST_CONTEXT",
		"$JS.API.STREAM.UPDATE.ENVOY_TEST_CONTEXT",
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_envoy_test_context_records.*",
		"$JS.API.CONSUMER.INFO.KV_envoy_test_context_records.*",
		"$JS.API.STREAM.MSG.GET.KV_envoy_test_context_records",
		"$JS.API.STREAM.MSG.GET.ENVOY_TEST_CONTEXT",
		"$KV.envoy_test_context_records.h.*.*",
		"$KV.envoy_test_context_records.h.sync",
	)
	rows := append(topology.Declared(), testnats.SourceRows(topology.Replicas)...)
	require.NoError(t, topology.ValidateSources(rows))
	require.ElementsMatch(t, want, natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows))

	var origin, destination *topology.Store
	for i := range rows {
		switch rows[i].Name() {
		case "KV_legion_tasks":
			origin = &rows[i]
		case "ENVOY_MEASURE":
			rows[i].ConsumerSource = &topology.ConsumerSource{
				Origin: "KV_legion_tasks", ConsumerPrefix: "measure_", DeliverPrefix: "_measure.deliver",
				Transforms:    []natsgo.SubjectTransformConfig{{Source: "$KV.legion_tasks.>", Destination: "envoy-measure.tasks.>"}},
				MaxAckPending: 1,
			}
			destination = &rows[i]
		}
	}
	require.NotNil(t, origin, "the second-pair control found no origin")
	require.NotNil(t, destination, "the second-pair control found no destination")
	require.NoError(t, topology.ValidateSources(rows))
	unmarkedNeighbor := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
	require.Equal(t, []string{
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_legion_tasks.*",
		"$JS.API.CONSUMER.INFO.KV_legion_tasks.*",
	}, gained(unmarkedNeighbor, want), "one marked pair must not authorize a broad unmarked neighbor")
	for _, subject := range []string{
		"$JS.API.STREAM.MSG.GET.KV_legion_tasks", "$JS.API.STREAM.MSG.GET.ENVOY_MEASURE",
		"$KV.legion_tasks.h.alpha.beta", "$KV.legion_tasks.private.alpha",
	} {
		require.False(t, admits(unmarkedNeighbor, subject), "the unmarked neighbor grants %s", subject)
	}
	origin.HeldSourceRestore = true
	destination.ConsumerSource.Transforms = []natsgo.SubjectTransformConfig{
		{Source: "$KV.legion_tasks.h.*.*", Destination: "envoy-measure.tasks.{{wildcard(1)}}.{{wildcard(2)}}"},
		{Source: "$KV.legion_tasks.h.sync", Destination: "envoy-measure.tasks.sync"},
	}
	require.NoError(t, topology.ValidateSources(rows))
	second := natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, rows)
	require.Equal(t, []string{
		"$JS.API.CONSUMER.DURABLE.CREATE.KV_legion_tasks.*",
		"$JS.API.CONSUMER.INFO.KV_legion_tasks.*",
		"$JS.API.STREAM.MSG.GET.KV_legion_tasks",
		"$JS.API.STREAM.MSG.GET.ENVOY_MEASURE",
		"$KV.legion_tasks.h.*.*",
		"$KV.legion_tasks.h.sync",
	}, gained(second, want), "control: a second marked pair escapes the first pair's literal inventory")
	require.Empty(t, gained(want, second), "a second marked pair removes an existing right")
	require.ElementsMatch(t, operatorHeld(), natsgrant.OperatorPublish(natsgrant.OperatorPhaseHeld, topology.Declared()),
		"the canonical inventory itself changed")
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// streamConfigurationCalls are the JetStream API calls that make a stream, change its
// configuration or remove it: a create, an update, a delete, and a restore, which makes the stream
// a snapshot carries with that snapshot's configuration. A create or an update carries a
// configuration of the caller's choosing, and a source or a republish in it reads every stream of
// the account, since nats-server checks a republish destination only against the stream's own
// subjects.
var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>",
	"$JS.API.STREAM.UPDATE.>",
	"$JS.API.STREAM.DELETE.>",
	"$JS.API.STREAM.RESTORE.>",
}

// streamConfigurationEntries are the entries of publish that can reach a stream configuration
// call, by nats-server's own reading of two subjects (natsserver.SubjectsCollide).
func streamConfigurationEntries(publish []string) []string {
	return streamWriters(natsgrant.Permissions{Publish: publish})
}

// streamWriters are the publish allow entries of p through which a stream configuration call is
// still allowed: an entry that reaches the call (natsserver.SubjectsCollide) where no deny entry
// covers the whole call (natsserver.SubjectMatchesFilter), as nats-server applies a deny after the
// allow list.
func streamWriters(p natsgrant.Permissions) []string {
	var entries []string
	for _, entry := range p.Publish {
		if slices.ContainsFunc(streamConfigurationCalls, func(call string) bool {
			return natsserver.SubjectsCollide(entry, call) && !slices.ContainsFunc(p.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(call, deny) })
		}) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// No grant the auth service answers but the operator's can make, change or remove a stream: for
// every grant this package builds, ForCallout's answer holds no publish entry that reaches a stream
// create, update, delete or restore. The operator's grant is answered whole
// (internal/cipher/natscallout's scopeGrant), so its rows are the ones the rule leaves. The static
// sets keep theirs (TestEachGrantMatchesTheSetItReplaces), since a hub that runs no auth service
// renders them and its programs make their own streams.
func TestOnlyTheOperatorCreatesOrChangesAStream(t *testing.T) {
	var offenders []string
	operator := 0
	for name, grant := range grantTable(t) {
		if strings.HasPrefix(name, "Operator(") {
			operator++
			continue
		}
		for _, entry := range streamWriters(natsgrant.ForCallout(grant)) {
			offenders = append(offenders, name+": "+entry)
		}
	}
	require.Equal(t, 3, operator, "the table holds no row for each of the operator's three phases")
	slices.Sort(offenders)
	require.Empty(t, offenders, "the auth service's answer may make, change or remove a stream")
}

// ForCallout removes the stream configuration calls and nothing else, and returns lists of its
// own: a bucket's writer keeps its reads, its key writes and its watchers' calls, losing its stream
// create and update, and the measurement job's grant, which holds no stream call, is answered as it
// is. An entry the calls contain goes; a wildcard that reaches them and other subjects too
// stays, beside a deny of each call it reaches, so it still allows every other subject.
func TestForCalloutKeepsEveryOtherCall(t *testing.T) {
	for name, grant := range grantTable(t) {
		answered := natsgrant.ForCallout(grant)
		removed := streamConfigurationEntries(grant.Publish)
		kept := slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return slices.Contains(removed, entry) })
		require.Equal(t, kept, answered.Publish, "%s publish", name)
		require.Equal(t, grant.Subscribe, answered.Subscribe, "%s subscribe", name)
		require.Equal(t, grant.PublishDeny, answered.PublishDeny, "%s publish deny", name)
		require.Equal(t, grant.SubscribeDeny, answered.SubscribeDeny, "%s subscribe deny", name)
	}

	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_b",
		"$JS.API.DIRECT.GET.KV_b.>",
		"$JS.API.STREAM.MSG.GET.KV_b",
		"$KV.b.>",
		"$JS.API.CONSUMER.CREATE.KV_b.>",
		"$JS.API.CONSUMER.DELETE.KV_b.>",
		"$JS.FC.KV_b.>",
	}, natsgrant.ForCallout(natsgrant.Permissions{Publish: natsgrant.KVWrite("b")}).Publish)

	require.Equal(t, natsgrant.Measure(), natsgrant.ForCallout(natsgrant.Measure()), "the measurement job's grant holds a stream call to remove")

	wide := natsgrant.Permissions{
		Publish:     []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"},
		Subscribe:   []string{"_INBOX.>"},
		PublishDeny: []string{"$JS.API.STREAM.PURGE.X"},
	}
	answered := natsgrant.ForCallout(wide)
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">"}, answered.Publish)
	require.Equal(t, []string{"$JS.API.STREAM.PURGE.X", "$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>"}, answered.PublishDeny)
	require.Empty(t, streamWriters(answered), "a wide entry still reaches a stream configuration call")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", ">"}, streamWriters(natsgrant.Permissions{Publish: answered.Publish}), "the control: without its deny list the wide entries reach the calls")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"}, wide.Publish, "ForCallout changed the grant it was given")
	answered.Subscribe[0], answered.PublishDeny[0] = "changed", "changed"
	require.Equal(t, "_INBOX.>", wide.Subscribe[0], "ForCallout's subscribe list is the grant's own")
	require.Equal(t, "$JS.API.STREAM.PURGE.X", wide.PublishDeny[0], "ForCallout's deny list is the grant's own")
}

=======
// streamConfigurationCalls are the JetStream API calls that make a stream, change its
// configuration or remove it: a create, an update, a delete, and a restore, which makes the stream
// a snapshot carries with that snapshot's configuration. A create or an update carries a
// configuration of the caller's choosing, and a source or a republish in it reads every stream of
// the account, since nats-server checks a republish destination only against the stream's own
// subjects.
var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>",
	"$JS.API.STREAM.UPDATE.>",
	"$JS.API.STREAM.DELETE.>",
	"$JS.API.STREAM.RESTORE.>",
}

// streamConfigurationEntries are the entries of publish that can reach a stream configuration
// call, by nats-server's own reading of two subjects (natsserver.SubjectsCollide).
func streamConfigurationEntries(publish []string) []string {
	return streamWriters(natsgrant.Permissions{Publish: publish})
}

// streamWriters are the publish allow entries of p through which a stream configuration call is
// still allowed: an entry that reaches the call (natsserver.SubjectsCollide) where no deny entry
// covers the whole call (natsserver.SubjectMatchesFilter), as nats-server applies a deny after the
// allow list.
func streamWriters(p natsgrant.Permissions) []string {
	var entries []string
	for _, entry := range p.Publish {
		if slices.ContainsFunc(streamConfigurationCalls, func(call string) bool {
			return natsserver.SubjectsCollide(entry, call) && !slices.ContainsFunc(p.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(call, deny) })
		}) {
			entries = append(entries, entry)
		}
	}
	return entries
}

// No grant the auth service answers but the operator's can make, change or remove a stream: for
// every grant this package builds, ForCallout's answer holds no publish entry that reaches a stream
// create, update, delete or restore. The operator's grant is answered whole
// (internal/cipher/natscallout's scopeGrant), so its rows are the ones the rule leaves. Of the
// static sets only Topology() holds stream writes of its own, for a hub that runs no auth service
// (TestNoGrantButTheHeldOperatorsChangesAStreamOnceStreamsAreOperatorMade).
func TestOnlyTheOperatorCreatesOrChangesAStream(t *testing.T) {
	var offenders []string
	operator := 0
	for name, grant := range grantTable(t) {
		if strings.HasPrefix(name, "Operator(") {
			operator++
			continue
		}
		for _, entry := range streamWriters(natsgrant.ForCallout(grant)) {
			offenders = append(offenders, name+": "+entry)
		}
	}
	require.Equal(t, 3, operator, "the table holds no row for each of the operator's three phases")
	slices.Sort(offenders)
	require.Empty(t, offenders, "the auth service's answer may make, change or remove a stream")
}

// No grant but the held operator's changes a stream once the hub's streams are operator-made. The
// inventory first: every grant function the package's files declare, read by go/ast, is a row of
// grantTable, and every row names one (requireTheTableNamesEveryGrant), so a grant added to the
// package is walked here too, or this test names it. Then no grant of the table but
// Operator(held) and Topology() holds a publish entry that a stream create, update, delete or
// restore reaches (streamWriters): no data-plane grant - Listener, ListenerHost, WebhookListener,
// WebhookListenerHost, Edge, Dispatch, Host - makes or changes the notification stream or a
// bucket's stream, wherever it is rendered, a hub with no auth service among them. Topology() holds
// such calls before the cut for the stores the table declares alone: the create, the update and
// the restore of each by its exact name, and of no other stream. Once streams are operator-made
// the auth service answers it through ForCallout, which leaves it no stream write and keeps
// JetStream's account info, each declared store's info and each declared consumer's calls.
// Operator(held), which the auth service answers whole, holds them. The control is the reader: a
// set of the listener's as it stood before the cut holds its stream's create and a bucket's
// update, which the reader finds, and a purge and reads, which it does not.
func TestNoGrantButTheHeldOperatorsChangesAStreamOnceStreamsAreOperatorMade(t *testing.T) {
	grants := grantTable(t)
	requireTheTableNamesEveryGrant(t, grants)
	var offenders []string
	for name, grant := range grants {
		if name == "Operator(held)" || name == "Topology()" {
			continue
		}
		for _, entry := range streamWriters(grant) {
			offenders = append(offenders, name+": "+entry)
		}
	}
	slices.Sort(offenders)
	require.Empty(t, offenders, "a grant but the held operator's and the topology service's makes, changes or removes a stream")
	require.NotEmpty(t, streamWriters(grants["Operator(held)"]), "the held operator changes no stream, so nothing can once streams are operator-made")

	before := grants["Topology()"]
	var declaredWrites, declaredReads []string
	for _, store := range topology.Declared() {
		stream := store.Name()
		declaredWrites = append(declaredWrites, "$JS.API.STREAM.CREATE."+stream, "$JS.API.STREAM.UPDATE."+stream, "$JS.API.STREAM.RESTORE."+stream)
		declaredReads = append(declaredReads, "$JS.API.STREAM.INFO."+stream)
		for _, consumer := range store.Consumers {
			durable := stream + "." + consumer.Config.Durable
			declaredReads = append(declaredReads, "$JS.API.CONSUMER.INFO."+durable, "$JS.API.CONSUMER.CREATE."+durable, "$JS.API.CONSUMER.CREATE."+durable+".>")
		}
	}
	require.ElementsMatch(t, declaredWrites, streamWriters(before), "before the cut Topology() writes other streams than the declared stores, or not each of them")
	after := natsgrant.ForCallout(before)
	require.Empty(t, streamWriters(after), "once streams are operator-made the topology service still makes, changes or removes a stream")
	require.Subset(t, after.Publish, append([]string{"$JS.API.INFO"}, declaredReads...),
		"once streams are operator-made the topology service lost a declared store's read or a declared consumer's call")

	t.Run("control: the reader", func(t *testing.T) {
		require.Equal(t, []string{"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.KV_envoy_interests"},
			streamWriters(natsgrant.Permissions{Publish: []string{
				"notifications.>",
				"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
				"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
				"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
				"$JS.API.STREAM.UPDATE.KV_envoy_interests",
				"$JS.API.STREAM.PURGE.KV_envoy_interests",
			}}))
	})
}

// ForCallout removes the stream configuration calls and nothing else, and returns lists of its
// own: a bucket's writer, which holds no stream call since the cut, keeps its reads, its key writes
// and its watchers' calls, and so does the measurement job's grant, which holds no stream call
// either; each is answered as it is. An entry the calls contain goes; a wildcard that reaches them
// and other subjects too stays, beside a deny of each call it reaches, so it still allows every
// other subject.
func TestForCalloutKeepsEveryOtherCall(t *testing.T) {
	for name, grant := range grantTable(t) {
		answered := natsgrant.ForCallout(grant)
		removed := streamConfigurationEntries(grant.Publish)
		kept := slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return slices.Contains(removed, entry) })
		require.Equal(t, kept, answered.Publish, "%s publish", name)
		require.Equal(t, grant.Subscribe, answered.Subscribe, "%s subscribe", name)
		require.Equal(t, grant.PublishDeny, answered.PublishDeny, "%s publish deny", name)
		require.Equal(t, grant.SubscribeDeny, answered.SubscribeDeny, "%s subscribe deny", name)
	}

	require.Equal(t, []string{
		"$JS.API.STREAM.INFO.KV_b",
		"$JS.API.DIRECT.GET.KV_b.>",
		"$JS.API.STREAM.MSG.GET.KV_b",
		"$KV.b.>",
		"$JS.API.CONSUMER.CREATE.KV_b.>",
		"$JS.API.CONSUMER.DELETE.KV_b.>",
		"$JS.FC.KV_b.>",
	}, natsgrant.ForCallout(natsgrant.Permissions{Publish: natsgrant.KVWrite("b")}).Publish)

	require.Equal(t, natsgrant.Measure(), natsgrant.ForCallout(natsgrant.Measure()), "the measurement job's grant holds a stream call to remove")

	wide := natsgrant.Permissions{
		Publish:     []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"},
		Subscribe:   []string{"_INBOX.>"},
		PublishDeny: []string{"$JS.API.STREAM.PURGE.X"},
	}
	answered := natsgrant.ForCallout(wide)
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">"}, answered.Publish)
	require.Equal(t, []string{"$JS.API.STREAM.PURGE.X", "$JS.API.STREAM.CREATE.>", "$JS.API.STREAM.UPDATE.>", "$JS.API.STREAM.DELETE.>", "$JS.API.STREAM.RESTORE.>"}, answered.PublishDeny)
	require.Empty(t, streamWriters(answered), "a wide entry still reaches a stream configuration call")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", ">"}, streamWriters(natsgrant.Permissions{Publish: answered.Publish}), "the control: without its deny list the wide entries reach the calls")
	require.Equal(t, []string{"$JS.API.>", "$JS.API.STREAM.*.X", "$JS.API.STREAM.INFO.X", ">", "$JS.API.STREAM.RESTORE.X"}, wide.Publish, "ForCallout changed the grant it was given")
	answered.Subscribe[0], answered.PublishDeny[0] = "changed", "changed"
	require.Equal(t, "_INBOX.>", wide.Subscribe[0], "ForCallout's subscribe list is the grant's own")
	require.Equal(t, "$JS.API.STREAM.PURGE.X", wide.PublishDeny[0], "ForCallout's deny list is the grant's own")
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// storeCalls are the three stream calls the held operator names by each store's exact backing
// stream: its info, its create and its update.
var storeCalls = []string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE"}

// wildcardStoreCalls are the entries of publish that reach the info, create, update or snapshot of
// some stream (natsserver.SubjectsCollide with $JS.API.<call>.*) and are not one exact call: a
// wildcard over the stream token, or wider.
func wildcardStoreCalls(publish []string) []string {
	var found []string
	for _, entry := range publish {
		for _, call := range [...]string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE", "STREAM.SNAPSHOT"} {
			if natsserver.SubjectsCollide(entry, "$JS.API."+call+".*") && strings.ContainsAny(entry, "*>") {
				found = append(found, entry)
				break
			}
		}
	}
	return found
}

// snapshotAck is a snapshot chunk's reply subject at nats-server's protocol depth:
// $JS.SNAPSHOT.ACK.<stream>.<snapshot id>.<chunk length>.<chunk index>
// (nats-server v2.15.3 server/jetstream_api.go:4945-5003). An entry ending in > after the stream
// admits it; one ending in * does not.
func snapshotAck(stream string) string {
	return "$JS.SNAPSHOT.ACK." + stream + ".snapshot-id.4096.0"
}

// The held operator names the info, create and update of every store topology.Declared() holds by
// its exact backing stream (topology.Store.Name: KV_<bucket> for a bucket, and an object store's
// OBJ_<store>, topology.ObjectStoreStream), ENVOY_CI_REVISIONS, KV_envoy_listener, ENVOY_MEASURE and
// KV_legion_tasks among them; it names the snapshot of every row the table marks for backup by its
// exact backing stream, ENVOY_CI_EVENTS among them, and acknowledges each chunk of it on the reply
// subject nats-server gives the chunk (snapshotAck); and no phase's list holds a wildcard that
// reaches a stream's info, create, update or snapshot. The controls are the reader: a wildcard over
// the stream token, or over the whole API, counts, and an exact call does not; and a chunk's reply
// subject, which an acknowledgement entry ending in > admits and one ending in * does not.
func TestTheHeldOperatorCoversEveryDeclaredStoreByExactName(t *testing.T) {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	var names, backedUp []string
	for _, store := range topology.Declared() {
		names = append(names, store.Name())
		for _, call := range storeCalls {
			require.Contains(t, held, "$JS.API."+call+"."+store.Name(), "the held operator does not name %s of %s exactly", call, store.Name())
		}
		if store.BackedUp {
			backedUp = append(backedUp, store.Name())
			require.Contains(t, held, "$JS.API.STREAM.SNAPSHOT."+store.Name(), "the held operator does not name the snapshot of %s, which the table marks for backup, exactly", store.Name())
			require.True(t, admits(held, snapshotAck(store.Name())), "the held operator does not acknowledge a chunk of a snapshot of %s on %s", store.Name(), snapshotAck(store.Name()))
		}
	}
	for _, want := range []string{"ENVOY_CI_REVISIONS", "KV_envoy_listener", "ENVOY_MEASURE", "KV_legion_tasks"} {
		require.Contains(t, names, want, "topology.Declared() does not hold %s", want)
	}
	require.Contains(t, backedUp, topology.CIEventsStream, "topology.Declared() does not mark %s for backup", topology.CIEventsStream)
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		require.Empty(t, wildcardStoreCalls(natsgrant.Operator(phase).Publish), "Operator(%s) reaches a stream's info, create, update or snapshot through a wildcard", phase)
	}
	require.Equal(t, "OBJ_evidence", topology.ObjectStoreStream("evidence"))
	t.Run("control: the reader", func(t *testing.T) {
		require.Equal(t, []string{"$JS.API.STREAM.UPDATE.*", "$JS.API.>", "$JS.API.STREAM.INFO.>", "$JS.API.STREAM.SNAPSHOT.*"}, wildcardStoreCalls([]string{
			"$JS.API.STREAM.UPDATE.*",
			"$JS.API.>",
			"$JS.API.STREAM.INFO.ENVOY_CI_REVISIONS",
			"$JS.API.STREAM.INFO.>",
			"$JS.API.STREAM.DELETE.*",
			"$JS.API.STREAM.SNAPSHOT.*",
			"$JS.API.STREAM.SNAPSHOT.ENVOY_CI_EVENTS",
		}))
		ack := snapshotAck(topology.CIEventsStream)
		require.True(t, admits([]string{"$JS.SNAPSHOT.ACK.ENVOY_CI_EVENTS.>"}, ack), "an acknowledgement entry ending in > does not admit %s", ack)
		require.False(t, admits([]string{"$JS.SNAPSHOT.ACK.ENVOY_CI_EVENTS.*"}, ack), "an acknowledgement entry ending in * admits %s", ack)
	})
}

// declaredBackingStreams are the backing streams of every declared store: topology.Declared()'s
// rows and the legacy stores the table does not hold yet (the notification stream, each listener
// bucket and the webhook redelivery bucket), each once.
func declaredBackingStreams() []string {
	var names []string
	for _, store := range topology.Declared() {
		names = append(names, store.Name())
	}
	legacy := []string{bus.Stream, "KV_" + bus.WebhookRedeliveryBucket}
	for _, bucket := range bus.ListenerBuckets() {
		legacy = append(legacy, "KV_"+bucket)
	}
	for _, name := range legacy {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// The held store boundary covers every declared store: held names the info, create and update of
// each declared backing stream exactly; released and prepare hold no stream create, update or
// snapshot of any stream and acknowledge no snapshot's chunk; held snapshots no row the table does
// not mark for backup but the Legion agent and DPoP proof buckets, protected buckets it snapshots
// and restores as it does the notification stream, and no stream the table does not declare, and
// acknowledges no chunk of such a snapshot; no phase reads a stored message (a stream message get,
// a direct get) but through released's read of the session consumers' records, which each phase
// keeps, and held's exact read-back of every copied bucket's barrier key; prepare reads the infos
// of ENVOY_CI_REVISIONS and KV_envoy_listener exactly, which released does not; and neither released
// nor prepare reads ENVOY_CI_EVENTS' info, which only held reads first.
func TestTheHeldStoreBoundaryCoversEveryDeclaredStore(t *testing.T) {
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld).Publish
	for _, name := range declaredBackingStreams() {
		for _, call := range storeCalls {
			require.Contains(t, held, "$JS.API."+call+"."+name, "the held operator does not name %s of the declared store %s", call, name)
		}
	}
	released := natsgrant.Operator(natsgrant.OperatorPhaseReleased).Publish
	prepare := natsgrant.Operator(natsgrant.OperatorPhasePrepare).Publish
	for phase, publish := range map[natsgrant.OperatorPhase][]string{natsgrant.OperatorPhaseReleased: released, natsgrant.OperatorPhasePrepare: prepare} {
		for _, entry := range publish {
			for _, call := range []string{"$JS.API.STREAM.CREATE.*", "$JS.API.STREAM.UPDATE.*", "$JS.API.STREAM.SNAPSHOT.*", "$JS.SNAPSHOT.ACK.>"} {
				require.False(t, natsserver.SubjectsCollide(entry, call), "Operator(%s) holds %q, which reaches %s", phase, entry, call)
			}
		}
		require.False(t, admits(publish, "$JS.API.STREAM.INFO.ENVOY_CI_EVENTS"), "Operator(%s) reads ENVOY_CI_EVENTS' info", phase)
	}
	protectedUnmarked := []string{"KV_legion_agents", "KV_envoy_dpop_proofs"}
	unmarked := []string{"ENVOY_UNDECLARED", "KV_envoy_undeclared", "OBJ_envoy_undeclared"}
	for _, store := range topology.Declared() {
		if !store.BackedUp && !slices.Contains(protectedUnmarked, store.Name()) {
			unmarked = append(unmarked, store.Name())
		}
	}
	require.Contains(t, unmarked, "ENVOY_CI_REVISIONS", "the walk of the table reached no row it does not mark for backup")
	forbiddenReach := func(publish []string) []string {
		var reached []string
		for _, name := range unmarked {
			for _, subject := range []string{"$JS.API.STREAM.SNAPSHOT." + name, snapshotAck(name)} {
				if admits(publish, subject) {
					reached = append(reached, subject)
				}
			}
		}
		return reached
	}
	require.Empty(t, forbiddenReach(held), "the held operator snapshots or acknowledges a stream outside its recovery boundary")
	t.Run("control: held snapshot widened to every stream", func(t *testing.T) {
		planted := append(slices.Clone(held), "$JS.API.STREAM.SNAPSHOT.*")
		var want []string
		for _, name := range unmarked {
			want = append(want, "$JS.API.STREAM.SNAPSHOT."+name)
		}
		require.ElementsMatch(t, want, forbiddenReach(planted), "the inventory must find every excess snapshot and no ACK")
	})
	const recordsRead = "$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers"
	for phase, publish := range map[natsgrant.OperatorPhase][]string{natsgrant.OperatorPhaseReleased: released, natsgrant.OperatorPhasePrepare: prepare, natsgrant.OperatorPhaseHeld: held} {
		var gets []string
		for _, entry := range publish {
			if natsserver.SubjectsCollide(entry, "$JS.API.STREAM.MSG.GET.*") || natsserver.SubjectsCollide(entry, "$JS.API.DIRECT.GET.>") {
				gets = append(gets, entry)
			}
		}
		want := []string{recordsRead}
		if phase == natsgrant.OperatorPhaseHeld {
			for _, bucket := range copiedBuckets {
				want = append(want, "$JS.API.STREAM.MSG.GET.KV_"+bucket)
			}
		}
		require.Equal(t, want, gets, "Operator(%s) reads stored messages outside the exact records and held barrier read-back entries", phase)
	}
	for _, info := range []string{"$JS.API.STREAM.INFO.ENVOY_CI_REVISIONS", "$JS.API.STREAM.INFO.KV_envoy_listener"} {
		require.Contains(t, prepare, info, "prepare does not read %s", info)
		require.NotContains(t, released, info, "released reads %s", info)
	}
}

// Only the sets whose processes write buckets through bus.KeyValue or publish through
// bus.Client.sendStored (every set built on listenerGrant: Listener, ListenerHost,
// WebhookListener, WebhookListenerHost, Edge, Dispatch, and Host), plus the read and operator sets
// that already list streams (Measure, JSRead, Operator(held)), publish $JS.API.STREAM.NAMES. No
// session-only, daemon, step-down, OSS Verify, probe, topology, backup or non-held operator set
// holds it.
func TestOnlyWritePathAndReadGrantsHoldStreamNames(t *testing.T) {
	for name, grant := range grantTable(t) {
		fn, _, _ := strings.Cut(name, "(")
		want := fn == "Listener" || fn == "ListenerHost" || fn == "WebhookListener" ||
			fn == "WebhookListenerHost" || fn == "Edge" || fn == "Dispatch" || fn == "Host" ||
			fn == "Measure" || fn == "JSRead" || name == "Operator(held)"
		require.Equal(t, want, admits(grant.Publish, streamNames), "%s publish reach of %s", name, streamNames)
	}
}
