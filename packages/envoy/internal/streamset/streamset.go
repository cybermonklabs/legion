// Package streamset is the set of JetStream streams Envoy declares, each with the build's fixed
// configuration: the names come from the code's own name functions (bus.Stream,
// bus.ListenerBuckets, bus.WebhookRedeliveryBucket, natsgrant.HoldBarrierStream) and are never
// written as a list, and each configuration is the one the program that owns the stream makes it
// with outside the auth service. Beside the auth service no program but the operator makes or
// changes a stream (natsgrant.ForCallout, bus.StreamsOperatorMadeEnvVar): the operator makes and
// raises every stream from this set at deploy time, and reads each against it
// (packages/envoy/infra/streams, envoy-infra streams).
package streamset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
)

// Settings are the deployment's settings a declared stream's configuration takes, which every
// program of one deployment reads alike.
type Settings struct {
	// Replicas is ENVOY_NATS_REPLICAS, the copies of every stream; 0 is 1.
	Replicas int
	// StreamMaxBytes is ENVOY_STREAM_MAX_BYTES, the notification stream's byte limit; 0 sets none.
	StreamMaxBytes int64
	// SessionMaxAge is ENVOY_SESSION_MAX_AGE, the session bucket's age; 0 is the bucket's own
	// default, bus.SessionBucketMaxAge (session.BucketMaxAge), the age it is created with.
	SessionMaxAge time.Duration
}

func (s Settings) replicas() int { return max(s.Replicas, 1) }

// MeasureStream is ENVOY_MEASURE (natsgrant.MeasureStream), a stream on subjects of its own,
// envoy-measure.>, which no grant publishes on. The operator makes and raises it inside a hold
// (envoy-infra streams update, Update), and no other client makes, changes or removes it: its
// configuration would be the caller's choosing. It is the one stream that is not protected
// (Protected: the writer hold does not hold it), and its copies are held to the deployment's count
// like every other stream's (Drift).
const MeasureStream = natsgrant.MeasureStream

// measureMaxBytes is MeasureStream's byte limit: it stores nothing, and an account may require one.
const measureMaxBytes = 1 << 20

// Stream is one declared stream.
type Stream struct {
	// Name is the stream's name: ENVOY_NOTIFICATIONS, KV_<bucket>, ENVOY_MEASURE or the hold's
	// barrier.
	Name string
	// Protected is every stream but MeasureStream: only the operator, under a hold, makes or
	// changes one. It is not the list of streams the hold's preflight reads (HoldStreams), which
	// leaves out the Legion task bucket and the hold's barrier.
	Protected bool
	// Transient is the writer hold's barrier (natsgrant.HoldBarrierStream), which the hold makes and
	// removes: the census keeps it while it stands, and nothing else makes it or misses it.
	Transient bool
	// Copied is a bucket a listener keeps a watcher-fed copy of (bus.CopiedBuckets). Only the
	// operator's `envoy-infra buckets` makes one, inside its own held workflows: a write one of
	// them acknowledged is lost when it is deleted and made again, and its writer was told it
	// landed. So Update raises a deployed copied bucket's copies, and reports a missing one,
	// naming `envoy-infra buckets create`, without making it.
	Copied bool
	// Bucket is a KV bucket's configuration, as its program opens it (bus.EnsureKeyValue); nil for
	// a stream that is no bucket.
	Bucket *nats.KeyValueConfig
	// Config is the stream's configuration: a bucket's is the stream nats.go makes for Bucket
	// (BucketStreamConfig).
	Config nats.StreamConfig
}

