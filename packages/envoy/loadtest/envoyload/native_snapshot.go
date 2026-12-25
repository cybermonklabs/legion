package envoyload

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A warm start (README "Warm starts") restores, before a native phase whose population differs
// from the phase before's, a snapshot of that population that fan-out has fully taken, so the
// phase measures its profile's load and not the catch-up of its sessions' registrations.

// snapshotFormat is the form of the snapshots this harness writes and restores: a snapshot of
// another form names another key.
const snapshotFormat = 1

// snapshotMaxAge is the oldest a snapshot may be at its restore, from its quiet point: INFRA-8633's
// architect's 40 hours, inside ENVOY_CONTROL's 48-hour age, so that no message of the snapshot ages
// out of a stream through the run.
const snapshotMaxAge = 40 * time.Hour

// snapshotPartBytes is the most bytes one object of a stream's archive holds, so the driver holds
// one part in memory at a time.
const snapshotPartBytes = 64 << 20

// snapshotChunkBytes is one chunk of a stream's archive the driver sends a restore, under the
// cluster's max_payload.
const snapshotChunkBytes = 1 << 20

// nativeRestoreBytesPerSecond is the rate at which a run's deadline reckons a warm phase reads its
// snapshot's archive from storage and restores it into the cluster (nativeStartAllowance): 16 MiB a
// second, half of 32 MiB a second, a rate each of the download and the restore passes.
const nativeRestoreBytesPerSecond = 16 << 20

// nativeWarmStartBound is the longest a warm phase's fan-out start may take once its snapshot is
// restored: each replica's start, every slot's acquisition after the restore, partition 0's first
// pass and the catch-up to the stream's end, the clean-start check's reads among them.
const nativeWarmStartBound = 10 * time.Minute

// nativeBuildSourcesPerSecond is the rate at which a snapshot's build reckons fan-out takes the
// registration sources of its population's starts (nativeBuildAllowance): 35 a second, half of the
// 70 a second one scanning partition took them at (run session-start-p1-261225-064800-b602), which
// the read-once arm's 86 a second (run session-start-ro-261225-070439-6e31) passes.
const nativeBuildSourcesPerSecond = 35

// snapshotBuildTail is what a build's deadline holds after its catch-up: the wait for its quiet
// point, fan-out's stop, the read of the stored kinds, the snapshot of every stream and its upload.
const snapshotBuildTail = 30 * time.Minute

// nativeSnapshotStreams are the streams of a native run's stores that a snapshot holds, in the
// order a restore makes them: envoy_context_records first, which ENVOY_NOTIFICATIONS sources
// (applyNativeHeadSource), so the source finds its stream and its consumer. A delete takes them in
// the reverse order.
var nativeSnapshotStreams = []string{
	"KV_" + native.ContextRecordsBucket, bus.Stream, topology.ControlStream, native.MailboxStream,
	"KV_" + topology.FanoutStateBucket, fanoutLivenessStream, "KV_" + native.PresenceBucket,
	"KV_" + native.PositionsBucket, "KV_" + native.TransfersBucket,
}

// SnapshotObject is one object of a snapshot in the run's bucket: its whole name, size, SHA-256
// and generation.
type SnapshotObject struct {
	Object     string `json:"object" yaml:"object"`
	Bytes      uint64 `json:"bytes" yaml:"bytes"`
	SHA256     string `json:"sha256" yaml:"sha256"`
	Generation string `json:"generation" yaml:"generation"`
}

