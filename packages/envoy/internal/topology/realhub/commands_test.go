package realhub_test

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// madeLines are the changes an initial fixed-mode apply must report, in table order.
var madeLines = []string{
	"made stream ENVOY_CI_REVISIONS",
	"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
	"made stream KV_envoy_listener",
	"made stream ENVOY_MEASURE",
	"made stream KV_legion_tasks",
	"made stream ENVOY_CI_EVENTS",
	"made consumer clickhouse-ci on stream ENVOY_CI_EVENTS",
	"made stream ENVOY_INTAKE_DELIVERIES",
	"made consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES",
	"made consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES",
	"made stream OBJ_envoy_intake_bodies",
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// madeLines are the five items an initial fixed-mode apply must report, in table order.
var madeLines = []string{
	"made stream ENVOY_CI_REVISIONS",
	"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
	"made stream KV_envoy_listener",
	"made stream ENVOY_MEASURE",
	"made stream KV_legion_tasks",
=======
// madeLines names every item an apply creates in the selected naming mode.
func madeLines(fresh bool) []string {
	var lines []string
	for _, row := range topology.Declared() {
		lines = append(lines, "made stream "+row.Name())
		for _, consumer := range row.Consumers {
			if fresh && row.Name() == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
			}
			lines = append(lines, "made consumer "+consumer.Config.Durable+" on stream "+row.Name())
		}
	}
	return lines
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

const owedLine = "consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch"

func TestTopologyCommandsOnARealHub(t *testing.T) {
	// Not parallel: the ordered cases share cluster state.
	bin := binaries{
		server:  bazelBinary(t, "nats-server", *serverPath),
		infra:   bazelBinary(t, "envoy-infra", *infraPath),
		callout: bazelBinary(t, "calloutd", *calloutPath),
	}
	version := runCommand(t, bin.server, []string{"--version"}, cleanEnvironment(), nil)
	version.want(t, 0, "nats-server: v2.15.4")
	// The operator-made case and its control exist only where calloutd takes
	// -streams-operator-made. This test holds neither, so it fails where the calloutd it was given
	// takes that flag, and the change that brings the flag adds both.
	t.Run("step_10_owed_where_calloutd_takes_streams_operator_made", func(t *testing.T) {
		if slices.Contains(calloutFlags(t, bin.callout), "streams-operator-made") {
			t.Fatal("calloutd takes -streams-operator-made, so case (10) of rev-v-surface and its control are cases of this test, and both are missing")
		}
		t.Log("calloutd takes no -streams-operator-made, so case (10) of rev-v-surface and its control are no cases")
	})

	t.Run("fixed_steps_01_to_07", func(t *testing.T) {
		h := newHub(t, bin, false)
		h.startCallout(t, false)
		for _, step := range []struct {
			name string
			run  func(*testing.T, *hub)
		}{
			{"step_01_apply_check_idempotent", stepApplyCheck},
			{"step_02_read_declared_settings", stepDeclaredSettings},
			{"step_03_repair_and_refuse_destructive_drift", stepDrift},
			{"step_04_keep_pull_ack_and_isolate_replies", stepRevisions},
			{"step_05_refuse_serving_services", stepIsolation},
			{"step_06_bound_unlisted_admission", stepUnlisted},
			{"step_07_retry_transient_admission", stepAdmissionRecovers},
		} {
			if !t.Run(step.name, func(t *testing.T) { step.run(t, h) }) {
				t.Fatal("a shared-cluster step failed; its state cannot be used by the next step")
			}
		}
	})
	t.Run("seeded_steps_08_to_09", func(t *testing.T) {
		h := newHub(t, bin, false)
		h.startCallout(t, false)
		if !t.Run("step_08_apply_and_check_as_seeded_user", func(t *testing.T) {
			h.topology(t, "apply", user("topology"), "").want(t, 0, madeLines(false)...)
			h.settle(t, true)
			h.topology(t, "check", user("topology"), "").want(t, 0)
		}) {
			t.Fatal("seeded apply failed")
		}
		t.Run("step_09_refuse_other_stream_update", func(t *testing.T) {
			admin := h.open(t, user("admin"))
			const other = "ENVOY_UNDECLARED"
			var stream nats.StreamInfo
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			admin.api(t, jsAPI+"STREAM.CREATE."+bus.Stream, nats.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamSubjects(), Storage: nats.FileStorage, Replicas: 3,
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
			admin.api(t, jsAPI+"STREAM.CREATE."+bus.Stream, nats.StreamConfig{
				Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3,
=======
			admin.api(t, jsAPI+"STREAM.CREATE."+other, nats.StreamConfig{
				Name: other, Subjects: []string{"undeclared.>"}, Storage: nats.FileStorage, Replicas: 3,
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			}, &stream)
			stream.Config.MaxMsgs = 1
			h.open(t, service("topology")).refused(t, jsAPI+"STREAM.UPDATE."+other, stream.Config)
		})
	})
	t.Run("step_11_fresh_names_and_invalid_mode", func(t *testing.T) {
		h := newHub(t, bin, false)
		h.startCallout(t, false)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		fixedOnly := slices.Delete(slices.Clone(madeLines), 1, 2)
		h.topology(t, "apply", service("topology"), "fresh").want(t, 0, fixedOnly...)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		h.topology(t, "apply", service("topology"), "fresh").want(t, 0,
			madeLines[0], madeLines[2], madeLines[3], madeLines[4])
=======
		h.topology(t, "apply", service("topology"), "fresh").want(t, 0, madeLines(true)...)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		h.settle(t, false)
		h.topology(t, "check", service("topology"), "fresh").want(t, 0, owedLine)
		require.Empty(t, h.consumerNames(t))
		invalid := h.topology(t, "check", service("topology"), "Fresh")
		invalid.want(t, 2)
		require.Contains(t, invalid.stderr, "ENVOY_CONSUMER_NAMES")
		require.Contains(t, invalid.stderr, `"Fresh"`)
	})
	// The apply's three-copy creates come right after member i's route pools register again on
	// its peers, while each holds i's record with no statistics until i's next STATSZ
	// (internal/topology's IsMomentary). Each peer holds the larger of the two pool sizes
	// (effectivePoolSize, server/route.go:2196 of v2.15.4), so 4, against nats-server's default of 3
	// (DEFAULT_ROUTE_POOL_SIZE). A forcing stops i right then, so i sends no STATSZ and the meta
	// leader answers "peer offline" for as long as i stays stopped, and continues i hold after
	// apply's first such answer: apply is taken only by waiting on that answer the whole hold. i's
	// election timer, 4 to 9 s (minElectionTimeoutDefault and maxElectionTimeoutDefault,
	// server/raft.go), runs out while it is stopped, so as it continues it can call an election,
	// which the hub answers as "temporarily unavailable" until a leader is chosen; apply waits on
	// that answer too. i is never the meta leader, and apply connects through the other two members
	// alone. A STATSZ of i that reaches the meta leader between the reset and the stop leaves apply
	// no 10005 answer to meet: that forcing missed and decides nothing, and a later forcing, each on
	// a fresh hub, decides instead.
	t.Run("step_12_apply_waits_while_a_peers_route_pool_registers_again", func(t *testing.T) {
		const poolSize, hold, offline = 4, 15 * time.Second, "peer offline (status 400, error code 10005)"
		end, bounded := testwait.GiveUpAt(t)
		took := false
		for forcing := 1; !took; forcing++ {
			if bounded && !time.Now().Before(end) {
				t.Fatalf("no forcing took before the test's deadline; %d missed", forcing-1)
			}
			passed := t.Run(fmt.Sprintf("forcing_%d", forcing), func(t *testing.T) {
				h := newHub(t, bin, false)
				i := h.follower(t)
				h.reloadPoolSize(t, i, poolSize)
				continueAfter := h.stop(t, i)
				require.NotEqual(t, fmt.Sprintf("n%d", i+1), h.metaLeader(t, (i+1)%len(h.monitors)), "member n%d leads after its reload", i+1)
				var answered time.Time
				applied := h.topologyThrough(t, slices.Delete(slices.Clone(h.urls), i, i+1), func(line string) {
					if answered.IsZero() && strings.Contains(line, offline+"; applying again until") {
						answered = time.Now()
						continueAfter(hold)
					}
				}, "apply", user("topology"), "")
				waited := time.Since(answered)
				if !strings.Contains(applied.stderr, "error code 10005)") {
					t.Logf("forcing %d missed: apply met no 10005 answer and exited %d, as when member n%d's STATSZ reaches the meta leader between the reset and the stop", forcing, applied.exit, i+1)
					applied.want(t, 0, madeLines...)
					return
				}
				took = true
				applied.want(t, 0, madeLines...)
				require.False(t, answered.IsZero(), "apply logged no wait on its peer-offline answer")
				require.GreaterOrEqual(t, waited, hold, "apply was taken %s after its first peer-offline answer, before member n%d continued", waited, i+1)
			})
			if !passed {
				return
			}
		}
	})

	for _, control := range []struct {
		name string
		run  func(*testing.T, binaries)
	}{
		{"control_01_no_topology_entry", controlNoTopology},
		{"control_05_admin_reads", controlAdminReads},
		{"control_05_direct_get", controlDirectGet},
		{"control_04_no_consumer", controlNoConsumer},
		{"control_05_admin_delete", controlAdminDelete},
		{"control_08_seed_without_consumer_create", controlSeedWithoutCreate},
		{"control_11_fixed_names", controlFixedNames},
	} {
		t.Run(control.name, func(t *testing.T) { control.run(t, bin) })
	}
}

func stepApplyCheck(t *testing.T, h *hub) {
	h.initialApply(t)
	h.topology(t, "check", service("topology"), "").want(t, 0)
	h.topology(t, "apply", service("topology"), "").want(t, 0)
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// The legacy streams remain readable as jsread. Intake's settings must be inspected as admin,
// not by making the serving grants broader. Read only the two measured byte limits from the table.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// stepDeclaredSettings reads, as the jsread service, the four streams and the one durable by their
// names, and requires their settings. Those settings are literals here, not values read from
// topology.Declared(), so a declaration that drifts from them fails this step. Only the revisions
// stream's byte limit is the declared value, since it is sized from measured readings in
// topology/testdata/revisions-measured.json. topology.Declared() must name exactly these four
// streams and this one durable, so a table that grows or shrinks fails here too.
=======
// stepDeclaredSettings checks the whole canonical inventory and every declared store, then pins
// the original stores' settings independently. The task bucket now has the canonical byte bound.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func stepDeclaredSettings(t *testing.T, h *hub) {
	var declared []string
	durables := map[string][]string{}
	var revisionsBytes, ciEventsBytes int64
	for _, row := range topology.Declared() {
		declared = append(declared, row.Name())
		for _, consumer := range row.Consumers {
			durables[row.Name()] = append(durables[row.Name()], consumer.Config.Durable)
		}
		if row.Name() == "ENVOY_CI_REVISIONS" {
			revisionsBytes = row.Config().MaxBytes
		}
		if row.Name() == "ENVOY_CI_EVENTS" {
			ciEventsBytes = row.Config().MaxBytes
		}
	}
	streams := []struct {
		name string
		want func(*testing.T, nats.StreamConfig)
	}{
		{"ENVOY_CI_REVISIONS", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.ci.revisions.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.InterestPolicy, got.Retention, "retention")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Zero(t, got.MaxAge, "age limit")
			require.Equal(t, 2*time.Minute, got.Duplicates, "duplicate window")
			require.Equal(t, revisionsBytes, got.MaxBytes, "byte limit declared at the head")
			require.Contains(t, got.Metadata, "envoy.topology.version", "metadata keys")
			require.Contains(t, got.Metadata, "envoy.topology.inputs", "metadata keys")
			require.Equal(t, topology.Version, got.Metadata["envoy.topology.version"], "metadata envoy.topology.version")
			require.NotEmpty(t, got.Metadata["envoy.topology.inputs"], "metadata envoy.topology.inputs")
		}},
		{"KV_envoy_listener", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_listener.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 20*time.Minute, got.MaxAge, "age")
		}},
		{"ENVOY_MEASURE", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy-measure.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, int64(1<<20), got.MaxBytes, "byte limit")
		}},
		{"KV_legion_tasks", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.legion_tasks.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, int64(64<<20), got.MaxBytes, "byte limit")
		}},
		{"ENVOY_CI_EVENTS", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"notifications.ci.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, nats.DiscardOld, got.Discard, "discard policy")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age limit")
			require.Equal(t, 2*time.Minute, got.Duplicates, "duplicate window")
			require.Equal(t, ciEventsBytes, got.MaxBytes, "byte limit declared at the head")
		}},
		{intakeStream, func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.intake.deliveries.github.>", "envoy.intake.deliveries.slack.>", "envoy.intake.deliveries.fence"}, got.Subjects)
			require.Equal(t, nats.InterestPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Zero(t, got.MaxAge)
			require.Equal(t, 2*time.Minute, got.Duplicates)
			require.EqualValues(t, 27<<30, got.MaxBytes)
			require.EqualValues(t, 1_600_000, got.MaxMsgs)
			require.EqualValues(t, 1<<20, got.MaxMsgSize)
		}},
		{bodyStream, func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.True(t, got.AllowRollup)
			require.True(t, got.AllowDirect)
			require.Zero(t, got.MaxAge)
			require.EqualValues(t, 3181<<20, got.MaxBytes)
		}},
	}
	var names []string
	for _, stream := range streams {
		names = append(names, stream.name)
	}
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	require.ElementsMatch(t, names, declared, "the streams topology.Declared() names")
	require.Equal(t, map[string][]string{
		"ENVOY_CI_REVISIONS": {"dispatch-ci-revisions"}, "ENVOY_CI_EVENTS": {"clickhouse-ci"},
		intakeStream: {githubDurable, slackDurable},
	}, durables, "the durables topology.Declared() names")

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	require.ElementsMatch(t, names, declared, "the streams topology.Declared() names")
	require.Equal(t, map[string][]string{"ENVOY_CI_REVISIONS": {"dispatch-ci-revisions"}}, durables,
		"the durables topology.Declared() names")

