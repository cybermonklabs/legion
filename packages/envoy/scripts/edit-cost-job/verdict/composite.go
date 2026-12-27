package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	equalityHistorical         = "56caf5d3b88fdbab6c9401a1a9dffbaafaf6d9b7"
	equalityReconstructed      = "4e3e613e0c819ca7143da5552a71579dc6bec9d4"
	equalityRecoveryTree       = "61e6512673bed40b5f2e68217be45442b99a5539"
	equalityReconstructionBase = "b129ba2c068de04fd788e89362824f6220095737"
	equalityRecoveryAuthority  = "dispatch://INFRA-7430/comment/4300c351-d7d5-4273-93c6-9299b0c129a5"
	equalityReplayTest         = "TestTheBlocksMentionsEqualTheWholeScan"
	equalityReplaySelection    = "^TestTheBlocksMentionsEqualTheWholeScan$"
	equalityCapturePath        = "packages/envoy/internal/dispatch/pmdoc/edit_cost_equality_test.go"
	equalityOldCapture         = "2cc5725a4481490863019580e53707d63f9eb913cee57edf180f882a33d95e8e"
	equalityNewCapture         = "dbc0b3f0298adf9de717042ff6a5f5d8f92463f985080e26ee93daa9ffbf00b5"
	equalityCaptureOverlay     = "cd4345042a4da200238a3f5d963d6f351964863073153265bfd40fe3362454c4"
)

var equalitySHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

var equalityCompositeRoles = []string{
	"frozen-input", "reference-output", "historical-output", "replay-output", "partition",
	"reconstruction-identity", "source-bundle", "reconstruction-overlay", "reconstruction-manifest",
	"capture-overlay", "historical-capture-source", "replay-capture-source", "reference-capture-source",
	"source-manifest", "execution-inputs", "execution-receipt",
}

var equalityDependencyPaths = []string{"go.work", "go.work.sum", "packages/envoy/go.mod", "packages/envoy/go.sum"}

