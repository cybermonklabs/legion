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
	readTimeout  = 2 * time.Minute
	maxReadBytes = 256 << 20
)

type holder int

const (
	noHolder holder = iota
	raftHolder
	duplicateMapHolder
	subjectTreeHolder
	msgBlockHolder
	holderCount
)

var holderFrames = [holderCount]string{
	raftHolder:         "github.com/nats-io/nats-server/v2/server.(*raft)",
	duplicateMapHolder: "github.com/nats-io/nats-server/v2/server.(*stream).storeMsgId",
	subjectTreeHolder:  "github.com/nats-io/nats-server/v2/server/stree.",
	msgBlockHolder:     "github.com/nats-io/nats-server/v2/server.(*msgBlock)",
}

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

type varz struct {
	Name    string `json:"server_name"`
	Version string `json:"version"`
	Mem     int64  `json:"mem"`
}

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

type census struct {
	streams int
	groups  int
}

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

type sampler struct {
	stop    chan struct{}
	done    chan struct{}
	peaks   []Reading
	samples int
	err     error
}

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

func (s *sampler) end() ([]Reading, int, error) {
	close(s.stop)
	<-s.done
	return s.peaks, s.samples, s.err
}