// Declared is the declared set under s, in a fixed order: ENVOY_NOTIFICATIONS, each bucket of
// bus.ListenerBuckets in its order, the webhook redelivery bucket, the Legion task bucket
// (legiontasks.Bucket), MeasureStream and the hold's barrier. No private-projects stream is
// declared: the privacy answer is Dispatch's, read through the broker, so a
// KV_envoy_private_projects is undeclared like any other stream.
func Declared(s Settings) []Stream {
	notifications := bus.NotificationStreamConfig(s.replicas(), s.StreamMaxBytes)
	streams := []Stream{{Name: bus.Stream, Protected: true, Config: notifications}}
	copied := bus.CopiedBuckets()
	for _, name := range slices.Concat(bus.ListenerBuckets(), []string{bus.WebhookRedeliveryBucket, legiontasks.Bucket}) {
		bucket := BucketConfig(name, s)
		streams = append(streams, Stream{Name: "KV_" + name, Protected: true, Copied: slices.Contains(copied, name), Bucket: bucket, Config: BucketStreamConfig(bucket)})
	}
	return append(streams,
		Stream{Name: MeasureStream, Config: nats.StreamConfig{
			Name: MeasureStream, Subjects: []string{"envoy-measure.>"}, Retention: nats.LimitsPolicy,
			MaxBytes: measureMaxBytes, Storage: nats.FileStorage, Replicas: s.replicas(),
		}},
		Stream{Name: natsgrant.HoldBarrierStream, Protected: true, Transient: true},
	)
}

// Find is the declared stream named name in streams, and false for an undeclared one.
func Find(streams []Stream, name string) (Stream, bool) {
	for _, stream := range streams {
		if stream.Name == name {
			return stream, true
		}
	}
	return Stream{}, false
}

// HoldStreams are the streams the writer hold protects and its preflight reads by name, in this
// order: the notification stream, the session consumers' records, each copied bucket, the Legion
// agent registry, the spent DPoP proofs and the webhook redelivery records, each one whose
// STREAM.INFO the prepare grant holds (natsgrant.Operator). The names come from internal/bus, never
// from the grant, so a grant that loses one of them leaves the preflight UNKNOWN on it rather than
// blind to it. The preflight refuses one that the server writes with no client, so the census
// (envoy-infra streams census) updates none of them back; a declared stream outside them that the
// server writes, MeasureStream or the Legion task bucket, the census updates back to the build's
// configuration. Each call returns a fresh slice.
func HoldStreams() []string {
	names := []string{bus.Stream, "KV_" + bus.SessionConsumersBucket}
	for _, bucket := range bus.CopiedBuckets() {
		names = append(names, "KV_"+bucket)
	}
	return append(names, "KV_"+bus.LegionAgentBucket, "KV_"+bus.DPoPProofBucket, "KV_"+bus.WebhookRedeliveryBucket)
}

// BucketConfig is the configuration the program that owns bucket opens it with under s, the one
// the operator makes it with: a copied bucket's is the one it is created with
// (bus.CopiedBucketConfig: the interest and role-claim buckets, the session registry, here at the
// deployment's age, the known-session store and the CI state), and then the Legion agent registry
// with one entry of history (internal/legionagents), the spent proofs (cmd/listener/brokerauth.go),
// Dispatch's webhook redelivery state (internal/dispatch/redeliver, at
// bus.WebhookRedeliveryRetention) and the Legion daemons' task bucket (legiontasks.Config). Every
// one is on file at the deployment's copies. A bucket it does not know is nil.
func BucketConfig(bucket string, s Settings) *nats.KeyValueConfig {
	if copied, ok := bus.CopiedBucketConfig(bucket, s.replicas()); ok {
		if bucket == bus.SessionBucket && s.SessionMaxAge > 0 {
			copied.TTL = s.SessionMaxAge
		}
		return &copied
	}
	if bucket == legiontasks.Bucket {
		tasks := legiontasks.Config(s.replicas())
		return &tasks
	}
	cfg := &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: s.replicas()}
	switch bucket {
	case bus.LegionAgentBucket:
		cfg.History = 1
	case bus.DPoPProofBucket:
		cfg.TTL = ciphertoken.SpentProofRetention
	case bus.WebhookRedeliveryBucket:
		cfg.TTL = bus.WebhookRedeliveryRetention
	default:
		return nil
	}
	return cfg
}

