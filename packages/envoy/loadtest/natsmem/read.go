<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/pprof/profile"
)

const (
	// readTimeout bounds each read of a server's endpoint: a heap profile with a collection
	// before it, of a server holding the scaled fill, takes seconds.
	readTimeout = 2 * time.Minute
	// maxReadBytes bounds what one read of an endpoint takes.
	maxReadBytes = 256 << 20
)

// holder names a holder whose heap the rig reads under its frames in a heap profile.
type holder int

const (
	noHolder holder = iota
	raftHolder
	duplicateMapHolder
	subjectTreeHolder
	msgBlockHolder
	holderCount
)

// holderFrames is the function-name prefix of each holder's frames in nats-server 2.15.3: a heap
// sample is a holder's when any frame of its stack starts with it. The Raft groups are
// (*raft)'s, the duplicate map storeMsgId's and storeMsgIdLocked's (stream.go, ddmap and ddarr),
// the subject index the subject trees' (the stree package: the stream's psim and each block's
// fss), and the block cache the message blocks'.
var holderFrames = [holderCount]string{
	raftHolder:         "github.com/nats-io/nats-server/v2/server.(*raft)",
	duplicateMapHolder: "github.com/nats-io/nats-server/v2/server.(*stream).storeMsgId",
	subjectTreeHolder:  "github.com/nats-io/nats-server/v2/server/stree.",
	msgBlockHolder:     "github.com/nats-io/nats-server/v2/server.(*msgBlock)",
}

// frames is the reading's heap under h's frames, 0 for noHolder.
func (r Reading) frames(h holder) int64 {
	switch h {
	case raftHolder:
		return r.Raft
	case duplicateMapHolder:
		return r.DuplicateMap
	case subjectTreeHolder:
		return r.SubjectTree
	case msgBlockHolder:
		return r.MsgBlock
	}
	return 0
}

// add counts bytes under h's frames.
func (r *Reading) add(h holder, bytes int64) {
	switch h {
	case raftHolder:
		r.Raft += bytes
	case duplicateMapHolder:
		r.DuplicateMap += bytes
	case subjectTreeHolder:
		r.SubjectTree += bytes
	case msgBlockHolder:
		r.MsgBlock += bytes
	}
}

// highest is each field's larger of r and o.
func (r Reading) highest(o Reading) Reading {
	return Reading{
		VarzMem:      max(r.VarzMem, o.VarzMem),
		Heap:         max(r.Heap, o.Heap),
		Raft:         max(r.Raft, o.Raft),
		DuplicateMap: max(r.DuplicateMap, o.DuplicateMap),
		SubjectTree:  max(r.SubjectTree, o.SubjectTree),
		MsgBlock:     max(r.MsgBlock, o.MsgBlock),
	}
}

// varz is the part of a server's /varz the rig reads.
type varz struct {
	Name    string `json:"server_name"`
	Version string `json:"version"`
	Mem     int64  `json:"mem"`
}

// readVarz reads server's /varz.
func (r *rig) readVarz(ctx context.Context, server ServerConfig) (varz, error) {
	address := strings.TrimRight(server.MonitorURL, "/") + "/varz"
	body, err := r.get(ctx, address)
	if err != nil {
		return varz{}, err
	}
	var v varz
	if err := json.Unmarshal(body, &v); err != nil {
		return varz{}, fmt.Errorf("read %s: %w", address, err)
	}
	return v, nil
}

// read reads every server's memory, in the order of Config.Servers: its /varz mem and, in a run
// that reads heap profiles, its live heap and the heap under each holder's frames. gc has each
// server collect before it writes its profile, so the profile holds only what is live; a sample
// during a step leaves it false, so the read disturbs the step less, and its heap is as of the
// server's last collection.
func (r *rig) read(ctx context.Context, gc bool) ([]Reading, error) {
	readings := make([]Reading, len(r.cfg.Servers))
	for i, server := range r.cfg.Servers {
		v, err := r.readVarz(ctx, server)
		if err != nil {
			return nil, err
		}
		readings[i].VarzMem = v.Mem
		if r.heap {
			if err := r.readHeap(ctx, server.ProfileURL, gc, &readings[i]); err != nil {
				return nil, err
			}
		}
	}
	return readings, nil
}

