<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
)

// Config is one run of the rig: the cluster it measures and the size of each of its fills.
type Config struct {
	// NATSURL is the cluster's client URLs, comma-separated, as nats.Connect takes them.
	NATSURL string
	// Servers are the cluster's servers, each read before and after every step.
	Servers []ServerConfig
	// Prefix starts the name of every stream and bucket the rig makes, and the subjects of every
	// stream but the subject-index fills', which write Envoy's own forms.
	Prefix string
	// Replicas is the copies of every stream, bucket and consumer the rig makes: 3, as the hub
	// keeps them.
	Replicas int
	// PerID sizes the fills of the duplicate map.
	PerID PerIDConfig
	// Raft sizes the read of the stream groups under write.
	Raft RaftConfig
	// Consumers are the durable consumer counts, each made on a stream of its own: 1,000 and
	// 10,000.
	Consumers []int
	// Buckets is how many idle key-value buckets the bucket step makes.
	Buckets int
	// SubjectIndex is each fill of the subject index.
	SubjectIndex []SubjectIndexConfig
	// SubjectPayloadBytes is the payload of each subject-index message: 128 B, since an entry is
	// kept for its subject, not its payload.
	SubjectPayloadBytes int
	// Settle is the wait after each fill before its after-read, and before each read of a whole
	// stream: past nats-server's block cache expiry (defaultCacheBufferExpiration, 10 s in
	// 2.15.3's filestore.go), so that what a step wrote or read has left the cache, and past the
	// slowest copy's catch-up.
	Settle time.Duration
	// SampleEvery is the interval of the reads of every server during a read of a whole stream
	// and during the backup.
	SampleEvery time.Duration
	// Concurrency is how many consumer, bucket and delete calls run at once.
	Concurrency int
	// PublishWindow is how many publishes of one writer wait for their acknowledgement at once.
	PublishWindow int
}

// ServerConfig is where one server of the cluster is read.
type ServerConfig struct {
	// MonitorURL is the server's monitoring endpoint (http_port), where /varz and /jsz are.
	MonitorURL string
	// ProfileURL is the server's profiling endpoint (prof_port), where /debug/pprof/heap is, or ""
	// where none is open: then every reading is /varz mem alone. Every server has one, or none
	// does.
	ProfileURL string
}

// PerIDConfig sizes the two fills of the duplicate map.
type PerIDConfig struct {
	// Count is the first fill's messages: the notification stream's 7-day maximum, read on the
	// day of the run (2,064,165 on 2026-12-01).
	Count int
	// Scale is the second fill's multiple of Count: 10, for ten times.
	Scale int
	// MessageBytes is each message's payload: the stream's mean message size, read on the day of
	// the run (1,670 B on 2026-12-01). The Raft read's writes take it too.
	MessageBytes int
	// IDBytes is each Nats-Msg-Id's length.
	IDBytes int
	// Window is the stream's age and its duplicate window: 72 hours.
	Window time.Duration
}

// RaftConfig sizes the read of the stream groups under write.
type RaftConfig struct {
	// Streams is how many stream groups are written at once.
	Streams int
	// Rate is each stream's publishes a second: ten times the busiest hour of
	// ENVOY_NOTIFICATIONS, read on the day of the run.
	Rate float64
	// For is how long the writes run before the read under write.
	For time.Duration
}

// SubjectIndexConfig is one fill of the subject index: Count messages each under a subject of its
// own, then Count under one subject.
type SubjectIndexConfig struct {
	// Name names the fill in the result.
	Name string
	// Shape is the form of its subjects.
	Shape SubjectShape
	// Count is the messages of each of its two streams.
	Count int
	// Length is every subject's length in bytes, the shape's padding grown to it; 0 for the
	// shape's shortest.
	Length int
	// LengthFrom names the declared store whose longest subject set Length.
	LengthFrom string
}

// The bounds of the rig's calls to the cluster.
const (
	// apiTimeout bounds each JetStream API call whose context has no deadline: the delete of a
	// stream that holds the scaled fill takes longer than nats.go's 5-second default.
	apiTimeout = time.Minute
	// ackWait bounds each asynchronous publish's wait for its acknowledgement.
	ackWait = time.Minute
	// cleanupTimeout bounds the deletes of what a run made, which run after its context may have
	// ended.
	cleanupTimeout = 2 * time.Minute
	// paceTick is how often a writer of the Raft read publishes what its rate has made due.
	paceTick = 10 * time.Millisecond
)

// errCleanup marks a run whose measurement finished but whose stores were not all deleted.
var errCleanup = errors.New("delete the rig's stores")

// rig is one run of Run.
type rig struct {
	cfg Config
	// names are the servers' names, in the order of cfg.Servers.
	names []string
	// heap is whether every server has a profiling endpoint.
	heap   bool
	client *http.Client
	nc     *nats.Conn
	js     jetstream.JetStream

	mu sync.Mutex
	// made holds each stream the rig made and has not deleted, a bucket's by its stream's name.
	made map[string]bool
}

// Run measures every holder on the cluster cfg names, in this order: the idle servers and the
// meta group, the idle buckets with their Raft groups, the stream groups under write, the durable
// consumers, the duplicate map with the block cache's and a backup's peaks on its larger stream,
// and the subject index. It refuses a cluster that holds any stream when it starts, since it reads
// the idle memory and the meta group on an empty one, and it deletes every stream and bucket it
// made before it returns. A run whose measurement finished but whose deletes failed returns its
// result with an error that wraps errCleanup; any other error returns no result.
func Run(ctx context.Context, cfg Config) (result Result, err error) {
	if err := cfg.validate(); err != nil {
		return Result{}, err
	}
	nc, err := nats.Connect(cfg.NATSURL, nats.Name("natsmem"))
	if err != nil {
		return Result{}, fmt.Errorf("connect to the cluster: %w", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(apiTimeout))
	if err != nil {
		return Result{}, fmt.Errorf("open JetStream: %w", err)
	}
	r := &rig{
		cfg:    cfg,
		heap:   cfg.Servers[0].ProfileURL != "",
		client: &http.Client{Timeout: readTimeout},
		nc:     nc,
		js:     js,
		made:   map[string]bool{},
	}
	defer func() {
		if cleanupErr := r.deleteMade(ctx); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("%w: %w", errCleanup, cleanupErr))
		}
	}()
	return r.run(ctx)
}

// validate names every setting of c the rig cannot run with.
func (c Config) validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if c.NATSURL == "" {
		add("no NATS URL")
	}
	if len(c.Servers) == 0 {
		add("no server to read")
	}
	profiles := 0
	for i, server := range c.Servers {
		if server.MonitorURL == "" {
			add("server %d has no monitoring URL", i+1)
		}
		if server.ProfileURL != "" {
			profiles++
		}
	}
	if profiles != 0 && profiles != len(c.Servers) {
		add("%d of %d servers have a profiling URL: give every server one, or none", profiles, len(c.Servers))
	}
	if !storeName(c.Prefix) {
		add("the prefix %q is not a store name's letters, digits, - and _", c.Prefix)
	}
	if c.Replicas < 1 {
		add("%d replicas, fewer than 1", c.Replicas)
	}
	if c.PerID.Count < 1 || c.PerID.Scale < 1 || c.PerID.MessageBytes < 1 {
		add("a per-id count of %d, scale of %d or message size of %d is below 1", c.PerID.Count, c.PerID.Scale, c.PerID.MessageBytes)
	} else if digits := len(strconv.Itoa(c.PerID.Count * c.PerID.Scale)); c.PerID.IDBytes < digits {
		add("an id of %d bytes cannot number %d messages: give at least %d", c.PerID.IDBytes, c.PerID.Count*c.PerID.Scale, digits)
	}
	if c.PerID.Window <= 0 {
		add("the per-id window %s is not positive", c.PerID.Window)
	}
	if c.Raft.Streams < 1 || c.Raft.Rate <= 0 || c.Raft.For <= 0 {
		add("the Raft read's %d streams, rate of %g a second or %s of writes is not positive", c.Raft.Streams, c.Raft.Rate, c.Raft.For)
	}
	if len(c.Consumers) == 0 {
		add("no consumer count")
	}
	for _, count := range c.Consumers {
		if count < 1 {
			add("a consumer count of %d is below 1", count)
		}
	}
	if c.Buckets < 1 {
		add("%d buckets, fewer than 1", c.Buckets)
	}
	if len(c.SubjectIndex) == 0 {
		add("no subject-index fill")
	}
	named := map[string]bool{}
	for _, fill := range c.SubjectIndex {
		switch {
		case fill.Name == "":
			add("a subject-index fill has no name")
		case named[fill.Name]:
			add("two subject-index fills are named %s", fill.Name)
		}
		named[fill.Name] = true
		switch {
		case !fill.Shape.known():
			add("the subject-index fill %s has the unknown shape %q", fill.Name, fill.Shape)
		case fill.Length != 0 && fill.Length < fill.Shape.shortest():
			add("the subject-index fill %s: a subject of %s is at least %d bytes, not %d", fill.Name, fill.Shape, fill.Shape.shortest(), fill.Length)
		}
		if fill.Count < 1 {
			add("the subject-index fill %s has a count of %d, below 1", fill.Name, fill.Count)
		}
	}
	if c.SubjectPayloadBytes < 1 {
		add("a subject-index payload of %d bytes is below 1", c.SubjectPayloadBytes)
	}
	if c.Settle < 0 || c.SampleEvery <= 0 {
		add("a settle of %s or a sample interval of %s is negative or zero", c.Settle, c.SampleEvery)
	}
	if c.Concurrency < 1 || c.PublishWindow < 1 {
		add("a concurrency of %d or a publish window of %d is below 1", c.Concurrency, c.PublishWindow)
	}
	if len(problems) > 0 {
		return fmt.Errorf("the rig cannot run with %s", strings.Join(problems, "; "))
	}
	return nil
}