// SnapshotIdentity is what a snapshot's content follows from, its key's input: the arm and its
// partitions, the population (NativePopulation.Digest) and the version, scale, axes and margin it
// was drawn at, the fanoutproto build that took it, the native inputs that size the streams and
// start fan-out, the nats-server that stored it, and the repositories the broker stand-in answers,
// which partition 0's authority records hold.
type SnapshotIdentity struct {
	Format         int                `json:"format"`
	Layout         string             `json:"layout"`
	Partitions     uint32             `json:"partitions"`
	ProfileVersion string             `json:"profile_version"`
	Scale          string             `json:"scale"`
	Axes           map[string]float64 `json:"axes"`
	Margin         bool               `json:"margin"`
	Population     string             `json:"population"`
	FanoutCommit   string             `json:"fanout_commit"`
	FanoutSettings map[string]string  `json:"fanout_settings"`
	Native         NativeSettings     `json:"native_inputs"`
	NATSVersion    string             `json:"nats_version"`
	Repositories   []string           `json:"repositories"`
}

// Key is the identity's snapshot id: the SHA-256 of its JSON.
func (i SnapshotIdentity) Key() string {
	sum := sha256.Sum256(workloadRaw(i))
	return hex.EncodeToString(sum[:])
}

// snapshotIdentity is the identity of the snapshot of plan's population, the first step of the
// phase at index of eff, a native run.
func snapshotIdentity(eff *EffectiveRun, index int, population NativePopulation) SnapshotIdentity {
	phase := eff.Phases[index]
	id := SnapshotIdentity{Format: snapshotFormat, Layout: eff.Native.Setup.Layout, Partitions: eff.Native.Setup.Partitions,
		ProfileVersion: phase.Profiles[0].Version, Scale: phase.Profiles[0].Scale, Axes: map[string]float64{}, Margin: phase.Margin != nil,
		Population: population.Digest, FanoutSettings: map[string]string{}, Native: eff.Native.Settings, NATSVersion: eff.Native.NATSVersion}
	for _, p := range eff.Run.Phases {
		if p.Name == phase.Name {
			maps.Copy(id.Axes, p.Axes)
		}
	}
	for _, b := range eff.Builds {
		if b.Program == programFanout {
			id.FanoutCommit = b.Commit
			maps.Copy(id.FanoutSettings, b.Settings)
		}
	}
	_, _, id.Repositories = nativeMaxima(eff.Phases, eff.Native.Settings.ContextCap)
	return id
}

// nativeWarmPhases is, for each of phases, rf's phases as the driver runs them, whether it starts
// warm: the first, since a run's cluster starts empty, and each whose population differs from the
// phase before's, by its version, scale, axes and margin, which draw it (nativePhasePlan).
func nativeWarmPhases(rf *RunFile, phases []EffectivePhase) []bool {
	warm := make([]bool, len(phases))
	population := func(i int) string {
		p := phases[i]
		var axes map[string]float64
		for _, rp := range rf.Phases {
			if rp.Name == p.Name {
				axes = rp.Axes
			}
		}
		version, scale := "", ""
		if len(p.Profiles) > 0 {
			version, scale = p.Profiles[0].Version, p.Profiles[0].Scale
		}
		return fmt.Sprintf("%s|%s|%s|%t", version, scale, workloadRaw(axes), p.Margin != nil)
	}
	for i := range phases {
		warm[i] = i == 0 || population(i) != population(i-1)
	}
	return warm
}

// RunSnapshot is the snapshot a warm phase of a native run restores, as the render staged it
// (native.snapshots): the phase, the snapshot's id and population, its manifest, the build run
// that made it, its quiet point and its archives' bytes.
type RunSnapshot struct {
	Phase      string         `yaml:"phase" json:"phase"`
	Key        string         `yaml:"key" json:"key"`
	Population string         `yaml:"population" json:"population"`
	Manifest   SnapshotObject `yaml:"manifest" json:"manifest"`
	BuildRun   string         `yaml:"build_run" json:"build_run"`
	QuietAt    time.Time      `yaml:"quiet_at" json:"quiet_at"`
	Bytes      uint64         `yaml:"bytes" json:"bytes"`
}

// RunSnapshotBuild is a native run file rendered as the build of one phase's snapshot
// (native.snapshot_build), which the render's -snapshot-build stages.
type RunSnapshotBuild struct {
	Phase string `yaml:"phase" json:"phase"`
}

