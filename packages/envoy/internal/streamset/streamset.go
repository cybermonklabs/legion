// Package streamset is the set of JetStream streams Envoy declares: every row of topology's table
// (topology.DeclaredFor), each with the table's configuration at the deployment's copies, and the
// writer hold's barrier (natsgrant.HoldBarrierStream). No serving program makes or changes a
// stream: the operator makes and raises every stream from this set inside a hold, and reads each
// against it (packages/envoy/infra/streams, envoy-infra streams). It is the held operator's
// package, which no serving program links (internal/topology's
// TestNoServingPackageChangesAStreamOrBucketConfiguration holds both to that).
package streamset

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// Settings are the settings a declared stream's configuration takes: the hub's copies, which the
// streams commands read from the server they reach, and the deployment's own, which every program
// of one deployment reads alike.
type Settings struct {
	// Replicas is the copies of every stream: the streams commands take the hub's
	// (internal/topology.Copies), 1 on a server in no cluster and the table's 3 on a server in a
	// cluster, and no flag or setting chooses them. Each row carries the inputs digest of that
	// count (topology.InputsDigest). 0, which only a test fixture passes, is 1 copy stamped with the
	// digest of the table's own copies.
	Replicas int
	// StreamMaxBytes is ENVOY_STREAM_MAX_BYTES, the notification stream's byte limit in place of
	// its row's; 0 or less keeps the row's.
	StreamMaxBytes int64
	// SessionMaxAge is ENVOY_SESSION_MAX_AGE, the session bucket's age, the table's one input
	// (topology.Inputs); 0 is the table's default (topology.DefaultInputs).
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
	// Bucket is a KV bucket's configuration, its row's at the deployment's copies; nil for a
	// stream that is no bucket.
	Bucket *nats.KeyValueConfig
	// Config is the stream's configuration: its row's rendered configuration
	// (topology.Store.Config), a bucket's the stream nats.go makes for Bucket, with the metadata the
	// row declares (its topology stamps), at the deployment's copies.
	Config nats.StreamConfig
	// AllowAtomicPublish is allow_atomic, its row's AllowAtomic (topology.Store.AllowAtomic), which
	// nats.go's StreamConfig cannot hold: each create sends it (CreateConfig), and Drift raises a
	// deployed stream that lacks it.
	AllowAtomicPublish bool
	// Source is its row's consumer source (topology.Store.ConsumerSource), nil for a row that takes
	// none: Drift and JudgeSource judge the stream's deployed sources and the origin's consumers
	// against it, and the operator's update adds it where the stream holds none.
	Source *topology.ConsumerSource
}

// CreateConfig is the configuration a create of s sends: s.Config, with s's allow_atomic beside it
// (topology.WireConfig). It shares s.Config's slices and maps.
func (s Stream) CreateConfig() topology.WireConfig {
	return topology.WireConfig{StreamConfig: s.Config, AllowAtomicPublish: s.AllowAtomicPublish}
}

// Declared is the declared set under s: every row of topology.DeclaredFor at s's session age and
// copies, its inputs stamp naming s.Replicas, each as a declared stream under s (row), in a fixed
// order: ENVOY_NOTIFICATIONS, each bucket of
// bus.ListenerBuckets in its order and the webhook redelivery bucket; then every other row, its
// buckets in the table's order before its streams and object stores in the table's order; and the
// hold's barrier last.
func Declared(s Settings) []Stream {
	first := firstStores()
	rank := func(store topology.Store) int {
		if index := slices.Index(first, store.Name()); index >= 0 {
			return index
		}
		if store.Bucket != nil {
			return len(first)
		}
		return len(first) + 1
	}
	table := topology.DeclaredFor(topology.Inputs{SessionMaxAge: s.SessionMaxAge, Replicas: s.Replicas})
	slices.SortStableFunc(table, func(a, b topology.Store) int { return cmp.Compare(rank(a), rank(b)) })
	streams := make([]Stream, 0, len(table)+1)
	for _, store := range table {
		streams = append(streams, row(store, s, slices.Contains(first, store.Name())))
	}
	return append(streams, Stream{Name: natsgrant.HoldBarrierStream, Protected: true, Transient: true})
}

// firstStores are the names of the stores the build declares itself, in Declared's order: the
// notification stream, each bucket of bus.ListenerBuckets in its order and the webhook redelivery
// bucket.
func firstStores() []string {
	first := []string{bus.Stream}
	for _, bucket := range append(bus.ListenerBuckets(), bus.WebhookRedeliveryBucket) {
		first = append(first, "KV_"+bucket)
	}
	return first
}

// Row is store as a declared stream under s, as Declared takes each row of topology.DeclaredFor
// (row): it is how a row of the table's kind that the table does not hold, a test's, reaches the
// commands that take rows in place of the declared set.
func Row(store topology.Store, s Settings) Stream {
	return row(store, s, slices.Contains(firstStores(), store.Name()))
}

