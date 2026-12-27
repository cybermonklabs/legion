package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed cluster/manifests/recall-collector.yaml
var recallCollectorManifest []byte

type recallCollectedFile struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

type campaignRecallReceipt struct {
	Claim             string                 `json:"claim"`
	Absent            bool                   `json:"absent,omitempty"`
	Bytes             int64                  `json:"bytes"`
	SHA256            string                 `json:"sha256,omitempty"`
	Rows              int                    `json:"rows"`
	Full              bool                   `json:"full,omitempty"`
	Truncated         bool                   `json:"truncated,omitempty"`
	OverAllowance     bool                   `json:"over_allowance,omitempty"`
	Identity          bool                   `json:"identity_verified"`
	ContentVersion    string                 `json:"content_version,omitempty"`
	FileVersion       string                 `json:"file_version,omitempty"`
	BinarySHA256      string                 `json:"binary_sha256,omitempty"`
	SourceFiles       map[string]string      `json:"source_files,omitempty"`
	Files             []recallCollectedFile  `json:"files"`
	CollectedAt       time.Time              `json:"collected_at"`
	CollectionSeconds float64                `json:"collection_seconds"`
	Units             *recallUnitReceipt     `json:"units,omitempty"`
	Sessions          *recallSessionsReceipt `json:"sessions,omitempty"`
	Retention         string                 `json:"retention"`
}

type recallSessionsReceipt struct {
	Application  string  `json:"application"`
	Confirmed    bool    `json:"confirmed"`
	Matched      int     `json:"matched"`
	Terminal     int     `json:"terminal"`
	Unknown      int     `json:"unknown"`
	Seconds      float64 `json:"seconds"`
	LimitSeconds float64 `json:"limit_seconds"`
	Reason       string  `json:"reason,omitempty"`
}

const (
	recallCollectBound   = 15 * time.Minute
	recallCollectCleanup = 30 * time.Second
)

func (r campaignRecallReceipt) qualifies() bool {
	return !r.Absent && !r.Full && !r.Truncated && !r.OverAllowance && r.Identity
}

var (
	recallKubeName     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	recallImageRef     = regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]+(:[0-9]+)?/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$`)
	recallArtifactName = regexp.MustCompile(`^(source|executable|outcome|output)/[a-zA-Z0-9_.-]+$`)
	recallArtifactHash = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func recallPodManifest(namespace, name, image, claim string) ([]byte, error) {
	run := strings.TrimSuffix(claim, "-evidence")
	if !recallKubeName.MatchString(namespace) || !recallKubeName.MatchString(name) || !recallKubeName.MatchString(claim) || !recallKubeName.MatchString(run) || !recallImageRef.MatchString(image) {
		return nil, errors.New("invalid recall collector metadata or image reference")
	}
	rendered := strings.NewReplacer(
		"__NAMESPACE__", namespace,
		"__COLLECTOR_POD__", name,
		"__RECALL_RUN__", run,
		"__COLLECTOR_IMAGE__", image,
		"__RECALL_CLAIM__", claim,
	).Replace(string(recallCollectorManifest))
	return []byte(rendered), nil
}

const recallSourceStat = `cd /work/recall-private || exit 2
printf 'space %s\n' "$(df -Pk . | awk 'NR == 2 {printf "%.0f", $4 * 1024}')"
for file in source/meaning-recall-check.md source/meaning-recall-check.sh source/api__meaning_recall_check_test.go source/meaning_recall_contract_test.go.txt executable/meaning-recall.test executable/recall-head.txt executable/recall-main.txt executable/recall-version.txt executable/recall-binary.sha256 outcome/stdout outcome/stderr outcome/exit outcome/started outcome/ended outcome/signal outcome/ready.log outcome/free_bytes outcome/monitor.json outcome/artifacts output/evidence.jsonl; do
  [ -e "$file" ] || continue
  [ -f "$file" ] && [ ! -L "$file" ] || exit 2
  sum=$(sha256sum "$file") || exit 2
  printf 'file %s %s %s\n' "$file" "$(wc -c <"$file")" "${sum%% *}"
