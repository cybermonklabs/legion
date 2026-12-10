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
	"github.com/sjawhar/envoy/topology"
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
// envoy-measure.>, which no grant publishes on, declared by its row of topology.Declared. The
// operator makes and raises it inside a hold (envoy-infra streams update, Update), and no other
// client makes, changes or removes it: its configuration would be the caller's choosing. Its
// copies are held to the deployment's count like every other stream's (Drift).
const MeasureStream = natsgrant.MeasureStream

// Stream is one declared stream.
type Stream struct {
	// Name is the stream's name: ENVOY_NOTIFICATIONS, KV_<bucket>, a stream topology.Declared
	// names (ENVOY_CI_REVISIONS, ENVOY_MEASURE) or the hold's barrier.
	Name string
	// Protected is a stream EnsureStreams makes for a test's fixture or a dev stack:
	// ENVOY_NOTIFICATIONS, every bucket of bus.ListenerBuckets, the webhook redelivery bucket and
	// the Legion task bucket, which in a deployment only the operator, under a hold, makes or
	// changes. The other rows of topology.Declared (ENVOY_CI_REVISIONS, the listener state bucket
	// and MeasureStream) are not: the operator's update makes them as it makes every row (Update),
	// and EnsureStreams leaves them, since a fixture's store need not hold ENVOY_CI_REVISIONS' byte
	// limit. It is neither the list of streams the hold's preflight reads (HoldStreams) nor the
	// writer hold's boundary, which covers every declared store.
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
// bus.ListenerBuckets in its order and the webhook redelivery bucket; then every row of
// topology.Declared (tableRow), its buckets in the table's order (the listener state bucket and
// the Legion task bucket) before its streams in the table's order (ENVOY_CI_REVISIONS and
// MeasureStream); and the hold's barrier last. The rows outside the table are kept only while the
// table names no store of their name. No private-projects stream is declared: the privacy answer
// is Dispatch's, read through the broker, so a KV_envoy_private_projects is undeclared like any
// other stream.
func Declared(s Settings) []Stream {
	table := topology.Declared()
	var streams []Stream
	keep := func(stream Stream) {
		if !slices.ContainsFunc(table, func(store topology.Store) bool { return store.Name() == stream.Name }) {
			streams = append(streams, stream)
		}
	}
	keep(Stream{Name: bus.Stream, Protected: true, Config: bus.NotificationStreamConfig(s.replicas(), s.StreamMaxBytes)})
	copied := bus.CopiedBuckets()
	for _, name := range append(bus.ListenerBuckets(), bus.WebhookRedeliveryBucket) {
		bucket := BucketConfig(name, s)
		keep(Stream{Name: "KV_" + name, Protected: true, Copied: slices.Contains(copied, name), Bucket: bucket, Config: BucketStreamConfig(bucket)})
	}
	for _, store := range table {
		if store.Bucket != nil {
			streams = append(streams, tableRow(store, s))
		}
	}
	for _, store := range table {
		if store.Bucket == nil {
			streams = append(streams, tableRow(store, s))
		}
	}
	keep(Stream{Name: natsgrant.HoldBarrierStream, Protected: true, Transient: true})
	return streams
}

// tableRow is store, a row of topology.Declared, as a declared stream under s: the row's
// configuration, a bucket's as nats.go makes its stream (BucketStreamConfig), at the deployment's
// copies in place of the table's, with the metadata the row declares (its topology stamps), which
// a create carries. Of the table's rows only the Legion task bucket is Protected, as it was before
// the table held it.
func tableRow(store topology.Store, s Settings) Stream {
	if store.Bucket != nil {
		bucket := *store.Bucket
		bucket.Replicas = s.replicas()
		return Stream{Name: store.Name(), Protected: bucket.Bucket == legiontasks.Bucket, Bucket: &bucket, Config: BucketStreamConfig(&bucket)}
	}
	config := *store.Stream
	config.Replicas = s.replicas()
	return Stream{Name: store.Name(), Config: config}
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
// the operator makes it with, for a bucket outside topology.Declared: a copied bucket's is the one
// it is created with (bus.CopiedBucketConfig: the interest and role-claim buckets, the session
// registry, here at the deployment's age, the known-session store and the CI state), and then the
// Legion agent registry with one entry of history (internal/legionagents), the spent proofs
// (cmd/listener/brokerauth.go) and Dispatch's webhook redelivery state
// (internal/dispatch/redeliver, at bus.WebhookRedeliveryRetention). Every one is on file at the
// deployment's copies. A bucket it does not know is nil.
func BucketConfig(bucket string, s Settings) *nats.KeyValueConfig {
	if copied, ok := bus.CopiedBucketConfig(bucket, s.replicas()); ok {
		if bucket == bus.SessionBucket && s.SessionMaxAge > 0 {
			copied.TTL = s.SessionMaxAge
		}
		return &copied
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
// One that is none of Raise, Lowering and Immutable stops the operator's update at its stream,
// in Declared's order, naming it: only a census or a restore puts it right.
type Difference struct {
	// Setting is the setting's name in nats-server's stream configuration: num_replicas,
	// subjects, sources, republish and the rest.
	Setting string
	// Want and Got are the build's value and the deployed one, as a person reads them.
	Want, Got string
	// Raise is a difference the operator's update makes good: copies below the deployment's
	// count; a byte, message, per-subject message or age limit the build's value raises, a finite
	// one to a larger one or to none, on every kind of store (limitDrift); a subject the
	// notification stream lacks, and the settings a start puts back on it (its duplicate window,
	// discard, consumer cap and id).
	Raise bool
	// Lowering is a byte, message, per-subject message or age limit the build's value would lower
	// (IsLowering): no limit to a finite one, or a finite one to a smaller one. The operator's
	// update refuses every one, naming the store and both values, before it sends any store create
	// or update (Lowerings).
	Lowering bool
	// Immutable is a support flag nats-server changes on no update of an existing stream: its
	// storage, a seal, a per-message TTL or message schedules turned on, deny delete or deny purge
	// turned off. The update refuses it as it refuses a Lowering, and never deletes and makes the
	// stream again to change it.
	Immutable bool
}

func (d Difference) String() string {
	return fmt.Sprintf("%s is %s, want %s", d.Setting, d.Got, d.Want)
}

// IsLowering reports whether setting a limit from got, the deployed value, to want would lower
// it, where a limit of 0 or less is no limit, above every finite one: no limit to a finite one,
// or a finite one to a smaller one. A finite limit to a larger one, or to none, is a raise. It
// reads a byte, message, per-subject message or age limit, and a replica count, which is never
// below 1 on a stream; Drift reports no lowered copy count, since the update keeps a deployed
// count above the deployment's.
func IsLowering(want, got int64) bool {
	return want > 0 && (got <= 0 || got > want)
}

// sameLimit reports whether want and got are the same limit, where every value of 0 or less is no
// limit.
func sameLimit(want, got int64) bool {
	return want == got || (want <= 0 && got <= 0)
}

// limitText is a limit as a difference shows it, an age as a duration, with "(no limit)" after a
// value of 0 or less.
func limitText(limit int64, age bool) string {
	text := fmt.Sprint(limit)
	if age {
		text = time.Duration(limit).String()
	}
	if limit <= 0 {
		text += " (no limit)"
	}
	return text
}

// Lowerings are the differences of Drift(s, info) that no update may make, in Drift's order:
// each Lowering and each Immutable flag. The operator's update reads every existing declared store
// first and refuses them all before it sends any store create or update.
func Lowerings(s Stream, info Info) []Difference {
	return slices.DeleteFunc(Drift(s, info), func(d Difference) bool { return !d.Lowering && !d.Immutable })
}

// drift collects one stream's differences in the order Drift finds them.
type drift []Difference

func (d *drift) add(setting string, wantValue, gotValue any, raise, immutable bool) {
	*d = append(*d, Difference{Setting: setting, Want: fmt.Sprint(wantValue), Got: fmt.Sprint(gotValue), Raise: raise, Immutable: immutable})
}

// stop adds a difference that stops the update at its stream.
func (d *drift) stop(setting string, wantValue, gotValue any) {
	d.add(setting, wantValue, gotValue, false, false)
}

// raise adds a difference the update makes good.
func (d *drift) raise(setting string, wantValue, gotValue any) {
	d.add(setting, wantValue, gotValue, true, false)
}

// immutable adds a support flag nats-server changes on no update.
func (d *drift) immutable(setting string, wantValue, gotValue any) {
	d.add(setting, wantValue, gotValue, false, true)
}

// Drift is every setting in which info, the deployed stream's info, differs from s, its
// declared stream: the copies against the deployment's count (s.Config.Replicas), for every
// stream; each setting through which the server writes with no client (ServerWrites: a source, a
// mirror, a republish, a subject transform, a message schedule, subject delete markers); the
// support flags nats-server changes on no update (Difference.Immutable); the retention; the byte,
// message, per-subject message and age limits of every kind of store, each a raise or a Lowering
// (limitDrift); and the settings the build fixes for its kind. Copies above the deployment's
// count, and the notification stream's subjects and consumer cap above the build's, are no
// difference. A transient stream has no configuration to drift from.
func Drift(s Stream, info Info) []Difference {
	if s.Transient {
		return nil
	}
	got, want := info.Config, s.Config
	var d drift
	if got.Replicas < want.Replicas {
		d.raise("num_replicas", want.Replicas, got.Replicas)
	}
	for _, write := range ServerWrites(info) {
		// The value is the stream's own text, which a client holding its STREAM.UPDATE chose, so it
		// is quoted wherever a report prints it; allow_msg_schedules holds only true, and
		// subject_delete_marker_ttl a duration this package formats.
		value := fmt.Sprintf("%q", write.Value)
		switch write.Setting {
		case SettingMsgSchedules:
			// nats-server turns message schedules off on no update.
			d.immutable(write.Setting, write.Off, write.Value)
			continue
		case SettingSubjectDeleteMarkerTTL:
			value = write.Value
		}
		d.stop(write.Setting, write.Off, value)
	}
	if got.Sealed {
		d.immutable("sealed", false, true)
	}
	if got.AllowMsgTTL {
		d.immutable("allow_msg_ttl", false, true)
	}
	if got.DenyDelete && !want.DenyDelete {
		d.immutable("deny_delete", false, true)
	}
	if got.DenyPurge && !want.DenyPurge {
		d.immutable("deny_purge", false, true)
	}
	if got.Storage != want.Storage {
		d.immutable("storage", want.Storage, got.Storage)
	}
	if got.Retention != want.Retention {
		d.stop("retention", want.Retention, got.Retention)
	}
	limits, _ := limitDrift(s, got)
	d = append(d, limits...)
	switch {
	case s.Name == bus.Stream:
		d = append(d, notificationDrift(want, got)...)
	case s.Bucket != nil:
		d = append(d, bucketDrift(want, got)...)
	default:
		if !slices.Equal(got.Subjects, want.Subjects) {
			d.stop("subjects", want.Subjects, got.Subjects)
		}
		if got.Discard != want.Discard {
			d.stop("discard", want.Discard, got.Discard)
		}
	}
	return d
}

// limitDrift is how got, a deployed configuration of s, differs from s's in its age, byte,
// message and per-subject message limits, where 0 or less is no limit: each a Lowering where the
// build's value lowers the deployed one (IsLowering) and a raise otherwise, on every kind of
// store; and got with each raise set to the build's value. The notification stream's byte,
// message and per-subject limits count only where the build sets one: a deployment with no
// ENVOY_STREAM_MAX_BYTES keeps the byte limit its stream has (bus.ParseStreamMaxBytes).
func limitDrift(s Stream, got nats.StreamConfig) ([]Difference, nats.StreamConfig) {
	want, raised := s.Config, got
	var drift []Difference
	check := func(setting string, wantLimit, gotLimit int64, age bool, set func(*nats.StreamConfig)) {
		if sameLimit(wantLimit, gotLimit) || (s.Name == bus.Stream && !age && wantLimit <= 0) {
			return
		}
		difference := Difference{Setting: setting, Want: limitText(wantLimit, age), Got: limitText(gotLimit, age)}
		if IsLowering(wantLimit, gotLimit) {
			difference.Lowering = true
		} else {
			difference.Raise = true
			set(&raised)
		}
		drift = append(drift, difference)
	}
	check("max_age", int64(want.MaxAge), int64(got.MaxAge), true, func(c *nats.StreamConfig) { c.MaxAge = want.MaxAge })
	check("max_bytes", want.MaxBytes, got.MaxBytes, false, func(c *nats.StreamConfig) { c.MaxBytes = want.MaxBytes })
	check("max_msgs", want.MaxMsgs, got.MaxMsgs, false, func(c *nats.StreamConfig) { c.MaxMsgs = want.MaxMsgs })
	check("max_msgs_per_subject", want.MaxMsgsPerSubject, got.MaxMsgsPerSubject, false, func(c *nats.StreamConfig) { c.MaxMsgsPerSubject = want.MaxMsgsPerSubject })
	return drift, raised
}

// notificationDrift is what a start reconciles on the notification stream (ensureStreamWithConfig)
// beside its limits, each a raise: a subject the build carries that the stream lacks, its
// duplicate window and discard, a consumer cap below the build's, and a missing stream id.
func notificationDrift(want, got nats.StreamConfig) []Difference {
	var d drift
	if missing := slices.DeleteFunc(slices.Clone(want.Subjects), func(subject string) bool { return slices.Contains(got.Subjects, subject) }); len(missing) > 0 {
		d.raise("subjects", "also "+strings.Join(missing, ", "), got.Subjects)
	}
	if got.Duplicates != want.Duplicates {
		d.raise("duplicate_window", want.Duplicates, got.Duplicates)
	}
	if got.Discard != want.Discard {
		d.raise("discard", want.Discard, got.Discard)
	}
	if want.MaxConsumers > 0 && got.MaxConsumers > 0 && got.MaxConsumers < want.MaxConsumers {
		d.raise("max_consumers", want.MaxConsumers, got.MaxConsumers)
	}
	if got.Metadata[bus.StreamIDMetadataKey] == "" {
		d.raise("metadata."+bus.StreamIDMetadataKey, "an id", "none")
	}
	return d
}

// bucketDrift is how a bucket's stream differs, beside its limits, from the one nats.go makes for
// its declared configuration (BucketStreamConfig): its one subject, size limit, roll-ups, direct
// gets, discard, and deletes or purges refused where the build refuses them, each a stop.
func bucketDrift(want, got nats.StreamConfig) []Difference {
	var d drift
	if !slices.Equal(got.Subjects, want.Subjects) {
		d.stop("subjects", want.Subjects, got.Subjects)
	}
	if !sameLimit(int64(want.MaxMsgSize), int64(got.MaxMsgSize)) {
		d.stop("max_msg_size", want.MaxMsgSize, got.MaxMsgSize)
	}
	for _, field := range []struct {
		setting   string
		want, got any
	}{
		{"allow_rollup_hdrs", want.AllowRollup, got.AllowRollup},
		{"allow_direct", want.AllowDirect, got.AllowDirect},
		{"mirror_direct", want.MirrorDirect, got.MirrorDirect},
		{"discard", want.Discard, got.Discard},
	} {
		if field.want != field.got {
			d.stop(field.setting, field.want, field.got)
		}
	}
	if want.DenyDelete && !got.DenyDelete {
		d.stop("deny_delete", true, false)
	}
	if want.DenyPurge && !got.DenyPurge {
		d.stop("deny_purge", true, false)
	}
	return d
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

// Ensure makes stream on conn, through js, with the build's configuration, the metadata its row
// declares among it, when the server has none, or raises the one it has: the notification stream
// by a start's create and reconcile (bus.EnsureNotificationStream: subjects only added, its id
// kept), a bucket by its program's own open (bus.EnsureKeyValue, which makes a missing one or
// raises its copies), and a stream that is neither by a create when it is missing; then, for a
// store it found, one update of its deployed configuration, every other setting and its metadata
// kept, with each raise Drift finds in its copies and its age, byte, message and per-subject
// message limits set to the build's value, on every kind of store (raise). It lowers no limit
// itself, but the notification stream's legacy reconcile sets its age and raises an unlimited byte
// limit to the deployment's: a caller that must not lower a store refuses Lowerings first, as the
// operator's update does. A copied bucket (Stream.Copied) it only opens and raises:
// bus.EnsureKeyValue makes none, but on a connection a test fixture marked as its own
// (bus.CreateCopiedBucketsOn), and answers a missing one bus.ErrBucketMissing, so the caller makes
// it first, as `envoy-infra buckets` does in a deployment (bus.CreateCopiedBucket). conn must be a
// connection no client beside the auth service owns (bus.StreamsOperatorMadeEnvVar), whose grant
// holds the creates and updates: the operator's inside a hold (envoy-infra streams update), or a
// test's or a dev stack's own admin user. A transient stream is the hold's own to make, and is
// refused.
func Ensure(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	switch {
	case stream.Transient:
		return fmt.Errorf("%s is the writer hold's to make", stream.Name)
	case stream.Name == bus.Stream:
		if _, err := bus.EnsureNotificationStream(ctx, conn, js, stream.Config); err != nil {
			return err
		}
	case stream.Bucket != nil:
		if _, err := bus.EnsureKeyValue(ctx, conn, js, stream.Bucket); err != nil {
			return err
		}
	default:
		info, err := js.StreamInfo(stream.Name, nats.Context(ctx))
		if errors.Is(err, nats.ErrStreamNotFound) {
			config := stream.Config
			_, err = js.AddStream(&config, nats.Context(ctx))
			return err
		}
		if err != nil {
			return err
		}
		return raise(ctx, js, stream, info.Config)
	}
	info, err := js.StreamInfo(stream.Name, nats.Context(ctx))
	if err != nil {
		return err
	}
	return raise(ctx, js, stream, info.Config)
}

// raise sends one update of got, stream's deployed configuration, with its copies raised to the
// deployment's count and each raise of its limits set (limitDrift), and nothing when it raises
// nothing. It lowers nothing, and keeps every other setting and the metadata got holds.
func raise(ctx context.Context, js nats.JetStreamContext, stream Stream, got nats.StreamConfig) error {
	limits, raised := limitDrift(stream, got)
	if got.Replicas >= stream.Config.Replicas && !slices.ContainsFunc(limits, func(d Difference) bool { return d.Raise }) {
		return nil
	}
	raised.Replicas = max(got.Replicas, stream.Config.Replicas)
	_, err := js.UpdateStream(&raised, nats.Context(ctx))
	return err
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