// BucketStreamConfig is the stream nats.go v1.55.0 makes for kv, a bucket that mirrors and
// sources nothing, on nats-server 2.7.2 or later (kv.go, CreateKeyValue): one subject, $KV.<bucket>.>,
// its history as the per-subject limit, its TTL as the age, roll-ups and direct gets allowed,
// deletes refused, and discard new.
func BucketStreamConfig(kv *nats.KeyValueConfig) nats.StreamConfig {
	history := int64(1)
	if kv.History > 0 {
		history = int64(kv.History)
	}
	maxBytes := kv.MaxBytes
	if maxBytes == 0 {
		maxBytes = -1
	}
	maxMsgSize := kv.MaxValueSize
	if maxMsgSize == 0 {
		maxMsgSize = -1
	}
	duplicates := 2 * time.Minute
	if kv.TTL > 0 && kv.TTL < duplicates {
		duplicates = kv.TTL
	}
	return nats.StreamConfig{
		Name:              "KV_" + kv.Bucket,
		Subjects:          []string{"$KV." + kv.Bucket + ".>"},
		MaxMsgsPerSubject: history,
		MaxBytes:          maxBytes,
		MaxAge:            kv.TTL,
		MaxMsgSize:        maxMsgSize,
		Storage:           kv.Storage,
		Replicas:          max(kv.Replicas, 1),
		AllowRollup:       true,
		DenyDelete:        true,
		Duplicates:        duplicates,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		AllowDirect:       true,
		Discard:           nats.DiscardNew,
	}
}

// Info is a stream's info as STREAM.INFO and STREAM.LIST answer it, read whole: nats.go's
// StreamInfo, and the settings of a nats-server newer than nats.go v1.55.0 decodes, which a census
// must still see. It decodes from that JSON (UnmarshalJSON).
type Info struct {
	nats.StreamInfo
	// AllowMsgSchedules is config.allow_msg_schedules: messages the server publishes later, on a
	// subject the message names.
	AllowMsgSchedules bool
}

// UnmarshalJSON reads raw, one stream's info as nats-server sends it: nats.go's StreamInfo, and
// config.allow_msg_schedules beside it.
func (i *Info) UnmarshalJSON(raw []byte) error {
	var newer struct {
		Config struct {
			AllowMsgSchedules bool `json:"allow_msg_schedules"`
		} `json:"config"`
	}
	if err := json.Unmarshal(raw, &newer); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &i.StreamInfo); err != nil {
		return err
	}
	i.AllowMsgSchedules = newer.Config.AllowMsgSchedules
	return nil
}

// The settings of a stream's configuration through which the server writes with no client
// (ServerWrites), by their names in nats-server's stream configuration.
const (
	SettingSources                = "sources"
	SettingMirror                 = "mirror"
	SettingRePublish              = "republish"
	SettingSubjectTransform       = "subject_transform"
	SettingMsgSchedules           = "allow_msg_schedules"
	SettingSubjectDeleteMarkerTTL = "subject_delete_marker_ttl"
)

// ServerWrite is one setting of a stream's configuration through which the server writes with no
// client: it reads another stream into this one (sources, mirror), hands each message it stores to
// another subject (republish), stores it under another subject (subject_transform), publishes a
// message later on a subject the message names (allow_msg_schedules), or stores a delete marker on
// a subject whose last message it removes by the stream's age or a message's TTL
// (subject_delete_marker_ttl).
type ServerWrite struct {
	// Setting is the setting's name in nats-server's stream configuration (SettingSources and the
	// rest).
	Setting string
	// Value is what the setting holds, as a person reads it: the sources' names, the mirror's name,
	// a republish's or a subject transform's source -> destination, true, or the markers' TTL.
	Value string
	// Off is what the setting holds when it is off, as a person reads it: none, false or 0s.
	Off string
}

// String is w as a finding names it, its value quoted (%q), since a client holding the stream's
// STREAM.UPDATE chooses it: sources from "<names>", mirror of "<name>", republish or
// subject_transform "<source> -> <destination>", allow_msg_schedules, or subject_delete_marker_ttl
// <duration>, a duration this package formats.
func (w ServerWrite) String() string {
	switch w.Setting {
	case SettingSources:
		return fmt.Sprintf("sources from %q", w.Value)
	case SettingMirror:
		return fmt.Sprintf("mirror of %q", w.Value)
	case SettingMsgSchedules:
		return w.Setting
	case SettingSubjectDeleteMarkerTTL:
		return w.Setting + " " + w.Value
	}
	return fmt.Sprintf("%s %q", w.Setting, w.Value)
}

