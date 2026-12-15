// Package results turns one Bazel invocation's native build events and compact execution log into
// rows: one row for each TestResult, each holding the input key of the result's own test spawn.
//
// A result's own spawn is found by what the result and the spawn both carry, never by its place in
// the log: a spawn is a candidate of a result when it is a TestRunner spawn (not the spawn that
// writes test.xml) of the result's label, whose test directory is under the output directory the
// build events name for the result's configuration, and whose shard and run, read from that
// directory and from TEST_SHARD_INDEX, are the result's. The attempts of one shard and run share
// their inputs, so each of their spawns is a candidate of each attempt. A row holds a key only when
// every candidate gives the same execlog.(*Log).InputKey; otherwise it holds KeyUnknown and says
// why. A result the local action cache served logs no spawn, so its row holds no key.
//
// The daily flaky-test reading (tools/bazelci/cmd/ci-test-results) reads every run's results with
// Read. A producer of the failed-target keys the merge bot holds against the record must call Read
// too, so that the key a failure is recorded with and the key the record confirms come from one
// function; none exists yet. The native verdict (tools/bazelci/cmd/bazel-cache) reads results its
// own way and needs no key.
package results

import (
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// Where a result came from.
const (
	// SourceExecuted is a test action Bazel ran in this invocation.
	SourceExecuted = "executed"
	// SourceRemoteCache is a result a remote or disk cache served (executionInfo.cachedRemotely):
	// the log holds its spawn, with cache_hit set.
	SourceRemoteCache = "remote-cache"
	// SourceLocalCache is a result Bazel's local action cache served (cachedLocally): the log
	// holds no spawn of it.
	SourceLocalCache = "local-cache"
)

// KeyUnknown is the key of a result whose own spawn gives no single key.
const KeyUnknown = "unknown"

// Row is one TestResult of the invocation.
type Row struct {
	// Result is Bazel's test result id whole: label, opaque configuration id, run, shard and
	// attempt, each numbered from 1.
	Result bep.ResultID `json:"result"`
	// OutputDirectory is the mnemonic the build events name for the result's configuration, the
	// directory of bazel-out its outputs are under.
	OutputDirectory string `json:"output_directory"`
	Status          string `json:"status"`
	ExitCode        int32  `json:"exit_code"`
	// Start and DurationMillis are the attempt's testAttemptStart and testAttemptDuration.
	Start          time.Time `json:"start"`
	DurationMillis int64     `json:"duration_ms"`
	Source         string    `json:"source"`
	// Key is the lower-case hex input key, KeyUnknown, or empty for a result the local action cache
	// served.
	Key       string `json:"input_key,omitempty"`
	KeyReason string `json:"key_reason,omitempty"`
	// Candidates are the log entry ordinals of the result's candidate spawns.
	Candidates []int `json:"candidates,omitempty"`
	// Event is the ordinal of the TestResult event in the build events.
	Event int `json:"event"`
}

// End is when the attempt ended.
func (r Row) End() time.Time { return r.Start.Add(time.Duration(r.DurationMillis) * time.Millisecond) }

// Executed says Bazel ran the test action in this invocation.
func (r Row) Executed() bool { return r.Source == SourceExecuted }

// Failed says the whole test action failed: Bazel's FAILED or TIMEOUT. Another status that is not
// PASSED (an infrastructure fault, a test that did not run) is no failure of the test.
func (r Row) Failed() bool { return r.Status == "FAILED" || r.Status == "TIMEOUT" }

// Passed says the whole test action passed.
func (r Row) Passed() bool { return r.Status == "PASSED" }

// Invocation is what one invocation's rows say.
type Invocation struct {
	// UUID is the invocation's BuildStarted.uuid, which its compact log's Invocation.id equals.
	UUID string `json:"uuid"`
	// Configs are the sorted, distinct --config values the invocation ran with.
	Configs []string `json:"configs"`
	// Whole says the build events end with BuildFinished and the event Bazel marks as its last.
	Whole bool `json:"whole"`
	// Executed counts the test actions Bazel ran (each attempt one) that passed, failed or timed
	// out, and Failed those that failed or timed out, for the rule that an invocation where most
	// executed actions failed holds no witness of a flaky test.
	Executed int   `json:"executed"`
	Failed   int   `json:"failed"`
	Rows     []Row `json:"rows"`
}

// Read decodes one invocation's build events (bep.json) and compact execution log
// (execution-log.binpb.zst) with bep.ReadNative, which refuses a log cut short and a log of another
// invocation, and returns its rows.
func Read(events, compact io.Reader) (*Invocation, error) {
	stream, log, err := bep.ReadNative(events, compact)
	if err != nil {
		return nil, err
	}
	return FromStreams(stream, log), nil
}

// FromStreams returns the rows of a stream and log that bep.ReadNative already held to one
// invocation.
func FromStreams(s *bep.Stream, log *execlog.Log) *Invocation {
	inv := &Invocation{Configs: configs(s), Whole: s.LastMessage && s.Finished != nil, Rows: make([]Row, 0, len(s.TestResults))}
	if s.Started != nil {
		inv.UUID = s.Started.UUID
	}
	mnemonics := map[string]string{}
	for _, c := range s.Configurations {
		mnemonics[c.ID] = c.Mnemonic
	}
	spawns := map[string][]*execlog.Spawn{}
	for i := range log.Spawns {
		if sp := &log.Spawns[i]; sp.Mnemonic == execlog.TestRunnerMnemonic && !sp.IsTestXMLGeneration() {
			spawns[sp.TargetLabel] = append(spawns[sp.TargetLabel], sp)
		}
	}
	keys := spawnKeys{log: log, err: log.KeyError(), done: map[int]keyAnswer{}}
	for _, r := range s.TestResults {
		row := Row{Result: r.ID, OutputDirectory: mnemonics[r.ID.Configuration], Status: r.Status, ExitCode: r.ExecutionInfo.ExitCode,
			Start: r.Start, DurationMillis: r.Duration.Milliseconds(), Event: r.Event}
		switch {
		case r.CachedLocally:
			row.Source = SourceLocalCache
			row.KeyReason = "the local action cache served it, and logs no spawn"
		case r.ExecutionInfo.CachedRemotely:
			row.Source = SourceRemoteCache
		default:
			row.Source = SourceExecuted
		}
		if row.Source != SourceLocalCache {
			row.Key, row.KeyReason, row.Candidates = keys.key(spawns[r.ID.Label], r.ID, row.OutputDirectory)
		}
		// An aborted result, of no status, ran no whole test action.
		if row.Executed() && (row.Passed() || row.Failed()) {
			inv.Executed++
			if row.Failed() {
				inv.Failed++
			}
		}
		inv.Rows = append(inv.Rows, row)
	}
	return inv
}

// spawnKeys computes each spawn's input key once: the attempts of a shard share their candidates.
type spawnKeys struct {
	log  *execlog.Log
	err  error
	done map[int]keyAnswer
}

type keyAnswer struct {
	key string
	err error
}

func (k *spawnKeys) of(s *execlog.Spawn) (string, error) {
	a, ok := k.done[s.Entry]
	if !ok {
		a.key, a.err = k.log.InputKey(s)
		k.done[s.Entry] = a
	}
	return a.key, a.err
}

// key is the input key of the result id's candidate spawns among spawns, the TestRunner spawns of
// its label, with the reason where it is KeyUnknown.
func (k *spawnKeys) key(spawns []*execlog.Spawn, id bep.ResultID, outputDirectory string) (string, string, []int) {
	if outputDirectory == "" {
		return KeyUnknown, fmt.Sprintf("the build events name no output directory for configuration %q", id.Configuration), nil
	}
	var candidates []*execlog.Spawn
	for _, s := range spawns {
		if dir, run, shard, ok := TestDirectory(s); ok && dir == outputDirectory && run == id.Run && shard == id.Shard {
			candidates = append(candidates, s)
		}
	}
	entries := make([]int, len(candidates))
	for i, s := range candidates {
		entries[i] = s.Entry
	}
	if len(candidates) == 0 {
		return KeyUnknown, fmt.Sprintf("the log holds no test spawn of %s under bazel-out/%s for run %d, shard %d", id.Label, outputDirectory, id.Run, id.Shard), nil
	}
	if k.err != nil {
		return KeyUnknown, k.err.Error(), entries
	}
	found := ""
	for _, s := range candidates {
		key, err := k.of(s)
		if err != nil {
			return KeyUnknown, fmt.Sprintf("spawn entry %d: %v", s.Entry, err), entries
		}
		if found != "" && key != found {
			return KeyUnknown, fmt.Sprintf("its %d candidate spawns give different keys", len(candidates)), entries
		}
		found = key
	}
	return found, "", entries
}

// testDirectoryPart is the last part of a test directory under testlogs that names a shard or a
// run: shard_<n>_of_<m>, run_<n>_of_<m>, or both joined by an underscore.
var testDirectoryPart = regexp.MustCompile(`^(?:shard_([1-9][0-9]*)_of_[1-9][0-9]*)?_?(?:run_([1-9][0-9]*)_of_[1-9][0-9]*)?$`)

// TestDirectory reads a test spawn's output directory (the mnemonic after bazel-out/), and its run
// and shard, each from 1, from the testlogs directory of its undeclared outputs (test.outputs),
// which every test spawn declares. It holds the shard to the spawn's TEST_SHARD_INDEX, which counts
// from 0, where the spawn's environment sets it. ok is false for a spawn with no such directory or
// whose two shard numbers disagree.
func TestDirectory(s *execlog.Spawn) (outputDirectory string, run, shard int32, ok bool) {
	dir := ""
	for _, out := range s.Outputs {
		if strings.HasPrefix(out, "bazel-out/") && strings.HasSuffix(out, "/test.outputs") && strings.Contains(out, "/testlogs/") {
			dir = path.Dir(out)
			break
		}
	}
	if dir == "" {
		return "", 0, 0, false
	}
	outputDirectory, _, _ = strings.Cut(strings.TrimPrefix(dir, "bazel-out/"), "/")
	run, shard = 1, 1
	if m := testDirectoryPart.FindStringSubmatch(path.Base(dir)); m != nil && m[0] != "" {
		if m[1] != "" {
			n, _ := strconv.ParseInt(m[1], 10, 32)
			shard = int32(n)
		}
		if m[2] != "" {
			n, _ := strconv.ParseInt(m[2], 10, 32)
			run = int32(n)
		}
	}
	for _, e := range s.Env {
		if e.Name == "TEST_SHARD_INDEX" {
			if n, err := strconv.ParseInt(e.Value, 10, 32); err != nil || int32(n)+1 != shard {
				return "", 0, 0, false
			}
		}
	}
	return outputDirectory, run, shard, true
}

// configs are the sorted, distinct --config values of the canonical command line.
func configs(s *bep.Stream) []string {
	out := []string{}
	if s.Canonical == nil {
		return out
	}
	for _, option := range s.Canonical.Options {
		if value, ok := strings.CutPrefix(option, "--config="); ok {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