=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	reader := h.open(t, service("jsread"))
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	admin := h.open(t, user("admin"))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	var listed struct {
		Total   int      `json:"total"`
		Streams []string `json:"streams"`
	}
	reader.api(t, jsAPI+"STREAM.NAMES", nil, &listed)
	require.ElementsMatch(t, declared, listed.Streams, "every declared stream and no other")
	require.Equal(t, len(declared), listed.Total)
	require.Subset(t, declared, names, "the original stores remain declared")
	require.Equal(t, []string{"dispatch-ci-revisions"}, durables["ENVOY_CI_REVISIONS"])
	for _, row := range topology.Declared() {
		want := row.Config()
		got := reader.stream(t, row.Name()).Config
		require.ElementsMatch(t, want.Subjects, got.Subjects, "%s subjects", row.Name())
		require.Equal(t, want.MaxBytes, got.MaxBytes, "%s byte limit", row.Name())
		require.Equal(t, want.MaxAge, got.MaxAge, "%s age", row.Name())
		require.Equal(t, max(want.MaxMsgs, 0), max(got.MaxMsgs, 0), "%s message limit", row.Name())
		require.Equal(t, nats.FileStorage, got.Storage, "%s storage", row.Name())
		require.Equal(t, 3, got.Replicas, "%s copies", row.Name())
		for _, declared := range row.Consumers {
			var held nats.ConsumerInfo
			reader.api(t, jsAPI+"CONSUMER.INFO."+row.Name()+"."+declared.Config.Durable, nil, &held)
			require.Equal(t, declared.Config.Durable, held.Config.Durable)
			require.Equal(t, declared.Config.FilterSubject, held.Config.FilterSubject)
			require.Equal(t, declared.Config.AckWait, held.Config.AckWait)
			require.Equal(t, declared.Config.AckPolicy, held.Config.AckPolicy)
			require.Equal(t, 3, held.Config.Replicas)
			if declared.Config.MaxAckPending != 0 {
				require.Equal(t, declared.Config.MaxAckPending, held.Config.MaxAckPending)
			}
		}
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, stream := range streams {
		t.Run(stream.name, func(t *testing.T) {
			probe := reader
			if stream.name == intakeStream || stream.name == bodyStream {
				probe = admin
			}
			got := probe.stream(t, stream.name)
			require.Equal(t, nats.FileStorage, got.Config.Storage, "storage")
			require.Equal(t, 3, got.Config.Replicas, "replicas")
			require.NotNil(t, got.Cluster)
			require.NotEmpty(t, got.Cluster.Leader)
			require.Len(t, got.Cluster.Replicas, 2)
			stream.want(t, got.Config)
		})
	}
	var consumer nats.ConsumerInfo
	reader.api(t, jsAPI+"CONSUMER.INFO.ENVOY_CI_REVISIONS.dispatch-ci-revisions", nil, &consumer)
	require.Equal(t, "dispatch-ci-revisions", consumer.Config.Durable, "durable name")
	require.Empty(t, consumer.Config.DeliverSubject, "deliver subject of a pull consumer")
	require.Equal(t, nats.AckExplicitPolicy, consumer.Config.AckPolicy, "acknowledgement policy")
	filters := consumer.Config.FilterSubjects
	if consumer.Config.FilterSubject != "" {
		filters = append(slices.Clone(filters), consumer.Config.FilterSubject)
	}
	require.Equal(t, []string{"envoy.ci.revisions.>"}, filters, "filter subject")
	require.Equal(t, 2*time.Minute, consumer.Config.AckWait, "acknowledgement wait")
	require.LessOrEqual(t, consumer.Config.MaxDeliver, 0, "redelivery limit")
	require.Equal(t, 3, consumer.Config.Replicas, "replicas")
	require.False(t, consumer.Config.MemoryStorage, "memory storage")
	require.NotNil(t, consumer.Cluster)
	require.Len(t, consumer.Cluster.Replicas, 2)
	for _, row := range []struct {
		name, filter string
		unacked      int
	}{
		{githubDurable, "envoy.intake.deliveries.github.>", 1000},
		{slackDurable, "envoy.intake.deliveries.slack.>", 100},
	} {
		var info nats.ConsumerInfo
		admin.api(t, jsAPI+"CONSUMER.INFO."+intakeStream+"."+row.name, nil, &info)
		require.Equal(t, row.name, info.Config.Durable)
		require.Empty(t, info.Config.DeliverSubject)
		require.Equal(t, row.filter, info.Config.FilterSubject)
		require.Equal(t, nats.AckExplicitPolicy, info.Config.AckPolicy)
		require.Equal(t, nats.DeliverAllPolicy, info.Config.DeliverPolicy)
		require.Equal(t, 30*time.Second, info.Config.AckWait)
		require.Equal(t, -1, info.Config.MaxDeliver)
		require.Equal(t, row.unacked, info.Config.MaxAckPending)
		require.Zero(t, info.Config.InactiveThreshold)
		require.Equal(t, 3, info.Config.Replicas)
	}
}