// SubjectDeleteMarkers is config's subject_delete_marker_ttl as ServerWrites names it, and false
// when it is unset (SubjectDeleteMarkerTTL of 0 or less): with it set, nats-server stores a delete
// marker, with no client, on each subject whose last message it removes by the stream's age or a
// message's TTL. No declared row sets it (topology's TestEveryDeclaredRowLeavesSubjectDeleteMarkerTTLUnset),
// and a held command refuses a store whose configuration sets it before it sends any store write.
func SubjectDeleteMarkers(config nats.StreamConfig) (ServerWrite, bool) {
	if config.SubjectDeleteMarkerTTL <= 0 {
		return ServerWrite{}, false
	}
	return ServerWrite{Setting: SettingSubjectDeleteMarkerTTL, Value: config.SubjectDeleteMarkerTTL.String(), Off: "0s"}, true
}

// ServerWrites names each setting of info's configuration through which the server writes with no
// client, in this order: sources, mirror, republish, subject_transform, allow_msg_schedules and
// subject_delete_marker_ttl. It is the one reading of them: the writer hold's preflight, census and
// postcheck refuse a protected stream by it, the census updates a declared stream back without
// them, and Drift names each as a difference.
func ServerWrites(info Info) []ServerWrite {
	config := info.Config
	var writes []ServerWrite
	if len(config.Sources) > 0 {
		writes = append(writes, ServerWrite{Setting: SettingSources, Value: strings.Join(sourceNames(config.Sources), ", "), Off: "none"})
	}
	if config.Mirror != nil {
		writes = append(writes, ServerWrite{Setting: SettingMirror, Value: config.Mirror.Name, Off: "none"})
	}
	if config.RePublish != nil {
		writes = append(writes, ServerWrite{Setting: SettingRePublish, Value: config.RePublish.Source + " -> " + config.RePublish.Destination, Off: "none"})
	}
	if config.SubjectTransform != nil {
		writes = append(writes, ServerWrite{Setting: SettingSubjectTransform, Value: config.SubjectTransform.Source + " -> " + config.SubjectTransform.Destination, Off: "none"})
	}
	if info.AllowMsgSchedules {
		writes = append(writes, ServerWrite{Setting: SettingMsgSchedules, Value: "true", Off: "false"})
	}
	if markers, ok := SubjectDeleteMarkers(config); ok {
		writes = append(writes, markers)
	}
	return writes
}

// Difference is one setting in which a deployed stream differs from the build's configuration.
type Difference struct {
	// Setting is the setting's name in nats-server's stream configuration: num_replicas,
	// subjects, sources, republish and the rest.
	Setting string
	// Want and Got are the build's value and the deployed one, as a person reads them.
	Want, Got string
	// Raise is a difference the operator's update makes good by today's reconcile rules
	// (internal/bus/stream.go): copies below the deployment's count, a byte limit below its own,
	// a subject the notification stream lacks, the session bucket's age, and the settings a start
	// puts back on the notification stream (its age, duplicate window, discard, consumer cap and
	// id). Every other difference stops the update, naming the stream.
	Raise bool
}

func (d Difference) String() string {
	return fmt.Sprintf("%s is %s, want %s", d.Setting, d.Got, d.Want)
}

