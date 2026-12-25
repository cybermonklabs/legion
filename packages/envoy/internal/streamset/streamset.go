// Package streamset is the set of JetStream streams Envoy declares, each with the build's fixed
// configuration: every row of the topology table (topology.DeclaredFor), the merge-state bucket,
// which the table does not declare yet, and the writer hold's barrier
// (natsgrant.HoldBarrierStream). Beside the auth service no program but the operator makes or
// changes a stream (natsgrant.ForCallout, bus.StreamsOperatorMadeEnvVar): the operator makes and
// updates every stream from this set at deploy time, and reads each against it
// (packages/envoy/infra/streams, envoy-infra streams).
package streamset

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Settings are what a deployment, or a fixture, sets of the declared streams' configuration.
type Settings struct {
	// Replicas is every stream's copies in place of its row's, for a server that keeps fewer than the
	// table's, as a test's or a dev stack's one node does; 0 keeps each row's.
	Replicas int
	// SessionMaxAge is ENVOY_SESSION_MAX_AGE, the session bucket's age, the topology table's one
	// input (topology.Inputs); 0 is the table's default.
	SessionMaxAge time.Duration
	// NotificationsAllowMsgTTL is ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL: the notification stream allows
	// per-message TTL (bus.WithStreamMessageTTL).
	NotificationsAllowMsgTTL bool
}

func (s Settings) replicas(row int) int { return cmp.Or(s.Replicas, row) }

// MeasureStream is ENVOY_MEASURE (natsgrant.MeasureStream), a stream on subjects of its own,
// envoy-measure.>, which no grant publishes on, declared by the topology table. The operator makes
// and updates it inside a hold (envoy-infra streams update, Update), and no other client makes,
// changes or removes it: its configuration would be the caller's choosing. It is the one stream
// that is not protected (Protected: the writer hold does not hold it).
const MeasureStream = natsgrant.MeasureStream

// Stream is one declared stream.
type Stream struct {
	// Name is the stream's name, KV_<bucket> for a bucket.
	Name string
	// Protected is every stream but MeasureStream: only the operator, under a hold, makes or
	// changes one. It is not the list of streams the hold's preflight reads (HoldStreams), which
	// leaves out the table's other stores and the hold's barrier.
	Protected bool
	// Transient is the writer hold's barrier (natsgrant.HoldBarrierStream), which the hold makes and
	// removes: the census keeps it while it stands, and nothing else makes it or misses it.
	Transient bool
	// Copied is a bucket a listener keeps a watcher-fed copy of (topology.Store.Copied). Only the
	// operator's `envoy-infra buckets` makes one: a write one of them acknowledged is lost when it is
	// deleted and made again, and its writer was told it landed. So Update raises a deployed copied
	// bucket, and reports a missing one, naming `envoy-infra buckets create`, without making it.
	Copied bool
	// Bucket is a KV bucket's configuration; nil for a stream that is no bucket.
	Bucket *nats.KeyValueConfig
	// Config is the stream's configuration: a row's is the table's rendering of it, its topology
	// stamps among it (topology.Store.Config), and any other bucket's the stream nats.go makes for
	// Bucket (BucketStreamConfig).
	Config nats.StreamConfig
	// Row is the topology table's row the stream comes from, at Config's copies, and nil for
	// a stream the table does not declare: streams update applies a row by the topology service's own
	// rules (internal/topology.Apply), and streams check compares it by them (internal/topology.Check).
	Row *topology.Store
}

// Makeable reports whether a fixture can make the stream: every one but the hold's barrier, which
// the hold makes, and a row whose byte limit its owners owe.
func (s Stream) Makeable() bool {
	return !s.Transient && (s.Row == nil || s.Row.Config().MaxBytes > 0)
}

// Declared is the declared set under s: the topology table at s's session age
// (topology.DeclaredFor), as DeclaredFrom declares it.
func Declared(s Settings) []Stream {
	return DeclaredFrom(topology.DeclaredFor(topology.Inputs{SessionMaxAge: s.SessionMaxAge}), s)
}

// DeclaredFrom is the declared set under s whose rows are table, in a fixed order: each row in the
// table's order, then each bucket the build's programs open that the table does not declare
// (unlistedBuckets), and the hold's barrier. A row is a stream, a bucket's KV_ stream or an object
// store's OBJ_ stream, named and configured as the table gives it (topology.Store.Name and Config),
// at s's copies where s sets them, and ENVOY_NOTIFICATIONS' with per-message TTL where s allows it.
// It changes no row of table.
func DeclaredFrom(table []topology.Store, s Settings) []Stream {
	streams := make([]Stream, 0, len(table)+2)
	for _, row := range table {
		row = under(row, s)
		streams = append(streams, Stream{Name: row.Name(), Protected: row.Name() != MeasureStream, Copied: row.Copied, Bucket: row.Bucket, Config: row.Config(), Row: &row})
	}
	streams = append(streams, unlistedBuckets(table, s)...)
	return append(streams, Stream{Name: natsgrant.HoldBarrierStream, Protected: true, Transient: true})
}

