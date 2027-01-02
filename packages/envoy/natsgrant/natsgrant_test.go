package natsgrant_test

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, into))
}

const streamNames = "$JS.API.STREAM.NAMES"

const mergeStatePurge = "$JS.API.STREAM.PURGE.KV_envoy_merge_state"

func allowsSomeOf(grant natsgrant.Permissions, pattern string) bool {
	for _, allow := range grant.Publish {
		meet, ok := natsgrant.SubjectsMeet(allow, pattern)
		if ok && !slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return natsserver.SubjectMatchesFilter(meet, deny) }) {
			return true
		}
	}
	return false
}

func TestEachStoreAGrantNamesIsAStoreOfTheLayout(t *testing.T) {
	t.Parallel()
	const infoOfTheRemovedPrivacyAnswer = "$JS.API.STREAM.INFO.KV_envoy_privacy_answer"
	stores := map[string]bool{}
	for _, step := range []natslayout.Step{natslayout.StepContainment, natslayout.StepNative} {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		require.NoError(t, err)
		for _, account := range layout.StoreAccounts() {
			for _, stream := range account.JetStream.Streams {
				stores[stream] = true
			}
		}
	}
	outside := map[string][]string{}
	for name, grant := range grantTable(t) {
		for _, entry := range grant.Publish {
			tokens := strings.Split(entry, ".")
			switch tokens[0] {
			case "$KV":
				tokens = []string{"KV_" + tokens[1]}
			case "$O":
				tokens = []string{"OBJ_" + tokens[1]}
			}
			if slices.ContainsFunc(tokens, func(token string) bool {
				return (strings.HasPrefix(token, "ENVOY_") || strings.HasPrefix(token, "KV_") || strings.HasPrefix(token, "OBJ_")) && !stores[token]
			}) {
				outside[name] = append(outside[name], entry)
			}
		}
	}
	require.Equal(t, map[string][]string{"Topology()": append([]string{infoOfTheRemovedPrivacyAnswer}, leftoverCalls()...)}, outside, "the rights on a store that no layout holds")
}

// The records of moves are read at their stream's leader by the six listener sets, Dispatch's
// and the read service's: each names the bucket in the two leader reads and in nothing else. The move
// tool's set writes the records. No other set that natsgrant builds names the bucket, Host's among
// them, although it is built on the grant the listeners' sets are built on. No entry of any set's
// publish, less its denies, reaches a write of a record, a direct get or another call on the stream,
// with a wildcard either, but for two: the sets that may ask for every stream's info can list the
// bucket's keys, and the operator that holds the writers can delete the stream.
// The sets that read them and share the ordinary inbox subscribe to the reads' own reply prefix;
// the edge listener, the read service and the move tool, each with an inbox of its own, and every
// other set do not.
func TestTheRecordsOfMovesAreReadByWhoGoesByThemAndWrittenByTheMoveToolAlone(t *testing.T) {
	const records = "$KV.envoy_transfers.>"
	reads := []string{"$JS.API.STREAM.INFO.KV_envoy_transfers", "$JS.API.STREAM.MSG.GET.KV_envoy_transfers"}
	require.Equal(t, reads, natsgrant.TransferReads())
	want := map[string][]string{
		"Listener(m)":            reads,
		"ListenerHost(m)":        reads,
		"WebhookListener(m)":     reads,
		"WebhookListenerHost(m)": reads,
		"Edge(m, PRIV)":          reads,
		"Dispatch(m)":            reads,
		"DispatchListener(m)":    reads,
		"CatchupStore()":         reads,
		"SessionMove()":          append([]string{records}, reads...),
	}
	grants, err := natsgrant.Grants("ses_a", []string{"m"}, []string{"PRIV"}, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	require.Contains(t, grants, "Host(m)")
	listsEveryStream := []string{"JSRead()", "Measure()"}
	deletesStreams := []string{"Operator(held)", "OperatorHeldIn(" + bus.Stream + ")"}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(want)), listsEveryStream, deletesStreams) {
		require.Contains(t, grants, name)
	}
	for name, grant := range grants {
		var named []string
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if strings.Contains(entry, "envoy_transfers") {
				named = append(named, entry)
			}
		}
		require.Equal(t, want[name], named, "%s's entries that name the records of moves", name)
		sharesItsInbox := want[name] != nil && slices.Contains(grant.Subscribe, "_INBOX.>")
		hears := slices.ContainsFunc(grant.Subscribe, func(entry string) bool {
			subject, _, _ := strings.Cut(entry, " ")
			_, meets := natsgrant.SubjectsMeet(subject, "_INBOX_envoy._transfers.>")
			return meets
		})
		require.Equal(t, sharesItsInbox, hears, "%s hears the answers about the records of moves", name)
		require.Equal(t, want[name] != nil || slices.Contains(listsEveryStream, name), allowsSomeOf(grant, reads[0]), "%s lists the records of moves", name)
		require.Equal(t, want[name] != nil, allowsSomeOf(grant, reads[1]), "%s reads the records of moves", name)
		require.Equal(t, name == "SessionMove()", allowsSomeOf(grant, records), "%s writes the records of moves", name)
		require.Equal(t, slices.Contains(deletesStreams, name), allowsSomeOf(grant, "$JS.API.STREAM.DELETE.KV_envoy_transfers"), "%s deletes the records of moves", name)
		for _, call := range []string{
			"$JS.API.DIRECT.GET.KV_envoy_transfers",
			"$JS.API.DIRECT.GET.KV_envoy_transfers.>",
			"$JS.API.CONSUMER.CREATE.KV_envoy_transfers.>",
			"$JS.API.CONSUMER.MSG.NEXT.KV_envoy_transfers.*",
			"$JS.API.STREAM.UPDATE.KV_envoy_transfers",
			"$JS.API.STREAM.PURGE.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.DELETE.KV_envoy_transfers",
		} {
			require.False(t, allowsSomeOf(grant, call), "%s publishes a subject of %s", name, call)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionMoveIsExactly(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$KV.envoy_transfers.>",
			"$JS.API.STREAM.INFO.KV_envoy_transfers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_transfers",
			"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
			"$JS.API.STREAM.INFO.KV_envoy_session_consumers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
			"$JS.API.STREAM.MSG.GET.KV_envoy_interests",
			"$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions",
			"envoy.catchup.v1.move_end.tool.*",
		},
		Subscribe: []string{"_INBOX_envoy._session_move.>"},
	}, natsgrant.SessionMove())
}