// Drift is every setting in which info, the deployed stream's info, differs from s, its
// declared stream: the copies against the deployment's count (s.Config.Replicas), for every
// stream; each setting through which the server writes with no client (ServerWrites: a source, a
// mirror, a republish, a subject transform, a message schedule); a sealed stream and a per-message
// TTL, which nats-server cannot turn off, as it cannot message schedules; the storage and
// retention; and the settings the build fixes for its kind. A deployed setting above the build's
// where the build only raises (copies, the notification stream's subjects, byte limit and consumer
// cap) is no difference. A transient stream has no configuration to drift from.
func Drift(s Stream, info Info) []Difference {
	if s.Transient {
		return nil
	}
	got, want := info.Config, s.Config
	var drift []Difference
	add := func(setting string, raise bool, wantValue, gotValue any) {
		drift = append(drift, Difference{Setting: setting, Want: fmt.Sprint(wantValue), Got: fmt.Sprint(gotValue), Raise: raise})
	}
	if got.Replicas < want.Replicas {
		add("num_replicas", true, want.Replicas, got.Replicas)
	}
	for _, write := range ServerWrites(info) {
		// The value is the stream's own text, which a client holding its STREAM.UPDATE chose, so it
		// is quoted wherever a report prints it; allow_msg_schedules holds only true, and
		// subject_delete_marker_ttl a duration this package formats.
		value := fmt.Sprintf("%q", write.Value)
		if write.Setting == SettingMsgSchedules || write.Setting == SettingSubjectDeleteMarkerTTL {
			value = write.Value
		}
		add(write.Setting, false, write.Off, value)
	}
	if got.Sealed {
		add("sealed", false, false, true)
	}
	if got.AllowMsgTTL {
		add("allow_msg_ttl", false, false, true)
	}
	if got.Storage != want.Storage {
		add("storage", false, want.Storage, got.Storage)
	}
	if got.Retention != want.Retention {
		add("retention", false, want.Retention, got.Retention)
	}
	switch {
	case s.Name == bus.Stream:
		drift = append(drift, notificationDrift(want, got)...)
	case s.Bucket != nil:
		drift = append(drift, bucketDrift(s, want, got)...)
	default:
		if !slices.Equal(got.Subjects, want.Subjects) {
			add("subjects", false, want.Subjects, got.Subjects)
		}
		if got.MaxBytes != want.MaxBytes {
			add("max_bytes", false, want.MaxBytes, got.MaxBytes)
		}
	}
	return drift
}

// notificationDrift is what a start reconciles on the notification stream (ensureStreamWithConfig),
// each a raise: a subject the build carries that the stream lacks, its age, duplicate window and
// discard, a byte limit below the deployment's, a consumer cap below the build's, and a missing
// stream id.
func notificationDrift(want, got nats.StreamConfig) []Difference {
	var drift []Difference
	raise := func(setting string, wantValue, gotValue any) {
		drift = append(drift, Difference{Setting: setting, Want: fmt.Sprint(wantValue), Got: fmt.Sprint(gotValue), Raise: true})
	}
	if missing := slices.DeleteFunc(slices.Clone(want.Subjects), func(subject string) bool { return slices.Contains(got.Subjects, subject) }); len(missing) > 0 {
		raise("subjects", "also "+strings.Join(missing, ", "), got.Subjects)
	}
	if got.MaxAge != want.MaxAge {
		raise("max_age", want.MaxAge, got.MaxAge)
	}
	if got.Duplicates != want.Duplicates {
		raise("duplicate_window", want.Duplicates, got.Duplicates)
	}
	if got.Discard != want.Discard {
		raise("discard", want.Discard, got.Discard)
	}
	if want.MaxBytes > 0 && (got.MaxBytes <= 0 || got.MaxBytes < want.MaxBytes) {
		raise("max_bytes", want.MaxBytes, got.MaxBytes)
	}
	if want.MaxConsumers > 0 && got.MaxConsumers > 0 && got.MaxConsumers < want.MaxConsumers {
		raise("max_consumers", want.MaxConsumers, got.MaxConsumers)
	}
	if got.Metadata[bus.StreamIDMetadataKey] == "" {
		raise("metadata."+bus.StreamIDMetadataKey, "an id", "none")
	}
	return drift
}

// bucketDrift is how a bucket's stream differs from the one nats.go makes for its declared
// configuration (BucketStreamConfig): its one subject, history, byte, size and message limits,
// roll-ups, deletes, direct gets and discard, and its age, which the operator raises on the
// session bucket alone, the one bucket whose age is a deployment setting (bus.SessionMaxAgeEnvVar).
func bucketDrift(s Stream, want, got nats.StreamConfig) []Difference {
	var drift []Difference
	add := func(setting string, raise bool, wantValue, gotValue any) {
		drift = append(drift, Difference{Setting: setting, Want: fmt.Sprint(wantValue), Got: fmt.Sprint(gotValue), Raise: raise})
	}
	if !slices.Equal(got.Subjects, want.Subjects) {
		add("subjects", false, want.Subjects, got.Subjects)
	}
	if got.MaxAge != want.MaxAge {
		add("max_age", s.Bucket.Bucket == bus.SessionBucket, want.MaxAge, got.MaxAge)
	}
	for _, field := range []struct {
		setting   string
		want, got any
	}{
		{"max_msgs_per_subject", want.MaxMsgsPerSubject, got.MaxMsgsPerSubject},
		{"max_bytes", want.MaxBytes, got.MaxBytes},
		{"max_msg_size", want.MaxMsgSize, got.MaxMsgSize},
		{"max_msgs", want.MaxMsgs, got.MaxMsgs},
		{"allow_rollup_hdrs", want.AllowRollup, got.AllowRollup},
		{"deny_delete", want.DenyDelete, got.DenyDelete},
		{"deny_purge", want.DenyPurge, got.DenyPurge},
		{"allow_direct", want.AllowDirect, got.AllowDirect},
		{"mirror_direct", want.MirrorDirect, got.MirrorDirect},
		{"discard", want.Discard, got.Discard},
	} {
		if field.want != field.got {
			add(field.setting, false, field.want, field.got)
		}
	}
	return drift
}

