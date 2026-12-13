// Evidence-only reader; run from the repository root with:
// GOWORK=off go -C tools run /legion/scratch/tmp/infra-8855-impl/evidence/test_spawn_keys.go ...
// Or build directly using the tools module (no file copy is needed):
// GOWORK=off go -C tools build -o "$OUT" /legion/scratch/tmp/infra-8855-impl/evidence/test_spawn_keys.go
//
// extract [--list LIST] --out FILE INVOCATION_DIR...
// diff --base BASE.json --head HEAD.json [--expected-changed LABEL,LABEL,...]
//
// Only TestSpawns are exported. Occurrences follow argument-directory order,
// then compact-log entry order; diff requires corresponding invocation order.
// configuration_path is the bazel-out/<configuration> output prefix (a sorted,
// comma-separated set if an action lists outputs in several configurations).
// The input key is the shared legion-input-key/v1 SHA-256, never an action digest.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

type records struct {
	Args     []string              `json:"args"`
	Env      []execlog.Property    `json:"env"` // Value is SHA-256, from KeyParts.Records.
	Platform []execlog.Property    `json:"platform"`
	Inputs   []execlog.InputRecord `json:"inputs"`
}

type digest struct {
	Hash      string `json:"hash"`
	SizeBytes int64  `json:"size_bytes"`
}

type identity struct {
	Label             string `json:"label"`
	ConfigurationPath string `json:"configuration_path"`
	Occurrence        int    `json:"occurrence"`
}

type spawnRecord struct {
	identity
	InvocationDir string  `json:"invocation_dir"`
	BazelUUID     string  `json:"bazel_uuid"`
	Entry         int     `json:"entry"`
	Runner        string  `json:"runner"`
	CacheHit      bool    `json:"cache_hit"`
	ExitCode      int32   `json:"exit_code"`
	Status        string  `json:"status"`
	InputKey      string  `json:"input_key"`
	ActionDigest  *digest `json:"action_digest"`
	KeyRecords    records `json:"key_records"`
}

type bepResultIssue struct {
	Label          string `json:"label"`
	InvocationDir  string `json:"invocation_dir"`
	Run            int32  `json:"run"`
	Shard          int32  `json:"shard"`
	Attempt        int32  `json:"attempt"`
	Status         string `json:"status"`
	CachedLocally  bool   `json:"cached_locally"`
	CachedRemotely bool   `json:"cached_remotely"`
}

type nonExecuted struct {
	identity
	Runner   string `json:"runner"`
	CacheHit bool   `json:"cache_hit"`
	ExitCode int32  `json:"exit_code"`
	Status   string `json:"status"`
}

type evidence struct {
	Schema                 int              `json:"schema"`
	InputKeyFormat         string           `json:"input_key_format"`
	ListPath               string           `json:"list_path,omitempty"`
	ListSHA256             string           `json:"list_content_sha256,omitempty"`
	ListLabels             []string         `json:"list_labels,omitempty"`
	MissingListLabels      []string         `json:"missing_list_labels"`
	NonListTestSpawnCounts map[string]int   `json:"non_list_test_spawn_counts"`
	CachedBEPResults       []bepResultIssue `json:"cached_bep_results"`
	MissingSpawnBEPResults []bepResultIssue `json:"missing_spawn_bep_results"`
	NonExecutedRecords     []nonExecuted    `json:"non_executed_records"`
	Records                []spawnRecord    `json:"records"`
}

func plainLabel(label string) string {
	if strings.HasPrefix(label, "@@//") {
		return label[2:]
	}
	return label
}