// If this test fails because it is brittle, delete it.
func TestOnlyTheListenerSetsPurgeTheMergeStateBucket(t *testing.T) {
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":            natsgrant.Listener("m", storeWords),
		"ListenerHost":        natsgrant.ListenerHost("m", storeWords),
		"WebhookListener":     natsgrant.WebhookListener("m", storeWords),
		"WebhookListenerHost": natsgrant.WebhookListenerHost("m", storeWords),
	} {
		require.Contains(t, grant.Publish, mergeStatePurge, "%s", name)
	}
	for name, grant := range map[string]natsgrant.Permissions{
		"Host":     natsgrant.Host("m"),
		"Dispatch": natsgrant.Dispatch("m", storeWords),
		"Edge":     edge(t, "m", "PRIV"),
	} {
		require.NotContains(t, grant.Publish, mergeStatePurge, "%s", name)
		require.Contains(t, grant.Publish, "$KV.envoy_merge_state.>", "%s writes the merge-state bucket", name)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheListenerWritesTheSelectionBucketAndCannotCreateIt(t *testing.T) {
	stream := "KV_" + consumernames.SessionBucket
	want := []string{"$JS.API.STREAM.MSG.GET." + stream, "$KV." + consumernames.SessionBucket + ".>"}
	for name, grant := range map[string]natsgrant.Permissions{
		"Listener":     natsgrant.Listener("example-host-a", storeWords),
		"ListenerHost": natsgrant.ListenerHost("example-host-a", storeWords),
	} {
		var held []string
		for _, entry := range grant.Publish {
			if strings.Contains(entry, stream) || strings.HasPrefix(entry, "$KV."+consumernames.SessionBucket+".") {
				held = append(held, entry)
			}
		}
		require.Equal(t, want, held, "%s's entries on the selection bucket", name)
	}
	require.Contains(t, natsgrant.KVWrite(consumernames.SessionBucket), "$JS.API.STREAM.CREATE."+stream)
	for _, refused := range []string{"$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream} {
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener":     natsgrant.Listener("example-host-a", storeWords),
			"ListenerHost": natsgrant.ListenerHost("example-host-a", storeWords),
			"Dispatch":     natsgrant.Dispatch("example-host-a", storeWords),
			"Host":         natsgrant.Host("example-host-a"),
		} {
			require.NotContains(t, grant.Publish, refused, "%s may create or update the selection bucket", name)
		}
	}
	require.NotContains(t, natsgrant.Dispatch("example-host-a", storeWords).Publish, "$KV."+consumernames.SessionBucket+".>")
	require.NotContains(t, natsgrant.Host("example-host-a").Publish, "$KV."+consumernames.SessionBucket+".>")
}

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
			ctx := testnats.Context(t)
			seed, public := testnats.User(t)
			server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(tc.grant)})
			adminConn := testnats.Connect(t, server.AdminURL)
			t.Cleanup(adminConn.Close)
			adminStore, err := consumernames.CreateSessionBucket(ctx, adminConn, bustest.ConnRequester{Conn: adminConn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone})
			require.NoError(t, err)
			_, err = adminStore.Write(ctx, "ses-measured", consumernames.Record{Current: "session~N", Start: 7}, 0)
			require.NoError(t, err)

			conn, err := testnats.ConnectSeed(t, server.URL(), seed, natsgo.CustomInboxPrefix("_INBOX_envoy_measure"))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			route := bustest.ConnRequester{Conn: conn}
			record, _, err := consumernames.NewKVStore(route).Read(ctx, "ses-measured")
			if !tc.reads {
				require.ErrorIs(t, err, bus.ErrPublishDenied, "the grant without the leader read")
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
				_, err := route.Request(ctx, &natsgo.Msg{Subject: subject, Data: []byte("{}")})
				require.ErrorIs(t, err, bus.ErrPublishDenied, "%s", subject)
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

func subscribes(t *testing.T, grant natsgrant.Permissions, subject string) bool {
	t.Helper()
	for _, entry := range slices.Concat(grant.Subscribe, grant.SubscribeDeny) {
		require.Len(t, strings.Fields(entry), 1, "subscribe entry %q carries a queue group", entry)
	}
	return admitsPlain(grant, subject)
}

func admitsPlain(grant natsgrant.Permissions, subject string) bool {
	plain := func(entries []string, matches func(subject, entry string) bool) bool {
		return slices.ContainsFunc(entries, func(entry string) bool {
			fields := strings.Fields(entry)
			return len(fields) == 1 && matches(subject, fields[0])
		})
	}
	return !plain(grant.SubscribeDeny, natsserver.SubjectsCollide) && plain(grant.Subscribe, natsserver.SubjectMatchesFilter)
}

func admits(entries []string, subject string) bool {
	return slices.ContainsFunc(entries, func(entry string) bool { return bus.SubjectContains(entry, subject) })
}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestProofFrontierGrantNamesOnlyTheConfiguredDispatchDurablesAndItsInbox(t *testing.T) {
	grant, err := natsgrant.ProofFrontier([]string{"EXAMPLE", "SECOND"})
	require.NoError(t, err)
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-EXAMPLE.notifications.dispatch.issue.EXAMPLE.>",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND",
			"$JS.ACK.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND.>",
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-SECOND.notifications.dispatch.issue.SECOND.>",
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

// If this test fails because it is brittle, delete it.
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

func TestStepDownPublishesOnlyTheLeaderStepDownsOfItsStores(t *testing.T) {
	want := []string{
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS.>",
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_MAILBOXES", "$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_MAILBOXES.>",
		"$JS.API.CONSUMER.LEADER.STEPDOWN.KV_envoy_fanout.>",
	}
	for _, stream := range []string{
		"ENVOY_ROLE_MAILBOXES", "ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3",
		"KV_envoy_role_leases", "KV_envoy_role_succession", "KV_envoy_role_outcomes", "KV_envoy_session_records",
		"KV_envoy_fanout", "KV_envoy_fanout_liveness",
	} {
		want = append(want, "$JS.API.STREAM.LEADER.STEPDOWN."+stream)
	}
	require.ElementsMatch(t, want, natsgrant.StepDown().Publish)
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestOSSVFindConsumersIsExactly(t *testing.T) {
	require.Equal(t, natsgrant.Permissions{
		Publish: []string{
			"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder",
			"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder",
		},
		Subscribe: []string{"_INBOX_ossv_find_consumers.>"},
	}, natsgrant.OSSVFindConsumers(), "OSSVFindConsumers()")
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

func topologyPublish(t *testing.T) []string {
	t.Helper()
	publish := []string{"$JS.API.INFO"}
	for _, store := range topology.Declared() {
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
	publish = append(publish, "$JS.API.STREAM.INFO.KV_envoy_privacy_answer")
	publish = append(publish, topologyLogCalls()...)
	return append(publish, leftoverCalls()...)
}

func leftoverCalls() []string {
	return []string{"$JS.API.STREAM.INFO.ENVOY_CI_REVISIONS", "$JS.API.STREAM.DELETE.ENVOY_CI_REVISIONS", "$JS.API.CONSUMER.INFO.ENVOY_CI_REVISIONS.dispatch-ci-revisions"}
}

func topologyLogCalls() []string {
	calls := []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"}
	for slice := range 8 {
		for _, reader := range []string{"fanout-log-", "fanout-oldlog-"} {
			durable := "ENVOY_NOTIFICATIONS." + reader + strconv.Itoa(slice)
			calls = append(calls, "$JS.API.CONSUMER.INFO."+durable, "$JS.API.CONSUMER.CREATE."+durable, "$JS.API.CONSUMER.CREATE."+durable+".>")
		}
	}
	return calls
}

// If this test fails because it is brittle, delete it.
func TestTheTopologyGrantChangesOnlyTheDeclaredStreamsAndTheLogAndDeletesOnlyTheLeftover(t *testing.T) {
	grant := natsgrant.Topology()
	require.Equal(t, "_INBOX_envoy._topology", natsgrant.TopologyInbox)
	require.Equal(t, topologyPublish(t), grant.Publish, "Topology() publish")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.UPDATE.KV_envoy_listener", "the walk of the table reached no bucket")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci.>", "the walk of the table reached no consumer")
	require.Contains(t, grant.Publish, "$JS.API.STREAM.CREATE.OBJ_envoy_intake_bodies")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-github.>")
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack.>")
	require.Equal(t, []string{"_INBOX_envoy._topology.>"}, grant.Subscribe, "Topology() subscribe")
	require.Empty(t, grant.PublishDeny, "Topology() publish deny")
	require.Empty(t, grant.SubscribeDeny, "Topology() subscribe deny")
	var log []string
	for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
		if strings.Contains(entry, "ENVOY_NOTIFICATIONS") {
			log = append(log, entry)
		}
	}
	require.Equal(t, topologyLogCalls(), log, "what Topology() may do on the notification stream")
	forbidden := []string{
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.KV_envoy_interests",
		"$JS.API.STREAM.CREATE.KV_envoy_interests",
		"$JS.API.STREAM.UPDATE.KV_envoy_interests",
		"$JS.API.STREAM.CREATE.KV_envoy_privacy_answer",
		"$JS.API.STREAM.UPDATE.KV_envoy_privacy_answer",
		"$JS.API.STREAM.INFO.ENVOY_UNDECLARED",
		"$JS.API.STREAM.CREATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.UPDATE.ENVOY_UNDECLARED",
		"$JS.API.STREAM.DELETE.*",
		"$JS.API.STREAM.PURGE.*",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.other.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.other.>",
		"$JS.API.CONSUMER.CREATE.OBJ_envoy_intake_bodies.>",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other",
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.other.>",
		"$JS.API.CONSUMER.DELETE.>",
		"$JS.API.CONSUMER.MSG.NEXT.>",
		"$JS.API.DIRECT.GET.>",
		"$JS.API.STREAM.MSG.GET.*",
		"notifications.>",
	}
	require.Equal(t, []string{"$JS.API.STREAM.DELETE.ENVOY_CI_REVISIONS collides with $JS.API.STREAM.DELETE.*"}, collisions(grant, forbidden),
		"Topology() publishes a subject past the declared stores and the leftover")
	requireTheWholeJetStreamAPICollides(t, forbidden)
}

// If this test fails because it is brittle, delete it.
func TestEveryReplyPrefixIsUnderTheReplyRoot(t *testing.T) {
	require.Equal(t, "_INBOX_envoy", natsgrant.ReplyRoot)
	export := natsgrant.ReplyRoot + ".>"
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	frontier, err := natsgrant.ProofFrontier([]string{"EXAMPLE"})
	require.NoError(t, err)
	wakes, err := natsgrant.WakeAdvisories(jetStreamWord, []string{"legion-go-EXAMPLE-wake"})
	require.NoError(t, err)
	rows := []struct {
		name         string
		grant        natsgrant.Permissions
		prefix       string
		transitional []string
	}{
		{"listener", natsgrant.Listener("m", storeWords), "", []string{"_INBOX.>"}},
		{"listener host", natsgrant.ListenerHost("m", storeWords), "", []string{"_INBOX.>"}},
		{"dispatch", natsgrant.Dispatch("m", storeWords), natsgrant.DispatchOutboxInbox("m"), []string{"_INBOX.>"}},
		{"host", natsgrant.Host("m"), "", []string{"_INBOX.>"}},
		{"daemon", natsgrant.Daemon(), "", []string{"_INBOX.>"}},
		{"session pattern", natsgrant.SessionPattern(), "", nil},
		{"session", session, "", nil},
		{"measure", natsgrant.Measure(), natsgrant.MeasureInbox, []string{"_INBOX_envoy_measure.>"}},
		{"jsread", natsgrant.JSRead(), "", []string{"_INBOX_legion_jsread.>"}},
		{"proof-frontier", frontier, "", []string{"_INBOX_proof_frontier.>"}},
		{"stepdown", natsgrant.StepDown(), "", []string{"_INBOX_envoy_stepdown.>"}},
		{"ossv-find", natsgrant.OSSVFind(), "", []string{"_INBOX_ossv_find.>"}},
		{"ossv-find-consumers", natsgrant.OSSVFindConsumers(), "", []string{"_INBOX_ossv_find_consumers.>"}},
		{"topology", natsgrant.Topology(), natsgrant.TopologyInbox, nil},
		{"operator", natsgrant.Operator(natsgrant.OperatorPhaseReleased), natsgrant.OperatorInbox, nil},
		{"intake receiver", natsgrant.IntakeReceiver(), bus.IntakeReceiverInbox, nil},
		{"broker-wake", natsgrant.BrokerWake(), bus.BrokerWakeInbox, nil},
		{"consumer-age", natsgrant.ConsumerAge(), natsgrant.ConsumerAgeInbox, nil},
		{"consumer-drill", natsgrant.ConsumerDrill(), natsgrant.ConsumerDrillInbox, nil},
		{"capture-read", natsgrant.CaptureRead(), natsgrant.CaptureReadInbox, nil},
		{"session-watch", natsgrant.SessionWatch(), natsgrant.SessionWatchInbox, nil},
		{"wake-advisories", wakes, "", []string{natslayout.WakeAdvisoriesInbox() + ".>"}},
		{"role-storage", natsgrant.RoleStorage(), natsgrant.RoleStorageInbox, nil},
		{"session-move", natsgrant.SessionMove(), natsgrant.SessionMoveInbox, nil},
		{"audit-drill", natsgrant.AuditDrill(), natsgrant.AuditDrillInbox, nil},
		{"audit-drill-control", natsgrant.AuditDrillControl(), natsgrant.AuditDrillControlInbox, nil},
		{"catchup-store", natsgrant.CatchupStore(), natsgrant.CatchupStoreInbox, nil},
		{"catchup-answer", natsgrant.CatchupAnswer(), natsgrant.CatchupAnswerInbox, nil},
		{"hold-census", natsgrant.HoldCensus(), natsgrant.HoldCensusInbox, nil},
		{"connection-cut", natsgrant.ConnectionCut(), natsgrant.ConnectionCutInbox, nil},
		{"fanout", natsgrant.Fanout(), natsgrant.FanoutInbox, nil},
		{"fanout-answer", natsgrant.FanoutAnswer(), "", nil},
		{"clickhouse", natsgrant.ClickHouse(), "", []string{"_INBOX.>"}},
		{"edge", edge(t, "m", "PRIV"), "", []string{"_INBOX_envoy_edge_m.>"}},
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
			require.True(t, admitsPlain(row.grant, subscription),
				"%s's grant does not admit its own inbox's subscription %q", row.name, subscription)
		})
	}
	t.Run("control: the edge's grant without its listing names the edge's prefix", func(t *testing.T) {
		require.Equal(t, []string{"_INBOX_envoy_edge_m.>"}, outsideTheRoot(edge(t, "m", "PRIV"), nil))
	})
}

func outsideTheRoot(grant natsgrant.Permissions, transitional []string) []string {
	var outside []string
	for _, entry := range grant.Subscribe {
		if strings.HasPrefix(entry, "_INBOX") && !strings.HasPrefix(entry, natsgrant.ReplyRoot+".") && !slices.Contains(transitional, entry) {
			outside = append(outside, entry)
		}
	}
	return outside
}

func edge(t *testing.T, machineID string, projects ...string) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Edge(machineID, projects)
	require.NoError(t, err, "Edge(%q, %v)", machineID, projects)
	return grant
}

