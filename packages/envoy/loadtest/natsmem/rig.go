package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"
)

type Config struct {
	NATSURL             string
	Servers             []ServerConfig
	ServerBinary        string
	ServerDir           string
	Steps               []string
	Prefix              string
	Replicas            int
	PerID               PerIDConfig
	Raft                RaftConfig
	Consumers           []int
	Buckets             int
	SubjectIndex        []SubjectIndexConfig
	SubjectPayloadBytes int
	Settle              time.Duration
	SampleEvery         time.Duration
	Concurrency         int
	PublishWindow       int
}

type ServerConfig struct {
	MonitorURL string
	ProfileURL string
}

type PerIDConfig struct {
	Count        int
	Scale        int
	MessageBytes int
	IDBytes      int
	Window       time.Duration
}

type RaftConfig struct {
	Streams int
	Rate    float64
	For     time.Duration
}

type SubjectIndexConfig struct {
	Name       string
	Shape      SubjectShape
	Count      int
	Length     int
	LengthFrom string
}

const (
	apiTimeout     = time.Minute
	ackWait        = time.Minute
	cleanupTimeout = 2 * time.Minute
	paceTick       = 10 * time.Millisecond
	releaseWithin  = 10 * time.Minute
	releasePoll    = 5 * time.Second
	releaseSlack   = int64(1 << 20)
)

const (
	stepIdle         = "idle"
	stepBuckets      = "buckets"
	stepRaft         = "raft"
	stepConsumers    = "consumers"
	stepPerID        = "per-id"
	stepBlockCache   = "block-cache"
	stepBackup       = "backup"
	stepSubjectIndex = "subject-index"
)

var steps = []string{stepBuckets, stepRaft, stepConsumers, stepPerID, stepBlockCache, stepBackup, stepSubjectIndex}

var errCleanup = errors.New("delete the rig's stores")

type rig struct {
	cfg    Config
	names  []string
	heap   bool
	client *http.Client
	nc     *nats.Conn
	js     jetstream.JetStream

	mu   sync.Mutex
	made map[string]bool
}