// sourceNames are the names of sources, in their order, passing over an entry that holds none.
func sourceNames(sources []*nats.StreamSource) []string {
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		if source != nil {
			names = append(names, source.Name)
		}
	}
	return names
}

// Ensure makes stream on conn, through js, with the build's configuration when the server has
// none, or raises the one it has by a start's own rules: the notification stream by a start's
// create and reconcile (bus.EnsureNotificationStream: subjects only added, limits only raised, its
// id kept), a bucket by its program's own open (bus.EnsureKeyValue, which makes a missing one or
// raises its copies) and, for the session bucket, its age (bus.SetKeyValueMaxAge), and
// MeasureStream by a create when it is missing and a raise of its copies when it has fewer. A
// copied bucket (Stream.Copied) it only opens and raises: bus.EnsureKeyValue makes none, but on a
// connection a test fixture marked as its own (bus.CreateCopiedBucketsOn), and answers a missing
// one bus.ErrBucketMissing, so the caller makes it first, as `envoy-infra buckets` does in a
// deployment (bus.CreateCopiedBucket). conn must be a connection no client beside the auth service
// owns (bus.StreamsOperatorMadeEnvVar), whose grant holds the creates and updates: the operator's
// inside a hold (envoy-infra streams update), or a test's or a dev stack's own admin user. A
// transient stream is the hold's own to make, and is refused.
func Ensure(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	switch {
	case stream.Transient:
		return fmt.Errorf("%s is the writer hold's to make", stream.Name)
	case stream.Name == bus.Stream:
		_, err := bus.EnsureNotificationStream(ctx, conn, js, stream.Config)
		return err
	case stream.Bucket == nil:
		info, err := js.StreamInfo(stream.Name, nats.Context(ctx))
		if errors.Is(err, nats.ErrStreamNotFound) {
			config := stream.Config
			_, err = js.AddStream(&config, nats.Context(ctx))
			return err
		}
		if err != nil || info.Config.Replicas >= stream.Config.Replicas {
			return err
		}
		raised := info.Config
		raised.Replicas = stream.Config.Replicas
		_, err = js.UpdateStream(&raised, nats.Context(ctx))
		return err
	}
	if _, err := bus.EnsureKeyValue(ctx, conn, js, stream.Bucket); err != nil {
		return err
	}
	if stream.Bucket.Bucket == bus.SessionBucket {
		if _, err := bus.SetKeyValueMaxAge(ctx, conn, js, bus.SessionBucket, stream.Bucket.TTL); err != nil {
			return err
		}
	}
	return nil
}

// EnsureStreams makes or raises every protected stream of the declared set under settings on conn
// (Ensure), in Declared's order, and stops at the first that fails, naming it. It is how a test's
// fixture and a dev stack make their streams as their own admin user before any program connects
// beside the auth service, which makes none (bus.StreamsOperatorMadeEnvVar); in a deployment the
// operator's update makes them (envoy-infra streams update). It makes no copied bucket (Ensure):
// its caller makes those first, and a missing one stops it with bus.ErrBucketMissing.
func EnsureStreams(ctx context.Context, conn *nats.Conn, settings Settings) error {
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	if err != nil {
		return err
	}
	for _, stream := range Declared(settings) {
		if !stream.Protected || stream.Transient {
			continue
		}
		if err := Ensure(ctx, conn, js, stream); err != nil {
			return fmt.Errorf("make %s: %w", stream.Name, err)
		}
	}
	return nil
}