// SnapshotStream is one stream of a snapshot: its configuration and state as the server answered
// its snapshot, its identity, messages, bytes, first and last sequences and first message's time,
// its age, its consumers by name, and its archive, whole and in parts.
type SnapshotStream struct {
	Name      string           `json:"name"`
	Config    json.RawMessage  `json:"config"`
	State     json.RawMessage  `json:"state"`
	Identity  string           `json:"identity"`
	Messages  uint64           `json:"messages"`
	Bytes     uint64           `json:"bytes"`
	FirstSeq  uint64           `json:"first_seq"`
	LastSeq   uint64           `json:"last_seq"`
	FirstTime time.Time        `json:"first_ts"`
	MaxAge    time.Duration    `json:"max_age"`
	Consumers []string         `json:"consumers"`
	Archive   SnapshotObject   `json:"archive"`
	Parts     []SnapshotObject `json:"parts"`
}

// SnapshotManifest is a snapshot (README "Warm starts"): its id and identity, its population, the
// build that made it, its quiet point, each stream, the driver's state of each session (Sessions,
// snapshotSession), each slot's committed checkpoint and every store's stored kinds at the quiet
// point, and its archives' bytes.
type SnapshotManifest struct {
	Format      int               `json:"format"`
	Key         string            `json:"key"`
	Identity    SnapshotIdentity  `json:"identity"`
	Population  NativePopulation  `json:"population"`
	Build       SnapshotBuild     `json:"build"`
	QuietAt     time.Time         `json:"quiet_at"`
	Streams     []SnapshotStream  `json:"streams"`
	Sessions    SnapshotObject    `json:"sessions"`
	Checkpoints map[string]uint64 `json:"checkpoints"`
	StoredKinds *StoredKinds      `json:"stored_kinds"`
	Bytes       uint64            `json:"bytes"`
}

// SnapshotIndex is the object that names a snapshot by its id, which its build writes once, in
// the results folder's snapshots/ (snapshotIndexObject): its manifest, its build run, its quiet
// point and its archives' bytes.
type SnapshotIndex struct {
	Key      string         `json:"key"`
	Manifest SnapshotObject `json:"manifest"`
	BuildRun string         `json:"build_run"`
	QuietAt  time.Time      `json:"quiet_at"`
	Bytes    uint64         `json:"bytes"`
}

// snapshotIndexObject is the object of snapshot key's index under folder's results.
func snapshotIndexObject(folder, key string) string {
	return resultsFolderPrefix(folder) + "snapshots/" + key + ".json"
}

// snapshotSession is one session of a snapshot as the driver held it at the quiet point: its id,
// whether it is absent, its topics and its contexts.
type snapshotSession struct {
	ID       string            `json:"id"`
	Absent   bool              `json:"absent"`
	Topics   []string          `json:"topics"`
	Contexts []snapshotContext `json:"contexts"`
}

// snapshotContext is one context of a snapshot's session: the plan's context (its projects and
// follows), its id, its registration in force, its head key as its writer last wrote it (revision,
// authority parts and value), and its reading: the last copy it handled, its position's revision
// and its repeats.
type snapshotContext struct {
	SessionContext
	Ctx                string `json:"ctx"`
	RegistrationSeq    uint64 `json:"registration_seq"`
	RegistrationStream string `json:"registration_stream"`
	HeadRevision       uint64 `json:"head_revision"`
	HeadParts          uint64 `json:"head_parts"`
	Head               []byte `json:"head"`
	LastSeq            uint64 `json:"last_seq"`
	PositionRevision   uint64 `json:"position_revision"`
	Repeats            uint64 `json:"repeats"`
}

// snapshotStorage is where a run's snapshots live: under its results folder in the bucket, each
// build's archives in its own attempt's folder, and each snapshot's index in snapshots/.
type snapshotStorage struct {
	client *StorageClient
	bucket string
	folder string
}