// readHeap reads the heap profile at base's /debug/pprof/heap into reading: the sum of its
// inuse_space samples, which the runtime has already scaled from its sampled records to estimates
// of the whole heap, and the part of that sum under each holder's frames.
func (r *rig) readHeap(ctx context.Context, base string, gc bool, reading *Reading) error {
	address := strings.TrimRight(base, "/") + "/debug/pprof/heap"
	if gc {
		address += "?gc=1"
	}
	body, err := r.get(ctx, address)
	if err != nil {
		return err
	}
	p, err := profile.ParseData(body)
	if err != nil {
		return fmt.Errorf("read %s: %w", address, err)
	}
	index := -1
	for i, sampleType := range p.SampleType {
		if sampleType.Type == "inuse_space" {
			index = i
		}
	}
	if index < 0 {
		return fmt.Errorf("read %s: the profile has no inuse_space samples", address)
	}
	for _, sample := range p.Sample {
		bytes := sample.Value[index]
		reading.Heap += bytes
		var held [holderCount]bool
		for _, location := range sample.Location {
			for _, line := range location.Line {
				if line.Function == nil {
					continue
				}
				for h := noHolder + 1; h < holderCount; h++ {
					if strings.HasPrefix(line.Function.Name, holderFrames[h]) {
						held[h] = true
					}
				}
			}
		}
		for h := noHolder + 1; h < holderCount; h++ {
			if held[h] {
				reading.add(h, bytes)
			}
		}
	}
	return nil
}

// census is what the servers' /jsz lists.
type census struct {
	// streams is the most streams one server holds.
	streams int
	// groups is the cluster's Raft groups: the meta group where the cluster runs one, and each
	// stream's and consumer's group that any server lists, each once.
	groups int
}

// jsz is the part of a server's /jsz?accounts=true&streams=true&consumers=true&raft=true the rig
// reads.
type jsz struct {
	Streams  int       `json:"streams"`
	Meta     *struct{} `json:"meta_cluster"`
	Accounts []struct {
		Streams []struct {
			RaftGroup          string `json:"stream_raft_group"`
			ConsumerRaftGroups []struct {
				RaftGroup string `json:"raft_group"`
			} `json:"consumer_raft_groups"`
		} `json:"stream_detail"`
	} `json:"account_details"`
}

// readCensus reads every server's /jsz with its Raft groups. A group is counted by its name across
// the servers: once however many servers list it, and as long as any server lists it, so a group
// that its followers have not made yet counts once its leader has.
func (r *rig) readCensus(ctx context.Context) (census, error) {
	var c census
	groups := map[string]bool{}
	meta := false
	for _, server := range r.cfg.Servers {
		address := strings.TrimRight(server.MonitorURL, "/") + "/jsz?accounts=true&streams=true&consumers=true&raft=true"
		body, err := r.get(ctx, address)
		if err != nil {
			return census{}, err
		}
		var listed jsz
		if err := json.Unmarshal(body, &listed); err != nil {
			return census{}, fmt.Errorf("read %s: %w", address, err)
		}
		c.streams = max(c.streams, listed.Streams)
		meta = meta || listed.Meta != nil
		for _, account := range listed.Accounts {
			for _, stream := range account.Streams {
				if stream.RaftGroup != "" {
					groups[stream.RaftGroup] = true
				}
				for _, consumer := range stream.ConsumerRaftGroups {
					if consumer.RaftGroup != "" {
						groups[consumer.RaftGroup] = true
					}
				}
			}
		}
	}
	c.groups = len(groups)
	if meta {
		c.groups++
	}
	return c, nil
}

// get reads address, refusing an answer other than 200 and one past maxReadBytes.
func (r *rig) get(ctx context.Context, address string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", address, response.Status)
	}
	if len(body) > maxReadBytes {
		return nil, fmt.Errorf("GET %s: the answer passes %d bytes", address, maxReadBytes)
	}
	return body, nil
}

// sampler reads every server again and again while a step runs, and keeps each server's highest
// reading.
type sampler struct {
	stop chan struct{}
	done chan struct{}
	// peaks, samples and err are the sampling goroutine's until done is closed.
	peaks   []Reading
	samples int
	err     error
}

// startSampler reads every server at once and then every SampleEvery, until end.
func (r *rig) startSampler(ctx context.Context) *sampler {
	s := &sampler{stop: make(chan struct{}), done: make(chan struct{}), peaks: make([]Reading, len(r.cfg.Servers))}
	go func() {
		defer close(s.done)
		tick := time.NewTicker(r.cfg.SampleEvery)
		defer tick.Stop()
		s.take(ctx, r)
		for s.err == nil {
			select {
			case <-ctx.Done():
				s.err = ctx.Err()
			case <-s.stop:
				s.take(ctx, r)
				return
			case <-tick.C:
				s.take(ctx, r)
			}
		}
	}()
	return s
}