func under(row topology.Store, s Settings) topology.Store {
	switch {
	case row.Stream != nil:
		stream := *row.Stream
		stream.Replicas = s.replicas(stream.Replicas)
		if stream.Name == bus.Stream {
			stream.AllowMsgTTL = s.NotificationsAllowMsgTTL
		}
		row.Stream = &stream
	case row.Bucket != nil:
		bucket := *row.Bucket
		bucket.Replicas = s.replicas(bucket.Replicas)
		row.Bucket = &bucket
	case row.Object != nil:
		object := *row.Object
		object.Replicas = s.replicas(object.Replicas)
		row.Object = &object
	}
	row.Consumers = slices.Clone(row.Consumers)
	for i := range row.Consumers {
		if config := &row.Consumers[i].Config; config.Replicas > 0 {
			config.Replicas = s.replicas(config.Replicas)
		}
	}
	return row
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
// agent registry, the merge-state records, the spent DPoP proofs and the webhook redelivery
// records, each one whose STREAM.INFO the prepare grant holds (natsgrant.Operator). The names come
// from internal/bus, never from the grant, so a grant that loses one of them leaves the preflight
// UNKNOWN on it rather than blind to it. The preflight refuses one that the server writes with no
// client, so the census (envoy-infra streams census) updates none of them back; a declared stream
// outside them that the server writes, the census updates back to the build's configuration. Each
// call returns a fresh slice.
func HoldStreams() []string {
	names := []string{bus.Stream, "KV_" + bus.SessionConsumersBucket}
	for _, bucket := range bus.CopiedBuckets() {
		names = append(names, "KV_"+bucket)
	}
	return append(names, "KV_"+bus.LegionAgentBucket, "KV_"+bus.MergeStateBucket, "KV_"+bus.DPoPProofBucket, "KV_"+bus.WebhookRedeliveryBucket)
}

// unlistedBuckets are the buckets the build's programs open that no row of table declares, at s's
// copies or the table's: the merge-state records, on file, with one revision, no age and no byte limit
// (internal/mergestate), until their owner adds their row.
func unlistedBuckets(table []topology.Store, s Settings) []Stream {
	name := "KV_" + bus.MergeStateBucket
	if slices.ContainsFunc(table, func(row topology.Store) bool { return row.Name() == name }) {
		return nil
	}
	bucket := &nats.KeyValueConfig{Bucket: bus.MergeStateBucket, Storage: nats.FileStorage, Replicas: s.replicas(topology.Replicas)}
	return []Stream{{Name: name, Protected: true, Bucket: bucket, Config: BucketStreamConfig(bucket)}}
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
	SettingSources          = "sources"
	SettingMirror           = "mirror"
	SettingRePublish        = "republish"
	SettingSubjectTransform = "subject_transform"
	SettingMsgSchedules     = "allow_msg_schedules"
)

// ServerWrite is one setting of a stream's configuration through which the server writes with no
// client: it reads another stream into this one (sources, mirror), hands each message it stores to
// another subject (republish), stores it under another subject (subject_transform), or publishes a
// message later on a subject the message names (allow_msg_schedules).
type ServerWrite struct {
	// Setting is the setting's name in nats-server's stream configuration (SettingSources and the
	// rest).
	Setting string
	// Value is what the setting holds, as a person reads it: the sources' names, the mirror's name,
	// a republish's or a subject transform's source -> destination, or true.
	Value string
	// Off is what the setting holds when it is off, as a person reads it: none, or false.
	Off string
}

// String is w as a finding names it, its value quoted (%q), since a client holding the stream's
// STREAM.UPDATE chooses it: sources from "<names>", mirror of "<name>", republish or
// subject_transform "<source> -> <destination>", or allow_msg_schedules.
func (w ServerWrite) String() string {
	switch w.Setting {
	case SettingSources:
		return fmt.Sprintf("sources from %q", w.Value)
	case SettingMirror:
		return fmt.Sprintf("mirror of %q", w.Value)
	case SettingMsgSchedules:
		return w.Setting
	}
	return fmt.Sprintf("%s %q", w.Setting, w.Value)
}

// ServerWrites names each setting of info's configuration through which the server writes with no
// client, in this order: sources, mirror, republish, subject_transform and allow_msg_schedules. It
// is the one reading of them: the writer hold's preflight, census and postcheck refuse a protected
// stream by it, the census updates a declared stream back without them, and Drift names each as a
// difference.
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
	return writes
}

// Difference is one setting in which a deployed stream differs from the build's configuration.
type Difference struct {
	// Setting is the setting's name in nats-server's stream configuration: num_replicas,
	// subjects, sources, republish and the rest.
	Setting string
	// Want and Got are the build's value and the deployed one, as a person reads them.
	Want, Got string
	// Raise is a difference the operator's update makes good, copies below the deployment's count.
	// Every other difference stops the update, naming the stream.
	Raise bool
}

