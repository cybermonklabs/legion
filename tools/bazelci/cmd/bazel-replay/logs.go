package main

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// Logs is what the invocation artifacts' compact execution logs give the replay: each spawn a
// requested target needs, with the sizes of its outputs and the inputs that other spawns make.
// A spawn is one cache entry, its ActionResult and the blobs of its outputs.
type Logs struct {
	spawns []spawnRec
	byID   map[string]int32
	// tests holds each target's test spawns (the test and, where the test writes none, the
	// spawn that writes its test.xml).
	tests map[string][]int32
	// needs holds the build spawns each target needs: those that make an input of one of its
	// spawns, and theirs, to the end.
	needs map[string][]int32
}

type spawnRec struct {
	id, label string
	test      bool
	// shard is a test spawn's shard (1 where the test has one).
	shard int32
	// outs are the outputs with their sizes; a test spawn's also hold the files under its
	// testlogs directory it reads (test.log, which the test spawn lists by path alone, read by
	// the spawn that writes test.xml).
	outs []blob
	// deps are the inputs that another spawn of the log makes, by digest.
	deps []dep
}

type blob struct {
	path, hash string
	size       int64
}

type dep struct {
	producer int32
	blob     blob
}

// NewLogs is an empty Logs.
func NewLogs() *Logs {
	return &Logs{byID: map[string]int32{}, tests: map[string][]int32{}, needs: map[string][]int32{}}
}

var shardPath = regexp.MustCompile(`/shard_(\d+)_of_\d+/`)

// Add reads one invocation's log. A spawn another log holds already (same target, mnemonic and
// first output) is the same entry, kept once.
func (l *Logs) Add(log *execlog.Log) {
	local := make([]int32, len(log.Spawns))
	producer := map[string]int32{}
	for i := range log.Spawns {
		s := &log.Spawns[i]
		first := strconv.Itoa(s.Entry)
		if len(s.Outputs) > 0 {
			first = s.Outputs[0]
		}
		id := s.TargetLabel + "\x00" + s.Mnemonic + "\x00" + first
		idx, ok := l.byID[id]
		if !ok {
			idx = int32(len(l.spawns))
			rec := spawnRec{id: id, label: s.TargetLabel, test: s.Mnemonic == execlog.TestRunnerMnemonic, shard: 1}
			for _, o := range s.Outputs {
				if m := shardPath.FindStringSubmatch(o); m != nil {
					// Parsed to 32 bits, so a number past an int32 is refused rather than cut short.
					if n, err := strconv.ParseInt(m[1], 10, 32); err == nil {
						rec.shard = int32(n)
					}
				}
			}
			seen := map[string]bool{}
			for _, o := range s.OutputFiles {
				if o.Digest != nil && !seen[o.Path] {
					seen[o.Path] = true
					rec.outs = append(rec.outs, blob{o.Path, o.Digest.Hash, o.Digest.SizeBytes})
				}
			}
			if rec.test {
				l.tests[rec.label] = append(l.tests[rec.label], idx)
			}
			l.byID[id] = idx
			l.spawns = append(l.spawns, rec)
		}
		local[i] = idx
		for _, o := range s.OutputFiles {
			if o.Digest != nil {
				producer[o.Digest.Hash] = idx
			}
		}
	}
	// Each spawn this log adds, at its first place in the log: the files under its testlogs
	// directory a test spawn reads (outputs too), and the inputs another spawn makes.
	for i := range log.Spawns {
		idx := local[i]
		rec := &l.spawns[idx]
		if rec.deps != nil {
			continue
		}
		rec.deps = []dep{}
		inputs := log.Inputs(&log.Spawns[i])
		if rec.test {
			seen := map[string]bool{}
			for _, b := range rec.outs {
				seen[b.path] = true
			}
			for _, in := range inputs {
				if in.Digest != nil && strings.Contains(in.Path, "/testlogs/") && !seen[in.Path] {
					seen[in.Path] = true
					rec.outs = append(rec.outs, blob{in.Path, in.Digest.Hash, in.Digest.SizeBytes})
				}
			}
		}
		seen := map[string]bool{}
		for _, in := range inputs {
			if in.Digest == nil || seen[in.Digest.Hash] {
				continue
			}
			if p, ok := producer[in.Digest.Hash]; ok && p != idx && !l.spawns[p].test {
				seen[in.Digest.Hash] = true
				rec.deps = append(rec.deps, dep{p, blob{in.Path, in.Digest.Hash, in.Digest.SizeBytes}})
			}
		}
	}
	// Each target's needs: from its own spawns, through the makers of their inputs.
	roots := map[string][]int32{}
	for i := range log.Spawns {
		roots[log.Spawns[i].TargetLabel] = append(roots[log.Spawns[i].TargetLabel], local[i])
	}
	for label, start := range roots {
		need := map[int32]bool{}
		for _, n := range l.needs[label] {
			need[n] = true
		}
		stack := slices.Clone(start)
		seen := map[int32]bool{}
		for len(stack) > 0 {
			s := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[s] {
				continue
			}
			seen[s] = true
			if !l.spawns[s].test {
				need[s] = true
			}
			for _, d := range l.spawns[s].deps {
				stack = append(stack, d.producer)
			}
		}
		l.needs[label] = slices.Sorted(maps.Keys(need))
	}
}

// testSpawns returns label's test spawns of shard (from 1).
func (l *Logs) testSpawns(label string, shard int32) []int32 {
	if l == nil {
		return nil
	}
	var out []int32
	for _, s := range l.tests[label] {
		if l.spawns[s].shard == shard {
			out = append(out, s)
		}
	}
	return out
}
