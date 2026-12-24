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

const (
	SourceExecuted    = "executed"
	SourceRemoteCache = "remote-cache"
	SourceLocalCache  = "local-cache"
)

const KeyUnknown = "unknown"

const (
	EventsFile   = "bep.json"
	CompactFile  = "execution-log.binpb.zst"
	TestlogsName = "testlogs"
)

type Row struct {
	Result          bep.ResultID `json:"result"`
	OutputDirectory string       `json:"output_directory"`
	CPU             string       `json:"cpu"`
	Size            string       `json:"size,omitempty"`
	Tags            []string     `json:"tags,omitempty"`
	TimeoutSeconds  int64        `json:"timeout_seconds,omitempty"`
	Status          string       `json:"status"`
	ExitCode        int32        `json:"exit_code"`
	Start           time.Time    `json:"start"`
	DurationMillis  int64        `json:"duration_ms"`
	Source          string       `json:"source"`
	Key             string       `json:"input_key,omitempty"`
	KeyReason       string       `json:"key_reason,omitempty"`
	Candidates      []int        `json:"candidates,omitempty"`
	ActionDigest    string       `json:"action_digest,omitempty"`
	Cases           []Case       `json:"cases,omitempty"`
	CasesReason     string       `json:"cases_reason,omitempty"`
	Event           int          `json:"event"`
}

func (r Row) End() time.Time { return r.Start.Add(time.Duration(r.DurationMillis) * time.Millisecond) }

func (r Row) Executed() bool { return r.Source == SourceExecuted }

func (r Row) Failed() bool { return r.Status == "FAILED" || r.Status == "TIMEOUT" }

func (r Row) Passed() bool { return r.Status == "PASSED" }

func (r Row) Keyed() bool { return execlog.IsSHA256Hex(r.Key) }

type Invocation struct {
	UUID     string   `json:"uuid"`
	Configs  []string `json:"configs"`
	Whole    bool     `json:"whole"`
	Executed int      `json:"executed"`
	Failed   int      `json:"failed"`
	Rows     []Row    `json:"rows"`
}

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

func bare(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

func Read(events, compact io.Reader) (*Invocation, error) {
	s, log, err := bep.ReadNative(events, compact)
	if err != nil {
		return nil, err
	}
	return FromStreams(s, log, ""), nil
}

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

var testDirectoryPart = regexp.MustCompile(`^(?:shard_([1-9][0-9]*)_of_[1-9][0-9]*)?_?(?:run_([1-9][0-9]*)_of_[1-9][0-9]*)?$`)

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

var emptySHA256 = func() string { sum := sha256.Sum256(nil); return hex.EncodeToString(sum[:]) }()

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