// If this test fails because it is brittle, delete it.
func TestADottedEdgeMachineIDIsOneTokenInEachEdgeName(t *testing.T) {
	const id, spelled = "host.example.internal", "host%2Eexample%2Einternal"
	require.Equal(t, "_INBOX_envoy_edge_"+spelled, natsgrant.EdgeInboxPrefix(id))
	require.Equal(t, "notifications.envoy.relayreply."+spelled, natsgrant.EdgeRelayReplyPrefix(id))
	grant := edge(t, id, "PRIV")
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	require.Equal(t, []string{"_INBOX_envoy_edge_" + spelled + ".>", "notifications.envoy.deliver.*", "notifications.envoy.relayreply." + spelled + ".>"}, grant.Subscribe)
=======
	subscribed := []string{
		"_INBOX_envoy_edge_" + spelled + ".nuid",
		"notifications.envoy.deliver.ses_a",
		"notifications.envoy.relayreply." + spelled + ".nuid",
		"_INBOX_envoy._session_access_edge." + spelled + ".nuid",
		"envoy.dispatch.edge-controller-claim-reply." + spelled + ".r1",
		"envoy.controller-feed.intake-answers." + spelled + ".r1",
		"envoy.task.v1.ses_a",
		"envoy.task-offer.v1.PRIV.offer1",
		"envoy.task-offer-reply.v1.PRIV." + spelled + ".nonce1",
	}
	for _, subject := range subscribed {
		require.True(t, admitsPlain(grant, subject), "Edge(%q) does not subscribe %s", id, subject)
	}
	for _, entry := range grant.Subscribe {
		require.True(t, slices.ContainsFunc(subscribed, func(subject string) bool { return bus.SubjectContains(entry, subject) }),
			"Edge(%q) subscribes %q, which no subject above needs", id, entry)
	}
	for _, subject := range []string{
		"_INBOX_envoy_edge_host.example.internal.nuid",
		"notifications.envoy.relayreply.host.example.internal.nuid",
		"_INBOX_envoy._session_access_edge.host.example.internal.nuid",
		"envoy.dispatch.edge-controller-claim-reply.host.example.internal.r1",
		"envoy.controller-feed.intake-answers.host.example.internal.r1",
		"envoy.task-offer-reply.v1.PRIV.host.example.internal.nonce1",
		"envoy.task-offer-reply.v1.PRIV.m.nonce1",
		"envoy.task-offer.v1.OTHER.offer1",
	} {
		require.False(t, admitsPlain(grant, subject), "Edge(%q) subscribes %s", id, subject)
	}
	for _, subject := range []string{
		"dispatch.session-access.edge." + spelled + ".v1",
		"envoy.dispatch.edge-controller-claim.PRIV." + spelled,
		"envoy.dispatch.edge-controller-claim.state." + spelled,
		"envoy.controller-feed.intake.PRIV." + spelled,
	} {
		require.Contains(t, grant.Publish, subject)
	}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	require.Contains(t, grant.Publish, "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."+bus.ListenerDurable(id))
	require.Equal(t, "listener-"+spelled, bus.ListenerDurable(id))
	for _, plain := range []string{"m", "example-hub", "edge_a-1", "EDGE"} {
		require.Equal(t, "_INBOX_envoy_edge_"+plain, natsgrant.EdgeInboxPrefix(plain), "EdgeInboxPrefix(%q)", plain)
		require.Equal(t, "notifications.envoy.relayreply."+plain, natsgrant.EdgeRelayReplyPrefix(plain), "EdgeRelayReplyPrefix(%q)", plain)
	}
}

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