type equalityArtifact struct {
	Role   string `json:"role"`
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type equalityCompositeIndex struct {
	Version          int                `json:"version"`
	HistoricalSource string             `json:"historical_source"`
	HistoricalTree   string             `json:"historical_tree"`
	ReplaySource     string             `json:"replay_source"`
	ReplayTree       string             `json:"replay_tree"`
	FrozenSource     string             `json:"frozen_source"`
	BaseSource       string             `json:"base_source"`
	Artifacts        []equalityArtifact `json:"artifacts"`
}

type equalityPartitionRow struct {
	Test        string `json:"test"`
	Case        string `json:"case"`
	Shape       string `json:"shape"`
	Method      string `json:"method"`
	InputDigest string `json:"input_digest"`
	Selected    string `json:"selected"`
}

type equalityReconstructionIdentity struct {
	HistoricalCommit  string `json:"historical_commit"`
	HistoricalTree    string `json:"historical_tree"`
	ReconstructedTree string `json:"reconstructed_tree"`
	Base              string `json:"base"`
	OverlaySHA256     string `json:"overlay_sha256"`
	Path              string `json:"path"`
	Claim             string `json:"claim"`
	ActualHEAD        string `json:"actual_reconstructed_HEAD"`
	ActualTree        string `json:"actual_reconstructed_tree"`
	Authority         string `json:"authority"`
}

type equalitySourceChange struct {
	Path         string `json:"path"`
	BeforeSHA256 string `json:"before_sha256"`
	AfterSHA256  string `json:"after_sha256"`
}

type equalitySourceManifest struct {
	Version                      int                    `json:"version"`
	HistoricalSource             string                 `json:"historical_source"`
	ReplaySource                 string                 `json:"replay_source"`
	Tree                         string                 `json:"tree"`
	SourceBundleSHA256           string                 `json:"source_bundle_sha256"`
	ReconstructionOverlaySHA256  string                 `json:"reconstruction_overlay_sha256"`
	ReconstructionManifestSHA256 string                 `json:"reconstruction_manifest_sha256"`
	CaptureOverlaySHA256         string                 `json:"capture_overlay_sha256"`
	Changes                      []equalitySourceChange `json:"changes"`
}

type equalityDependency struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type equalityExecutionContext struct {
	Source        string               `json:"source"`
	CaptureSHA256 string               `json:"capture_sha256"`
	GoVersion     string               `json:"go_version"`
	GOOS          string               `json:"goos"`
	GOARCH        string               `json:"goarch"`
	CGOEnabled    string               `json:"cgo_enabled"`
	GOGC          string               `json:"gogc"`
	GOMAXPROCS    string               `json:"gomaxprocs"`
	GOFLAGS       string               `json:"goflags"`
	Dependencies  []equalityDependency `json:"dependencies"`
}

type equalityExecutionInputs struct {
	Version           int                      `json:"version"`
	PreparedAt        string                   `json:"prepared_at"`
	PartitionSHA256   string                   `json:"partition_sha256"`
	FrozenInputSHA256 string                   `json:"frozen_input_sha256"`
	Reference         equalityExecutionContext `json:"reference"`
	Historical        equalityExecutionContext `json:"historical"`
	Replay            equalityExecutionContext `json:"replay"`
}

type equalityExecutionReceipt struct {
	Version               int     `json:"version"`
	Source                string  `json:"source"`
	Tree                  string  `json:"tree"`
	FrozenSource          string  `json:"frozen_source"`
	FrozenInputSHA256     string  `json:"frozen_input_sha256"`
	PartitionSHA256       string  `json:"partition_sha256"`
	SourceManifestSHA256  string  `json:"source_manifest_sha256"`
	ExecutionInputsSHA256 string  `json:"execution_inputs_sha256"`
	ReplayOutputSHA256    string  `json:"replay_output_sha256"`
	Selection             string  `json:"selection"`
	Package               string  `json:"package"`
	Tags                  *string `json:"tags"`
	Cases                 int     `json:"cases"`
	StartedAt             string  `json:"started_at"`
	FinishedAt            string  `json:"finished_at"`
	CleanBeforeOverlay    bool    `json:"clean_before_overlay"`
	CaptureOnlyOverlay    bool    `json:"capture_only_overlay"`
	Completed             bool    `json:"completed"`
	ExitCode              *int    `json:"exit_code"`
}

func equalityJSONObject(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, compound := token.(json.Delim)
	if !compound {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return fmt.Errorf("duplicate or invalid JSON field %q", key)
			}
			seen[name] = true
			if err := equalityJSONObject(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := equalityJSONObject(decoder); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
	_, err = decoder.Token()
	return err
}

func equalityStrictJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := equalityJSONObject(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("expected one JSON value, got %v", err)
	}
	decoder = json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

func equalityDecodeOneJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("expected one artifact row, got %v", err)
	}
	return nil
}

func equalityReadJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := equalityStrictJSON(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func equalitySafePath(path string) bool {
	return path != "" && path != "." && !filepath.IsAbs(path) && filepath.Clean(path) == path && path != ".." && !strings.HasPrefix(path, "../") && !strings.ContainsAny(path, "\\\x00")
}

func equalityBindArtifacts(indexPath string, index equalityCompositeIndex) (map[string]equalityArtifact, error) {
	if index.Version != 1 || index.HistoricalSource != equalityHistorical || index.FrozenSource != equalityHistorical || index.BaseSource != equalityBase ||
		index.ReplaySource != equalityReconstructed || index.HistoricalTree != equalityRecoveryTree || index.ReplayTree != equalityRecoveryTree {
		return nil, fmt.Errorf("unsupported composite recovery source/tree identity or version")
	}
	if len(index.Artifacts) != len(equalityCompositeRoles) {
		return nil, fmt.Errorf("composite requires exactly %d artifact roles", len(equalityCompositeRoles))
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(indexPath))
	if err != nil {
		return nil, err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	artifacts, paths := map[string]equalityArtifact{}, map[string]bool{}
	infos := []os.FileInfo{}
	for _, artifact := range index.Artifacts {
		if !slices.Contains(equalityCompositeRoles, artifact.Role) || artifacts[artifact.Role].Role != "" || !equalitySafePath(artifact.Path) || !equalitySHA256.MatchString(artifact.SHA256) {
			return nil, fmt.Errorf("unknown, duplicate or invalid artifact %q", artifact.Role)
		}
		expected := ""
		switch artifact.Role {
		case "historical-capture-source", "reference-capture-source":
			expected = equalityOldCapture
		case "replay-capture-source":
			expected = equalityNewCapture
		case "capture-overlay":
			expected = equalityCaptureOverlay
		}
		if expected != "" && artifact.SHA256 != expected {
			return nil, fmt.Errorf("artifact %s is not the authorized capture revision", artifact.Role)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, artifact.Path))
		if err != nil {
			return nil, err
		}
		relative, err := filepath.Rel(root, resolved)
		if err != nil || !equalitySafePath(relative) || paths[resolved] {
			return nil, fmt.Errorf("unsafe or duplicate artifact path %q", artifact.Path)
		}
		file, err := os.Open(resolved)
		if err != nil {
			return nil, err
		}
		info, statErr := file.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			_ = file.Close()
			return nil, fmt.Errorf("artifact %s is not a nonempty regular file", artifact.Role)
		}
		for _, other := range infos {
			if os.SameFile(info, other) {
				_ = file.Close()
				return nil, fmt.Errorf("duplicate artifact file for %s", artifact.Role)
			}
		}
		hash := sha256.New()
		_, copyErr := io.Copy(hash, file)
		closeErr := file.Close()
		if copyErr != nil || closeErr != nil {
			return nil, fmt.Errorf("hash artifact %s: %v; close: %v", artifact.Role, copyErr, closeErr)
		}
		if hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
			return nil, fmt.Errorf("artifact %s SHA256 mismatch", artifact.Role)
		}
		artifact.Path = resolved
		artifacts[artifact.Role], paths[resolved] = artifact, true
		infos = append(infos, info)
	}
	return artifacts, nil
}