// readIndex is snapshot key's index, nil where none is written.
func (s snapshotStorage) readIndex(ctx context.Context, key string) (*SnapshotIndex, error) {
	data, _, err := s.client.GetBytes(ctx, s.bucket, snapshotIndexObject(s.folder, key), 0)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot %s's index: %w", key, err)
	}
	var index SnapshotIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("snapshot %s's index: %w", key, err)
	}
	if index.Key != key {
		return nil, fmt.Errorf("snapshot %s's index names snapshot %s", key, index.Key)
	}
	return &index, nil
}

// put writes data once as object, a whole object name.
func (s snapshotStorage) put(ctx context.Context, object string, data []byte) (SnapshotObject, error) {
	obj, err := s.client.InsertOnce(ctx, s.bucket, object, octetStream, data)
	if err != nil {
		return SnapshotObject{}, fmt.Errorf("snapshot: write %s: %w", object, err)
	}
	return SnapshotObject{Object: object, Bytes: obj.Size, SHA256: sha256Hex(data), Generation: strconv.FormatInt(obj.Generation, 10)}, nil
}

// get reads obj at its generation and refuses it where its size or SHA-256 differs.
func (s snapshotStorage) get(ctx context.Context, obj SnapshotObject) ([]byte, error) {
	generation, err := strconv.ParseInt(obj.Generation, 10, 64)
	if err != nil || generation <= 0 {
		return nil, fmt.Errorf("snapshot: %s's generation %q is not a generation number", obj.Object, obj.Generation)
	}
	data, _, err := s.client.GetBytes(ctx, s.bucket, obj.Object, generation)
	if err != nil {
		return nil, fmt.Errorf("snapshot: read %s: %w", obj.Object, err)
	}
	if uint64(len(data)) != obj.Bytes || sha256Hex(data) != obj.SHA256 {
		return nil, fmt.Errorf("snapshot: %s holds %d bytes of SHA-256 %s, not the %d of %s its manifest names", obj.Object, len(data), sha256Hex(data), obj.Bytes, obj.SHA256)
	}
	return data, nil
}

// readManifest is the manifest obj names, refused where it names another snapshot than key.
func (s snapshotStorage) readManifest(ctx context.Context, obj SnapshotObject, key string) (*SnapshotManifest, error) {
	data, err := s.get(ctx, obj)
	if err != nil {
		return nil, err
	}
	var manifest SnapshotManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("snapshot %s's manifest: %w", key, err)
	}
	if manifest.Key != key || manifest.Format != snapshotFormat || manifest.Identity.Key() != key {
		return nil, fmt.Errorf("snapshot %s's manifest %s names snapshot %s of format %d, whose identity's key is %s", key, obj.Object, manifest.Key, manifest.Format, manifest.Identity.Key())
	}
	return &manifest, nil
}

// putArchive writes the archive at path, a stream's snapshot, as objects of at most
// snapshotPartBytes under prefix, each a poll of progress, and answers the whole archive and its
// parts.
func (s snapshotStorage) putArchive(ctx context.Context, path, prefix string, progress func()) (SnapshotObject, []SnapshotObject, error) {
	f, err := os.Open(path)
	if err != nil {
		return SnapshotObject{}, nil, err
	}
	defer f.Close()
	whole := sha256.New()
	archive := SnapshotObject{Object: prefix}
	var parts []SnapshotObject
	buf := make([]byte, snapshotPartBytes)
	for i := 0; ; i++ {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			part, putErr := s.put(ctx, fmt.Sprintf("%s/part-%04d", prefix, i), buf[:n])
			if putErr != nil {
				return SnapshotObject{}, nil, putErr
			}
			whole.Write(buf[:n])
			archive.Bytes += uint64(n)
			parts = append(parts, part)
			progress()
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return SnapshotObject{}, nil, err
		}
	}
	archive.SHA256 = hex.EncodeToString(whole.Sum(nil))
	return archive, parts, nil
}