func TestTheEdgeGrantPublishesNothingOutsideItsLanes(t *testing.T) {
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("m", storeWords)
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
		"envoy.private.direct_send.origin.ses_a.msg.1",
		"notifications.envoy.relayreply",
		"notifications.envoy.refused_message_end",
		"notifications.envoy.refused_message_endx.ses_a",
		"notifications.envoy.refused_message_end.ses_a.extra",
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
		"notifications.envoy.refused_message_end.ses_a",
		"notifications.envoy.exceptions.notifications.role.PRIV.reviewer",
		"envoy.private.direct_send.handled.ses_a.msg.1.stream.15.event",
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

func TestTheReportSubjectIsAListenersAndAnEdgesForTheProjectsItServes(t *testing.T) {
	edge, listener := edge(t, "m", "PRIV"), natsgrant.Listener("m", storeWords)
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	require.True(t, admits(edge.Publish, bus.LegionReportSubject("PRIV")), "Edge does not publish its served project's report subject")
	require.False(t, admits(edge.Publish, bus.LegionReportSubject("INFRA")), "Edge publishes a report subject of a project it does not serve")
	for _, subject := range []string{bus.LegionReportSubject("PRIV"), bus.LegionReportSubject("INFRA")} {
		require.False(t, admits(session.Publish, subject), "Session publishes %s", subject)
		require.True(t, admits(listener.Publish, subject), "Listener does not publish %s, so the matcher finds nothing", subject)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheLastSeenRecordsAreGrantedInTheirOwnBucketAlone(t *testing.T) {
	require.Len(t, natsgrant.LastSeen(), 5)
	for _, id := range []string{"m", "example-hub"} {
		require.Len(t, natsgrant.ListenerState(id), 13, "ListenerState(%q)", id)
		for name, row := range map[string]struct {
			grant      natsgrant.Permissions
			configures bool
		}{
			"Listener":     {natsgrant.Listener(id, storeWords), true},
			"ListenerHost": {natsgrant.ListenerHost(id, storeWords), true},
			"Dispatch":     {natsgrant.Dispatch(id, storeWords), true},
			"Host":         {natsgrant.Host(id), false},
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

// A host user is shared with sessions, so only a dedicated listener user may provision the bucket.
// Removing ListenerState from a full grant is the control: no broader entry may cover its calls.
func TestEveryListenerGrantButTheEdgesAdmitsTheDeliveryLeasesCalls(t *testing.T) {
	stream, keys := "KV_"+bus.ListenerStateBucket, "$KV."+bus.ListenerStateBucket+"."
	bucketCalls := func(machineID string) []string {
		durable := bus.ListenerDurable(machineID)
		calls := []string{"$JS.API.STREAM.INFO." + stream}
		for _, key := range []string{
			bus.ListenerLeaseKey(machineID),
			bus.ListenerHandBackPrefix(durable) + "7",
			bus.ListenerStandbyPrefix(durable) + "0123456789abcdef",
			bus.ListenerLedgerPrefix(durable) + "0123456789abcdef0123456789abcdef.ses_a",
			bus.ListenerRenewalFailurePrefix(durable) + "0123456789abcdef0123456789abcdef",
		} {
			calls = append(calls, "$JS.API.DIRECT.GET."+stream+"."+keys+key, keys+key)
		}
		return calls
	}
	streamConfig := []string{"$JS.API.STREAM.CREATE." + stream, "$JS.API.STREAM.UPDATE." + stream}
	for _, id := range []string{"m", "example-hub", "host.example.internal", "example host"} {
		calls := append([]string{"$JS.API.INFO"}, bucketCalls(id)...)
		for name, grant := range map[string]natsgrant.Permissions{
			"Listener": natsgrant.Listener(id, storeWords), "ListenerHost": natsgrant.ListenerHost(id, storeWords),
			"WebhookListener": natsgrant.WebhookListener(id, storeWords), "WebhookListenerHost": natsgrant.WebhookListenerHost(id, storeWords),
			"Dispatch": natsgrant.Dispatch(id, storeWords), "Host": natsgrant.Host(id),
		} {
			for _, subject := range calls {
				require.True(t, admits(grant.Publish, subject), "%s(%q) does not publish %s", name, id, subject)
				require.False(t, admits(grant.PublishDeny, subject), "%s(%q) denies %s", name, id, subject)
			}
			require.True(t, admits(grant.Subscribe, "_INBOX.reply.1"), "%s(%q) does not subscribe the reply inboxes", name, id)
			for _, subject := range streamConfig {
				require.Equal(t, name != "Host", admits(grant.Publish, subject), "whether %s(%q) publishes %s", name, id, subject)
				require.False(t, admits(grant.PublishDeny, subject), "%s(%q) denies %s", name, id, subject)
			}
		}
	}
	for _, id := range []string{"m", "example-hub", "host.example.internal"} {
		edgeGrant, state := edge(t, id, "PRIV"), natsgrant.ListenerState(id)
		withoutState := natsgrant.Listener(id, storeWords)
		withoutState.Publish = slices.DeleteFunc(withoutState.Publish, func(entry string) bool { return slices.Contains(state, entry) })
		for _, subject := range append(bucketCalls(id), streamConfig...) {
			require.False(t, admits(edgeGrant.Publish, subject), "Edge(%q) publishes %s", id, subject)
			require.False(t, admits(withoutState.Publish, subject), "Listener(%q) without ListenerState still publishes %s", id, subject)
		}
	}
}

func TestTheRefusalRecordsAreGrantedInTheirOwnBucketForTheMachineAlone(t *testing.T) {
	const (
		info   = "$JS.API.STREAM.INFO.KV_envoy_refusals"
		create = "$JS.API.STREAM.CREATE.KV_envoy_refusals"
		update = "$JS.API.STREAM.UPDATE.KV_envoy_refusals"
		direct = "$JS.API.DIRECT.GET.KV_envoy_refusals."
		keys   = "$KV.envoy_refusals."
	)
	for _, machine := range []struct{ id, own, other string }{
		{"m", "listener-m", "listener-host/252Eexample/252Einternal"},
		{"host.example.internal", "listener-host/252Eexample/252Einternal", "listener-m"},
	} {
		own := keys + "refusal." + machine.own + ".digest.ses_a"
		other := keys + "refusal." + machine.other + ".digest.ses_a"
		for _, row := range []struct {
			name       string
			grant      natsgrant.Permissions
			records    bool
			configures bool
		}{
			{"Listener", natsgrant.Listener(machine.id, storeWords), true, true},
			{"ListenerHost", natsgrant.ListenerHost(machine.id, storeWords), true, true},
			{"WebhookListener", natsgrant.WebhookListener(machine.id, storeWords), true, true},
			{"WebhookListenerHost", natsgrant.WebhookListenerHost(machine.id, storeWords), true, true},
			{"Dispatch", natsgrant.Dispatch(machine.id, storeWords), true, true},
			{"Host", natsgrant.Host(machine.id), true, false},
			{"Edge", edge(t, machine.id, "PRIV"), false, false},
		} {
			for _, subject := range []string{info, own, direct + own} {
				require.Equal(t, row.records, admits(row.grant.Publish, subject), "%s(%q) publishing %s", row.name, machine.id, subject)
			}
			for _, subject := range []string{create, update} {
				require.Equal(t, row.configures, admits(row.grant.Publish, subject), "%s(%q) publishing %s", row.name, machine.id, subject)
			}
			for _, key := range []string{other, strings.TrimSuffix(own, ".ses_a"), own + ".extra"} {
				for _, subject := range []string{key, direct + key} {
					require.False(t, admits(row.grant.Publish, subject), "%s(%q) publishes %s", row.name, machine.id, subject)
				}
			}
			for _, subject := range []string{
				"$JS.API.STREAM.MSG.GET.KV_envoy_refusals",
				"$JS.API.CONSUMER.CREATE.KV_envoy_refusals.watch",
				"$JS.API.STREAM.PURGE.KV_envoy_refusals",
			} {
				require.False(t, admits(row.grant.Publish, subject), "%s(%q) publishes %s", row.name, machine.id, subject)
			}
		}
	}
}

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

// If this test fails because it is brittle, delete it.
func TestSessionGrantNamesOnlyItsOwnSession(t *testing.T) {
	grant, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_INBOX.*.ses_a.>", contracts.AgentStreamFramesSubject("ses_a"), "envoy.acp.ses_a.up.*"},
		Subscribe: []string{bus.DeliverSubject("ses_a"), contracts.AgentStreamControlSubject("ses_a"), "envoy.acp.ses_a.open", "envoy.acp.ses_a.down.*"},
	}, grant)
=======
	published := []string{"_INBOX.nuid.ses_a.r1", "agentstream.ses_a.frames"}
	subscribed := []string{"notifications.envoy.deliver.ses_a", "agentstream.ses_a.control", "envoy.task.v1.ses_a"}
	for _, subject := range published {
		require.True(t, publishes(grant, subject), "Session(ses_a) does not publish %s", subject)
	}
	for _, subject := range subscribed {
		require.True(t, admitsPlain(grant, subject), "Session(ses_a) does not subscribe %s", subject)
	}
	for _, side := range []struct {
		direction        string
		entries, needers []string
	}{{"publishes", grant.Publish, published}, {"subscribes", grant.Subscribe, subscribed}} {
		for _, entry := range side.entries {
			require.True(t, slices.ContainsFunc(side.needers, func(subject string) bool { return bus.SubjectContains(entry, subject) }),
				"Session(ses_a) %s %q, which no subject above needs", side.direction, entry)
		}
	}
	for _, subject := range []string{"_INBOX.nuid.ses_b.r1", "agentstream.ses_b.frames", "agentstream.ses_a.control"} {
		require.False(t, admits(grant.Publish, subject), "Session(ses_a) publishes %s", subject)
	}
	for _, subject := range []string{"notifications.envoy.deliver.ses_b", "agentstream.ses_b.control", "agentstream.ses_a.frames"} {
		require.False(t, admits(grant.Subscribe, subject), "Session(ses_a) subscribes %s", subject)
	}
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	require.Equal(t, bus.SessionReplies("ses_a"), grant.Publish[0])
	require.Equal(t, "_INBOX.>", natsgrant.SessionPattern().Publish[0], "the shared pattern keeps every reply inbox")
	require.False(t, admits(grant.Subscribe, "envoy.task.v1.ses_b"))
	require.False(t, admits(grant.Publish, "envoy.task.v1.ses_a"))
	require.False(t, admits(grant.Publish, "envoy.task-reply.v1.listener.nonce.ses_b.reply"))
	require.False(t, admits(grant.Subscribe, "envoy.task-offer.v1.PRIV.offer"))
	require.False(t, admits(grant.Subscribe, "envoy.task-offer-reply.v1.PRIV.listener.nonce"))
	for _, id := range []string{"a.b", "*", ">", "", "a b", "a\tb", "a\x00b", "a\xffb"} {
		_, err := natsgrant.Session(id)
		require.ErrorContains(t, err, strconv.Quote(id), "Session(%q)", id)
		require.False(t, natsgrant.SessionToken(id), "SessionToken(%q)", id)
	}
	require.True(t, natsgrant.SessionToken("ses_a"))
}

// Each grant reaches the exact-session task subjects its side of a task needs, and no other
// project's, machine's or session's: the hub offers and settles every project's tasks, an edge
// only its own projects' and its own replies, a session only its own wake, and the legacy shared
// host only the opaque wake.
func TestEachGrantReachesOnlyItsExactTaskSubjects(t *testing.T) {
	const (
		bucketInfo   = "$JS.API.STREAM.INFO.KV_envoy_exact_session_tasks"
		bucketGet    = "$JS.API.STREAM.MSG.GET.KV_envoy_exact_session_tasks"
		bucketCreate = "$JS.API.STREAM.CREATE.KV_envoy_exact_session_tasks"
		bucketDelete = "$JS.API.STREAM.DELETE.KV_envoy_exact_session_tasks"
		claimPRIV    = "$KV.envoy_exact_session_tasks.PRIV.0f3a"
		claimOTHER   = "$KV.envoy_exact_session_tasks.OTHER.0f3a"
		claimShared  = "$KV.envoy_exact_session_tasks._shared.0f3a"
		wakeA        = "envoy.task.v1.ses_a"
		wakeB        = "envoy.task.v1.ses_b"
		offerPRIV    = "envoy.task-offer.v1.PRIV.offer1"
		offerOTHER   = "envoy.task-offer.v1.OTHER.offer1"
		replyToM     = "envoy.task-offer-reply.v1.PRIV.m.nonce1"
		replyToHub   = "envoy.task-offer-reply.v1.PRIV.hub.nonce1"
		replyOTHER   = "envoy.task-offer-reply.v1.OTHER.m.nonce1"
	)
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	for _, row := range []struct {
		name                        string
		grant                       natsgrant.Permissions
		publish, refusedPublish     []string
		subscribe, refusedSubscribe []string
	}{
		{
			name:             "Listener(hub)",
			grant:            natsgrant.Listener("hub"),
			publish:          []string{wakeA, offerPRIV, offerOTHER, replyToM, bucketInfo, bucketGet, bucketCreate, claimPRIV, claimOTHER, claimShared},
			refusedPublish:   []string{bucketDelete},
			subscribe:        []string{offerPRIV, offerOTHER, replyToHub},
			refusedSubscribe: []string{replyToM, replyOTHER},
		},
		{
			name:             "Edge(m, PRIV)",
			grant:            edge(t, "m", "PRIV"),
			publish:          []string{wakeA, offerPRIV, replyToHub, bucketInfo, bucketGet, claimPRIV},
			refusedPublish:   []string{offerOTHER, replyOTHER, bucketCreate, bucketDelete, claimOTHER, claimShared},
			subscribe:        []string{wakeA, wakeB, offerPRIV, replyToM},
			refusedSubscribe: []string{offerOTHER, replyToHub, replyOTHER},
		},
		{
			name:             "Session(ses_a)",
			grant:            session,
			refusedPublish:   []string{wakeA, offerPRIV, replyToM, bucketInfo, bucketGet, claimPRIV, claimShared},
			subscribe:        []string{wakeA},
			refusedSubscribe: []string{wakeB, offerPRIV, replyToM},
		},
		{
			name:             "Host(legacy-host)",
			grant:            natsgrant.Host("legacy-host"),
			refusedPublish:   []string{offerPRIV, replyToM, bucketCreate, claimPRIV},
			subscribe:        []string{wakeA},
			refusedSubscribe: []string{offerPRIV, replyToM},
		},
	} {
		for _, subject := range row.publish {
			require.True(t, publishes(row.grant, subject), "%s does not publish %s", row.name, subject)
		}
		for _, subject := range row.refusedPublish {
			require.False(t, publishes(row.grant, subject), "%s publishes %s", row.name, subject)
		}
		for _, subject := range row.subscribe {
			require.True(t, admitsPlain(row.grant, subject), "%s does not subscribe %s", row.name, subject)
		}
		for _, subject := range row.refusedSubscribe {
			require.False(t, admitsPlain(row.grant, subject), "%s subscribes %s", row.name, subject)
		}
	}
}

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

func TestDispatchMachineIDIsAnIDWhoseOutboxInboxTheServerNamesAsItIs(t *testing.T) {
	for _, id := range []string{"dispatch-local", "host.example", `host\1`, "host/1", "hôte", "ci-repairs-b"} {
		require.Empty(t, natsgrant.DispatchMachineIDRefusal(id), "DispatchMachineIDRefusal(%q)", id)
	}
	const noToken = "holds a wildcard, a space or a control character"
	const misquoted = "holds a double quote, a character that does not print or a byte that is not UTF-8, so the outbox could not read the server's refusal of its inbox"
	for _, row := range []struct {
		id, refusal string
		token       bool
	}{
		{id: "", refusal: "is empty"},
		{id: "a b", refusal: noToken},
		{id: "a*", refusal: noToken},
		{id: "a>", refusal: noToken},
		{id: "a\tb", refusal: noToken},
		{id: "a\x00b", refusal: noToken},
		{id: "host%2e1", refusal: "holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names", token: true},
		{id: strings.Repeat("a", 250), refusal: "makes the durable name listener-<id> 259 bytes long, over NATS's 255-byte limit for a consumer name", token: true},
		{id: "ci-repairs", refusal: "makes the durable name listener-ci-repairs, which the CI repair reader owns", token: true},
		{id: `host"1`, refusal: misquoted, token: true},
		{id: "host\u200b1", refusal: misquoted, token: true},
		{id: "host\xff1", refusal: misquoted, token: true},
	} {
		t.Run(strconv.Quote(row.id), func(t *testing.T) {
			require.Equal(t, row.token, natsgrant.MachineIDToken(row.id), "MachineIDToken(%q)", row.id)
			require.Equal(t, row.refusal, natsgrant.DispatchMachineIDRefusal(row.id), "DispatchMachineIDRefusal(%q)", row.id)
		})
	}
}

// If this test fails because it is brittle, delete it.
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
		want := map[string][]string{
			"HoldCensus()":    {"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "$SYS.REQ.SERVER.*.KICK"},
			"ConnectionCut()": {"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.*.KICK"},
			"RoleService()":   {"$SYS.REQ.USER.INFO"},
			"RoleStorage()":   {"$SYS.REQ.USER.INFO"},
			"CatchupAnswer()": {"$SYS.REQ.USER.INFO"},
			"Fanout()":        {"$SYS.REQ.USER.INFO"},
		}[name]
		var system []string
		for _, entry := range slices.Concat(grant.Publish, grant.Subscribe) {
			if _, names := natsgrant.NamesSystemSubject(natsgrant.Permissions{Publish: []string{entry}}); names {
				system = append(system, entry)
			}
		}
		require.Equal(t, want, system, name)
		_, found := natsgrant.NamesSystemSubject(grant)
		require.Equal(t, name == "HoldCensus()" || name == "ConnectionCut()", found, name)
	}
	require.Equal(t, []string{natsgrant.HoldCensusInbox + ".>"}, grants["HoldCensus()"].Subscribe)
	for name, widened := range map[string]natsgrant.Permissions{"RoleStorage()": natsgrant.RoleStorage(), "CatchupAnswer()": natsgrant.CatchupAnswer(), "Fanout()": natsgrant.Fanout()} {
		widened.Publish = append(widened.Publish, "$SYS.REQ.SERVER.PING.CONNZ")
		_, found := natsgrant.NamesSystemSubject(widened)
		require.True(t, found, "%s with another system request passes", name)
	}
	_, found := natsgrant.NamesSystemSubject(natsgrant.FamilyDeny(natsgrant.RoleStorage(), natsgrant.FamilyGrantRoleStorage))
	require.False(t, found, "the role storage grant with the denies of its hub is refused")
	loosened := natsgrant.RoleStorage()
	loosened.PublishDeny = nil
	_, found = natsgrant.NamesSystemSubject(loosened)
	require.True(t, found, "the role storage grant without its deny passes")
}

// Not parallel: testing.AllocsPerRun counts each value that the process makes.
func TestALoginThatNamesNoSystemSubjectBuildsNoOtherGrant(t *testing.T) {
	session, err := natsgrant.Session("01a294ea-93f5-736f-bfff-c003ea7fcb8f")
	if err != nil {
		t.Fatal(err)
	}
	entries := float64(len(session.Publish) + len(session.Subscribe))
	if made := testing.AllocsPerRun(100, func() { natsgrant.NamesSystemSubject(session) }); made > entries {
		t.Errorf("the guard makes %.0f values for a session's %.0f rights; want one for each at most, since each sign-in passes it", made, entries)
	}
}

var tableProjects = []string{"PRIV"}

var storeWords = natslayout.StoreAccountWords()

var jetStreamWord = natslayout.AccountWord(natslayout.JetStreamAccount)

const tableDaemonAccount = "system:serviceaccount:example:daemon-priv"

func grantTable(t *testing.T) map[string]natsgrant.Permissions {
	t.Helper()
	grants, err := natsgrant.Grants("ses_a", []string{"example-host-a", "example-dispatch", "example-hub"}, tableProjects, storeWords, jetStreamWord, tableDaemonAccount)
	require.NoError(t, err)
	return grants
}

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

func listenerStreamOwners() []string {
	var names []string
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch", "DispatchListener"} {
			names = append(names, grant+"("+id+")")
		}
	}
	return names
}

// A grant that holds the create or the update of a stream outside topology.Declared() can give
// that stream a configuration whose source is a declared stream, ENVOY_CI_EVENTS among them, and
// read the copies through any read of that stream it holds (the comment on natsgrant.Measure).
// This indirect read stays open until the production cut. This inventory names, for each row of
// grantTable that holds such a call (undeclaredStreamChanges), the cut that removes stream creates
// and updates from serving grants in production and in the grant table. The held operator keeps
// those calls: after the cut it alone makes and changes such a stream, inside a writer hold that
// refuses every other client. Topology() keeps its stream calls too. Of these it holds the log's update
// alone, for the lanes that it adds, and it reads no message of any stream. Host() holds none at all
// (TestOnlyAStreamsOwnersMayCreateUpdateOrRestoreIt). So a grant that gains such a call, or one that
// loses its last, fails here, naming it. It asserts no read: whether a read through such a source
// succeeds is no claim of it. The control is the reader itself: a wildcard over the JetStream API or
// over the stream token, and an undeclared stream's name, count; a declared stream's create, a
// stream's info, a consumer's create and an entry a deny covers whole do not.
// If this test fails because it is brittle, delete it.
func TestEachGrantThatCanSourceADeclaredStreamNamesTheCutThatRemovesIt(t *testing.T) {
	var declared []string
	for _, store := range topology.Declared() {
		declared = append(declared, store.Name())
	}
	require.Contains(t, declared, "ENVOY_CI_EVENTS")
	const (
		cut  = "dispatch://INFRA-8495's cut in production; dispatch://INFRA-7052's task s-grant-cut in natsgrant"
		kept = "no cut: after it the held operator alone makes and changes such a stream, inside a writer hold, and R7 excepts it"
		job  = "no cut: the topology Job adds lanes to the log and reads no message"
	)
	want := map[string]string{"Operator(held)": kept, "OperatorHeldIn(ENVOY_NOTIFICATIONS)": kept, "Topology()": job}
	for _, name := range listenerStreamOwners() {
		want[name] = cut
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
	require.Equal(t, []string{"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"}, got["Topology()"], "what Topology() creates or updates outside topology.Declared()")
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
				"$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS",
				"$JS.API.STREAM.INFO.*",
				"$JS.API.CONSUMER.CREATE.>",
			}}, declared))
		require.Empty(t, undeclaredStreamChanges(natsgrant.Permissions{
			Publish:     []string{"$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS"},
			PublishDeny: []string{"$JS.API.STREAM.>"},
		}, declared))
	})
}

