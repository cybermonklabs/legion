package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// Times holds each test target's seconds by shard (index 0 is shard 1): the sum of its
// attempts' testAttemptDuration over Bazel's runs of that shard.
type Times map[string][]float64

// resultsRead says what ReadResults read.
type resultsRead struct {
	Streams, Manifests, Logs int
	// Several counts the shards that more than one stream executed; each keeps its longest.
	Several int
}

// ReadResults reads every bep.json under dir (the downloaded bazel-results-* artifacts) with
// tools/bazelci/bep, and the manifest.json and execution-log.binpb.zst beside each (the latter
// with tools/bazelci/execlog).
//
// Times: a shard that a stream executed (neither cachedLocally nor cachedRemotely) takes its
// time from there; one that only a cache served takes the time the served result records, which
// is its executed attempt's. Where several streams executed one shard, it keeps the longest.
//
// Sizes: the build events reference each test's outputs (testActionOutput) with no size, and the
// manifest records each reference's copy with its bytes: a file is one blob, a directory's files
// are one blob each, a symlink none. A shard's outputs are those of its last attempt in each of
// Bazel's runs, summed over the runs; where several manifests hold one shard, it keeps the largest.
// The replay takes a test's sizes from the logs first, and from these only where a log has none.
//
// Logs: every spawn of each log, with its outputs' sizes (logs.go).
func ReadResults(dir string) (Times, Sizes, *Logs, resultsRead, error) {
	var read resultsRead
	type key struct {
		label string
		shard int32
	}
	executed, served := map[key]float64{}, map[key]float64{}
	streams := map[key]int{}
	sizes := map[key]Size{}
	logs := NewLogs()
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
		logPath := filepath.Join(filepath.Dir(p), "execution-log.binpb.zst")
		if _, serr := os.Stat(logPath); serr == nil {
			l, err := execlog.ReadFile(logPath)
			if err != nil {
				return err
			}
			logs.Add(l)
			read.Logs++
		}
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
		m, err := readManifest(filepath.Join(filepath.Dir(p), "manifest.json"))
		if err != nil || m == nil {
			return err
		}
		read.Manifests++
		type run struct {
			label      string
			run, shard int32
		}
		type last struct {
			attempt int32
			size    Size
		}
		latest := map[run]last{}
		for _, rr := range m.Results {
			id := rr.Result
			k := run{id.Label, id.Run, max(id.Shard, 1)}
			if cur, ok := latest[k]; ok && cur.attempt >= id.Attempt {
				continue
			}
			var sz Size
			for _, rep := range rr.Reports {
				ref := execPath(rep.Reference.URI)
				switch {
				case rep.SymlinkTarget != "":
				case rep.SHA256 != "":
					sz.Blobs++
					sz.Bytes += rep.Bytes
					sz.Files = append(sz.Files, File{ref, rep.Bytes})
				default:
					for _, mem := range rep.Members {
						if mem.SymlinkTarget == "" {
							sz.Blobs++
							sz.Bytes += mem.Bytes
							sz.Files = append(sz.Files, File{ref + "/" + strings.TrimPrefix(mem.Path, rep.Path+"/"), mem.Bytes})
						}
					}
				}
			}
			latest[k] = last{id.Attempt, sz}
		}
		inStream := map[key]Size{}
		for k, l := range latest {
			sk := key{k.label, k.shard}
			sum := inStream[sk]
			sum.Blobs += l.size.Blobs
			sum.Bytes += l.size.Bytes
			sum.Files = append(sum.Files, l.size.Files...)
			inStream[sk] = sum
		}
		for k, sz := range inStream {
			if sz.Bytes > sizes[k].Bytes || sz.Blobs > sizes[k].Blobs && sz.Bytes == sizes[k].Bytes {
				sizes[k] = sz
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, nil, read, err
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
	times := Times{}
	for k, v := range executed {
		shards := times[k.label]
		for int32(len(shards)) < k.shard {
			shards = append(shards, 0)
		}
		shards[k.shard-1] = v
		times[k.label] = shards
	}
	out := Sizes{}
	for k, sz := range sizes {
		shards := out[k.label]
		for int32(len(shards)) < k.shard {
			shards = append(shards, Size{})
		}
		shards[k.shard-1] = sz
		out[k.label] = shards
	}
	return times, out, logs, read, nil
}

// readManifest reads an invocation artifact's manifest.json, or returns nil where there is none.
func readManifest(path string) (*bep.Manifest, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m bep.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if m.SchemaVersion != bep.SchemaVersion {
		return nil, fmt.Errorf("%s: schema version %d, and this reader reads %d", path, m.SchemaVersion, bep.SchemaVersion)
	}
	return &m, nil
}

// execPath is a report reference's exec path (bazel-out/...), the path the logs give the same
// file: a file:// URI holds it after the output base.
func execPath(uri string) string {
	if i := strings.Index(uri, "/bazel-out/"); i >= 0 {
		return uri[i+1:]
	}
	return uri
}
