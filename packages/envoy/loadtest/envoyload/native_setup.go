package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	NativeLayoutScan   = "scan"
	NativeLayoutRouter = "router"
	nativeHeadsDeliver = "envoy.benchmark.context.heads.1"
)

// NativeSetup is the fan-out arm whose fixed stores and canonical durables the run provisions
// before it starts a serving process.
type NativeSetup struct {
	Layout     string `yaml:"layout" json:"layout"`
	Partitions uint32 `yaml:"partitions" json:"partitions"`
}

func (s NativeSetup) Validate() error {
	if s.Layout != NativeLayoutScan && s.Layout != NativeLayoutRouter {
		return fmt.Errorf("native setup: layout %q must be scan or router", s.Layout)
	}
	if s.Partitions == 0 {
		return errors.New("native setup: partitions must be at least 1")
	}
	return nil
}

// NativeStreamLimits are M, the hard byte limits the run's hub sets on the two reserved streams,
// from which each soft limit S is computed.
type NativeStreamLimits struct {
	Mailboxes, Notifications int64
}

// ApplyNativeSetup applies the native stores from their fixed settings through the provisioning
// applier, with limits as the reserved streams' byte limits, and declares the arm's durables from
// its canonical builders, before fanoutproto starts. The context-record bucket's source follows
// fanouttest.ContextHeads: the server's source stores the heads, with Nats-Stream-Source
// provenance, rather than a publisher imitating it.
func ApplyNativeSetup(ctx context.Context, conn *nats.Conn, setup NativeSetup, limits NativeStreamLimits) ([]reconcile.Change, error) {
	if err := setup.Validate(); err != nil {
		return nil, err
	}
	if limits.Mailboxes <= 0 || limits.Notifications <= 0 {
		return nil, fmt.Errorf("native setup: the reserved streams' hard byte limits %+v must each be above 0", limits)
	}
	if conn == nil {
		return nil, errors.New("native setup: no store-account connection")
	}
	identity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	mailboxIdentity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	// Source: fanouttest.declared's ENVOY_NOTIFICATIONS, which no exported setting declares.
	notifications := topology.Store{Stream: &nats.StreamConfig{
		Name: bus.Stream,
		Subjects: append(bus.StreamCarriedSubjects(),
			native.CopyFencePrefix+">", native.ContextPrefix+">", native.RetirePrefix+">",
			native.AuthorityRecordPrefix+">", native.AuthorityPassSubject, native.DeadLetterPrefix+">",
			native.AgentInputCutSubject, "private.*."+contracts.LegionWakeSubject("*")),
		Retention: nats.LimitsPolicy, MaxAge: contracts.DeliveryDuplicateWindow,
		Duplicates: contracts.DeliveryDuplicateWindow, Discard: nats.DiscardNew,
		Storage: nats.FileStorage, Replicas: 3, MaxBytes: limits.Notifications, Metadata: map[string]string{bus.StreamIDMetadataKey: identity},
	}}
	mailboxes := topology.MailboxFixedSettings()
	mailboxes.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: mailboxIdentity}
	mailboxes.Stream.MaxBytes = limits.Mailboxes
	stores := []topology.Store{notifications, mailboxes,
		topology.FanoutStateFixedSettings(), topology.FanoutLivenessFixedSettings(),
		topology.PresenceFixedSettings(), topology.SessionPositionsFixedSettings(), topology.TransfersFixedSettings(),
		// Source: fanouttest.ContextHeads's envoy_context_records, which no exported setting declares.
		{Bucket: &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket, History: 1, Storage: nats.FileStorage, Replicas: 3}},
	}
	changes, err := reconcile.Apply(ctx, conn, stores, reconcile.FixedNames)
	if err != nil {
		return changes, fmt.Errorf("native setup: apply fixed stores: %w", err)
	}
	js, err := jetstream.New(conn)
	if err != nil {
		return changes, err
	}
	configs := []jetstream.ConsumerConfig{}
	if setup.Layout == NativeLayoutScan {
		for p := range setup.Partitions {
			configs = append(configs, scan.ConsumerConfig(p))
		}
	} else {
		configs = append(configs, router.ConsumerConfig())
	}
	for _, config := range configs {
		if _, err := js.CreateOrUpdateConsumer(ctx, bus.Stream, config); err != nil {
			return changes, fmt.Errorf("native setup: durable %s: %w", config.Durable, err)
		}
		changes = append(changes, reconcile.Change{Stream: bus.Stream, Consumer: config.Durable})
	}
	if err := applyNativeHeadSource(ctx, conn); err != nil {
		return changes, err
	}
	return changes, nil
}

// nativeAPI asks the raw JetStream API, whose source configuration includes fields nats.go cannot
// express, and refuses an API error even when the request itself was answered.
func nativeAPI(ctx context.Context, conn *nats.Conn, subject string, body, out any) error {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	msg, err := conn.RequestWithContext(ctx, subject, raw)
	if err != nil {
		return fmt.Errorf("native setup: %s: %w", subject, err)
	}
	var answer struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return fmt.Errorf("native setup: %s: %w", subject, answer.Error)
	}
	if out != nil {
		return json.Unmarshal(msg.Data, out)
	}
	return nil
}

// applyNativeHeadSource provisions the first epoch of envoy_context_records' source into
// ENVOY_NOTIFICATIONS, as fanouttest.ContextHeads provisions it. Only head and sync keys cross it;
// authority parts and topic texts remain in the bucket for the head-record adapter's reads.
func applyNativeHeadSource(ctx context.Context, conn *nats.Conn) error {
	consumer := store.ContextHeadsConsumer(1)
	keys := "$KV." + native.ContextRecordsBucket + "."
	if err := nativeAPI(ctx, conn, "$JS.API.CONSUMER.DURABLE.CREATE."+store.ContextRecordsStream+"."+consumer, map[string]any{
		"stream_name": store.ContextRecordsStream,
		"config": map[string]any{
			"durable_name": consumer, "deliver_subject": nativeHeadsDeliver,
			"deliver_policy": "by_start_sequence", "opt_start_seq": 1,
			"ack_policy": "flow_control", "flow_control": true, "idle_heartbeat": time.Second,
			"max_ack_pending": 1000,
			"filter_subjects": []string{keys + native.ContextHeadKeyToken + ".*.*", native.ContextSyncKeySubject},
		},
	}, nil); err != nil {
		return err
	}
	var current struct {
		Config map[string]any `json:"config"`
	}
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.INFO."+bus.Stream, nil, &current); err != nil {
		return err
	}
	current.Config["sources"] = []any{map[string]any{
		"name":     store.ContextRecordsStream,
		"consumer": map[string]any{"name": consumer, "deliver_subject": nativeHeadsDeliver},
		"subject_transforms": []any{
			map[string]any{"src": keys + native.ContextHeadKeyToken + ".*.*", "dest": native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
			map[string]any{"src": native.ContextSyncKeySubject, "dest": native.ContextSyncSubject},
		},
	}}
	return nativeAPI(ctx, conn, "$JS.API.STREAM.UPDATE."+bus.Stream, current.Config, nil)
}