// storeName reports whether name is a non-empty run of letters, digits, - and _, which a stream's
// name and a bucket's both admit.
func storeName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// run identifies the servers and runs every step in turn.
func (r *rig) run(ctx context.Context) (Result, error) {
	version, err := r.identify(ctx)
	if err != nil {
		return Result{}, err
	}
	res := Result{ServerVersion: version, MeasuredAt: time.Now().UTC(), Servers: r.names, Basis: basisVarzMem}
	if r.heap {
		res.Basis = basisHeap
	}
	for _, step := range []struct {
		name string
		run  func(context.Context, *Result) error
	}{
		{"idle", r.idle},
		{"buckets", r.buckets},
		{"Raft under write", r.raftUnderWrite},
		{"consumers", r.consumers},
		{"per id", r.perID},
		{"subject index", r.subjectIndex},
	} {
		if err := step.run(ctx, &res); err != nil {
			return Result{}, fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return res, nil
}

// identify reads each server's name and version from its /varz, and refuses servers of different
// versions.
func (r *rig) identify(ctx context.Context) (string, error) {
	r.names = make([]string, len(r.cfg.Servers))
	var version string
	for i, server := range r.cfg.Servers {
		v, err := r.readVarz(ctx, server)
		if err != nil {
			return "", err
		}
		if v.Version == "" {
			return "", fmt.Errorf("%s's /varz names no version", server.MonitorURL)
		}
		if i > 0 && v.Version != version {
			return "", fmt.Errorf("the servers run different versions: %s runs %s, and %s runs %s", r.names[0], version, v.Name, v.Version)
		}
		version = v.Version
		r.names[i] = v.Name
	}
	return version, nil
}

// idle reads each server before the rig makes any store: its memory (Result.Idle) and its heap
// under the Raft frames, all the meta group's, the only group of a cluster with no stream
// (Raft.Meta).
func (r *rig) idle(ctx context.Context, res *Result) error {
	c, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	if c.streams > 0 {
		return fmt.Errorf("the cluster holds %d streams before the rig makes any: the idle memory and the meta group are read on an empty cluster", c.streams)
	}
	readings, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	res.Idle = Idle{Servers: make([]ServerReading, len(readings)), GroupCount: c.groups}
	res.Raft.Meta = MetaGroup{GroupCount: c.groups, Frames: holderFrames[raftHolder], Servers: make([]ServerFrames, len(readings))}
	for i, reading := range readings {
		res.Idle.Servers[i] = ServerReading{Server: r.names[i], Reading: reading}
		res.Idle.VarzMem = max(res.Idle.VarzMem, reading.VarzMem)
		res.Idle.Heap = max(res.Idle.Heap, reading.Heap)
		res.Raft.Meta.Servers[i] = ServerFrames{Server: r.names[i], Bytes: reading.Raft}
		res.Raft.Meta.Bytes = max(res.Raft.Meta.Bytes, reading.Raft)
	}
	res.Raft.GroupCount = c.groups
	res.Raft.DurableGroups = durableGroups
	return nil
}

// buckets makes Config.Buckets idle buckets at once and reads what one costs (Result.Buckets) and
// what its Raft group costs (Raft.IdleBucket), then deletes them.
func (r *rig) buckets(ctx context.Context, res *Result) error {
	groupsBefore, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	streams := make([]string, r.cfg.Buckets)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(r.cfg.Concurrency)
	for i := range streams {
		bucket := fmt.Sprintf("%s_bucket_%d", r.cfg.Prefix, i+1)
		streams[i] = "KV_" + bucket
		r.track(streams[i])
		g.Go(func() error {
			if _, err := r.js.CreateKeyValue(gctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: r.cfg.Replicas, Storage: jetstream.FileStorage}); err != nil {
				return fmt.Errorf("create bucket %s: %w", bucket, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := r.settle(ctx); err != nil {
		return err
	}
	groupsAfter, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	cost := r.cost(len(streams), before, after, raftHolder)
	res.Buckets = Buckets{Replicas: r.cfg.Replicas, Cost: cost}
	res.Raft.IdleBucket = RaftGroups{GroupCountBefore: groupsBefore.groups, GroupCountAfter: groupsAfter.groups, Cost: cost}
	res.Raft.GroupCount = max(res.Raft.GroupCount, groupsAfter.groups)
	return r.deleteStreams(ctx, streams)
}

// raftUnderWrite makes Raft.Streams streams, writes each at Raft.Rate, and reads what one stream
// group costs while the writes run (Raft.StreamUnderWrite), then deletes them.
func (r *rig) raftUnderWrite(ctx context.Context, res *Result) error {
	groupsBefore, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	streams := make([]string, r.cfg.Raft.Streams)
	subjects := make([]string, r.cfg.Raft.Streams)
	for i := range streams {
		streams[i] = fmt.Sprintf("%s_RAFT_%d", r.cfg.Prefix, i+1)
		subjects[i] = fmt.Sprintf("%s.raft.%d", r.cfg.Prefix, i+1)
		if err := r.createStream(ctx, jetstream.StreamConfig{Name: streams[i], Subjects: []string{subjects[i]}}); err != nil {
			return err
		}
	}
	payload := make([]byte, r.cfg.PerID.MessageBytes)
	writing, stop := context.WithCancel(ctx)
	defer stop()
	writers, wctx := errgroup.WithContext(writing)
	for _, subject := range subjects {
		writers.Go(func() error { return r.pace(wctx, subject, payload) })
	}
	var groupsAfter census
	var after []Reading
	readErr := func() error {
		if err := wait(wctx, r.cfg.Raft.For); err != nil {
			return err
		}
		var err error
		if groupsAfter, err = r.readCensus(wctx); err != nil {
			return err
		}
		after, err = r.read(wctx, true)
		return err
	}()
	stop()
	// A writer returns no error for the end of its context, so an error here is a publish the
	// stream refused, which also ended the read.
	if err := writers.Wait(); err != nil {
		return err
	}
	if readErr != nil {
		return readErr
	}
	res.Raft.StreamUnderWrite = RaftGroups{
		GroupCountBefore: groupsBefore.groups,
		GroupCountAfter:  groupsAfter.groups,
		RatePerSecond:    r.cfg.Raft.Rate,
		Cost:             r.cost(len(streams), before, after, raftHolder),
	}
	res.Raft.GroupCount = max(res.Raft.GroupCount, groupsAfter.groups)
	return r.deleteStreams(ctx, streams)
}

// pace publishes payload on subject at Raft.Rate until ctx ends, and returns the first publish its
// stream refused or did not acknowledge; the end of ctx is no error.
func (r *rig) pace(ctx context.Context, subject string, payload []byte) (err error) {
	p, err := r.newPublisher()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	tick := time.NewTicker(paceTick)
	defer tick.Stop()
	start := time.Now()
	sent := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			due := int(r.cfg.Raft.Rate*now.Sub(start).Seconds()) - sent
			for range due {
				if err := p.publish(ctx, &nats.Msg{Subject: subject, Data: payload}); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				sent++
			}
		}
	}
}

// consumers reads the cost of one durable consumer at each of Config.Consumers' counts.
func (r *rig) consumers(ctx context.Context, res *Result) error {
	for _, count := range r.cfg.Consumers {
		entry, err := r.consumerFill(ctx, count)
		if err != nil {
			return err
		}
		res.Consumers = append(res.Consumers, entry)
	}
	return nil
}

// consumerFill makes count durable consumers on a stream of their own, reads what one costs, and
// deletes the stream.
func (r *rig) consumerFill(ctx context.Context, count int) (Consumers, error) {
	stream := fmt.Sprintf("%s_CONSUMERS_%d", r.cfg.Prefix, count)
	subject := fmt.Sprintf("%s.consumers.%d", r.cfg.Prefix, count)
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}}); err != nil {
		return Consumers{}, err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return Consumers{}, err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(r.cfg.Concurrency)
	for i := range count {
		durable := fmt.Sprintf("durable_%d", i+1)
		g.Go(func() error {
			config := jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy, Replicas: r.cfg.Replicas}
			if _, err := r.js.CreateOrUpdateConsumer(gctx, stream, config); err != nil {
				return fmt.Errorf("create consumer %s on %s: %w", durable, stream, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return Consumers{}, err
	}
	if err := r.settle(ctx); err != nil {
		return Consumers{}, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return Consumers{}, err
	}
	entry := Consumers{Stream: stream, Replicas: r.cfg.Replicas, Cost: r.cost(count, before, after, raftHolder)}
	if err := r.deleteStreams(ctx, []string{stream}); err != nil {
		return Consumers{}, err
	}
	return entry, nil
}

// perID fills the duplicate map at PerID.Count and at Scale times as many, then reads the block
// cache's peak in a read of the larger stream and a backup's peak on its leader, and deletes it.
func (r *rig) perID(ctx context.Context, res *Result) error {
	sizes := []int{r.cfg.PerID.Count, r.cfg.PerID.Count * r.cfg.PerID.Scale}
	for i, count := range sizes {
		entry, err := r.perIDFill(ctx, i+1, count)
		if err != nil {
			return err
		}
		res.PerID = append(res.PerID, entry)
		if i < len(sizes)-1 {
			if err := r.deleteStreams(ctx, []string{entry.Stream}); err != nil {
				return err
			}
		}
	}
	scaled := res.PerID[len(res.PerID)-1].Stream
	var err error
	if res.BlockCache, err = r.wholeRead(ctx, scaled); err != nil {
		return fmt.Errorf("block cache: %w", err)
	}
	if res.Backup, err = r.backup(ctx, scaled); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return r.deleteStreams(ctx, []string{scaled})
}

// perIDFill writes count messages, each with a Nats-Msg-Id of its own and all under one subject,
// to a stream whose age and duplicate window are PerID.Window, and reads what one id costs.
func (r *rig) perIDFill(ctx context.Context, n, count int) (PerID, error) {
	stream := fmt.Sprintf("%s_PER_ID_%d", r.cfg.Prefix, n)
	subject := fmt.Sprintf("%s.per-id.%d", r.cfg.Prefix, n)
	window := r.cfg.PerID.Window
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, MaxAge: window, Duplicates: window}); err != nil {
		return PerID{}, err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return PerID{}, err
	}
	payload := make([]byte, r.cfg.PerID.MessageBytes)
	err = r.publishAll(ctx, count, func(i int) (*nats.Msg, []jetstream.PublishOpt) {
		return &nats.Msg{Subject: subject, Data: payload}, []jetstream.PublishOpt{jetstream.WithMsgID(messageID(i, r.cfg.PerID.IDBytes))}
	})
	if err != nil {
		return PerID{}, fmt.Errorf("fill %s: %w", stream, err)
	}
	if err := r.expectStored(ctx, stream, count, 1); err != nil {
		return PerID{}, err
	}
	if err := r.settle(ctx); err != nil {
		return PerID{}, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return PerID{}, err
	}
	return PerID{
		Stream:       stream,
		Subject:      subject,
		MessageBytes: r.cfg.PerID.MessageBytes,
		IDBytes:      r.cfg.PerID.IDBytes,
		Window:       window.String(),
		Cost:         r.cost(count, before, after, duplicateMapHolder),
	}, nil
}

// wholeRead reads every message of stream through an ordered consumer, as the read of a whole
// stream that once cost a hub's leader 3,535 MiB did (INFRA-5508), and reads each server's peak
// during it.
func (r *rig) wholeRead(ctx context.Context, stream string) (Peak, error) {
	return r.peakDuring(ctx, stream, func(info *jetstream.StreamInfo) error {
		consumer, err := r.js.OrderedConsumer(ctx, stream, jetstream.OrderedConsumerConfig{})
		if err != nil {
			return fmt.Errorf("read %s: %w", stream, err)
		}
		messages, err := consumer.Messages()
		if err != nil {
			return fmt.Errorf("read %s: %w", stream, err)
		}
		defer messages.Stop()
		for read := uint64(0); read < info.State.Msgs; read++ {
			if _, err := messages.Next(jetstream.NextContext(ctx)); err != nil {
				return fmt.Errorf("read %s: message %d of %d: %w", stream, read+1, info.State.Msgs, err)
			}
		}
		return nil
	})
}

// backup reads stream's snapshot, as a backup of it does, and reads each server's peak during it,
// the leader's among them.
func (r *rig) backup(ctx context.Context, stream string) (Peak, error) {
	return r.peakDuring(ctx, stream, func(*jetstream.StreamInfo) error {
		_, err := snapshot(ctx, r.nc, stream)
		return err
	})
}

// peakDuring waits Settle, reads every server, then runs step on stream while sampling every
// server, and returns each server's peak against its reading before.
func (r *rig) peakDuring(ctx context.Context, stream string, step func(*jetstream.StreamInfo) error) (Peak, error) {
	if err := r.settle(ctx); err != nil {
		return Peak{}, err
	}
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return Peak{}, err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return Peak{}, err
	}
	started := time.Now()
	s := r.startSampler(ctx)
	stepErr := step(info)
	peaks, samples, sampleErr := s.end()
	if err := errors.Join(stepErr, sampleErr); err != nil {
		return Peak{}, err
	}
	p := Peak{
		Stream:      stream,
		Messages:    info.State.Msgs,
		StreamBytes: info.State.Bytes,
		Samples:     samples,
		Seconds:     time.Since(started).Seconds(),
		Frames:      holderFrames[msgBlockHolder],
		Servers:     make([]PeakServer, len(before)),
	}
	if info.Cluster != nil {
		p.Leader = info.Cluster.Leader
	}
	for i := range before {
		p.Servers[i] = PeakServer{Server: r.names[i], Before: before[i], Peak: peaks[i]}
		p.Bytes = largest(i, p.Bytes, r.rise(before[i], peaks[i]))
		p.VarzMemBytes = largest(i, p.VarzMemBytes, peaks[i].VarzMem-before[i].VarzMem)
		p.FrameBytes = largest(i, p.FrameBytes, peaks[i].frames(msgBlockHolder)-before[i].frames(msgBlockHolder))
	}
	return p, nil
}

// subjectIndex reads the cost of one subject-index entry at each of Config.SubjectIndex's fills.
func (r *rig) subjectIndex(ctx context.Context, res *Result) error {
	payload := make([]byte, r.cfg.SubjectPayloadBytes)
	for i, fill := range r.cfg.SubjectIndex {
		entry, err := r.subjectFill(ctx, i+1, fill, payload)
		if err != nil {
			return fmt.Errorf("%s: %w", fill.Name, err)
		}
		res.SubjectIndex = append(res.SubjectIndex, entry)
	}
	return nil
}

// subjectFill writes fill.Count messages each under a subject of its own to one stream, then as
// many under one subject to another, and reads the cost of one entry as the difference of the two
// rises ÷ the count, on the server where it is largest.
func (r *rig) subjectFill(ctx context.Context, n int, fill SubjectIndexConfig, payload []byte) (SubjectIndex, error) {
	distinct, total, err := r.subjectStream(ctx, fmt.Sprintf("%s_SUBJECTS_%d_DISTINCT", r.cfg.Prefix, n), fill, payload, true)
	if err != nil {
		return SubjectIndex{}, err
	}
	one, _, err := r.subjectStream(ctx, fmt.Sprintf("%s_SUBJECTS_%d_ONE", r.cfg.Prefix, n), fill, payload, false)
	if err != nil {
		return SubjectIndex{}, err
	}
	entry := SubjectIndex{
		Name:              fill.Name,
		Shape:             string(fill.Shape),
		Example:           fill.Shape.subject(0, fill.Length),
		Count:             fill.Count,
		MeanSubjectLength: float64(total) / float64(fill.Count),
		LengthFrom:        fill.LengthFrom,
		PayloadBytes:      len(payload),
		Distinct:          distinct,
		One:               one,
	}
	for i := range distinct.Servers {
		d, o := distinct.Servers[i], one.Servers[i]
		entry.DeltaBytes = largest(i, entry.DeltaBytes, r.rise(d.Before, d.After)-r.rise(o.Before, o.After))
		frames := d.After.SubjectTree - d.Before.SubjectTree - (o.After.SubjectTree - o.Before.SubjectTree)
		entry.FrameDeltaBytes = largest(i, entry.FrameDeltaBytes, frames)
	}
	entry.BytesPerEntry = perUnit(entry.DeltaBytes, fill.Count)
	entry.FrameBytesPerEntry = perUnit(entry.FrameDeltaBytes, fill.Count)
	return entry, nil
}

// subjectStream writes fill.Count messages of payload to a stream of limits retention, each under
// a subject of fill's shape of its own where distinct, else all under its first, with no
// Nats-Msg-Id, so the duplicate map holds none (nats-server gives a stream that sets no window a
// 2-minute one, so the rig leaves out the ids rather than the window). It returns the fill's cost
// and its subjects' total length, and deletes the stream.
func (r *rig) subjectStream(ctx context.Context, stream string, fill SubjectIndexConfig, payload []byte, distinct bool) (Cost, int64, error) {
	first := fill.Shape.subject(0, fill.Length)
	subjects, held := []string{first}, 1
	if distinct {
		subjects, held = []string{fill.Shape.filter()}, fill.Count
	}
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: subjects, Retention: jetstream.LimitsPolicy}); err != nil {
		return Cost{}, 0, err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return Cost{}, 0, err
	}
	var total int64
	err = r.publishAll(ctx, fill.Count, func(i int) (*nats.Msg, []jetstream.PublishOpt) {
		subject := first
		if distinct {
			subject = fill.Shape.subject(i, fill.Length)
		}
		total += int64(len(subject))
		return &nats.Msg{Subject: subject, Data: payload}, nil
	})
	if err != nil {
		return Cost{}, 0, fmt.Errorf("fill %s: %w", stream, err)
	}
	if err := r.expectStored(ctx, stream, fill.Count, held); err != nil {
		return Cost{}, 0, err
	}
	if err := r.settle(ctx); err != nil {
		return Cost{}, 0, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return Cost{}, 0, err
	}
	cost := r.cost(fill.Count, before, after, subjectTreeHolder)
	if err := r.deleteStreams(ctx, []string{stream}); err != nil {
		return Cost{}, 0, err
	}
	return cost, total, nil
}

