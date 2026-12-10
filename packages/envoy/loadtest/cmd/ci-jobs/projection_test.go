package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/loadtest/cijobs"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func projectionCLI(t *testing.T, binary string, want int, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, args...)
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		if e, ok := err.(*exec.ExitError); ok {
			code = e.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	if code != want {
		t.Fatalf("%v: exit %d, want %d: %s", args, code, want, out)
	}
	return string(out)
}

func cliIdentity(t *testing.T, path, slug string) cijobs.ArtifactRevision {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return cijobs.ArtifactRevision{Reference: "dispatch://TEST-1/artifact/" + slug, Version: 1, FileSHA256: hex.EncodeToString(sum[:])}
}

func writeCLIJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestTheProjectionCommandWritesAndRefusesInvalidEvidence(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "ci-jobs")
	dir := copyFixture(t)
	projectionCLI(t, binary, 0, "summarize", "-dir", dir, "-sweep", filepath.Join(dir, "sweep-readings.json"), "-producer-proof", filepath.Join(dir, "producer-proof.json"))
	invPath, privatePath := filepath.Join(dir, cijobs.InventoryFile), filepath.Join(dir, cijobs.PrivateInventoryFile)
	// Trailing whitespace, which every JSON reader skips, takes the inventory past the
	// artifact limit. The projection names it by identity, so its copy needs no artifact.
	invRaw, err := os.ReadFile(invPath)
	if err != nil {
		t.Fatal(err)
	}
	privateRaw, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}
	hexSum := func(b []byte) []byte {
		sum := sha256.Sum256(b)
		return []byte(hex.EncodeToString(sum[:]))
	}
	unpadded := hexSum(invRaw)
	padded := bytes.Repeat([]byte{' '}, len(invRaw)+int(cijobs.MaxPartBytes))
	copy(padded, invRaw)
	if !bytes.Contains(privateRaw, unpadded) {
		t.Fatal("the private map does not bind the inventory's sha256")
	}
	if err = os.WriteFile(invPath, padded, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(privatePath, bytes.ReplaceAll(privateRaw, unpadded, hexSum(padded)), 0600); err != nil {
		t.Fatal(err)
	}
	inv, _, err := cijobs.ReadInventory(invPath)
	if err != nil {
		t.Fatal(err)
	}
	inventoryID, privateID := cliIdentity(t, invPath, "inventory-json"), cliIdentity(t, privatePath, "private-json")
	index := cijobs.ProjectionEvidenceIndex{Schema: cijobs.ProjectionEvidenceSchema, Inventory: inventoryID, Private: privateID, Files: []cijobs.ProjectionEvidenceFile{}}
	for _, p := range inv.ReferencedFiles() {
		index.Files = append(index.Files, cijobs.ProjectionEvidenceFile{Root: "inventory", Path: p.Path, Identity: cliIdentity(t, filepath.Join(dir, p.Path), "evidence-"+strings.ReplaceAll(strings.ReplaceAll(p.Path, ".", "-"), "_", "-"))})
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == "population.json" || strings.HasPrefix(name, "ci-collection-state-") && strings.HasSuffix(name, ".json") || strings.HasPrefix(name, "ci-raw-") || strings.HasPrefix(name, "ci-population-") {
			index.Files = append(index.Files, cijobs.ProjectionEvidenceFile{Root: "collection", Path: name, Identity: cliIdentity(t, filepath.Join(dir, name), "collection-"+strings.ReplaceAll(name, ".", "-"))})
		}
	}
	indexPath := filepath.Join(dir, "evidence.json")
	writeCLIJSON(t, indexPath, index)
	inputs := cijobs.ProjectionInputs{Schema: cijobs.ProjectionInputsSchema, Inventory: inventoryID, Private: privateID, Evidence: cijobs.ProjectionBinding{Path: "evidence.json", Identity: cliIdentity(t, indexPath, "evidence-index-json")}, Candidates: []cijobs.ProjectionCandidate{}, Kinds: []cijobs.ProjectionKindInputs{}}
	for _, kind := range []string{"workflow_job", "check_run", "workflow_run"} {
		inputs.Kinds = append(inputs.Kinds, cijobs.ProjectionKindInputs{Kind: kind, Candidates: []string{}, Cause: "derived: no compact format supplied", WaitingIssue: "TEST-2"})
	}
	manifest := filepath.Join(dir, "compact-inputs.json")
	writeCLIJSON(t, manifest, inputs)
	out := filepath.Join(t.TempDir(), "projection")
	args := []string{"projection", "-dir", dir, "-inventory", invPath, "-private", privatePath, "-compact-inputs", manifest, "-out", out}
	projectionCLI(t, binary, 0, args...)
	p, _, err := cijobs.ReadProjection(filepath.Join(out, cijobs.ProjectionFile))
	if err != nil || len(p.Kinds) != 3 {
		t.Fatalf("real output: %v", err)
	}
	copyPath := filepath.Join(out, cijobs.InventoryFile)
	if info, err := os.Stat(copyPath); err != nil || info.Size() <= cijobs.MaxPartBytes {
		t.Fatalf("the inventory copy is not above the artifact limit: %v", err)
	}
	for _, f := range p.Files {
		if f.Path == cijobs.InventoryFile || f.Path == cijobs.PrivateInventoryFile || f.Path == "input-evidence-index.json" {
			t.Errorf("the projection lists its copy of the pinned input %s as new evidence", f.Path)
		}
	}
	if !slices.ContainsFunc(p.Files, func(f cijobs.ProjectionLocalFile) bool { return f.Path == "compact-inputs.json" }) {
		t.Error("the projection does not list compact-inputs.json")
	}
	post, err := os.ReadFile(filepath.Join(out, cijobs.ProjectionDocument))
	if err != nil || !strings.Contains(string(post), inventoryID.FileSHA256) {
		t.Fatalf("pinned short post: %v %s", err, post)
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatalf("output is not private: %v", err)
	}
	// One whitespace byte keeps the copy valid JSON, so only its hash can refuse it.
	f, err := os.OpenFile(copyPath, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte{'\t'}, int64(len(padded)-1)); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = cijobs.ReadProjection(filepath.Join(out, cijobs.ProjectionFile)); err == nil || !strings.Contains(err.Error(), cijobs.InventoryFile) {
		t.Fatalf("a changed inventory copy was accepted: %v", err)
	}
	if text := projectionCLI(t, binary, 1, args...); !strings.Contains(text, "fresh") {
		t.Fatalf("stale output refusal: %s", text)
	}
	bad := inputs
	bad.Inventory.FileSHA256 = strings.Repeat("0", 64)
	writeCLIJSON(t, manifest, bad)
	args[len(args)-1] = filepath.Join(t.TempDir(), "wrong-inventory")
	if text := projectionCLI(t, binary, 1, args...); !strings.Contains(text, "inventory") {
		t.Fatalf("wrong inventory refusal: %s", text)
	}
	writeCLIJSON(t, manifest, inputs)
	part := inv.ReferencedFiles()[len(inv.ReferencedFiles())-1]
	if err = os.Remove(filepath.Join(dir, part.Path)); err != nil {
		t.Fatal(err)
	}
	args[len(args)-1] = filepath.Join(t.TempDir(), "missing-evidence")
	if text := projectionCLI(t, binary, 1, args...); !strings.Contains(text, part.Path) {
		t.Fatalf("missing evidence refusal: %s", text)
	}
}
