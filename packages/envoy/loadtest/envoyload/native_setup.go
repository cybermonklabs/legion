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
	"github.com/sjawhar/envoy/internal/nativeaccounts"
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

// NativeStreamLimits are the byte limits the run's hub sets, with discard new, on the streams
// fan-out writes (fanoutStreams).
type NativeStreamLimits struct {
	Mailboxes, Notifications, Control int64
}

// fanoutStreams are the streams fan-out writes, each with its byte limit among the run's native
// inputs, in the order the record lists them.
var fanoutStreams = []string{topology.ControlStream, native.MailboxStream, bus.Stream}

// NativeStoreConnections resolves each stream to its owning store account's connection.
type NativeStoreConnections func(stream string) *nats.Conn

// ApplyNativeSetup provisions stores and canonical durables before any fan-out process starts.
// The server source preserves the context heads' Nats-Stream-Source provenance.
func ApplyNativeSetup(ctx context.Context, connection NativeStoreConnections, setup NativeSetup, limits NativeStreamLimits) ([]reconcile.Change, error) {
	if err := setup.Validate(); err != nil {
		return nil, err
	}
	if limits.Mailboxes <= 0 || limits.Notifications <= 0 || limits.Control <= 0 {
		return nil, fmt.Errorf("native setup: the streams' byte limits %+v must each be above 0", limits)
	}
	if connection == nil {
		return nil, errors.New("native setup: no store-account connections")
	}
	for _, stream := range []string{bus.Stream, native.MailboxStream, "KV_" + native.PresenceBucket, "KV_" + native.PositionsBucket} {
		if connection(stream) == nil {
			return nil, fmt.Errorf("native setup: no connection for %s's owning account", stream)
		}
	}
	identity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	mailboxIdentity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	controlIdentity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	notifications := topology.Store{Stream: new(nativeNotificationsConfig(limits, identity))}
	control := nativeControlStore(limits, controlIdentity)
	mailboxes := topology.MailboxFixedSettings()
	mailboxes.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: mailboxIdentity}
	mailboxes.Stream.MaxBytes = limits.Mailboxes
	state := topology.FanoutStateFixedSettings()
	presence, positions := topology.PresenceFixedSettings(), topology.SessionPositionsFixedSettings()
	for _, row := range []*topology.Store{&state, &presence, &positions} {
		identity, err := nativeChangeID()
		if err != nil {
			return nil, err
		}
		config := row.Config()
		config.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
		row.Stream, row.Bucket = &config, nil
	}
	contextIdentity, err := nativeChangeID()
	if err != nil {
		return nil, err
	}
	contextConfig := (topology.Store{Bucket: &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket, History: 1, Storage: nats.FileStorage, Replicas: 3}}).Config()
	contextConfig.Metadata = map[string]string{bus.StreamIDMetadataKey: contextIdentity}
	contextRecords := topology.Store{Stream: &contextConfig}
	stores := []topology.Store{notifications, control, mailboxes,
		state, topology.FanoutLivenessFixedSettings(),
		presence, positions, topology.TransfersFixedSettings(),
		contextRecords,
	}
	var changes []reconcile.Change
	for _, row := range stores {
		conn := connection(row.Name())
		if conn == nil {
			return changes, fmt.Errorf("native setup: no connection for %s's owning account", row.Name())
		}
		applied, err := reconcile.Apply(ctx, conn, []topology.Store{row}, reconcile.FixedNames)
		changes = append(changes, applied...)
		if err != nil {
			return changes, fmt.Errorf("native setup: apply %s in %s: %w", row.Name(), nativeaccounts.AccountOf(row.Name()), err)
		}
	}
	js, err := jetstream.New(connection(bus.Stream))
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
	for _, bucket := range nativeaccounts.ReaderBuckets {
		stream := "KV_" + bucket
		readers, err := jetstream.New(connection(stream))
		if err != nil {
			return changes, err
		}
		for p := range setup.Partitions {
			config := scan.ReaderConsumerConfig(bucket, p)
			if _, err := readers.CreateOrUpdateConsumer(ctx, stream, config); err != nil {
				return changes, fmt.Errorf("native setup: reader %s on %s: %w", config.Durable, stream, err)
			}
			changes = append(changes, reconcile.Change{Stream: stream, Consumer: config.Durable})
		}
	}
	if err := applyNativeHeadSource(ctx, connection(bus.Stream)); err != nil {
		return changes, err
	}
	return changes, nil
}

// nativeNotificationsConfig is ENVOY_NOTIFICATIONS as the run provisions it, of identity: the
// subjects of the provisioning table's row and the harness's own lane notifications.load.>, kept
// for the delivery duplicate window, discarding new writes at its byte limit, and refusing every
// delete and purge of a message and every message TTL, so that no writer, fan-out among them,
// removes a source a reader still owes. The harness's lane, which the listener run's stream also
// carries, holds the family no row names (nativeUnroutedSubject) and the recovery probes, and
// fan-out classifies none of it, so copies it nowhere.
func nativeNotificationsConfig(limits NativeStreamLimits, identity string) nats.StreamConfig {
	return nats.StreamConfig{
		Name:      bus.Stream,
		Subjects:  append(nativeaccounts.NotificationsSubjects(), "notifications.load.>"),
		Retention: nats.LimitsPolicy, MaxAge: contracts.DeliveryDuplicateWindow,
		Duplicates: contracts.DeliveryDuplicateWindow, Discard: nats.DiscardNew,
		Storage: nats.FileStorage, Replicas: 3, MaxBytes: limits.Notifications, Metadata: map[string]string{bus.StreamIDMetadataKey: identity},
		DenyDelete: true, DenyPurge: true, AllowMsgTTL: false,
	}
}

// nativeControlStore is ENVOY_CONTROL as the run provisions it, of identity: production's fixed
// settings (topology.ControlFixedSettings), which discard new writes at the byte limit, with
// limits.Control as that limit. The limit is the derived cost of the control state the stream
// holds over its age, so a write it refuses is a finding of the run.
func nativeControlStore(limits NativeStreamLimits, identity string) topology.Store {
	control := topology.ControlFixedSettings()
	control.Stream.Metadata = map[string]string{bus.StreamIDMetadataKey: identity}
	control.Stream.MaxBytes = limits.Control
	return control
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

// nativeHeadsConsumer is the durable through which envoy_context_records' first epoch is sourced
// into ENVOY_NOTIFICATIONS (applyNativeHeadSource).
var nativeHeadsConsumer = store.ContextHeadsConsumer(1)

// applyNativeHeadSource provisions the first epoch of envoy_context_records' source into
// ENVOY_NOTIFICATIONS, as fanouttest.ContextHeads provisions it. Only head and sync keys cross it;
// authority parts and topic texts remain in the bucket for the head-record adapter's reads.
func applyNativeHeadSource(ctx context.Context, conn *nats.Conn) error {
	consumer := nativeHeadsConsumer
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
