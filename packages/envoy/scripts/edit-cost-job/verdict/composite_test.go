package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type compositeFixture struct {
	dir       string
	index     equalityCompositeIndex
	inputs    []equalityInput
	base      []equalityOutput
	history   []equalityOutput
	replay    []equalityOutput
	partition []equalityPartitionRow
	manifest  equalitySourceManifest
	execution equalityExecutionInputs
	receipt   equalityExecutionReceipt
}

func newCompositeFixture(t *testing.T) *compositeFixture {
	t.Helper()
	f := &compositeFixture{dir: t.TempDir()}
	f.index = equalityCompositeIndex{Version: 1, HistoricalSource: equalityHistorical, HistoricalTree: equalityRecoveryTree,
		ReplaySource: equalityReconstructed, ReplayTree: equalityRecoveryTree, FrozenSource: equalityHistorical, BaseSource: equalityBase}
	for _, test := range equalityNames {
		for number, method := range []string{"ReadDocumentBlocks", "ReadDocumentBlocks"} {
			if test == equalityReplayTest {
				method = []string{"BlockMentions", "BlockQuestionBlocks"}[number]
			}
			input := equalityInput{Kind: "case", Test: test, Case: []string{"fixture/1", "fixture/2"}[number], Shape: "literal.md", Method: method,
				Args: []json.RawMessage{json.RawMessage(`{"text":"literal € 😀"}`)}, Source: equalityHistorical}
			f.inputs = append(f.inputs, input)
			row := equalityOutput{Test: test, Case: input.Case, Shape: input.Shape, Method: method, InputDigest: equalityInputDigest(input), Source: equalityBase,
				Implementation: "whole-production-reference", Output: json.RawMessage(`[{"text":"literal € 😀"},false,null]`), Decision: json.RawMessage(`null`)}
			if method == "BlockQuestionBlocks" {
				row.Output = json.RawMessage(`[[]]`)
			}
			f.base = append(f.base, row)
			row.Source, row.Implementation = equalityHistorical, "incremental-production"
			selected := "historical"
			if test == equalityReplayTest {
				selected = "replay"
				replacement := row
				replacement.Source = equalityReconstructed
				if method == "BlockQuestionBlocks" {
					replacement.Decision = json.RawMessage(`{"question_sequence_nil":true}`)
					row.Output = json.RawMessage(`[null]`)
				}
				f.replay = append(f.replay, replacement)
			}
			f.history = append(f.history, row)
			f.partition = append(f.partition, equalityPartitionRow{Test: test, Case: input.Case, Shape: input.Shape, Method: method, InputDigest: equalityInputDigest(input), Selected: selected})
		}
		f.inputs = append(f.inputs, equalityInput{Kind: "complete", Test: test, Count: 2, Source: equalityHistorical})
	}
	for _, role := range equalityCompositeRoles {
		f.put(t, role, []byte(role+"\n"))
	}
	capture, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "dispatch", "pmdoc", "edit_cost_equality_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	nilDecision := "\t\tif questions, ok := result.Interface().([]QuestionBlock); ok {\n\t\t\tdecision = equalityJSON(t, map[string]bool{\"question_sequence_nil\": questions == nil})\n\t\t}\n"
	questionCase := "\tcase []QuestionBlock:\n\t\tif value == nil {\n\t\t\treturn []QuestionBlock{}\n\t\t}\n\t\treturn value\n"
	oldCapture := strings.Replace(string(capture), nilDecision, "", 1)
	oldCapture = strings.Replace(oldCapture, questionCase, "", 1)
	newCapture := strings.Replace(oldCapture, "\t\tanswers[index] = equalityValue(t, result.Interface())\n", "\t\tanswers[index] = equalityValue(t, result.Interface())\n"+nilDecision, 1)
	newCapture = strings.Replace(newCapture, "\tcase map[MarkRef]MarkFound:\n", questionCase+"\tcase map[MarkRef]MarkFound:\n", 1)
	f.put(t, "historical-capture-source", []byte(oldCapture))
	f.put(t, "reference-capture-source", []byte(oldCapture))
	f.put(t, "replay-capture-source", []byte(newCapture))
	f.put(t, "capture-overlay", []byte(`--- a/packages/envoy/internal/dispatch/pmdoc/edit_cost_equality_test.go
+++ b/packages/envoy/internal/dispatch/pmdoc/edit_cost_equality_test.go
@@ -900,6 +900,9 @@
 	answers := make([]any, len(results))
 	for index, result := range results {
 		answers[index] = equalityValue(t, result.Interface())
+		if questions, ok := result.Interface().([]QuestionBlock); ok {
+			decision = equalityJSON(t, map[string]bool{"question_sequence_nil": questions == nil})
+		}
 	}
 	if input.Method == "StreamedToken" || input.Method == "StreamedBlockToken" {
 		answers = append(answers, equalityTokenBytes(t, input.Method, fragment, args))
@@ -925,6 +928,11 @@
 			nodes[index] = equalityNode(t, node)
 		}
 		return nodes
+	case []QuestionBlock:
+		if value == nil {
+			return []QuestionBlock{}
+		}
+		return value
 	case map[MarkRef]MarkFound:
 		type anchor struct {
 			Key   MarkRef        `+"`json:\"key\"`"+`
`))
	identity := equalityReconstructionIdentity{HistoricalCommit: equalityHistorical, HistoricalTree: equalityRecoveryTree, ReconstructedTree: equalityRecoveryTree,
		Base: equalityReconstructionBase, OverlaySHA256: f.digest("reconstruction-overlay"), Path: "/retained/source", Claim: "Exact tree; historical metadata unavailable.",
		ActualHEAD: equalityReconstructed, ActualTree: equalityRecoveryTree, Authority: equalityRecoveryAuthority}
	f.putJSON(t, "reconstruction-identity", identity)
	f.manifest = equalitySourceManifest{Version: 1, HistoricalSource: equalityHistorical, ReplaySource: equalityReconstructed, Tree: equalityRecoveryTree,
		SourceBundleSHA256: f.digest("source-bundle"), ReconstructionOverlaySHA256: f.digest("reconstruction-overlay"), ReconstructionManifestSHA256: f.digest("reconstruction-manifest"),
		CaptureOverlaySHA256: f.digest("capture-overlay"), Changes: []equalitySourceChange{{Path: equalityCapturePath, BeforeSHA256: f.digest("historical-capture-source"), AfterSHA256: f.digest("replay-capture-source")}}}
	context := equalityExecutionContext{Source: equalityHistorical, CaptureSHA256: f.digest("historical-capture-source"), GoVersion: "go version go1.27.3 linux/amd64", GOOS: "linux", GOARCH: "amd64",
		CGOEnabled: "1", GOGC: "20", GOMAXPROCS: "1", GOFLAGS: "-p=1"}
	for _, path := range equalityDependencyPaths {
		context.Dependencies = append(context.Dependencies, equalityDependency{Path: path, SHA256: strings.Repeat("a", 64)})
	}
	f.execution = equalityExecutionInputs{Version: 1, PreparedAt: "2026-12-26T12:00:00Z", Reference: context, Historical: context, Replay: context}
	f.execution.Reference.Source = equalityBase
	f.execution.Replay.Source, f.execution.Replay.CaptureSHA256 = equalityReconstructed, f.digest("replay-capture-source")
	zero, tags := 0, ""
	f.receipt = equalityExecutionReceipt{Version: 1, Source: equalityReconstructed, Tree: equalityRecoveryTree, FrozenSource: equalityHistorical,
		Selection: equalityReplaySelection, Package: "./internal/dispatch/pmdoc/", Tags: &tags, Cases: 2,
		StartedAt: "2026-12-26T12:01:00Z", FinishedAt: "2026-12-26T12:02:00Z", CleanBeforeOverlay: true, CaptureOnlyOverlay: true, Completed: true, ExitCode: &zero}
	return f
}

func (f *compositeFixture) digest(role string) string {
	for _, artifact := range f.index.Artifacts {
		if artifact.Role == role {
			return artifact.SHA256
		}
	}
	return ""
}

func (f *compositeFixture) put(t *testing.T, role string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, role), data, 0o600); err != nil {
		t.Fatal(err)
	}
	artifact := equalityArtifact{Role: role, Path: role, SHA256: strings.TrimPrefix(digestOf(string(data)), "sha256:")}
	for index := range f.index.Artifacts {
		if f.index.Artifacts[index].Role == role {
			f.index.Artifacts[index] = artifact
			return
		}
	}
	f.index.Artifacts = append(f.index.Artifacts, artifact)
}

func (f *compositeFixture) putJSON(t *testing.T, role string, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	f.put(t, role, data)
}

func (f *compositeFixture) seal(t *testing.T) string {
	t.Helper()
	var lines bytes.Buffer
	encode := func(role string, values any) {
		lines.Reset()
		encoder := json.NewEncoder(&lines)
		write := func(value any) {
			if err := encoder.Encode(value); err != nil {
				t.Fatal(err)
			}
		}
		switch values := values.(type) {
		case []equalityInput:
			for _, row := range values {
				write(row)
			}
		case []equalityOutput:
			for _, row := range values {
				write(row)
			}
		case []equalityPartitionRow:
			for _, row := range values {
				write(row)
			}
		}
		f.put(t, role, lines.Bytes())
	}
	encode("frozen-input", f.inputs)
	encode("reference-output", f.base)
	encode("historical-output", f.history)
	encode("replay-output", f.replay)
	encode("partition", f.partition)
	f.putJSON(t, "source-manifest", f.manifest)
	f.execution.PartitionSHA256, f.execution.FrozenInputSHA256 = f.digest("partition"), f.digest("frozen-input")
	f.putJSON(t, "execution-inputs", f.execution)
	f.receipt.FrozenInputSHA256, f.receipt.PartitionSHA256 = f.digest("frozen-input"), f.digest("partition")
	f.receipt.SourceManifestSHA256, f.receipt.ExecutionInputsSHA256, f.receipt.ReplayOutputSHA256 = f.digest("source-manifest"), f.digest("execution-inputs"), f.digest("replay-output")
	f.putJSON(t, "execution-receipt", f.receipt)
	data, err := json.Marshal(f.index)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.dir, "index.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestEqualityCompositeRejectsChangedProvenanceAndPartition(t *testing.T) {
	t.Parallel()
	for _, control := range []string{
		"equal", "unknown-source", "replay-on-reused", "historical-on-replay", "partition-omission", "partition-duplicate", "partition-extra", "partition-digest",
		"partition-shape", "partition-method", "partition-source", "partition-reuse-affected", "partition-replay-unaffected", "missing-replacement", "extra-replacement", "duplicate-replacement",
		"replay-shape", "replay-method", "replay-digest", "absent-output", "invalid-decision", "wrong-implementation", "changed-output", "unavailable-question", "strict-null-question",
		"question-id", "question-copied-from", "question-order", "question-occurrence", "token-digest-mismatch", "unexpected-refusal",
		"modified-superseded-output",
		"invalid-superseded", "missing-historical", "missing-reference", "empty-corpus", "missing-completion", "missing-blob", "false-tree", "changed-overlay-relation",
		"changed-dependency", "changed-toolchain", "late-partition", "incomplete-receipt", "missing-zero-exit", "unknown-version", "missing-role", "extra-role", "duplicate-role", "duplicate-path", "unsafe-path",
		"modified-frozen-input", "modified-reference-output", "modified-historical-output", "modified-capture-overlay", "modified-source-bundle", "unknown-index-field", "duplicate-index-field", "missing-index-field", "trailing-index-json",
	} {
		t.Run(control, func(t *testing.T) {
			t.Parallel()
			f := newCompositeFixture(t)
			affected := -1
			for index := range f.partition {
				if f.partition[index].Test == equalityReplayTest {
					affected = index
					break
				}
			}
			if strings.HasPrefix(control, "question-") {
				f.base[affected+1].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""}]]`)
				f.replay[1].Output = f.base[affected+1].Output
			}
			switch control {
			case "unknown-source":
				f.replay[0].Source = strings.Repeat("f", 40)
			case "replay-on-reused":
				f.history[0].Source = equalityReconstructed
			case "historical-on-replay":
				f.replay[0].Source = equalityHistorical
			case "partition-omission":
				f.partition = f.partition[1:]
			case "partition-duplicate":
				f.partition = append(f.partition, f.partition[0])
			case "partition-extra":
				row := f.partition[0]
				row.Case = "unfrozen"
				f.partition = append(f.partition, row)
			case "partition-digest":
				f.partition[0].InputDigest = digestOf("changed")
			case "partition-shape":
				f.partition[0].Shape = "other.md"
			case "partition-method":
				f.partition[0].Method = "Other"
			case "partition-source":
				f.partition[0].Selected = "other"
			case "partition-reuse-affected":
				f.partition[affected].Selected = "historical"
			case "partition-replay-unaffected":
				f.partition[0].Selected = "replay"
			case "missing-replacement":
				f.replay = f.replay[1:]
			case "extra-replacement":
				row := f.history[0]
				row.Source = equalityReconstructed
				f.replay = append(f.replay, row)
			case "duplicate-replacement":
				f.replay = append(f.replay, f.replay[0])
			case "replay-shape":
				f.replay[0].Shape = "other.md"
			case "replay-method":
				f.replay[0].Method = "Other"
			case "replay-digest":
				f.replay[0].InputDigest = digestOf("changed")
			case "absent-output":
				f.replay[0].Output = nil
			case "wrong-implementation":
				f.replay[0].Implementation = "whole-production-reference"
			case "changed-output":
				f.replay[0].Output = json.RawMessage(`[{"text":"changed"},false,null]`)
			case "unavailable-question":
				f.replay[1].Output = json.RawMessage(`[null,false]`)
			case "strict-null-question":
				f.replay[1].Output = json.RawMessage(`[null]`)
			case "question-id":
				f.replay[1].Output = json.RawMessage(`[[{"ID":"changed","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""}]]`)
			case "question-copied-from":
				f.replay[1].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"changed"},{"ID":"second","CopiedFrom":""}]]`)
			case "question-order":
				f.replay[1].Output = json.RawMessage(`[[{"ID":"second","CopiedFrom":""},{"ID":"first","CopiedFrom":"origin"}]]`)
			case "question-occurrence":
				f.replay[1].Output = json.RawMessage(`[[{"ID":"first","CopiedFrom":"origin"},{"ID":"second","CopiedFrom":""},{"ID":"first","CopiedFrom":"origin"}]]`)
			case "unexpected-refusal":
				f.replay[0].Output = json.RawMessage(`[null,false,["error","unexpected refusal"]]`)
			case "token-digest-mismatch":
				f.inputs[0].Method = "StreamedToken"
				f.base[0].Method, f.history[0].Method, f.partition[0].Method = "StreamedToken", "StreamedToken", "StreamedToken"
				digest := equalityInputDigest(f.inputs[0])
				f.base[0].InputDigest, f.history[0].InputDigest, f.partition[0].InputDigest = digest, digest, digest
				f.base[0].Output = json.RawMessage(`["` + digestOf(`{"type":"doc"}`) + `",null,"{\"type\":\"doc\"}"]`)
				f.history[0].Output = json.RawMessage(`["` + digestOf(`{"type":"other"}`) + `",null,"{\"type\":\"doc\"}"]`)
			case "invalid-superseded":
				f.history[affected].Output = nil
			case "missing-historical":
				f.history = f.history[:affected]
			case "missing-reference":
				f.base = f.base[1:]
			case "empty-corpus":
				f.inputs = []equalityInput{{Kind: "blob", Source: equalityHistorical, BlobID: digestOf(`{}`), BlobData: json.RawMessage(`{}`)}}
			case "missing-completion":
				f.inputs = f.inputs[:len(f.inputs)-1]
			case "missing-blob":
				f.inputs[0].UpdateBlob = digestOf("absent blob")
			case "false-tree":
				f.index.ReplayTree = strings.Repeat("f", 40)
			case "changed-overlay-relation":
				f.manifest.Changes[0].AfterSHA256 = strings.Repeat("f", 64)
			case "changed-dependency":
				f.execution.Replay.Dependencies = append([]equalityDependency(nil), f.execution.Replay.Dependencies...)
				f.execution.Replay.Dependencies[0].SHA256 = strings.Repeat("f", 64)
			case "changed-toolchain":
				f.execution.Replay.GoVersion = "go1.28.0"
			case "late-partition":
				f.execution.PreparedAt = "2026-12-26T12:03:00Z"
			case "incomplete-receipt":
				f.receipt.Completed = false
			case "missing-zero-exit":
				f.receipt.ExitCode = nil
			}
			path := f.seal(t)
			switch control {
			case "unknown-version":
				f.index.Version = 2
			case "missing-role":
				f.index.Artifacts = f.index.Artifacts[1:]
			case "extra-role":
				f.index.Artifacts = append(f.index.Artifacts, equalityArtifact{Role: "other", Path: "other", SHA256: strings.Repeat("a", 64)})
			case "duplicate-role":
				f.index.Artifacts[len(f.index.Artifacts)-1] = f.index.Artifacts[0]
			case "duplicate-path":
				f.index.Artifacts[1].Path = f.index.Artifacts[0].Path
			case "unsafe-path":
				f.index.Artifacts[0].Path = "../escape"
			}
			if control == "modified-superseded-output" {
				rows := append([]equalityOutput(nil), f.history...)
				rows[affected+1].Output = json.RawMessage(`[[{"ID":"tampered","CopiedFrom":""}]]`)
				var data bytes.Buffer
				for _, row := range rows {
					if err := json.NewEncoder(&data).Encode(row); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(f.dir, "historical-output"), data.Bytes(), 0o600); err != nil {
					t.Fatal(err)
				}
			} else if strings.HasPrefix(control, "modified-") {
				role := strings.TrimPrefix(control, "modified-")
				if err := os.WriteFile(filepath.Join(f.dir, role), []byte("changed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if control == "invalid-decision" {
				data, err := os.ReadFile(filepath.Join(f.dir, "replay-output"))
				if err != nil {
					t.Fatal(err)
				}
				data = bytes.Replace(data, []byte(`,"decision":null`), nil, 1)
				if bytes.Contains(data, []byte(`"decision":null`)) {
					t.Fatal("invalid-decision fixture left a decision field")
				}
				f.put(t, "replay-output", data)
				f.receipt.ReplayOutputSHA256 = f.digest("replay-output")
				f.putJSON(t, "execution-receipt", f.receipt)
				data, err = json.Marshal(f.index)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if control == "unknown-version" || strings.HasSuffix(control, "role") || control == "duplicate-path" || control == "unsafe-path" {
				data, err := json.Marshal(f.index)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Contains(control, "index-") {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				switch control {
				case "unknown-index-field":
					data = append([]byte(`{"unknown":true,`), data[1:]...)
				case "duplicate-index-field":
					data = append([]byte(`{"version":1,`), data[1:]...)
				case "missing-index-field":
					data = bytes.Replace(data, []byte(`"version":1,`), nil, 1)
				case "trailing-index-json":
					data = append(data, []byte(` {}`)...)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var output bytes.Buffer
			err := equalityCompositeCompare(&output, path)
			if control != "equal" {
				if err == nil {
					t.Fatalf("accepted %s evidence", control)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"30 frozen cases", "historical=" + equalityHistorical, "replay=" + equalityReconstructed, "reused=28", "replayed=2", "superseded=2", "tree=" + equalityRecoveryTree} {
				if !strings.Contains(output.String(), text) {
					t.Fatalf("missing %q in %s", text, output.String())
				}
			}
		})
	}
}

func TestEqualityCompositeCLIRejectsMixedModes(t *testing.T) {
	for _, args := range [][]string{
		{"--composite-index", ""},
		{"--composite-index", "index.json", "inputs", "R", "head"},
		{"--composite-index", "index.json", "--head-source", equalityReconstructed},
		{"--composite-index", "index.json", "--base-source", equalityBase},
	} {
		if err := equalityCompareMain(args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Fatalf("args %v: %v", args, err)
		}
	}
}