func equalityCompositeProvenance(artifacts map[string]equalityArtifact) (equalityExecutionReceipt, error) {
	var identity equalityReconstructionIdentity
	var manifest equalitySourceManifest
	var inputs equalityExecutionInputs
	var receipt equalityExecutionReceipt
	for _, item := range []struct {
		role  string
		value any
	}{
		{"reconstruction-identity", &identity}, {"source-manifest", &manifest}, {"execution-inputs", &inputs}, {"execution-receipt", &receipt},
	} {
		if err := equalityReadJSON(artifacts[item.role].Path, item.value); err != nil {
			return receipt, err
		}
	}
	if identity.HistoricalCommit != equalityHistorical || identity.HistoricalTree != equalityRecoveryTree || identity.ReconstructedTree != equalityRecoveryTree ||
		identity.ActualHEAD != equalityReconstructed || identity.ActualTree != equalityRecoveryTree || identity.Base != equalityReconstructionBase ||
		identity.OverlaySHA256 != artifacts["reconstruction-overlay"].SHA256 || identity.Authority != equalityRecoveryAuthority || identity.Path == "" || identity.Claim == "" {
		return receipt, fmt.Errorf("false or incomplete reconstruction identity")
	}
	if manifest.Version != 1 || manifest.HistoricalSource != equalityHistorical || manifest.ReplaySource != equalityReconstructed || manifest.Tree != equalityRecoveryTree ||
		manifest.SourceBundleSHA256 != artifacts["source-bundle"].SHA256 || manifest.ReconstructionOverlaySHA256 != artifacts["reconstruction-overlay"].SHA256 ||
		manifest.ReconstructionManifestSHA256 != artifacts["reconstruction-manifest"].SHA256 || manifest.CaptureOverlaySHA256 != artifacts["capture-overlay"].SHA256 || len(manifest.Changes) != 1 {
		return receipt, fmt.Errorf("incomplete reconstruction/capture overlay relation")
	}
	change := manifest.Changes[0]
	if change.Path != equalityCapturePath || change.BeforeSHA256 != artifacts["historical-capture-source"].SHA256 || change.AfterSHA256 != artifacts["replay-capture-source"].SHA256 ||
		change.BeforeSHA256 == change.AfterSHA256 || artifacts["reference-capture-source"].SHA256 != change.BeforeSHA256 {
		return receipt, fmt.Errorf("capture source relation is not the isolated question-sequence overlay")
	}
	if inputs.Version != 1 || inputs.PartitionSHA256 != artifacts["partition"].SHA256 || inputs.FrozenInputSHA256 != artifacts["frozen-input"].SHA256 {
		return receipt, fmt.Errorf("execution inputs do not bind frozen inputs and precommitted partition")
	}
	for _, item := range []struct {
		context         equalityExecutionContext
		source, capture string
	}{
		{inputs.Reference, equalityBase, change.BeforeSHA256}, {inputs.Historical, equalityHistorical, change.BeforeSHA256}, {inputs.Replay, equalityReconstructed, change.AfterSHA256},
	} {
		context := item.context
		if context.Source != item.source || context.CaptureSHA256 != item.capture || context.GoVersion == "" || context.GOOS == "" || context.GOARCH == "" ||
			context.CGOEnabled == "" || context.GOGC == "" || context.GOMAXPROCS == "" || context.GOFLAGS == "" {
			return receipt, fmt.Errorf("missing source/capture/toolchain execution provenance")
		}
		paths := map[string]bool{}
		for _, dependency := range context.Dependencies {
			if !equalitySafePath(dependency.Path) || paths[dependency.Path] || !equalitySHA256.MatchString(dependency.SHA256) {
				return receipt, fmt.Errorf("invalid or duplicate dependency input %s", dependency.Path)
			}
			paths[dependency.Path] = true
		}
		for _, path := range equalityDependencyPaths {
			if !paths[path] {
				return receipt, fmt.Errorf("missing dependency input %s", path)
			}
		}
	}
	historical, replay := inputs.Historical, inputs.Replay
	if historical.GoVersion != replay.GoVersion || historical.GOOS != replay.GOOS || historical.GOARCH != replay.GOARCH || historical.CGOEnabled != replay.CGOEnabled ||
		historical.GOGC != replay.GOGC || historical.GOMAXPROCS != replay.GOMAXPROCS || historical.GOFLAGS != replay.GOFLAGS {
		return receipt, fmt.Errorf("replay changed result-affecting execution inputs")
	}
	dependencies := map[string]string{}
	for _, dependency := range historical.Dependencies {
		dependencies[dependency.Path] = dependency.SHA256
	}
	if len(dependencies) != len(replay.Dependencies) {
		return receipt, fmt.Errorf("replay changed dependency input set")
	}
	for _, dependency := range replay.Dependencies {
		if dependencies[dependency.Path] != dependency.SHA256 {
			return receipt, fmt.Errorf("replay changed dependency input %s", dependency.Path)
		}
	}
	if receipt.Version != 1 || receipt.Source != equalityReconstructed || receipt.Tree != equalityRecoveryTree || receipt.FrozenSource != equalityHistorical ||
		receipt.FrozenInputSHA256 != artifacts["frozen-input"].SHA256 || receipt.PartitionSHA256 != artifacts["partition"].SHA256 ||
		receipt.SourceManifestSHA256 != artifacts["source-manifest"].SHA256 || receipt.ExecutionInputsSHA256 != artifacts["execution-inputs"].SHA256 ||
		receipt.ReplayOutputSHA256 != artifacts["replay-output"].SHA256 || receipt.Selection != equalityReplaySelection || receipt.Package != "./internal/dispatch/pmdoc/" ||
		receipt.Tags == nil || *receipt.Tags != "" || receipt.Cases <= 0 || !receipt.CleanBeforeOverlay || !receipt.CaptureOnlyOverlay || !receipt.Completed || receipt.ExitCode == nil || *receipt.ExitCode != 0 {
		return receipt, fmt.Errorf("incomplete or mismatched replay execution receipt")
	}
	prepared, errPrepared := time.Parse(time.RFC3339Nano, inputs.PreparedAt)
	started, errStarted := time.Parse(time.RFC3339Nano, receipt.StartedAt)
	finished, errFinished := time.Parse(time.RFC3339Nano, receipt.FinishedAt)
	if errPrepared != nil || errStarted != nil || errFinished != nil || prepared.After(started) || started.After(finished) ||
		!strings.HasSuffix(inputs.PreparedAt, "Z") || !strings.HasSuffix(receipt.StartedAt, "Z") || !strings.HasSuffix(receipt.FinishedAt, "Z") {
		return receipt, fmt.Errorf("partition/execution timestamps are absent or out of order")
	}
	return receipt, nil
}