func Run(ctx context.Context, cfg Config) (result Result, err error) {
	if err := cfg.validate(); err != nil {
		return Result{}, err
	}
	if cfg.ServerBinary != "" {
		cluster, startErr := startCluster(ctx, cfg.ServerBinary, cfg.ServerDir, os.Stderr)
		if startErr != nil {
			return Result{}, startErr
		}
		defer func() { err = errors.Join(err, cluster.stop()) }()
		cfg.NATSURL, cfg.Servers = strings.Join(cluster.urls, ","), cluster.servers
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

func (c Config) validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	switch {
	case c.ServerBinary == "":
		if c.NATSURL == "" {
			add("no NATS URL")
		}
		if len(c.Servers) == 0 {
			add("no server to read")
		}
	case c.NATSURL != "" || len(c.Servers) > 0:
		add("a server binary to start the cluster from beside a NATS URL or a server to read: the rig reads only the cluster it starts")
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
	if len(c.Steps) == 0 {
		add("no step")
	}
	for _, step := range c.Steps {
		if !slices.Contains(steps, step) {
			add("the unknown step %q, not one of %s", step, strings.Join(steps, ", "))
		}
	}
	if (c.runs(stepBlockCache) || c.runs(stepBackup)) && !c.runs(stepPerID) {
		add("the block cache's and the backup's peaks are read on the larger per-id stream, so they need the %s step", stepPerID)
	}
	if c.runs(stepPerID) {
		if c.PerID.Count < 1 || c.PerID.Scale < 1 || c.PerID.MessageBytes < 1 {
			add("a per-id count of %d, scale of %d or message size of %d is below 1", c.PerID.Count, c.PerID.Scale, c.PerID.MessageBytes)
		} else if digits := len(strconv.Itoa(c.PerID.Count * c.PerID.Scale)); c.PerID.IDBytes < digits {
			add("an id of %d bytes cannot number %d messages: give at least %d", c.PerID.IDBytes, c.PerID.Count*c.PerID.Scale, digits)
		}
		if c.PerID.Window <= 0 {
			add("the per-id window %s is not positive", c.PerID.Window)
		}
	}
	if c.runs(stepRaft) && (c.Raft.Streams < 1 || c.Raft.Rate <= 0 || c.Raft.For <= 0) {
		add("the Raft read's %d streams, rate of %g a second or %s of writes is not positive", c.Raft.Streams, c.Raft.Rate, c.Raft.For)
	}
	if c.runs(stepConsumers) && len(c.Consumers) == 0 {
		add("no consumer count")
	}
	for _, count := range c.Consumers {
		if count < 1 {
			add("a consumer count of %d is below 1", count)
		}
	}
	if c.runs(stepBuckets) && c.Buckets < 1 {
		add("%d buckets, fewer than 1", c.Buckets)
	}
	if c.runs(stepSubjectIndex) && len(c.SubjectIndex) == 0 {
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

func (c Config) runs(step string) bool {
	return slices.Contains(c.Steps, step)
}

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
		{stepIdle, r.idle},
		{stepBuckets, r.buckets},
		{stepRaft, r.raftUnderWrite},
		{stepConsumers, r.consumers},
		{stepPerID, r.perID},
		{stepSubjectIndex, r.subjectIndex},
	} {
		if step.name != stepIdle && !r.cfg.runs(step.name) {
			continue
		}
		started := time.Now()
		log.Printf("natsmem: %s", step.name)
		if err := step.run(ctx, &res); err != nil {
			return res, fmt.Errorf("%s: %w", step.name, err)
		}
		log.Printf("natsmem: %s took %s", step.name, time.Since(started).Round(time.Second))
	}
	return res, nil
}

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

func (r *rig) perID(ctx context.Context, res *Result) error {
	sizes := []int{r.cfg.PerID.Count, r.cfg.PerID.Count * r.cfg.PerID.Scale}
	for i, count := range sizes {
		entry, err := r.perIDFill(ctx, i+1, count)
		if err != nil {
			return err
		}
		res.PerID = append(res.PerID, entry)
		if i < len(sizes)-1 {
			if err := r.deleteReleased(ctx, entry.Stream, entry.Cost, duplicateMapHolder); err != nil {
				return err
			}
		}
	}
	scaled := res.PerID[len(res.PerID)-1].Stream
	var err error
	if r.cfg.runs(stepBlockCache) {
		if res.BlockCache, err = r.wholeRead(ctx, scaled); err != nil {
			return fmt.Errorf("block cache: %w", err)
		}
	}
	if r.cfg.runs(stepBackup) {
		if res.Backup, err = r.backup(ctx, scaled); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	}
	return r.deleteReleased(ctx, scaled, res.PerID[len(res.PerID)-1].Cost, duplicateMapHolder)
}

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
	started := time.Now()
	err = r.publishAll(ctx, count, func(i int) (*nats.Msg, []jetstream.PublishOpt) {
		return &nats.Msg{Subject: subject, Data: payload}, []jetstream.PublishOpt{jetstream.WithMsgID(messageID(i, r.cfg.PerID.IDBytes))}
	})
	if err != nil {
		return PerID{}, fmt.Errorf("fill %s: %w", stream, err)
	}
	log.Printf("natsmem: %s took %d messages in %s", stream, count, time.Since(started).Round(time.Second))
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

func (r *rig) backup(ctx context.Context, stream string) (Peak, error) {
	return r.peakDuring(ctx, stream, func(*jetstream.StreamInfo) error {
		_, err := snapshot(ctx, r.nc, stream)
		return err
	})
}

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
	started := time.Now()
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
	log.Printf("natsmem: %s took %d messages in %s", stream, fill.Count, time.Since(started).Round(time.Second))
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
	if err := r.deleteReleased(ctx, stream, cost, subjectTreeHolder); err != nil {
		return Cost{}, 0, err
	}
	return cost, total, nil
}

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

func (r *rig) createStream(ctx context.Context, config jetstream.StreamConfig) error {
	config.Replicas = r.cfg.Replicas
	config.Storage = jetstream.FileStorage
	r.track(config.Name)
	if _, err := r.js.CreateStream(ctx, config); err != nil {
		return fmt.Errorf("create stream %s: %w", config.Name, err)
	}
	return nil
}

func (r *rig) streamInfo(ctx context.Context, stream string) (*jetstream.StreamInfo, error) {
	s, err := r.js.Stream(ctx, stream)
	if err != nil {
		return nil, fmt.Errorf("read stream %s: %w", stream, err)
	}
	return s.CachedInfo(), nil
}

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

func (r *rig) track(stream string) {
	r.mu.Lock()
	r.made[stream] = true
	r.mu.Unlock()
}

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
	_ = g.Wait()
	return errors.Join(failed...)
}

func (r *rig) deleteReleased(ctx context.Context, stream string, filled Cost, h holder) error {
	if err := r.deleteStreams(ctx, []string{stream}); err != nil {
		return err
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, releaseWithin)
	defer cancel()
	for {
		readings, err := r.read(ctx, true)
		if err != nil {
			return fmt.Errorf("read the servers after deleting %s: %w", stream, err)
		}
		held := ""
		for i, reading := range readings {
			before, after := filled.Servers[i].Before.frames(h), filled.Servers[i].After.frames(h)
			if reading.frames(h) > before+max(releaseSlack, (after-before)/100) {
				held = fmt.Sprintf("%s still holds %d bytes under %s, against %d before the fill", r.names[i], reading.frames(h), holderFrames[h], before)
				break
			}
		}
		if held == "" {
			log.Printf("natsmem: %s deleted, its memory released in %s", stream, time.Since(started).Round(time.Second))
			return nil
		}
		if err := wait(ctx, releasePoll); err != nil {
			return fmt.Errorf("delete %s: %s: %w", stream, held, err)
		}
	}
}

func (r *rig) deleteMade(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	r.mu.Lock()
	streams := slices.Sorted(maps.Keys(r.made))
	r.mu.Unlock()
	return r.deleteStreams(ctx, streams)
}

func (r *rig) settle(ctx context.Context) error {
	return wait(ctx, r.cfg.Settle)
}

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

func (r *rig) rise(before, after Reading) int64 {
	if r.heap {
		return after.Heap - before.Heap
	}
	return after.VarzMem - before.VarzMem
}

func largest(i int, current, v int64) int64 {
	if i == 0 {
		return v
	}
	return max(current, v)
}

func perUnit(bytes int64, count int) float64 {
	if count == 0 {
		return 0
	}
	return float64(bytes) / float64(count)
}