func stepDrift(t *testing.T, h *hub) {
	const lowered = "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"
	const raised = "stream KV_envoy_listener: max_age is 30m0s, declared 20m0s"
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) {
		c.MaxBytes = 512 << 10
		c.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
	})
	h.topology(t, "check", service("topology"), "").want(t, 1,
		lowered, `stream ENVOY_MEASURE: sources is ["KV_legion_tasks"], declared none`)
	h.topology(t, "apply", service("topology"), "").want(t, 0,
		"stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576",
		`stream ENVOY_MEASURE: set sources from ["KV_legion_tasks"] to none`)
	h.topology(t, "check", service("topology"), "").want(t, 0)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 })
	h.topology(t, "apply", service("topology"), "").want(t, 0, "stream ENVOY_MEASURE: set max_bytes from 2097152 to 1048576")
	h.update(t, "KV_envoy_listener", func(c *nats.StreamConfig) { c.MaxAge = 30 * time.Minute })
	refused := h.topology(t, "apply", service("topology"), "")
	refused.want(t, 1)
	require.Contains(t, refused.stderr, raised)
	h.topology(t, "check", service("topology"), "").want(t, 1, raised)
	require.Equal(t, 30*time.Minute, h.open(t, service("jsread")).stream(t, "KV_envoy_listener").Config.MaxAge)
	h.update(t, "KV_envoy_listener", func(c *nats.StreamConfig) { c.MaxAge = 20 * time.Minute })
	h.topology(t, "check", service("topology"), "").want(t, 0)
}

