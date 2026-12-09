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

// declaredFieldsFixture is a configuration file whose every declared field stands where Read takes
// it: git_reads on a shard and a lint configuration, each restore on a shard configuration, each
// database skip report on a shard configuration of its own, full_runs_only on a set whose source
// job is no held-back suite, and dispatch_admission on a held-back suite's set.
func declaredFieldsFixture() File {
	configuration := func(name, job, from string) Configuration {
		return Configuration{Name: name, Architecture: "arm64", Job: job, Command: "test", Flags: []string{"--test_timeout=900"},
			PatternSets: []PatternSet{{From: from + "/unit", Patterns: []string{"//" + from + ":unit"}}}}
	}
	file := File{
		HeldBackSuites: map[string]string{"slow": "slow_lane"},
		Configurations: []Configuration{
			configuration("reads-git", "shard", "fast"),
			configuration("counts-broker", "shard", "slow"),
			configuration("counts-api", "shard", "slow-api"),
			configuration("lints", "lint", "lint"),
		},
	}
	file.Configurations[0].GitReads = []string{"stamp", "order"}
	file.Configurations[0].PatternSets[0].FullRunsOnly = true
	file.Configurations[0].Restores = []string{"airlock-fuzz"}
	file.Configurations[1].DatabaseSkips = BrokerSkips
	file.Configurations[1].Restores = []string{"airlock-fuzz"}
	file.Configurations[1].PatternSets[0].DispatchAdmission = true
	file.Configurations[2].DatabaseSkips = DispatchAPISkips
	file.Configurations[3].GitReads = []string{"order"}
	return file
}

// TestReadTakesEachDeclaredField: Read takes each declared field where it stands in the fixture,
// and gives it back as written.
func TestReadTakesEachDeclaredField(t *testing.T) {
	want := declaredFieldsFixture()
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	file, err := Read(writeFixture(t, "configurations.json", string(raw)), workflowPath)
	if err != nil {
		t.Fatalf("Read: %v; want each declared field taken", err)
	}
	if got, err := json.Marshal(file); err != nil || string(got) != string(raw) {
		t.Errorf("Read gave\n%s\nwant\n%s", got, raw)
	}
}

// Native lint preparation uses an existing flags entry, not an undeclared schema field.
func TestReadTakesNativeLintRepositoryEnvironment(t *testing.T) {
	file := File{Configurations: []Configuration{
		{Name: "lint", Architecture: "arm64", Job: "lint", Command: "test",
			Flags:       []string{"--test_timeout=60,300,900,2200", "--repo_env=LEGION_LINT_INPUTS_DIR"},
			PatternSets: []PatternSet{{From: "lint/steps", Patterns: []string{"//:check_tool_pins"}}}},
		{Name: "lint-base", Architecture: "arm64", Job: "lint", Command: "test",
			Flags:       []string{"--test_env=CI_BASE_SHA", "--repo_env=LEGION_LINT_INPUTS_DIR"},
			PatternSets: []PatternSet{{From: "lint/base-reading-steps", Patterns: []string{"//.github/scripts:shellcheck_check"}}}},
	}}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	workflow := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	got, err := Read(writeFixture(t, "configurations.json", string(raw)), workflow)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := json.Marshal(got); err != nil || string(result) != string(raw) {
		t.Fatalf("Read gave %s, %v; want %s", result, err, raw)
	}
}

// TestReadRefusesADeclaredFieldItCannotHonour: a git read, a restore or a database skip report that
// is none of the reader's, a git read or a restore named twice, the git read stamp without order,
// a restore or database_skips on a browser or lint configuration, database_skips on two
// configurations of one report, and full_runs_only on a held-back suite's set are refused, each
// with its reason, where the fixture otherwise reads.
func TestReadRefusesADeclaredFieldItCannotHonour(t *testing.T) {
	workflowPath := writeFixture(t, "workflow.yaml", "jobs:\n  shard:\n    timeout-minutes: 60\n")
	for _, tc := range []struct {
		name    string
		change  func(*File)
		refusal string
	}{
		{"an unknown git read", func(f *File) { f.Configurations[0].GitReads = []string{"order", "tags"} },
			`configuration "reads-git" names the git read "tags", which is none of order, stamp`},
		{"a repeated git read", func(f *File) { f.Configurations[3].GitReads = []string{"order", "stamp", "order"} },
			`configuration "lints" names the git read "order" twice`},
		{"the git read stamp without order", func(f *File) { f.Configurations[0].GitReads = []string{"stamp"} },
			`configuration "reads-git" names the git read stamp and not order`},
		{"an unknown restore", func(f *File) { f.Configurations[0].Restores = []string{"airlock-fuzz", "go-modules"} },
			`configuration "reads-git" names the restore "go-modules", which is none of airlock-fuzz`},
		{"a repeated restore", func(f *File) { f.Configurations[0].Restores = []string{"airlock-fuzz", "airlock-fuzz"} },
			`configuration "reads-git" names the restore "airlock-fuzz" twice`},
		{"the airlock-fuzz restore of a lint configuration", func(f *File) { f.Configurations[3].Restores = []string{"airlock-fuzz"} },
			`configuration "lints" names the restore "airlock-fuzz" and runs in the job lint`},
		{"the airlock-fuzz restore of a browser configuration", func(f *File) {
			c := &f.Configurations[1]
			c.Job, c.BrowserJob = "browser", "alone"
		}, `configuration "counts-broker" names the restore "airlock-fuzz" and runs in the job browser`},
		{"an unknown database skip report", func(f *File) { f.Configurations[1].DatabaseSkips = "envoy-go" },
			`configuration "counts-broker" names the database skip report "envoy-go", which is none of broker, dispatch-api`},
		{"a database skip report of a lint configuration", func(f *File) {
			f.Configurations[2].DatabaseSkips = ""
			f.Configurations[3].DatabaseSkips = DispatchAPISkips
		}, `configuration "lints" names the database skip report "dispatch-api" and runs in the job lint`},
		{"a database skip report of a browser configuration", func(f *File) {
			c := &f.Configurations[2]
			c.Job, c.BrowserJob = "browser", "alone"
		}, `configuration "counts-api" names the database skip report "dispatch-api" and runs in the job browser`},
		{"a database skip report of two configurations", func(f *File) { f.Configurations[0].DatabaseSkips = DispatchAPISkips },
			`configurations "reads-git" and "counts-api" both name the database skip report "dispatch-api"`},
		{"full_runs_only on a held-back suite's set", func(f *File) { f.Configurations[1].PatternSets[0].FullRunsOnly = true },
			`configuration "counts-broker" has the pattern set of slow/unit, which is full_runs_only and of the held-back suite slow`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := declaredFieldsFixture()
			tc.change(&file)
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Read(writeFixture(t, "configurations.json", string(raw)), workflowPath)
			if err == nil || got != nil || !strings.Contains(err.Error(), tc.refusal) {
				t.Fatalf("Read: file %v, error %v; want refusal %q", got, err, tc.refusal)
			}
		})
	}
}
