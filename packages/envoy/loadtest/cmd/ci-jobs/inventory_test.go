package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

const syntheticCollection = "../../cijobs/testdata/synthetic-collection"

func copyFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	entries, err := os.ReadDir(syntheticCollection)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(syntheticCollection, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, e.Name()), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestTheInventoryCommandsSummarizeVerifyAndRefuseACorruptedCopy(t *testing.T) {
	t.Parallel()
	dir := copyFixture(t)
	var stdout, stderr bytes.Buffer
	if code := summarizeCommand([]string{"summarize", "-dir", dir, "-sweep", filepath.Join(dir, "sweep-readings.json"), "-producer-proof", filepath.Join(dir, "producer-proof.json")}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "COMPLETE: ") {
		t.Fatalf("summarize exit %d: %s %s", code, &stdout, &stderr)
	}
	inv, _, err := cijobs.ReadInventory(filepath.Join(dir, cijobs.InventoryFile))
	if err != nil || len(inv.StoredSizeDistributions) != 12 || inv.Framing == nil || inv.Framing.Version != cijobs.CommonFraming || inv.Evidence.UsedInputs == nil {
		t.Fatalf("summary extension: %v", err)
	}
	for _, part := range inv.ReferencedFiles() {
		if !strings.Contains(stdout.String(), part.Path) {
			t.Errorf("CLI did not publish referenced file %s", part.Path)
		}
	}
	verify := []string{"verify", "-inventory", filepath.Join(dir, "ci-inventory.json"), "-private", filepath.Join(dir, "ci-inventory-private.json"), "-dir", dir, "-sweep", filepath.Join(dir, "sweep-readings.json"), "-producer-proof", filepath.Join(dir, "producer-proof.json")}
	stdout.Reset()
	if code := verifyCommand(verify, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "PASS") {
		t.Fatalf("verify exit %d: %s %s", code, &stdout, &stderr)
	}
	t.Run("summarize again keeps the opaque ids", func(t *testing.T) {
		before, _ := os.ReadFile(filepath.Join(dir, "ci-inventory.json"))
		var stdout bytes.Buffer
		if code := summarizeCommand([]string{"summarize", "-dir", dir, "-out", dir, "-key-from", filepath.Join(dir, "ci-inventory-private.json"), "-sweep", filepath.Join(dir, "sweep-readings.json"), "-producer-proof", filepath.Join(dir, "producer-proof.json")}, &stdout, &stdout); code != 0 {
			t.Fatal(stdout.String())
		}
		after, _ := os.ReadFile(filepath.Join(dir, "ci-inventory.json"))
		if strings.Contains(string(after), filepath.Join(dir, "ci-inventory-private.json")) {
			t.Error("the public inventory leaked the prior private-map path")
		}
		var a, b map[string]any
		_ = json.Unmarshal(before, &a)
		_ = json.Unmarshal(after, &b)
		x, _ := json.Marshal(a["repositories"])
		y, _ := json.Marshal(b["repositories"])
		if string(x) != string(y) {
			t.Fatal("a second summary renamed the repositories")
		}
	})
	t.Run("a corrupted count is refused", func(t *testing.T) {
		copied := copyFixture(t)
		files := []string{"ci-inventory.json", "ci-inventory-private.json"}
		for _, part := range inv.ReferencedFiles() {
			files = append(files, part.Path)
		}
		for _, name := range files {
			b, _ := os.ReadFile(filepath.Join(dir, name))
			if err := os.WriteFile(filepath.Join(copied, name), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(copied, "ci-inventory.json")
		raw, _ := os.ReadFile(path)
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		axis := doc["axes"].(map[string]any)["workflow_job.completed"].(map[string]any)
		axis["total"] = axis["total"].(float64) + 1
		b, _ := json.Marshal(doc)
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"verify", "-inventory", path, "-private", filepath.Join(copied, "ci-inventory-private.json"), "-dir", copied, "-sweep", filepath.Join(copied, "sweep-readings.json"), "-producer-proof", filepath.Join(copied, "producer-proof.json")}
		var stdout, stderr bytes.Buffer
		if code := verifyCommand(args, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "FAIL count: workflow_job.completed totals 8; its records give 7") {
			t.Fatalf("exit %d: %s %s", code, &stdout, &stderr)
		}
	})
	t.Run("a missing late distribution file is refused", func(t *testing.T) {
		d := inv.StoredSizeDistributions["check_run"]
		if len(d.Parts) == 0 {
			t.Fatal("check distribution missing")
		}
		path := filepath.Join(dir, d.Parts[len(d.Parts)-1].Path)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if code := verifyCommand(verify, &output, &output); code != 1 || !strings.Contains(output.String(), "distribution-weight") {
			t.Fatalf("missing part exit %d: %s", code, &output)
		}
	})
}

func TestTheInventoryCommandsRequireTheirInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		args []string
		exit int
		help string
	}{
		{[]string{"summarize", "-h"}, 0, "-producer-proof"},
		{[]string{"summarize"}, 2, ""},
		{[]string{"verify", "-h"}, 0, "-reread"},
		{[]string{"verify", "-dir", "x"}, 2, ""},
		{[]string{"reread", "-h"}, 0, "-day"},
		{[]string{"reread", "-dir", "x", "-installation", "1"}, 2, ""},
		{[]string{"reread", "-dir", "x", "-installation", "1", "-day", "2026-12-02", "-repo", "owner-a/repo-0001", "-inventory", "i.json"}, 2, ""},
	} {
		var stderr bytes.Buffer
		if code := run(row.args, &stderr); code != row.exit || !strings.Contains(stderr.String(), row.help) {
			t.Errorf("%v: exit %d, want %d: %s", row.args, code, row.exit, &stderr)
		}
	}
}