// getArchive writes stream's archive to path from its parts, each read and checked against the
// manifest (get), and refuses the whole where its size or SHA-256 differs from archive.
func (s snapshotStorage) getArchive(ctx context.Context, stream SnapshotStream, path string, progress func()) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	whole := sha256.New()
	var size uint64
	for _, part := range stream.Parts {
		data, err := s.get(ctx, part)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			return err
		}
		whole.Write(data)
		size += uint64(len(data))
		progress()
	}
	if sum := hex.EncodeToString(whole.Sum(nil)); size != stream.Archive.Bytes || sum != stream.Archive.SHA256 {
		return fmt.Errorf("snapshot: %s's parts hold %d bytes of SHA-256 %s, not the archive's %d of %s", stream.Name, size, sum, stream.Archive.Bytes, stream.Archive.SHA256)
	}
	return f.Close()
}

// snapshotStreamInfo is the part of a STREAM.INFO answer a snapshot reads: the configuration's
// metadata and age, the state, and the stream's cluster.
type snapshotStreamInfo struct {
	Config struct {
		MaxAge   time.Duration     `json:"max_age"`
		Metadata map[string]string `json:"metadata"`
	} `json:"config"`
	State struct {
		Messages  uint64    `json:"messages"`
		Bytes     uint64    `json:"bytes"`
		FirstSeq  uint64    `json:"first_seq"`
		FirstTime time.Time `json:"first_ts"`
		LastSeq   uint64    `json:"last_seq"`
		Consumers int       `json:"consumer_count"`
	} `json:"state"`
	Cluster *struct {
		Leader   string `json:"leader"`
		Replicas []struct {
			Current bool `json:"current"`
		} `json:"replicas"`
	} `json:"cluster"`
}

// readStreamInfo is stream's STREAM.INFO through conn.
func readStreamInfo(ctx context.Context, conn *nats.Conn, stream string) (snapshotStreamInfo, error) {
	var info snapshotStreamInfo
	err := nativeAPI(ctx, conn, "$JS.API.STREAM.INFO."+stream, nil, &info)
	return info, err
}

// streamConsumers are the names of stream's consumers through conn, sorted.
func streamConsumers(ctx context.Context, conn *nats.Conn, stream string) ([]string, error) {
	var names []string
	for offset := 0; ; {
		var page struct {
			Total     int      `json:"total"`
			Consumers []string `json:"consumers"`
		}
		if err := nativeAPI(ctx, conn, "$JS.API.CONSUMER.NAMES."+stream, map[string]int{"offset": offset}, &page); err != nil {
			return nil, err
		}
		names = append(names, page.Consumers...)
		offset += len(page.Consumers)
		if len(page.Consumers) == 0 || offset >= page.Total {
			break
		}
	}
	slices.Sort(names)
	return names, nil
}

// accountStreams are the names of the streams of conn's account, sorted.
func accountStreams(ctx context.Context, conn *nats.Conn) ([]string, error) {
	var names []string
	for offset := 0; ; {
		var page struct {
			Total   int      `json:"total"`
			Streams []string `json:"streams"`
		}
		if err := nativeAPI(ctx, conn, "$JS.API.STREAM.NAMES", map[string]int{"offset": offset}, &page); err != nil {
			return nil, err
		}
		names = append(names, page.Streams...)
		offset += len(page.Streams)
		if len(page.Streams) == 0 || offset >= page.Total {
			break
		}
	}
	slices.Sort(names)
	return names, nil
}