func stepRevisions(t *testing.T, h *hub) {
	writer := h.open(t, user("revisions"))
	reader := h.open(t, service("jsread"))
	subjects := map[string]string{}
	for n := range 10 {
		subject, payload := revisionSubject(fmt.Sprint(n)), fmt.Sprintf(`{"revision":%d}`, n)
		subjects[subject] = payload
		writer.publishRevision(t, subject, payload)
	}
	require.Equal(t, uint64(10), reader.stream(t, topology.CIRevisionsStream).State.Msgs)

	listener := h.open(t, service("listener"))
	seen := make(chan *nats.Msg, 64)
	_, err := listener.conn.ChanSubscribe("_INBOX.>", seen)
	require.NoError(t, err)
	require.NoError(t, listener.conn.FlushWithContext(testnats.Context(t)))
	admin := h.open(t, user("admin"))
	admin.publish(t, "_INBOX.realhub-ready", []byte("marker"), "")
	require.NoError(t, admin.conn.FlushWithContext(testnats.Context(t)))
	require.Equal(t, "_INBOX.realhub-ready", testwait.Receive(t, "listener's opening marker", seen).Subject)

	inbox := revisionsInbox + ".pull"
	sub, err := writer.conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, writer.conn.FlushWithContext(testnats.Context(t)))
	writer.publish(t, pullSubject, body(t, map[string]any{"batch": 10, "expires": int64(time.Minute)}), inbox)
	for range 10 {
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		t.Logf("revision pull subject=%s reply=%s headers=%v\n%s", msg.Subject, msg.Reply, msg.Header, msg.Data)
		payload, found := subjects[msg.Subject]
		require.True(t, found, "unexpected or duplicate revision %s", msg.Subject)
		require.Equal(t, payload, string(msg.Data))
		delete(subjects, msg.Subject)
		require.NotEmpty(t, msg.Reply, "revision must carry an acknowledgement subject")
		writer.publish(t, msg.Reply, nil, "")
	}
	require.Empty(t, subjects)
	require.NoError(t, writer.conn.FlushWithContext(testnats.Context(t)))
	h.awaitCount(t, 0)
	pending, _, err := sub.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "exactly ten revisions must be delivered")

	admin.publish(t, "_INBOX.realhub-done", []byte("marker"), "")
	require.NoError(t, admin.conn.FlushWithContext(testnats.Context(t)))
	require.Equal(t, "_INBOX.realhub-done", testwait.Receive(t, "listener's closing marker", seen).Subject,
		"the listener must receive no reply or revision between the markers")
	require.Empty(t, seen)
}