// row is store, a row of topology.DeclaredFor, as a declared stream under s: the row's rendered
// configuration (topology.Store.Config: a bucket's or an object store's as nats.go makes its
// stream), with the metadata the row declares (its topology stamps), at s's copies, and on the
// notification stream with s.StreamMaxBytes in place of the row's byte limit when it is above 0;
// and the row's allow_atomic. It is Protected for a store the build declares itself (first:
// the notification stream, each listener bucket and the webhook redelivery bucket) and for the
// Legion task bucket, and Copied for each bucket a listener copies (bus.CopiedBuckets).
func row(store topology.Store, s Settings, first bool) Stream {
	config := store.Config()
	config.Replicas = s.replicas()
	if store.Name() == bus.Stream && s.StreamMaxBytes > 0 {
		config.MaxBytes = s.StreamMaxBytes
	}
	declared := Stream{
		Name: store.Name(), Protected: first || store.Name() == "KV_"+legiontasks.Bucket, Config: config,
		AllowAtomicPublish: store.AllowAtomic, Source: store.ConsumerSource,
	}
	if store.Bucket != nil {
		bucket := *store.Bucket
		bucket.Replicas = s.replicas()
		declared.Bucket = &bucket
		declared.Copied = slices.Contains(bus.CopiedBuckets(), bucket.Bucket)
	}
	return declared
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
// configuration. The destination and the origin of each consumer source the table declares
// (SourceStreams) follow, so a row that declares one puts both streams' STREAM.INFO in what the
// prepare grant must hold; no row declares one today. Each call returns a fresh slice.
func HoldStreams() []string {
	names := []string{bus.Stream, "KV_" + bus.SessionConsumersBucket}
	for _, bucket := range bus.CopiedBuckets() {
		names = append(names, "KV_"+bucket)
	}
	names = append(names, "KV_"+bus.LegionAgentBucket, "KV_"+bus.DPoPProofBucket, "KV_"+bus.WebhookRedeliveryBucket)
	for _, name := range tableSourceStreams() {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// tableSourceStreams are the table's SourceStreams, read once: the table does not change while a
// program runs.
var tableSourceStreams = sync.OnceValue(func() []string { return SourceStreams(Declared(Settings{})) })

// BucketConfig is bucket's configuration under s, its declared row's (Declared): its row of
// topology.DeclaredFor at s's session age, at the deployment's copies. It is the configuration the
// operator makes the bucket with, a copied bucket's by `envoy-infra buckets create` and recreate
// among them. A bucket the table does not declare is nil.
func BucketConfig(bucket string, s Settings) *nats.KeyValueConfig {
	stream, ok := Find(Declared(s), "KV_"+bucket)
	if !ok {
		return nil
	}
	return stream.Bucket
}

// Info is a stream's info as STREAM.INFO and STREAM.LIST answer it, read whole: nats.go's
// StreamInfo, and what a nats-server sends beside it that nats.go v1.55.0 does not decode: a
// setting a census must still see, and the server's time of the answer. It decodes from that
// JSON (UnmarshalJSON).
type Info struct {
	nats.StreamInfo
	// AllowMsgSchedules is config.allow_msg_schedules: messages the server publishes later, on a
	// subject the message names.
	AllowMsgSchedules bool
	// AllowAtomicPublish is config.allow_atomic: atomic batch publishes, which each update keeps
	// (UpdateConfig).
	AllowAtomicPublish bool
	// ConfigSources is config.sources, each source whole with the durable consumer it reads through
	// (topology.WireSource), which nats.go's StreamSource drops: Drift and JudgeSource judge a
	// declared consumer source by it, and each update keeps it (UpdateConfig). It is not
	// StreamInfo's Sources, the answer's state of each source.
	ConfigSources []topology.WireSource
	// SourceStatusReadable records explicit lag and active fields on every top-level source.
	// Omitted/null counters are not a zero-lag drain proof.
	SourceStatusReadable bool
	// TimeStamp is the answer's top-level ts: the answering server's clock when it gathered the
	// info (nats-server's StreamInfo.TimeStamp). It is zero when the answer carries none. A restore's
	// verification (infra/internal/restoreverify) takes its expiry bounds from it.
	TimeStamp time.Time `json:"ts"`
}

// UnmarshalJSON reads raw, one stream's info as nats-server sends it: nats.go's StreamInfo, and
// config.allow_msg_schedules, config.allow_atomic, config.sources and the top-level ts beside it.
func (i *Info) UnmarshalJSON(raw []byte) error {
	var newer struct {
		Config struct {
			AllowMsgSchedules  bool                  `json:"allow_msg_schedules"`
			AllowAtomicPublish bool                  `json:"allow_atomic"`
			Sources            []topology.WireSource `json:"sources"`
		} `json:"config"`
		Sources []struct {
			Lag    *uint64        `json:"lag"`
			Active *time.Duration `json:"active"`
		} `json:"sources"`
		TimeStamp time.Time `json:"ts"`
	}
	if err := json.Unmarshal(raw, &newer); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &i.StreamInfo); err != nil {
		return err
	}
	i.AllowMsgSchedules = newer.Config.AllowMsgSchedules
	i.AllowAtomicPublish = newer.Config.AllowAtomicPublish
	i.ConfigSources = newer.Config.Sources
	i.SourceStatusReadable = len(newer.Sources) > 0
	for _, source := range newer.Sources {
		i.SourceStatusReadable = i.SourceStatusReadable && source.Lag != nil && source.Active != nil
	}
	i.TimeStamp = newer.TimeStamp
	return nil
}

// wireSources are the sources i holds, each whole (ConfigSources), or, for an info a caller built
// from nats.go's StreamInfo alone, its configuration's sources, which name no consumer.
func (i Info) wireSources() []topology.WireSource {
	if i.ConfigSources != nil || len(i.Config.Sources) == 0 {
		return i.ConfigSources
	}
	sources := make([]topology.WireSource, 0, len(i.Config.Sources))
	for _, source := range i.Config.Sources {
		if source != nil {
			sources = append(sources, topology.WireSource{StreamSource: *source})
		}
	}
	return sources
}

// UpdateConfig is the configuration an update of i's stream sends: config, i's configuration as
// the caller changed it, with the allow_msg_schedules and allow_atomic i holds beside it
// (topology.WireConfig), so that the update turns neither off. The sources it sends are none where
// config holds none, a census's update without them, and otherwise the ones i holds, each whole
// with the durable consumer it reads through (wireSources): a caller keeps or removes a stream's
// sources and changes none, and a source sent without its consumer would be another source.
func (i Info) UpdateConfig(config nats.StreamConfig) topology.WireConfig {
	update := topology.WireConfig{StreamConfig: config, AllowMsgSchedules: i.AllowMsgSchedules, AllowAtomicPublish: i.AllowAtomicPublish}
	if len(config.Sources) > 0 {
		update.Sources = i.wireSources()
	}
	return update
}

// The settings of a stream's configuration through which the server writes with no client
// (ServerWrites), by their names in nats-server's stream configuration.
const (
	SettingSources                = topology.SettingSources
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
// them, and Drift names each as a difference. It names a stream's sources whether or not its row
// declares them: a row's consumer source, which Drift, the census and the operator's update and
// lower judge rather than remove, is JudgeSource's to read.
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
// in Declared's order, naming it: only a census or a restore puts it right, but for the sources
// of a stream whose row declares a consumer source, which the census keeps whatever is wrong with
// them, so only a restore or a new epoch puts them right.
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
// mirror, a republish, a subject transform, a message schedule, subject delete markers), but the
// sources of a stream whose row declares a consumer source (Stream.Source), which it judges
// against that declaration instead (topology.ConsumerSource.JudgeSources): a stream holding no
// source is a raise, whose source the operator's update adds, and every other difference of its
// sources stops the update, which replaces no source; the support flags nats-server changes on no
// update (Difference.Immutable); the retention; the byte, message, per-subject message and age
// limits of every kind of store, each a raise or a Lowering (limitDrift); and the settings the
// build fixes for its kind. Copies above the deployment's count, and the notification stream's
// subjects and consumer cap above the build's, are no difference. A transient stream has no
// configuration to drift from.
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
		if write.Setting == SettingRePublish && AdmitsMailboxRepublish(s, info) {
			continue
		}
		if write.Setting == SettingSources && s.Source != nil {
			continue
		}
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
	if s.Source != nil {
		_, findings := s.Source.JudgeSources(info.wireSources())
		for _, finding := range findings {
			if finding.Missing {
				d.raise(SettingSources, finding.Declared, finding.Deployed)
				continue
			}
			// The deployed source is the stream's own text, quoted as every server write is.
			d.stop(SettingSources, finding.Declared, fmt.Sprintf("%q", finding.Deployed))
		}
	}
	if want.RePublish != nil && got.RePublish == nil {
		d.stop(SettingRePublish, want.RePublish.Source+" -> "+want.RePublish.Destination, "none")
	}
	if got.Sealed {
		d.immutable("sealed", false, true)
	}
	if s.AllowAtomicPublish && !info.AllowAtomicPublish {
		d.raise("allow_atomic", true, false)
	}
	// A per-message TTL is a support flag nats-server turns on in an update and never off
	// (server/stream.go of nats-server 2.15.3 refuses an update from AllowMsgTTL to none): on a
	// stream whose row declares none it is Immutable, and a row that declares it (the session
	// consumers' records bucket) raises a stream that lacks it.
	switch {
	case got.AllowMsgTTL && !want.AllowMsgTTL:
		d.immutable("allow_msg_ttl", false, true)
	case want.AllowMsgTTL && !got.AllowMsgTTL:
		d.raise("allow_msg_ttl", true, false)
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
// store; and got with each raise set to the build's value. On the notification stream a byte,
// message or per-subject limit of 0 or less in s counts nothing: the stream keeps the one it has.
// Its row sets a byte limit, the table's or the deployment's ENVOY_STREAM_MAX_BYTES
// (Settings.StreamMaxBytes), so that one always counts.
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

// notificationDrift is what the operator's update raises on the notification stream (raise, notificationRaise)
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
// its declared configuration (topology.Store.Config): its one subject, size limit, roll-ups, direct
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

// SourceReading is the origin's side of a consumer source as a held command reads it, which
// JudgeSource judges the source by: Origin, the origin's stream whole; Consumers, its consumers as
// CONSUMER.LIST answers them, and Configs, each one's configuration from that same answer by name,
// key by key as the server sent it, which nats.go's ConsumerConfig does not hold whole; and
// Inventory, every stream of the account from a complete listing, which only a reading whose
// consumers hold a leftover (Leftovers) needs.
type SourceReading struct {
	Origin    Info
	Consumers []*nats.ConsumerInfo
	Configs   map[string]map[string]json.RawMessage
	Inventory []Info
}

// JudgeSource is how the hub differs from s's consumer source (Stream.Source), for a stream s
// whose row declares one: info is s's deployed stream, read whole (Info.ConfigSources), and
// reading the origin's side. Its findings are the sources' (topology.ConsumerSource.JudgeSources);
// where the sources name an epoch, the origin's consumers' of that epoch and above
// (topology.ConsumerSource.JudgeConsumers); and each leftover's (Leftovers), by its configuration
// as the server sent it and the sources (topology.ConsumerSource.JudgeLeftover) and by every
// stream of reading.Inventory that stores its deliver subject (leftoverStored). The declared source
// at that epoch, that epoch's consumer in the declared shape and every leftover proved safe are no
// finding. A stream that holds no source is one finding, Missing, beside its leftovers' findings:
// every epoch's consumer is a leftover then. The census, the operator's update and its lower
// report each finding and replace, remove or make again nothing it names; only update makes the
// source and its first epoch's consumer where the stream holds none.
func JudgeSource(s Stream, info Info, reading SourceReading) []topology.SourceFinding {
	sources := info.wireSources()
	epoch, findings := s.Source.JudgeSources(sources)
	if epoch > 0 {
		later := consumerConfigs(reading.Consumers, func(name string) bool {
			_, leftover := s.Source.Leftover(epoch, name)
			return !leftover
		})
		findings = append(findings, s.Source.JudgeConsumers(epoch, later, reading.Origin.Config.Replicas)...)
	}
	for _, name := range leftovers(*s.Source, epoch, reading.Configs) {
		n, _ := s.Source.Leftover(epoch, name)
		config := reading.Configs[name]
		findings = append(findings, s.Source.JudgeLeftover(n, name, config, sources)...)
		findings = append(findings, leftoverStored(name, n, config[topology.SettingDeliverSubject], reading.Inventory)...)
	}
	return findings
}

// Leftovers are the consumers of configs, the origin's by name, that are leftovers of s's consumer
// source at the epoch info's sources name (topology.ConsumerSource.Leftover), in name order: those
// JudgeSource judges against a SourceReading's Inventory.
func Leftovers(s Stream, info Info, configs map[string]map[string]json.RawMessage) []string {
	epoch, _ := s.Source.JudgeSources(info.wireSources())
	return leftovers(*s.Source, epoch, configs)
}

// leftovers are the consumers of configs that are leftovers of source at epoch, in name order.
func leftovers(source topology.ConsumerSource, epoch uint64, configs map[string]map[string]json.RawMessage) []string {
	var names []string
	for _, name := range slices.Sorted(maps.Keys(configs)) {
		if _, ok := source.Leftover(epoch, name); ok {
			names = append(names, name)
		}
	}
	return names
}

// leftoverStored are the findings of name, a leftover of epoch n, whose deliver subject, deliver as
// JSON, a stream of inventory stores: one for each stream with a subject that could share a literal
// subject with it (Overlapping). A deliver subject that is no string is JudgeLeftover's finding.
func leftoverStored(name string, n uint64, deliver json.RawMessage, inventory []Info) []topology.SourceFinding {
	var subject string
	if deliver == nil || json.Unmarshal(deliver, &subject) != nil || subject == "" {
		return nil
	}
	var findings []topology.SourceFinding
	for _, stream := range inventory {
		if overlapped, ok := Overlapping(subject, stream.Config.Subjects); ok {
			findings = append(findings, topology.SourceFinding{
				Consumer: name, Leftover: n, Setting: topology.SettingDeliverSubject, Deployed: string(deliver),
				Declared: fmt.Sprintf("a subject no stream stores, where %s stores %q", stream.Config.Name, overlapped),
			})
		}
	}
	return findings
}

// judgeSource is the writer hold's judgment of s's consumer source (AdmitsSource), with the epoch
// the sources name (0 for none), which AdmitsSource reads its consumer's name from: the sources'
// findings and, where they name an epoch, every consumer's (topology.ConsumerSource.JudgeConsumers),
// which holds the one rule of a leftover the hold applies, its own epoch's delivery.
func judgeSource(s Stream, info Info, consumers []*nats.ConsumerInfo, originReplicas int) (uint64, []topology.SourceFinding) {
	epoch, findings := s.Source.JudgeSources(info.wireSources())
	if epoch == 0 {
		return epoch, findings
	}
	every := consumerConfigs(consumers, func(string) bool { return true })
	return epoch, append(findings, s.Source.JudgeConsumers(epoch, every, originReplicas)...)
}

// consumerConfigs are the configurations of consumers, by name, of each name keep keeps.
func consumerConfigs(consumers []*nats.ConsumerInfo, keep func(name string) bool) map[string]nats.ConsumerConfig {
	configs := make(map[string]nats.ConsumerConfig, len(consumers))
	for _, consumer := range consumers {
		if consumer != nil && keep(consumer.Name) {
			configs[consumer.Name] = consumer.Config
		}
	}
	return configs
}

// SourceFamily reports whether consumer, of stream, is an epoch's consumer of a consumer source a
// stream of declared reads from stream (topology.ConsumerSource.Epoch): the census removes none of
// them, whatever its configuration, and reports through JudgeSource what is wrong with one. It
// knows them by ConsumerPrefix alone, so a changed prefix would leave the earlier epochs' consumers
// outside the family, for the census to remove as matching no shape; a test pins each prefix
// (TestEveryConsumerSourcePrefixIsPinned).
func SourceFamily(declared []Stream, stream, consumer string) bool {
	return slices.ContainsFunc(declared, func(s Stream) bool {
		if s.Source == nil || s.Source.Origin != stream {
			return false
		}
		_, ok := s.Source.Epoch(consumer)
		return ok
	})
}

// SourceStreams are the destination and the origin of each consumer source a stream of declared
// declares (Stream.Source), in declared's order, each once. The writer hold protects both: the
// source writes the destination with no client, and every write to the origin is a record the
// source copies.
func SourceStreams(declared []Stream) []string {
	var names []string
	for _, stream := range declared {
		if stream.Source == nil {
			continue
		}
		for _, name := range []string{stream.Name, stream.Source.Origin} {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// AdmitsSource reports whether info's sources are the one source the writer hold admits on
// stream, a stream whose row declares a consumer source (Stream.Source): judgeSource finds
// nothing, with consumers the origin's consumers on an origin of originReplicas copies, so info
// holds the declared source alone at the epoch its consumer names, that epoch's consumer has the
// declared shape and filter subjects, and every leftover of an earlier epoch delivers to its own
// epoch's deliver subject, not into the source; and that consumer delivers from an explicit start
// sequence of 1 or more. A leftover's other settings are the streams commands' (JudgeSource). It
// proves no disjointness (SourceDisjoint) and no drain: ServerWrites still names the sources, and
// each caller drops them by this answer.
func AdmitsSource(stream Stream, info Info, consumers []*nats.ConsumerInfo, originReplicas int) bool {
	if stream.Source == nil {
		return false
	}
	epoch, findings := judgeSource(stream, info, consumers, originReplicas)
	if len(findings) != 0 {
		return false
	}
	return slices.ContainsFunc(consumers, func(consumer *nats.ConsumerInfo) bool {
		return consumer != nil && consumer.Name == stream.Source.ConsumerName(epoch) && consumer.Config.OptStartSeq > 0
	})
}

// SourceDisjoint proves each consumer source of declared (Stream.Source) writes only into its
// own stream's declared subjects. Each transform's destination language, its destination with
// each {{wildcard(n)}} or $n token read as *, must lie within one of the stream's declared
// subjects, and a destination holding any other mapping function, whose output's tokens its
// spelling does not bound, is refused. Each language must also be disjoint from $KV.>, every
// declared subject of every other stream, and every subject of every other stream of inventory,
// every protected stream's among them. The deliver subjects of every epoch's consumer
// (<deliver prefix>.*) must be disjoint from all of those and from the stream's own subjects:
// no stream stores a delivery. Only the source's route into its own stream is exempt; the
// stream's own subjects stay protected against every other writer. inventory must come from a
// complete ListStreams reading.
func SourceDisjoint(declared []Stream, inventory []Info) error {
	for _, stream := range declared {
		if stream.Source == nil {
			continue
		}
		// check refuses language where it meets $KV.> or another stream's subject, or, for a
		// deliver subject (own), the stream's own subjects too.
		check := func(what, language string, own bool) error {
			if natsserver.SubjectsCollide(language, "$KV.>") {
				return fmt.Errorf("%s's source %s %q overlaps the protected subject %q", stream.Name, what, language, "$KV.>")
			}
			collides := func(name, scope string, subjects []string) error {
				if name == stream.Name && !own {
					return nil
				}
				if subject, ok := Overlapping(language, subjects); ok {
					return fmt.Errorf("%s's source %s %q overlaps %s's %s subject %q", stream.Name, what, language, name, scope, subject)
				}
				return nil
			}
			for _, other := range declared {
				if err := collides(other.Name, "declared", other.Config.Subjects); err != nil {
					return err
				}
			}
			for _, other := range inventory {
				if err := collides(other.Config.Name, "listed", other.Config.Subjects); err != nil {
					return err
				}
			}
			return nil
		}
		for _, transform := range stream.Source.Transforms {
			language, err := destinationLanguage(transform)
			if err != nil {
				return fmt.Errorf("%s's source destination: %w", stream.Name, err)
			}
			if !slices.ContainsFunc(stream.Config.Subjects, func(subject string) bool { return natsserver.SubjectMatchesFilter(language, subject) }) {
				return fmt.Errorf("%s's source destination %q lies outside its declared subjects %q", stream.Name, language, stream.Config.Subjects)
			}
			if err := check("destination", language, false); err != nil {
				return err
			}
		}
		if err := check("deliver subject", stream.Source.DeliverPrefix+".*", true); err != nil {
			return err
		}
	}
	return nil
}

// destinationLanguage is the subject pattern of every subject transform stores under: its
// destination, or its source for an empty destination, with each token nats-server fills with
// one token of the source subject, a {{wildcard(n)}} function or a $n reference, read as *
// (topology.TransformPattern). Any other mapping function is an error: split and its kind can
// fill a token with several.
func destinationLanguage(transform nats.SubjectTransformConfig) (string, error) {
	destination := cmp.Or(transform.Destination, transform.Source)
	language, bounded := topology.TransformPattern(destination)
	if !bounded {
		return "", fmt.Errorf("%q holds a mapping function whose output the hold cannot bound", destination)
	}
	if !natsserver.IsValidSubject(language) {
		return "", fmt.Errorf("%q is no subject pattern", destination)
	}
	return language, nil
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
// declares among it, when the server has none, or raises the one it has: make and raise, nothing
// else. Each create carries the row's allow_atomic (CreateConfig). The notification stream is made
// under a fresh stream id (bus.StreamIDMetadataKey); a bucket no listener copies is made by
// CreateBucket, or, when its row takes atomic batch publishes or refuses roll-ups, neither of which
// nats.go's bucket create can express, by one create of its stream configuration, waited on as
// CreateBucket waits (makeBucket); and any other stream by a create. For a store it found, or a
// bucket it has just made, it sends one update of the deployed configuration, every other setting
// and its metadata kept, its allow_msg_schedules and allow_atomic among them (Info.UpdateConfig),
// with each raise Drift finds in its copies, its allow_atomic and its age, byte, message and
// per-subject message limits set to the build's value, on every kind of store, and on the
// notification stream each raise
// notificationDrift finds as well: each subject the row declares that the stream lacks added, its
// duplicate window and discard, its consumer cap and a stream id where it has none (raise). It
// lowers no limit, and removes and replaces no subject: a caller that must not lower a store
// refuses Lowerings first, as the operator's update does. The mailbox (MailboxStream) it refuses,
// before it reads it, for an unsafe declaration (MailboxSettings), and, before it updates it, for
// any difference but a raise (Drift). A copied bucket (Stream.Copied) it never makes: a missing one
// is bus.ErrBucketMissing, so the caller makes it first, as `envoy-infra buckets` does in a
// deployment (BucketConfig). conn must be a connection whose grant holds the creates and updates:
// the operator's inside a hold (envoy-infra streams update), or a test's or a dev stack's own admin
// user; no serving program's grant does. A transient stream is the hold's own to make, and is
// refused.
func Ensure(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	if stream.Transient {
		return fmt.Errorf("%s is the writer hold's to make", stream.Name)
	}
	mailbox := stream.Name == MailboxStream
	if mailbox {
		if err := MailboxSettings(stream, Info{StreamInfo: nats.StreamInfo{Config: stream.Config}}); err != nil {
			return err
		}
	}
	var info Info
	err := StreamAPI(ctx, conn, "INFO", stream.Name, nil, &info)
	if apiError(err, nats.JSErrCodeStreamNotFound) {
		switch {
		case stream.Copied:
			return fmt.Errorf("%s: %w", stream.Name, bus.ErrBucketMissing)
		case stream.Bucket != nil:
			if err := makeBucket(ctx, conn, js, stream); err != nil {
				return err
			}
			err = StreamAPI(ctx, conn, "INFO", stream.Name, nil, &info)
		default:
			create := stream.CreateConfig()
			if stream.Name == bus.Stream {
				create.Metadata = withStreamID(create.Metadata)
			}
			return StreamAPI(ctx, conn, "CREATE", stream.Name, create, nil)
		}
	}
	if err != nil {
		return err
	}
	if mailbox {
		for _, difference := range Drift(stream, info) {
			if !difference.Raise {
				return fmt.Errorf("%s: %s", stream.Name, difference.String())
			}
		}
	}
	return raise(ctx, conn, stream, info)
}

// raise sends one update of info, stream's deployed stream: its configuration with its copies
// raised to the deployment's count, each raise of its limits set (limitDrift), the per-message TTL
// and the atomic batch publishes its row declares turned on and, on the notification stream, each
// raise of notificationRaise; and nothing when it raises nothing. It lowers nothing, and keeps
// every other setting, allow_msg_schedules and allow_atomic among them (Info.UpdateConfig), and the
// metadata info holds.
func raise(ctx context.Context, conn *nats.Conn, stream Stream, info Info) error {
	got := info.Config
	limits, raised := limitDrift(stream, got)
	changed := slices.ContainsFunc(limits, func(d Difference) bool { return d.Raise }) ||
		(stream.Config.AllowMsgTTL && !got.AllowMsgTTL) || (stream.AllowAtomicPublish && !info.AllowAtomicPublish)
	if stream.Name == bus.Stream && notificationRaise(stream.Config, &raised) {
		changed = true
	}
	if got.Replicas >= stream.Config.Replicas && !changed {
		return nil
	}
	raised.Replicas = max(got.Replicas, stream.Config.Replicas)
	raised.AllowMsgTTL = got.AllowMsgTTL || stream.Config.AllowMsgTTL
	update := info.UpdateConfig(raised)
	update.AllowAtomicPublish = info.AllowAtomicPublish || stream.AllowAtomicPublish
	return StreamAPI(ctx, conn, "UPDATE", stream.Name, update, nil)
}

// notificationRaise sets on raised, the notification stream's deployed configuration, each raise
// notificationDrift reports against want, the declared one: each subject want carries that raised
// lacks and that overlaps none raised carries, added after them, since subjects are only added and
// a subject that overlaps one the stream carries cannot be added without removing that one; want's
// duplicate window and discard; want's consumer cap where raised's is positive and below it; and a
// stream id where raised carries none. It reports whether it set anything, and shares no slice or
// map with the configuration raised was copied from.
func notificationRaise(want nats.StreamConfig, raised *nats.StreamConfig) bool {
	changed := false
	subjects := slices.Clone(raised.Subjects)
	for _, subject := range want.Subjects {
		if slices.ContainsFunc(subjects, func(carried string) bool { return topology.SubjectsOverlap(subject, carried) }) {
			continue
		}
		subjects = append(subjects, subject)
		changed = true
	}
	raised.Subjects = subjects
	if raised.Duplicates != want.Duplicates {
		raised.Duplicates = want.Duplicates
		changed = true
	}
	if raised.Discard != want.Discard {
		raised.Discard = want.Discard
		changed = true
	}
	if want.MaxConsumers > 0 && raised.MaxConsumers > 0 && raised.MaxConsumers < want.MaxConsumers {
		raised.MaxConsumers = want.MaxConsumers
		changed = true
	}
	if raised.Metadata[bus.StreamIDMetadataKey] == "" {
		raised.Metadata = withStreamID(raised.Metadata)
		changed = true
	} else {
		raised.Metadata = maps.Clone(raised.Metadata)
	}
	return changed
}

// withStreamID is a copy of metadata carrying a fresh stream id (bus.StreamIDMetadataKey), as
// internal/topology's Apply stamps one on a notification stream it makes, unless metadata carries
// one already. The id is set once and never changed after: every relay frame carries it, so a
// session can tell a cursor of its own apart from one belonging to a stream that was restored.
func withStreamID(metadata map[string]string) map[string]string {
	stamped := maps.Clone(metadata)
	if stamped == nil {
		stamped = map[string]string{}
	}
	if stamped[bus.StreamIDMetadataKey] == "" {
		stamped[bus.StreamIDMetadataKey] = nuid.Next()
	}
	return stamped
}

// CreateBucket makes the bucket config names with config, or leaves one the server holds as it
// is, and returns once the member conn reaches holds the bucket and its stream has a leader that
// takes writes: the operator's make of a bucket, `envoy-infra buckets create` (with its row,
// BucketConfig) and Ensure's of a bucket no listener copies. The lookups go through
// bus.OpenKeyValueAtStart, which sends a lookup the server leaves unanswered again and waits for a
// stream with no leader, so the make waits on the cluster as a start's open does, until ctx ends or
// the start's hang guard passes. The create is nats.go's (js.CreateKeyValue), sent again while the
// server leaves it unanswered: a second identical create is answered as the first, so no second
// send can contradict the one before it. A create the server answers "stream name already in use"
// is another writer's make of the same bucket, and is taken as made. A clustered create is answered
// from the metadata group before every member has applied it, so the bucket is looked up again,
// every bucketMadeInterval, while the member answers that it is missing. conn must be a connection
// whose grant holds the bucket's create: the operator's, or a test's or a dev stack's own admin
// user; no serving program's grant does.
func CreateBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config nats.KeyValueConfig) error {
	return createBucket(ctx, conn, js, config.Bucket, func() error {
		_, err := js.CreateKeyValue(&config)
		return err
	})
}

// makeBucket makes stream, a declared bucket no listener copies, as Ensure does: by CreateBucket,
// or, for a row that takes atomic batch publishes or refuses roll-ups, by one create of its stream
// configuration (CreateConfig) in place of nats.go's bucket create, which cannot express either,
// sent and waited on as CreateBucket sends and waits on its create.
func makeBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, stream Stream) error {
	if !stream.AllowAtomicPublish && stream.Config.AllowRollup {
		return CreateBucket(ctx, conn, js, *stream.Bucket)
	}
	return createBucket(ctx, conn, js, stream.Bucket.Bucket, func() error {
		return StreamAPI(ctx, conn, "CREATE", stream.Name, stream.CreateConfig(), nil)
	})
}

// createBucket is CreateBucket of bucket with create, one send of the bucket's create, in place of
// nats.go's.
func createBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, create func() error) error {
	stream := "KV_" + bucket
	_, err := bus.OpenKeyValueAtStart(ctx, conn, js, bucket)
	if !errors.Is(err, bus.ErrBucketMissing) {
		return err
	}
	for {
		err = create()
		if !unanswered(err) {
			break
		}
		if ended := pause(ctx, bucketMadeInterval); ended != nil {
			return fmt.Errorf("make %s: no answer when the wait ended: %w (the last send: %w)", stream, ended, err)
		}
	}
	if err != nil && !errors.Is(err, nats.ErrStreamNameAlreadyInUse) && !apiError(err, nats.JSErrCodeStreamNameInUse) {
		return fmt.Errorf("make %s: %w", stream, err)
	}
	for {
		_, err = bus.OpenKeyValueAtStart(ctx, conn, js, bucket)
		if !errors.Is(err, bus.ErrBucketMissing) {
			return err
		}
		if ended := pause(ctx, bucketMadeInterval); ended != nil {
			return fmt.Errorf("make %s: the member had not applied the create when the wait ended: %w (the last lookup: %w)", stream, ended, err)
		}
	}
}

// bucketMadeInterval is the pause between two sends of a bucket's create the server left
// unanswered, and between two lookups of a bucket the member has not applied the create of yet
// (CreateBucket): short against the 206 ms the slowest member took to apply a create in a probe of
// fresh three-member clusters, and each lookup is one STREAM.INFO a member answers from memory.
const bucketMadeInterval = 25 * time.Millisecond

// unanswered reports whether err is a JetStream request that drew no answer, rather than the
// server's refusal: its wait ran out.
func unanswered(err error) bool {
	return errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
}

// pause waits d out and reports nil, or reports ctx's cause when ctx ends first.
func pause(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// StreamAPI sends body, JSON-encoded (an empty body when nil), on stream name's
// $JS.API.STREAM.<action> subject on conn, within 10 seconds, and reads the answer, an info of
// name, into into when into is not nil. The error the answer carries is its error, a *nats.APIError
// as nats.go's legacy JetStream calls answer it, so a caller reads its err_code with errors.As.
// Ensure, and the operator's update (packages/envoy/infra/streams), send each read, create and
// update of a declared store here rather than through those calls, whose StreamConfig and
// StreamInfo lack allow_atomic and allow_msg_schedules (topology.WireConfig, Info).
func StreamAPI(ctx context.Context, conn *nats.Conn, action, name string, body any, into *Info) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return err
		}
	}
	within, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reply, err := conn.RequestWithContext(within, "$JS.API.STREAM."+action+"."+name, data)
	if err != nil {
		return err
	}
	var answer struct {
		Error *nats.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return err
	}
	if answer.Error != nil {
		return answer.Error
	}
	if into != nil {
		if err := json.Unmarshal(reply.Data, into); err != nil {
			return err
		}
		if into.Config.Name != name {
			return fmt.Errorf("STREAM.%s of %s answered stream %q", action, name, into.Config.Name)
		}
	}
	return nil
}

// apiError reports whether err is a JetStream API answer of code.
func apiError(err error, code nats.ErrorCode) bool {
	var answer *nats.APIError
	return errors.As(err, &answer) && answer.ErrorCode == code
}

// EnsureStreams makes or raises every protected stream of the declared set under settings on conn
// (Ensure), in Declared's order, and stops at the first that fails, naming it. It is how a test's
// fixture and a dev stack make their streams as their own admin user before any program connects,
// since no program makes one; in a deployment the provisioning step makes them (envoy-infra
// topology apply, and envoy-infra streams update inside a hold). It makes no copied bucket
// (Ensure): its caller makes those first, and a missing one stops it with bus.ErrBucketMissing.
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