// publishAll publishes count messages, the i'th of them msg(i), and waits for every
// acknowledgement.
func (r *rig) publishAll(ctx context.Context, count int, msg func(i int) (*nats.Msg, []jetstream.PublishOpt)) (err error) {
	p, err := r.newPublisher()
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	for i := range count {
		m, opts := msg(i)
		if err := p.publish(ctx, m, opts...); err != nil {
			return err
		}
	}
	return nil
}

// createStream makes a file-backed stream of Replicas copies, tracked for deletion.
func (r *rig) createStream(ctx context.Context, config jetstream.StreamConfig) error {
	config.Replicas = r.cfg.Replicas
	config.Storage = jetstream.FileStorage
	r.track(config.Name)
	if _, err := r.js.CreateStream(ctx, config); err != nil {
		return fmt.Errorf("create stream %s: %w", config.Name, err)
	}
	return nil
}

// streamInfo reads stream's information.
func (r *rig) streamInfo(ctx context.Context, stream string) (*jetstream.StreamInfo, error) {
	s, err := r.js.Stream(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return s.CachedInfo(), nil
}

// expectStored refuses a stream that does not hold msgs messages under subjects subjects.
func (r *rig) expectStored(ctx context.Context, stream string, msgs, subjects int) error {
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return err
	}
	if info.State.Msgs != uint64(msgs) || info.State.NumSubjects != uint64(subjects) {
		return fmt.Errorf("stream %s holds %d messages under %d subjects, not %d under %d", stream, info.State.Msgs, info.State.NumSubjects, msgs, subjects)
	}
	return nil
}