func (d Difference) String() string {
	return fmt.Sprintf("%s is %s, want %s", d.Setting, d.Got, d.Want)
}

// Drift is every setting in which info, the deployed info of s, a bucket no row of the topology
// table declares, differs from the build's configuration: fewer copies than the deployment's count
// (s.Config.Replicas); each setting through which the server writes with no client (ServerWrites: a
// source, a mirror, a republish, a subject transform, a message schedule); a sealed stream and a
// per-message TTL, which nats-server cannot turn off, as it cannot message schedules; the storage
// and retention; and the settings nats.go gives a bucket's stream. More copies than the count is no
// difference. A row of the table is compared by the topology service's rules
// (internal/topology.Check).
func Drift(s Stream, info Info) []Difference {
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
		// is quoted wherever a report prints it; allow_msg_schedules holds only true.
		value := fmt.Sprintf("%q", write.Value)
		if write.Setting == SettingMsgSchedules {
			value = write.Value
		}
		add(write.Setting, false, write.Off, value)
	}
	if got.Sealed {
		add("sealed", false, false, true)
	}
	if got.AllowMsgTTL && !want.AllowMsgTTL {
		add("allow_msg_ttl", false, false, true)
	}
	if got.Storage != want.Storage {
		add("storage", false, want.Storage, got.Storage)
	}
	if got.Retention != want.Retention {
		add("retention", false, want.Retention, got.Retention)
	}
	return append(drift, bucketDrift(want, got)...)
}

// bucketDrift is how a bucket's stream differs from the one nats.go makes for its declared
// configuration (BucketStreamConfig): its one subject, age, history, byte, size and message limits,
// roll-ups, deletes, direct gets and discard.
func bucketDrift(want, got nats.StreamConfig) []Difference {
	var drift []Difference
	add := func(setting string, wantValue, gotValue any) {
		drift = append(drift, Difference{Setting: setting, Want: fmt.Sprint(wantValue), Got: fmt.Sprint(gotValue)})
	}
	if !slices.Equal(got.Subjects, want.Subjects) {
		add("subjects", want.Subjects, got.Subjects)
	}
	for _, field := range []struct {
		setting   string
		want, got any
	}{
		{"max_age", want.MaxAge, got.MaxAge},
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
			add(field.setting, field.want, field.got)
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

// Ensure makes stream, a bucket no row of the topology table declares, on conn, through js, with
// the build's configuration when the server has none, or raises the copies of the one it has, by its
// program's own open (bus.EnsureKeyValue). It refuses a row of the table, which the topology
// service's rules make and change (internal/topology.Apply), and the hold's barrier, which the hold
// makes. conn must be a connection no client beside the auth service owns
// (bus.StreamsOperatorMadeEnvVar), whose grant holds the creates and updates: the operator's inside
// a hold (envoy-infra streams update), or a test's or a dev stack's own admin user.
func Ensure(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	if stream.Transient || stream.Row != nil {
		return fmt.Errorf("%s is not a bucket the build declares outside the topology table", stream.Name)
	}
	_, err := bus.EnsureKeyValue(ctx, conn, js, stream.Bucket)
	return err
}

// EnsureFixture makes or raises stream on conn as a test's fixture and a dev stack do, as their own
// admin user: a row of the topology table by the topology service's rules (internal/topology.Apply)
// as held provisioning applies it, with no consumer, with no max_msg_size where the row's is owed,
// and a missing copied bucket made as any other, and any other bucket as Ensure does. In a
// deployment the operator's update makes the streams (envoy-infra streams update), which leaves a
// row whose limit is owed, and makes no copied bucket.
func EnsureFixture(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	if stream.Row == nil {
		return Ensure(ctx, conn, js, stream)
	}
	row := *stream.Row
	row.Consumers, row.MaxMsgSizeOwed, row.Copied = nil, nil, false
	_, err := reconcile.Apply(ctx, conn, []topology.Store{row}, reconcile.Options{Provision: true})
	return err
}

// EnsureStreams makes or raises every protected stream of the declared set under settings that a
// fixture can make (Stream.Makeable) on conn (EnsureFixture), in Declared's order, before any
// program connects beside the auth service, which makes none (bus.StreamsOperatorMadeEnvVar). It
// stops at the first that fails, naming it.
func EnsureStreams(ctx context.Context, conn *nats.Conn, settings Settings) error {
	js, err := conn.JetStream(nats.MaxWait(10 * time.Second))
	if err != nil {
		return err
	}
	for _, stream := range Declared(settings) {
		if !stream.Protected || !stream.Makeable() {
			continue
		}
		if err := EnsureFixture(ctx, conn, js, stream); err != nil {
			return fmt.Errorf("make %s: %w", stream.Name, err)
		}
	}
	return nil
}