var copiedBuckets = []string{"envoy_interests", "envoy_roles", "envoy_sessions", "envoy_known_sessions", "envoy_ci_state"}

func operatorReleased() []string {
	publish := []string{
		"$JS.API.INFO",
		"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.INFO.ENVOY_CI_COPIES",
		"$JS.API.CONSUMER.INFO.ENVOY_CI_COPIES.dispatch-ci",
		"$JS.API.STREAM.INFO.KV_envoy_session_consumers",
	}
	for _, b := range copiedBuckets {
		publish = append(publish, "$JS.API.STREAM.INFO.KV_"+b)
	}
	return append(publish,
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_MAILBOXES",
		"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS",
		"$JS.API.STREAM.MSG.GET.ENVOY_MAILBOXES",
		"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.sign.*",
		"$KV.envoy_fanout.sign.*",
		"envoy.catchup.v1.report.operator",
		"envoy.catchup.v1.give_again.operator",
		"envoy.catchup.v1.set_place.operator",
		"$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers",
		"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.ENVOY_MEASURE",
	)
}

func operatorPrepare() []string {
	return append(operatorReleased(),
		"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*",
		"$JS.API.STREAM.INFO.KV_legion_agents",
		"$JS.API.STREAM.INFO.KV_envoy_dpop_proofs",
		"$JS.API.STREAM.INFO.KV_envoy_webhook_redelivery",
	)
}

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
		"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES",
		"$JS.API.STREAM.PURGE.ENVOY_CI_COPIES",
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
		"notifications.envoy.hold.barrier",
		"notifications.envoy.mailbox.hold.barrier",
		"notifications.envoy.mailbox.role.hold.barrier",
		"notifications.envoy.agentinput.cut",
		"$KV.envoy_role_leases.accounts.moved",
	)
}