// track records stream as made by the rig.
func (r *rig) track(stream string) {
	r.mu.Lock()
	r.made[stream] = true
	r.mu.Unlock()
}

// deleteStreams deletes each of streams, Concurrency at once, and returns every delete that
// failed. A stream that is already gone is no failure.
func (r *rig) deleteStreams(ctx context.Context, streams []string) error {
	var mu sync.Mutex
	var failed []error
	var g errgroup.Group
	g.SetLimit(r.cfg.Concurrency)
	for _, stream := range streams {
		g.Go(func() error {
			if err := r.js.DeleteStream(ctx, stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
				mu.Lock()
				failed = append(failed, fmt.Errorf("delete stream %s: %w", stream, err))
				mu.Unlock()
				return nil
			}
			r.mu.Lock()
			delete(r.made, stream)
			r.mu.Unlock()
			return nil
		})
	}
	_ = g.Wait() // Every call returns nil: failed holds the failures.
	return errors.Join(failed...)
}

// deleteMade deletes every stream the rig made and has not deleted, within cleanupTimeout of
// ctx's end or of now.
func (r *rig) deleteMade(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	r.mu.Lock()
	streams := slices.Sorted(maps.Keys(r.made))
	r.mu.Unlock()
	return r.deleteStreams(ctx, streams)
}

// settle waits Config.Settle, or until ctx ends.
func (r *rig) settle(ctx context.Context) error {
	return wait(ctx, r.cfg.Settle)
}

// wait waits d, or until ctx ends.
func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// cost is what a step that added count units cost on the server where it cost most, read from
// each server's readings before and after it, with the part under h's frames.
func (r *rig) cost(count int, before, after []Reading, h holder) Cost {
	c := Cost{Count: count, Frames: holderFrames[h], Servers: make([]ServerDelta, len(before))}
	for i := range before {
		c.Servers[i] = ServerDelta{Server: r.names[i], Before: before[i], After: after[i]}
		c.Bytes = largest(i, c.Bytes, r.rise(before[i], after[i]))
		c.FrameBytes = largest(i, c.FrameBytes, after[i].frames(h)-before[i].frames(h))
	}
	c.BytesPerUnit = perUnit(c.Bytes, count)
	c.FrameBytesPerUnit = perUnit(c.FrameBytes, count)
	return c
}

// rise is a server's rise from before to after: of its live heap in a run that reads heap
// profiles, else of its /varz mem.
func (r *rig) rise(before, after Reading) int64 {
	if r.heap {
		return after.Heap - before.Heap
	}
	return after.VarzMem - before.VarzMem
}

// largest is v for the first server (i 0), else the larger of current and v.
func largest(i int, current, v int64) int64 {
	if i == 0 {
		return v
	}
	return max(current, v)
}

// perUnit is bytes ÷ count, 0 for no unit.
func perUnit(bytes int64, count int) float64 {
	if count == 0 {
		return 0
	}
	return float64(bytes) / float64(count)
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
)

// Config is one run of the rig: the cluster it measures and the size of each of its fills.
type Config struct {
	// NATSURL is the cluster's client URLs, comma-separated, as nats.Connect takes them.
	NATSURL string
	// Servers are the cluster's servers, each read before and after every step.
	Servers []ServerConfig
	// Prefix starts synthetic store names and subjects. Backup stores use the declared topology,
	// and subject-index fills use Envoy's own forms.
	Prefix string
	// Replicas is the copies of every stream, bucket and consumer the rig makes: 3, as the hub
	// keeps them.
	Replicas int
	// PerID sizes the fills of the duplicate map.
	PerID PerIDConfig
	// MixtureFile selects the source-form two-window experiment instead of uniform holder fills.
	MixtureFile string
	// MixtureReviewSHA256 is the digest the caller's exact-input gap review approved.
	MixtureReviewSHA256 string
	// RigRevision identifies the build when the caller supplies it rather than stamping it.
	RigRevision string
	// PacketBuilder defaults to SourcePacketBuilder, including the real Slack normalizers.
	PacketBuilder PacketBuilder
	// Raft sizes the read of the stream groups under write.
	Raft RaftConfig
	// Consumers are the durable consumer counts, each made on a stream of its own: 1,000 and
	// 10,000.
	Consumers []int
	// Buckets is how many idle key-value buckets the bucket step makes.
	Buckets int
	// SubjectIndex is each fill of the subject index.
	SubjectIndex []SubjectIndexConfig
	// SubjectPayloadBytes is the payload of each subject-index message: 128 B, since an entry is
	// kept for its subject, not its payload.
	SubjectPayloadBytes int
	// Settle is the wait after each fill before its after-read, and before each read of a whole
	// stream: past nats-server's block cache expiry (defaultCacheBufferExpiration, 10 s in
	// 2.15.3's filestore.go), so that what a step wrote or read has left the cache, and past the
	// slowest copy's catch-up.
	Settle time.Duration
	// SampleEvery is the interval of the reads of every server during a read of a whole stream
	// and during the backup.
	SampleEvery time.Duration
	// Concurrency is how many consumer, bucket and delete calls run at once.
	Concurrency int
	// PublishWindow is how many publishes of one writer wait for their acknowledgement at once.
	PublishWindow int
	// BackupCmd is the real envoy-infra store backup argv. It is never part of Result.
	BackupCmd []string
	// ForcedSampleEvery is the cadence of the second, forced-GC peak run.
	ForcedSampleEvery time.Duration
	// QuiesceTimeout bounds each baseline and negative control.
	QuiesceTimeout time.Duration
	// EpsilonBytes bounds consecutive readings; ResidualBytes bounds post-delete live heap.
	EpsilonBytes  int64
	ResidualBytes int64
	// RaftToleranceBytes bounds Raft-frame noise above idle plus expected stream groups.
	RaftToleranceBytes int64
	// NullFor is the idle sampler-noise window.
	NullFor time.Duration
	// PhaseFile is an optional append-and-sync phase log, never serialized.
	PhaseFile string
	// WriteBackupUser selects credential generation instead of a measurement.
	WriteBackupUser string
	// ResetFile, when set, has every post-delete negative control replace the servers with fresh
	// ones through a file handshake with the process that runs them (resetServers), so each
	// experiment starts on servers that hold nothing an earlier one left. It is never serialized.
	ResetFile string
}