func stepIsolation(t *testing.T, h *hub) {
	payload, seq := h.knownRevision(t)
	config := h.open(t, service("jsread")).consumer(t).Config
	pullAllowed := dispatchPulls()
	wantRefused := 20
	if pullAllowed {
		wantRefused = 19
	}
	t.Logf("natsgrant.Dispatch(%q) holds revisions pull: %t; require %d explicit permission violations", dispatchHost, pullAllowed, wantRefused)
	refused := 0
	for _, kind := range []string{"listener", "webhook-listener", "dispatch", "daemon"} {
		for _, request := range []struct {
			name, subject string
			value         any
		}{
			{"consumer_create", createSubject, map[string]any{"stream_name": topology.CIRevisionsStream, "config": config}},
			{"pull", pullSubject, map[string]any{"batch": 1, "expires": int64(time.Minute)}},
			{"direct_get", directSubject, map[string]any{"seq": seq}},
			{"stored_message_get", getSubject, map[string]any{"seq": seq}},
			{"consumer_delete", deleteSubject, nil},
		} {
			t.Run(kind+"/"+request.name, func(t *testing.T) {
				p := h.open(t, service(kind))
				if kind == "dispatch" && request.name == "pull" && pullAllowed {
					require.Equal(t, payload, string(p.request(t, request.subject, request.value).Data))
					return
				}
				p.refused(t, request.subject, request.value)
				refused++
			})
		}
	}
	require.Equal(t, wantRefused, refused)
}