// take reads every server once and raises each server's peak to it.
func (s *sampler) take(ctx context.Context, r *rig) {
	readings, err := r.read(ctx, false)
	if err != nil {
		s.err = err
		return
	}
	s.samples++
	for i, reading := range readings {
		s.peaks[i] = s.peaks[i].highest(reading)
	}
}

// end reads every server a last time, stops the sampling, and returns each server's highest
// reading, how many times every server was read, and the first read that failed.
func (s *sampler) end() ([]Reading, int, error) {
	close(s.stop)
	<-s.done
	return s.peaks, s.samples, s.err
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/pprof/profile"
)

const (
	// readTimeout bounds each read of a server's endpoint: a heap profile with a collection
	// before it, of a server holding the scaled fill, takes seconds.
	readTimeout = 2 * time.Minute
	// maxReadBytes bounds what one read of an endpoint takes.
	maxReadBytes = 256 << 20
)

// holder names a holder whose heap the rig reads under its frames in a heap profile.
type holder int

const (
	noHolder holder = iota
	raftHolder
	duplicateMapHolder
	subjectTreeHolder
	msgBlockHolder
	holderCount
)

// holderFrames is the function-name prefix of each holder's frames in nats-server 2.15.3: a heap
// sample is a holder's when any frame of its stack starts with it. The Raft groups are
// (*raft)'s, the duplicate map storeMsgId's and storeMsgIdLocked's (stream.go, ddmap and ddarr),
// the subject index the subject trees' (the stree package: the stream's psim and each block's
// fss), and the block cache the message blocks'.
var holderFrames = [holderCount]string{
	raftHolder:         "github.com/nats-io/nats-server/v2/server.(*raft)",
	duplicateMapHolder: "github.com/nats-io/nats-server/v2/server.(*stream).storeMsgId",
	subjectTreeHolder:  "github.com/nats-io/nats-server/v2/server/stree.",
	msgBlockHolder:     "github.com/nats-io/nats-server/v2/server.(*msgBlock)",
}

// frames is the reading's heap under h's frames, 0 for noHolder.
func (r Reading) frames(h holder) int64 {
	switch h {
	case raftHolder:
		return r.Raft
	case duplicateMapHolder:
		return r.DuplicateMap
	case subjectTreeHolder:
		return r.SubjectTree
	case msgBlockHolder:
		return r.MsgBlock
	}
	return 0
}

// add counts bytes under h's frames.
func (r *Reading) add(h holder, bytes int64) {
	switch h {
	case raftHolder:
		r.Raft += bytes
	case duplicateMapHolder:
		r.DuplicateMap += bytes
	case subjectTreeHolder:
		r.SubjectTree += bytes
	case msgBlockHolder:
		r.MsgBlock += bytes
	}
}

// highest is each field's larger of r and o.
func (r Reading) highest(o Reading) Reading {
	return Reading{
		VarzMem:      max(r.VarzMem, o.VarzMem),
		Heap:         max(r.Heap, o.Heap),
		Raft:         max(r.Raft, o.Raft),
		DuplicateMap: max(r.DuplicateMap, o.DuplicateMap),
		SubjectTree:  max(r.SubjectTree, o.SubjectTree),
		MsgBlock:     max(r.MsgBlock, o.MsgBlock),
		NumGC:        max(r.NumGC, o.NumGC),
		TotalAlloc:   max(r.TotalAlloc, o.TotalAlloc),
		HeapAlloc:    max(r.HeapAlloc, o.HeapAlloc),
		NextGC:       max(r.NextGC, o.NextGC),
	}
}

// varz is the part of a server's /varz the rig reads.
type varz struct {
	ID      string `json:"server_id"`
	Name    string `json:"server_name"`
	Version string `json:"version"`
	Mem     int64  `json:"mem"`
}

// readVarz reads server's /varz.
func (r *rig) readVarz(ctx context.Context, server ServerConfig) (varz, error) {
	address := strings.TrimRight(server.MonitorURL, "/") + "/varz"
	body, err := r.get(ctx, address)
	if err != nil {
		return varz{}, err
	}
	var v varz
	if err := json.Unmarshal(body, &v); err != nil {
		return varz{}, fmt.Errorf("read %s: %w", address, err)
	}
	return v, nil
}

// read reads every server's memory, in the order of Config.Servers: its /varz mem and, in a run
// that reads heap profiles, its live heap and the heap under each holder's frames. gc has each
// server collect before it writes its profile, so the profile holds only what is live; a sample
// during a step leaves it false, so the read disturbs the step less, and its heap is as of the
// server's last collection.
func (r *rig) read(ctx context.Context, gc bool) ([]Reading, error) {
	readings := make([]Reading, len(r.cfg.Servers))
	for i, server := range r.cfg.Servers {
		v, err := r.readVarz(ctx, server)
		if err != nil {
			return nil, err
		}
		readings[i].VarzMem = v.Mem
		if r.heap {
			if err := r.readHeap(ctx, server.ProfileURL, gc, &readings[i]); err != nil {
				return nil, err
			}
		}
	}
	return readings, nil
}