// ServerConfig is where one server of the cluster is read.
type ServerConfig struct {
	// MonitorURL is the server's monitoring endpoint (http_port), where /varz and /jsz are.
	MonitorURL string
	// ProfileURL is the profiling endpoint bound to this client/monitor slot by the operator.
	// Run requires three distinct nonempty profiling endpoints.
	ProfileURL string
}

// PerIDConfig sizes the two fills of the duplicate map.
type PerIDConfig struct {
	// Count is the first fill's messages: the notification stream's 7-day maximum, read on the
	// day of the run (2,064,165 on 2026-12-01).
	Count int
	// Scale is the second fill's multiple of Count: 10, for ten times.
	Scale int
	// MessageBytes is each message's payload: the stream's mean message size, read on the day of
	// the run (1,670 B on 2026-12-01). The Raft read's writes take it too.
	MessageBytes int
	// IDBytes is each Nats-Msg-Id's length.
	IDBytes int
	// Window is MaxAge and the duplicate window: 72 h unless the mixture run shortens it.
	Window time.Duration
}

// RaftConfig sizes the read of the stream groups under write.
type RaftConfig struct {
	// Streams is how many stream groups are written at once.
	Streams int
	// Rate is each stream's publishes a second: ten times the busiest hour of
	// ENVOY_NOTIFICATIONS, read on the day of the run.
	Rate float64
	// For is how long the writes run before the read under write.
	For time.Duration
}

// SubjectIndexConfig is one fill of the subject index: Count messages each under a subject of its
// own, then Count under one subject.
type SubjectIndexConfig struct {
	// Name names the fill in the result.
	Name string
	// Shape is the form of its subjects.
	Shape SubjectShape
	// Count is the messages of each of its two streams.
	Count int
	// Length is every subject's length in bytes, the shape's padding grown to it; 0 for the
	// shape's shortest.
	Length int
	// LengthFrom names the declared store whose longest subject set Length.
	LengthFrom string
}

// The bounds of the rig's calls to the cluster.
const (
	// apiTimeout bounds each JetStream API call whose context has no deadline: the delete of a
	// stream that holds the scaled fill takes longer than nats.go's 5-second default.
	apiTimeout = time.Minute
	// ackWait bounds each asynchronous publish's wait for its acknowledgement.
	ackWait = time.Minute
	// cleanupTimeout bounds the deletes of what a run made, which run after its context may have
	// ended.
	cleanupTimeout = 2 * time.Minute
	// paceTick is how often a writer of the Raft read publishes what its rate has made due.
	paceTick = 10 * time.Millisecond
)

// errCleanup marks a run whose measurement finished but whose stores were not all deleted.
var errCleanup = errors.New("delete the rig's stores")

// rig is one run of Run.
type rig struct {
	cfg Config
	// names are the servers' names, in the order of cfg.Servers.
	names []string
	// heap is whether every server has a profiling endpoint.
	heap   bool
	client *http.Client
	nc     *nats.Conn
	js     jetstream.JetStream

	mu sync.Mutex
	// made holds each stream the rig made and has not deleted, a bucket's by its stream's name.
	made     map[string]bool
	idleRead []Reading
	// groupBytes is each server's per-group Raft heap measured on the idle buckets.
	groupBytes []int64
	idleGroups int
	// version is the servers' version identify read first; a reset refuses servers of another.
	version string
	// resets is the sequence number of the last reset requested (resetServers).
	resets int
}

// Run measures every holder on the cluster cfg names, in this order: the idle servers and the
// meta group, the idle buckets with their Raft groups, the stream groups under write, the durable
// consumers, the duplicate map with the block cache's and a backup's peaks on its larger stream,
// and the subject index. It refuses a cluster that holds any stream when it starts, since it reads
// the idle memory and the meta group on an empty one, and it deletes every stream and bucket it
// made before it returns. A run whose measurement finished but whose deletes failed returns its
// result with an error that wraps errCleanup. Mixture mode preserves partial gate/control evidence
// with its error and never treats that partial result as a completed measurement.
func Run(ctx context.Context, cfg Config) (result Result, err error) {
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return Result{}, err
	}
	r := &rig{
		cfg:    cfg,
		heap:   cfg.Servers[0].ProfileURL != "",
		client: &http.Client{Timeout: readTimeout},
		made:   map[string]bool{},
	}
	if err := r.connect(); err != nil {
		return Result{}, err
	}
	// A reset replaces r.nc, so the close reads it when Run returns, after the deletes below.
	defer func() { r.nc.Close() }()
	defer func() {
		if cleanupErr := r.deleteMade(ctx); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("%w: %w", errCleanup, cleanupErr))
		}
	}()
	return r.run(ctx)
}

// connect opens the rig's connection to the cluster and its JetStream context.
func (r *rig) connect() error {
	nc, err := nats.Connect(r.cfg.NATSURL, nats.Name("natsmem"))
	if err != nil {
		return fmt.Errorf("connect to the cluster: %w", err)
	}
	js, err := jetstream.New(nc, jetstream.WithDefaultTimeout(apiTimeout))
	if err != nil {
		nc.Close()
		return fmt.Errorf("open JetStream: %w", err)
	}
	r.nc, r.js = nc, js
	return nil
}

// validate names every setting of c the rig cannot run with.
func (c Config) validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if err := c.serverListGate(); err != nil {
		add("%v", err)
	}
	if c.MixtureFile != "" {
		return c.validateMixtureConfig(problems)
	}
	if len(c.BackupCmd) == 0 {
		add("no backup command: pass envoy-infra store backup and its arguments after --")
	}
	if c.ForcedSampleEvery <= 0 || c.QuiesceTimeout <= 0 || c.NullFor <= 0 {
		add("forced sampling, quiescence timeout and null window must be positive")
	}
	if c.EpsilonBytes < 0 || c.ResidualBytes < 0 || c.RaftToleranceBytes < 0 {
		add("quiescence tolerances must not be negative")
	}
	if c.NATSURL == "" {
		add("no NATS URL")
	}
	if len(c.Servers) == 0 {
		add("no server to read")
	}
	profiles := 0
	for i, server := range c.Servers {
		if server.MonitorURL == "" {
			add("server %d has no monitoring URL", i+1)
		}
		if server.ProfileURL != "" {
			profiles++
		}
	}
	if profiles != 0 && profiles != len(c.Servers) {
		add("%d of %d servers have a profiling URL: give every server one, or none", profiles, len(c.Servers))
	}
	if !storeName(c.Prefix) {
		add("the prefix %q is not a store name's letters, digits, - and _", c.Prefix)
	}
	if c.Replicas < 1 {
		add("%d replicas, fewer than 1", c.Replicas)
	}
	if c.PerID.Count < 1 || c.PerID.Scale < 1 || c.PerID.MessageBytes < 1 {
		add("a per-id count of %d, scale of %d or message size of %d is below 1", c.PerID.Count, c.PerID.Scale, c.PerID.MessageBytes)
	} else if digits := len(strconv.Itoa(c.PerID.Count * c.PerID.Scale)); c.PerID.IDBytes < digits {
		add("an id of %d bytes cannot number %d messages: give at least %d", c.PerID.IDBytes, c.PerID.Count*c.PerID.Scale, digits)
	}
	if c.PerID.Window <= 0 {
		add("the per-id window %s is not positive", c.PerID.Window)
	}
	if c.Raft.Streams < 1 || c.Raft.Rate <= 0 || c.Raft.For <= 0 {
		add("the Raft read's %d streams, rate of %g a second or %s of writes is not positive", c.Raft.Streams, c.Raft.Rate, c.Raft.For)
	}
	if len(c.Consumers) == 0 {
		add("no consumer count")
	}
	for _, count := range c.Consumers {
		if count < 1 {
			add("a consumer count of %d is below 1", count)
		}
	}
	if c.Buckets < 1 {
		add("%d buckets, fewer than 1", c.Buckets)
	}
	if len(c.SubjectIndex) == 0 {
		add("no subject-index fill")
	}
	named := map[string]bool{}
	for _, fill := range c.SubjectIndex {
		switch {
		case fill.Name == "":
			add("a subject-index fill has no name")
		case named[fill.Name]:
			add("two subject-index fills are named %s", fill.Name)
		}
		named[fill.Name] = true
		switch {
		case !fill.Shape.known():
			add("the subject-index fill %s has the unknown shape %q", fill.Name, fill.Shape)
		case fill.Length != 0 && fill.Length < fill.Shape.shortest():
			add("the subject-index fill %s: a subject of %s is at least %d bytes, not %d", fill.Name, fill.Shape, fill.Shape.shortest(), fill.Length)
		}
		if fill.Count < 1 {
			add("the subject-index fill %s has a count of %d, below 1", fill.Name, fill.Count)
		}
	}
	if c.SubjectPayloadBytes < 1 {
		add("a subject-index payload of %d bytes is below 1", c.SubjectPayloadBytes)
	}
	if c.Settle < 0 || c.SampleEvery <= 0 {
		add("a settle of %s or a sample interval of %s is negative or zero", c.Settle, c.SampleEvery)
	}
	if c.Concurrency < 1 || c.PublishWindow < 1 {
		add("a concurrency of %d or a publish window of %d is below 1", c.Concurrency, c.PublishWindow)
	}
	if len(problems) > 0 {
		return fmt.Errorf("the rig cannot run with %s", strings.Join(problems, "; "))
	}
	return nil
}