done`

func (k kubeCampaignCluster) collectRecall(ctx context.Context, claim, dst string) (campaignRecallReceipt, error) {
	r := campaignRecallReceipt{Claim: claim, Absent: true, Retention: "retained attempt PVC until root-recorded all-consumer last use and durable public records; local copy is disposable staging; explicit recall-dispose requires existing worker authorization and a later durable deletion receipt"}
	if err := privateRecallOutsideRepo(dst, k.cfg.Repo); err != nil {
		return r, err
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(ctx, recallCollectBound)
	defer cancel()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return r, err
	}
	if err := os.Chmod(dst, 0o700); err != nil {
		return r, err
	}
	pod := claim + "-collector"
	manifest, err := recallPodManifest(k.cfg.Namespace, pod, k.cfg.Image, claim)
	if err != nil {
		return r, err
	}
	if _, err := k.kubectl(ctx, "delete", "pod", pod, "--ignore-not-found", "--wait=true", "--timeout=60s"); err != nil {
		return r, err
	}
	cmd := exec.CommandContext(ctx, "kubectl", "-n", k.cfg.Namespace, "create", "-f", "-")
	cmd.Stdin = bytes.NewReader(manifest)
	if err := cmd.Run(); err != nil {
		return r, fmt.Errorf("creating the read-only recall collector: %w", err)
	}
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), recallCollectCleanup)
		defer done()
		_, _ = k.kubectl(cleanup, "delete", "pod", pod, "--ignore-not-found", "--wait=false")
	}()
	if _, err := k.kubectl(ctx, "wait", "--for=condition=Ready", "pod/"+pod, "--timeout=600s"); err != nil {
		return r, err
	}
	stat, err := k.kubectl(ctx, "exec", pod, "-c", "collector", "--", "/bin/sh", "-c", recallSourceStat, "recall-stat")
	if err != nil {
		return r, err
	}
	lines := strings.Split(strings.TrimSpace(stat), "\n")
	if len(lines) == 0 || len(lines) > 32 {
		return r, errors.New("invalid private artifact manifest")
	}
	space := strings.Fields(lines[0])
	if len(space) != 2 || space[0] != "space" {
		return r, errors.New("private artifact manifest has no free-space reading")
	}
	free, err := strconv.ParseInt(space[1], 10, 64)
	if err != nil || free < 0 {
		return r, errors.New("invalid private claim free-space reading")
	}
	r.Full = free == 0
	seen := map[string]bool{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "file" || !recallArtifactName.MatchString(fields[1]) || seen[fields[1]] {
			return r, errors.New("invalid or duplicate private artifact name")
		}
		seen[fields[1]] = true
		f := recallCollectedFile{Name: fields[1], SHA256: fields[3]}
		f.Bytes, err = strconv.ParseInt(fields[2], 10, 64)
		if err != nil || f.Bytes < 0 || !recallArtifactHash.MatchString(f.SHA256) {
			return r, errors.New("invalid private artifact byte count or hash")
		}
		if err := k.collectRecallFile(ctx, pod, dst, f); err != nil {
			return r, err
		}
		r.Files = append(r.Files, f)
		if f.Name == "output/evidence.jsonl" {
			r.Absent, r.Bytes, r.SHA256 = false, f.Bytes, f.SHA256
		}
	}
	if !r.Absent {
		_, rows, _, truncated, err := readRecallEvidence(filepath.Join(dst, "output", "evidence.jsonl"))
		if err != nil {
			return r, err
		}
		r.Rows, r.Truncated = rows, truncated
	}
	r.CollectedAt = time.Now().UTC()
	r.CollectionSeconds = r.CollectedAt.Sub(began).Seconds()
	return r, nil
}

func (k kubeCampaignCluster) collectRecallFile(ctx context.Context, pod, dst string, f recallCollectedFile) error {
	path := filepath.Join(dst, filepath.FromSlash(f.Name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".collect-*")
	if err != nil {
		return err
	}
	partial := file.Name()
	defer func() { _ = os.Remove(partial) }()
	read := exec.CommandContext(ctx, "kubectl", "-n", k.cfg.Namespace, "exec", pod, "-c", "collector", "--", "cat", "/work/recall-private/"+f.Name)
	read.Stdout = file
	if err := read.Run(); err != nil {
		_ = file.Close()
		return fmt.Errorf("reading a private recall artifact: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	hash, err := sha256File(partial)
	if err != nil {
		return err
	}
	info, err := os.Stat(partial)
	if err != nil {
		return err
	}
	if hash != f.SHA256 || info.Size() != f.Bytes {
		return errors.New("private artifact source and local SHA-256 or byte count mismatch; no result")
	}
	return os.Rename(partial, path)
}

type recallEvidenceIdentity struct {
	Head         string            `json:"head"`
	Main         string            `json:"main"`
	Version      string            `json:"version"`
	BinarySHA256 string            `json:"binary_sha256"`
	Hashes       map[string]string `json:"hashes"`
}

func readRecallEvidence(path string) (recallEvidenceIdentity, int, map[string]bool, bool, error) {
	var identity recallEvidenceIdentity
	file, err := os.Open(path)
	if err != nil {
		return identity, 0, nil, false, err
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReaderSize(file, 64*1024)
	rows, firstChunk, truncated := 0, true, false
	kinds := map[string]bool{}
	var first []byte
	for {
		line, err := reader.ReadSlice('\n')
		if firstChunk {
			for _, kind := range []string{"identity", "snapshot", "queries", "counted", "exact", "control", "form"} {
				if bytes.HasPrefix(line, []byte(`{"kind":"`+kind+`",`)) {
					kinds[kind] = true
				}
			}
		}
		if rows == 0 {
			first = append(first, line...)
			if len(first) > 1<<20 {
				return identity, 0, nil, false, errors.New("recall identity row exceeds 1 MiB")
			}
		}
		if err == bufio.ErrBufferFull {
			firstChunk = false
			continue
		}
		if len(line) > 0 {
			rows++
			truncated = line[len(line)-1] != '\n'
		}
		if err == io.EOF && len(line) == 0 && !firstChunk {
			truncated = true
		}
		if rows == 1 && first != nil {
			var envelope struct {
				Kind  string                 `json:"kind"`
				Value recallEvidenceIdentity `json:"value"`
			}
			if err := json.Unmarshal(first, &envelope); err != nil {
				return identity, rows, kinds, true, nil
			}
			if envelope.Kind == "identity" {
				identity = envelope.Value
			}
			first = nil
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return identity, 0, nil, truncated, err
		}
		firstChunk = true
	}
	return identity, rows, kinds, truncated, nil
}

func (c *campaign) collectRecallAttempt(ctx context.Context, j *campaignJob) error {
	claim := argAfterFlag(j.Args, "--check-claim")
	if claim == "" {
		return nil
	}
	dst := c.path("recall-private", j.Name)
	var receipt campaignRecallReceipt
	var err error
	if collector, ok := c.kube.(interface {
		CollectRecall(context.Context, string, string) (campaignRecallReceipt, error)
	}); ok {
		receipt, err = collector.CollectRecall(ctx, claim, dst)
	} else if k, ok := c.kube.(kubeCampaignCluster); ok {
		receipt, err = k.collectRecall(ctx, claim, dst)
	} else {
		err = errors.New("the cluster has no private evidence collector")
	}
	if err != nil {
		return fmt.Errorf("%w: collecting claim %s failed: %v; resume retries collection, never execution", errCampaignWaits, claim, err)
	}
	var version *campaignRecallVersion
	for _, v := range c.st.RecallVersions {
		if v.Hash == argAfterFlag(j.Args, "--check-file-version") {
			version = v
			break
		}
	}
	actual := map[string]recallCollectedFile{}
	var overhead int64
	for _, file := range receipt.Files {
		actual[file.Name] = file
		if file.Name != "output/evidence.jsonl" {
			overhead += file.Bytes
		}
	}
	allowance, _ := strconv.ParseInt(argAfterFlag(j.Args, "--check-evidence-bytes"), 10, 64)
	receipt.OverAllowance = receipt.Bytes > allowance || overhead > 1<<30
	if !receipt.Absent {
		identity, rows, kinds, truncated, err := readRecallEvidence(filepath.Join(dst, "output", "evidence.jsonl"))
		if err != nil {
			return fmt.Errorf("%w: claim %s evidence is unreadable; no result", errCampaignWaits, claim)
		}
		receipt.Rows, receipt.Truncated = rows, receipt.Truncated || truncated
		env := map[string]string{}
		for i := 0; i+1 < len(j.Args); i++ {
			if j.Args[i] == "--check-env" {
				name, value, _ := strings.Cut(j.Args[i+1], "=")
				env[name] = value
			}
		}
		receipt.Identity = version != nil && maps.Equal(identity.Hashes, version.Files) && identity.Version == version.ContentVersion && identity.Head == env["CB_RECALL_HEAD_SHA"] && identity.Main == env["CB_RECALL_MAIN_SHA"] && identity.BinarySHA256 == argAfterFlag(j.Args, "--check-binary-sha")
		receipt.ContentVersion, receipt.FileVersion, receipt.BinarySHA256, receipt.SourceFiles = identity.Version, recallVersionHash(identity.Hashes), identity.BinarySHA256, identity.Hashes
		for _, kind := range []string{"identity", "snapshot", "queries", "counted", "exact", "form"} {
			receipt.Identity = receipt.Identity && kinds[kind]
		}
		if version != nil {
			for name, hash := range version.Files {
				receipt.Identity = receipt.Identity && actual["source/"+name].SHA256 == hash
			}
		}
		receipt.Identity = receipt.Identity && actual["executable/meaning-recall.test"].SHA256 == identity.BinarySHA256
		for name, want := range map[string]string{
			"executable/recall-head.txt":      env["CB_RECALL_HEAD_SHA"],
			"executable/recall-main.txt":      env["CB_RECALL_MAIN_SHA"],
			"executable/recall-version.txt":   identity.Version + "  -",
			"executable/recall-binary.sha256": identity.BinarySHA256 + "  " + filepath.Join(argAfterFlag(j.Args, "--check-stage"), "meaning-recall.test"),
			"outcome/exit":                    "0",
		} {
			data, err := os.ReadFile(filepath.Join(dst, name))
			receipt.Identity = receipt.Identity && err == nil && strings.TrimSpace(string(data)) == want
		}
		for _, name := range []string{"outcome/stdout", "outcome/stderr", "outcome/started", "outcome/ended"} {
			_, exists := actual[name]
			receipt.Identity = receipt.Identity && exists
		}
		started, startErr := recallOutcomeTime(dst, "started")
		ended, endErr := recallOutcomeTime(dst, "ended")
		receipt.Identity = receipt.Identity && startErr == nil && endErr == nil && !ended.Before(started) && recallCompleted(dst, identity.Version)
	}
	if _, launched := actual["outcome/monitor.json"]; launched {
		receipt.Sessions = recallSessionsFromCollection(dst, j.Name)
	}
	if version != nil {
		receipt.Units = recallStoppedUnits(dst, version.ContentVersion)
	}
	if k, ok := c.kube.(kubeCampaignCluster); ok {
		if err := k.reconstructRecall(ctx, j, dst); err != nil {
			return fmt.Errorf("%w: reconstructing claim %s outcome failed: %v", errCampaignWaits, claim, err)
		}
	}
	return writeIndentedJSON(filepath.Join(j.Dir, "recall-evidence.json"), receipt)
}

func recallOutcomeTime(dir, name string) (time.Time, error) {
	data, err := os.ReadFile(filepath.Join(dir, "outcome", name))
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
}

func recallSessionsFromCollection(dir, attempt string) *recallSessionsReceipt {
	s := &recallSessionsReceipt{Application: recallRunApplication(attempt)}
	var m recallObserveMonitor
	if _, err := readRecallDispositionJSON(filepath.Join(dir, "outcome", "monitor.json"), &m); err != nil || m.Schema != recallRunMonitorSchema {
		s.Reason = "the writer recorded the tag but left no session receipt"
		return s
	}
	if m.Attempt != attempt || m.Application != s.Application || m.Summary.Schema != recallRunMonitorSchema || m.Summary.Attempt != attempt ||
		m.StartedAt.IsZero() || m.EndedAt.Before(m.StartedAt) || m.Summary.Terminal < 0 || m.Summary.Unknown < 0 {
		s.Reason = "the session receipt belongs to another attempt or tag"
		return s
	}
	terminal, unknown := 0, 0
	for _, b := range m.Backends {
		switch {
		case b.Backend.Application != s.Application:
			s.Reason = "the session receipt names a backend of another tag"
			return s
		case b.State == "terminal":
			terminal++
		case b.State == "unknown":
			unknown++
		default:
			s.Reason = "the session receipt holds an invalid backend state"
			return s
		}
	}
	if terminal != m.Summary.Terminal || unknown > m.Summary.Unknown {
		s.Reason = "the session receipt's summary differs from its backends"
		return s
	}
	s.Matched, s.Terminal, s.Unknown = len(m.Backends), m.Summary.Terminal, m.Summary.Unknown
	s.Seconds, s.LimitSeconds = m.EndedAt.Sub(m.StartedAt).Seconds(), m.LimitSeconds
	s.Confirmed = s.Unknown == 0
	if !s.Confirmed {
		s.Reason = fmt.Sprintf("%d of the check's tagged sessions are still running or were not read", s.Unknown)
	}
	return s
}

func recallCompleted(dir, version string) bool {
	file, err := os.Open(filepath.Join(dir, "outcome", "stdout"))
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	reader := bufio.NewReaderSize(file, 64*1024)
	verdicts, completions := 0, 0
	passed, completed, first := false, false, true
	for {
		line, err := reader.ReadSlice('\n')
		if first && err != bufio.ErrBufferFull {
			fields := strings.Split(strings.TrimSuffix(string(line), "\n"), "|")
			switch fields[0] {
			case "V":
				verdicts++
				passed = len(fields) == 2 && fields[1] == "pass"
			case "E":
				completions++
				if len(fields) == 7 {
					seconds, parseErr := strconv.ParseFloat(fields[2], 64)
					completed = fields[1] == "wall_seconds" && parseErr == nil && seconds >= 0 && !math.IsInf(seconds, 0) && !math.IsNaN(seconds) && fields[3] == "exit" && fields[4] == "0" && fields[5] == "version" && fields[6] == version
				}
			}
		}
		if err == io.EOF {
			return verdicts == 1 && completions == 1 && passed && completed
		}
		if err != nil && err != bufio.ErrBufferFull {
			return false
		}
		first = err != bufio.ErrBufferFull
	}
}

func recallEvidenceFromJob(dir string) (campaignRecallReceipt, error) {
	var receipt campaignRecallReceipt
	data, err := os.ReadFile(filepath.Join(dir, "recall-evidence.json"))
	if err != nil {
		return receipt, err
	}
	return receipt, json.Unmarshal(data, &receipt)
}

func recallPublicReceipt(rec map[string]json.RawMessage, receipt campaignRecallReceipt) error {
	data, err := json.Marshal(receipt)
	if err == nil {
		rec["evidence"] = data
	}
	return err
}

type recallUnitReceipt struct {
	Check   string            `json:"check"`
	States  map[string]string `json:"states"`
	Counts  map[string]int    `json:"counts"`
	Missing int               `json:"missing_records"`
}

var recallRunUnit = regexp.MustCompile(`^(connections|setup|exact_references|negative_controls|isolated_diagnostics|report|(issue|ask|message|document|comment)_[A-Za-z0-9_]{1,240}_(every|one)_[0-9]+)$`)

func recallUnitState(state string) bool {
	return observationOneOf(state, "completed", "incomplete", "unstarted", "refused")
}

func retainRecallUnit(states map[string]string, id, state string) {
	if !recallRunUnit.MatchString(id) {
		return
	}
	if old, found := states[id]; found && old != state {
		state = "conflicting"
	}
	states[id] = state
}

func recallLines(path string, want func([]byte) bool, each func([]byte)) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64*1024)
	var line []byte
	first, keep := true, false
	for {
		chunk, err := reader.ReadSlice('\n')
		if first {
			keep = want(chunk)
		}
		if keep && len(line)+len(chunk) > 16<<20 {
			keep, line = false, line[:0]
		} else if keep {
			line = append(line, chunk...)
		}
		if first = err != bufio.ErrBufferFull; !first {
			continue
		}
		if keep {
			each(bytes.TrimSuffix(line, []byte("\n")))
		}
		line = line[:0]
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func recallStoppedUnits(dir, version string) *recallUnitReceipt {
	stdout := map[string]string{}
	verdicts := 0
	_ = recallLines(filepath.Join(dir, "outcome", "stdout"), func([]byte) bool { return true }, func(line []byte) {
		if bytes.HasPrefix(line, []byte("V|")) {
			verdicts++
		}
		fields := strings.Split(string(line), "|")
		if len(fields) == 12 && fields[0] == "O" && fields[1] == "unit" && fields[4] == "rank" && fields[6] == "state" && fields[8] == "seconds" && fields[10] == "reason" {
			retainRecallUnit(stdout, fields[2], fields[7])
		}
	})
	exit, _ := os.ReadFile(filepath.Join(dir, "outcome", "exit"))
	if strings.TrimSpace(string(exit)) == "0" && verdicts == 1 {
		return nil
	}
	records, manifest := map[string]string{}, map[string]string{}
	_ = recallLines(filepath.Join(dir, "output", "evidence.jsonl"), func(line []byte) bool {
		return bytes.HasPrefix(line, []byte(`{"kind":"unit",`)) || bytes.HasPrefix(line, []byte(`{"kind":"manifest",`))
	}, func(line []byte) {
		var row struct {
			Kind  string `json:"kind"`
			Value struct {
				ID      string `json:"id"`
				State   string `json:"state"`
				Version string `json:"version"`
				Units   []struct {
					ID    string `json:"id"`
					State string `json:"state"`
				} `json:"units"`
			} `json:"value"`
		}
		if json.Unmarshal(line, &row) != nil {
			return
		}
		if row.Kind == "unit" {
			retainRecallUnit(records, row.Value.ID, row.Value.State)
		} else if row.Value.Version == version {
			for _, unit := range row.Value.Units {
				retainRecallUnit(manifest, unit.ID, unit.State)
			}
		}
	})
	r := &recallUnitReceipt{Check: "incomplete", States: map[string]string{}, Counts: map[string]int{}}
	for _, source := range []map[string]string{stdout, records, manifest} {
		for id := range source {
			r.States[id] = "incomplete"
		}
	}
	for id := range r.States {
		public, printed := stdout[id]
		private, recorded := records[id]
		listed, inManifest := manifest[id]
		if printed && recorded && public == private && recallUnitState(public) && (!inManifest || listed == public) {
			r.States[id] = public
		}
		if !printed || !recorded {
			r.Missing++
		}
		r.Counts[r.States[id]]++
	}
	return r
}