// checkSnapshotStreams refuses stores whose accounts hold a stream nativeSnapshotStreams does not
// name, or lack one it names, so that a snapshot holds every stream of the run's stores.
func checkSnapshotStreams(ctx context.Context, conn func(stream string) *nats.Conn) error {
	held := map[string]bool{}
	for _, account := range nativeaccounts.StoreAccounts {
		var c *nats.Conn
		for _, stream := range nativeSnapshotStreams {
			if nativeaccounts.AccountOf(stream) == account {
				c = conn(stream)
			}
		}
		if c == nil {
			continue
		}
		names, err := accountStreams(ctx, c)
		if err != nil {
			return fmt.Errorf("snapshot: the streams of account %s: %w", account, err)
		}
		for _, name := range names {
			held[name] = true
		}
	}
	var problems []string
	for name := range held {
		if !slices.Contains(nativeSnapshotStreams, name) {
			problems = append(problems, name+" is no stream a snapshot holds")
		}
	}
	for _, name := range nativeSnapshotStreams {
		if !held[name] {
			problems = append(problems, name+" is missing")
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return fmt.Errorf("snapshot: the run's stores are not the ones a snapshot holds: %s", strings.Join(problems, "; "))
	}
	return nil
}

// snapshotStream writes stream's snapshot, its consumers among it, through conn to path, as
// $JS.API.STREAM.SNAPSHOT streams it (nats-server v2.15.4, jetstream_api.go streamSnapshot): each
// chunk acknowledged as it lands, since the server ends a snapshot whose acknowledgement waits 5
// seconds, so the archive goes to disk and never to storage on the way; progress polls each 64
// chunks. It answers the stream with its identity, state, age and consumers as its leader answered
// just before the snapshot, and its configuration and state as the server answered the snapshot's
// start, its archive not yet stored.
func snapshotStream(ctx context.Context, conn *nats.Conn, stream, path string, progress func()) (SnapshotStream, error) {
	info, err := readStreamInfo(ctx, conn, stream)
	if err != nil {
		return SnapshotStream{}, err
	}
	consumers, err := streamConsumers(ctx, conn, stream)
	if err != nil {
		return SnapshotStream{}, err
	}
	f, err := os.Create(path)
	if err != nil {
		return SnapshotStream{}, err
	}
	defer f.Close()
	out := bufio.NewWriterSize(f, 1<<20)
	inbox := nats.NewInbox()
	chunks, err := conn.SubscribeSync(inbox)
	if err != nil {
		return SnapshotStream{}, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	if err := chunks.SetPendingLimits(-1, -1); err != nil {
		return SnapshotStream{}, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	var started struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
	}
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.SNAPSHOT."+stream, map[string]any{"deliver_subject": inbox, "no_consumers": false, "chunk_size": snapshotChunkBytes}, &started); err != nil {
		return SnapshotStream{}, fmt.Errorf("snapshot %s: %w", stream, err)
	}
	for n := 1; ; n++ {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			return SnapshotStream{}, fmt.Errorf("snapshot %s: chunk %d: %w", stream, n, err)
		}
		if len(chunk.Data) == 0 {
			if status := chunk.Header.Get("Status"); status != "" && status != "204" {
				return SnapshotStream{}, fmt.Errorf("snapshot %s: the server ended the snapshot with status %s %s", stream, status, chunk.Header.Get("Description"))
			}
			break
		}
		if _, err := out.Write(chunk.Data); err != nil {
			return SnapshotStream{}, err
		}
		if chunk.Reply != "" {
			if err := conn.Publish(chunk.Reply, nil); err != nil {
				return SnapshotStream{}, fmt.Errorf("snapshot %s: acknowledge chunk %d: %w", stream, n, err)
			}
		}
		if n%64 == 0 {
			progress()
		}
	}
	if err := out.Flush(); err != nil {
		return SnapshotStream{}, err
	}
	if err := f.Close(); err != nil {
		return SnapshotStream{}, err
	}
	return SnapshotStream{Name: stream, Config: started.Config, State: started.State, Identity: info.Config.Metadata[bus.StreamIDMetadataKey],
		Messages: info.State.Messages, Bytes: info.State.Bytes, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, FirstTime: info.State.FirstTime,
		MaxAge: info.Config.MaxAge, Consumers: nonNilSlice(consumers)}, nil
}

