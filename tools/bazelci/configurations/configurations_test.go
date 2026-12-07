package configurations

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeConfigurationFixture(t *testing.T, job, timeout string) string {
	t.Helper()
	configuration := Configuration{
		Name: "test", Architecture: "arm64", Job: job, Command: "test",
		Flags:       []string{"--test_timeout=" + timeout},
		PatternSets: []PatternSet{{From: "test/unit", Patterns: []string{"//test:unit"}}},
	}
	if job == "browser" {
		configuration.BrowserJob = "alone"
	}
	raw, err := json.Marshal(File{Configurations: []Configuration{configuration}})
	if err != nil {
		t.Fatal(err)
	}
	return writeFixture(t, "configurations.json", string(raw))
}

func writeFixture(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadBoundsShardTimeoutFromWorkflow(t *testing.T) {
	for _, timeout := range []string{"1800", "60,300,900,1800"} {
		for _, minutes := range []int{60, 30} {
			t.Run(fmt.Sprintf("%s/%d-minutes", timeout, minutes), func(t *testing.T) {
				configurationsPath := writeConfigurationFixture(t, "shard", timeout)
				workflowPath := writeFixture(t, "workflow.yaml", fmt.Sprintf("jobs:\n  shard:\n    timeout-minutes: %d\n", minutes))
				file, err := Read(configurationsPath, workflowPath)
				if minutes == 60 {
					if err != nil || file == nil {
						t.Fatalf("Read: file %v, error %v; want a configuration under the workflow deadline", file, err)
					}
				} else if err == nil || file != nil || !strings.Contains(err.Error(), "ends at 1800 seconds") {
					t.Fatalf("Read: file %v, error %v; want refusal at the workflow deadline", file, err)
				}
			})
		}
	}
}

func TestReadRefusesInvalidWorkflow(t *testing.T) {
	configurationsPath := writeConfigurationFixture(t, "shard", "1800")
	cases := []struct {
		name, workflow string
	}{
		{"empty", ""},
		{"malformed", "jobs: [\n"},
		{"no jobs", "name: ci\n"},
		{"null jobs", "jobs: null\n"},
		{"scalar jobs", "jobs: ci\n"},
		{"sequence jobs", "jobs: []\n"},
		{"no shard", "jobs:\n  lint: {}\n"},
		{"null shard", "jobs:\n  shard: null\n"},
		{"scalar shard", "jobs:\n  shard: ci\n"},
		{"sequence shard", "jobs:\n  shard: []\n"},
		{"no timeout", "jobs:\n  shard: {}\n"},
	}
	for _, timeout := range []string{
		"", "null", "~", `""`, "60.5", "30.0", `"60"`, "'60'", "0", "-5", "true",
		"[]", "{}", "${{ inputs.timeout }}", "0x3c", "0o74", "0b111100", "060", "6_0",
		`!!int "60"`, strconv.Itoa(math.MaxInt/60 + 1), strconv.Itoa(math.MaxInt) + "0",
	} {
		cases = append(cases, struct{ name, workflow string }{
			"timeout=" + timeout, "jobs:\n  shard:\n    timeout-minutes: " + timeout + "\n",
		})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workflowPath := writeFixture(t, "workflow.yaml", tc.workflow)
			if file, err := Read(configurationsPath, workflowPath); err == nil || file != nil || !strings.Contains(err.Error(), workflowPath) {
				t.Fatalf("Read: file %v, error %v; want refusal naming the workflow", file, err)
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		workflowPath := filepath.Join(t.TempDir(), "missing.yaml")
		if file, err := Read(configurationsPath, workflowPath); err == nil || file != nil || !strings.Contains(err.Error(), workflowPath) {
			t.Fatalf("Read: file %v, error %v; want refusal naming the unreadable workflow", file, err)
		}
	})
}

func TestReadDoesNotBoundBrowserOrLintTimeout(t *testing.T) {
	for _, job := range []string{"browser", "lint"} {
		t.Run(job, func(t *testing.T) {
			configurationsPath := writeConfigurationFixture(t, job, "1800")
			workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 30\n")
			if _, err := Read(configurationsPath, workflowPath); err != nil {
				t.Fatalf("Read: %v; want the shard deadline to apply only to shard configurations", err)
			}
		})
	}
}