// storeName reports whether name is a non-empty run of letters, digits, - and _, which a stream's
// name and a bucket's both admit.
func storeName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// run identifies the servers and runs every step in turn.
func (r *rig) run(ctx context.Context) (Result, error) {
	version, err := r.identify(ctx)
	if err != nil {
		return Result{}, err
	}
	r.version = version
	res := Result{Mode: "holders", ServerVersion: version, MeasuredAt: time.Now().UTC(), Servers: r.names, Basis: basisVarzMem, Controls: r.controls()}
	if r.heap {
		res.Basis = basisHeap
	}
	res.RigRevision = rigRevision(r.cfg.RigRevision)
	res.Gates, err = r.gateServers(ctx)
	if err != nil {
		return res, err
	}
	if r.cfg.MixtureFile != "" {
		res.Mode = "mixture"
		err := r.mixture(ctx, &res)
		return res, err
	}
	for _, step := range []struct {
		name string
		run  func(context.Context, *Result) error
	}{
		{"idle", r.idle},
		{"backup-preflight", r.preflight},
		{"null-window", r.nullWindow},
		{"buckets", r.buckets},
		{"raft", r.raftUnderWrite},
		{"consumers", r.consumers},
		{"per-id", r.perID},
		{"subject-index", r.subjectIndex},
	} {
		if err := r.phase(step.name + "-start"); err != nil {
			return Result{}, err
		}
		if err := step.run(ctx, &res); err != nil {
			return Result{}, fmt.Errorf("%s: %w", step.name, err)
		}
		if err := r.phase(step.name + "-end"); err != nil {
			return Result{}, err
		}
	}
	return res, nil
}

// identify reads each server's name/version from /varz and refuses anything but the pinned version.
func (r *rig) identify(ctx context.Context) (string, error) {
	r.names = make([]string, len(r.cfg.Servers))
	var version string
	for i, server := range r.cfg.Servers {
		v, err := r.readVarz(ctx, server)
		if err != nil {
			return "", err
		}
		if v.Version != requiredServerVersion {
			return "", fmt.Errorf("server %q reports nats-server %q; require %s", v.Name, v.Version, requiredServerVersion)
		}
		version = v.Version
		r.names[i] = v.Name
	}
	return version, nil
}

// idle reads each server before the rig makes any store: its memory (Result.Idle) and its heap
// under the Raft frames, all the meta group's, the only group of a cluster with no stream
// (Raft.Meta).
func (r *rig) idle(ctx context.Context, res *Result) error {
	c, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	if c.streams > 0 {
		return fmt.Errorf("the cluster holds %d streams before the rig makes any: the idle memory and the meta group are read on an empty cluster", c.streams)
	}
	readings, err := r.quiesce(ctx, nil, nil)
	if err != nil {
		return err
	}
	r.idleRead = readings
	r.idleGroups = c.groups
	res.Idle = Idle{Servers: make([]ServerReading, len(readings)), GroupCount: c.groups}
	res.Raft.Meta = MetaGroup{GroupCount: c.groups, Frames: holderFrames[raftHolder], Servers: make([]ServerFrames, len(readings))}
	for i, reading := range readings {
		res.Idle.Servers[i] = ServerReading{Server: r.names[i], Reading: reading}
		res.Idle.VarzMem = max(res.Idle.VarzMem, reading.VarzMem)
		res.Idle.Heap = max(res.Idle.Heap, reading.Heap)
		res.Raft.Meta.Servers[i] = ServerFrames{Server: r.names[i], Bytes: reading.Raft}
		res.Raft.Meta.Bytes = max(res.Raft.Meta.Bytes, reading.Raft)
	}
	res.Raft.GroupCount = c.groups
	res.Raft.DurableGroups = durableGroups
	return nil
}

