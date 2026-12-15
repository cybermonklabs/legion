package realhub_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// madeLines are the seven items an initial fixed-mode apply must report, in table order.
var madeLines = []string{
	"made stream ENVOY_CI_REVISIONS",
	"made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS",
	"made stream KV_envoy_listener",
	"made stream ENVOY_MEASURE",
	"made stream KV_legion_tasks",
	"made stream ENVOY_CI_EVENTS",
	"made consumer dispatch-ci-delivery on stream ENVOY_CI_EVENTS",
}

const (
	owedLine    = "consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch"
	missingLine = "consumer dispatch-ci-delivery on stream ENVOY_CI_EVENTS is missing"
)

func TestTopologyCommandsOnARealHub(t *testing.T) {
	// Not parallel: the ordered cases share cluster state and assert 60–75 s and 40 s admission bounds.
	bin := binaries{
		server:  bazelBinary(t, "nats-server", *serverPath),
		infra:   bazelBinary(t, "envoy-infra", *infraPath),
		callout: bazelBinary(t, "calloutd", *calloutPath),
	}
	version := runCommand(t, bin.server, []string{"--version"}, cleanEnvironment())
	version.want(t, 0, "nats-server: v2.15.3")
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
			{"step_04b_dispatch_reads_its_ci_durable", stepCIDelivery},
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
			h.topology(t, "apply", user("topology"), "").want(t, 0, madeLines...)
			h.settle(t, true)
			h.topology(t, "check", user("topology"), "").want(t, 0)
		}) {
			t.Fatal("seeded apply failed")
		}
		t.Run("step_09_refuse_other_stream_update", func(t *testing.T) {
			// The hub's notification stream takes bus's subjects, which leave the CI lane to
			// ENVOY_CI_EVENTS: nats-server refuses a stream whose subjects overlap another stream's.
			admin := h.open(t, user("admin"))
			var stream nats.StreamInfo
			admin.api(t, jsAPI+"STREAM.CREATE."+bus.Stream, nats.StreamConfig{
				Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: nats.FileStorage, Replicas: 3,
			}, &stream)
			stream.Config.MaxMsgs = 1
			h.open(t, service("topology")).refused(t, jsAPI+"STREAM.UPDATE."+bus.Stream, stream.Config)
		})
	})
	t.Run("step_11_fresh_names_and_invalid_mode", func(t *testing.T) {
		h := newHub(t, bin, false)
		h.startCallout(t, false)
		deliveryOwed := reconcile.Owed{Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable, FixedName: true}.String()
		h.topology(t, "apply", service("topology"), "fresh").want(t, 0,
			madeLines[0], madeLines[2], madeLines[3], madeLines[4], madeLines[5], owedLine, deliveryOwed)
		h.settle(t, false)
		h.topology(t, "check", service("topology"), "fresh").want(t, 1, missingLine, owedLine)
		require.Empty(t, h.consumerNames(t))
		invalid := h.topology(t, "check", service("topology"), "Fresh")
		invalid.want(t, 2)
		require.Contains(t, invalid.stderr, "ENVOY_CONSUMER_NAMES")
		require.Contains(t, invalid.stderr, `"Fresh"`)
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

// stepDeclaredSettings reads, as the jsread service, the six streams and the two durables by their
// names, and requires their settings. Those settings are literals here, not values read from
// topology.Declared(), so a declaration that drifts from them fails this step. Only the revisions
// stream's byte limit is the declared value, since it is sized from measured readings in
// topology/testdata/revisions-measured.json. topology.Declared() must name exactly these six
// streams and these two durables, so a table that grows or shrinks fails here too.
func stepDeclaredSettings(t *testing.T, h *hub) {
	var declared []string
	durables := map[string][]string{}
	var revisionsBytes int64
	for _, row := range topology.Declared() {
		declared = append(declared, row.Name())
		for _, consumer := range row.Consumers {
			durables[row.Name()] = append(durables[row.Name()], consumer.Config.Durable)
		}
		if row.Name() == "ENVOY_CI_REVISIONS" {
			revisionsBytes = row.Config().MaxBytes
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
			require.LessOrEqual(t, got.MaxBytes, int64(0), "byte limit")
		}},
		{"ENVOY_CI_EVENTS", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"notifications.ci.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age limit")
			require.Equal(t, 2*time.Minute, got.Duplicates, "duplicate window")
			require.Equal(t, int64(79_171_682_304), got.MaxBytes, "byte limit")
			require.Regexp(t, `^[0-9a-f]{32}$`, got.Metadata["envoy_stream_id"], "metadata envoy_stream_id, minted at the create")
		}},
	}
	var names []string
	for _, stream := range streams {
		names = append(names, stream.name)
	}
	require.ElementsMatch(t, names, declared, "the streams topology.Declared() names")
	require.Equal(t, map[string][]string{"ENVOY_CI_REVISIONS": {"dispatch-ci-revisions"}, "ENVOY_CI_EVENTS": {"dispatch-ci-delivery"}}, durables,
		"the durables topology.Declared() names")

	reader := h.open(t, service("jsread"))
	for _, stream := range streams {
		t.Run(stream.name, func(t *testing.T) {
			got := reader.stream(t, stream.name)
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

	var ci nats.ConsumerInfo
	reader.api(t, jsAPI+"CONSUMER.INFO.ENVOY_CI_EVENTS.dispatch-ci-delivery", nil, &ci)
	require.Equal(t, "dispatch-ci-delivery", ci.Config.Durable, "CI durable name")
	require.Empty(t, ci.Config.DeliverSubject, "deliver subject of the CI pull durable")
	require.Empty(t, ci.Config.FilterSubject, "CI durable's one filter subject")
	require.Equal(t, []string{"notifications.ci.*.*.workflow_run", "notifications.ci.*.*.workflow_job"}, ci.Config.FilterSubjects, "CI durable's filter subjects")
	require.Equal(t, nats.DeliverAllPolicy, ci.Config.DeliverPolicy, "CI durable's deliver policy")
	require.Equal(t, nats.AckExplicitPolicy, ci.Config.AckPolicy, "CI durable's acknowledgement policy")
	require.Equal(t, 2*time.Minute, ci.Config.AckWait, "CI durable's acknowledgement wait")
	require.LessOrEqual(t, ci.Config.MaxDeliver, 0, "CI durable's redelivery limit")
	require.Equal(t, 1, ci.Config.MaxAckPending, "CI durable's deliveries awaiting acknowledgement")
	require.Zero(t, ci.Config.InactiveThreshold, "CI durable's inactive threshold")
	require.Equal(t, 3, ci.Config.Replicas, "CI durable's replicas")
	require.NotNil(t, ci.Cluster)
	require.Len(t, ci.Cluster.Replicas, 2)
}

func stepDrift(t *testing.T, h *hub) {
	const lowered = "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"
	const raised = "stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576"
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
	refused := h.topology(t, "apply", service("topology"), "")
	refused.want(t, 1)
	require.Contains(t, refused.stderr, raised)
	h.topology(t, "check", service("topology"), "").want(t, 1, raised)
	require.Equal(t, int64(2<<20), h.open(t, service("jsread")).stream(t, topology.MeasureStream).Config.MaxBytes)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 1 << 20 })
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
	require.NoError(t, listener.conn.Flush())
	admin := h.open(t, user("admin"))
	admin.publish(t, "_INBOX.realhub-ready", []byte("marker"), "")
	require.NoError(t, admin.conn.Flush())
	require.Equal(t, "_INBOX.realhub-ready", testwait.Receive(t, "listener's opening marker", seen).Subject)

	inbox := revisionsInbox + ".pull"
	sub, err := writer.conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer sub.Unsubscribe()
	require.NoError(t, writer.conn.Flush())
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
	require.NoError(t, writer.conn.Flush())
	h.awaitCount(t, 0)
	pending, _, err := sub.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "exactly ten revisions must be delivered")

	admin.publish(t, "_INBOX.realhub-done", []byte("marker"), "")
	require.NoError(t, admin.conn.Flush())
	require.Equal(t, "_INBOX.realhub-done", testwait.Receive(t, "listener's closing marker", seen).Subject,
		"the listener must receive no reply or revision between the markers")
	require.Empty(t, seen)
}