func stepUnlisted(t *testing.T, h *hub) {
	got := h.topology(t, "apply", service("unlisted"), "", "--admit-wait", "1m")
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, time.Minute)
	require.Contains(t, got.stderr, "admission wait of 1m0s ended; last refusal: ")
}

func stepAdmissionRecovers(t *testing.T, h *hub) {
	h.stopCallout(t)
	h.startCallout(t, false, "-refuse-services-for", "25s")
	got := h.topology(t, "check", service("topology"), "", "--admit-wait", "1m")
	got.want(t, 0)
	var stamps []time.Time
	for _, line := range strings.Split(got.stderr, "\n") {
		stamp, _, refusal := strings.Cut(line, " refused: ")
		if !refusal {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		require.NoError(t, err)
		stamps = append(stamps, at)
	}
	// A slow connect can make the second request the first one past the 25 s window.
	require.NotEmpty(t, stamps)
	require.LessOrEqual(t, len(stamps), 3)
	for i := 1; i < len(stamps); i++ {
		gap := stamps[i].Sub(stamps[i-1])
		t.Logf("refusal %d gap: %s", i+1, gap)
		require.GreaterOrEqual(t, gap, 10*time.Second)
	}
}

func controlNoTopology(t *testing.T, bin binaries) {
	h := newHub(t, bin, false)
	h.startCallout(t, true)
	got := h.topology(t, "apply", service("topology"), "", "--admit-wait", "30s")
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, 30*time.Second)
	require.Contains(t, got.stderr, "admission wait of 30s ended; last refusal: ")
	var names struct {
		Total   int      `json:"total"`
		Streams []string `json:"streams"`
	}
	h.open(t, user("admin")).api(t, jsAPI+"STREAM.NAMES", nil, &names)
	require.Zero(t, names.Total)
	require.Empty(t, names.Streams)
}