// readHeap reads the heap profile at base's /debug/pprof/heap into reading: the sum of its
// inuse_space samples, which the runtime has already scaled from its sampled records to estimates
// of the whole heap, and the part of that sum under each holder's frames.
func (r *rig) readHeap(ctx context.Context, base string, gc bool, reading *Reading) error {
	address := strings.TrimRight(base, "/") + "/debug/pprof/heap"
	if gc {
		address += "?gc=1"
	}
	body, err := r.get(ctx, address)
	if err != nil {
		return err
	}
	p, err := profile.ParseData(body)
	if err != nil {
		return fmt.Errorf("read %s: %w", address, err)
	}
	index := -1
	for i, sampleType := range p.SampleType {
		if sampleType.Type == "inuse_space" {
			index = i
		}
	}
	if index < 0 {
		return fmt.Errorf("read %s: the profile has no inuse_space samples", address)
	}
	for _, sample := range p.Sample {
		bytes := sample.Value[index]
		reading.Heap += bytes
		var held [holderCount]bool
		for _, location := range sample.Location {
			for _, line := range location.Line {
				if line.Function == nil {
					continue
				}
				for h := noHolder + 1; h < holderCount; h++ {
					if strings.HasPrefix(line.Function.Name, holderFrames[h]) {
						held[h] = true
					}
				}
			}
		}
		for h := noHolder + 1; h < holderCount; h++ {
			if held[h] {
				reading.add(h, bytes)
			}
		}
	}
	text, err := r.get(ctx, strings.TrimRight(base, "/")+"/debug/pprof/heap?debug=1")
	if err != nil {
		return err
	}
	return parseMemStats(text, reading)
}

// parseMemStats refuses a missing or incomplete trailer: zero is a valid counter, not a fallback
// for a failed observation.
func parseMemStats(text []byte, reading *Reading) error {
	_, trailer, ok := strings.Cut(string(text), "# runtime.MemStats\n")
	if !ok {
		return fmt.Errorf("the text heap profile has no runtime.MemStats trailer")
	}
	fields := map[string]*uint64{
		"NumGC": &reading.NumGC, "TotalAlloc": &reading.TotalAlloc,
		"HeapAlloc": &reading.HeapAlloc, "NextGC": &reading.NextGC,
	}
	for line := range strings.SplitSeq(trailer, "\n") {
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "# "), " = ")
		if !ok {
			continue
		}
		if dest, wanted := fields[key]; wanted {
			n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return fmt.Errorf("runtime.MemStats %s: %w", key, err)
			}
			*dest = n
			delete(fields, key)
		}
	}
	if len(fields) != 0 {
		return fmt.Errorf("runtime.MemStats trailer is missing %v", slices.Sorted(maps.Keys(fields)))
	}
	return nil
}

// census is what the servers' /jsz lists.
type census struct {
	// streams is the most streams one server holds.
	streams int
	// groups is the cluster's Raft groups: the meta group where the cluster runs one, and each
	// stream's and consumer's group that any server lists, each once.
	groups         int
	names          []string
	consumerGroups int
	consumers      int
}

// jsz is the part of a server's /jsz?accounts=true&streams=true&consumers=true&raft=true the rig
// reads.
type jsz struct {
	Streams int `json:"streams"`
	Meta    *struct {
		Leader string `json:"leader"`
	} `json:"meta_cluster"`
	Accounts []struct {
		Streams []struct {
			Name  string `json:"name"`
			State struct {
				Consumers int `json:"consumer_count"`
			} `json:"state"`
			ConsumerDetail     []json.RawMessage `json:"consumer_detail"`
			RaftGroup          string            `json:"stream_raft_group"`
			ConsumerRaftGroups []struct {
				RaftGroup string `json:"raft_group"`
			} `json:"consumer_raft_groups"`
		} `json:"stream_detail"`
	} `json:"account_details"`
}