// stepCIDelivery has the webhook listener, through calloutd, store a workflow_job and a check_run on
// the CI lane as its route stores a delivery, and Dispatch, through calloutd on the CI intake's own
// inbox prefix, read the job from its CI durable as the CI intake does: a pull subscription bound
// to the durable by name with no read of its configuration. Dispatch acknowledges the job, and the
// durable then holds nothing pending, the check_run being outside its filters, while the stream
// keeps both deliveries at limits retention. On the same connection Dispatch then makes the three
// reads the intake replays lost deliveries with: its durable's info names the job as acknowledged,
// the stream's info counts both deliveries, and a stored-message get of the job's sequence returns
// its body.
func stepCIDelivery(t *testing.T, h *hub) {
	writer, err := h.open(t, service("webhook-listener")).conn.JetStream()
	require.NoError(t, err)
	stored := map[string]string{"workflow_job": `{"action":"completed"}`, "check_run": `{"action":"created"}`}
	var jobSeq uint64
	for _, event := range []string{"workflow_job", "check_run"} {
		ack, err := writer.Publish("notifications.ci.rig.repo."+event, []byte(stored[event]),
			nats.MsgId("github.realhub-"+event), nats.ExpectStream(topology.CIEventsStream), nats.Context(testwait.Context(t)))
		require.NoError(t, err, "store the %s", event)
		if event == "workflow_job" {
			jobSeq = ack.Sequence
		}
	}

	intake := h.openCIIntake(t)
	reader, err := intake.conn.JetStream(nats.MaxWait(time.Minute))
	require.NoError(t, err)
	sub, err := reader.PullSubscribe("", topology.DispatchCIDeliveryDurable,
		nats.Bind(topology.CIEventsStream, topology.DispatchCIDeliveryDurable), nats.SkipConsumerLookup())
	require.NoError(t, err)
	defer sub.Unsubscribe()
	msgs, err := sub.Fetch(1, nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	require.Equal(t, stored["workflow_job"], string(msgs[0].Data))
	require.NoError(t, msgs[0].Ack())

	jsread := h.open(t, service("jsread"))
	testwait.Until(t, "the CI durable's acknowledged job and nothing pending", func() (string, bool) {
		var info nats.ConsumerInfo
		jsread.api(t, jsAPI+"CONSUMER.INFO.ENVOY_CI_EVENTS.dispatch-ci-delivery", nil, &info)
		return fmt.Sprintf("ack floor %d, %d awaiting acknowledgement, %d pending", info.AckFloor.Stream, info.NumAckPending, info.NumPending),
			info.AckFloor.Stream == jobSeq && info.NumAckPending == 0 && info.NumPending == 0
	})
	require.Equal(t, uint64(2), jsread.stream(t, topology.CIEventsStream).State.Msgs, "the CI events stream keeps both deliveries")

	var durable nats.ConsumerInfo
	intake.api(t, jsAPI+"CONSUMER.INFO.ENVOY_CI_EVENTS.dispatch-ci-delivery", nil, &durable)
	require.Equal(t, jobSeq, durable.AckFloor.Stream, "the acknowledgement floor of the CI intake's read of its durable")
	var stream nats.StreamInfo
	intake.api(t, jsAPI+"STREAM.INFO.ENVOY_CI_EVENTS", nil, &stream)
	require.Equal(t, uint64(2), stream.State.Msgs, "the deliveries of the CI intake's read of the stream")
	var get struct {
		Message struct {
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	intake.api(t, jsAPI+"STREAM.MSG.GET.ENVOY_CI_EVENTS", map[string]any{"seq": jobSeq}, &get)
	require.Equal(t, jobSeq, get.Message.Sequence)
	require.Equal(t, stored["workflow_job"], string(get.Message.Data), "the CI intake's stored-message get of the job")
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
	require.LessOrEqual(t, got.elapsed, 75*time.Second)
}

func stepAdmissionRecovers(t *testing.T, h *hub) {
	h.stopCallout(t)
	h.startCallout(t, false, "-refuse-services-for", "25s")
	got := h.topology(t, "check", service("topology"), "", "--admit-wait", "1m")
	got.want(t, 0)
	require.LessOrEqual(t, got.elapsed, 40*time.Second)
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
	require.GreaterOrEqual(t, len(stamps), 2)
	require.LessOrEqual(t, len(stamps), 3)
	for i := 1; i < len(stamps); i++ {
		gap := stamps[i].Sub(stamps[i-1])
		t.Logf("refusal %d gap: %s", i+1, gap)
		require.GreaterOrEqual(t, gap, 9*time.Second)
		require.LessOrEqual(t, gap, 11*time.Second)
	}
}

func controlNoTopology(t *testing.T, bin binaries) {
	h := newHub(t, bin, false)
	h.startCallout(t, true)
	got := h.topology(t, "apply", service("topology"), "", "--admit-wait", "30s")
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, 30*time.Second)
	require.LessOrEqual(t, got.elapsed, 45*time.Second)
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
	testwait.Until(t, "admin direct get returns the known payload", func() (string, bool) {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
		defer cancel()
		data := body(t, map[string]any{"seq": seq})
		t.Logf("$ NATS request as admin: %s %s", directSubject, data)
		msg, err := admin.conn.RequestWithContext(ctx, directSubject, data)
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
	require.Contains(t, got.stderr, `Permissions Violation for Publish to "`+createSubject+`"`)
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
	h.topology(t, "apply", service("topology"), "").want(t, 0, madeLines...)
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

// settle waits until each declared stream holds settled copies, and both declared durables too if
// durables, as a fixed-mode apply makes them: a fresh-mode apply makes none.
func (h *hub) settle(t *testing.T, durables bool) {
	t.Helper()
	js, err := h.open(t, user("admin")).conn.JetStream()
	require.NoError(t, err)
	for _, row := range topology.Declared() {
		testnats.AwaitSettledStream(t, js, row.Name())
	}
	if durables {
		testnats.AwaitConsumerCopies(t, js, topology.CIRevisionsStream, topology.DispatchCIRevisionsDurable, 3)
		testnats.AwaitConsumerCopies(t, js, topology.CIEventsStream, topology.DispatchCIDeliveryDurable, 3)
	}
}