func controlAdminReads(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	payload, seq := h.knownRevision(t)
	config := h.open(t, service("jsread")).consumer(t).Config
	admin := h.open(t, user("admin"))
	var consumer nats.ConsumerInfo
	admin.api(t, createSubject, map[string]any{"stream_name": topology.CIRevisionsStream, "config": config}, &consumer)
	require.Equal(t, topology.DispatchCIRevisionsDurable, consumer.Config.Durable)
	require.NotEmpty(t, consumer.Name)
	require.Equal(t, payload, string(admin.request(t, pullSubject, map[string]any{"batch": 1, "expires": int64(time.Minute)}).Data))
	var stored struct {
		Message struct {
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	admin.api(t, getSubject, map[string]any{"seq": seq}, &stored)
	require.Equal(t, seq, stored.Message.Sequence)
	require.Equal(t, payload, string(stored.Message.Data))
}

func controlDirectGet(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	h.update(t, topology.CIRevisionsStream, func(c *nats.StreamConfig) { c.AllowDirect = true })
	payload := "known-direct-revision"
	admin := h.open(t, user("admin"))
	seq := admin.publishRevision(t, revisionSubject("direct"), payload)
	// A copy subscribes the direct-get subject only once it has applied the update.
	reads := testnats.NewReadLimit()
	testwait.Until(t, "admin direct get returns the known payload", func() (string, bool) {
		data := body(t, map[string]any{"seq": seq})
		t.Logf("$ NATS request as admin: %s %s", directSubject, data)
		msg, err := h.request(reads, admin.conn, directSubject, data)
		if err != nil {
			t.Logf("direct get error: %v", err)
			return err.Error(), false
		}
		t.Logf("direct get headers=%v\n%s", msg.Header, msg.Data)
		return string(msg.Data), string(msg.Data) == payload
	})
	h.open(t, service("listener")).refused(t, directSubject, map[string]any{"seq": seq})
}

func controlNoConsumer(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	h.deleteConsumer(t)
	writer := h.open(t, user("revisions"))
	for n := range 10 {
		writer.publishRevision(t, revisionSubject(fmt.Sprint(n)), fmt.Sprintf(`{"revision":%d}`, n))
	}
	require.Zero(t, h.open(t, service("jsread")).stream(t, topology.CIRevisionsStream).State.Msgs)
}

func controlAdminDelete(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	h.knownRevision(t)
	reader := h.open(t, service("jsread"))
	testwait.Until(t, "the durable holds one pending revision", func() (uint64, bool) {
		pending := reader.consumer(t).NumPending
		return pending, pending == 1
	})
	h.deleteConsumer(t)
	h.awaitCount(t, 0)
}

func controlSeedWithoutCreate(t *testing.T, bin binaries) {
	h := newHub(t, bin, true)
	h.startCallout(t, false)
	got := h.topology(t, "apply", user("topology"), "")
	require.Equal(t, 1, got.exit)
	require.Contains(t, got.stderr, `Permissions Violation for Publish to "`+catchupCreateSubject+`"`)
}

func controlFixedNames(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	require.Equal(t, []string{topology.DispatchCIRevisionsDurable}, h.consumerNames(t))
}

func appliedHub(t *testing.T, bin binaries) *hub {
	t.Helper()
	h := newHub(t, bin, false)
	h.startCallout(t, false)
	h.initialApply(t)
	return h
}

func (h *hub) initialApply(t *testing.T) {
	t.Helper()
	h.topology(t, "apply", service("topology"), "").want(t, 0, madeLines(false)...)
	h.settle(t, true)
}

func (p *probe) stream(t *testing.T, name string) nats.StreamInfo {
	t.Helper()
	var info nats.StreamInfo
	p.api(t, jsAPI+"STREAM.INFO."+name, nil, &info)
	return info
}

func (p *probe) consumer(t *testing.T) nats.ConsumerInfo {
	t.Helper()
	var info nats.ConsumerInfo
	p.api(t, jsAPI+"CONSUMER.INFO."+topology.CIRevisionsStream+"."+topology.DispatchCIRevisionsDurable, nil, &info)
	return info
}

func (h *hub) consumerNames(t *testing.T) []string {
	t.Helper()
	var info struct {
		Consumers []string `json:"consumers"`
	}
	h.open(t, service("jsread")).api(t, jsAPI+"CONSUMER.NAMES."+topology.CIRevisionsStream, nil, &info)
	return info.Consumers
}

func (h *hub) update(t *testing.T, name string, change func(*nats.StreamConfig)) {
	t.Helper()
	admin := h.open(t, user("admin"))
	config := admin.stream(t, name).Config
	change(&config)
	admin.api(t, jsAPI+"STREAM.UPDATE."+name, config, nil)
}

func (p *probe) publish(t *testing.T, subject string, data []byte, reply string) {
	t.Helper()
	t.Logf("$ NATS publish as %s: %s reply=%s\n%s", p.id, subject, reply, data)
	require.NoError(t, p.conn.PublishMsg(&nats.Msg{Subject: subject, Reply: reply, Data: data}))
}

func (p *probe) publishRevision(t *testing.T, subject, payload string) uint64 {
	t.Helper()
	var ack nats.PubAck
	p.api(t, subject, []byte(payload), &ack)
	require.Equal(t, topology.CIRevisionsStream, ack.Stream)
	require.NotZero(t, ack.Sequence)
	return ack.Sequence
}

func (h *hub) knownRevision(t *testing.T) (string, uint64) {
	t.Helper()
	payload := "known-revision-" + t.Name()
	seq := h.open(t, user("revisions")).publishRevision(t, revisionSubject("known"), payload)
	t.Logf("known revision stream sequence: %d", seq)
	return payload, seq
}

func revisionSubject(word string) string {
	sum := sha256.Sum256([]byte(word))
	return topology.CIRevisionsSubjectPrefix + "rig.repo." + fmt.Sprintf("%x", sum)[:40]
}

func (h *hub) deleteConsumer(t *testing.T) {
	t.Helper()
	var answer struct {
		Type    string `json:"type"`
		Success bool   `json:"success"`
	}
	h.open(t, user("admin")).api(t, deleteSubject, nil, &answer)
	require.Equal(t, "io.nats.jetstream.api.v1.consumer_delete_response", answer.Type)
	require.True(t, answer.Success)
}

func (h *hub) awaitCount(t *testing.T, want uint64) {
	t.Helper()
	reader := h.open(t, service("jsread"))
	testwait.Until(t, fmt.Sprintf("stored revision count %d", want), func() (uint64, bool) {
		count := reader.stream(t, topology.CIRevisionsStream).State.Msgs
		return count, count == want
	})
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// settle waits until each declared stream and ClickHouse's durable, which an apply makes in both
// consumer-name modes, and Dispatch's durable if withConsumer, hold settled copies.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// settle waits until each declared stream, and the durable if withConsumer, holds settled copies.
=======
// settle waits for every declared stream and every consumer the naming mode creates.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func (h *hub) settle(t *testing.T, withConsumer bool) {
	t.Helper()
	js, err := h.open(t, user("admin")).conn.JetStream()
	require.NoError(t, err)
	for _, row := range topology.Declared() {
		testnats.AwaitSettledStream(t, js, row.Name())
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		for _, consumer := range row.Consumers {
			if withConsumer || !consumer.FreshlyNamed {
				testnats.AwaitConsumerCopies(t, js, row.Name(), consumer.Config.Durable, row.Config().Replicas)
			}
		}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	}
	if withConsumer {
		testnats.AwaitConsumerCopies(t, js, topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, 3)
=======
		for _, consumer := range row.Consumers {
			if !withConsumer && row.Name() == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable {
				continue
			}
			testnats.AwaitConsumerCopies(t, js, row.Name(), consumer.Config.Durable, consumer.Config.Replicas)
		}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
}