func readList(file string) ([]string, string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "", err
	}
	body := data
	if bytes.HasPrefix(data, []byte("File ")) {
		header, rest, ok := bytes.Cut(data, []byte("\n\n"))
		if !ok {
			return nil, "", errors.New("LIST header has no blank line before JSON")
		}
		body = rest
		want := ""
		for _, line := range strings.Split(string(header), "\n") {
			if strings.HasPrefix(line, "Content: sha256:") {
				want = strings.TrimPrefix(line, "Content: sha256:")
			}
		}
		sum := sha256.Sum256(body)
		if !execlog.IsSHA256Hex(want) || want != hex.EncodeToString(sum[:]) {
			return nil, "", errors.New("LIST header sha256 is missing, invalid or differs from JSON body")
		}
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, "", err
	}
	if len(rows) == 0 {
		return nil, "", errors.New("LIST is empty")
	}
	labels := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for i, raw := range rows {
		var label string
		if err := json.Unmarshal(raw, &label); err != nil {
			var row struct {
				Label string `json:"label"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				return nil, "", err
			}
			label = row.Label
		}
		if !(strings.HasPrefix(label, "//") || strings.HasPrefix(label, "@")) || !strings.Contains(label, ":") || strings.ContainsAny(label, " \t\r\n") {
			return nil, "", fmt.Errorf("LIST row %d has invalid label %q", i, label)
		}
		if seen[label] {
			return nil, "", fmt.Errorf("LIST repeats %q", label)
		}
		seen[label] = true
		labels = append(labels, label)
	}
	sum := sha256.Sum256(body)
	return labels, hex.EncodeToString(sum[:]), nil
}

func configurationPath(s *execlog.Spawn) (string, error) {
	prefixes := map[string]bool{}
	for _, output := range s.Outputs {
		parts := strings.Split(filepath.ToSlash(output), "/")
		for i := 0; i+2 < len(parts); i++ {
			if parts[i] == "bazel-out" && parts[i+1] != "" {
				prefixes["bazel-out/"+parts[i+1]] = true
				break
			}
		}
	}
	if len(prefixes) == 0 {
		return "", fmt.Errorf("%s entry %d: no configuration prefix in outputs %q", s.TargetLabel, s.Entry, s.Outputs)
	}
	return strings.Join(sortedKeys(prefixes), ","), nil
}

func extract(args []string) error {
	fs := flag.NewFlagSet("extract", flag.ContinueOnError)
	list := fs.String("list", "", "LIST JSON array, or header-prefixed LIST with verified sha256")
	out := fs.String("out", "", "output JSON file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" || fs.NArg() == 0 {
		return errors.New("extract requires --out FILE and one or more invocation directories")
	}
	e := evidence{
		Schema: 1, InputKeyFormat: execlog.KeyTag, ListPath: *list,
		Records: []spawnRecord{}, MissingListLabels: []string{}, NonListTestSpawnCounts: map[string]int{},
		CachedBEPResults: []bepResultIssue{}, MissingSpawnBEPResults: []bepResultIssue{}, NonExecutedRecords: []nonExecuted{},
	}
	listed := map[string]bool{}
	if *list != "" {
		var err error
		e.ListLabels, e.ListSHA256, err = readList(*list)
		if err != nil {
			return fmt.Errorf("%s: %w", *list, err)
		}
		for _, label := range e.ListLabels {
			listed[plainLabel(label)] = true
		}
	}
	counts := map[[2]string]int{}
	present := map[string]bool{}
	for _, dir := range fs.Args() {
		a, err := bep.ReadInvocation(dir)
		if err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		if err := a.Log.KeyError(); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		labels := map[string]bool{}
		for _, s := range a.Log.Spawns {
			if s.Mnemonic == execlog.TestRunnerMnemonic && !s.IsTestXMLGeneration() {
				labels[s.TargetLabel] = true
			}
		}
		var spawns []*execlog.Spawn
		for label := range labels {
			spawns = append(spawns, a.Log.TestSpawns(label)...)
		}
		sort.Slice(spawns, func(i, j int) bool { return spawns[i].Entry < spawns[j].Entry })
		spawnedInInvocation := map[string]bool{}
		for _, s := range spawns {
			// Validate every test spawn, even when LIST filtering omits its records.
			key, err := a.Log.InputKey(s)
			if err != nil {
				return fmt.Errorf("%s %s entry %d InputKey: %w", dir, s.TargetLabel, s.Entry, err)
			}
			r, err := a.Log.KeyParts(s).Records()
			if err != nil {
				return fmt.Errorf("%s %s entry %d Records: %w", dir, s.TargetLabel, s.Entry, err)
			}
			label := plainLabel(s.TargetLabel)
			if *list != "" && !listed[label] {
				e.NonListTestSpawnCounts[label]++
				continue
			}
			config, err := configurationPath(s)
			if err != nil {
				return err
			}
			group := [2]string{label, config}
			counts[group]++
			row := spawnRecord{identity: identity{label, config, counts[group]}, InvocationDir: a.Dir, BazelUUID: a.Stream.Started.UUID,
				Entry: s.Entry, Runner: s.Runner, CacheHit: s.CacheHit, ExitCode: s.ExitCode, Status: s.Status, InputKey: key,
				KeyRecords: records{Args: r.Args, Env: r.Env, Platform: r.Platform, Inputs: r.Inputs}}
			if s.Digest != nil {
				row.ActionDigest = &digest{Hash: s.Digest.Hash, SizeBytes: s.Digest.SizeBytes}
			}
			if s.CacheHit || s.ExitCode != 0 {
				e.NonExecutedRecords = append(e.NonExecutedRecords, nonExecuted{identity: row.identity, Runner: s.Runner, CacheHit: s.CacheHit, ExitCode: s.ExitCode, Status: s.Status})
			}
			e.Records = append(e.Records, row)
			present[label] = true
			spawnedInInvocation[label] = true
		}
		for _, tr := range a.Stream.TestResults {
			label := plainLabel(tr.ID.Label)
			if *list != "" && !listed[label] {
				continue
			}
			issue := bepResultIssue{
				Label: label, InvocationDir: a.Dir, Run: tr.ID.Run, Shard: tr.ID.Shard, Attempt: tr.ID.Attempt,
				Status: tr.Status, CachedLocally: tr.CachedLocally, CachedRemotely: tr.ExecutionInfo.CachedRemotely,
			}
			if tr.CachedLocally || tr.ExecutionInfo.CachedRemotely {
				e.CachedBEPResults = append(e.CachedBEPResults, issue)
			}
			if !spawnedInInvocation[label] {
				e.MissingSpawnBEPResults = append(e.MissingSpawnBEPResults, issue)
			}
		}
	}
	for _, label := range e.ListLabels {
		if !present[plainLabel(label)] {
			e.MissingListLabels = append(e.MissingListLabels, label)
		}
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	err = enc.Encode(e)
	return errors.Join(err, f.Close())
}

func loadEvidence(file string) (*evidence, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var e evidence
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, errors.New("extra JSON after evidence")
	}
	if e.Schema != 1 || e.InputKeyFormat != execlog.KeyTag || (len(e.Records) == 0 && len(e.CachedBEPResults) == 0 && len(e.MissingSpawnBEPResults) == 0) {
		return nil, errors.New("expected schema 1, legion-input-key/v1 and nonempty test-spawn or BEP records")
	}
	counts := map[[2]string]int{}
	for _, r := range e.Records {
		group := [2]string{r.Label, r.ConfigurationPath}
		counts[group]++
		if r.Label == "" || r.ConfigurationPath == "" || r.Occurrence != counts[group] || !execlog.IsSHA256Hex(r.InputKey) {
			return nil, fmt.Errorf("invalid or out-of-order record %+v", r.identity)
		}
		if r.ActionDigest != nil && (!execlog.IsSHA256Hex(r.ActionDigest.Hash) || r.ActionDigest.SizeBytes < 0) {
			return nil, fmt.Errorf("invalid action digest for %+v", r.identity)
		}
	}
	return &e, nil
}

type keyChange struct {
	identity
	Sections []string `json:"sections"`
}

type disagreement struct {
	identity
	InputKeyChanged     bool `json:"input_key_changed"`
	ActionDigestChanged bool `json:"action_digest_changed"`
}

type report struct {
	ChangedInputKeyLabels     []string               `json:"changed_input_key_labels"`
	UnchangedInputKeyLabels   []string               `json:"unchanged_input_key_labels"`
	ChangedActionDigestLabels []string               `json:"changed_action_digest_labels"`
	DigestKeyDisagreements    []disagreement         `json:"digest_key_disagreements"`
	MissingInHead             []identity             `json:"missing_in_head"`
	ExtraInHead               []identity             `json:"extra_in_head"`
	KeyRecordsDiff            map[string][]keyChange `json:"key_records_diff"`
	MissingListLabelsBase     []string               `json:"missing_list_labels_base"`
	MissingListLabelsHead     []string               `json:"missing_list_labels_head"`
	NonExecutedBase           []nonExecuted          `json:"non_executed_base"`
	NonExecutedHead           []nonExecuted          `json:"non_executed_head"`
	CachedBEPBase             []bepResultIssue       `json:"cached_bep_base"`
	CachedBEPHead             []bepResultIssue       `json:"cached_bep_head"`
	MissingSpawnBEPBase       []bepResultIssue       `json:"missing_spawn_bep_base"`
	MissingSpawnBEPHead       []bepResultIssue       `json:"missing_spawn_bep_head"`
	ExpectedChangedLabels     []string               `json:"expected_changed_labels"`
	Matches                   bool                   `json:"matches"`
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func diff(args []string) (bool, error) {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	base := fs.String("base", "", "base extraction JSON")
	head := fs.String("head", "", "head extraction JSON")
	expected := fs.String("expected-changed", "", "comma-separated labels; empty expects no changes")
	allowCached := fs.Bool("allow-cached-or-failed", false, "permit cached or non-zero-exit spawns (fixture testing only; never D1-D4/K1-K4)")
	if err := fs.Parse(args); err != nil {
		return false, err
	}
	if *base == "" || *head == "" || fs.NArg() != 0 {
		return false, errors.New("diff requires --base FILE --head FILE")
	}
	a, err := loadEvidence(*base)
	if err != nil {
		return false, fmt.Errorf("%s: %w", *base, err)
	}
	b, err := loadEvidence(*head)
	if err != nil {
		return false, fmt.Errorf("%s: %w", *head, err)
	}
	r := report{
		DigestKeyDisagreements: []disagreement{}, MissingInHead: []identity{}, ExtraInHead: []identity{},
		KeyRecordsDiff: map[string][]keyChange{}, MissingListLabelsBase: a.MissingListLabels, MissingListLabelsHead: b.MissingListLabels,
		NonExecutedBase: a.NonExecutedRecords, NonExecutedHead: b.NonExecutedRecords,
		CachedBEPBase: a.CachedBEPResults, CachedBEPHead: b.CachedBEPResults,
		MissingSpawnBEPBase: a.MissingSpawnBEPResults, MissingSpawnBEPHead: b.MissingSpawnBEPResults,
	}
	before, after := map[identity]spawnRecord{}, map[identity]spawnRecord{}
	for _, row := range a.Records {
		before[row.identity] = row
	}
	for _, row := range b.Records {
		after[row.identity] = row
	}
	changed, equal, digestChanged, want := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	if *expected != "" {
		for _, label := range strings.Split(*expected, ",") {
			label = strings.TrimSpace(label)
			if label == "" {
				return false, errors.New("empty label in --expected-changed")
			}
			want[label] = true
		}
	}
	for _, old := range a.Records {
		cur, ok := after[old.identity]
		if !ok {
			r.MissingInHead = append(r.MissingInHead, old.identity)
			continue
		}
		keyChanged := old.InputKey != cur.InputKey
		if keyChanged {
			changed[old.Label] = true
		} else {
			equal[old.Label] = true
		}
		if old.ActionDigest != nil && cur.ActionDigest != nil {
			dc := *old.ActionDigest != *cur.ActionDigest
			if dc {
				digestChanged[old.Label] = true
			}
			if dc != keyChanged {
				r.DigestKeyDisagreements = append(r.DigestKeyDisagreements, disagreement{old.identity, keyChanged, dc})
			}
		}
		sections := []string{}
		for _, part := range []struct {
			name     string
			old, cur any
		}{
			{"args", old.KeyRecords.Args, cur.KeyRecords.Args}, {"env", old.KeyRecords.Env, cur.KeyRecords.Env},
			{"platform", old.KeyRecords.Platform, cur.KeyRecords.Platform}, {"inputs", old.KeyRecords.Inputs, cur.KeyRecords.Inputs},
		} {
			if !reflect.DeepEqual(part.old, part.cur) {
				sections = append(sections, part.name)
			}
		}
		if len(sections) > 0 {
			r.KeyRecordsDiff[old.Label] = append(r.KeyRecordsDiff[old.Label], keyChange{old.identity, sections})
		}
	}
	for _, cur := range b.Records {
		if _, ok := before[cur.identity]; !ok {
			r.ExtraInHead = append(r.ExtraInHead, cur.identity)
		}
	}
	for label := range changed {
		delete(equal, label)
	}
	r.ChangedInputKeyLabels, r.UnchangedInputKeyLabels = sortedKeys(changed), sortedKeys(equal)
	r.ChangedActionDigestLabels, r.ExpectedChangedLabels = sortedKeys(digestChanged), sortedKeys(want)
	executedOK := *allowCached || (len(a.NonExecutedRecords) == 0 && len(b.NonExecutedRecords) == 0 && len(a.CachedBEPResults) == 0 && len(b.CachedBEPResults) == 0 && len(a.MissingSpawnBEPResults) == 0 && len(b.MissingSpawnBEPResults) == 0)
	r.Matches = executedOK && len(a.Records) > 0 && len(b.Records) > 0 && reflect.DeepEqual(r.ChangedInputKeyLabels, r.ExpectedChangedLabels) && len(r.DigestKeyDisagreements) == 0 && len(r.MissingInHead) == 0 && len(r.ExtraInHead) == 0 && len(a.MissingListLabels) == 0 && len(b.MissingListLabels) == 0 && reflect.DeepEqual(a.ListLabels, b.ListLabels)
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return r.Matches, enc.Encode(r)
}

func main() {
	var err error
	ok := true
	if len(os.Args) < 2 {
		err = errors.New("usage: test_spawn_keys extract|diff ...")
	} else {
		switch os.Args[1] {
		case "extract":
			err = extract(os.Args[2:])
		case "diff":
			ok, err = diff(os.Args[2:])
		default:
			err = fmt.Errorf("unknown subcommand %q", os.Args[1])
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if !ok {
		os.Exit(1)
	}
}
