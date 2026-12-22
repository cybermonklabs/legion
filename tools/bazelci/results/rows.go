// Package results turns one Bazel invocation's build events and compact execution log into rows:
// one row for each TestResult, each holding the input key of the result's own test spawn and the
// test cases of the report that spawn wrote.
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
// A row's cases come from the copy of its test.xml only where that copy's SHA-256 is the digest the
// log gives for the test.xml one of the result's spawns wrote: the log, not the copy, says which
// report belongs to the invocation.
package results

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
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

// The files of one invocation's directory in a leg's artifact (.github/scripts/ci-leg.sh).
const (
	EventsFile   = "bep.json"
	CompactFile  = "execution-log.binpb.zst"
	TestlogsName = "testlogs"
)

// Row is one TestResult of the invocation.
type Row struct {
	// Result is Bazel's test result id whole: label, opaque configuration id, run, shard and
	// attempt, each numbered from 1.
	Result bep.ResultID `json:"result"`
	// OutputDirectory is the mnemonic the build events name for the result's configuration, the
	// directory of bazel-out its outputs are under, and CPU the configuration's CPU.
	OutputDirectory string `json:"output_directory"`
	CPU             string `json:"cpu"`
	// Size is the target's declared size, Tags its declared tags and TimeoutSeconds its time limit.
	Size           string   `json:"size,omitempty"`
	Tags           []string `json:"tags,omitempty"`
	TimeoutSeconds int64    `json:"timeout_seconds,omitempty"`
	Status         string   `json:"status"`
	ExitCode       int32    `json:"exit_code"`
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
	// ActionDigest is the action-cache digest the candidates' spawns share, where the log gives one.
	ActionDigest string `json:"action_digest,omitempty"`
	// Cases are the test cases of the result's own test.xml; CasesReason says why there are none
	// where none were read.
	Cases       []Case `json:"cases,omitempty"`
	CasesReason string `json:"cases_reason,omitempty"`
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

// Keyed says the row holds a whole input key.
func (r Row) Keyed() bool { return execlog.IsSHA256Hex(r.Key) }

// Invocation is what one invocation's rows say.
type Invocation struct {
	// UUID is the invocation's BuildStarted.uuid, which its compact log's Invocation.id equals.
	UUID string `json:"uuid"`
	// Configs are the sorted, distinct --config values the invocation ran with: with a row's CPU,
	// its configuration key.
	Configs []string `json:"configs"`
	// Whole says the build events end with BuildFinished and the event Bazel marks as its last.
	Whole bool `json:"whole"`
	// Executed counts the test actions Bazel ran (each attempt one) that passed, failed or timed
	// out, and Failed those that failed or timed out: an invocation where most executed actions
	// failed holds no witness of a flaky test.
	Executed int   `json:"executed"`
	Failed   int   `json:"failed"`
	Rows     []Row `json:"rows"`
}

// ReadDir reads one invocation's directory: its build events (bep.json) and compact execution log
// (execution-log.binpb.zst), with bep.ReadNative, which refuses a log cut short and a log of
// another invocation, and the copies of its reports under testlogs/, as .github/scripts/
// leg-evidence.sh lays them out. Its errors and rows name files by their place in the directory,
// never by where the directory is, so two readings of one directory write the same bytes.
func ReadDir(dir string) (*Invocation, error) {
	events, err := os.Open(filepath.Join(dir, EventsFile))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", EventsFile, bare(err))
	}
	defer events.Close()
	compact, err := os.Open(filepath.Join(dir, CompactFile))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", CompactFile, bare(err))
	}
	defer compact.Close()
	s, log, err := bep.ReadNative(events, compact)
	if err != nil {
		return nil, err
	}
	return FromStreams(s, log, filepath.Join(dir, TestlogsName)), nil
}