// restoreStream restores stream through conn from the archive at path, with the configuration and
// state its snapshot answered, as $JS.API.STREAM.RESTORE takes it (nats-server v2.15.4,
// jetstream_api.go processStreamRestore): each chunk a request the server acknowledges, sent with
// no gap of 5 seconds, its activity bound, so the archive is read from disk; progress polls each 64
// chunks. A chunk answered with no responders is sent again, since the restore's interest can reach
// the stream's account after the API's answer; and the end of the data's answer must carry no
// error.
func restoreStream(ctx context.Context, conn *nats.Conn, stream SnapshotStream, path string, progress func()) error {
	var started struct {
		DeliverSubject string `json:"deliver_subject"`
	}
	if err := nativeAPI(ctx, conn, "$JS.API.STREAM.RESTORE."+stream.Name, map[string]json.RawMessage{"config": stream.Config, "state": stream.State}, &started); err != nil {
		return fmt.Errorf("restore %s: %w", stream.Name, err)
	}
	send := func(data []byte) (*nats.Msg, error) {
		for {
			answer, err := conn.RequestWithContext(ctx, started.DeliverSubject, data)
			if !errors.Is(err, nats.ErrNoResponders) {
				return answer, err
			}
			if err := workloadSleep(ctx, 10*time.Millisecond); err != nil {
				return nil, err
			}
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	in := bufio.NewReaderSize(f, snapshotChunkBytes)
	buf := make([]byte, snapshotChunkBytes)
	for n := 1; ; n++ {
		read, err := io.ReadFull(in, buf)
		if read > 0 {
			answer, sendErr := send(buf[:read])
			if sendErr != nil {
				return fmt.Errorf("restore %s: chunk %d: %w", stream.Name, n, sendErr)
			}
			if len(answer.Data) != 0 {
				return fmt.Errorf("restore %s: chunk %d: the server answered %s", stream.Name, n, answer.Data)
			}
			if n%64 == 0 {
				progress()
			}
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	end, err := send(nil)
	if err != nil {
		return fmt.Errorf("restore %s: the end of the data: %w", stream.Name, err)
	}
	var done struct {
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(end.Data, &done); err != nil {
		return fmt.Errorf("restore %s: the answer to the end of the data, %s: %w", stream.Name, end.Data, err)
	}
	if done.Error != nil {
		return fmt.Errorf("restore %s: the server did not restore the snapshot: %s", stream.Name, done.Error.Description)
	}
	return nil
}

// restoredAsSnapshot waits, polling every half second and each poll a poll of progress, until
// stream, restored through conn, holds its snapshot's identity, sequences (sameSequences),
// messages and consumers, with a leader and every replica current, and answers what differed when
// ctx ends first.
func restoredAsSnapshot(ctx context.Context, conn *nats.Conn, stream SnapshotStream, progress func()) error {
	var last string
	for {
		info, err := readStreamInfo(ctx, conn, stream.Name)
		switch {
		case err != nil:
			last = err.Error()
		case info.Config.Metadata[bus.StreamIDMetadataKey] != stream.Identity:
			last = fmt.Sprintf("identity %q, not the snapshot's %q", info.Config.Metadata[bus.StreamIDMetadataKey], stream.Identity)
		case !sameSequences(info.State.FirstSeq, info.State.LastSeq, info.State.Messages, stream):
			last = fmt.Sprintf("sequences %d to %d with %d messages, not the snapshot's %d to %d with %d", info.State.FirstSeq, info.State.LastSeq, info.State.Messages, stream.FirstSeq, stream.LastSeq, stream.Messages)
		case info.Cluster == nil || info.Cluster.Leader == "" || slices.ContainsFunc(info.Cluster.Replicas, func(r struct {
			Current bool `json:"current"`
		}) bool {
			return !r.Current
		}):
			last = "no leader with every replica current"
		default:
			consumers, err := streamConsumers(ctx, conn, stream.Name)
			if err == nil && slices.Equal(consumers, stream.Consumers) {
				return nil
			}
			last = fmt.Sprintf("consumers %v (%v), not the snapshot's %v", consumers, err, stream.Consumers)
		}
		progress()
		if err := workloadSleep(ctx, 500*time.Millisecond); err != nil {
			return fmt.Errorf("restore %s: the restored stream holds %s: %w", stream.Name, last, err)
		}
	}
}

// sameSequences is whether a stream of first and last sequences holding messages holds stream's
// sequences and messages. An empty stream's first sequence names no message: a new stream reads 0
// and the same stream restored reads 1 (nats-server v2.15.4), so it is compared only where the
// stream holds a message.
func sameSequences(first, last, messages uint64, stream SnapshotStream) bool {
	return last == stream.LastSeq && messages == stream.Messages && (messages == 0 || first == stream.FirstSeq)
}

// snapshotAgeProblem is why a snapshot of manifest restored at at, for a run whose deadline is
// deadline, is refused, "" where none: older than snapshotMaxAge at its restore, or holding, in a
// stream with an age, a message that age removes before deadline. The liveness bucket is the
// exception: its keys age out in 7 seconds, which is what makes the restored fan-out's start an
// ordinary restart.
func snapshotAgeProblem(manifest *SnapshotManifest, at, deadline time.Time) string {
	if age := at.Sub(manifest.QuietAt); age > snapshotMaxAge {
		return fmt.Sprintf("snapshot %s is %s old at its restore, past %s", manifest.Key, age.Round(time.Second), snapshotMaxAge)
	}
	for _, s := range manifest.Streams {
		if s.MaxAge <= 0 || s.Name == fanoutLivenessStream || s.Messages == 0 {
			continue
		}
		if gone := s.FirstTime.Add(s.MaxAge); !deadline.IsZero() && gone.Before(deadline) {
			return fmt.Sprintf("snapshot %s holds a message of %s stored at %s, which the stream's age of %s removes at %s, before the run's deadline %s",
				manifest.Key, s.Name, s.FirstTime.Format(time.RFC3339), s.MaxAge, gone.Format(time.RFC3339), deadline.Format(time.RFC3339))
		}
	}
	return ""
}

// nativeRestoreAllowance is what a run's deadline holds for a warm step: its snapshot's archives
// of bytes read and restored at nativeRestoreBytesPerSecond, its live sessions' live subjects
// opened at nativeStartsPerSecond, each rounded up to the second, and fan-out's start
// (nativeWarmStartBound).
func nativeRestoreAllowance(bytes uint64, live int) time.Duration {
	restore := time.Duration(math.Ceil(float64(bytes)/nativeRestoreBytesPerSecond)) * time.Second
	adopt := time.Duration(math.Ceil(float64(live)/nativeStartsPerSecond)) * time.Second
	return restore + adopt + nativeWarmStartBound
}

// nativeBuildAllowance is what a snapshot's build of profile holds beyond its starts: the
// registration sources of its sessions' contexts taken at nativeBuildSourcesPerSecond, rounded up
// to the second, and the build's tail (snapshotBuildTail).
func nativeBuildAllowance(profile ResolvedProfile) time.Duration {
	live, absent := scheduleSessions(&profile.Axes)
	contexts := 1.0
	if c := profile.Axes.ContextsPerSession; c != nil {
		contexts = 0
		for _, bucket := range c.Value {
			contexts += bucket.Contexts * bucket.Share
		}
	}
	sources := float64(live+absent) * contexts * registrationSourcesPerContext
	return time.Duration(math.Ceil(sources/nativeBuildSourcesPerSecond))*time.Second + snapshotBuildTail
}