// readCensus reads every server's /jsz with its Raft groups. A group is counted by its name across
// the servers: once however many servers list it, and as long as any server lists it, so a group
// that its followers have not made yet counts once its leader has.
func (r *rig) readCensus(ctx context.Context) (census, error) {
	var c census
	groups := map[string]bool{}
	names := map[string]bool{}
	consumerGroups := map[string]bool{}
	meta := false
	for _, server := range r.cfg.Servers {
		address := strings.TrimRight(server.MonitorURL, "/") + "/jsz?accounts=true&streams=true&consumers=true&raft=true"
		body, err := r.get(ctx, address)
		if err != nil {
			return census{}, err
		}
		var listed jsz
		if err := json.Unmarshal(body, &listed); err != nil {
			return census{}, fmt.Errorf("read %s: %w", address, err)
		}
		c.streams = max(c.streams, listed.Streams)
		meta = meta || listed.Meta != nil
		for _, account := range listed.Accounts {
			for _, stream := range account.Streams {
				names[stream.Name] = true
				c.consumers = max(c.consumers, max(stream.State.Consumers, len(stream.ConsumerDetail)))
				if stream.RaftGroup != "" {
					groups[stream.RaftGroup] = true
				}
				for _, consumer := range stream.ConsumerRaftGroups {
					if consumer.RaftGroup != "" {
						groups[consumer.RaftGroup] = true
						consumerGroups[consumer.RaftGroup] = true
					}
				}
			}
		}
	}
	c.groups = len(groups)
	if meta {
		c.groups++
	}
	c.names = slices.Sorted(maps.Keys(names))
	c.consumerGroups = len(consumerGroups)
	return c, nil
}

// get reads address, refusing an answer other than 200 and one past maxReadBytes.
func (r *rig) get(ctx context.Context, address string) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxReadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", address, err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", address, response.Status)
	}
	if len(body) > maxReadBytes {
		return nil, fmt.Errorf("GET %s: the answer passes %d bytes", address, maxReadBytes)
	}
	return body, nil
}

// sampler reads every server again and again while a step runs, and keeps each server's highest
// reading.
type sampler struct {
	stop chan struct{}
	done chan struct{}
	// peaks, samples and err are the sampling goroutine's until done is closed.
	peaks   []Reading
	samples int
	err     error
	last    []Reading
	before  []Reading
	gc      bool
	stale   bool
	// mu protects segment snapshots while the same sampler spans both mixture windows.
	mu           sync.Mutex
	segment      []Reading
	lastSampleAt time.Time
	maxSampleGap time.Duration
}

// startSampler samples unforced or at the separate forced-GC cadence. The initial read finishes
// before the caller starts its operation, so even a short command has an observed start.
func (r *rig) startSampler(ctx context.Context, before []Reading, gc bool) (*sampler, error) {
	s := &sampler{stop: make(chan struct{}), done: make(chan struct{}), before: slices.Clone(before), gc: gc, peaks: slices.Clone(before), segment: slices.Clone(before)}
	s.take(ctx, r)
	if s.err != nil {
		return nil, s.err
	}
	every := r.cfg.SampleEvery
	if gc {
		every = r.cfg.ForcedSampleEvery
	}
	go func() {
		defer close(s.done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for s.err == nil {
			select {
			case <-ctx.Done():
				s.err = ctx.Err()
			case <-s.stop:
				s.take(ctx, r)
				return
			case <-tick.C:
				s.take(ctx, r)
			}
		}
	}()
	return s, nil
}

// take reads every server once and raises each server's peak to it.
func (s *sampler) take(ctx context.Context, r *rig) {
	readings, err := r.read(ctx, s.gc)
	if err != nil {
		s.err = err
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.lastSampleAt.IsZero() {
		s.maxSampleGap = max(s.maxSampleGap, now.Sub(s.lastSampleAt))
	}
	s.lastSampleAt = now
	s.samples++
	s.last = readings
	for i, reading := range readings {
		if reading.NumGC != s.before[i].NumGC {
			s.before[i] = reading
		}
		s.stale = s.stale || staleProfile(s.before[i], reading)
		s.peaks[i] = s.peaks[i].highest(reading)
		s.segment[i] = s.segment[i].highest(reading)
	}
}

// windowPeak snapshots this window's maxima without stopping the whole-run sampler or traffic.
func (s *sampler) windowPeak() []Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	peak := slices.Clone(s.segment)
	s.segment = slices.Clone(s.last)
	return peak
}

// end reads every server a last time, stops the sampling, and returns each server's highest
// reading, how many times every server was read, and the first read that failed.
func (s *sampler) end() ([]Reading, int, error) {
	close(s.stop)
	<-s.done
	return s.peaks, s.samples, s.err
}

// staleProfile detects substantial allocation without a collection that could refresh inuse_space.
func staleProfile(before, after Reading) bool {
	return before.Heap > 0 && after.NumGC == before.NumGC &&
		after.TotalAlloc >= before.TotalAlloc &&
		after.TotalAlloc-before.TotalAlloc >= uint64((before.Heap+3)/4)
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