// If this test fails because it is brittle, delete it.
func TestOperatorIsExactly(t *testing.T) {
	inbox := []string{"_INBOX_envoy._operator.>"}
	withoutSigns := func(publish []string) []string {
		return slices.DeleteFunc(publish, func(call string) bool { return call == "$KV.envoy_fanout.sign.*" })
	}
	for phase, want := range map[natsgrant.OperatorPhase][]string{
		natsgrant.OperatorPhaseReleased: append(operatorReleased(), roleServiceStoreDeletes()...),
		natsgrant.OperatorPhasePrepare:  append(operatorPrepare(), roleServiceStoreDeletes()...),
		natsgrant.OperatorPhaseHeld:     operatorHeld(),
		"paused":                        withoutSigns(operatorReleased()),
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
	require.Equal(t, natsgrant.Permissions{Publish: withoutSigns(operatorPrepare()), Subscribe: inbox}, natsgrant.HeldClientsOperator())
	require.Equal(t, natsgrant.Permissions{
		Publish:   []string{"_ENVOY_HOLD_PROBE.none"},
		Subscribe: []string{"_ENVOY_HOLD_PROBE.none"},
	}, natsgrant.HoldProbe())
	require.Equal(t, "_INBOX_envoy._operator", natsgrant.OperatorInbox)
	require.Equal(t, "ENVOY_HOLD_BARRIER", natsgrant.HoldBarrierStream)
}

var streamConfigurationCalls = []string{
	"$JS.API.STREAM.CREATE.>",
	"$JS.API.STREAM.UPDATE.>",
	"$JS.API.STREAM.DELETE.>",
	"$JS.API.STREAM.RESTORE.>",
}

func streamConfigurationEntries(publish []string) []string {
	return streamWriters(natsgrant.Permissions{Publish: publish})
}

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

func TestForCalloutLeavesNoStreamCallButTheDrillsDelete(t *testing.T) {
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
	require.Equal(t, []string{
		"AuditDrill(): $JS.API.STREAM.DELETE.audit/drill",
		"AuditDrillControl(): $JS.API.STREAM.DELETE.audit/drill",
	}, offenders, "the grants that hold a stream create, update, delete or restore once ForCallout narrowed them")
}

func TestForCalloutKeepsEveryOtherCall(t *testing.T) {
	for name, grant := range grantTable(t) {
		answered := natsgrant.ForCallout(grant)
		removed := slices.DeleteFunc(streamConfigurationEntries(grant.Publish), func(entry string) bool {
			return entry == "$JS.API.STREAM.DELETE.audit/drill"
		})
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

func TestOnlyWritePathAndReadGrantsHoldStreamNames(t *testing.T) {
	for name, grant := range grantTable(t) {
		fn, _, _ := strings.Cut(name, "(")
		want := fn == "Listener" || fn == "ListenerHost" || fn == "WebhookListener" ||
			fn == "WebhookListenerHost" || fn == "Edge" || fn == "Dispatch" || fn == "DispatchListener" || fn == "Host" ||
			fn == "Measure" || fn == "JSRead" || name == "Operator(held)" || fn == "OperatorHeldIn"
		require.Equal(t, want, admits(grant.Publish, streamNames), "%s publish reach of %s", name, streamNames)
	}
}