// bare is err without the path a file operation names.
func bare(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Read decodes one invocation's build events and compact log with bep.ReadNative, and reads no
// report.
func Read(events, compact io.Reader) (*Invocation, error) {
	s, log, err := bep.ReadNative(events, compact)
	if err != nil {
		return nil, err
	}
	return FromStreams(s, log, ""), nil
}

// FromStreams returns the rows of a stream and log that bep.ReadNative already held to one
// invocation. testlogs is the directory of the copies of its reports; "" reads none.
func FromStreams(s *bep.Stream, log *execlog.Log, testlogs string) *Invocation {
	inv := &Invocation{Configs: configs(s), Whole: s.LastMessage && s.Finished != nil, Rows: make([]Row, 0, len(s.TestResults))}
	if s.Started != nil {
		inv.UUID = s.Started.UUID
	}
	configurations := map[string]bep.Configuration{}
	for _, c := range s.Configurations {
		configurations[c.ID] = c
	}
	configured := map[string]bep.Configured{}
	for _, c := range s.Configured {
		if c.Aspect == "" {
			configured[c.Label] = c
		}
	}
	limits := map[[2]string]int64{}
	tags := map[[2]string][]string{}
	for _, c := range s.Completed {
		if c.Aspect == "" {
			limits[[2]string{c.Label, c.Configuration}] = c.TestTimeoutSeconds
			tags[[2]string{c.Label, c.Configuration}] = c.Tags
		}
	}
	runners := map[string][]*execlog.Spawn{}
	for i := range log.Spawns {
		if sp := &log.Spawns[i]; sp.Mnemonic == execlog.TestRunnerMnemonic {
			runners[sp.TargetLabel] = append(runners[sp.TargetLabel], sp)
		}
	}
	keys := spawnKeys{log: log, err: log.KeyError(), done: map[int]keyAnswer{}}
	for _, r := range s.TestResults {
		c := configurations[r.ID.Configuration]
		row := Row{Result: r.ID, OutputDirectory: c.Mnemonic, CPU: c.CPU, Status: r.Status, ExitCode: r.ExecutionInfo.ExitCode,
			Start: r.Start, DurationMillis: r.Duration.Milliseconds(), Event: r.Event, TimeoutSeconds: limits[[2]string{r.ID.Label, r.ID.Configuration}]}
		if t, ok := configured[r.ID.Label]; ok {
			row.Size = strings.ToLower(t.TestSize)
		}
		row.Tags = tags[[2]string{r.ID.Label, r.ID.Configuration}]
		var candidates []*execlog.Spawn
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
			candidates = candidatesOf(runners[r.ID.Label], r.ID, row.OutputDirectory)
			row.Key, row.KeyReason, row.Candidates = keys.key(candidates, r.ID, row.OutputDirectory)
			row.ActionDigest = actionDigest(candidates)
		}
		row.Cases, row.CasesReason = cases(r, row, runners[r.ID.Label], testlogs)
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

// candidatesOf are the test spawns among spawns, the TestRunner spawns of the result's label, whose
// output directory, run and shard are the result's.
func candidatesOf(spawns []*execlog.Spawn, id bep.ResultID, outputDirectory string) []*execlog.Spawn {
	var candidates []*execlog.Spawn
	for _, s := range spawns {
		if s.IsTestXMLGeneration() {
			continue
		}
		if dir, run, shard, ok := TestDirectory(s); ok && dir == outputDirectory && run == id.Run && shard == id.Shard {
			candidates = append(candidates, s)
		}
	}
	return candidates
}

// actionDigest is the action-cache digest every candidate gives, "" where they give none or two.
func actionDigest(candidates []*execlog.Spawn) string {
	digest := ""
	for _, s := range candidates {
		if s.Digest == nil || digest != "" && s.Digest.Hash != digest {
			return ""
		}
		digest = s.Digest.Hash
	}
	return digest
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

// key is the input key of the result id's candidate spawns, with the reason where it is KeyUnknown.
func (k *spawnKeys) key(candidates []*execlog.Spawn, id bep.ResultID, outputDirectory string) (string, string, []int) {
	if outputDirectory == "" {
		return KeyUnknown, fmt.Sprintf("the build events name no output directory for configuration %q", id.Configuration), nil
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

// emptySHA256 is the digest of an empty file, which the log gives no digest for.
var emptySHA256 = func() string { sum := sha256.Sum256(nil); return hex.EncodeToString(sum[:]) }()

// cases reads the test cases of the result's test.xml from its copy under testlogs, where the
// copy is the test.xml a TestRunner spawn of the result's own test directory wrote, by the log's
// digest of that output.
func cases(r bep.TestResult, row Row, runners []*execlog.Spawn, testlogs string) ([]Case, string) {
	if testlogs == "" {
		return nil, "the invocation's report copies were not read"
	}
	if row.Source == SourceLocalCache {
		return nil, "the local action cache served it, and the log holds no spawn whose test.xml its copy could be held to"
	}
	if row.OutputDirectory == "" {
		return nil, "the build events name no output directory for its configuration"
	}
	i := slices.IndexFunc(r.Outputs, func(f bep.File) bool { return f.Name == "test.xml" })
	if i < 0 {
		return nil, "the result names no test.xml"
	}
	rel, err := testlogsPath(r.Outputs[i])
	if err != nil {
		return nil, err.Error()
	}
	data, err := os.ReadFile(filepath.Join(testlogs, filepath.FromSlash(rel)))
	if err != nil {
		return nil, fmt.Sprintf("the directory holds no copy of testlogs/%s: %v", rel, bare(err))
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	// An earlier attempt's test.xml is kept as test_attempts/attempt_<n>.xml beside the test
	// directory; each attempt's spawn wrote it as test.xml there.
	dir := path.Dir(rel)
	dir = strings.TrimSuffix(dir, "/test_attempts")
	want := "bazel-out/" + row.OutputDirectory + "/testlogs/" + dir + "/test.xml"
	if !wroteFile(runners, want, digest) {
		return nil, fmt.Sprintf("its copy testlogs/%s (SHA-256 %s) is a test.xml no spawn of the result wrote at %s", rel, digest, want)
	}
	parsed, err := ParseJUnit(data)
	if err != nil {
		return nil, fmt.Sprintf("testlogs/%s: %v", rel, err)
	}
	return parsed, ""
}

// wroteFile says a spawn among runners lists the output file at want with the digest.
func wroteFile(runners []*execlog.Spawn, want, digest string) bool {
	for _, s := range runners {
		for _, f := range s.OutputFiles {
			if f.Path != want {
				continue
			}
			if f.Digest == nil && digest == emptySHA256 || f.Digest != nil && f.Digest.Hash == digest {
				return true
			}
		}
	}
	return false
}

// testlogsPath is a file:// reference's path under its testlogs directory, the path
// leg-evidence.sh copies it to.
func testlogsPath(f bep.File) (string, error) {
	u, err := url.Parse(f.URI)
	if err != nil || u.Scheme != "file" {
		return "", fmt.Errorf("its %s reference %q is no file:// URI", f.Name, f.URI)
	}
	_, rel, ok := strings.Cut(u.Path, "/testlogs/")
	if !ok || rel == "" || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("its %s reference %q is under no testlogs directory", f.Name, f.URI)
	}
	return rel, nil
}