func readEqualityPartition(path string, inputs map[string]equalityInput) (map[string]equalityInput, error) {
	seen, replacements := map[string]bool{}, map[string]equalityInput{}
	err := equalityLines(path, func(line []byte) error {
		var row equalityPartitionRow
		if err := equalityStrictJSON(line, &row); err != nil {
			return err
		}
		key := equalityKey(row.Test, row.Case)
		input, found := inputs[key]
		if !found || seen[key] {
			return fmt.Errorf("extra or duplicate partition case %s %s", row.Test, row.Case)
		}
		if row.Shape != input.Shape || row.Method != input.Method || row.InputDigest != equalityInputDigest(input) {
			return fmt.Errorf("partition changed frozen case %s %s", row.Test, row.Case)
		}
		expected := "historical"
		if input.Test == equalityReplayTest {
			expected = "replay"
		}
		if row.Selected != expected || (input.Method == "BlockQuestionBlocks" && input.Test != equalityReplayTest) {
			return fmt.Errorf("partition source conflicts with typed-capture impact for %s %s", row.Test, row.Case)
		}
		if row.Selected == "replay" {
			replacements[key] = input
		}
		seen[key] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(seen) != len(inputs) || len(replacements) == 0 {
		return nil, fmt.Errorf("partition accounted for %d of %d cases, with %d replacements", len(seen), len(inputs), len(replacements))
	}
	return replacements, nil
}

func equalityCompositeCompare(w io.Writer, indexPath string) error {
	var index equalityCompositeIndex
	if err := equalityReadJSON(indexPath, &index); err != nil {
		return err
	}
	artifacts, err := equalityBindArtifacts(indexPath, index)
	if err != nil {
		return err
	}
	receipt, err := equalityCompositeProvenance(artifacts)
	if err != nil {
		return err
	}
	inputs, err := readEqualityInputsUsing(artifacts["frozen-input"].Path, equalityDecodeOneJSON)
	if err != nil {
		return err
	}
	for _, input := range inputs {
		if input.Source != index.FrozenSource {
			return fmt.Errorf("frozen input source %s differs from indexed producer %s", input.Source, index.FrozenSource)
		}
	}
	replacements, err := readEqualityPartition(artifacts["partition"].Path, inputs)
	if err != nil {
		return err
	}
	if receipt.Cases != len(replacements) {
		return fmt.Errorf("replay receipt cases %d differ from partition %d", receipt.Cases, len(replacements))
	}
	base, err := readEqualityOutputUsing(artifacts["reference-output"].Path, index.BaseSource, "whole-production-reference", inputs, equalityDecodeOneJSON)
	if err != nil {
		return err
	}
	history, err := readEqualityOutputUsing(artifacts["historical-output"].Path, index.HistoricalSource, "incremental-production", inputs, equalityDecodeOneJSON)
	if err != nil {
		return err
	}
	replay, err := readEqualityOutputUsing(artifacts["replay-output"].Path, index.ReplaySource, "incremental-production", replacements, equalityDecodeOneJSON)
	if err != nil {
		return err
	}
	for key, replacement := range replay {
		history[key] = replacement
	}
	shapes, err := equalityCompareOutputs(inputs, base, history)
	if err != nil {
		return err
	}
	counts := map[string][2]int{}
	for key, input := range inputs {
		count := counts[input.Test]
		if _, selected := replacements[key]; selected {
			count[1]++
		} else {
			count[0]++
		}
		counts[input.Test] = count
	}
	for _, test := range equalityNames {
		count := counts[test]
		if _, err := fmt.Fprintf(w, "%s: shapes=%d; R=%s whole-production-reference; historical=%s reused=%d; replay=%s replayed=%d; superseded=%d\n", test, len(shapes[test]), index.BaseSource, index.HistoricalSource, count[0], index.ReplaySource, count[1], count[1]); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(w, "equality-compare composite: %d frozen cases equal in full semantic output; historical=%s reused=%d; replay=%s replayed=%d; superseded=%d; reconstructed tree=%s from base=%s plus reconstruction-overlay=%s; capture-overlay=%s source-manifest=%s; R is measured production reference, not independent incremental parity; candidate own-whole assertions and stored-version replay remain separate\n",
		len(inputs), index.HistoricalSource, len(inputs)-len(replacements), index.ReplaySource, len(replacements), len(replacements), index.ReplayTree, equalityReconstructionBase, artifacts["reconstruction-overlay"].SHA256, artifacts["capture-overlay"].SHA256, artifacts["source-manifest"].SHA256)
	return err
}