// buckets makes Config.Buckets idle buckets at once and reads what one costs (Result.Buckets) and
// what its Raft group costs (Raft.IdleBucket), then deletes them.
func (r *rig) buckets(ctx context.Context, res *Result) error {
	groupsBefore, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	before, err := r.quiesce(ctx, nil, nil)
	if err != nil {
		return err
	}
	streams := make([]string, r.cfg.Buckets)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(r.cfg.Concurrency)
	for i := range streams {
		bucket := fmt.Sprintf("%s_bucket_%d", r.cfg.Prefix, i+1)
		streams[i] = "KV_" + bucket
		r.track(streams[i])
		g.Go(func() error {
			if _, err := r.js.CreateKeyValue(gctx, jetstream.KeyValueConfig{Bucket: bucket, Replicas: r.cfg.Replicas, Storage: jetstream.FileStorage}); err != nil {
				return fmt.Errorf("create bucket %s: %w", bucket, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if err := r.settle(ctx); err != nil {
		return err
	}
	groupsAfter, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	r.groupBytes = make([]int64, len(before))
	for i := range before {
		r.groupBytes[i] = max(0, after[i].Raft-before[i].Raft) / int64(len(streams))
	}
	cost := r.cost(len(streams), before, after, raftHolder)
	if err := r.deleteAndQuiesce(ctx, streams, &cost); err != nil {
		return err
	}
	res.Buckets = Buckets{Replicas: r.cfg.Replicas, Cost: cost}
	res.Raft.IdleBucket = RaftGroups{GroupCountBefore: groupsBefore.groups, GroupCountAfter: groupsAfter.groups, Cost: cost}
	res.Raft.GroupCount = max(res.Raft.GroupCount, groupsAfter.groups)
	return nil
}

// raftUnderWrite makes Raft.Streams streams, writes each at Raft.Rate, and reads what one stream
// group costs while the writes run (Raft.StreamUnderWrite), then deletes them.
func (r *rig) raftUnderWrite(ctx context.Context, res *Result) error {
	groupsBefore, err := r.readCensus(ctx)
	if err != nil {
		return err
	}
	before, err := r.quiesce(ctx, nil, nil)
	if err != nil {
		return err
	}
	streams := make([]string, r.cfg.Raft.Streams)
	subjects := make([]string, r.cfg.Raft.Streams)
	for i := range streams {
		streams[i] = fmt.Sprintf("%s_RAFT_%d", r.cfg.Prefix, i+1)
		subjects[i] = fmt.Sprintf("%s.raft.%d", r.cfg.Prefix, i+1)
		if err := r.createStream(ctx, jetstream.StreamConfig{Name: streams[i], Subjects: []string{subjects[i]}}); err != nil {
			return err
		}
	}
	payloadSize := r.cfg.PerID.MessageBytes
	writing, stop := context.WithCancel(ctx)
	defer stop()
	writers, wctx := errgroup.WithContext(writing)
	for _, subject := range subjects {
		writers.Go(func() error { return r.pace(ctx, wctx, subject, payloadSize) })
	}
	var groupsAfter census
	var after []Reading
	readErr := func() error {
		if err := wait(wctx, r.cfg.Raft.For); err != nil {
			return err
		}
		var err error
		if groupsAfter, err = r.readCensus(wctx); err != nil {
			return err
		}
		after, err = r.read(wctx, true)
		return err
	}()
	stop()
	// Ending the writing window is no error; each writer still drains its issued publishes
	// under the run's context, so a refusal also fails a window that has already ended.
	if err := writers.Wait(); err != nil {
		return err
	}
	if readErr != nil {
		return readErr
	}
	res.Raft.StreamUnderWrite = RaftGroups{
		GroupCountBefore: groupsBefore.groups,
		GroupCountAfter:  groupsAfter.groups,
		RatePerSecond:    r.cfg.Raft.Rate,
		Cost:             r.cost(len(streams), before, after, raftHolder),
	}
	res.Raft.GroupCount = max(res.Raft.GroupCount, groupsAfter.groups)
	return r.deleteAndQuiesce(ctx, streams, &res.Raft.StreamUnderWrite.Cost)
}

// pace publishes payload on subject at Raft.Rate until writing ends, and drains already-issued
// publishes until ctx ends. The writing window's end is no error; a publish refusal is.
func (r *rig) pace(ctx, writing context.Context, subject string, payloadSize int) (err error) {
	p, err := r.newPublisher(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	tick := time.NewTicker(paceTick)
	defer tick.Stop()
	start := time.Now()
	sent := 0
	for {
		select {
		case <-writing.Done():
			return nil
		case now := <-tick.C:
			due := int(r.cfg.Raft.Rate*now.Sub(start).Seconds()) - sent
			for range due {
				if err := p.publish(writing, &nats.Msg{Subject: subject, Data: payloadBytes(payloadSize, sent)}); err != nil {
					if errors.Is(err, writing.Err()) {
						return nil
					}
					return err
				}
				sent++
			}
		}
	}
}

// consumers reads the cost of one durable consumer at each of Config.Consumers' counts.
func (r *rig) consumers(ctx context.Context, res *Result) error {
	for _, count := range r.cfg.Consumers {
		entry, err := r.consumerFill(ctx, count)
		if err != nil {
			return err
		}
		res.Consumers = append(res.Consumers, entry)
	}
	return nil
}

// consumerFill makes count durable consumers on a stream of their own, reads what one costs, and
// deletes the stream.
func (r *rig) consumerFill(ctx context.Context, count int) (Consumers, error) {
	stream := fmt.Sprintf("%s_CONSUMERS_%d", r.cfg.Prefix, count)
	subject := fmt.Sprintf("%s.consumers.%d", r.cfg.Prefix, count)
	if _, err := r.quiesce(ctx, nil, nil); err != nil {
		return Consumers{}, err
	}
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}}); err != nil {
		return Consumers{}, err
	}
	before, err := r.quiesce(ctx, []string{stream}, nil)
	if err != nil {
		return Consumers{}, err
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(r.cfg.Concurrency)
	for i := range count {
		durable := fmt.Sprintf("durable_%d", i+1)
		g.Go(func() error {
			config := jetstream.ConsumerConfig{Durable: durable, AckPolicy: jetstream.AckExplicitPolicy, Replicas: r.cfg.Replicas}
			if _, err := r.js.CreateOrUpdateConsumer(gctx, stream, config); err != nil {
				return fmt.Errorf("create consumer %s on %s: %w", durable, stream, err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return Consumers{}, err
	}
	if err := r.settle(ctx); err != nil {
		return Consumers{}, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return Consumers{}, err
	}
	entry := Consumers{Stream: stream, Replicas: r.cfg.Replicas, Cost: r.cost(count, before, after, raftHolder)}
	if err := r.deleteAndQuiesce(ctx, []string{stream}, &entry.Cost); err != nil {
		return Consumers{}, err
	}
	return entry, nil
}

// perID fills the duplicate map at PerID.Count and at Scale times as many, then reads the block
// cache's peak in a read of the larger stream and a backup's peak on its leader, and deletes it.
func (r *rig) perID(ctx context.Context, res *Result) error {
	sizes := []int{r.cfg.PerID.Count, r.cfg.PerID.Count * r.cfg.PerID.Scale}
	for i, count := range sizes {
		entry, err := r.perIDFill(ctx, i+1, count)
		if err != nil {
			return err
		}
		if i < len(sizes)-1 {
			if err := r.deleteAndQuiesce(ctx, []string{entry.Stream}, &entry.Cost); err != nil {
				return err
			}
		}
		res.PerID = append(res.PerID, entry)
	}
	scaled := res.PerID[len(res.PerID)-1].Stream
	var err error
	if res.BlockCache, err = r.wholeRead(ctx, scaled); err != nil {
		return fmt.Errorf("block cache: %w", err)
	}
	if err := r.makeBackupStores(ctx, scaled); err != nil {
		return err
	}
	if res.Backup, err = r.backup(ctx, scaled); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return r.deleteAndQuiesce(ctx, r.madeStreams(), &res.PerID[len(res.PerID)-1].Cost)
}

// perIDFill writes count messages, each with a Nats-Msg-Id of its own and all under one subject,
// to a stream whose age and duplicate window are PerID.Window, and reads what one id costs.
func (r *rig) perIDFill(ctx context.Context, n, count int) (PerID, error) {
	stream := fmt.Sprintf("%s_PER_ID_%d", r.cfg.Prefix, n)
	subject := fmt.Sprintf("%s.per-id.%d", r.cfg.Prefix, n)
	if _, err := r.quiesce(ctx, nil, nil); err != nil {
		return PerID{}, err
	}
	window := r.cfg.PerID.Window
	if n == 2 {
		declared, err := notificationConfig(r.cfg)
		if err != nil {
			return PerID{}, err
		}
		stream, subject = declared.Name, notificationAgentPrefix+"natsmem"
		if err := r.createDeclared(ctx, declared); err != nil {
			return PerID{}, err
		}
	} else if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, MaxAge: window, Duplicates: window}); err != nil {
		return PerID{}, err
	}
	before, err := r.quiesce(ctx, []string{stream}, nil)
	if err != nil {
		return PerID{}, err
	}
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return PerID{}, err
	}
	gate, err := r.gateStream(info)
	if err != nil {
		return PerID{}, err
	}
	err = r.publishAll(ctx, count, func(i int) (*nats.Msg, []jetstream.PublishOpt) {
		return &nats.Msg{Subject: subject, Data: payloadBytes(r.cfg.PerID.MessageBytes, i)}, []jetstream.PublishOpt{jetstream.WithMsgID(messageID(i, r.cfg.PerID.IDBytes))}
	})
	if err != nil {
		return PerID{}, fmt.Errorf("fill %s: %w", stream, err)
	}
	if err := r.expectStored(ctx, stream, count, 1); err != nil {
		return PerID{}, err
	}
	if err := r.settle(ctx); err != nil {
		return PerID{}, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return PerID{}, err
	}
	return PerID{
		Stream:       stream,
		Subject:      subject,
		MessageBytes: r.cfg.PerID.MessageBytes,
		IDBytes:      r.cfg.PerID.IDBytes,
		Window:       window.String(),
		StreamGate:   gate,
		Cost:         r.cost(count, before, after, duplicateMapHolder),
	}, nil
}

// wholeRead reads every message of stream through an ordered consumer, as the read of a whole
// stream that once cost a hub's leader 3,535 MiB did (INFRA-5508), and reads each server's peak
// during it.
func (r *rig) wholeRead(ctx context.Context, stream string) (Peak, error) {
	return r.peakDuring(ctx, stream, "block-cache", func(info *jetstream.StreamInfo) (err error) {
		consumer, err := r.js.OrderedConsumer(ctx, stream, jetstream.OrderedConsumerConfig{})
		if err != nil {
			return fmt.Errorf("read %s: %w", stream, err)
		}
		messages, err := consumer.Messages()
		if err != nil {
			return fmt.Errorf("read %s: %w", stream, err)
		}
		defer func() {
			messages.Stop()
			if current := consumer.CachedInfo(); current != nil {
				deleteErr := r.js.DeleteConsumer(ctx, stream, current.Name)
				if !errors.Is(deleteErr, jetstream.ErrConsumerNotFound) {
					err = errors.Join(err, deleteErr)
				}
			}
		}()
		for read := uint64(0); read < info.State.Msgs; read++ {
			if _, err := messages.Next(jetstream.NextContext(ctx)); err != nil {
				return fmt.Errorf("read %s: message %d of %d: %w", stream, read+1, info.State.Msgs, err)
			}
		}
		return nil
	})
}

// subjectIndex reads the cost of one subject-index entry at each of Config.SubjectIndex's fills.
func (r *rig) subjectIndex(ctx context.Context, res *Result) error {
	for i, fill := range r.cfg.SubjectIndex {
		entry, err := r.subjectFill(ctx, i+1, fill)
		if err != nil {
			return fmt.Errorf("%s: %w", fill.Name, err)
		}
		res.SubjectIndex = append(res.SubjectIndex, entry)
	}
	return nil
}

// subjectFill writes fill.Count messages each under a subject of its own to one stream, then as
// many under one subject to another, and reads the cost of one entry as the difference of the two
// rises ÷ the count, on the server where it is largest.
func (r *rig) subjectFill(ctx context.Context, n int, fill SubjectIndexConfig) (SubjectIndex, error) {
	distinct, total, err := r.subjectStream(ctx, fmt.Sprintf("%s_SUBJECTS_%d_DISTINCT", r.cfg.Prefix, n), fill, true)
	if err != nil {
		return SubjectIndex{}, err
	}
	one, _, err := r.subjectStream(ctx, fmt.Sprintf("%s_SUBJECTS_%d_ONE", r.cfg.Prefix, n), fill, false)
	if err != nil {
		return SubjectIndex{}, err
	}
	entry := SubjectIndex{
		Name:              fill.Name,
		Shape:             string(fill.Shape),
		Example:           fill.Shape.subject(0, fill.Length),
		Count:             fill.Count,
		MeanSubjectLength: float64(total) / float64(fill.Count),
		LengthFrom:        fill.LengthFrom,
		PayloadBytes:      r.cfg.SubjectPayloadBytes,
		Distinct:          distinct,
		One:               one,
	}
	for i := range distinct.Servers {
		d, o := distinct.Servers[i], one.Servers[i]
		entry.DeltaBytes = largest(i, entry.DeltaBytes, r.rise(d.Before, d.After)-r.rise(o.Before, o.After))
		frames := d.After.SubjectTree - d.Before.SubjectTree - (o.After.SubjectTree - o.Before.SubjectTree)
		entry.FrameDeltaBytes = largest(i, entry.FrameDeltaBytes, frames)
	}
	entry.BytesPerEntry = perUnit(entry.DeltaBytes, fill.Count)
	entry.FrameBytesPerEntry = perUnit(entry.FrameDeltaBytes, fill.Count)
	return entry, nil
}

// subjectStream writes fill.Count messages with deterministic payloads to a limits stream, each under
// a subject of fill's shape of its own where distinct, else all under its first, with no
// Nats-Msg-Id, so the duplicate map holds none (nats-server gives a stream that sets no window a
// 2-minute one, so the rig leaves out the ids rather than the window). It returns the fill's cost
// and its subjects' total length, and deletes the stream.
func (r *rig) subjectStream(ctx context.Context, stream string, fill SubjectIndexConfig, distinct bool) (Cost, int64, error) {
	first := fill.Shape.subject(0, fill.Length)
	subjects, held := []string{first}, 1
	if distinct {
		subjects, held = []string{fill.Shape.filter()}, fill.Count
	}
	if _, err := r.quiesce(ctx, nil, nil); err != nil {
		return Cost{}, 0, err
	}
	if err := r.createStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: subjects, Retention: jetstream.LimitsPolicy}); err != nil {
		return Cost{}, 0, err
	}
	before, err := r.quiesce(ctx, []string{stream}, nil)
	if err != nil {
		return Cost{}, 0, err
	}
	var total int64
	err = r.publishAll(ctx, fill.Count, func(i int) (*nats.Msg, []jetstream.PublishOpt) {
		subject := first
		if distinct {
			subject = fill.Shape.subject(i, fill.Length)
		}
		total += int64(len(subject))
		return &nats.Msg{Subject: subject, Data: payloadBytes(r.cfg.SubjectPayloadBytes, i)}, nil
	})
	if err != nil {
		return Cost{}, 0, fmt.Errorf("fill %s: %w", stream, err)
	}
	if err := r.expectStored(ctx, stream, fill.Count, held); err != nil {
		return Cost{}, 0, err
	}
	if err := r.settle(ctx); err != nil {
		return Cost{}, 0, err
	}
	after, err := r.read(ctx, true)
	if err != nil {
		return Cost{}, 0, err
	}
	cost := r.cost(fill.Count, before, after, subjectTreeHolder)
	if err := r.deleteAndQuiesce(ctx, []string{stream}, &cost); err != nil {
		return Cost{}, 0, err
	}
	return cost, total, nil
}

// publishAll publishes count messages, the i'th of them msg(i), and waits for every
// acknowledgement.
func (r *rig) publishAll(ctx context.Context, count int, msg func(i int) (*nats.Msg, []jetstream.PublishOpt)) (err error) {
	p, err := r.newPublisher(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	for i := range count {
		m, opts := msg(i)
		if err := p.publish(ctx, m, opts...); err != nil {
			return err
		}
	}
	return nil
}

// createStream makes a file-backed stream of Replicas copies, tracked for deletion.
func (r *rig) createStream(ctx context.Context, config jetstream.StreamConfig) error {
	config.Replicas = r.cfg.Replicas
	config.Storage = jetstream.FileStorage
	r.track(config.Name)
	if _, err := r.js.CreateStream(ctx, config); err != nil {
		return fmt.Errorf("create stream %s: %w", config.Name, err)
	}
	return nil
}

// streamInfo reads stream's information.
func (r *rig) streamInfo(ctx context.Context, stream string) (*jetstream.StreamInfo, error) {
	s, err := r.js.Stream(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return s.CachedInfo(), nil
}

// expectStored refuses a stream that does not hold msgs messages under subjects subjects.
func (r *rig) expectStored(ctx context.Context, stream string, msgs, subjects int) error {
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return err
	}
	if info.State.Msgs != uint64(msgs) || info.State.NumSubjects != uint64(subjects) {
		return fmt.Errorf("stream %s holds %d messages under %d subjects, not %d under %d", stream, info.State.Msgs, info.State.NumSubjects, msgs, subjects)
	}
	return nil
}

// track records stream as made by the rig.
func (r *rig) track(stream string) {
	r.mu.Lock()
	r.made[stream] = true
	r.mu.Unlock()
}

// deleteStreams deletes each of streams, Concurrency at once, and returns every delete that
// failed. A stream that is already gone is no failure.
func (r *rig) deleteStreams(ctx context.Context, streams []string) error {
	var mu sync.Mutex
	var failed []error
	var g errgroup.Group
	g.SetLimit(r.cfg.Concurrency)
	for _, stream := range streams {
		g.Go(func() error {
			if err := r.js.DeleteStream(ctx, stream); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
				mu.Lock()
				failed = append(failed, fmt.Errorf("delete stream %s: %w", stream, err))
				mu.Unlock()
				return nil
			}
			r.mu.Lock()
			delete(r.made, stream)
			r.mu.Unlock()
			return nil
		})
	}
	_ = g.Wait() // Every call returns nil: failed holds the failures.
	return errors.Join(failed...)
}

// deleteMade deletes every stream the rig made and has not deleted, within cleanupTimeout of
// ctx's end or of now.
func (r *rig) deleteMade(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	r.mu.Lock()
	streams := slices.Sorted(maps.Keys(r.made))
	r.mu.Unlock()
	return r.deleteStreams(ctx, streams)
}

// settle waits Config.Settle, or until ctx ends.
func (r *rig) settle(ctx context.Context) error {
	return wait(ctx, r.cfg.Settle)
}

// wait waits d, or until ctx ends.
func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// cost is what a step that added count units cost on the server where it cost most, read from
// each server's readings before and after it, with the part under h's frames.
func (r *rig) cost(count int, before, after []Reading, h holder) Cost {
	c := Cost{Count: count, Frames: holderFrames[h], Servers: make([]ServerDelta, len(before))}
	c.Baseline.Before = r.residual(before)
	for i := range before {
		c.Servers[i] = ServerDelta{Server: r.names[i], Before: before[i], After: after[i]}
		c.Bytes = largest(i, c.Bytes, r.rise(before[i], after[i]))
		c.FrameBytes = largest(i, c.FrameBytes, after[i].frames(h)-before[i].frames(h))
	}
	c.BytesPerUnit = perUnit(c.Bytes, count)
	c.FrameBytesPerUnit = perUnit(c.FrameBytes, count)
	return c
}

// rise is a server's rise from before to after: of its live heap in a run that reads heap
// profiles, else of its /varz mem.
func (r *rig) rise(before, after Reading) int64 {
	if r.heap {
		return after.Heap - before.Heap
	}
	return after.VarzMem - before.VarzMem
}

// largest is v for the first server (i 0), else the larger of current and v.
func largest(i int, current, v int64) int64 {
	if i == 0 {
		return v
	}
	return max(current, v)
}

// perUnit is bytes ÷ count, 0 for no unit.
func perUnit(bytes int64, count int) float64 {
	if count == 0 {
		return 0
	}
	return float64(bytes) / float64(count)
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
