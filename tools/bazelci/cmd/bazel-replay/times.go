package main

import (
	"io/fs"
	"path/filepath"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// Times holds each test target's seconds by shard (index 0 is shard 1): the sum of its
// attempts' testAttemptDuration over Bazel's runs of that shard.
type Times map[string][]float64

// timesRead says what ReadTimes read.
type timesRead struct {
	Streams int
	// Several counts the shards that more than one stream executed; each keeps its longest.
	Several int
}

// ReadTimes reads every bep.json under dir (the downloaded bazel-results-* artifacts) with
// tools/bazelci/bep. A shard that a stream executed (neither cachedLocally nor cachedRemotely)
// takes its time from there; one that only a cache served takes the time the served result
// records, which is its executed attempt's. Where several streams executed one shard, it keeps
// the longest.
func ReadTimes(dir string) (Times, timesRead, error) {
	var read timesRead
	type key struct {
		label string
		shard int32
	}
	executed, served := map[key]float64{}, map[key]float64{}
	streams := map[key]int{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "bep.json" {
			return nil
		}
		s, err := bep.ReadFile(p)
		if err != nil {
			return err
		}
		read.Streams++
		ex, sv := map[key]float64{}, map[key]float64{}
		for _, r := range s.TestResults {
			k := key{r.ID.Label, max(r.ID.Shard, 1)}
			if r.CachedLocally || r.ExecutionInfo.CachedRemotely {
				sv[k] += r.Duration.Seconds()
			} else {
				ex[k] += r.Duration.Seconds()
			}
		}
		for k, v := range ex {
			streams[k]++
			executed[k] = max(executed[k], v)
		}
		for k, v := range sv {
			served[k] = max(served[k], v)
		}
		return nil
	})
	if err != nil {
		return nil, read, err
	}
	for _, n := range streams {
		if n > 1 {
			read.Several++
		}
	}
	for k, v := range served {
		if _, ok := executed[k]; !ok {
			executed[k] = v
		}
	}
	out := Times{}
	for k, v := range executed {
		shards := out[k.label]
		for int32(len(shards)) < k.shard {
			shards = append(shards, 0)
		}
		shards[k.shard-1] = v
		out[k.label] = shards
	}
	return out, read, nil
}
